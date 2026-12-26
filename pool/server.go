package pool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"runtime"
	"sync"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
)

// Sunucu sınırları (docs/HAVUZ.md "Sınırlar"; bağlantı sınırları admission.go). Kazıcı bağlantıları kimliksizdir: herkes bir adresle
// girebilir, havuzun harcadığı her kaynak bağlantı ve IP başına sınırlıdır.
const (
	sendQueue      = 32
	loginTimeout   = 10 * time.Second
	readIdle       = 3 * time.Minute // kazıcı dakikada bir ping gönderir
	writeTimeout   = 10 * time.Second
	noShareTimeout = 10 * time.Minute // iş varken geçerli pay göndermeyen bağlantı kapatılır

	// Bağlantı başına ileti hızı. Aşan bağlantı reddedilmez, okunması geciktirilir.
	messagesPerSec = 50
	messageBurst   = 100

	// maxWorks aynı uçta saklanan işlerdir (düğüm 16 iş saklar ve 30 sn'de bir yeniler).
	maxWorks = 8

	submitAttempts   = 4
	submitRetryDelay = 500 * time.Millisecond

	// nodeLostAfter düğüme ulaşılamazken kazıcıların eldeki işi sürdürdüğü süredir.
	nodeLostAfter = 2 * time.Minute
)

// Config havuz sunucusunun bağımlılıklarıdır.
type Config struct {
	Params *core.Params
	Node   *NodeClient
	Ledger *Ledger
	Log    *slog.Logger
}

// Server kazıcılara iş dağıtır, paylarını doğrular ve sayar, bulunan bloğu düğüme gönderir.
type Server struct {
	params *core.Params
	node   *NodeClient
	ledger *Ledger
	log    *slog.Logger

	verify     chan struct{} // aynı anda hesaplanan isabetler
	minShare   float64       // en kolay pay (testler küçültür)
	firstShare float64       // girişteki ucun sabit pay zorluğu (testler küçültür)
	randPrefix func() uint16 // testler sabitler

	mu        sync.Mutex
	conns     map[*conn]struct{}
	peers     map[string]*peer // clientKey → sınır kaydı
	prefixes  map[uint16]*conn // giriş yapmış bağlantıların önekleri
	cur       *work            // hiç nil değildir; block'u nil ise iş yok (duraklama)
	tip       string           // works'ün üstüne kurulduğu uç
	works     map[string]*work // o ucun üstündeki işler; duraklamada saklanır
	order     []string         // works'ün eskiden yeniye sırası
	seq       uint64
	jobsSince time.Time // duraklamadan sonra ilk işin verildiği an
	nodeOK    bool
	blocks    int64

	wg sync.WaitGroup
}

// NewServer havuz sunucusunu kurar.
func NewServer(c Config) *Server {
	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	return &Server{params: c.Params, node: c.Node, ledger: c.Ledger, log: log,
		verify: make(chan struct{}, max(runtime.NumCPU()/2, 1)), minShare: minShareWork,
		firstShare: firstShareWork, randPrefix: randomPrefix, conns: map[*conn]struct{}{}, peers: map[string]*peer{},
		prefixes: map[uint16]*conn{}, cur: &work{seq: 1}, seq: 1, works: map[string]*work{}}
}

// conn bir kazıcı bağlantısıdır. mu iş verme ile pay kabulünü sıralar.
type conn struct {
	s      *Server
	c      net.Conn
	key    string // clientKey
	group  string
	out    chan []byte
	done   chan struct{}
	once   sync.Once
	prefix uint16 // girişte verilir (assignPrefix)
	since  time.Time

	mu       sync.Mutex
	address  string // boş: giriş yapılmadı
	worker   string
	seq      uint64  // verilen son işin sırası
	tip      string  // work'ün geçerli olduğu uç; boş: ilk verilecek işin ucu bilinen sayılır
	work     float64 // tip'in üstündeki bütün işlerin pay zorluğu
	vd       vardiff
	targets  map[string]*big.Int // iş → pay hedefi; bir işe tek hedef verilir (vardiff)
	issued   []string            // targets'ın eskiden yeniye sırası
	lastGood time.Time
	valid    int64
	invalid  int64
	stale    int64
	total    *big.Int // geçerli payların toplam işi
}

// Serve ctx bitene kadar ln'den bağlantı kabul eder ve düğümü izler; dönmeden önce bağlantıları kapatır
// ve süren pay kayıtlarını bekler.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	s.wg.Add(2)
	go func() { defer s.wg.Done(); s.pollNode(ctx) }()
	go func() { defer s.wg.Done(); s.sweep(ctx) }()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer func() {
		stop()
		cancel()
		ln.Close()
		s.mu.Lock()
		for c := range s.conns {
			c.close()
		}
		s.mu.Unlock()
		s.wg.Wait()
	}()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.Is(err, net.ErrClosed) || !errors.As(err, &ne) {
				return err
			}
			s.log.Warn("bağlantı kabul edilemedi", "err", err) // ör. açık dosya sınırı
			if !sleep(ctx, 100*time.Millisecond) {
				return nil
			}
			continue
		}
		if c := s.admit(nc); c != nil {
			go func() { defer s.wg.Done(); c.writeLoop() }()
			go func() { defer s.wg.Done(); c.readLoop(ctx) }()
		} else {
			nc.Close()
		}
	}
}

func (c *conn) close() {
	c.once.Do(func() {
		close(c.done)
		go c.c.Close() // TLS'te kapanış iletisi yazılırken bekleyebilir; çağıran kilit tutuyor olabilir
	})
}

// send iletiyi sıraya koyar; okumayan kazıcının sırası dolarsa bağlantı kapatılır.
func (c *conn) send(m serverMessage) {
	line, err := json.Marshal(m)
	if err != nil {
		c.s.log.Error("ileti kodlanamadı", "err", err)
		return
	}
	select {
	case c.out <- append(line, '\n'):
	case <-c.done:
	default:
		c.close()
	}
}

func (c *conn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case line := <-c.out:
			c.c.SetWriteDeadline(time.Now().Add(writeTimeout))
			if _, err := c.c.Write(line); err != nil {
				c.close()
				return
			}
		}
	}
}

// readLoop istekleri sırayla işler. Bir bağlantının payları bu yüzden tek tek doğrulanır.
func (c *conn) readLoop(ctx context.Context) {
	defer c.s.release(c)
	defer c.close()
	in := bufio.NewReaderSize(c.c, maxRequestLine)
	tokens, last := float64(messageBurst), time.Now()
	deadline := time.Now().Add(loginTimeout)
	for {
		if c.loggedIn() {
			deadline = time.Now().Add(readIdle)
		}
		c.c.SetReadDeadline(deadline)
		line, err := in.ReadSlice('\n') // satır tampona sığmıyorsa ErrBufferFull: bağlantı kapanır
		if err != nil {
			return
		}
		now := time.Now()
		tokens = min(tokens+now.Sub(last).Seconds()*messagesPerSec, messageBurst) - 1
		last = now
		if tokens < 0 && !sleep(ctx, time.Duration(-tokens/messagesPerSec*float64(time.Second))) {
			return
		}
		var r request
		if err := json.Unmarshal(line, &r); err != nil || r.ID == 0 {
			c.send(serverMessage{ID: r.ID, Error: errBadRequest})
			c.flush()
			return
		}
		if !c.handle(ctx, &r) {
			return
		}
	}
}

func (c *conn) loggedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.address != ""
}

// handle bir isteği yanıtlar; false dönerse bağlantı kapanır.
func (c *conn) handle(ctx context.Context, r *request) bool {
	fail := func(code string) { c.send(serverMessage{ID: r.ID, Error: code}) }
	switch r.Method {
	case methodLogin:
		if code := c.login(r); code != "" {
			fail(code)
			c.flush()
			return false
		}
		c.issueCurrent()
	case methodPing:
		c.send(serverMessage{ID: r.ID, OK: true})
	case methodSubmit:
		code := c.share(ctx, r)
		if code != "" {
			fail(code)
		} else {
			c.send(serverMessage{ID: r.ID, OK: true})
		}
		if code == errLowHash && c.tooManyInvalid() {
			c.s.log.Warn("kazıcı çok fazla geçersiz pay gönderdi; bağlantı kapatıldı", "remote", c.key)
			c.s.ban(c.key)
			return false
		}
		if code == errNotLoggedIn {
			c.flush()
			return false
		}
		return true
	default:
		fail(errBadRequest)
		c.flush()
		return false
	}
	return true
}

// flush kapanmadan önce ret nedeninin yazılmasına kısa bir süre tanır.
func (c *conn) flush() {
	for i := 0; i < 20 && len(c.out) > 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(5 * time.Millisecond)
}

// login kazıcının adresini kaydeder ve bağlantının nonce önekini bildirir. Adres havuzun ağının adresi
// olmalıdır: paylar ona yazılır.
func (c *conn) login(r *request) string {
	switch {
	case r.Version != ProtocolVersion:
		return errBadVersion
	case r.Network != c.s.params.Name:
		return errWrongNetwork
	case !validWorker(r.Worker) || len(r.Agent) > maxAgentName:
		return errBadRequest
	}
	id, err := address.Decode(c.s.params.Name, r.Address)
	if err != nil {
		return errBadAddress
	}
	addr, err := address.Encode(c.s.params.Name, id) // kanonik (küçük harf) yazım
	if err != nil {
		return errBadAddress
	}
	if c.loggedIn() { // girişi yalnızca bu bağlantının okuma döngüsü yapar
		return errLoggedIn
	}
	if !c.s.assignPrefix(c) { // hashrate ipucu elde: önek ondan sonra belli olur
		return errBusy
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.address, c.worker = string(addr), r.Worker
	c.vd, c.lastGood = newVardiff(r.Hashrate, c.s.minShare, now), now
	c.send(serverMessage{ID: r.ID, OK: true, Prefix: fmt.Sprintf("%04x", c.prefix)})
	c.s.log.Info("kazıcı bağlandı", "address", c.address, "worker", c.worker, "agent", fmt.Sprintf("%.64q", r.Agent))
	return ""
}

// current güncel iştir.
func (s *Server) current() *work {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

func (c *conn) issueCurrent() { c.issue(c.s.current()) }

// issue işi kazıcıya gönderir. Daha yeni bir iş verilmişse bir şey yapmaz: giriş ile yayın yarışırsa
// eski iş yenisinin üstüne yazılmaz.
func (c *conn) issue(w *work) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.address == "" || w.seq <= c.seq {
		return
	}
	c.seq = w.seq
	if w.block == nil {
		c.send(serverMessage{Method: methodPause})
		return
	}
	target := c.targets[w.id] // duraklamadan sonra aynı iş yeniden verilebilir: hedefi değişmez
	if target == nil {
		target = shareTarget(c.shareWork(w, time.Now()), w.target)
		if len(c.issued) >= 2*maxWorks {
			delete(c.targets, c.issued[0])
			c.issued = append(c.issued[:0:0], c.issued[1:]...)
		}
		c.targets[w.id] = target
		c.issued = append(c.issued, w.id)
	}
	var raw [32]byte
	target.FillBytes(raw[:])
	c.send(serverMessage{Method: methodJob, Job: &jobView{ID: w.id, Height: w.block.Index, Header: w.header,
		Target: fmt.Sprintf("%x", raw)}})
}

// shareWork c'ye verilecek w işinin pay zorluğudur (c.mu tutulurken çağrılır). Zorluk yalnızca uç
// değişince değişir. Aynı uçtaki işlerin başlığı önceden kurulabilir: yalnızca damga ve işlemler değişir.
// Zorluk orada değişseydi kazıcı sonraki işi önceden kazar, bulduğu nonce'un değerini gönderdiği pay
// sayısıyla ya da ipucuyla hedef yaptırır ve yaptığından çok iş yazdırırdı. Yeni ucun başlığı ise önceki
// blok bulunmadan bilinemez. Girişteki uç bu yüzden sabit zorluktadır: ipucu ondan sonra gelir.
func (c *conn) shareWork(w *work, now time.Time) float64 {
	if w.block.PrevHash != c.tip {
		if c.tip != "" {
			c.work = c.vd.next(now)
		}
		c.tip = w.block.PrevHash
	}
	return c.work
}

// share bir payı denetler ve sayar; ret kodunu, sayıldıysa boş metin döndürür. Sıra ucuzdan pahalıya:
// giriş → iş → bayatlık → nonce ve önek → yineleme → isabet.
func (c *conn) share(ctx context.Context, r *request) string {
	c.mu.Lock()
	addr, worker, target := c.address, c.worker, c.targets[r.Job]
	c.mu.Unlock()
	if addr == "" {
		return errNotLoggedIn
	}
	if target == nil {
		return errUnknownJob
	}
	nonce, ok := parseNonce(r.Nonce)
	if !ok || nonce>>nonceBits != uint64(c.prefix) {
		return errBadNonce
	}
	w, code := c.s.claim(r.Job, nonce)
	if code != "" {
		if code == errStale {
			c.mu.Lock()
			c.stale++
			c.mu.Unlock()
		}
		return code
	}
	b := *w.block
	b.Nonce = nonce
	select {
	case c.s.verify <- struct{}{}:
	case <-ctx.Done():
		return errInternal
	}
	raw, err := b.PowHit(c.s.params, b.Index)
	<-c.s.verify
	if err != nil {
		c.s.log.Error("payın isabeti hesaplanamadı", "height", b.Index, "err", err)
		c.s.unclaim(w, nonce)
		return errInternal
	}
	hit := new(big.Int).SetBytes(raw[:])
	if hit.Cmp(target) > 0 {
		c.s.unclaim(w, nonce)
		c.mu.Lock()
		c.invalid++
		c.mu.Unlock()
		return errLowHash
	}
	// Blok adayı kayıttan önce gönderilir: gecikme bloğun yetim kalma olasılığını artırır.
	if hit.Cmp(w.target) <= 0 {
		c.s.submitBlock(ctx, w, nonce, addr, worker)
	}
	credit := targetWork(target)
	if err := c.s.ledger.AddShare(b.Index, addr, credit); err != nil {
		c.s.log.Error("pay kaydedilemedi", "address", addr, "height", b.Index, "err", err)
		return errInternal
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.valid++
	c.vd.count(credit)
	c.lastGood = time.Now()
	c.total.Add(c.total, credit)
	return ""
}

func (c *conn) tooManyInvalid() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.invalid >= maxInvalid && c.invalid > c.valid
}

// claim nonce'u işe yazar: aynı nonce ikinci kez, aynı anda gelse de, doğrulanmaz ve sayılmaz.
func (s *Server) claim(id string, nonce uint64) (*work, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.works[id]
	if w == nil || s.cur.block == nil {
		return nil, errStale
	}
	if _, dup := w.seen[nonce]; dup {
		return nil, errDuplicate
	}
	w.seen[nonce] = struct{}{}
	return w, ""
}

// unclaim sayılmayan payı siler: geçersiz nonce'lar belleği doldurmaz.
func (s *Server) unclaim(w *work, nonce uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(w.seen, nonce)
}

// submitBlock bloğu düğüme gönderir; ağ hatasında yeniden dener (düğüm aynı bloğun ikinci gönderimine
// ilkinin yanıtını verir) ve zincire giren bloğu kaydeder.
func (s *Server) submitBlock(ctx context.Context, w *work, nonce uint64, addr, worker string) {
	// Havuz kapanırken de bulunan blok bırakılmaz; süre istek başına sınırlıdır.
	ctx = context.WithoutCancel(ctx)
	var hash string
	var err error
	for i := 0; i < submitAttempts; i++ {
		if i > 0 {
			time.Sleep(submitRetryDelay)
		}
		hash, err = s.node.Submit(ctx, w.id, nonce)
		if err == nil || errors.Is(err, errBlockStale) || errors.Is(err, errBlockRejected) {
			break
		}
	}
	if err != nil {
		level := slog.LevelError
		if errors.Is(err, errBlockStale) {
			level = slog.LevelWarn
		}
		s.log.Log(ctx, level, "bulunan blok zincire girmedi", "height", w.block.Index, "nonce", formatNonce(nonce),
			"address", addr, "err", err)
		return
	}
	s.mu.Lock()
	s.blocks++
	s.mu.Unlock()
	s.log.Info("havuz blok buldu", "height", w.block.Index, "hash", hash, "address", addr, "worker", worker,
		"reward", w.reward) // kayıt yazılamazsa blok günlükten elle eklenebilir
	if err := s.ledger.AddBlock(BlockEntry{Height: w.block.Index, Hash: hash, Time: unixNow(), Address: addr,
		Worker: worker, Reward: w.reward}); err != nil {
		s.log.Error("blok kaydedilemedi", "height", w.block.Index, "hash", hash, "err", err)
	}
}

// setWork yeni işi günceller ve bütün kazıcılara dağıtır. Uç değiştiyse eski işler bırakılır: payları
// bundan sonra bayattır. w.block nil ise iş yoktur ve kazıcılar durdurulur.
func (s *Server) setWork(w *work) {
	s.mu.Lock()
	s.seq++
	w.seq = s.seq
	if w.block != nil {
		if s.cur.block == nil {
			s.jobsSince = time.Now()
		}
		if w.block.PrevHash != s.tip {
			s.tip, s.works, s.order = w.block.PrevHash, map[string]*work{}, nil
		}
		if old := s.works[w.id]; old != nil {
			w.seen, w.used = old.seen, old.used // duraklamadan sonra aynı iş: sayılmış paylar yeniden sayılmaz
		} else {
			if len(s.order) >= maxWorks {
				delete(s.works, s.order[0])
				s.order = append(s.order[:0:0], s.order[1:]...)
			}
			s.order = append(s.order, w.id)
		}
		s.works[w.id] = w
	}
	s.cur = w
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.issue(w)
	}
}

// pause işi keser; zaten kesikse bir şey yapmaz.
func (s *Server) pause(reason error) {
	if s.current().block == nil {
		return
	}
	s.log.Warn("kazım durduruldu: düğümden iş alınamıyor", "err", reason)
	s.setWork(&work{})
}

// pollNode düğümden yeni iş bekler ve dağıtır. Düğüm "kazılmaz" derse iş hemen kesilir; düğüme
// ulaşılamıyorsa kazıcılar eldeki işi nodeLostAfter kadar sürdürür.
func (s *Server) pollNode(ctx context.Context) {
	var known string
	var lastErr string
	lastOK := time.Now()
	for ctx.Err() == nil {
		w, err := s.node.Work(ctx, known)
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		s.nodeOK = err == nil
		s.mu.Unlock()
		if err == nil {
			lastOK = time.Now()
			if lastErr != "" {
				s.log.Info("düğümden yeniden iş alınıyor")
				lastErr = ""
			}
			if w.id == known {
				if !sleep(ctx, 100*time.Millisecond) { // düğüm isteği bekletmiyorsa boş döngü olmasın
					return
				}
				continue
			}
			known = w.id
			s.setWork(w)
			continue
		}
		if err.Error() != lastErr {
			lastErr = err.Error()
			s.log.Warn("düğümden iş alınamadı", "err", err)
		}
		if errors.Is(err, errNodeNotReady) || errors.Is(err, ErrWrongChain) || time.Since(lastOK) >= nodeLostAfter {
			known = ""
			s.pause(err)
		}
		if !sleep(ctx, time.Second) {
			return
		}
	}
}

// sweep iş varken uzun süre geçerli pay göndermeyen bağlantıları ve biten yasakları temizler.
func (s *Server) sweep(ctx context.Context) {
	for sleep(ctx, 30*time.Second) {
		s.sweepOnce(time.Now())
	}
}

func (s *Server) sweepOnce(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetPeers(now)
	if s.cur.block == nil || now.Sub(s.jobsSince) < noShareTimeout {
		return
	}
	for c := range s.conns {
		c.mu.Lock()
		idle := now.Sub(c.lastGood) >= noShareTimeout
		c.mu.Unlock()
		if idle {
			c.close()
		}
	}
}

// sleep d kadar ya da ctx bitene kadar bekler; ctx bittiyse false döner.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
