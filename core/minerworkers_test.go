package core

import (
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Kazıcının bayt karşılaştırması uzlaşmanın big.Int kuralıyla (isabet <= hedef) sınırlarda
// birebir aynı sonucu verir.
func TestMeetsTargetBytesMatchesBig(t *testing.T) {
	one := big.NewInt(1)
	targets := []*big.Int{
		big.NewInt(0),
		big.NewInt(1),
		big.NewInt(0xff),
		new(big.Int).Lsh(one, 200),
		new(big.Int).Sub(new(big.Int).Lsh(one, 224), one),
		new(big.Int).Set(powLimit),
		new(big.Int).Sub(new(big.Int).Lsh(one, 256), one),
	}
	if mainnet, err := TargetFromBits(mainnetMaxPowLimitBits); err == nil {
		targets = append(targets, mainnet)
	} else {
		t.Fatal(err)
	}
	toHash := func(v *big.Int) ([32]byte, bool) {
		var h [32]byte
		if v.Sign() < 0 || v.BitLen() > 256 {
			return h, false
		}
		v.FillBytes(h[:])
		return h, true
	}
	for _, tg := range targets {
		tb := targetBytes(tg)
		for _, d := range []int64{-2, -1, 0, 1, 2} {
			h, ok := toHash(new(big.Int).Add(tg, big.NewInt(d)))
			if !ok {
				continue
			}
			if got, want := meetsTargetBytes(&h, &tb), hashMeetsTarget(h, tg); got != want {
				t.Fatalf("hedef %x, fark %d: bayt %v, big.Int %v", tg, d, got, want)
			}
		}
	}
	// 2^256'yı aşan hedef her isabeti karşılar (MineBlock'un kural dışı test hedefleri gibi).
	huge := targetBytes(new(big.Int).Lsh(one, 300))
	var top [32]byte
	for i := range top {
		top[i] = 0xff
	}
	if !meetsTargetBytes(&top, &huge) {
		t.Fatal("2^256'yı aşan hedef en büyük isabeti karşılamıyor")
	}
}

func TestNextRound(t *testing.T) {
	if n, ok := nextRound(0, 4); !ok || n != 4 {
		t.Fatalf("0+4: %d %v", n, ok)
	}
	if _, ok := nextRound(math.MaxUint64-3, 4); ok {
		t.Fatal("tam 2^64'te tükenme algılanmadı")
	}
	if _, ok := nextRound(math.MaxUint64-1, 3); ok {
		t.Fatal("2^64'ü aşan turda tükenme algılanmadı")
	}
}

// Tarama taşmada sarar, isabeti hedefi karşılayan ilk nonce'ta durur ve denenen sayıyı doğru sayar.
// Bulunan nonce'un isabeti test yardımcısının hesabıyla da hedefi karşılar, ondan önce denenen hiçbir
// nonce'unki karşılamaz. Beklenen nonce ve deneme sayısı bağımsız betiğin (scripts/pow_vektor.py)
// hesabıdır: örnek başlıkta (yükseklik 5) 2^64 - 3'ten başlayınca ilk geçerli nonce 1'dir, beşinci
// denemede bulunur.
func TestScanNonces(t *testing.T) {
	p := testParams
	b := powTestBlock(5)
	hdr := mustHeader(t, b)
	target, err := TargetFromBits(b.Bits)
	if err != nil {
		t.Fatal(err)
	}
	tgt := targetBytes(target)
	const start = math.MaxUint64 - 2
	n, ok, tried, err := scanNonces(p, hdr, b.Index, start, 1<<10, &tgt, nil)
	if err != nil || !ok || n != 1 || tried != 5 {
		t.Fatalf("tarama: nonce %d, bulundu %v, denenen %d, hata %v", n, ok, tried, err)
	}
	probe := hdr
	for i := uint64(0); i < tried; i++ {
		binary.BigEndian.PutUint64(probe[:headerNonceSize], start+i)
		if meets := hashMeetsTarget(testHit(p, &probe, b.Index), target); meets != (i == tried-1) {
			t.Fatalf("nonce %d (sıra %d): isabet hedefi karşılıyor mu %v", start+i, i, meets)
		}
	}
	// Aralık bulunan nonce'tan önce biterse hiçbir şey bulunmaz; sayaç aralığın boyudur.
	if n, ok, tried, err := scanNonces(p, hdr, b.Index, start, 4, &tgt, nil); err != nil || ok || n != 0 || tried != 4 {
		t.Fatalf("kısa aralık: nonce %d, bulundu %v, denenen %d, hata %v", n, ok, tried, err)
	}
	all := targetBytes(new(big.Int).Lsh(big.NewInt(1), 256))
	if n, ok, tried, err := scanNonces(p, hdr, b.Index, math.MaxUint64, 2, &all, nil); err != nil || !ok ||
		n != math.MaxUint64 || tried != 1 {
		t.Fatalf("her isabeti karşılayan hedef: nonce %d, bulundu %v, denenen %d, hata %v", n, ok, tried, err)
	}
	var none [32]byte
	if _, ok, tried, err := scanNonces(p, hdr, b.Index, math.MaxUint64, 3, &none, nil); err != nil || ok || tried != 3 {
		t.Fatalf("sıfır hedef: bulundu %v, denenen %d, hata %v", ok, tried, err)
	}
	if _, ok, tried, err := scanNonces(p, hdr, b.Index, 0, 0, &all, nil); err != nil || ok || tried != 0 {
		t.Fatalf("boş aralık: bulundu %v, denenen %d, hata %v", ok, tried, err)
	}
	// Durdurma bayrağı kuruluysa hiçbir deneme yapılmaz.
	var done atomic.Bool
	done.Store(true)
	if _, ok, tried, err := scanNonces(p, hdr, b.Index, 0, 8, &all, &done); err != nil || ok || tried != 0 {
		t.Fatalf("durdurulmuş tarama: bulundu %v, denenen %d, hata %v", ok, tried, err)
	}

	// Girdi hatası taramayı ilk denemede bitirir ve nonce dönmez. Hata yolunda isabet en büyük değerdir
	// (2^256 - 1) ve her isabeti karşılayan hedefi "karşılar": hata, isabet hedefle karşılaştırılmadan
	// önce denetlenmezse bu örnekler nonce bulur.
	noEpoch, noTable := *p, *p
	noEpoch.PowEpochBlocks = 0
	noTable.PowTableSize = 0
	for _, c := range []struct {
		name   string
		p      *Params
		height int64
		want   error
	}{
		{"başlıktaki yükseklik bir altta", p, b.Index + 1, ErrPowHeightMismatch},
		{"başlıktaki yükseklik başka dönemde", p, b.Index + p.PowEpochBlocks, ErrPowHeightMismatch},
		{"negatif yükseklik", p, -1, ErrPowHeight},
		{"parametre yok", nil, b.Index, ErrBadParams},
		{"dönem tanımsız", &noEpoch, b.Index, ErrBadParams},
		{"tablo boyu sıfır", &noTable, b.Index, ErrAutolykosInput},
	} {
		n, ok, tried, err := scanNonces(c.p, hdr, c.height, 0, 8, &all, nil)
		if !errors.Is(err, c.want) || errors.Is(err, ErrInsufficientPoW) || ok || n != 0 || tried != 0 {
			t.Errorf("%s: nonce %d, bulundu %v, denenen %d, hata %v (beklenen %v)", c.name, n, ok, tried, err, c.want)
		}
		for _, workers := range []int{1, 3} {
			if n, ok, err := mineRound(c.p, hdr, c.height, 0, 8, workers, &all); !errors.Is(err, c.want) || ok || n != 0 {
				t.Errorf("%s, %d parçacık: nonce %d, bulundu %v, hata %v (beklenen %v)", c.name, workers, n, ok, err, c.want)
			}
		}
	}
}

// MineBlock sürümü, hedefi ve Merkle kökünü yazar, bloğun kendi yüksekliğinde isabeti hedefi
// karşılayan ilk nonce'u b.Nonce'tan başlayarak bulur ve kimliği yazar. Girdi hataları "nonce yok"
// (ErrInsufficientPoW) sınıfında dönmez.
func TestMineBlock(t *testing.T) {
	p := testParams
	sample := func(nonce uint64) *Block {
		b := powTestBlock(5)
		b.Nonce = nonce
		return b
	}
	target, err := TargetFromBits(sample(0).Bits)
	if err != nil {
		t.Fatal(err)
	}
	// Beklenen nonce test yardımcısıyla aranır (grind: 0'dan başlar, isabet testHit'ten).
	want := sample(0)
	want.MerkleRoot = want.ComputeMerkleRoot()
	grind(p, want, want.Index, true)
	b := sample(0)
	b.Version, b.Bits = 7, 0
	if err := b.MineBlock(p, want.Bits); err != nil || b.Nonce != want.Nonce || b.Hash != want.Hash ||
		b.Version != BlockVersion || b.Bits != want.Bits || b.MerkleRoot != want.MerkleRoot || !minedOK(t, p, b) {
		t.Fatalf("kazılan blok %+v (%v), beklenen %+v", b, err, want)
	}
	// Arama b.Nonce'tan başlar: sıradaki geçerli nonce bulunur, aradaki hiçbir nonce geçerli değildir.
	next := sample(want.Nonce + 1)
	if err := next.MineBlock(p, want.Bits); err != nil || next.Nonce <= want.Nonce || !minedOK(t, p, next) {
		t.Fatalf("sıradaki blok %+v: %v", next, err)
	}
	probe := mustHeader(t, next)
	for n := want.Nonce + 1; n < next.Nonce; n++ {
		binary.BigEndian.PutUint64(probe[:headerNonceSize], n)
		if hashMeetsTarget(testHit(p, &probe, next.Index), target) {
			t.Fatalf("nonce %d geçerli ama MineBlock %d buldu", n, next.Nonce)
		}
	}

	// Nonce alanı tükenirse (son nonce 2^64 - 1 denenmez) ErrInsufficientPoW döner. İlk örnekte hiç
	// deneme yoktur; ikincisinde tek deneme vardır ve zor hedefi (1f00ffff) karşılamaz.
	const hardBits = 0x1f00ffff
	hard, err := TargetFromBits(hardBits)
	if err != nil {
		t.Fatal(err)
	}
	if err := sample(math.MaxUint64).MineBlock(p, want.Bits); !errors.Is(err, ErrInsufficientPoW) {
		t.Fatalf("deneme kalmamış blok: %v", err)
	}
	last := sample(math.MaxUint64 - 1)
	last.Bits, last.MerkleRoot = hardBits, last.ComputeMerkleRoot()
	probe = mustHeader(t, last)
	if hashMeetsTarget(testHit(p, &probe, last.Index), hard) {
		t.Fatal("örnek nonce zor hedefi karşılıyor; başka örnek seçilmeli")
	}
	if err := last.MineBlock(p, hardBits); !errors.Is(err, ErrInsufficientPoW) || last.Nonce != math.MaxUint64-1 {
		t.Fatalf("tek denemesi hedefi karşılamayan blok: %v (nonce %d)", err, last.Nonce)
	}

	// Girdi hataları: hiçbirinde nonce aranmaz ve hata ErrInsufficientPoW değildir.
	noEpoch, noTable := *p, *p
	noEpoch.PowEpochBlocks = 0
	noTable.PowTableSize = 0
	upper := sample(0)
	upper.PrevHash = strings.ToUpper(upper.PrevHash)
	negative := sample(0)
	negative.Index = -1
	for _, c := range []struct {
		name string
		b    *Block
		p    *Params
		bits uint32
		want error
	}{
		{"çözülemeyen hedef", sample(0), p, 0, ErrBadBits},
		{"işaret biti kurulu hedef", sample(0), p, 0x20800000, ErrBadBits},
		{"kanonik olmayan önceki özet", upper, p, want.Bits, ErrBadHash},
		{"negatif yükseklik", negative, p, want.Bits, ErrPowHeight},
		{"parametre yok", sample(0), nil, want.Bits, ErrBadParams},
		{"dönem tanımsız", sample(0), &noEpoch, want.Bits, ErrBadParams},
		{"tablo boyu sıfır", sample(0), &noTable, want.Bits, ErrAutolykosInput},
	} {
		c.b.Hash = "dokunulmadı"
		if err := c.b.MineBlock(c.p, c.bits); !errors.Is(err, c.want) || errors.Is(err, ErrInsufficientPoW) ||
			c.b.Nonce != 0 || c.b.Hash != "dokunulmadı" {
			t.Errorf("%s: %v (beklenen %v), blok %+v", c.name, err, c.want, c.b)
		}
	}
}

// mineRound her parçacığa kendi dilimini verir: bulunan nonce bir dilimin ilk geçerli nonce'udur;
// hiçbir dilimde yoksa bulunmaz. Örnek başlıkta (yükseklik 5) 1000'den başlayan 64'lük sekiz dilimin
// her birinde geçerli nonce vardır ve ilk dilimin ilki 1057'dir (bağımsız betiğin hesabı).
func TestMineRound(t *testing.T) {
	p := testParams
	b := powTestBlock(5)
	hdr := mustHeader(t, b)
	target, err := TargetFromBits(b.Bits)
	if err != nil {
		t.Fatal(err)
	}
	tgt := targetBytes(target)
	var none [32]byte
	for _, workers := range []int{1, 2, 3, 8} {
		const start, chunk = 1000, 64
		n, ok, err := mineRound(p, hdr, b.Index, start, chunk, workers, &tgt)
		if err != nil || !ok || n < start || n >= start+uint64(workers)*chunk || (workers == 1 && n != 1057) {
			t.Fatalf("%d parçacık: nonce %d, bulundu %v, hata %v", workers, n, ok, err)
		}
		probe := hdr
		for m := n - (n-start)%chunk; m <= n; m++ {
			binary.BigEndian.PutUint64(probe[:headerNonceSize], m)
			if meets := hashMeetsTarget(testHit(p, &probe, b.Index), target); meets != (m == n) {
				t.Fatalf("%d parçacık: nonce %d bulundu, diliminde nonce %d hedefi karşılıyor mu %v", workers, n, m, meets)
			}
		}
		if n, ok, err := mineRound(p, hdr, b.Index, start, 2, workers, &none); err != nil || ok || n != 0 {
			t.Fatalf("%d parçacık, sıfır hedef: nonce %d, bulundu %v, hata %v", workers, n, ok, err)
		}
	}
}

func TestSetMineWorkers(t *testing.T) {
	bc := newTestChain(t)
	for _, bad := range []int{0, -1, MaxMineWorkers + 1} {
		if err := bc.SetMineWorkers(bad); err == nil {
			t.Fatalf("%d kabul edildi", bad)
		}
	}
	if got := bc.mineWorkerCount(); got != DefaultMineWorkers() {
		t.Fatalf("varsayılan %d, beklenen %d", got, DefaultMineWorkers())
	}
	if err := bc.SetMineWorkers(3); err != nil || bc.mineWorkerCount() != 3 {
		t.Fatalf("3: %v %d", err, bc.mineWorkerCount())
	}
}

// Çok parçacıkla kazılan bloklar geçerlidir: kimlik başlıkla eşleşir, isabet hedefi karşılar ve
// zincir kabul eder. İkinin kuvveti olmayan parçacık sayısı ve küçük dilimler tur sınırlarını sınar.
func TestMineMultiWorker(t *testing.T) {
	for _, workers := range []int{1, 2, 3, 8} {
		bc := newTestChain(t)
		if err := bc.SetMineWorkers(workers); err != nil {
			t.Fatal(err)
		}
		bc.mineChunk = 7
		miner := newKey(t).AccountID
		for i := 0; i < 4; i++ {
			b, err := bc.AddBlock(nil, miner)
			if err != nil {
				t.Fatalf("%d parçacık, blok %d: %v", workers, i, err)
			}
			if !minedOK(t, bc.params, b) {
				t.Fatalf("%d parçacık: geçersiz blok %s", workers, b.Hash)
			}
		}
	}
}

// Çok parçacıkta durdurma ve eskimiş şablon tek parçacıktaki gibi döner.
func TestMineMultiWorkerStopAndStale(t *testing.T) {
	bc := newTestChain(t)
	if err := bc.SetMineWorkers(4); err != nil {
		t.Fatal(err)
	}
	bc.mineChunk = 1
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
}

func TestMeasureHashrate(t *testing.T) {
	p := testParams
	for _, bad := range []struct {
		w int
		d time.Duration
	}{{0, time.Millisecond}, {MaxMineWorkers + 1, time.Millisecond}, {1, 0}, {1, -time.Second}} {
		if _, err := MeasureHashrate(p, bad.w, bad.d); !errors.Is(err, errBadMeasure) {
			t.Fatalf("%d parçacık, %v: %v", bad.w, bad.d, err)
		}
	}
	// Geçersiz ağ parametreleriyle hız uydurulmaz: isabetin girdi hatası döner.
	noEpoch, noTable := *p, *p
	noEpoch.PowEpochBlocks = 0
	noTable.PowTableSize = 0
	for _, c := range []struct {
		name string
		p    *Params
		want error
	}{
		{"parametre yok", nil, ErrBadParams},
		{"dönem tanımsız", &noEpoch, ErrBadParams},
		{"tablo boyu sıfır", &noTable, ErrAutolykosInput},
	} {
		for _, workers := range []int{1, 2} {
			if rate, err := MeasureHashrate(c.p, workers, time.Millisecond); rate != 0 || !errors.Is(err, c.want) {
				t.Fatalf("%s, %d parçacık: %v %v (beklenen %v)", c.name, workers, rate, err, c.want)
			}
		}
	}
	rate, err := MeasureHashrate(p, 2, 50*time.Millisecond)
	if err != nil || !(rate > 0) {
		t.Fatalf("ölçüm: %v %v", rate, err)
	}
}

// go test -run '^$' -bench Hashrate ./core: tek ve tüm çekirdekte işlemci kazımının hızı (tablosuz
// Autolykos v2 isabeti; süre tablo boyundan bağımsızdır).
func BenchmarkHashrate(b *testing.B) {
	for _, workers := range []int{1, DefaultMineWorkers()} {
		b.Run("parcacik="+strconv.Itoa(workers), func(b *testing.B) {
			var hdr [HeaderSize]byte
			var tgt [32]byte
			b.ResetTimer()
			start := time.Now()
			per := uint64(b.N/workers + 1)
			if _, _, err := mineRound(testParams, hdr, 0, 0, per, workers, &tgt); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(per)*float64(workers)/time.Since(start).Seconds(), "hash/s")
		})
	}
}
