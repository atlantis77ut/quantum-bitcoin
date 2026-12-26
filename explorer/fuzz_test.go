package explorer

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/apitx"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
	"quantum-bitcoin/network"
)

// Gezginin güvenilmeyen iki girdisinin fuzz hedefleri (docs/TESTNET.md "Sınama"): ziyaretçinin adres satırı
// (FuzzRequest) ve düğümün yanıtları (FuzzNodeResponse). İkisinde de sayfanın etiketleri şablonlarınkiyle
// sınırlıdır (checkPage): girdi kaçışlanmadan girerse yeni bir etiket, öznitelik ya da dış bağlantı doğar.

// fuzzSite sabit bir regtest zincirinin gerçek API'sidir: 8 blok, 6. blokta alice'ten bob'a bir ödeme.
// Anahtarlar ve damgalar sabittir: fuzz işçileri ayrı süreçlerdir, tohumlardaki özetler hepsinde tutmalıdır.
type fuzzSite struct {
	bc         *core.Blockchain
	alice, bob address.Address
	paid       core.Transaction

	mu    sync.Mutex
	saved map[string]*httptest.ResponseRecorder // API yanıtları (zincir değişmez)
}

func newFuzzSite(f *testing.F) *fuzzSite {
	f.Helper()
	old := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	f.Cleanup(func() { slog.SetDefault(old) })
	p := core.RegtestParams
	c := &fuzzSite{saved: map[string]*httptest.ResponseRecorder{}}
	key := func(seed byte) (*mldsa.PrivateKey, string, address.Address) {
		priv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), bytes.Repeat([]byte{seed}, 32))
		if err != nil {
			f.Fatal(err)
		}
		id := crypto.AccountIDFromPublicKey(priv.PublicKey().Bytes())
		a, err := address.Encode(p.Name, id)
		if err != nil {
			f.Fatal(err)
		}
		return priv, id, a
	}
	priv, alice, aliceAddr := key(1)
	_, bob, bobAddr := key(2)
	_, miner, _ := key(3)
	c.alice, c.bob = aliceAddr, bobAddr
	c.paid = core.Transaction{Sender: alice, Receiver: bob, Amount: payAmount, Fee: payFee, ExpiryHeight: 1000, Nonce: 1,
		PublicKey: priv.PublicKey().Bytes()}
	domain, err := p.SigDomain()
	if err != nil {
		f.Fatal(err)
	}
	if c.paid.Signature, err = priv.SignDeterministic(c.paid.SigningBytes(domain), nil); err != nil {
		f.Fatal(err)
	}
	if c.bc, err = core.NewBlockchain(f.TempDir(), p); err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { c.bc.Close() })
	for h := int64(1); h <= 8; h++ {
		cb := core.Transaction{Sender: core.CoinbaseSender, Receiver: miner, IsCoinbase: true, Nonce: uint64(h),
			Amount: core.BlockSubsidy(h, p), Commitment: make([]byte, core.CoinbaseCommitmentSize)}
		tip := c.bc.TipHeader()
		b := &core.Block{Index: h, Timestamp: tip.Timestamp + p.TargetSpacing, PrevHash: tip.Hash}
		switch h {
		case 1:
			cb.Receiver = alice
		case 6:
			cb.Amount += c.paid.Fee
			b.Transactions = []core.Transaction{c.paid}
		}
		b.Transactions = append([]core.Transaction{cb}, b.Transactions...)
		if err := b.MineBlock(p, p.Bits); err != nil {
			f.Fatal(err)
		}
		if err := c.bc.AcceptBlock(b); err != nil {
			f.Fatal(err)
		}
	}
	return c
}

// read düğümün pathQuery'ye verdiği gerçek yanıttır.
func (c *fuzzSite) read(u *url.URL) *httptest.ResponseRecorder {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := u.RequestURI()
	if rec := c.saved[key]; rec != nil {
		return rec
	}
	api := network.NewAPIServer(":0", c.bc)
	api.Mempool = core.NewMempool(c.bc)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.URL = u
	rec := httptest.NewRecorder()
	api.Handler().ServeHTTP(rec, req)
	if len(c.saved) < 1000 {
		c.saved[key] = rec
	}
	return rec
}

// hostileNode düğüme giden istekleri ağ kullanmadan yanıtlar; api yolunun yanıtı status ve body'dir. Gezginin
// genesis denetimi hep gerçek yanıtı alır.
type hostileNode struct {
	site   *fuzzSite
	api    string
	status int
	body   []byte
}

func (n *hostileNode) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := n.status, n.body
	if r.URL.Path != n.api || r.URL.RawQuery == "count=1&from=0" {
		rec := n.site.read(r.URL)
		status, body = rec.Code, rec.Body.Bytes()
	}
	return &http.Response{StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
}

// lockedLog gezginin günlüğüdür; okumalar ayrı goroutine'de yazar.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// visit sayfayı istek bütçesi dolmayan yeni bir gezginle açar ve sayfayı denetler.
func visit(t *testing.T, node *hostileNode, u *url.URL) *httptest.ResponseRecorder {
	t.Helper()
	log := &lockedLog{}
	s, err := New(Config{Params: core.RegtestParams, NodeURL: DefaultNode, Log: slog.New(slog.NewTextHandler(log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	s.node.hc.Transport = node
	s.tip, s.pages = newBudget(1e6, 1e6, time.Now), newBudget(1e6, 1e6, time.Now)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.URL, req.RequestURI = u, u.RequestURI()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	// Okuma sırasındaki panik yakalanıp günlüğe yazılır (safely); sayfa 502 olur ve panik görünmez kalır.
	if out := log.String(); strings.Contains(out, "panik") || strings.Contains(out, "sayfa yazılamadı") {
		t.Fatalf("%s: iç hata\n%s", u, out)
	}
	checkPage(t, rec)
	return rec
}

var (
	pageTag  = regexp.MustCompile(`^</?([a-z][a-z0-9]*)((?: +[a-z-]+(?:="[^"<>]*")?)*) *>`)
	pageAttr = regexp.MustCompile(`([a-z-]+)(?:="([^"]*)")?`)

	pageTags = strings.Fields(`a body button code dd div dl dt footer form h1 h2 head header html input label link main meta nav p
		span table tbody td th thead time title tr`)
	pageAttrs = strings.Fields(`action autocomplete charset class content datetime for href id lang maxlength method name
		placeholder rel role spellcheck title type value`)
)

// checkPage sayfada yalnızca şablonların etiket ve özniteliklerinin bulunduğunu ve bütün bağlantıların
// gezginin kendi yollarına gittiğini sınar.
func checkPage(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if loc := rec.Header().Get("Location"); loc != "" && !localPath(loc) {
		t.Fatalf("dışarıya yönlendirme: %q", loc)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		return
	}
	body := strings.TrimPrefix(rec.Body.String(), "<!DOCTYPE html>")
	for rest := body; ; {
		i := strings.IndexByte(rest, '<')
		if i < 0 {
			return
		}
		rest = rest[i:]
		m := pageTag.FindStringSubmatch(rest)
		if m == nil || !slices.Contains(pageTags, m[1]) {
			t.Fatalf("şablonda olmayan etiket: %.80q", rest)
		}
		for _, a := range pageAttr.FindAllStringSubmatch(m[2], -1) {
			if !slices.Contains(pageAttrs, a[1]) || ((a[1] == "href" || a[1] == "action") && !localPath(a[2])) {
				t.Fatalf("şablonda olmayan öznitelik ya da dış bağlantı: %q", m[0])
			}
		}
		rest = rest[len(m[0]):]
	}
}

func localPath(s string) bool {
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.HasPrefix(s, `/\`)
}

// FuzzRequest ziyaretçinin istediği adrestir. Düğüm dürüsttür: hiçbir istek iç hata ya da "düğümden
// okunamadı" sayfası vermemelidir.
func FuzzRequest(f *testing.F) {
	c := newFuzzSite(f)
	tip := c.bc.TipHeader().Hash
	const script = `<script>alert("1")</script>`
	for _, target := range []string{"/", "/blocks", "/blocks?before=3", "/blocks?before=100", "/blocks?before=0", "/blocks?before=-1", "/status", "/style.css",
		"/block/0", "/block/6", "/block/" + tip, "/block/" + strings.ToUpper(tip), "/block/6?offset=25", "/block/6?offset=1", "/block/999999999999999999",
		"/block/", "/block/%00", "/block/6/", "/block//6", "/block/../tx/", "/block/%2e%2e/", "/tx/" + c.paid.ID(), "/tx/" + tip, "/tx/" + strings.Repeat("0", 64),
		"/address/" + string(c.alice), "/address/" + strings.ToUpper(string(c.bob)), "/address/" + string(c.alice) + "?before=6:1", "/address/" + string(c.alice) + "?before=6:-1",
		"/address/" + c.paid.Sender, "/address/tkuant1", "/search?q=6", "/search?q=" + tip, "/search?q=" + c.paid.ID(), "/search?q=" + string(c.bob),
		"/search?q=" + url.QueryEscape(script), "/search?q=//evil.example", "/search?q=%ff%00", "/search?q=" + strings.Repeat("a", maxSearchBytes+1),
		"/search?" + strings.Repeat("q", maxQueryBytes+1), "/search?q=1;q=2", "/search?q=%zz", "//evil.example/", `/\evil.example`, "/" + script,
		"/tx/%22%3E%3Cimg%20src=x%20onerror=1%3E", "http://evil.example//x", "*", "/block/6#x"} {
		f.Add(target)
	}
	f.Fuzz(func(t *testing.T, target string) {
		u, err := url.ParseRequestURI(target) // net/http'nin istek satırını çözdüğü gibi
		if err != nil || strings.ContainsAny(target, " \r\n") || len(target) > maxHeaderBytes {
			return
		}
		rec := visit(t, &hostileNode{site: c}, u)
		switch rec.Code {
		case http.StatusOK, http.StatusBadRequest, http.StatusNotFound, http.StatusRequestURITooLong:
		case http.StatusSeeOther, http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			if rec.Header().Get("Location") == "" {
				t.Fatalf("%q: yeri olmayan yönlendirme", target)
			}
		default:
			t.Fatalf("%q: durum %d", target, rec.Code)
		}
	})
}

// nodeTx /block ve /transaction yanıtındaki işlemdir.
type nodeTx struct {
	TxID  string `json:"txid"`
	Index int    `json:"index"`
	apitx.Tx
}

func rehash(h *core.BlockHeader) {
	b := core.Block{Version: h.Version, Index: h.Index, Timestamp: h.Timestamp, PrevHash: h.PrevHash, MerkleRoot: h.MerkleRoot,
		Bits: h.Bits, Nonce: h.Nonce}
	h.Hash = b.CalculateHash()
}

func retx(id *string, tx *apitx.Tx) {
	if c, err := tx.ToCore(core.RegtestParams.Name); err == nil {
		*id = c.ID()
	}
}

// reseal bozulmuş yanıtın özetlerini ve işlem kimliklerini içeriğinden yeniden hesaplar: bozuk alanlar
// özet denetiminin ardındaki denetimlere ve şablonlara ulaşır.
func reseal(api string, body []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body
	}
	put := func(name string, v any) {
		if raw, err := json.Marshal(v); err == nil {
			m[name] = raw
		}
	}
	switch api {
	case "/headers":
		var hs []core.BlockHeader
		if json.Unmarshal(m["headers"], &hs) != nil {
			return body
		}
		for i := range hs {
			if i > 0 {
				hs[i].Index, hs[i].PrevHash = hs[i-1].Index+1, hs[i-1].Hash
			}
			rehash(&hs[i])
		}
		put("headers", hs)
	case "/header":
		var h core.BlockHeader
		if json.Unmarshal(body, &h) != nil {
			return body
		}
		rehash(&h)
		put("hash", h.Hash)
	case "/block":
		var h core.BlockHeader
		var txs []nodeTx
		if json.Unmarshal(m["header"], &h) != nil || json.Unmarshal(m["transactions"], &txs) != nil {
			return body
		}
		rehash(&h)
		for i := range txs {
			retx(&txs[i].TxID, &txs[i].Tx)
		}
		put("header", h)
		put("transactions", txs)
	case "/transaction":
		var id string
		var tx apitx.Tx
		if json.Unmarshal(m["transaction"], &tx) != nil {
			return body
		}
		retx(&id, &tx)
		put("txid", id)
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// pageFor yanıtın okunacağı sayfadır: yanıtın anlattığı blok, işlem ya da hesap istenir.
func (c *fuzzSite) pageFor(api string, body []byte, alt bool) string {
	var m struct {
		Hash    string             `json:"hash"`
		TxID    string             `json:"txid"`
		Header  core.BlockHeader   `json:"header"`
		Headers []core.BlockHeader `json:"headers"`
	}
	_ = json.Unmarshal(body, &m) // çözülebilen alanlar yeter
	switch api {
	case "/headers":
		if n := len(m.Headers); n > 0 && !alt {
			return "/blocks?before=" + strconv.FormatInt(m.Headers[0].Index+int64(n), 10)
		}
		return "/blocks"
	case "/header":
		return "/search?q=" + url.QueryEscape(m.Hash)
	case "/block":
		if alt {
			return "/block/" + url.PathEscape(m.Header.Hash)
		}
		return "/block/" + strconv.FormatInt(m.Header.Index, 10)
	case "/transaction":
		return "/tx/" + url.PathEscape(m.TxID)
	case "/history":
		if alt {
			return "/address/" + string(c.alice) + "?before=6:2"
		}
		return "/address/" + string(c.alice)
	case "/balance":
		return "/address/" + string(c.alice)
	}
	if alt {
		return "/"
	}
	return "/status"
}

// FuzzNodeResponse düğümün bir okumaya verdiği keyfi yanıttır; öteki okumalar gerçek yanıtı alır. fix'in ilk
// biti yanıtın özetlerini yeniden hesaplar (reseal), ikincisi aynı okumanın öteki sayfasını açar. Hiçbir
// yanıt panik, iç hata ya da kaçışlanmamış metin vermemelidir.
func FuzzNodeResponse(f *testing.F) {
	c := newFuzzSite(f)
	apis := []string{"/headers", "/header", "/block", "/transaction", "/history", "/balance", "/mininginfo"}
	seeds := []string{"/headers?count=3&from=0", "/header?hash=" + c.bc.TipHeader().Hash, "/block?height=6&limit=25&offset=0",
		"/transaction?id=" + c.paid.ID(), "/history?address=" + string(c.alice) + "&limit=25", "/balance?address=" + string(c.alice), "/mininginfo"}
	key := regexp.MustCompile(`"(public_key|signature)":"[^"]*"`)
	number := regexp.MustCompile(`:[0-9]+`)
	for i, s := range seeds {
		u, err := url.Parse(s)
		if err != nil {
			f.Fatal(err)
		}
		rec := c.read(u)
		if rec.Code != http.StatusOK {
			f.Fatalf("%s: %d %s", s, rec.Code, rec.Body)
		}
		kind, body := uint8(i), rec.Body.Bytes()
		// Kısa tohum: imza ve açık anahtar kimliğe girer ama boş olabilir.
		short := key.ReplaceAll(body, []byte(`"$1":"AA=="`))
		for fix := uint8(0); fix < 4; fix++ {
			f.Add(kind, fix, uint16(200), short)
		}
		f.Add(kind, uint8(0), uint16(200), body)
		f.Add(kind, uint8(0), uint16(404), []byte(`{"error":"yok"}`))
		f.Add(kind, uint8(0), uint16(404), []byte("<html>yok"))
		f.Add(kind, uint8(0), uint16(302), []byte{})
		f.Add(kind, uint8(0), uint16(503), []byte(`{"error":"<b>dolu\u0000\n"}`))
		for _, s := range []string{"", "null", "[]", "{", "{}", `{"headers":null,"tip_height":0}`} {
			f.Add(kind, uint8(1), uint16(200), []byte(s))
		}
		for _, num := range []string{"-1", "9223372036854775807", "-9223372036854775808", "1e308", "null", `"<script>"`} {
			f.Add(kind, uint8(1), uint16(200), number.ReplaceAll(short, []byte(":"+num)))
		}
		for _, at := range number.FindAllIndex(short, -1) { // tek alanı bozuk yanıt özet denetimini geçer
			for _, num := range []string{"-1", "8", "9223372036854775807"} {
				f.Add(kind, uint8(1), uint16(200), slices.Concat(short[:at[0]], []byte(":"+num), short[at[1]:]))
			}
		}
	}
	f.Fuzz(func(t *testing.T, kind, fix uint8, status uint16, body []byte) {
		api := apis[int(kind)%len(apis)]
		if status < 200 || status > 599 {
			status = 200
		}
		if fix&1 != 0 {
			body = reseal(api, body)
		}
		page := c.pageFor(api, body, fix&2 != 0)
		u, err := url.ParseRequestURI(page)
		if err != nil {
			t.Fatal(err)
		}
		rec := visit(t, &hostileNode{site: c, api: api, status: int(status), body: body}, u)
		switch rec.Code {
		case http.StatusOK, http.StatusSeeOther, http.StatusBadRequest, http.StatusNotFound, http.StatusRequestURITooLong,
			http.StatusBadGateway, http.StatusServiceUnavailable:
		case http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect: // "/tx//" gibi yolun düzeltilmesi
		default:
			t.Fatalf("%s: durum %d", page, rec.Code)
		}
	})
}
