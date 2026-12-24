package core

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// fakeBackend kazım arka ucu seam'ini GPU'suz sınar.
type fakeBackend struct {
	calls int
	scan  func(hdr [HeaderSize]byte, tgt [32]byte, start, count uint64) (uint64, bool, error)
}

func (f *fakeBackend) Scan(hdr [HeaderSize]byte, tgt [32]byte, start, count uint64) (uint64, bool, error) {
	f.calls++
	return f.scan(hdr, tgt, start, count)
}

func (f *fakeBackend) RoundSize() uint64 {
	return 64
}

func (f *fakeBackend) Name() string {
	return "sahte"
}

// scanFunc arka uç taramasının imzasıdır (MineBackend.Scan).
type scanFunc = func(hdr [HeaderSize]byte, tgt [32]byte, start, count uint64) (uint64, bool, error)

// scanHeight taramaya verilen başlığın yükseklik alanıdır. Scan yüksekliği ve ağı taşımaz; sahte arka
// uçlar, tasarımdaki gerçek arka uç gibi (docs/MAINNET-ONCESI.md madde 7), yüksekliği başlıktan okur,
// ağı kurulurken alır.
func scanHeight(hdr *[HeaderSize]byte) int64 {
	return int64(binary.BigEndian.Uint64(hdr[headerHeightStart:headerHeightEnd]))
}

// cpuScan doğru davranan arka ucun CPU karşılığıdır: p ağında işlemci kazımının taramasını
// (scanNonces) çalıştırır.
func cpuScan(p *Params) scanFunc {
	return func(hdr [HeaderSize]byte, tgt [32]byte, start, count uint64) (uint64, bool, error) {
		n, ok, _, err := scanNonces(p, hdr, scanHeight(&hdr), start, count, &tgt, nil)
		return n, ok, err
	}
}

// lyingScan iş ispatı taşımayan bir nonce'u "buldum" diye döndüren arka uçtur: start'tan başlayarak
// isabeti (p ağında, test yardımcısının hesabıyla) hedefi karşılamayan ilk nonce.
func lyingScan(p *Params) scanFunc {
	return func(hdr [HeaderSize]byte, tgt [32]byte, start, count uint64) (uint64, bool, error) {
		for n := start; ; n++ {
			binary.BigEndian.PutUint64(hdr[:headerNonceSize], n)
			if hit := testHit(p, &hdr, scanHeight(&hdr)); !meetsTargetBytes(&hit, &tgt) {
				return n, true, nil
			}
		}
	}
}

// sha256dScan eski SHA256d arka ucunun davranışıdır: blok kimliği (başlığın SHA256d özeti) hedefi
// karşılayan bir nonce'u "buldum" diye döndürür. Bu zincirde iş ispatı kimlik değil isabettir; örnek
// iki değeri ayırsın diye isabeti de hedefi karşılayan nonce'lar atlanır.
func sha256dScan(p *Params) scanFunc {
	return func(hdr [HeaderSize]byte, tgt [32]byte, start, count uint64) (uint64, bool, error) {
		for n := start; ; n++ {
			binary.BigEndian.PutUint64(hdr[:headerNonceSize], n)
			id, hit := hashHeader(hdr[:]), testHit(p, &hdr, scanHeight(&hdr))
			if meetsTargetBytes(&id, &tgt) && !meetsTargetBytes(&hit, &tgt) {
				return n, true, nil
			}
		}
	}
}

// Doğru arka uçla kazılan blok geçerlidir ve arka uç kullanımda kalır.
func TestMineBackendUsed(t *testing.T) {
	bc := newTestChain(t)
	fb := &fakeBackend{scan: cpuScan(bc.params)}
	bc.SetMineBackend(fb)
	b, err := bc.AddBlock(nil, newKey(t).AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if fb.calls == 0 || !bc.MineBackendActive() {
		t.Fatalf("arka uç çağrıları %d, etkin %v", fb.calls, bc.MineBackendActive())
	}
	if !minedOK(t, bc.params, b) {
		t.Fatalf("geçersiz blok %s", b.Hash)
	}
}

// Arka ucun iş ispatı taşımayan nonce'u CPU doğrulamasında (checkNonce: tek PoW giriş noktası)
// yakalanır: blok bu nonce'la dönmez, arka uç devre dışı kalır ve kazım CPU ile geçerli blok üretir.
// İkinci örnek eski SHA256d arka ucudur: bulduğu nonce'la blok kimliği hedefi karşılar, isabet
// karşılamaz; kimlik iş ispatı sayılsaydı bu blok geçerli olurdu.
func TestMineBackendBadNonceFallsBack(t *testing.T) {
	for _, c := range []struct {
		name string
		scan func(p *Params) scanFunc
	}{
		{"hedefi karşılamayan nonce", lyingScan},
		{"yalnızca SHA256d kimliği hedefi karşılayan nonce", sha256dScan},
	} {
		bc := newTestChain(t)
		inner := c.scan(bc.params)
		var bad []uint64
		fb := &fakeBackend{scan: func(hdr [HeaderSize]byte, tgt [32]byte, start, count uint64) (uint64, bool, error) {
			n, found, err := inner(hdr, tgt, start, count)
			bad = append(bad, n)
			return n, found, err
		}}
		bc.SetMineBackend(fb)
		b, err := bc.AddBlock(nil, newKey(t).AccountID)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if fb.calls != 1 || bc.MineBackendActive() {
			t.Fatalf("%s: arka uç çağrıları %d, etkin %v", c.name, fb.calls, bc.MineBackendActive())
		}
		if len(bad) != 1 || b.Nonce == bad[0] || !minedOK(t, bc.params, b) {
			t.Fatalf("%s: geçersiz blok %s (nonce %d, sahte nonce'lar %v)", c.name, b.Hash, b.Nonce, bad)
		}
	}
}

// Arka uç hatası da kalıcı devre dışı bırakır ve kazım CPU ile sürer.
func TestMineBackendErrorFallsBack(t *testing.T) {
	bc := newTestChain(t)
	fb := &fakeBackend{scan: func([HeaderSize]byte, [32]byte, uint64, uint64) (uint64, bool, error) {
		return 0, false, errors.New("sürücü hatası")
	}}
	bc.SetMineBackend(fb)
	if _, err := bc.AddBlock(nil, newKey(t).AccountID); err != nil {
		t.Fatal(err)
	}
	if _, err := bc.AddBlock(nil, newKey(t).AccountID); err != nil {
		t.Fatal(err)
	}
	if fb.calls != 1 || bc.MineBackendActive() {
		t.Fatalf("arka uç çağrıları %d, etkin %v", fb.calls, bc.MineBackendActive())
	}
}

// Düğüm kapanırken arka uç, kazım döngüsü dönmeden kapatılabilir: tarama sürerken durdurma istenir ve
// tarama hata döner ("GPU kazıcısı kapatıldı"). Bu arıza sayılmaz: kazım durur, arka uç etkin kalır ve
// CPU'ya düşülmez. Durdurma yokken aynı hata arka ucu devre dışı bırakır (TestMineBackendErrorFallsBack).
func TestMineBackendErrorAfterStopIsNotFailure(t *testing.T) {
	bc := newTestChain(t)
	stop := make(chan struct{})
	fb := &fakeBackend{scan: func([HeaderSize]byte, [32]byte, uint64, uint64) (uint64, bool, error) {
		close(stop) // tarama sürerken kapatma sinyali, ardından arka ucun kapatılması
		return 0, false, errors.New("GPU kazıcısı kapatıldı")
	}}
	bc.SetMineBackend(fb)
	tmpl, err := bc.NewTemplate(nil, newKey(t).AccountID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bc.Mine(tmpl, stop)
	if b != nil || !errors.Is(err, ErrMiningStopped) {
		t.Fatalf("durdurulmuş taramanın hatası: %v %v", b, err)
	}
	if fb.calls != 1 || !bc.MineBackendActive() {
		t.Fatalf("arka uç çağrıları %d, etkin %v", fb.calls, bc.MineBackendActive())
	}
}

// Arka uçla da durdurma ve eskimiş şablon denetimleri turlar arasında sürer.
func TestMineBackendStopAndStale(t *testing.T) {
	bc := newTestChain(t)
	bc.SetMineBackend(&fakeBackend{scan: cpuScan(bc.params)})
	tmpl, err := bc.NewTemplate(nil, newKey(t).AccountID)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	close(stop)
	if _, err := bc.Mine(tmpl, stop); !errors.Is(err, ErrMiningStopped) {
		t.Fatalf("durdurma: %v", err)
	}
	if _, err := bc.AddBlock(nil, newKey(t).AccountID); err != nil {
		t.Fatal(err)
	}
	if _, err := bc.Mine(tmpl, nil); !errors.Is(err, ErrStaleTemplate) {
		t.Fatalf("eskimiş şablon: %v", err)
	}
	if !bc.MineBackendActive() {
		t.Fatal("arka uç gereksiz yere devre dışı kaldı")
	}
}

func TestMeasureBackendHashrate(t *testing.T) {
	if _, err := MeasureBackendHashrate(nil, time.Millisecond); !errors.Is(err, errBadMeasure) {
		t.Fatalf("nil arka uç: %v", err)
	}
	fb := &fakeBackend{scan: cpuScan(testParams)}
	for _, d := range []time.Duration{0, -time.Second} {
		if _, err := MeasureBackendHashrate(fb, d); !errors.Is(err, errBadMeasure) || fb.calls != 0 {
			t.Fatalf("süre %v: %v (arka uç çağrısı %d)", d, err, fb.calls)
		}
	}
	if _, err := MeasureBackendHashrate(zeroRoundBackend{fb}, time.Millisecond); !errors.Is(err, errZeroRound) || fb.calls != 0 {
		t.Fatalf("tur boyu sıfır arka uç: %v (arka uç çağrısı %d)", err, fb.calls)
	}
	rate, err := MeasureBackendHashrate(fb, 10*time.Millisecond)
	if err != nil || !(rate > 0) || fb.calls == 0 {
		t.Fatalf("ölçüm: %v %v %d", rate, err, fb.calls)
	}
	// Arka ucun hatası ölçümü bitirir; hız uydurulmaz.
	boom := errors.New("sürücü hatası")
	failing := &fakeBackend{scan: func([HeaderSize]byte, [32]byte, uint64, uint64) (uint64, bool, error) {
		return 0, false, boom
	}}
	if rate, err := MeasureBackendHashrate(failing, time.Second); rate != 0 || !errors.Is(err, boom) || failing.calls != 1 {
		t.Fatalf("hata veren arka uç: %v %v %d", rate, err, failing.calls)
	}
}
