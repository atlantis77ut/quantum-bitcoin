package explorer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/network"
	"quantum-bitcoin/wallet"
)

// testChain sınamaların regtest zinciridir: 2. blokta alice'in ilk ödülü, son bloktan bir önceki
// blokta alice'ten bob'a bir ödeme, havuzda ikinci bir ödeme vardır.
type testChain struct {
	bc         *core.Blockchain
	mp         *core.Mempool
	alice, bob address.Address
	paid       core.Transaction
	pending    core.Transaction
	payHeight  int64
}

const (
	payAmount = 1234567890
	payFee    = 7 * core.MempoolMinFee
)

func newTestChain(t *testing.T) *testChain {
	t.Helper()
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	c := &testChain{bc: bc, mp: core.NewMempool(bc)}
	alice, bob, miner := newKey(t), newKey(t), newKey(t)
	c.alice, c.bob = alice.Address(), bob.Address()
	c.mine(t, 1, alice.AccountID())
	c.mine(t, int(core.RegtestParams.CoinbaseMaturity)+blocksPerPage, miner.AccountID())
	pay := func(nonce uint64) core.Transaction {
		tx := core.Transaction{Sender: alice.AccountID(), Receiver: bob.AccountID(), Amount: payAmount, Fee: payFee,
			ExpiryHeight: bc.TipHeader().Index + 2*core.MempoolExpiryMargin, Nonce: nonce}
		if err := alice.SignTx(&tx, core.RegtestParams); err != nil {
			t.Fatal(err)
		}
		if _, err := c.mp.Add(tx); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	c.paid = pay(1)
	c.mine(t, 1, miner.AccountID())
	c.payHeight = bc.TipHeader().Index
	c.mine(t, 1, miner.AccountID())
	c.pending = pay(2)
	return c
}

func newKey(t *testing.T) *wallet.Key {
	t.Helper()
	k, err := wallet.NewKey("regtest")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (c *testChain) mine(t *testing.T, count int, account string) {
	t.Helper()
	for i := 0; i < count; i++ {
		txs, err := c.mp.Select(core.MaxTxPerBlock)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.bc.AddBlock(txs, account); err != nil {
			t.Fatal(err)
		}
	}
}

// api düğümün gerçek HTTP API'sidir; her çağrı kendi istek sınırlayıcısıyla yeni bir sunucu kurar.
func (c *testChain) api() http.Handler {
	api := network.NewAPIServer(":0", c.bc)
	api.Mempool = c.mp
	return api.Handler()
}

// unlimited API'nin istek sınırını devre dışı bırakır: her istek yeni bir sınırlayıcıyla karşılanır.
func (c *testChain) unlimited() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { c.api().ServeHTTP(w, r) })
}

// newTestServer node'a bağlı, istek bütçesi dolmayan bir gezgin kurar.
func newTestServer(t *testing.T, node http.Handler, p *core.Params) *Server {
	t.Helper()
	s := newBudgetedServer(t, node, p)
	s.tip, s.pages = newBudget(1e6, 1e6, time.Now), newBudget(1e6, 1e6, time.Now)
	return s
}

func newBudgetedServer(t *testing.T, node http.Handler, p *core.Params) *Server {
	t.Helper()
	srv := httptest.NewServer(node)
	t.Cleanup(srv.Close)
	s, err := New(Config{Params: p, NodeURL: srv.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.node.hc.CloseIdleConnections)
	return s
}

func get(s *Server, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func wantPage(t *testing.T, s *Server, path string, status int, parts ...string) string {
	t.Helper()
	rec := get(s, path)
	body := rec.Body.String()
	if rec.Code != status {
		t.Fatalf("%s: durum %d, beklenen %d\n%s", path, rec.Code, status, body)
	}
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Errorf("%s: sayfada %q yok\n%s", path, p, body)
		}
	}
	return body
}

// TestPages sayfaları düğümün gerçek API'sine karşı okur.
func TestPages(t *testing.T) {
	c := newTestChain(t)
	s := newTestServer(t, c.unlimited(), core.RegtestParams)
	tip := c.bc.TipHeader()
	txid := c.paid.ID()
	amount, fee := core.FormatAmount(payAmount), core.FormatAmount(payFee)

	home := wantPage(t, s, "/", 200, "Son bloklar", fmt.Sprintf(`href="/block/%d"`, tip.Index), tip.Hash, "ona güvenir", "deneme ağıdır")
	if n := strings.Count(home, "<tr><td"); n != homeBlocks {
		t.Errorf("ana sayfada %d blok var, beklenen %d", n, homeBlocks)
	}
	if strings.Contains(home, `class="alarm"`) {
		t.Error("alarm yokken uyarı gösterildi")
	}
	list := wantPage(t, s, "/blocks", 200, fmt.Sprintf("before=%d", tip.Index-blocksPerPage+1))
	if n := strings.Count(list, "<tr><td"); n != blocksPerPage || strings.Contains(list, "Daha yeni") {
		t.Errorf("blok listesi: %d satır\n%s", n, list)
	}
	last := wantPage(t, s, "/blocks?before=3", 200, "Daha yeni", `href="/block/0"`)
	if n := strings.Count(last, "<tr><td"); n != 3 || strings.Contains(last, "Daha eski") {
		t.Errorf("zincirin başı: %d satır\n%s", n, last)
	}
	wantPage(t, s, "/blocks?before=100000", 404)

	byHeight := wantPage(t, s, "/block/"+strconv.FormatInt(c.payHeight, 10), 200, txid, string(c.alice), string(c.bob), amount, fee, "Kazım ödülü")
	if !strings.Contains(byHeight, "/tx/"+txid) {
		t.Error("blok sayfasında işlem bağlantısı yok")
	}
	wantPage(t, s, "/block/"+strings.ToUpper(tip.Hash), 200, tip.Hash)
	wantPage(t, s, "/block/0", 200, core.RegtestParams.GenesisMessage, core.RegtestParams.GenesisHash, "yok (ilk blok)")
	wantPage(t, s, "/block/"+strconv.FormatInt(tip.Index+1, 10), 404)
	wantPage(t, s, "/block/"+strings.Repeat("ab", 32), 404)
	wantPage(t, s, "/block/"+strconv.FormatInt(c.payHeight, 10)+"?offset=25", 404)

	wantPage(t, s, "/tx/"+txid, 200, "<dd>2</dd>", string(c.alice), string(c.bob), amount, fee, "ML-DSA-65")
	wantPage(t, s, "/tx/"+c.pending.ID(), 404, "bekleyen")

	wantPage(t, s, "/address/"+string(c.bob), 200, amount+" KUANTBTC", "Bekleyen gelen", txid, "Gelen")
	wantPage(t, s, "/address/"+strings.ToUpper(string(c.alice)), 200, string(c.alice), "Giden", "Kazım ödülü", fee)
	wantPage(t, s, "/address/"+string(newKey(t).Address()), 200, "Bu hesabın ana zincirde işlemi yok.")
	wantPage(t, s, "/status", 200, tip.Hash, core.RegtestParams.GenesisHash, "bits")
	wantPage(t, s, "/yok", 404)
	if rec := get(s, "/style.css"); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") {
		t.Errorf("stil dosyası: %d", rec.Code)
	}
}

// TestAddressPaging geçmişin sayfalarının bütün kayıtları bir kez gösterdiğini sınar.
func TestAddressPaging(t *testing.T) {
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	c := &testChain{bc: bc, mp: core.NewMempool(bc)}
	miner := newKey(t)
	const blocks = 2*historyPage + 3
	c.mine(t, blocks, miner.AccountID())
	s := newTestServer(t, c.unlimited(), core.RegtestParams)
	path, rows, pages := "/address/"+string(miner.Address()), 0, 0
	for path != "" {
		body := wantPage(t, s, path, 200)
		rows += strings.Count(body, "<tr><td")
		pages++
		_, rest, ok := strings.Cut(body, "?before=")
		if !ok || pages > 5 {
			break
		}
		cursor, _, _ := strings.Cut(rest, `"`)
		path = "/address/" + string(miner.Address()) + "?before=" + cursor
	}
	if rows != blocks || pages != 3 {
		t.Errorf("%d sayfada %d kayıt, beklenen 3 sayfada %d", pages, rows, blocks)
	}
}

func TestSearch(t *testing.T) {
	c := newTestChain(t)
	s := newTestServer(t, c.unlimited(), core.RegtestParams)
	tip := c.bc.TipHeader()
	id, err := address.Decode("regtest", string(c.bob))
	if err != nil {
		t.Fatal(err)
	}
	other, err := address.Encode("testnet", id)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ q, location string }{
		{"0", "/block/0"},
		{" 007 ", "/block/7"},
		{tip.Hash, "/block/" + tip.Hash},
		{strings.ToUpper(tip.Hash), "/block/" + tip.Hash},
		{c.paid.ID(), "/tx/" + c.paid.ID()},
		{string(c.bob), "/address/" + string(c.bob)},
		{strings.ToUpper(string(c.bob)), "/address/" + string(c.bob)},
	} {
		rec := get(s, "/search?q="+url.QueryEscape(tc.q))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tc.location {
			t.Errorf("arama %q: %d %q, beklenen %q", tc.q, rec.Code, rec.Header().Get("Location"), tc.location)
		}
	}
	typo := string(c.bob)[:65] + "q"
	if typo == string(c.bob) {
		typo = string(c.bob)[:65] + "p"
	}
	for _, tc := range []struct {
		q      string
		status int
		text   string
	}{
		{"", 400, "yazın"},
		{"-1", 400, "değil"},
		{"1234567890123456789", 400, "değil"},
		{"//evil.example/" + strings.Repeat("a", 40), 400, "geçerli bir adresi değil"},
		{string(other), 400, "başka bir ağa ait"},
		{typo, 400, "geçerli bir adresi değil"},
		{id, 400, "geçerli bir adresi değil"}, // hesap kimliği adres değildir
		{strings.Repeat("a", maxSearchBytes+1), 400, "çok uzun"},
		{strings.Repeat("1", 64), 404, "bekleyen"}, // yalnızca rakam da olsa 64 hane özettir
		{c.pending.ID(), 404, "bekleyen"},
		{`<script>alert(1)</script>`, 400, "değil"},
	} {
		body := wantPage(t, s, "/search?q="+url.QueryEscape(tc.q), tc.status, tc.text)
		if strings.Contains(body, "<script") {
			t.Errorf("arama %q sayfaya kaçışlanmadan girdi", tc.q)
		}
	}
}

func TestBadRequests(t *testing.T) {
	c := newTestChain(t)
	s := newTestServer(t, c.unlimited(), core.RegtestParams)
	for _, path := range []string{"/block/", "/block/-1", "/block/+7", "/block/abc", "/block/1/2", "/block/1?offset=-25", "/block/1?offset=7",
		"/block/1?offset=99999975", "/tx/", "/tx/1", "/tx/" + strings.Repeat("g", 64), "/address/", "/address/rkuant1",
		"/address/" + string(c.bob) + "?before=1", "/address/" + string(c.bob) + "?before=1:-1", "/blocks?before=0", "/blocks?before=x"} {
		wantPage(t, s, path, 400)
	}
	wantPage(t, s, "/blocks?before="+strings.Repeat("1", maxQueryBytes), http.StatusRequestURITooLong)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(method, "/", strings.NewReader("x")))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") == "" {
			t.Errorf("%s: %d", method, rec.Code)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	c := newTestChain(t)
	s := newTestServer(t, c.unlimited(), core.RegtestParams)
	for range maxInFlight {
		s.slots <- struct{}{}
	}
	// Sırasıyla 200, 404, 503 (yuvalar dolu), 414, yolu düzelten yönlendirme ve stil dosyası.
	for _, path := range []string{"/", "/yok", "/search?q=0", "/?" + strings.Repeat("a", maxQueryBytes+1), "/block", "/style.css"} {
		h := get(s, path).Header()
		if csp := h.Get("Content-Security-Policy"); csp != "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'" {
			t.Errorf("%s: içerik kuralı %q", path, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: güvenlik başlıkları eksik: %v", path, h)
		}
	}
	if cc := get(s, "/yok").Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("hata sayfası saklanabilir: %q", cc)
	}
}

// TestGenesisMessageEscaped ağ parametrelerinden gelen serbest metnin kaçışlandığını sınar.
func TestGenesisMessageEscaped(t *testing.T) {
	c := newTestChain(t)
	p := *core.RegtestParams
	p.GenesisMessage = `<script>alert("x")</script>`
	body := wantPage(t, newTestServer(t, c.unlimited(), &p), "/block/0", 200, "&lt;script&gt;")
	if strings.Contains(body, "<script") {
		t.Error("genesis mesajı kaçışlanmadı")
	}
}

// mutate düğümün gerçek yanıtlarını sunar, ama target yolundaki yanıtı change'den geçirir.
func mutate(node http.Handler, target string, change func(status int, body []byte) (int, []byte)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		node.ServeHTTP(rec, r)
		status, body := rec.Code, rec.Body.Bytes()
		// Gezginin genesis denetimi (/headers?from=0&count=1) değiştirilmez; onun sınaması ayrıdır.
		if r.URL.Path == target && r.URL.RawQuery != "count=1&from=0" {
			status, body = change(status, body)
		}
		w.WriteHeader(status)
		w.Write(body)
	})
}

// replaceLeaf v'nin *n numaralı yaprağını (dizge, sayı, mantıksal değer) with yapar; yaprak yoksa *n
// negatife inmez.
func replaceLeaf(v any, n *int, with any) any {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			x[k] = replaceLeaf(x[k], n, with)
		}
		return x
	case []any:
		for i := range x {
			x[i] = replaceLeaf(x[i], n, with)
		}
		return x
	}
	*n--
	if *n == -1 {
		return with
	}
	return v
}

// TestHostileNode düğümün yanıtlarındaki her alanı tek tek bozar: betik metni, eksi sayı, int64'ü
// aşan sayı ve null. Hiçbir sayfa betiği kaçışlamadan göstermemeli, iç hata vermemeli; işlemin,
// başlığın ya da adresin değiştiği her yanıt reddedilmelidir (502).
func TestHostileNode(t *testing.T) {
	c := newTestChain(t)
	node := c.unlimited()
	height := strconv.FormatInt(c.payHeight, 10)
	const script = `<script>alert(1)</script>`
	for _, tc := range []struct{ api, page string }{
		{"/block", "/block/" + height},
		{"/transaction", "/tx/" + c.paid.ID()},
		{"/history", "/address/" + string(c.alice)},
		{"/balance", "/address/" + string(c.alice)},
		{"/headers", "/blocks?before=3"},
		{"/header", "/search?q=" + c.bc.TipHeader().Hash},
		{"/mininginfo", "/status"},
	} {
		t.Run(strings.TrimPrefix(tc.api, "/"), func(t *testing.T) {
			t.Parallel()
			rejected := 0
			for leaf := 0; ; leaf++ {
				done := false
				for _, with := range []any{script, json.Number("-1"), json.Number("9223372036854775808"), nil} {
					n := leaf
					s := newTestServer(t, mutate(node, tc.api, func(status int, body []byte) (int, []byte) {
						dec := json.NewDecoder(bytes.NewReader(body))
						dec.UseNumber()
						var v any
						if err := dec.Decode(&v); err != nil {
							t.Error(err)
						}
						left := n
						v = replaceLeaf(v, &left, with)
						done = left >= 0
						out, _ := json.Marshal(v)
						return status, out
					}), core.RegtestParams)
					rec := get(s, tc.page)
					body := rec.Body.String()
					if strings.Contains(body, "<script") {
						t.Fatalf("yaprak %d: betik kaçışlanmadı", leaf)
					}
					switch rec.Code {
					case http.StatusBadGateway:
						rejected++
					case http.StatusOK, http.StatusSeeOther:
					default:
						t.Fatalf("yaprak %d (%v): durum %d", leaf, with, rec.Code)
					}
					if done {
						break
					}
				}
				if done {
					if leaf < 5 || rejected < leaf {
						t.Errorf("%d yaprakta yalnızca %d ret", leaf, rejected)
					}
					return
				}
			}
		})
	}
}

// TestInconsistentNode biçimi doğru ama içeriği yanlış yanıtların reddedildiğini sınar.
func TestInconsistentNode(t *testing.T) {
	c := newTestChain(t)
	node := c.unlimited()
	height := strconv.FormatInt(c.payHeight, 10)
	otherTx, otherBlock := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	replace := func(old, with string) func(int, []byte) (int, []byte) {
		return func(status int, body []byte) (int, []byte) {
			if !bytes.Contains(body, []byte(old)) {
				t.Errorf("yanıtta %q yok: %s", old, body)
			}
			return status, bytes.Replace(body, []byte(old), []byte(with), 1)
		}
	}
	amount := strconv.Itoa(payAmount)
	for _, tc := range []struct {
		name, api, page string
		change          func(int, []byte) (int, []byte)
	}{
		{"blokta başka tutar", "/block", "/block/" + height, replace(amount, amount+"0")},
		{"işlemde başka tutar", "/transaction", "/tx/" + c.paid.ID(), replace(amount, amount+"0")},
		{"işlemde başka alıcı", "/transaction", "/tx/" + c.paid.ID(), replace(string(c.bob), string(c.alice))},
		{"işlemde başka kimlik", "/transaction", "/tx/" + c.paid.ID(), replace(c.paid.ID(), otherTx)},
		{"başka blok", "/block", "/block/" + height, replace(`"index":`+height, `"index":1`)},
		{"uydurma özet", "/headers", "/blocks?before=3", replace(core.RegtestParams.GenesisHash, otherBlock)},
		{"başka hesap", "/balance", "/address/" + string(c.bob), replace(string(c.bob), string(c.alice))},
		{"eksik alarm alanı", "/mininginfo", "/status", replace(`"deep_reorg_alarm"`, `"x"`)},
		{"yarım yanıt", "/block", "/block/" + height, func(status int, b []byte) (int, []byte) { return status, b[:len(b)/2] }},
		{"boş yanıt", "/transaction", "/tx/" + c.paid.ID(), func(int, []byte) (int, []byte) { return 200, nil }},
		{"çok büyük yanıt", "/balance", "/address/" + string(c.bob), func(status int, b []byte) (int, []byte) {
			return status, append(b, bytes.Repeat([]byte(" "), maxNodeResponse)...)
		}},
		{"çok büyük blok yanıtı", "/block", "/block/" + height, func(status int, b []byte) (int, []byte) {
			return status, append(b, bytes.Repeat([]byte(" "), maxBlockResponse)...)
		}},
		{"aradaki sunucunun 404 sayfası", "/transaction", "/tx/" + c.paid.ID(), func(int, []byte) (int, []byte) {
			return 404, []byte("<html>yok</html>")
		}},
		{"yönlendirme", "/transaction", "/tx/" + c.paid.ID(), func(int, []byte) (int, []byte) { return 302, nil }},
		{"iç hata", "/transaction", "/tx/" + c.paid.ID(), func(int, []byte) (int, []byte) {
			return 500, []byte(`{"error":"gizli-ayrinti"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := wantPage(t, newTestServer(t, mutate(node, tc.api, tc.change), core.RegtestParams), tc.page, 502)
			if strings.Contains(body, "gizli-ayrinti") {
				t.Error("düğümün hata metni sayfada")
			}
		})
	}
	for _, status := range []int{429, 503} {
		s := newTestServer(t, mutate(node, "/transaction", func(int, []byte) (int, []byte) {
			return status, []byte(`{"error":"dolu"}`)
		}), core.RegtestParams)
		if rec := get(s, "/tx/"+c.paid.ID()); rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
			t.Errorf("düğüm %d: sayfa %d", status, rec.Code)
		}
	}
}

// TestOptionalFields düğümün bazı durumlarda göndermediği alanlar olmadan sayfaların açıldığını sınar.
func TestOptionalFields(t *testing.T) {
	c := newTestChain(t)
	noPool := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		network.NewAPIServer(":0", c.bc).Handler().ServeHTTP(w, r) // Mempool nil: işlem kabulü kapalı düğüm
	})
	body := wantPage(t, newTestServer(t, noPool, core.RegtestParams), "/address/"+string(c.bob), 200, "Onaylı bakiye")
	if strings.Contains(body, "Bekleyen gelen") || strings.Contains(body, "Harcanabilir") {
		t.Error("düğümün bildirmediği tutar gösterildi")
	}
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	fresh := &testChain{bc: bc, mp: core.NewMempool(bc)}
	s := newTestServer(t, fresh.unlimited(), core.RegtestParams)
	wantPage(t, s, "/", 200, "henüz hesaplanamıyor", `href="/block/0"`)
	wantPage(t, s, "/status", 200, "henüz hesaplanamıyor")
	wantPage(t, s, "/blocks", 200, `href="/block/0"`)
}

// TestAlarms düğümün her alarmının bütün sayfalarda uyarı olduğunu ve durum okunamadığında bunun da
// söylendiğini sınar.
func TestAlarms(t *testing.T) {
	c := newTestChain(t)
	pages := []string{"/", "/blocks", "/block/1", "/tx/" + c.paid.ID(), "/address/" + string(c.bob), "/status"}
	for _, tc := range []struct{ old, with, text string }{
		{`"deep_reorg_alarm":false`, `"deep_reorg_alarm":true`, "Derin reorg alarmı"},
		{`"missing_data_alarm":false`, `"missing_data_alarm":true`, "Eksik veri alarmı"},
		{`"below_min_chain_work":false`, `"below_min_chain_work":true`, "senkronize değil"},
		{`"behind_blocks":0`, `"behind_blocks":17`, "17 blok gerisinde"},
	} {
		s := newTestServer(t, mutate(c.unlimited(), "/mininginfo", func(status int, body []byte) (int, []byte) {
			if !bytes.Contains(body, []byte(tc.old)) {
				t.Errorf("yanıtta %s yok", tc.old)
			}
			return status, bytes.Replace(body, []byte(tc.old), []byte(tc.with), 1)
		}), core.RegtestParams)
		for _, page := range pages {
			wantPage(t, s, page, 200, `class="alarm"`, tc.text)
		}
	}
	s := newTestServer(t, mutate(c.unlimited(), "/mininginfo", func(int, []byte) (int, []byte) { return 500, nil }), core.RegtestParams)
	wantPage(t, s, "/block/1", 200, "alarm durumu okunamadı")
	wantPage(t, s, "/", 502)
	wantPage(t, s, "/status", 502)
}

// TestWrongChain başka ağın düğümünden hiçbir sayfa gösterilmediğini sınar.
func TestWrongChain(t *testing.T) {
	c := newTestChain(t)
	s := newTestServer(t, c.unlimited(), core.TestnetParams)
	if err := s.CheckChain(context.Background()); !errors.Is(err, ErrWrongChain) {
		t.Fatalf("CheckChain: %v", err)
	}
	for _, page := range []string{"/", "/block/1", "/status", "/search?q=1"} {
		wantPage(t, s, page, 502, "testnet ağında değil")
	}
	if _, err := New(Config{Params: &core.Params{Name: "mainnet"}, NodeURL: DefaultNode}); !errors.Is(err, core.ErrNoGenesis) {
		t.Errorf("genesis'i olmayan ağ: %v", err)
	}
}

func TestNodeURL(t *testing.T) {
	for _, tc := range []struct {
		url      string
		insecure bool
		want     error
	}{
		{"http://127.0.0.1:9001", false, nil},
		{"http://localhost:9001/", false, nil},
		{"http://[::1]:9001", false, nil},
		{"https://dugum.example", false, nil},
		{"http://dugum.example", true, nil},
		{"http://dugum.example", false, ErrInsecureNode},
		{"http://127.0.0.1.example", false, ErrInsecureNode},
		{"ftp://127.0.0.1", false, ErrBadNodeURL},
		{"127.0.0.1:9001", false, ErrBadNodeURL},
		{"http://a:b@127.0.0.1", false, ErrBadNodeURL},
		{"http://127.0.0.1/yol", false, ErrBadNodeURL},
		{"http://127.0.0.1?x=1", false, ErrBadNodeURL},
	} {
		if _, err := New(Config{Params: core.RegtestParams, NodeURL: tc.url, AllowInsecure: tc.insecure}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, beklenen %v", tc.url, err, tc.want)
		}
	}
}

// TestHangingNode yanıt vermeyen düğümün sayfayı sonsuza kadar bekletmediğini sınar.
func TestHangingNode(t *testing.T) {
	c := newTestChain(t)
	node, release := c.unlimited(), make(chan struct{})
	s := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/transaction" {
			<-release
		}
		node.ServeHTTP(w, r)
	}), core.RegtestParams)
	t.Cleanup(func() { close(release) }) // sunucunun kapanmasından önce koşar
	wantPage(t, s, "/block/1", 200)
	s.node.hc.Timeout = 200 * time.Millisecond
	wantPage(t, s, "/tx/"+c.paid.ID(), 502)
}

// TestFloodStaysUnderNodeLimit farklı bloklarda dolaşan bir istek selinde düğümün gerçek istek
// sınırına hiç takılınmadığını, fazlasının 503 aldığını ve ana sayfanın açık kaldığını sınar.
func TestFloodStaysUnderNodeLimit(t *testing.T) {
	c := newTestChain(t)
	api := c.api()
	var limited atomic.Int64
	s := newBudgetedServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK { // 429: hız sınırı, 503: eski blok kapısı
			limited.Add(1)
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
	}), core.RegtestParams)
	var offset atomic.Int64
	s.cache.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	wantPage(t, s, "/", 200)
	var wg sync.WaitGroup
	var served, busy, other atomic.Int64
	for i := int64(1); i <= 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch get(s, "/block/"+strconv.FormatInt(i, 10)).Code {
			case 200:
				served.Add(1)
			case 503:
				busy.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	time.Sleep(200 * time.Millisecond)
	offset.Store(int64(tipTTL + time.Second)) // ana sayfa önbellekten değil, sel sürerken düğümden okunsun
	wantPage(t, s, "/", 200)
	wantPage(t, s, "/status", 200)
	if served.Load()+busy.Load()+other.Load() == 25 {
		t.Error("sel ana sayfa okunmadan bitti")
	}
	wg.Wait()
	if limited.Load() != 0 {
		t.Errorf("düğüm %d isteği reddetti", limited.Load())
	}
	if served.Load() < 2 || busy.Load() < 10 || other.Load() != 0 {
		t.Errorf("sunulan %d, yoğun %d, öteki %d", served.Load(), busy.Load(), other.Load())
	}
}

// TestVisitorLimitFitsBudget ters vekildeki ziyaretçi sınırının sayfa bütçesini tek ziyaretçiye bırakmadığını
// sınar: bütçeyi kullanan her yol sıkı sınıra girer ve o sınırla en pahalı istek (özet araması: başlık ve
// işlem) bütçenin en çok üçte ikisini harcar. 2/sn sınırıyla tek ziyaretçi bütün blok sayfalarını kapatıyordu.
func TestVisitorLimitFitsBudget(t *testing.T) {
	data, err := os.ReadFile("../deploy/testnet/nginx-gezgin.conf")
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	find := func(pattern string) string {
		m := regexp.MustCompile(pattern).FindSubmatch(data)
		if m == nil {
			t.Fatalf("yapılandırmada yok: %s", pattern)
		}
		return string(m[1])
	}
	strict := regexp.MustCompile(find(`(?m)^map \$uri \$gezgin_okuyan \{\n    default "";\n    "~([^"]+)" \$binary_remote_addr;`))
	perMinute, err := strconv.Atoi(find(`(?m)^limit_req_zone +\$gezgin_okuyan zone=gezgin_okuma:10m rate=(\d+)r/m;`))
	if err != nil {
		t.Fatal(err)
	}
	burst, err := strconv.Atoi(find(`(?m)^    limit_req +zone=gezgin_okuma burst=(\d+) nodelay;`))
	if err != nil {
		t.Fatal(err)
	}
	if spent := float64(perMinute) / 60 * (costLight + costBody); spent > pageRate*2/3 {
		t.Errorf("tek ziyaretçi saniyede %.1f jeton harcayabilir, bütçe %.1f", spent, pageRate)
	}
	// Ani istekler bütçeyi ve borcu doldurabilir; borç birkaç saniyede kapanmalıdır.
	if spent := float64(burst+1) * (costLight + costBody); spent > pageBurst+10*pageRate {
		t.Errorf("ani istekler %.0f jeton", spent)
	}
	// Sayfa bütçesini kullanan yollar Handler'da limited ile sarılanlardır: yuvalar doluyken 503 alırlar.
	c := newTestChain(t)
	s := newTestServer(t, c.unlimited(), core.RegtestParams)
	for range maxInFlight {
		s.slots <- struct{}{}
	}
	for _, path := range []string{"/", "/status", "/style.css", "/yok", "/blocks", "/block/1", "/tx/" + c.paid.ID(),
		"/address/" + string(c.bob), "/search"} {
		if uses := get(s, path).Code == http.StatusServiceUnavailable; strict.MatchString(path) != uses {
			t.Errorf("%s: sayfa bütçesini kullanıyor %v, sıkı sınırda %v", path, uses, !uses)
		}
	}
}

// TestResponseLimits dürüst düğümün en büyük yanıtlarının boy sınırlarının çok altında kaldığını sınar.
func TestResponseLimits(t *testing.T) {
	c := newTestChain(t)
	size := func(path string) int {
		rec := httptest.NewRecorder()
		c.api().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.Len()
	}
	// Bir imzalı işlem taşıyan bloğun yanıtı, sayfadaki işlem sayısıyla çarpılınca gerçek boyun üstündedir.
	if n := blockTxPage * size("/block?limit=25&height="+strconv.FormatInt(c.payHeight, 10)); n > maxBlockResponse/2 {
		t.Errorf("dolu blok sayfası %d bayta varabilir", n)
	}
	b, _, err := c.bc.MainBlockByHeight(2)
	if err != nil {
		t.Fatal(err)
	}
	miner, err := address.Encode("regtest", b.Transactions[0].Receiver)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/headers?from=0&count=25", "/history?limit=25&address=" + string(miner),
		"/transaction?id=" + c.paid.ID(), "/balance?address=" + string(c.alice), "/mininginfo"} {
		if n := size(path); n > maxNodeResponse/3 {
			t.Errorf("%s: %d bayt", path, n)
		}
	}
}

// TestConcurrencyLimit eşzamanlı istek sınırı doluyken ana sayfanın, durum sayfasının ve stil
// dosyasının açık kaldığını, ötekilerin beklemeden 503 aldığını sınar.
func TestConcurrencyLimit(t *testing.T) {
	c := newTestChain(t)
	s := newTestServer(t, c.unlimited(), core.RegtestParams)
	for range maxInFlight {
		s.slots <- struct{}{}
	}
	for _, page := range []string{"/", "/status", "/style.css"} {
		if rec := get(s, page); rec.Code != 200 {
			t.Errorf("%s: %d", page, rec.Code)
		}
	}
	for _, page := range []string{"/blocks", "/block/1", "/tx/" + c.paid.ID(), "/address/" + string(c.bob), "/search?q=1"} {
		wantPage(t, s, page, 503)
	}
	<-s.slots
	wantPage(t, s, "/block/1", 200)
	wantPage(t, s, "/block/2", 200) // yuva geri verildi
}

// TestTimeouts sunucunun sürelerinin sayfanın toplam süresini kesmediğini sınar.
func TestTimeouts(t *testing.T) {
	c := newTestChain(t)
	srv := newTestServer(t, c.unlimited(), core.RegtestParams).HTTPServer(":0")
	if srv.ReadTimeout <= srv.ReadHeaderTimeout+requestTimeout {
		t.Error("ReadTimeout sayfa bitmeden isteği iptal eder")
	}
	if srv.WriteTimeout <= requestTimeout || srv.ReadHeaderTimeout <= 0 || srv.IdleTimeout <= 0 || srv.MaxHeaderBytes <= 0 {
		t.Error("sunucu süreleri eksik ya da kısa")
	}
}

// TestMissingFields düğümün göndermediği sayının 0 diye, eksi sayının da olduğu gibi gösterilmediğini
// sınar.
func TestMissingFields(t *testing.T) {
	c := newTestChain(t)
	bob := "/address/" + string(c.bob)
	for _, tc := range []struct{ api, page, field string }{
		{"/balance", bob, "balance"},
		{"/balance", bob, "immature"},
		{"/history", bob, "amount"},
		{"/history", bob, "fee"},
		{"/history", bob, "height"},
		{"/history", bob, "tip_height"},
		{"/history", bob, "transactions"},
		{"/transaction", "/tx/" + c.paid.ID(), "height"},
		{"/transaction", "/tx/" + c.paid.ID(), "index"},
		{"/mininginfo", "/", "tip_height"},
		{"/mininginfo", "/", "difficulty"},
		{"/headers", "/blocks?before=3", "tip_height"},
		{"/headers", "/blocks?before=3", "headers"},
	} {
		s := newTestServer(t, mutate(c.unlimited(), tc.api, func(status int, body []byte) (int, []byte) {
			old := []byte(`"` + tc.field + `":`)
			if !bytes.Contains(body, old) {
				t.Errorf("%s yanıtında %s yok", tc.api, tc.field)
			}
			return status, bytes.ReplaceAll(body, old, []byte(`"x":`))
		}), core.RegtestParams)
		wantPage(t, s, tc.page, 502)
	}
	for _, tc := range []struct{ api, page, field string }{
		{"/balance", bob, "balance"},
		{"/balance", bob, "immature"},
		{"/balance", bob, "pending_outgoing"},
		{"/balance", bob, "pending_incoming"},
		{"/balance", bob, "spendable"},
		{"/history", bob, "amount"},
		{"/history", bob, "fee"},
		{"/history", bob, "confirmations"},
		{"/transaction", "/tx/" + c.paid.ID(), "height"},
		{"/transaction", "/tx/" + c.paid.ID(), "confirmations"},
		{"/block", "/block/1", "confirmations"},
		{"/mininginfo", "/status", "tip_height"},
		{"/mininginfo", "/status", "difficulty"},
		{"/mininginfo", "/status", "stale_blocks"},
		{"/mininginfo", "/status", "behind_blocks"},
	} {
		number := regexp.MustCompile(`"` + tc.field + `":[0-9.e+]+`)
		s := newTestServer(t, mutate(c.unlimited(), tc.api, func(status int, body []byte) (int, []byte) {
			if !number.Match(body) {
				t.Errorf("%s yanıtında %s sayısı yok", tc.api, tc.field)
			}
			return status, number.ReplaceAll(body, []byte(`"`+tc.field+`":-1`))
		}), core.RegtestParams)
		wantPage(t, s, tc.page, 502)
	}
	for _, body := range []string{"{}", "null", "[]", `{"tip_height":50,"headers":[]}`, `{"tip_height":0,"headers":[]}`} {
		s := newTestServer(t, mutate(c.unlimited(), "/headers", func(int, []byte) (int, []byte) { return 200, []byte(body) }), core.RegtestParams)
		wantPage(t, s, "/", 502)
	}
}

// TestCoalescing aynı sayfayı aynı anda isteyenlerin düğüme tek istek yaptırdığını, bağlantıyı
// koparan ziyaretçinin ötekileri düşürmediğini ve süre dolunca yeniden okunduğunu sınar.
func TestCoalescing(t *testing.T) {
	c := newTestChain(t)
	node, release := c.unlimited(), make(chan struct{})
	var reads atomic.Int64
	s := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/block" {
			reads.Add(1)
			<-release
		}
		node.ServeHTTP(w, r)
	}), core.RegtestParams)
	var offset atomic.Int64
	s.cache.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	wantPage(t, s, "/status", 200)

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan struct{})
	go func() { // okumayı başlatan ziyaretçi
		defer close(first)
		s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/block/1", nil).WithContext(ctx))
	}()
	for reads.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	codes := make([]int, 20)
	var started atomic.Int64
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started.Add(1)
			codes[i] = get(s, "/block/1").Code
		}()
	}
	for started.Load() < int64(len(codes)) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // okuma sürerken beklemeye başlasınlar
	cancel()
	<-first
	close(release)
	wg.Wait()
	for i, code := range codes {
		if code != 200 {
			t.Errorf("ziyaretçi %d: %d", i, code)
		}
	}
	wantPage(t, s, "/block/001", 200) // kanonik anahtar: aynı kayıt
	if n := reads.Load(); n != 1 {
		t.Errorf("düğüme %d istek gitti, beklenen 1", n)
	}
	offset.Store(int64(pageTTL + time.Second))
	wantPage(t, s, "/block/1", 200)
	if n := reads.Load(); n != 2 {
		t.Errorf("süre dolunca toplam %d istek, beklenen 2", n)
	}
}

// TestLogging başarısız okumanın bir kez, aranan değer olmadan yazıldığını; bulunamayanın ve bütçenin
// reddettiği isteğin yazılmadığını sınar.
func TestLogging(t *testing.T) {
	c := newTestChain(t)
	var log bytes.Buffer
	s := newTestServer(t, mutate(c.unlimited(), "/transaction", func(int, []byte) (int, []byte) { return 500, []byte(`{"error":"x"}`) }), core.RegtestParams)
	s.log = slog.New(slog.NewTextHandler(&log, nil))
	wantPage(t, s, "/tx/"+c.paid.ID(), 502)
	if text := log.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, "read=tx") || strings.Contains(text, c.paid.ID()) {
		t.Errorf("günlük: %s", text)
	}
	log.Reset()
	_, err := cached(context.Background(), s, s.pages, 1, time.Second, "panik:gizli", func(context.Context) (int, error) { panic("x") })
	if text := log.String(); err == nil || strings.Count(text, "\n") != 1 || !strings.Contains(text, "read=panik") || strings.Contains(text, "gizli") {
		t.Errorf("panik: hata %v, günlük: %s", err, text)
	}
	log.Reset()
	// net/http'nin hatası düğümün gönderdiği başlığı tam boyuyla taşır; günlüğe kısaltılmış girmelidir.
	long := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://[bozuk"+strings.Repeat("x", 100<<10))
		w.WriteHeader(http.StatusFound)
	}), core.RegtestParams)
	long.log = s.log
	wantPage(t, long, "/", 502)
	if text := log.String(); !strings.Contains(text, "read=chain") || len(text) > 4*maxLoggedText {
		t.Errorf("uzun düğüm metni: %d baytlık günlük: %.300s", len(text), text)
	}
	log.Reset()
	// Bağlantı hatası (url.Error) sorulan adresi taşır; aranan kimlik günlüğe girmemelidir.
	node := c.unlimited()
	cut := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/transaction" {
			panic(http.ErrAbortHandler) // yanıtsız kapanan bağlantı
		}
		node.ServeHTTP(w, r)
	}), core.RegtestParams)
	cut.log = s.log
	wantPage(t, cut, "/tx/"+c.paid.ID(), 502)
	if text := log.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, "read=tx") || strings.Contains(text, c.paid.ID()) {
		t.Errorf("kopan bağlantı: %s", text)
	}
	log.Reset()
	wantPage(t, s, "/block/"+strings.Repeat("ab", 32), 404) // düğüme sorulur, bulunamaz
	s.pages = newBudget(1, 0, time.Now)
	wantPage(t, s, "/tx/"+c.pending.ID(), 503)
	wantPage(t, s, "/yok", 404)
	if log.Len() != 0 {
		t.Errorf("bulunamayan ya da bütçe reddi günlüğe yazıldı: %s", log.String())
	}
}

func TestCache(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newCache(2, func() time.Time { return now })
	calls := map[string]int{}
	read := func(key string, err error) error {
		_, got := c.do(context.Background(), key, time.Second, func(context.Context) (any, error) {
			calls[key]++
			return key, err
		})
		return got
	}
	for range 2 {
		if err := read("yok", errNotFound); !errors.Is(err, errNotFound) {
			t.Fatal(err)
		}
		if err := read("hata", errBusy); !errors.Is(err, errBusy) {
			t.Fatal(err)
		}
	}
	if calls["yok"] != 1 || calls["hata"] != 2 {
		t.Errorf("bulunamadı saklanmalı, öteki hata saklanmamalı: %v", calls)
	}
	for _, key := range []string{"a", "b", "a", "c", "a", "b"} {
		if err := read(key, nil); err != nil {
			t.Fatal(err)
		}
	}
	if calls["a"] != 1 || calls["b"] != 2 || len(c.entries) != 2 || c.order.Len() != 2 {
		t.Errorf("en eski kullanılan atılmalı: %v, %d kayıt", calls, len(c.entries))
	}
	if _, err := c.do(context.Background(), "panik", time.Second, func(context.Context) (any, error) { panic("x") }); err == nil {
		t.Error("panik hataya çevrilmedi")
	}
}

func TestBudget(t *testing.T) {
	now := time.Unix(1000, 0)
	b := newBudget(6, 14, func() time.Time { return now })
	total := 0
	for range 100 {
		if _, ok := b.reserve(costBody); ok {
			total++
		}
	}
	// 14 birikmiş + 3 saniyelik borç (18): 32 jetonla 5 gövde okuması.
	if total != 5 {
		t.Errorf("%d okuma kabul edildi, beklenen 5", total)
	}
	now = now.Add(time.Hour)
	if wait, ok := b.reserve(14); !ok || wait != 0 {
		t.Errorf("dolan kova: %v %v", wait, ok)
	}
	if wait, ok := b.reserve(6); !ok || wait != time.Second {
		t.Errorf("birikim sınırı: %v %v", wait, ok)
	}
	// İki bütçenin toplamı düğümün istemci başına sınırının (10/sn, 20 ani) altında kalır.
	if tipRate+pageRate > 8 || tipBurst+pageBurst > 18 {
		t.Error("bütçe düğümün sınırına fazla yakın")
	}
}

func TestFormat(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for got, want := range map[string]string{
		formatHashrate(nil):       "henüz hesaplanamıyor",
		formatHashrate(f(0)):      "0 H/sn",
		formatHashrate(f(1.5e6)):  "1.50 MH/sn",
		formatHashrate(f(5e24)):   "5000000 EH/sn",
		formatNumber(1):           "1",
		formatNumber(1.5e20):      "1.500e+20",
		formatNumber(0.00012345):  "0.000123",
		formatTime(0):             "1970-01-01 00:00:00 UTC",
		formatTime(maxTimestamp):  "9999-12-31 23:59:59 UTC",
		shortHash("kisa"):         "kisa",
		cleanText("a\x1b[31m\nb"): "a[31mb",
		formatSeconds(f(math.Pi)): "3.14 sn",
	} {
		if got != want {
			t.Errorf("%q, beklenen %q", got, want)
		}
	}
}
