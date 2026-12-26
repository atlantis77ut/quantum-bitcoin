package pool

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/core"
	"quantum-bitcoin/workapi"
)

func TestShareTarget(t *testing.T) {
	block := new(big.Int).Sub(new(big.Int).Div(twoTo256, big.NewInt(1<<30)), big.NewInt(1))
	for _, tc := range []struct {
		work float64
		want *big.Int
	}{
		{1 << 20, new(big.Int).Sub(new(big.Int).Div(twoTo256, big.NewInt(1<<20)), big.NewInt(1))},
		{1 << 30, block},
		{1 << 40, block}, // blok hedefinden zor pay olmaz
		{math.Inf(1), block},
		{math.MaxFloat64, block},
		{1, new(big.Int).Sub(twoTo256, big.NewInt(1))},
		{0, new(big.Int).Sub(twoTo256, big.NewInt(1))},
		{-5, new(big.Int).Sub(twoTo256, big.NewInt(1))},
		{math.NaN(), new(big.Int).Sub(twoTo256, big.NewInt(1))},
	} {
		if got := shareTarget(tc.work, block); got.Cmp(tc.want) != 0 {
			t.Errorf("iş %g: hedef %x, beklenen %x", tc.work, got, tc.want)
		}
	}
	for _, w := range []int64{1, 2, 1 << 16, 1 << 40} {
		target := new(big.Int).Sub(new(big.Int).Div(twoTo256, big.NewInt(w)), big.NewInt(1))
		if got := targetWork(target); got.Int64() != w {
			t.Errorf("hedefin işi %s, beklenen %d", got, w)
		}
	}
}

func TestVardiff(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, hint := range []float64{0, -1, math.NaN(), math.Inf(1), 2 * maxHashrateHint} {
		if v := newVardiff(hint, minShareWork, now); v.work != defaultShareWork {
			t.Errorf("ipucu %g: %g", hint, v.work)
		}
	}
	if v := newVardiff(1, minShareWork, now); v.work != minShareWork {
		t.Errorf("çok küçük ipucu tabana çekilmedi: %g", v.work)
	}
	v := newVardiff(1e6, minShareWork, now)
	if v.work != 1e7 {
		t.Fatalf("ilk zorluk %g", v.work)
	}
	v.shares, v.done = 1, 1e7
	if v.next(now.Add(5*time.Second)) != 1e7 || v.shares != 1 {
		t.Fatal("pencere dolmadan zorluk değişti")
	}
	v.shares, v.done = 3, 3e7
	if v.next(now.Add(30*time.Second)) != 1e7 || v.shares != 0 {
		t.Fatal("hedeflenen hızda zorluk değişti ya da pencere sıfırlanmadı")
	}
	now = now.Add(30 * time.Second)
	v.shares, v.done = retargetShares, retargetShares*1e7
	if got := v.next(now.Add(time.Second)); got != 4e7 { // 120 kat hızlı: adım başına en çok 4 kat
		t.Fatalf("hızlı kazıcı: %g", got)
	}
	now = now.Add(time.Second)
	for i := 0; i < 20; i++ {
		now = now.Add(time.Minute)
		v.next(now)
	}
	if v.work != minShareWork {
		t.Fatalf("pay gelmeyince zorluk tabana inmedi: %g", v.work)
	}
	if v.next(now.Add(-time.Hour)) != minShareWork {
		t.Fatal("geri giden saat zorluğu değiştirdi")
	}
	// Ölçüm pay sayısı değil yapılan iştir: kolay paylar zorluğu şişirmez.
	v = newVardiff(1e6, minShareWork, now)
	v.count(big.NewInt(89e6))
	for i := 0; i < 100; i++ {
		v.count(big.NewInt(10_000))
	}
	if v.done != 90e6 || v.shares != 101 {
		t.Fatalf("sayılan iş %g, pay %d", v.done, v.shares)
	}
	if got := v.next(now.Add(30 * time.Second)); got != 3e7 {
		t.Fatalf("farklı zorlukta paylardan sonra %g, beklenen 3e7", got)
	}
}

func TestLedger(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kayit")
	l, err := OpenLedger(dir, core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	huge := new(big.Int).Lsh(big.NewInt(1), 200)
	add := func(h int64, addr string, w *big.Int) {
		t.Helper()
		if err := l.AddShare(h, addr, w); err != nil {
			t.Fatal(err)
		}
	}
	add(9, "a", big.NewInt(100)) // aralık dışı
	add(10, "a", big.NewInt(1))
	add(10, "a", big.NewInt(2))
	add(16, "a", big.NewInt(3)) // 0x10: onaltılık sıra
	add(16, "b", big.NewInt(18))
	add(17, "a", huge) // aralık dışı
	for _, h := range []int64{9, 10, 16, 17} {
		if err := l.AddBlock(BlockEntry{Height: h, Hash: strings.Repeat("a", 64), Address: "a", Reward: 5}); err != nil {
			t.Fatal(err)
		}
	}
	if l.AddShare(-1, "a", big.NewInt(1)) == nil || l.AddShare(1, "a", new(big.Int)) == nil {
		t.Fatal("geçersiz pay kaydedildi")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := OpenLedger(dir, core.TestnetParams); !errors.Is(err, ErrLedgerNetwork) {
		t.Fatalf("başka ağın kaydı açıldı: %v", err)
	}
	if l, err = OpenLedger(dir, core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	r, err := l.Report(10, 16)
	if err != nil {
		t.Fatal(err)
	}
	if r.TotalWork != "24" || len(r.Shares) != 2 || r.Shares[0] != (AddressShares{"b", 1, "18", 75}) ||
		r.Shares[1] != (AddressShares{"a", 3, "6", 25}) {
		t.Fatalf("rapor %+v", r)
	}
	if len(r.Blocks) != 2 || r.Blocks[0].Height != 10 || r.Blocks[1].Height != 16 {
		t.Fatalf("bloklar %+v", r.Blocks)
	}
	if r, err = l.Report(17, 17); err != nil || r.TotalWork != huge.String() {
		t.Fatalf("büyük iş %+v %v", r, err)
	}
	if r, err = l.Report(100, 200); err != nil || r.TotalWork != "0" || len(r.Shares) != 0 {
		t.Fatalf("boş aralık %+v %v", r, err)
	}
	for _, rng := range [][2]int64{{-1, 5}, {5, 4}, {0, maxReportHeights}} {
		if _, err := l.Report(rng[0], rng[1]); !errors.Is(err, errLedgerRange) {
			t.Errorf("aralık %v: %v", rng, err)
		}
	}
	if _, err := l.Report(math.MaxInt64-1, math.MaxInt64); err != nil {
		t.Errorf("en büyük yükseklik: %v", err)
	}
	if err := l.db.Put(shareKey(300, "a"), []byte(`{"shares":1}`), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Report(300, 300); err == nil {
		t.Error("bozuk kayıt sessizce okundu")
	}
	if l.AddShare(300, "a", big.NewInt(1)) == nil {
		t.Error("bozuk kaydın üstüne yazıldı")
	}
}

// testWork regtest'in ağ kimliğiyle, bits hedefli bir iş üretir.
func testWork(t *testing.T, height int64, bits uint32, parent byte, stamp int64) workapi.Work {
	t.Helper()
	b := &core.Block{Version: core.BlockVersion, Index: height, Timestamp: stamp, Bits: bits,
		PrevHash: strings.Repeat(string("0123456789abcdef"[parent%16]), 64), MerkleRoot: strings.Repeat("1", 64)}
	hdr, err := b.HeaderBytes()
	if err != nil {
		t.Fatal(err)
	}
	id := core.ParseHeader(hdr).Hash[:32]
	return workapi.Work{ID: id, Network: "regtest", GenesisHash: core.RegtestParams.GenesisHash, Address: testAddress(t, 1),
		Height: height, Header: hexText(hdr[:]), TxCount: 1, Reward: 50}
}

func TestNewWorkRejects(t *testing.T) {
	good := testWork(t, 5, core.RegtestParams.Bits, 1, 1000)
	if _, err := newWork(&good, core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	zeros := strings.Repeat("0", 192)
	for name, change := range map[string]func(w *workapi.Work){
		"ağ":               func(w *workapi.Work) { w.Network = "testnet" },
		"genesis":          func(w *workapi.Work) { w.GenesisHash = strings.Repeat("0", 64) },
		"adres":            func(w *workapi.Work) { w.Address = "x" },
		"kimlik":           func(w *workapi.Work) { w.ID = "../submit" },
		"yükseklik":        func(w *workapi.Work) { w.Height++ },
		"başlık boş":       func(w *workapi.Work) { w.Header = "" },
		"başlık kısa":      func(w *workapi.Work) { w.Header = w.Header[2:] },
		"başlık büyük":     func(w *workapi.Work) { w.Header = strings.ToUpper(w.Header[:190]) + "AB" },
		"nonce dolu":       func(w *workapi.Work) { w.Header = "01" + w.Header[2:] },
		"sürüm":            func(w *workapi.Work) { w.Header = w.Header[:16] + "00000002" + w.Header[24:] },
		"hedef sıfır":      func(w *workapi.Work) { w.Header = w.Header[:56] + "00000000" + w.Header[64:] },
		"sıfır başlık":     func(w *workapi.Work) { w.Header, w.Height = zeros, 0 },
		"negatif ödül":     func(w *workapi.Work) { w.Reward = -1 },
		"negatif başlık":   func(w *workapi.Work) { w.Header, w.Height = w.Header[:24]+strings.Repeat("f", 16)+w.Header[40:], -1 },
		"kimlik eksikliği": func(w *workapi.Work) { w.ID = "" },
	} {
		w := good
		change(&w)
		if _, err := newWork(&w, core.RegtestParams); err == nil {
			t.Errorf("%s: iş kabul edildi", name)
		}
	}
}

func TestNodeURLRules(t *testing.T) {
	for url, ok := range map[string]bool{
		"http://127.0.0.1:9101": true, "http://localhost:9101/": true, "http://[::1]:9101": true, "https://dugum.example:9101": true,
		"http://dugum.example:9101": false, "http://10.0.0.1:9101": false, "ftp://127.0.0.1": false, "127.0.0.1:9101": false,
		"http://a:b@127.0.0.1": false, "http://127.0.0.1/yol": false, "http://127.0.0.1?x=1": false, "http://127.0.0.1.example": false,
	} {
		if _, err := NewNodeClient(url, "", "", core.RegtestParams); (err == nil) != ok {
			t.Errorf("%s: %v", url, err)
		}
	}
}

// TestNodeTLS sertifikanın doğrulandığını ve erişim anahtarının yönlendirmeyle başka yere gitmediğini sınar.
func TestNodeTLS(t *testing.T) {
	var auth []string
	work := testWork(t, 5, core.RegtestParams.Bits, 1, 1000)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("yönlendirme izlendi")
	}))
	defer other.Close()
	redirect := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		if redirect {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			return
		}
		writeJSON(w, http.StatusOK, work)
	}))
	defer srv.Close()
	srv.Config.ErrorLog = nil
	ca := filepath.Join(t.TempDir(), "ca.pem")
	writeCert(t, ca, srv.Certificate())

	c, err := NewNodeClient(srv.URL, "gizli", ca, core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	if w, err := c.Work(context.Background(), ""); err != nil || w.id != work.ID {
		t.Fatalf("iş alınamadı: %v", err)
	}
	if len(auth) != 1 || auth[0] != "Bearer gizli" {
		t.Fatalf("erişim anahtarı %q", auth)
	}
	redirect = true
	if _, err := c.Work(context.Background(), ""); err == nil {
		t.Fatal("yönlendirme yanıt sayıldı")
	}
	c, err = NewNodeClient(srv.URL, "gizli", "", core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Work(context.Background(), ""); err == nil || len(auth) != 2 {
		t.Fatalf("tanınmayan sertifikaya anahtar gönderildi: %v", err)
	}
	if err := os.WriteFile(ca, []byte("sertifika degil"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewNodeClient(srv.URL, "", ca, core.RegtestParams); err == nil {
		t.Fatal("bozuk kök sertifika dosyası kabul edildi")
	}
}

func writeCert(t *testing.T, path string, cert *x509.Certificate) {
	t.Helper()
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMinerConfigRules(t *testing.T) {
	be, err := core.NewCPUBackend(core.RegtestParams, 1)
	if err != nil {
		t.Fatal(err)
	}
	base := MinerConfig{Params: core.RegtestParams, URL: "tcp://127.0.0.1:1", Address: testAddress(t, 2), Worker: "rig-1", Backend: be}
	for name, tc := range map[string]struct {
		change func(c *MinerConfig)
		ok     bool
	}{
		"yerel":           {func(c *MinerConfig) {}, true},
		"uzak şifresiz":   {func(c *MinerConfig) { c.URL = "tcp://havuz.example:1" }, false},
		"izinli şifresiz": {func(c *MinerConfig) { c.URL, c.AllowInsecure = "tcp://havuz.example:1", true }, true},
		"tls":             {func(c *MinerConfig) { c.URL = "tls://havuz.example:1" }, true},
		"kapısız":         {func(c *MinerConfig) { c.URL = "tcp://127.0.0.1" }, false},
		"http":            {func(c *MinerConfig) { c.URL = "http://127.0.0.1:1" }, false},
		"adres yok":       {func(c *MinerConfig) { c.Address = "" }, false},
		"başka ağ":        {func(c *MinerConfig) { c.Params = core.TestnetParams }, false},
		"işçi adı":        {func(c *MinerConfig) { c.Worker = "a b" }, false},
		"uzun işçi adı":   {func(c *MinerConfig) { c.Worker = strings.Repeat("a", maxWorkerName+1) }, false},
		"arka uç yok":     {func(c *MinerConfig) { c.Backend = nil }, false},
	} {
		c := base
		tc.change(&c)
		if _, err := NewMiner(c); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
