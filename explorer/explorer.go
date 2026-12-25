// Package explorer salt-okunur blok gezginidir: bir düğümün HTTP API'sini okur ve zinciri HTML
// sayfaları olarak gösterir (docs/GEZGIN.md). Anahtar tutmaz, işlem göndermez, düğümün durumunu
// değiştirmez.
//
// Gezgin bağlı olduğu düğüme güvenir: zinciri kendisi doğrulamaz. Düğümden gelen her yanıt sayfaya
// girmeden önce denetlenir (client.go) ve her metin html/template ile kaçışlanır.
package explorer

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
)

// HTTP sunucu sınırları. requestTimeout bir sayfanın bütün düğüm okumalarının toplam süresidir.
// writeTimeout ondan uzundur ki hata sayfası da yazılabilsin. readTimeout başlık süresi ile
// requestTimeout'un toplamından uzundur: net/http işleyici koşarken bağlantıyı okumayı sürdürür ve o
// okumanın süresi dolunca isteği, ziyaretçi bağlantıyı koparmış gibi iptal eder.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 25 * time.Second
	requestTimeout    = 15 * time.Second
	writeTimeout      = 20 * time.Second
	idleTimeout       = 60 * time.Second
	maxHeaderBytes    = 8 << 10

	// maxInFlight sayfa bütçesini kullanan sayfalarda aynı anda işlenen en çok istek sayısıdır; fazlası
	// beklemeden 503 alır. Ana sayfa ve durum sayfası bu sınırın dışındadır: ötekilerin seli onları
	// kapatmamalıdır, kendileri de tek önbellek kaydını bekler.
	maxInFlight = 256
	// maxQueryBytes sorgu dizgesinin, maxSearchBytes arama metninin en büyük boyudur.
	maxQueryBytes  = 512
	maxSearchBytes = 200
)

// Önbellek süreleri.
const (
	tipTTL   = 5 * time.Second  // uç, ağ durumu, son bloklar
	pageTTL  = 10 * time.Second // blok, işlem, hesap
	chainTTL = time.Minute      // düğümün genesis denetimi
)

const (
	blocksPerPage = 25
	homeBlocks    = 10
)

// Config gezginin ayarlarıdır.
type Config struct {
	Params        *core.Params
	NodeURL       string
	AllowInsecure bool // başka bilgisayardaki düğüme şifresiz http
	Log           *slog.Logger
}

// Server gezginin sayfalarını sunar.
type Server struct {
	params *core.Params
	node   *client
	cache  *cache
	tip    *budget
	pages  *budget
	slots  chan struct{}
	log    *slog.Logger
}

// New ayarları denetler ve gezgini kurar; düğüme bağlanmaz.
func New(cfg Config) (*Server, error) {
	return newServer(cfg, time.Now)
}

func newServer(cfg Config, now func() time.Time) (*Server, error) {
	if cfg.Params == nil || cfg.Params.GenesisHash == "" {
		return nil, core.ErrNoGenesis
	}
	node, err := newClient(cfg.NodeURL, cfg.AllowInsecure, cfg.Params)
	if err != nil {
		return nil, err
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		params: cfg.Params,
		node:   node,
		cache:  newCache(maxCacheEntries, now),
		tip:    newBudget(tipRate, tipBurst, now),
		pages:  newBudget(pageRate, pageBurst, now),
		slots:  make(chan struct{}, maxInFlight),
		log:    log.With("component", "explorer"),
	}, nil
}

// HTTPServer addr'de dinleyecek, süre ve boy sınırları konmuş sunucuyu döndürür.
func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// Handler gezginin yollarını döndürür.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.page(s.handleHome))
	mux.HandleFunc("/blocks", s.limited(s.page(s.handleBlocks)))
	mux.HandleFunc("/block/", s.limited(s.page(s.handleBlock)))
	mux.HandleFunc("/tx/", s.limited(s.page(s.handleTx)))
	mux.HandleFunc("/address/", s.limited(s.page(s.handleAddress)))
	mux.HandleFunc("/status", s.page(s.handleStatus))
	mux.HandleFunc("/search", s.limited(s.page(s.handleSearch)))
	mux.HandleFunc("/style.css", serveCSS)
	return s.guard(mux)
}

// guard her yanıta güvenlik başlıklarını koyar, yöntemi ve sorgu boyunu sınırlar ve isteğe toplam
// süre verir. Sayfalarda betik yoktur; içerik kuralı yalnızca gezginin
// kendi stil dosyasına ve arama formuna izin verir.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			s.renderError(w, nil, http.StatusMethodNotAllowed, "Yalnızca okuma", "Bu gezgin salt-okunurdur; yalnızca GET istekleri kabul edilir.")
			return
		}
		if len(r.URL.RawQuery) > maxQueryBytes {
			s.renderError(w, nil, http.StatusRequestURITooLong, "Adres çok uzun", "İstenen sayfanın adresi çok uzun.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// limited eşzamanlı istek sayısını maxInFlight ile sınırlar.
func (s *Server) limited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
			h(w, r)
		default:
			s.renderBusy(w, nil)
		}
	}
}

// cached değeri önbellekten ya da bütçeden cost jeton harcayan bir düğüm okumasından döndürür. Başarısız
// okuma burada, okuma başına bir kez günlüğe yazılır; bütçenin reddi yazılmaz. Günlüğün hızını böylece
// ziyaretçi sayısı değil istek bütçesi sınırlar.
func cached[T any](ctx context.Context, s *Server, b *budget, cost float64, ttl time.Duration, key string, fetch func(context.Context) (T, error)) (T, error) {
	v, err := s.cache.do(ctx, key, ttl, func(ctx context.Context) (any, error) {
		if err := b.wait(ctx, cost); err != nil {
			return nil, err
		}
		v, err := safely(ctx, func(ctx context.Context) (any, error) { return fetch(ctx) }) // panik de günlüğe girsin
		if err != nil && !errors.Is(err, errNotFound) {
			s.logNodeError(key, err)
		}
		return v, err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return v.(T), nil
}

// CheckChain düğümün gezginin ağında olduğunu denetler; yanlış ağda ErrWrongChain döner.
func (s *Server) CheckChain(ctx context.Context) error {
	_, err := cached(ctx, s, s.tip, costLight, chainTTL, "chain", func(ctx context.Context) (bool, error) {
		return true, s.node.checkChain(ctx)
	})
	return err
}

func (s *Server) miningInfo(ctx context.Context) (*miningInfo, error) {
	return cached(ctx, s, s.tip, costLight, tipTTL, "mininginfo", s.node.miningInfo)
}

// page sayfa işleyicisini sarar: önce düğümün ağını denetler, sonra her sayfada gösterilen alarm
// uyarısı için ağ durumunu okur. Durum okunamazsa sayfa yine sunulur, uyarı bunu söyler.
func (s *Server) page(h func(http.ResponseWriter, *http.Request, *miningInfo) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.CheckChain(r.Context()); err != nil {
			s.fail(w, r, nil, err)
			return
		}
		info, err := s.miningInfo(r.Context())
		if err != nil {
			info = nil
		}
		if err := h(w, r, info); err != nil {
			s.fail(w, r, info, err)
		}
	}
}

// userError ziyaretçinin isteğindeki hatadır; metni sayfada gösterilir ve girdinin kendisini içermez.
type userError struct {
	status      int
	title, text string
}

func (e *userError) Error() string { return e.title }

func badRequest(text string) error {
	return &userError{http.StatusBadRequest, "Geçersiz istek", text}
}

func notFound(text string) error {
	return &userError{http.StatusNotFound, "Bulunamadı", text}
}

// fail hatayı sayfaya çevirir. Düğümün metni ve bağlantı ayrıntısı sayfada yer almaz,
// yalnızca günlüktedir (cached).
func (s *Server) fail(w http.ResponseWriter, r *http.Request, info *miningInfo, err error) {
	var ue *userError
	switch {
	case errors.As(err, &ue):
		s.renderError(w, info, ue.status, ue.title, ue.text)
	case errors.Is(err, errNotFound):
		s.renderError(w, info, http.StatusNotFound, "Bulunamadı", "Aranan kayıt düğümün ana zincirinde yok.")
	case r.Context().Err() == context.Canceled:
		// Ziyaretçi bağlantıyı kopardı; yazılacak kimse yok.
	case errors.Is(err, errBusy):
		s.renderBusy(w, info)
	case errors.Is(err, ErrWrongChain):
		s.renderError(w, nil, http.StatusBadGateway, "Düğüm başka bir ağda", "Gezginin bağlı olduğu düğüm "+s.params.Name+" ağında değil. Veri gösterilmiyor.")
	default:
		s.renderError(w, info, http.StatusBadGateway, "Düğümden okunamadı", "Gezginin bağlı olduğu düğüme ulaşılamadı ya da yanıtı geçerli değil. Biraz sonra yeniden deneyin.")
	}
}

// logNodeError düğüm hatasını yazar. kind okumanın önbellek anahtarıdır; yalnızca türü yazılır, ziyaretçinin
// ne aradığı değil. Düğümün hata metni olduğu gibi (temizlenmiş) girer.
func (s *Server) logNodeError(key string, err error) {
	kind, _, _ := strings.Cut(key, ":")
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // url.Error sorulan adresi ya da kimliği taşıyan bağlantıyı içerir
	}
	s.log.Warn("düğüm okuması başarısız", "read", kind, "err", err)
}

// latestHeaders son blokların başlıklarını okur (en çok blocksPerPage, yükseklik sırasıyla).
func (s *Server) latestHeaders(ctx context.Context, info *miningInfo) (*headerPage, error) {
	from := max(0, info.TipHeight-blocksPerPage+1)
	return cached(ctx, s, s.tip, costLight, tipTTL, "latest:"+strconv.FormatInt(from, 10), func(ctx context.Context) (*headerPage, error) {
		pg, err := s.node.headers(ctx, from, blocksPerPage)
		if err == nil && len(pg.Headers) == 0 {
			return nil, badResponse("ağ durumunun bildirdiği uçta blok yok")
		}
		return pg, err
	})
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request, info *miningInfo) error {
	if r.URL.Path != "/" {
		return notFound("Böyle bir sayfa yok.")
	}
	if info == nil {
		return errors.New("ağ durumu okunamadı")
	}
	pg, err := s.latestHeaders(r.Context(), info)
	if err != nil {
		return err
	}
	rows := newestFirst(pg.Headers)
	s.render(w, "home", http.StatusOK, info, "Son bloklar", homeView{Info: info, Blocks: rows[:min(len(rows), homeBlocks)]})
	return nil
}

func (s *Server) handleBlocks(w http.ResponseWriter, r *http.Request, info *miningInfo) error {
	text := r.URL.Query().Get("before")
	if text == "" {
		if info == nil {
			return errors.New("ağ durumu okunamadı")
		}
		pg, err := s.latestHeaders(r.Context(), info)
		if err != nil {
			return err
		}
		s.renderBlocks(w, info, pg)
		return nil
	}
	before, ok := parseHeight(text)
	if !ok || before < 1 {
		return badRequest("before parametresi bir blok yüksekliği olmalı.")
	}
	from := max(0, before-blocksPerPage)
	count := int(before - from)
	key := "headers:" + strconv.FormatInt(from, 10) + ":" + strconv.Itoa(count)
	pg, err := cached(r.Context(), s, s.pages, costLight, pageTTL, key, func(ctx context.Context) (*headerPage, error) {
		return s.node.headers(ctx, from, count)
	})
	if err != nil {
		return err
	}
	if len(pg.Headers) == 0 {
		return notFound("Zincir henüz bu yüksekliğe ulaşmadı.")
	}
	s.renderBlocks(w, info, pg)
	return nil
}

func (s *Server) renderBlocks(w http.ResponseWriter, info *miningInfo, pg *headerPage) {
	v := blocksView{Blocks: newestFirst(pg.Headers)}
	if n := len(pg.Headers); n > 0 {
		lowest, highest := pg.Headers[0].Index, pg.Headers[n-1].Index
		v.Older = lowest // 0 ise daha eskisi yok
		if highest < pg.TipHeight {
			v.HasNewer = true
			if highest+blocksPerPage < pg.TipHeight {
				v.Newer = highest + blocksPerPage + 1
			}
		}
	}
	s.render(w, "blocks", http.StatusOK, info, "Bloklar", v)
}

func (s *Server) handleBlock(w http.ResponseWriter, r *http.Request, info *miningInfo) error {
	ref := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/block/"))
	hash, height := "", int64(0)
	if core.IsHashHex(ref) {
		hash = ref
	} else if h, ok := parseHeight(ref); ok {
		height = h
	} else {
		return badRequest("Blok, yüksekliğiyle ya da 64 haneli özetiyle istenir.")
	}
	offset := 0
	if text := r.URL.Query().Get("offset"); text != "" {
		n, ok := parseHeight(text)
		if !ok || n > core.MaxTxPerBlock || n%blockTxPage != 0 {
			return badRequest("offset parametresi geçersiz.")
		}
		offset = int(n)
	}
	key := "block:" + hash + ":" + strconv.FormatInt(height, 10) + ":" + strconv.Itoa(offset)
	b, err := cached(r.Context(), s, s.pages, costBody, pageTTL, key, func(ctx context.Context) (*blockInfo, error) {
		return s.node.block(ctx, hash, height, offset)
	})
	if errors.Is(err, errNotFound) {
		return notFound("Bu blok düğümün ana zincirinde yok: zincir bu yüksekliğe henüz ulaşmamış ya da blok ana zincir dışında kalmış olabilir.")
	}
	if err != nil {
		return err
	}
	if offset > 0 && len(b.Txs) == 0 {
		return notFound("Blokta bu kadar işlem yok.")
	}
	v := blockView{Block: b, First: offset + 1, Last: offset + len(b.Txs), HasNext: offset+len(b.Txs) < b.TxCount,
		Next: offset + blockTxPage, HasPrev: offset > 0, Prev: max(0, offset-blockTxPage)}
	if b.Header.Hash == s.params.GenesisHash {
		v.GenesisMessage = s.params.GenesisMessage
	}
	s.render(w, "block", http.StatusOK, info, "Blok "+strconv.FormatInt(b.Header.Index, 10), v)
	return nil
}

// noPendingNote işlem bulunamadığında gösterilir: düğümün API'si havuzdaki işlemleri vermez.
const noPendingNote = "Bu işlem düğümün ana zincirinde yok. Henüz bir bloğa girmemiş (bekleyen) işlemler bu gezginde görünmez; yeni gönderdiyseniz biraz sonra yeniden bakın."

func (s *Server) transaction(ctx context.Context, id string) (*chainTx, error) {
	return cached(ctx, s, s.pages, costBody, pageTTL, "tx:"+id, func(ctx context.Context) (*chainTx, error) {
		return s.node.transaction(ctx, id)
	})
}

func (s *Server) handleTx(w http.ResponseWriter, r *http.Request, info *miningInfo) error {
	id := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/tx/"))
	if !core.IsHashHex(id) {
		return badRequest("İşlem kimliği 64 onaltılık hanedir.")
	}
	t, err := s.transaction(r.Context(), id)
	if errors.Is(err, errNotFound) {
		return notFound(noPendingNote)
	}
	if err != nil {
		return err
	}
	s.render(w, "tx", http.StatusOK, info, "İşlem", t)
	return nil
}

func (s *Server) handleAddress(w http.ResponseWriter, r *http.Request, info *miningInfo) error {
	addr, err := s.parseAddress(strings.TrimPrefix(r.URL.Path, "/address/"))
	if err != nil {
		return err
	}
	before := ""
	if text := r.URL.Query().Get("before"); text != "" {
		height, index, err := core.ParseAddrCursor(text)
		if err != nil {
			return badRequest("before parametresi geçersiz.")
		}
		before = core.FormatAddrCursor(height, index)
	}
	b, err := cached(r.Context(), s, s.pages, costLight, pageTTL, "balance:"+string(addr), func(ctx context.Context) (*balance, error) {
		return s.node.balance(ctx, addr)
	})
	if err != nil {
		return err
	}
	h, err := cached(r.Context(), s, s.pages, costLight, pageTTL, "history:"+string(addr)+":"+before, func(ctx context.Context) (*history, error) {
		return s.node.history(ctx, addr, before)
	})
	if err != nil {
		return err
	}
	s.render(w, "address", http.StatusOK, info, "Hesap", addressView{Address: string(addr), Balance: b, History: h,
		Paged: before != "", Moved: b.TipHash != h.TipHash})
	return nil
}

// parseAddress metni gezginin ağının adresi olarak çözer ve kanonik yazımını döndürür.
func (s *Server) parseAddress(text string) (address.Address, error) {
	if _, err := address.Decode(s.params.Name, text); errors.Is(err, address.ErrWrongNetwork) {
		return "", badRequest("Bu adres başka bir ağa ait. Gezgin " + s.params.Name + " ağını gösteriyor.")
	}
	addr, ok := canonicalAddress(s.params.Name, text)
	if !ok {
		return "", badRequest("Bu, " + s.params.Name + " ağının geçerli bir adresi değil. Yazımını denetleyin.")
	}
	return addr, nil
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request, info *miningInfo) error {
	if info == nil {
		return errors.New("ağ durumu okunamadı")
	}
	s.render(w, "status", http.StatusOK, info, "Ağ durumu", statusView{Info: info, GenesisHash: s.params.GenesisHash})
	return nil
}

// handleSearch aranan metni türüne göre sayfasına yönlendirir. Yönlendirme yolu yalnızca denetlenmiş
// ve kanonik yazılmış değerlerden kurulur. 64 hane önce özet sayılır: bir özet yalnızca rakamlardan
// oluşabilir.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request, _ *miningInfo) error {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		return badRequest("Aramak için bir blok yüksekliği, blok özeti, işlem kimliği ya da adres yazın.")
	}
	if len(q) > maxSearchBytes {
		return badRequest("Aranan metin çok uzun.")
	}
	if hash := strings.ToLower(q); core.IsHashHex(hash) {
		return s.searchHash(w, r, hash)
	}
	if height, ok := parseHeight(q); ok {
		redirect(w, r, "/block/"+strconv.FormatInt(height, 10))
		return nil
	}
	prefix, err := address.Prefix(s.params.Name)
	if err != nil {
		return err
	}
	if len(q) < len(prefix)+20 {
		return badRequest("Aranan metin bir blok yüksekliği, 64 haneli blok özeti ya da işlem kimliği veya adres (" + prefix + "1...) değil.")
	}
	addr, err := s.parseAddress(q)
	if err != nil {
		return err
	}
	redirect(w, r, "/address/"+string(addr))
	return nil
}

func (s *Server) searchHash(w http.ResponseWriter, r *http.Request, hash string) error {
	_, err := cached(r.Context(), s, s.pages, costLight, pageTTL, "header:"+hash, func(ctx context.Context) (*core.BlockHeader, error) {
		return s.node.header(ctx, hash)
	})
	if err == nil {
		redirect(w, r, "/block/"+hash)
		return nil
	}
	if !errors.Is(err, errNotFound) {
		return err
	}
	if _, err := s.transaction(r.Context(), hash); errors.Is(err, errNotFound) {
		return notFound("Bu özette bir blok ya da işlem düğümün ana zincirinde yok. Henüz bir bloğa girmemiş (bekleyen) işlemler bu gezginde görünmez.")
	} else if err != nil {
		return err
	}
	redirect(w, r, "/tx/"+hash)
	return nil
}

func redirect(w http.ResponseWriter, r *http.Request, path string) {
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// parseHeight yalnızca ondalık rakamlardan oluşan (işaretsiz, en çok 18 hane) bir sayıyı çözer.
func parseHeight(s string) (int64, bool) {
	if s == "" || len(s) > 18 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// newestFirst başlıkları yeniden eskiye sıralı yeni bir dilime koyar (önbellekteki dilim değişmez).
func newestFirst(headers []core.BlockHeader) []core.BlockHeader {
	out := make([]core.BlockHeader, 0, len(headers))
	for i := len(headers) - 1; i >= 0; i-- {
		out = append(out, headers[i])
	}
	return out
}

// render sayfayı önce belleğe yazar: şablon hatası yarım bir 200 sayfası bırakmaz.
func (s *Server) render(w http.ResponseWriter, name string, status int, info *miningInfo, title string, data any) {
	var buf bytes.Buffer
	v := layoutView{Title: title, Network: s.params.Name, Data: data}
	if info != nil || status == http.StatusOK { // hata sayfasında onay sayısı yoktur, durum bilinmese de olur
		v.Alarms = alarms(info)
	}
	if err := templates[name].ExecuteTemplate(&buf, "layout", v); err != nil {
		s.log.Error("sayfa yazılamadı", "page", name, "err", err)
		http.Error(w, "iç hata", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	if status == http.StatusOK {
		h.Set("Cache-Control", "public, max-age=5")
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes()) // ziyaretçi bağlantıyı kopardıysa yapılacak bir şey yok
}

func (s *Server) renderError(w http.ResponseWriter, info *miningInfo, status int, title, text string) {
	s.render(w, "error", status, info, title, errorView{Text: text})
}

func (s *Server) renderBusy(w http.ResponseWriter, info *miningInfo) {
	w.Header().Set("Retry-After", "5")
	s.renderError(w, info, http.StatusServiceUnavailable, "Şu an yoğun", "Gezgin düğüme saniyede sınırlı sayıda istek yapar ve sınır şu an dolu. Birkaç saniye sonra yeniden deneyin.")
}
