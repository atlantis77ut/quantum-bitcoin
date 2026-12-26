package network

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/workapi"
)

// Kazım arayüzü (docs/HAVUZ.md): düğümün dışındaki bir yazılıma (havuz sunucusu) iş verir ve bulunan
// bloğu alır. Borsa API'sinden (api.go) ayrı bir adreste dinler, varsayılan olarak kapalıdır ve her
// istekte erişim anahtarı ister. Düğüm politikasıdır, uzlaşma kuralı değildir:
//
//   - İstemci yalnızca iş kimliği ve nonce gönderir; blok gövdesi düğümde kalır, dışarıdan gövde
//     kabul edilmez. Blok zincire düğümün kendi kazımıyla aynı yoldan (core.SubmitBlock) girer.
//   - Ödülün adresi düğümde ayarlanır: anahtarı ele geçiren biri ödülü kendine yönlendiremez.
//   - İş, düğümün kendi kazıcısının (miner.go) kazmadığı durumlarda verilmez: en az zincir işinin
//     altında, kazım duraklatılmışken (core/behind.go), damga yerel saatin çok ilerisindeyken.
//     Duraklatılmışken blok da alınmaz: dış kazıcıda iş turlar arasında bırakılmadığından yarış
//     penceresi bir turla sınırlı değildir.
const (
	// workRefresh aynı uçta işin yenilenme aralığıdır: zaman damgası ve havuzdaki işlemler tazelenir.
	workRefresh = 30 * time.Second
	// workHold GET /work isteğinin yeni iş için en uzun bekletilmesidir.
	workHold = 25 * time.Second
	// maxWorks saklanan işlerin üst sınırıdır; en eskisi atılır.
	maxWorks = 16
	// maxWorkWaiters aynı anda bekletilen GET /work isteğidir.
	maxWorkWaiters = 16

	maxSubmitBytes = 1 << 10

	// Arayüzün istemci IP'si başına oran sınırı. Anahtarı doğru istekler ayrı kovadan harcar: aynı
	// adresteki yetkisiz bir süreç (varsayılan kurulumda herkes 127.0.0.1'dir) havuzun kotasını tüketemez.
	miningRatePerSec = 100
	miningRateBurst  = 200
)

var (
	// ErrMiningAPIPlain kazım arayüzü TLS'siz yalnızca bu bilgisayarda dinler.
	ErrMiningAPIPlain = errors.New("kazım arayüzü şifresiz yalnızca yerel adreste (127.0.0.1) dinler; dışarıya açmak için TLS sertifikası verin")

	errNotSynced = errors.New("düğüm senkronize değil")
)

// extWork dışarıya verilen iştir. block kazılacak bloktur (nonce sıfır) ve değiştirilmez.
type extWork struct {
	view   workapi.Work
	block  *core.Block
	parent string
	made   time.Time
	mined  string // bu işten zincire eklenen bloğun özeti (MiningAPI.mu ile)
}

// MiningAPI kazım arayüzünün sunucusudur.
type MiningAPI struct {
	ps      *P2PServer
	miner   *Miner // bulunan bloğun yayımı ve kabul denetimi
	account string
	token   [sha256.Size]byte
	view    workapi.Work // ağın ve ödül adresinin değişmeyen alanları

	refresh, hold time.Duration // testler küçültür

	buildMu  sync.Mutex // işler tek tek kurulur
	submitMu sync.Mutex // bloklar tek tek eklenir; yinelenen gönderim ilkinin sonucunu görür
	mu       sync.Mutex
	works    []*extWork // eskiden yeniye, en çok maxWorks

	waiters  chan struct{}
	limiter  *ipRateLimiter // anahtarı eksik ya da yanlış istekler
	known    *ipRateLimiter // anahtarı doğru istekler
	quit     chan struct{}
	quitOnce sync.Once
	server   *http.Server
	tls      bool
	log      *slog.Logger
}

// NewMiningAPI ödülü account hesabına giden, token ile korunan kazım arayüzünü kurar.
func NewMiningAPI(ps *P2PServer, account, token string) (*MiningAPI, error) {
	if err := workapi.CheckToken(token); err != nil {
		return nil, err
	}
	miner, err := NewMiner(ps, account)
	if err != nil {
		return nil, err
	}
	name, genesis := ps.Blockchain.Network()
	addr, err := address.Encode(name, account)
	if err != nil {
		return nil, err
	}
	m := &MiningAPI{
		ps: ps, miner: miner, account: account, token: sha256.Sum256([]byte(token)),
		view:    workapi.Work{Network: name, GenesisHash: genesis, Address: string(addr)},
		refresh: workRefresh, hold: workHold,
		waiters: make(chan struct{}, maxWorkWaiters),
		limiter: newIPRateLimiter(miningRatePerSec, miningRateBurst),
		known:   newIPRateLimiter(miningRatePerSec, miningRateBurst),
		quit:    make(chan struct{}),
		log:     slog.Default().With("component", "mining-api"),
	}
	m.server = &http.Server{
		Handler:           m.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      workHold + writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS13},
	}
	return m, nil
}

// Listen adresi açar. TLS verilmediyse yalnızca yerel adres kabul edilir; denetim yazılan ada değil
// açılan adrese bakar (":9101" bütün arayüzlerdir ve reddedilir).
func (m *MiningAPI) Listen(addr, certFile, keyFile string) (net.Listener, error) {
	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("kazım arayüzünün TLS sertifikası ve anahtarı birlikte verilmeli")
	}
	if certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("kazım arayüzünün sertifikası okunamadı: %w", err)
		}
		m.server.TLSConfig.Certificates = []tls.Certificate{cert}
		m.tls = true
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if tcp, ok := ln.Addr().(*net.TCPAddr); !m.tls && (!ok || !tcp.IP.IsLoopback()) {
		ln.Close()
		return nil, ErrMiningAPIPlain
	}
	return ln, nil
}

// Serve Shutdown çağrılana kadar ln'de sunar.
func (m *MiningAPI) Serve(ln net.Listener) error {
	m.log.Info("kazım arayüzü açıldı", "addr", ln.Addr().String(), "tls", m.tls, "odul_adresi", m.view.Address)
	var err error
	if m.tls {
		err = m.server.ServeTLS(ln, "", "")
	} else {
		err = m.server.Serve(ln)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown bekleyen istekleri uyandırır ve sunucuyu kapatır.
func (m *MiningAPI) Shutdown(ctx context.Context) error {
	m.quitOnce.Do(func() { close(m.quit) })
	return m.server.Shutdown(ctx)
}

// Handler arayüzün rotalarıdır. Her istek anahtar denetiminden ve oran sınırından geçer; gövde ve yol
// ancak ondan sonra okunur.
func (m *MiningAPI) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(workapi.PathWork, m.handleWork)
	mux.HandleFunc(workapi.PathSubmit, postOnly(m.handleSubmit))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}
		ok, limiter := m.authorized(r), m.limiter
		if ok {
			limiter = m.known
		}
		if !limiter.allowHost(ip) {
			miningError(w, http.StatusTooManyRequests, "çok fazla istek")
			return
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			miningError(w, http.StatusUnauthorized, "erişim anahtarı eksik ya da yanlış")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// authorized Authorization başlığındaki anahtarı sabit sürede karşılaştırır.
func (m *MiningAPI) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	token, ok := strings.CutPrefix(values[0], "Bearer ")
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], m.token[:]) == 1 && ok
}

func miningError(w http.ResponseWriter, status int, text string) {
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	writeJSON(w, status, map[string]string{"error": text})
}

// gate düğümün şu an kazım yapmama nedenidir; miner.go'daki döngüyle aynı koşullar.
func (m *MiningAPI) gate() error {
	if m.ps.Blockchain.BelowMinChainWork() {
		return errNotSynced
	}
	if m.ps.Blockchain.MiningPaused() {
		return core.ErrMiningPaused
	}
	return nil
}

// currentWork ucun üstündeki işi döndürür. Şablon yalnızca uç değişince ya da iş refresh'ten eskiyince
// kurulur: kurulması bütün işlemlerin imzalarını yeniden doğrular, istek sayısıyla artmamalıdır.
func (m *MiningAPI) currentWork() (*extWork, error) {
	if err := m.gate(); err != nil {
		return nil, err
	}
	m.buildMu.Lock()
	defer m.buildMu.Unlock()
	bc := m.ps.Blockchain
	if w := m.latest(); w != nil && w.parent == bc.TipHash() && time.Since(w.made) < m.refresh {
		return w, nil
	}
	txs, err := m.ps.Mempool.Select(core.MaxTxPerBlock)
	if err != nil {
		m.log.Error("havuzdan işlem seçilemedi; iş yalnızca coinbase taşıyor", "err", err)
		txs = nil
	}
	t, err := bc.NewTemplate(txs, m.account)
	if err != nil {
		return nil, err
	}
	hdr, err := t.Block.HeaderBytes()
	if err != nil {
		return nil, err
	}
	id := sha256.Sum256(hdr[:])
	w := &extWork{view: m.view, block: t.Block, parent: t.Block.PrevHash, made: time.Now()}
	w.view.ID = hex.EncodeToString(id[:16])
	w.view.Height = t.Block.Index
	w.view.Header = hex.EncodeToString(hdr[:])
	w.view.TxCount = len(t.Block.Transactions)
	w.view.Reward = t.Block.Transactions[0].Amount

	m.mu.Lock()
	defer m.mu.Unlock()
	if n := len(m.works); n > 0 && m.works[n-1].view.ID == w.view.ID {
		m.works[n-1].made = w.made // aynı saniyede, aynı işlemlerle kurulan aynı iş
		return m.works[n-1], nil
	}
	if len(m.works) == maxWorks {
		m.works = append(m.works[:0:0], m.works[1:]...)
	}
	m.works = append(m.works, w)
	return w, nil
}

func (m *MiningAPI) latest() *extWork {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.works) == 0 {
		return nil
	}
	return m.works[len(m.works)-1]
}

// find verilmiş işi ve ondan zincire eklenmiş bloğun özetini (yoksa boş) döndürür.
func (m *MiningAPI) find(id string) (w *extWork, mined string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.works {
		if w.view.ID == id {
			return w, w.mined
		}
	}
	return nil, ""
}

// handleWork kazılacak işi verir. known verilmişse iş ondan farklı olana ya da bekletme süresi dolana
// kadar bekler; süre dolunca iş aynı olsa da döner.
func (m *MiningAPI) handleWork(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		miningError(w, http.StatusMethodNotAllowed, "yalnızca GET")
		return
	}
	known := r.URL.Query().Get("known")
	select {
	case m.waiters <- struct{}{}:
		defer func() { <-m.waiters }()
	default:
		miningError(w, http.StatusServiceUnavailable, "bekleyen istek sayısı dolu")
		return
	}
	hold := time.NewTimer(m.hold)
	defer hold.Stop()
	recheck := time.NewTicker(tipWaitRecheck)
	defer recheck.Stop()
	for expired := false; ; {
		changed, _ := m.ps.tipSignal() // kanal uç okunmadan önce alınır: arada değişen uç kaçmaz
		work, err := m.currentWork()
		if err != nil {
			m.workError(w, err)
			return
		}
		if work.view.ID != known || expired {
			writeJSON(w, http.StatusOK, work.view)
			return
		}
		select {
		case <-changed:
		case <-recheck.C:
		case <-hold.C:
			expired = true
		case <-r.Context().Done():
			return
		case <-m.quit:
			miningError(w, http.StatusServiceUnavailable, "düğüm kapanıyor")
			return
		}
	}
}

// workError iş verilememesinin yanıtıdır: beklenen nedenler 503, gerisi 500 (ayrıntı günlükte).
func (m *MiningAPI) workError(w http.ResponseWriter, err error) {
	for _, e := range []error{errNotSynced, core.ErrMiningPaused, core.ErrMinerTimeAhead} {
		if errors.Is(err, e) {
			miningError(w, http.StatusServiceUnavailable, e.Error())
			return
		}
	}
	m.log.Error("dış kazıcı için iş kurulamadı", "err", err)
	miningError(w, http.StatusInternalServerError, "iç hata")
}

// handleSubmit bulunan nonce'u işin bloğuna yazar ve bloğu zincire ekler. Ucuz retler önce gelir: gövde
// biçimi, bilinmeyen iş, kazım durumu; ardından core.SubmitBlock (bayatlık → ... → PoW → gövde).
// Aynı bloğun ikinci gönderimi (yanıtı kaybolan istek) ilkinin yanıtını alır.
func (m *MiningAPI) handleSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSubmitBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in workapi.Submit
	if err := dec.Decode(&in); err != nil {
		miningError(w, http.StatusBadRequest, "geçersiz gövde")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		miningError(w, http.StatusBadRequest, "gövdede tek nesne olmalı")
		return
	}
	nonce, ok := parseNonce(in.Nonce)
	if !ok {
		miningError(w, http.StatusBadRequest, "nonce 16 küçük harf hex olmalı")
		return
	}
	m.submitMu.Lock()
	b, result := m.submit(w, in.ID, nonce)
	m.submitMu.Unlock()
	if b != nil {
		m.miner.announce(b, m.quit)
	}
	if result != nil {
		writeJSON(w, http.StatusOK, result)
	}
}

// submit nonce'u verilen işin bloğunu zincire ekler; submitMu tutulurken çağrılır. Zincire şimdi giren
// bloğu ve başarı yanıtını döndürür; hata yanıtını kendisi yazar (ikisi de nil). Daha önce kabul edilen
// aynı gönderimde yalnızca yanıt döner.
func (m *MiningAPI) submit(w http.ResponseWriter, id string, nonce uint64) (*core.Block, *workapi.Result) {
	work, mined := m.find(id)
	if work == nil {
		miningError(w, http.StatusNotFound, "bilinmeyen ya da çok eski iş")
		return nil, nil
	}
	b := *work.block // iş değişmez; işlemler paylaşılır ve yalnızca okunur
	b.Nonce = nonce
	b.Hash = b.CalculateHash()
	if mined != "" && mined == b.Hash {
		return nil, &workapi.Result{Hash: b.Hash, Height: b.Index}
	}
	if err := m.gate(); err != nil {
		m.workError(w, err)
		return nil, nil
	}
	err := m.ps.Blockchain.SubmitBlock(&b)
	switch {
	case errors.Is(err, core.ErrStaleTemplate):
		miningError(w, http.StatusConflict, "iş bayat: zincirin ucu değişti")
		return nil, nil
	case errors.Is(err, core.ErrInsufficientPoW):
		miningError(w, http.StatusUnprocessableEntity, "nonce hedefi karşılamıyor")
		return nil, nil
	case err != nil:
		m.log.Error("dışarıda kazılan blok zincire eklenemedi", "index", b.Index, "hash", b.Hash, "err", err)
		miningError(w, http.StatusInternalServerError, "blok zincire eklenemedi")
		return nil, nil
	}
	m.mu.Lock()
	work.mined = b.Hash
	m.mu.Unlock()
	return &b, &workapi.Result{Hash: b.Hash, Height: b.Index}
}

// parseNonce 16 küçük harf hex karakteri nonce'a çevirir.
func parseNonce(s string) (uint64, bool) {
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 8 || strings.ToLower(s) != s {
		return 0, false
	}
	return binary.BigEndian.Uint64(raw), true
}
