package wallet

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"quantum-bitcoin/core"
	"quantum-bitcoin/network"
)

func TestNewClientURL(t *testing.T) {
	for _, u := range []string{
		"http://127.0.0.1:9001", "http://127.0.0.1:9001/", "http://localhost:9001", "http://[::1]:9001",
		"https://dugum.example", "https://dugum.example:9001", "https://192.0.2.7:9001",
	} {
		if _, err := NewClient(u, false); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{
		"", "127.0.0.1:9001", "dugum.example", "ftp://127.0.0.1", "http://", "http://:9001",
		"http://kullanici:parola@127.0.0.1:9001", "http://127.0.0.1:9001/api", "http://127.0.0.1:9001?x=1", "http://127.0.0.1:9001#x",
	} {
		if _, err := NewClient(u, true); !errors.Is(err, ErrBadNodeURL) {
			t.Errorf("%q: %v", u, err)
		}
	}
	// Şifresiz http yalnızca bu bilgisayara açılır; adı geri döngüye benzeyen sunucu sayılmaz.
	for _, u := range []string{
		"http://dugum.example:9001", "http://192.0.2.7:9001", "http://10.0.0.5", "http://127.0.0.1.dugum.example:9001",
		"http://localhost.dugum.example", "http://0.0.0.0:9001",
	} {
		if _, err := NewClient(u, false); !errors.Is(err, ErrInsecureNode) {
			t.Errorf("%s: %v", u, err)
		}
		if _, err := NewClient(u, true); err != nil {
			t.Errorf("%s, -allow-insecure-http ile: %v", u, err)
		}
	}
	// Ortamdaki vekil sunucu kullanılmaz.
	c, err := NewClient(DefaultNode, false)
	if err != nil {
		t.Fatal(err)
	}
	if tr := c.hc.Transport.(*http.Transport); tr.Proxy != nil {
		t.Fatal("istemci ortamdaki vekil sunucuyu kullanıyor")
	}
}

func TestRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{
		"":                     time.Second,
		"yarın":                time.Second,
		"0":                    time.Second,
		"-3":                   time.Second,
		"1":                    time.Second,
		" 3 ":                  3 * time.Second,
		"5":                    maxRetryAfter,
		"3600":                 maxRetryAfter,
		"9223372037":           maxRetryAfter,
		"99999999999999999999": time.Second,
	} {
		if got := retryAfter(header); got != want {
			t.Errorf("%q: %v, beklenen %v", header, got, want)
		}
	}
}

// Düğümden gelen metin terminale yazılmadan önce arındırılır: kaçış dizileri, satır sonları ve
// yön değiştiren karakterler atılır, uzun metin kısaltılır.
func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"işlem zaten havuzda":       "işlem zaten havuzda",
		"\x1b[31mkırmızı\x07":       "[31mkırmızı",
		"bir\r\niki\tüç":            "birikiüç",
		"abc\u202edef":              "abcdef",
		"a\xffb":                    "ab",
		"":                          "(boş yanıt)",
		"\x00\x1b":                  "(boş yanıt)",
		strings.Repeat("a", 200):    strings.Repeat("a", 200),
		strings.Repeat("ğ", 201):    strings.Repeat("ğ", 200) + "...",
		strings.Repeat("a", 1<<16):  strings.Repeat("a", 200) + "...",
		"\x1b]0;başlık\x07\x1b[2J":  "]0;başlık[2J",
		"{\"error\":\"\\u001b[1m\"": "{\"error\":\"\\u001b[1m\"",
	} {
		if got := cleanText(in); got != want {
			t.Errorf("%q: %q, beklenen %q", in, got, want)
		}
	}
	for body, want := range map[string]bool{
		`{"error":"işlem zaten havuzda"}`: true,
		`{"error":""}`:                    false,
		`{"error":5}`:                     false,
		`<html>404</html>`:                false,
		``:                                false,
	} {
		if _, structured := nodeMessage([]byte(body)); structured != want {
			t.Errorf("%q: düğümün hata biçimi %v, beklenen %v", body, structured, want)
		}
	}
	if msg, _ := nodeMessage([]byte(`{"error":"\u001b[31mret"}`)); msg != "[31mret" {
		t.Errorf("hata metni arındırılmadı: %q", msg)
	}
}

// Düğüm 429 derse istemci Retry-After kadar bekleyip yeniden dener; sınır kalkmazsa hata döner.
func TestClientRateLimit(t *testing.T) {
	var calls atomic.Int32
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	var slept []time.Duration
	c.sleep = func(d time.Duration) { slept = append(slept, d) }
	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.do(http.MethodGet, "/x", nil, nil, &out); err != nil || !out.OK {
		t.Fatalf("iki 429'dan sonra: %v, %+v", err, out)
	}
	if calls.Load() != 3 || !slices.Equal(slept, []time.Duration{2 * time.Second, 2 * time.Second}) {
		t.Fatalf("%d istek, beklemeler %v", calls.Load(), slept)
	}

	calls.Store(0)
	slept = nil
	c = serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":"çok fazla istek"}`, http.StatusTooManyRequests)
	}))
	c.sleep = func(d time.Duration) { slept = append(slept, d) }
	var ne *NodeError
	if err := c.do(http.MethodGet, "/x", nil, nil, &out); !errors.As(err, &ne) || ne.Status != http.StatusTooManyRequests {
		t.Fatalf("kalkmayan sınır: %v", err)
	}
	if calls.Load() != maxRateRetries+1 || len(slept) != maxRateRetries {
		t.Fatalf("%d istek, %d bekleme", calls.Load(), len(slept))
	}
}

func TestClientResponses(t *testing.T) {
	const id = "00000000000000000000000000000000000000000000000000000000000000aa"
	const block = "00000000000000000000000000000000000000000000000000000000000000bb"
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		io.WriteString(w, `{"txid":"`+id+`","block_hash":"`+block+`","height":7,"confirmations":2}`)
	}))
	defer other.Close()

	var reply func(w http.ResponseWriter, r *http.Request)
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reply(w, r) }))
	status := func(code int, body string) {
		reply = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			io.WriteString(w, body)
		}
	}

	// Bulunan işlem.
	status(http.StatusOK, `{"txid":"`+id+`","block_hash":"`+block+`","height":7,"confirmations":2}`)
	if st, err := c.TxStatus(id); err != nil || st != (TxStatus{Found: true, BlockHash: block, Height: 7, Confirmations: 2}) {
		t.Fatalf("bulunan işlem: %+v, %v", st, err)
	}
	// Yalnızca düğümün kendi 404 yanıtı "ana zincirde değil" demektir.
	status(http.StatusNotFound, `{"error":"işlem ana zincirde değil"}`)
	if st, err := c.TxStatus(id); err != nil || st.Found {
		t.Fatalf("düğümün 404'ü: %+v, %v", st, err)
	}
	// Araya giren bir sunucunun 404 sayfası, 5xx ve tutarsız yanıt sonucu bilinmez kılar: hata.
	for name, r := range map[string]struct {
		code int
		body string
	}{
		"ara sunucunun 404 sayfası": {http.StatusNotFound, "<html>404 Not Found</html>"},
		"boş 404":                   {http.StatusNotFound, ""},
		"iç hata":                   {http.StatusInternalServerError, `{"error":"iç hata"}`},
		"meşgul":                    {http.StatusServiceUnavailable, `{"error":"düğüm meşgul"}`},
		"JSON değil":                {http.StatusOK, "tamam"},
		"başka işlem":               {http.StatusOK, `{"txid":"bb","block_hash":"` + block + `","height":7,"confirmations":2}`},
		"yüksekliksiz":              {http.StatusOK, `{"txid":"` + id + `","block_hash":"` + block + `","height":0,"confirmations":2}`},
		"onaysız":                   {http.StatusOK, `{"txid":"` + id + `","block_hash":"` + block + `","height":7,"confirmations":0}`},
		"blok özeti yok":            {http.StatusOK, `{"txid":"` + id + `","height":7,"confirmations":2}`},
		"blok özeti bozuk":          {http.StatusOK, `{"txid":"` + id + `","block_hash":"BB","height":7,"confirmations":2}`},
	} {
		status(r.code, r.body)
		if st, err := c.TxStatus(id); err == nil || st.Found {
			t.Errorf("%s: %+v, %v", name, st, err)
		}
	}

	// Yönlendirme izlenmez: cüzdan adı verilen sunucudan başkasıyla konuşmaz.
	reply = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}
	var ne *NodeError
	if _, err := c.TxStatus(id); !errors.As(err, &ne) || ne.Status != http.StatusFound || elsewhere.Load() != 0 {
		t.Fatalf("yönlendirme: %v, öteki sunucuya %d istek", err, elsewhere.Load())
	}

	// Sınırsız yanıt belleğe alınmaz.
	reply = func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"txid":"`+strings.Repeat("a", maxNodeResponse)+`"}`)
	}
	if _, err := c.TxStatus(id); !errors.Is(err, ErrNodeResponse) {
		t.Fatalf("çok büyük yanıt: %v", err)
	}

	// Düğümün döndürdüğü kimlik işleminkiyle aynı olmalı.
	k := testKey(t, "regtest")
	tx := core.Transaction{Receiver: testKey(t, "regtest").AccountID(), Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1}
	if err := k.SignTx(&tx, core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	status(http.StatusOK, `{"txid":"`+id+`"}`)
	if err := c.Submit("regtest", &tx); !errors.Is(err, ErrNodeResponse) {
		t.Fatalf("başka kimlikle kabul: %v", err)
	}
	status(http.StatusOK, `{"txid":"`+tx.ID()+`"}`)
	if err := c.Submit("regtest", &tx); err != nil {
		t.Fatal(err)
	}

	// Ulaşılamayan düğüm NodeError değildir: istek düğüme varmış da olabilir, varmamış da.
	err := downClient(t).Submit("regtest", &tx)
	if err == nil || errors.As(err, &ne) || !strings.Contains(err.Error(), "düğüme ulaşılamadı") {
		t.Fatalf("ulaşılamayan düğüm: %v", err)
	}
}

// İstemci düğümün gerçek API'siyle: ağ denetimi, politika, bakiye, gönderim ve işlem sorgusu.
func TestClientNode(t *testing.T) {
	n := newTestNode(t)
	k, other := testKey(t, "regtest"), testKey(t, "regtest")
	p := core.RegtestParams
	c := n.client()

	if err := c.CheckChain(p); err != nil {
		t.Fatal(err)
	}
	if err := c.CheckChain(core.TestnetParams); !errors.Is(err, ErrWrongChain) {
		t.Fatalf("regtest düğümü testnet cüzdanıyla: %v", err)
	}
	pol, err := c.Policy(k.Address())
	want := Policy{Address: string(k.Address()), NextNonce: 1, MinFee: core.MempoolMinFee, MinExpiryHeight: core.MempoolExpiryMargin, MaxExpiryHeight: p.MaxTxLifetime()}
	if err != nil || pol != want {
		t.Fatalf("politika %+v, %v; beklenen %+v", pol, err, want)
	}
	if bal, err := c.Balance(k.Address()); err != nil || bal.Confirmed != 0 || *bal.Spendable != 0 {
		t.Fatalf("boş adresin bakiyesi %+v, %v", bal, err)
	}

	n.fund(k.AccountID())
	tip := 1 + p.CoinbaseMaturity
	bal, err := c.Balance(k.Address())
	if err != nil || bal.TipHeight != tip || bal.Confirmed != 50*core.Coin || *bal.Spendable != 50*core.Coin || bal.PendingOutgoing != 0 {
		t.Fatalf("ödülden sonra bakiye %+v, %v", bal, err)
	}

	tx := core.Transaction{Receiver: other.AccountID(), Amount: 3 * core.Coin, Fee: core.MempoolMinFee, ExpiryHeight: tip + p.DefaultTxLifetime(), Nonce: 1}
	if err := k.SignTx(&tx, p); err != nil {
		t.Fatal(err)
	}
	if st, err := c.TxStatus(tx.ID()); err != nil || st.Found {
		t.Fatalf("gönderilmemiş işlem: %+v, %v", st, err)
	}
	if err := c.Submit("regtest", &tx); err != nil {
		t.Fatal(err)
	}
	// Aynı işlem yeniden gönderilince düğüm onu ikinci kez almaz (409); havuzda tek işlem durur.
	var ne *NodeError
	if err := c.Submit("regtest", &tx); !errors.As(err, &ne) || ne.Status != http.StatusConflict || !ne.structured {
		t.Fatalf("yinelenen gönderim: %v", err)
	}
	if n.pooled() != 1 {
		t.Fatalf("havuzda %d işlem", n.pooled())
	}
	bal, err = c.Balance(k.Address())
	if err != nil || bal.PendingOutgoing != tx.Amount+tx.Fee || *bal.Spendable != 50*core.Coin-tx.Amount-tx.Fee {
		t.Fatalf("havuzdayken bakiye %+v, %v", bal, err)
	}
	if pol, err := c.Policy(k.Address()); err != nil || pol.NextNonce != 2 {
		t.Fatalf("havuzdayken politika %+v, %v", pol, err)
	}

	n.mine(1, other.AccountID())
	if st, err := c.TxStatus(tx.ID()); err != nil || st != (TxStatus{Found: true, BlockHash: n.bc.TipHash(), Height: tip + 1, Confirmations: 1}) {
		t.Fatalf("kazılan işlem: %+v, %v", st, err)
	}
	n.mine(2, other.AccountID())
	if st, err := c.TxStatus(tx.ID()); err != nil || st.Height != tip+1 || st.Confirmations != 3 {
		t.Fatalf("üç onaylı işlem: %+v, %v", st, err)
	}
	if n.balance(other.AccountID()) < tx.Amount {
		t.Fatalf("alıcının bakiyesi %d", n.balance(other.AccountID()))
	}

	// Zincirdeki işlemin kendisi: düğümün gönderdiği işlem sorulan kimliği taşır ve imzası doğrulanır.
	ct, err := c.Transaction(p, tx.ID())
	if err != nil || ct == nil || ct.Height != tip+1 || ct.Confirmations != 3 || !core.IsHashHex(ct.BlockHash) || !reflect.DeepEqual(ct.Tx, tx) {
		t.Fatalf("zincirdeki işlem: %+v, %v", ct, err)
	}
	if ct, err := c.Transaction(p, strings.Repeat("0", 64)); ct != nil || err != nil {
		t.Fatalf("zincirde olmayan işlem: %v, %v", ct != nil, err)
	}
	// Adres geçmişi: gönderenin tek giden işlemi ve ondan önceki kazım ödülü; alıcıda aynı işlem gelen.
	pg, err := c.History(k.Address(), "")
	if err != nil || pg.Next != "" || pg.TipHeight != tip+3 || pg.TipHash != n.bc.TipHash() || len(pg.Txs) != 2 {
		t.Fatalf("gönderenin geçmişi: %+v, %v", pg, err)
	}
	if e := pg.Txs[0]; e.TxID != tx.ID() || e.Direction != "out" || e.Coinbase || e.Height != tip+1 || e.BlockHash != ct.BlockHash {
		t.Fatalf("giden işlem kaydı %+v", e)
	}
	if e := pg.Txs[1]; e.Direction != "in" || !e.Coinbase || e.Height != 1 {
		t.Fatalf("kazım ödülü kaydı %+v", e)
	}
	// Alıcı öteki hesaptır ve blokları da o kazdı: geçmişi sayfalara bölünür, imleç sonraki sayfayı verir.
	first, err := c.History(other.Address(), "")
	if err != nil || len(first.Txs) == 0 {
		t.Fatalf("alıcının geçmişi: %v", err)
	}
	seen := 0
	for _, e := range first.Txs {
		if e.TxID == tx.ID() && e.Direction == "in" && !e.Coinbase {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("alıcının geçmişinde ödeme %d kez", seen)
	}

	// İşlem kabulü kapalı düğüm (havuzsuz): politika 503, bakiye yanıtında spendable yok.
	closed := serve(t, network.NewAPIServer(":0", n.bc).Handler())
	if _, err := closed.Policy(k.Address()); !errors.As(err, &ne) || ne.Status != http.StatusServiceUnavailable {
		t.Fatalf("havuzsuz düğümün politikası: %v", err)
	}
	if _, err := closed.Balance(k.Address()); !errors.Is(err, ErrNodeResponse) {
		t.Fatalf("havuzsuz düğümün bakiyesi: %v", err)
	}
}
