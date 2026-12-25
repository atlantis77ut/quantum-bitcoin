package pool

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
)

const (
	dialTimeout = 10 * time.Second
	// pingInterval sunucunun readIdle süresinden, serverIdle ping yanıtlarının aralığından uzun aralıklıdır.
	pingInterval = time.Minute
	serverIdle   = 150 * time.Second

	// maxInflight yanıtı beklenen paylardır; dolunca tarama bekler.
	maxInflight = 16

	reconnectMin = time.Second
	reconnectMax = time.Minute
	statsEvery   = time.Minute

	measureTime = 2 * time.Second
)

var (
	ErrBadPoolURL = errors.New("havuz adresi geçersiz")
	// ErrPoolRefused havuz girişi kalıcı bir nedenle reddetti: yeniden bağlanmak sonucu değiştirmez.
	ErrPoolRefused = errors.New("havuz girişi reddetti")
	// ErrBackend kazım arka ucu hata verdi; sessizce başka bir arka uca geçilmez.
	ErrBackend = errors.New("kazım arka ucu hata verdi")

	errPoolMessage = errors.New("havuzun iletisi beklenen biçimde değil")
)

// MinerConfig havuza bağlanan kazıcının ayarlarıdır.
type MinerConfig struct {
	Params        *core.Params
	URL           string // tcp://sunucu:kapı ya da tls://sunucu:kapı
	Address       string // payların yazılacağı adres
	Worker        string
	Agent         string
	Backend       core.MineBackend
	CAFile        string // tls için ek kök sertifika dosyası; boşsa sistemin kökleri
	AllowInsecure bool   // başka bilgisayara şifresiz bağlantıya izin verir
	Log           *slog.Logger
}

// Miner havuzdan iş alıp kazan istemcidir. Zinciri tutmaz: havuzun verdiği başlığa güvenir ve emeği
// havuzun sayımına bağlıdır (docs/HAVUZ.md "Havuza güven").
type Miner struct {
	cfg      MinerConfig
	host     string
	tls      *tls.Config // nil: şifresiz
	log      *slog.Logger
	hashrate float64

	accepted, rejected, stale atomic.Int64
	hashes                    atomic.Uint64
}

// NewMiner ayarları denetler; bağlanmaz.
func NewMiner(cfg MinerConfig) (*Miner, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "tcp" && u.Scheme != "tls") || u.Hostname() == "" || u.Port() == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: %q (örnek: tcp://127.0.0.1:3333 ya da tls://havuz.example:3334)", ErrBadPoolURL, cfg.URL)
	}
	m := &Miner{cfg: cfg, host: u.Host, log: cfg.Log}
	if m.log == nil {
		m.log = slog.Default()
	}
	if u.Scheme == "tls" {
		if m.tls, err = clientTLS(cfg.CAFile); err != nil {
			return nil, err
		}
	} else if !isLoopback(u.Hostname()) && !cfg.AllowInsecure {
		return nil, fmt.Errorf("%w: şifresiz bağlantıda araya giren biri hashrate'inizi kendi adresine çevirebilir; "+
			"tls:// kullanın ya da riski bilerek izin verin", ErrBadPoolURL)
	}
	if _, err := address.Decode(cfg.Params.Name, cfg.Address); err != nil {
		return nil, fmt.Errorf("ödül adresi: %w", err)
	}
	if !validWorker(cfg.Worker) {
		return nil, fmt.Errorf("işçi adı en çok %d karakter; harf, rakam, nokta, alt çizgi ve kısa çizgi olabilir", maxWorkerName)
	}
	if cfg.Backend == nil {
		return nil, fmt.Errorf("%w: arka uç yok", ErrBackend)
	}
	return m, nil
}

// Run ctx bitene ya da kalıcı bir hata oluşana kadar kazar; bağlantı koparsa artan aralıkla yeniden
// bağlanır. ctx bittiyse nil döner.
func (m *Miner) Run(ctx context.Context) error {
	rate, err := core.MeasureBackendHashrate(m.cfg.Backend, measureTime)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBackend, err)
	}
	m.hashrate = rate
	m.log.Info("kazım arka ucu hazır", "arka_uc", m.cfg.Backend.Name(), "hash_per_sn", rate)
	wait := reconnectMin
	for ctx.Err() == nil {
		begin := time.Now()
		err := m.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrPoolRefused) || errors.Is(err, ErrBackend) {
			return err
		}
		if time.Since(begin) > reconnectMax {
			wait = reconnectMin
		}
		m.log.Warn("havuz bağlantısı yok; yeniden bağlanılacak", "err", err, "bekleme", wait.String())
		if !sleep(ctx, wait) {
			return nil
		}
		wait = min(2*wait, reconnectMax)
	}
	return nil
}

// minerJob kazılan iştir; nil iş "bekle" demektir.
type minerJob struct {
	id     string
	height int64
	header [core.HeaderSize]byte
	target [32]byte
}

// session tek bir havuz bağlantısıdır.
type session struct {
	m      *Miner
	c      net.Conn
	prefix uint16

	job  atomic.Pointer[minerJob]
	wake chan struct{} // yeni iş geldi

	mu       sync.Mutex // yazma ve kimlikler
	nextID   uint64
	pending  map[uint64]struct{} // yanıtı beklenen paylar
	inflight chan struct{}
}

func (m *Miner) session(ctx context.Context) error {
	d := &net.Dialer{Timeout: dialTimeout}
	var nc net.Conn
	var err error
	if m.tls != nil {
		nc, err = (&tls.Dialer{NetDialer: d, Config: m.tls}).DialContext(ctx, "tcp", m.host)
	} else {
		nc, err = d.DialContext(ctx, "tcp", m.host)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer nc.Close()
	defer context.AfterFunc(ctx, func() { nc.Close() })()

	s := &session{m: m, c: nc, wake: make(chan struct{}, 1), pending: map[uint64]struct{}{},
		inflight: make(chan struct{}, maxInflight), nextID: 1}
	in := bufio.NewReaderSize(nc, maxServerLine)
	if err := s.login(in); err != nil {
		return err
	}
	m.log.Info("havuza bağlanıldı", "pool", m.cfg.URL, "address", m.cfg.Address, "worker", m.cfg.Worker)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel(nil)
	wg.Add(2)
	go func() { defer wg.Done(); cancel(s.readLoop(in)) }()
	go func() { defer wg.Done(); s.pingLoop(ctx) }()
	if err := s.mine(ctx); err != nil {
		return err
	}
	return context.Cause(ctx)
}

func (s *session) write(r *request) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	s.c.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = s.c.Write(append(line, '\n'))
	return err
}

func readMessage(in *bufio.Reader) (*serverMessage, error) {
	line, err := in.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	var m serverMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return nil, errPoolMessage
	}
	return &m, nil
}

// login girişi yapar ve nonce önekini alır. Yanıt ilk iletidir: iş girişten sonra gelir.
func (s *session) login(in *bufio.Reader) error {
	cfg := s.m.cfg
	if err := s.write(&request{ID: s.nextID, Method: methodLogin, Version: ProtocolVersion, Network: cfg.Params.Name,
		Address: cfg.Address, Worker: cfg.Worker, Agent: cfg.Agent, Hashrate: s.m.hashrate}); err != nil {
		return err
	}
	s.c.SetReadDeadline(time.Now().Add(dialTimeout))
	msg, err := readMessage(in)
	if err != nil {
		return err
	}
	var prefix [2]byte
	switch {
	case msg.ID != s.nextID:
		return errPoolMessage
	case msg.Error == errBusy || msg.Error == errInternal:
		return fmt.Errorf("havuz şu an giriş almıyor: %s", msg.Error)
	case !msg.OK:
		return fmt.Errorf("%w: %.40q", ErrPoolRefused, msg.Error)
	case !parseHex(prefix[:], msg.Prefix):
		return errPoolMessage
	}
	s.prefix = binary.BigEndian.Uint16(prefix[:])
	s.nextID++
	return nil
}

// readLoop sunucunun iletilerini okur; bağlantı bitince ya da ileti bozuksa hatayla döner.
func (s *session) readLoop(in *bufio.Reader) error {
	for {
		s.c.SetReadDeadline(time.Now().Add(serverIdle))
		msg, err := readMessage(in)
		if err != nil {
			return fmt.Errorf("havuz bağlantısı koptu: %w", err)
		}
		switch {
		case msg.ID != 0:
			s.reply(msg)
		case msg.Method == methodPause:
			s.m.log.Warn("havuz şu an iş vermiyor; bekleniyor")
			s.setJob(nil)
		case msg.Method == methodJob:
			j, err := parseJob(msg.Job)
			if err != nil {
				return err
			}
			s.setJob(j)
		default:
			return errPoolMessage
		}
	}
}

func parseJob(v *jobView) (*minerJob, error) {
	if v == nil || v.ID == "" || len(v.ID) > 64 || v.Height < 1 {
		return nil, errPoolMessage
	}
	j := &minerJob{id: v.ID, height: v.Height}
	var ok bool
	if j.header, ok = parseHeader(v.Header); !ok || !parseHex(j.target[:], v.Target) {
		return nil, errPoolMessage
	}
	if b := core.ParseHeader(j.header); b.Nonce != 0 || b.Index != v.Height {
		return nil, errPoolMessage
	}
	return j, nil
}

func (s *session) setJob(j *minerJob) {
	s.job.Store(j)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// reply bir payın yanıtını sayar; ping yanıtları kayıtlı değildir.
func (s *session) reply(msg *serverMessage) {
	s.mu.Lock()
	_, share := s.pending[msg.ID]
	delete(s.pending, msg.ID)
	s.mu.Unlock()
	if !share {
		return
	}
	<-s.inflight
	switch {
	case msg.OK:
		s.m.accepted.Add(1)
	case msg.Error == errStale:
		s.m.stale.Add(1)
	default:
		s.m.rejected.Add(1)
		s.m.log.Warn("havuz payı reddetti", "neden", fmt.Sprintf("%.40q", msg.Error))
	}
}

func (s *session) pingLoop(ctx context.Context) {
	last := time.Now()
	for sleep(ctx, pingInterval) {
		s.mu.Lock()
		s.nextID++
		err := s.write(&request{ID: s.nextID, Method: methodPing})
		s.mu.Unlock()
		if err != nil {
			s.c.Close() // okuma döngüsü oturumu bitirir
			return
		}
		if d := time.Since(last); d >= statsEvery {
			s.m.log.Info("kazım sürüyor", "hash_per_sn", float64(s.m.hashes.Swap(0))/d.Seconds(),
				"kabul", s.m.accepted.Load(), "bayat", s.m.stale.Load(), "ret", s.m.rejected.Load())
			last = time.Now()
		}
	}
}

// submit payı gönderir; yanıtı beklenen pay sayısı doluysa bekler.
func (s *session) submit(ctx context.Context, job string, nonce uint64) error {
	select {
	case s.inflight <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.pending[s.nextID] = struct{}{}
	return s.write(&request{ID: s.nextID, Method: methodSubmit, Job: job, Nonce: formatNonce(nonce)})
}

// mine oturum bitene kadar güncel işi tarar. Yeni iş turlar arasında (~0,1 sn) fark edilir. Arka uç bir
// turda en çok bir nonce döndürür: pay zorluğu tur başına bir paydan çok daha seyrek olduğundan (~10 sn'de
// bir) aynı turdaki ikinci payın kaybı küçüktür.
func (s *session) mine(ctx context.Context) error {
	be := s.m.cfg.Backend
	var active *minerJob
	var offset uint64
	for ctx.Err() == nil {
		j := s.job.Load()
		if j != nil && (active == nil || j.id != active.id) { // duraklamadan sonra aynı iş kaldığı yerden sürer
			offset = 0
		}
		if j != nil {
			active = j
		}
		count := be.RoundSize()
		if count == 0 {
			return fmt.Errorf("%w: tur boyu sıfır", ErrBackend)
		}
		count = min(count, 1<<nonceBits-offset)
		if j == nil || count == 0 { // iş yok ya da işin nonce aralığı bitti
			select {
			case <-ctx.Done():
			case <-s.wake:
			}
			continue
		}
		start := uint64(s.prefix)<<nonceBits | offset
		nonce, found, err := be.Scan(j.header, j.target, start, count)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrBackend, err)
		}
		offset += count
		s.m.hashes.Add(count)
		if !found {
			continue
		}
		if nonce-start >= count {
			return fmt.Errorf("%w: aralık dışı nonce", ErrBackend)
		}
		if err := s.submit(ctx, j.id, nonce); err != nil {
			return err
		}
	}
	return nil
}
