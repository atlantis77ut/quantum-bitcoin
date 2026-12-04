//go:build opencl

package gpu

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"testing"

	"golang.org/x/crypto/blake2b"

	"quantum-bitcoin/core"
	"quantum-bitcoin/ergo"
)

// autolykosSmallAlloc tek ayırma sınırını 2^10 elemana indirir: küçük tablolar da parçalanır.
const autolykosSmallAlloc = 32 << 10

// openAutolykosTest seçili OpenCL aygıtını (testDevice) küçük, sabit tur boyuyla açar. CI'da
// (QBTC_REQUIRE_OPENCL) aygıt yoksa test başarısız olur; yerelde atlanır.
func openAutolykosTest(t *testing.T) *autolykosMiner {
	t.Helper()
	devs, err := Devices()
	if err != nil || len(devs) == 0 {
		if os.Getenv("QBTC_REQUIRE_OPENCL") != "" {
			t.Fatalf("OpenCL aygıtı yok: %v", err)
		}
		t.Skipf("OpenCL aygıtı yok: %v", err)
	}
	b, err := OpenAutolykos(testDevice(t), MinBatch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b.(*autolykosMiner)
}

// autolykosTestTable Ergo'nun M'siyle n elemanlık, height tohumlu bir tablo kimliğidir.
func autolykosTestTable(n, height uint32) AutolykosTable {
	tbl := AutolykosTable{N: n, M: ergo.M()}
	binary.BigEndian.PutUint32(tbl.H[:], height)
	return tbl
}

// autolykosTestMsg belirlenimci, her baytı dolu bir msg'dir.
func autolykosTestMsg(seed byte) [core.AutolykosMsgSize]byte {
	return sha256.Sum256([]byte{'a', 'k', seed})
}

// autolykosRefElem çekirdekten bağımsız referanstır: tablo elemanının 32 baytı,
// Blake2b256(indeks ‖ h ‖ M).
func autolykosRefElem(index uint32, tbl AutolykosTable) [32]byte {
	buf := make([]byte, 0, 8+len(tbl.M))
	buf = binary.BigEndian.AppendUint32(buf, index)
	buf = append(buf, tbl.H[:]...)
	buf = append(buf, tbl.M...)
	return blake2b.Sum256(buf)
}

// autolykosRefHit çekirdekten bağımsız referanstır: doğrulayıcının (core.AutolykosV2Hit) isabeti.
func autolykosRefHit(t *testing.T, msg [core.AutolykosMsgSize]byte, nonce uint64, tbl AutolykosTable) [32]byte {
	t.Helper()
	var nb [core.AutolykosNonceSize]byte
	binary.BigEndian.PutUint64(nb[:], nonce)
	hit, err := core.AutolykosV2Hit(msg[:], nb[:], tbl.H[:], tbl.N, tbl.M)
	if err != nil {
		t.Fatal(err)
	}
	return hit
}

// autolykosSetTable tabloyu verilen tek ayırma sınırıyla (0: aygıtınki) kurar.
func autolykosSetTable(t *testing.T, m *autolykosMiner, tbl AutolykosTable, maxAlloc uint64) {
	t.Helper()
	if maxAlloc != 0 {
		saved := m.maxAlloc
		m.maxAlloc = maxAlloc
		defer func() { m.maxAlloc = saved }()
	}
	if err := m.SetTable(tbl); err != nil {
		t.Fatalf("N %d: %v", tbl.N, err)
	}
}

// Aygıttaki tablo elemanları referansla aynıdır: ilk, son, parça sınırlarının iki yanı ve tabloya
// yayılmış indeksler. Tek parça, kısa son parçalı beş parça, tam sekiz parça ve 2'nin kuvveti olmayan
// N sınanır.
func TestAutolykosTableMatchesCPU(t *testing.T) {
	m := openAutolykosTest(t)
	cases := []struct {
		n        uint32
		maxAlloc uint64
		chunks   int
	}{
		{4096, 0, 1},
		{5000, autolykosSmallAlloc, 5},
		{8192, autolykosSmallAlloc, 8},
		{70001, 0, 1},
	}
	for _, c := range cases {
		tbl := autolykosTestTable(c.n, 614400)
		autolykosSetTable(t, m, tbl, c.maxAlloc)
		if got := m.chunks(); got != c.chunks {
			t.Fatalf("N %d: %d parça, beklenen %d", c.n, got, c.chunks)
		}
		per := uint32(1) << m.shift
		idx := []uint32{0, 1, c.n - 1}
		for edge := per; edge < c.n; edge += per {
			idx = append(idx, edge-1, edge)
		}
		for i := uint32(0); i < 32; i++ {
			idx = append(idx, (i*2654435761)%c.n)
		}
		for _, i := range idx {
			got, err := m.element(i)
			if err != nil || got != autolykosRefElem(i, tbl) {
				t.Fatalf("N %d, eleman %d: %x (err %v), beklenen %x", c.n, i, got, err, autolykosRefElem(i, tbl))
			}
		}
	}
	if _, err := m.element(70001); err == nil {
		t.Fatal("tablo dışındaki eleman okundu")
	}
}

// Çekirdeğin her nonce için hesapladığı isabet doğrulayıcınınkiyle aynıdır: sıfır, alt sözcükten üst
// sözcüğe elde, 2^64 sarması ve rastgele bir başlangıç; tek parçalı ve parçalı tabloda, iki ayrı
// tohumla.
func TestAutolykosHitsMatchCPU(t *testing.T) {
	m := openAutolykosTest(t)
	const count = 32
	starts := []uint64{0, 0x00000000_FFFFFFF0, math.MaxUint64 - count/2 + 1, 0x12345678_9ABCDEF0}
	cases := []struct {
		n, height uint32
		maxAlloc  uint64
	}{
		{4096, 614400, 0},
		{5000, 1, autolykosSmallAlloc},
	}
	for ci, c := range cases {
		tbl := autolykosTestTable(c.n, c.height)
		autolykosSetTable(t, m, tbl, c.maxAlloc)
		msg := autolykosTestMsg(byte(ci))
		for _, start := range starts {
			hits, err := m.hits(msg, start, count)
			if err != nil {
				t.Fatal(err)
			}
			for i, hit := range hits {
				if want := autolykosRefHit(t, msg, start+uint64(i), tbl); hit != want {
					t.Fatalf("N %d, nonce %x: isabet %x, beklenen %x", c.n, start+uint64(i), hit, want)
				}
			}
		}
	}
}

// Her aralıkta en küçük isabet hedef olur: tarama yalnızca o nonce'u bulmalı ve aynı isabeti
// vermelidir. Hedef bir eksiltilince hiçbir nonce bulunmamalıdır (<= kuralının sınırı).
func TestAutolykosScanBoundary(t *testing.T) {
	m := openAutolykosTest(t)
	tbl := autolykosTestTable(5000, 614400)
	autolykosSetTable(t, m, tbl, autolykosSmallAlloc)
	const count = 64
	starts := []uint64{0, 0x00000001_FFFFFFE0, math.MaxUint64 - count/2 + 1, 0x12345678_9ABCDEF0}
	for seed := byte(0); seed < 2; seed++ {
		msg := autolykosTestMsg(seed)
		for _, start := range starts {
			hits, err := m.hits(msg, start, count)
			if err != nil {
				t.Fatal(err)
			}
			best := 0
			for i := range hits {
				if bytes.Compare(hits[i][:], hits[best][:]) < 0 {
					best = i
				}
			}
			bestNonce := start + uint64(best)
			if want := autolykosRefHit(t, msg, bestNonce, tbl); hits[best] != want {
				t.Fatalf("başlangıç %x: en küçük isabet %x, doğrulayıcı %x", start, hits[best], want)
			}
			n, hit, ok, err := m.Scan(msg, hits[best], start, count)
			if err != nil || !ok || n != bestNonce || hit != hits[best] {
				t.Fatalf("başlangıç %x: nonce %x/%x, bulundu %v, err %v\nisabet %x\nbekl   %x",
					start, n, bestNonce, ok, err, hit, hits[best])
			}
			if below, ok := decrement(hits[best]); ok {
				if n, _, found, err := m.Scan(msg, below, start, count); err != nil || found {
					t.Fatalf("başlangıç %x: hedef-1'de nonce %x bulundu (err %v)", start, n, err)
				}
			}
		}
	}
}

// Her isabeti karşılayan hedefle tek nonce'luk tarama o nonce'u ve doğru isabeti döndürür.
func TestAutolykosSingleNonce(t *testing.T) {
	m := openAutolykosTest(t)
	tbl := autolykosTestTable(4096, 7)
	autolykosSetTable(t, m, tbl, 0)
	var all [32]byte
	for i := range all {
		all[i] = 0xff
	}
	msg := autolykosTestMsg(9)
	for _, nonce := range []uint64{0, 1, 0xFFFFFFFF, 0x1_00000000, math.MaxUint64} {
		n, hit, ok, err := m.Scan(msg, all, nonce, 1)
		if err != nil || !ok || n != nonce || hit != autolykosRefHit(t, msg, nonce, tbl) {
			t.Fatalf("nonce %x: %x %v %v", nonce, n, ok, err)
		}
	}
}

// Tablo kimliği: tablo kurulmadan tarama reddedilir; tohum değişince tablo yeniden kurulur; geçersiz
// ya da aygıta sığmayan kimlik reddedilir ve kurulu tablo yerinde kalır; kapatılan arka uç hata döner.
func TestAutolykosTableIdentity(t *testing.T) {
	m := openAutolykosTest(t)
	msg := autolykosTestMsg(3)
	var all [32]byte
	for i := range all {
		all[i] = 0xff
	}
	if _, _, _, err := m.Scan(msg, all, 0, 1); !errors.Is(err, ErrNoAutolykosTable) {
		t.Fatalf("tablosuz tarama: %v", err)
	}
	if _, err := m.hits(msg, 0, 1); !errors.Is(err, ErrNoAutolykosTable) {
		t.Fatalf("tablosuz isabet: %v", err)
	}

	// a ile c yalnızca M'de, a ile b yalnızca tohumda ayrılır: ikisi de tabloyu yeniden kurdurmalıdır.
	a := autolykosTestTable(4096, 100)
	b := autolykosTestTable(4096, 101)
	c := autolykosTestTable(4096, 100)
	c.M[4321] ^= 1
	for _, tbl := range []AutolykosTable{a, a, c, b} {
		autolykosSetTable(t, m, tbl, 0)
		_, hit, ok, err := m.Scan(msg, all, 5, 1)
		if err != nil || !ok || hit != autolykosRefHit(t, msg, 5, tbl) {
			t.Fatalf("tohum %x: isabet %x, bulundu %v, err %v", tbl.H, hit, ok, err)
		}
	}
	hitA := autolykosRefHit(t, msg, 5, a)
	if hitA == autolykosRefHit(t, msg, 5, b) || hitA == autolykosRefHit(t, msg, 5, c) {
		t.Fatal("farklı tohum ya da farklı M aynı isabeti verdi")
	}

	// Çağıran M'yi SetTable'dan sonra değiştirse de kurulu kimlik etkilenmez (kopya).
	d := autolykosTestTable(4096, 102)
	want := autolykosRefHit(t, msg, 5, d)
	autolykosSetTable(t, m, d, 0)
	d.M[0] ^= 0xff
	if _, hit, ok, err := m.Scan(msg, all, 5, 1); err != nil || !ok || hit != want {
		t.Fatalf("çağıranın M'si değişince kurulu tablo etkilendi: %x %v %v", hit, ok, err)
	}
	autolykosSetTable(t, m, b, 0)

	short := b
	short.M = short.M[:core.AutolykosMSize-1]
	tooBig := autolykosTestTable(8193, 101)
	saved := m.maxAlloc
	m.maxAlloc = autolykosSmallAlloc
	for _, tbl := range []AutolykosTable{short, {N: 0, M: b.M}, tooBig} {
		if err := m.SetTable(tbl); !errors.Is(err, ErrAutolykosTable) {
			t.Fatalf("N %d, M %d bayt: %v", tbl.N, len(tbl.M), err)
		}
	}
	m.maxAlloc = saved
	if _, hit, ok, err := m.Scan(msg, all, 5, 1); err != nil || !ok || hit != autolykosRefHit(t, msg, 5, b) {
		t.Fatalf("reddedilen kimlikten sonra kurulu tablo bozuldu: %x %v %v", hit, ok, err)
	}

	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Scan(msg, all, 0, 1); !errors.Is(err, errClosed) {
		t.Fatalf("kapalı arka uçta tarama: %v", err)
	}
	if err := m.SetTable(a); !errors.Is(err, errClosed) {
		t.Fatalf("kapalı arka uçta tablo: %v", err)
	}
}

// Konak çekirdeğin çıktısına güvenmez: kurulu tablonun kimliği konakta farklıysa (çekirdek başka bir
// tabloyla hesaplamış gibi) bulunan nonce doğrulanamaz ve tarama hata döner.
func TestAutolykosScanRejectsUnverifiedHit(t *testing.T) {
	m := openAutolykosTest(t)
	tbl := autolykosTestTable(4096, 614400)
	autolykosSetTable(t, m, tbl, 0)
	var all [32]byte
	for i := range all {
		all[i] = 0xff
	}
	m.table.H[3] ^= 1
	if n, _, ok, err := m.Scan(autolykosTestMsg(1), all, 0, 1); err == nil || ok {
		t.Fatalf("doğrulanamayan isabet kabul edildi: nonce %x, bulundu %v", n, ok)
	}
}

// Tur boyu 0 verilince tablo kurulduktan sonra ölçülerek seçilir ve tarama çalışır.
func TestAutolykosAutoBatch(t *testing.T) {
	devs, err := Devices()
	if err != nil || len(devs) == 0 {
		if os.Getenv("QBTC_REQUIRE_OPENCL") != "" {
			t.Fatalf("OpenCL aygıtı yok: %v", err)
		}
		t.Skipf("OpenCL aygıtı yok: %v", err)
	}
	b, err := OpenAutolykos(testDevice(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	tbl := autolykosTestTable(4096, 614400)
	if err := b.SetTable(tbl); err != nil {
		t.Fatal(err)
	}
	if n := b.RoundSize(); n < MinBatch || n > MaxBatch || n&(n-1) != 0 {
		t.Fatalf("tur boyu %d", n)
	}
	var all [32]byte
	for i := range all {
		all[i] = 0xff
	}
	msg := autolykosTestMsg(4)
	n, hit, ok, err := b.Scan(msg, all, 42, 1)
	if err != nil || !ok || n != 42 || hit != autolykosRefHit(t, msg, 42, tbl) {
		t.Fatalf("tarama: %x %v %v", n, ok, err)
	}
}

func TestOpenAutolykosRejectsBadArguments(t *testing.T) {
	if _, err := OpenAutolykos(-1, MinBatch); err == nil {
		t.Fatal("negatif aygıt kabul edildi")
	}
	for _, batch := range []uint64{1, MinBatch - 1, MaxBatch + 1} {
		if _, err := OpenAutolykos(testDevice(t), batch); err == nil {
			t.Fatalf("tur boyu %d kabul edildi", batch)
		}
	}
}
