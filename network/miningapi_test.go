package network

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/core"
	"quantum-bitcoin/workapi"
)

const testToken = "0123456789abcdef0123456789abcdef"

type miningFixture struct {
	bc  *core.Blockchain
	api *MiningAPI
	h   http.Handler
	be  core.MineBackend
}

func newMiningFixture(t *testing.T, ps *P2PServer) *miningFixture {
	t.Helper()
	api, err := NewMiningAPI(ps, minerAddr(t), testToken)
	if err != nil {
		t.Fatal(err)
	}
	api.hold = 50 * time.Millisecond
	api.known = newIPRateLimiter(1_000_000, 1_000_000)
	api.miner.checkDelay = time.Hour
	be, err := core.NewCPUBackend(core.RegtestParams, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { api.Shutdown(context.Background()) })
	return &miningFixture{bc: ps.Blockchain, api: api, h: api.Handler(), be: be}
}

func (f *miningFixture) do(method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (f *miningFixture) work(t *testing.T, known string) workapi.Work {
	t.Helper()
	code, body := f.do("GET", "/work?known="+known, "")
	var w workapi.Work
	if code != http.StatusOK || json.Unmarshal([]byte(body), &w) != nil {
		t.Fatalf("iş alınamadı: %d %s", code, body)
	}
	return w
}

// solve işin blok hedefini karşılayan (ok) ya da karşılamayan bir nonce bulur.
func (f *miningFixture) solve(t *testing.T, w workapi.Work, ok bool) string {
	t.Helper()
	raw, err := hex.DecodeString(w.Header)
	if err != nil || len(raw) != core.HeaderSize {
		t.Fatalf("başlık %q: %v", w.Header, err)
	}
	b := core.ParseHeader([core.HeaderSize]byte(raw))
	target, err := core.TargetFromBits(b.Bits)
	if err != nil {
		t.Fatal(err)
	}
	var tgt [32]byte
	target.FillBytes(tgt[:])
	for n := uint64(0); n < 1<<16; n++ {
		b.Nonce = n
		hit, err := b.PowHit(core.RegtestParams, b.Index)
		if err != nil {
			t.Fatal(err)
		}
		if (string(hit[:]) <= string(tgt[:])) == ok {
			return fmt.Sprintf("%016x", n)
		}
	}
	t.Fatal("nonce bulunamadı")
	return ""
}

func submitBody(id, nonce string) string { return fmt.Sprintf(`{"id":%q,"nonce":%q}`, id, nonce) }

func TestMiningAPIAuth(t *testing.T) {
	f := newMiningFixture(t, NewP2PServer(":0", newChain(t)))
	for name, set := range map[string]func(h http.Header){
		"yok":         func(http.Header) {},
		"yanlış":      func(h http.Header) { h.Set("Authorization", "Bearer "+strings.Repeat("0", 32)) },
		"öneksiz":     func(h http.Header) { h.Set("Authorization", testToken) },
		"boş":         func(h http.Header) { h.Set("Authorization", "Bearer ") },
		"temel":       func(h http.Header) { h.Set("Authorization", "Basic "+testToken) },
		"kısaltılmış": func(h http.Header) { h.Set("Authorization", "Bearer "+testToken[:31]) },
		"iki başlık": func(h http.Header) {
			h.Add("Authorization", "Bearer yanlis")
			h.Add("Authorization", "Bearer "+testToken)
		},
	} {
		for _, target := range []string{"GET /work", "POST /submit", "GET /yok"} {
			method, path, _ := strings.Cut(target, " ")
			r := httptest.NewRequest(method, path, strings.NewReader("{}"))
			set(r.Header)
			w := httptest.NewRecorder()
			f.h.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized {
				t.Errorf("%s, %s: %d, beklenen 401", name, target, w.Code)
			}
			if strings.Contains(w.Body.String(), testToken) {
				t.Errorf("%s, %s: yanıt anahtarı içeriyor", name, target)
			}
		}
	}
	if len(f.api.works) != 0 {
		t.Fatal("yetkisiz istek iş kurdurdu")
	}
	if _, err := NewMiningAPI(f.api.ps, f.api.account, "kisa"); !errors.Is(err, workapi.ErrToken) {
		t.Fatalf("kısa anahtar: %v", err)
	}
	if _, err := NewMiningAPI(f.api.ps, "adres degil", testToken); err == nil {
		t.Fatal("geçersiz hesap kabul edildi")
	}
}

// TestMiningAPIRateLimit yetkisiz istek selinin kesildiğini, aynı adresteki anahtarlı isteklerin bundan
// etkilenmediğini ve onların da kendi sınırı olduğunu sınar.
func TestMiningAPIRateLimit(t *testing.T) {
	f := newMiningFixture(t, NewP2PServer(":0", newChain(t)))
	f.api.known = newIPRateLimiter(miningRatePerSec, miningRateBurst)
	limited := 0
	for i := 0; i < 2*miningRateBurst; i++ {
		r := httptest.NewRequest("POST", "/submit", strings.NewReader("{}"))
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code == http.StatusTooManyRequests {
			limited++
		} else if w.Code != http.StatusUnauthorized {
			t.Fatalf("%d. istek %d", i, w.Code)
		}
	}
	if limited == 0 {
		t.Fatal("istek seli sınırlanmadı")
	}
	if code, body := f.do("GET", "/work", ""); code != http.StatusOK {
		t.Fatalf("yetkisiz sel anahtarlı isteği engelledi: %d %s", code, body)
	}
	for limited = 0; limited < 2*miningRateBurst; limited++ {
		if code, _ := f.do("GET", "/submit", ""); code == http.StatusTooManyRequests {
			return
		}
	}
	t.Fatal("anahtarlı istekler sınırsız")
}

// TestMiningAPIConcurrentRepeat aynı bloğun aynı anda birçok kez gönderilmesinde her yanıtın başarı
// olduğunu ve bloğun bir kez eklendiğini sınar: havuz zaman aşımından sonra yeniden dener.
func TestMiningAPIConcurrentRepeat(t *testing.T) {
	f := newMiningFixture(t, NewP2PServer(":0", newChain(t)))
	w := f.work(t, "")
	body := `{"id":"` + w.ID + `","nonce":"` + f.solve(t, w, true) + `"}`
	codes := make(chan int, 16)
	for i := 0; i < cap(codes); i++ {
		go func() { code, _ := f.do("POST", "/submit", body); codes <- code }()
	}
	for i := 0; i < cap(codes); i++ {
		if code := <-codes; code != http.StatusOK {
			t.Errorf("yinelenen gönderim %d", code)
		}
	}
	if n := f.api.miner.mined.Load(); n != 1 {
		t.Fatalf("blok %d kez sayıldı", n)
	}
}

// TestMiningAPIExtendsChain dışarıda çözülen işin zinciri uzattığını, ödülün ayarlanan hesaba
// gittiğini, PoW dönemi (regtest'te 4 blok) sınırlarının geçildiğini ve bloğun ikinci düğüme
// ulaştığını sınar.
func TestMiningAPIExtendsChain(t *testing.T) {
	peer := startNode(t, time.Hour)
	node := startNode(t, time.Hour, peer.addr)
	f := newMiningFixture(t, node.ps)
	for h := int64(1); h <= 9; h++ {
		w := f.work(t, "")
		if w.Height != h || w.Network != "regtest" || w.GenesisHash != core.RegtestParams.GenesisHash ||
			w.Address != addrOf(t, f.api.account) || w.TxCount != 1 || w.Reward != core.BlockSubsidy(h, core.RegtestParams) {
			t.Fatalf("iş %+v", w)
		}
		nonce := f.solve(t, w, true)
		code, body := f.do("POST", "/submit", submitBody(w.ID, nonce))
		var r workapi.Result
		if code != http.StatusOK || json.Unmarshal([]byte(body), &r) != nil {
			t.Fatalf("blok %d alınmadı: %d %s", h, code, body)
		}
		if tip := f.bc.TipHeader(); r.Hash != tip.Hash || r.Height != h || tip.Index != h {
			t.Fatalf("yanıt %+v, uç %+v", r, tip)
		}
		b, err := f.bc.BlockByHash(r.Hash)
		if err != nil || b.Transactions[0].Receiver != f.api.account {
			t.Fatalf("ödül alıcısı yanlış (%v)", err)
		}
		// Yanıtı kaybolan istek yinelenir: aynı yanıt, ikinci blok yok.
		if again, second := f.do("POST", "/submit", submitBody(w.ID, nonce)); again != code || second != body || f.bc.TipHash() != r.Hash {
			t.Fatalf("yineleme: %d %s", again, second)
		}
		deadline := time.Now().Add(20 * time.Second)
		for peer.bc.TipHash() != r.Hash {
			if time.Now().After(deadline) {
				t.Fatalf("ikinci düğüm %d. bloğu almadı", h)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if n := f.api.miner.mined.Load(); n != 9 {
		t.Fatalf("sayılan blok %d, beklenen 9", n)
	}
}

func TestMiningAPISubmitRejects(t *testing.T) {
	f := newMiningFixture(t, NewP2PServer(":0", newChain(t)))
	w := f.work(t, "")
	good := f.solve(t, w, true)
	tip := f.bc.TipHash()
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"PoW yok":          {submitBody(w.ID, f.solve(t, w, false)), http.StatusUnprocessableEntity},
		"bilinmeyen iş":    {submitBody(strings.Repeat("0", 32), good), http.StatusNotFound},
		"boş kimlik":       {submitBody("", good), http.StatusNotFound},
		"kısa nonce":       {submitBody(w.ID, good[1:]), http.StatusBadRequest},
		"uzun nonce":       {submitBody(w.ID, "00"+good), http.StatusBadRequest},
		"büyük harf nonce": {submitBody(w.ID, "ABCDEFABCDEFABCD"), http.StatusBadRequest},
		"hex değil":        {submitBody(w.ID, "zzzzzzzzzzzzzzzz"), http.StatusBadRequest},
		"boş gövde":        {"", http.StatusBadRequest},
		"dizi":             {"[]", http.StatusBadRequest},
		"fazla alan":       {`{"id":"` + w.ID + `","nonce":"` + good + `","block":{}}`, http.StatusBadRequest},
		"iki nesne":        {submitBody(w.ID, good) + submitBody(w.ID, good), http.StatusBadRequest},
		"çok büyük":        {`{"id":"` + strings.Repeat("a", 1<<20) + `"}`, http.StatusBadRequest},
	} {
		if code, body := f.do("POST", "/submit", tc.body); code != tc.want {
			t.Errorf("%s: %d %s, beklenen %d", name, code, body, tc.want)
		}
	}
	if code, _ := f.do("GET", "/submit", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET /submit: %d", code)
	}
	if code, _ := f.do("POST", "/work", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("POST /work: %d", code)
	}
	if f.bc.TipHash() != tip {
		t.Fatal("reddedilen istek zinciri değiştirdi")
	}

	// İş verildikten sonra uç değişti: çözüm geçerli olsa da bayattır.
	mineN(t, f.bc, 1)
	tip = f.bc.TipHash()
	if code, body := f.do("POST", "/submit", submitBody(w.ID, good)); code != http.StatusConflict {
		t.Fatalf("bayat iş: %d %s", code, body)
	}
	if f.bc.TipHash() != tip {
		t.Fatal("bayat blok ucu değiştirdi")
	}
}

// TestMiningAPIPaused kazım duraklatılmışken iş verilmediğini ve önceden verilmiş işin bloğunun
// alınmadığını sınar (core/behind.go).
func TestMiningAPIPaused(t *testing.T) {
	bc, tip := behindChain(t)
	f := newMiningFixture(t, NewP2PServer(":0", bc))
	bc.SetMineWhileBehind(true)
	w := f.work(t, "")
	nonce := f.solve(t, w, true)
	bc.SetMineWhileBehind(false)
	if code, body := f.do("GET", "/work", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("duraklamada iş verildi: %d %s", code, body)
	}
	if code, body := f.do("POST", "/submit", submitBody(w.ID, nonce)); code != http.StatusServiceUnavailable {
		t.Fatalf("duraklamada blok alındı: %d %s", code, body)
	}
	if bc.TipHash() != tip {
		t.Fatal("duraklamada uç değişti")
	}
	bc.SetMineWhileBehind(true)
	if code, body := f.do("POST", "/submit", submitBody(w.ID, nonce)); code != http.StatusOK {
		t.Fatalf("-mine-while-behind ile blok alınmadı: %d %s", code, body)
	}
}

// TestMiningAPIWorkCache işin istek başına yeniden kurulmadığını, eskiyince yenilendiğini ve saklanan
// işlerin sınırlı olduğunu sınar.
func TestMiningAPIWorkCache(t *testing.T) {
	f := newMiningFixture(t, NewP2PServer(":0", newChain(t)))
	first := f.work(t, "")
	made := f.api.latest().made
	begin := time.Now()
	if again := f.work(t, first.ID); again.ID != first.ID || time.Since(begin) < f.api.hold {
		t.Fatalf("bekletme: iş %s, süre %s", again.ID, time.Since(begin))
	}
	if !f.api.latest().made.Equal(made) {
		t.Fatal("iş her istekte yeniden kuruluyor")
	}
	f.api.refresh = 0
	deadline := time.Now().Add(20 * time.Second)
	for f.work(t, "").ID == first.ID { // damga saniyeliktir: yeni iş en geç bir saniye sonra farklıdır
		if time.Now().After(deadline) {
			t.Fatal("eskiyen iş yenilenmedi")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if w, _ := f.api.find(first.ID); w == nil {
		t.Fatal("aynı uçta önceki iş unutuldu")
	}
	for i := 0; i < maxWorks+2; i++ {
		mineN(t, f.bc, 1)
		f.work(t, "")
	}
	if n := len(f.api.works); n != maxWorks {
		t.Fatalf("saklanan iş %d, beklenen %d", n, maxWorks)
	}
	if code, _ := f.do("POST", "/submit", submitBody(first.ID, "0000000000000000")); code != http.StatusNotFound {
		t.Fatalf("atılmış iş: %d", code)
	}
}

// TestMiningAPIWaiters uç değişiminin bekleyen isteği uyandırdığını, bekleyen sayısının sınırlı
// olduğunu ve kapanışın bekleyenleri bıraktığını sınar.
func TestMiningAPIWaiters(t *testing.T) {
	f := newMiningFixture(t, NewP2PServer(":0", newChain(t)))
	f.api.hold = time.Hour
	w := f.work(t, "")
	type result struct {
		code int
		body string
	}
	wait := func(known string) chan result {
		ch := make(chan result, 1)
		go func() {
			code, body := f.do("GET", "/work?known="+known, "")
			ch <- result{code, body}
		}()
		return ch
	}
	receive := func(ch chan result) result {
		t.Helper()
		select {
		case r := <-ch:
			return r
		case <-time.After(20 * time.Second):
			t.Fatal("bekleyen istek dönmedi")
			return result{}
		}
	}
	waiter := wait(w.ID)
	mineN(t, f.bc, 1)
	if r := receive(waiter); r.code != http.StatusOK || strings.Contains(r.body, w.ID) {
		t.Fatalf("uç değişti: %d %s", r.code, r.body)
	}

	w = f.work(t, "")
	var all []chan result
	for i := 0; i < maxWorkWaiters; i++ {
		all = append(all, wait(w.ID))
	}
	for len(f.api.waiters) < maxWorkWaiters {
		time.Sleep(time.Millisecond)
	}
	if code, _ := f.do("GET", "/work", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("bekleyen sınırı aşıldı: %d", code)
	}
	f.api.Shutdown(context.Background())
	for _, ch := range all {
		if r := receive(ch); r.code != http.StatusServiceUnavailable {
			t.Fatalf("kapanış: %d %s", r.code, r.body)
		}
	}
}

// TestMiningAPIListen şifresiz arayüzün yalnızca yerel adreste açıldığını sınar.
func TestMiningAPIListen(t *testing.T) {
	f := newMiningFixture(t, NewP2PServer(":0", newChain(t)))
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0"} {
		if ln, err := f.api.Listen(addr, "", ""); !errors.Is(err, ErrMiningAPIPlain) {
			if ln != nil {
				ln.Close()
			}
			if addr != "[::]:0" || err == nil { // IPv6'sız makinede açılamaması da ret sayılır
				t.Errorf("%s: %v", addr, err)
			}
		}
	}
	if _, err := f.api.Listen("127.0.0.1:0", "yalniz-sertifika", ""); err == nil {
		t.Error("anahtarsız sertifika kabul edildi")
	}
	ln, err := f.api.Listen("127.0.0.1:0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.api.Serve(ln) }()
	resp, err := http.Get("http://" + ln.Addr().String() + "/work")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anahtarsız istek: %d", resp.StatusCode)
	}
	f.api.Shutdown(context.Background())
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
