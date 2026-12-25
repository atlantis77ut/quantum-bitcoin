package core

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// PoW bağlamasının saldırı testleri (docs/MAINNET-ONCESI.md madde 7, A2a ve A2b): denetim sırası (biçim
// → sürüm → kimlik → beklenen bits → yükseklik → zaman → PoW → Merkle ve gövde), tek PoW giriş noktası,
// ret önbelleği ve yetim kuralları. İş ispatı Autolykos v2 isabetidir: "o yükseklik için geçerli PoW"
// o yüksekliğin döneminin tohumuyla kazılmış demektir (regrind), "iş ispatı yok" isabetin hedefi
// karşılamaması (withoutPoW), "yanlış dönem" başka dönemin tohumuyla kazılmış olması (grindWrongSeed).
// Negatif testler belirli hatayı bekler: yanlış nedenle geçen test kalmasın.

// rehash başlık alanları değiştirilmiş bloğun özetini yeniden hesaplar: kimlik tutar, iş aranmaz.
func rehash(b *Block) *Block {
	b.Hash = b.CalculateHash()
	return b
}

// withoutPoW b'nin nonce'unu, isabeti kendi hedefini karşılamayan ilk değere ayarlar ve kimliği yeniden
// hesaplar: kimliği geçerli ama iş ispatı olmayan blok. İsabet testlerin ağında, b'nin kendi
// yüksekliğinin tohumuyla hesaplanır (grind). Regtest hedefinde 16 nonce'un 15'i böyledir; hedefi
// çözülemeyen blokta hiçbir isabet hedefi karşılamaz.
func withoutPoW(t *testing.T, b *Block) *Block {
	t.Helper()
	grind(testParams, b, b.Index, false)
	return b
}

// Test yardımcılarının çapası: testlerin kazdığı ve reddettirdiği iş ispatı uzlaşmanın isabetidir.
// Ayrı yazılmış tohum (testSeed) geçerli her yükseklikte PowSeed ile, ondan kurulan isabet (testHit)
// uzlaşmanın çekirdeğiyle (powHitHeader) aynıdır; grind'in "karşılıyor" dediğini checkPoW kabul,
// "karşılamıyor" dediğini ErrInsufficientPoW ile reddeder. Üç ağda, dönem sınırlarında.
func TestPowTestHelpers(t *testing.T) {
	for name, p := range powNetworks() {
		e := p.PowEpochBlocks
		last := (1<<32)*e - 1
		for _, h := range []int64{0, 1, e - 1, e, e + 1, 2*e - 1, 2 * e, last} {
			seed, err := p.PowSeed(h)
			if err != nil || string(seed) != string(testSeed(p, h)) {
				t.Fatalf("%s, yükseklik %d: testSeed %x, PowSeed %x (%v)", name, h, testSeed(p, h), seed, err)
			}
		}
		for _, h := range []int64{0, e - 1, e, e + 1, last} {
			b := rehash(powTestBlock(h))
			hdr := mustHeader(t, b)
			hit, err := powHitHeader(p, &hdr, h)
			if err != nil || hit != testHit(p, &hdr, h) {
				t.Fatalf("%s, yükseklik %d: testHit %x, powHitHeader %x (%v)", name, h, testHit(p, &hdr, h), hit, err)
			}
			// Komşu dönemin tohumu başka bir isabet verir: tohum isabete girer.
			if other := h + e; other <= last && testHit(p, &hdr, other) == hit {
				t.Fatalf("%s, yükseklik %d: komşu dönemin tohumu aynı isabeti verdi", name, h)
			}
		}
	}

	p := testParams
	for _, h := range []int64{0, 3, 4, 5} {
		b := powTestBlock(h)
		grind(p, b, h, true)
		hdr := mustHeader(t, b)
		if err := checkPoW(p, &hdr, h); err != nil {
			t.Fatalf("yükseklik %d: grind'in kazdığı başlık: %v", h, err)
		}
		if id, err := b.checkedHeader(); err != nil || id != hdr {
			t.Fatalf("yükseklik %d: grind'den sonra kimlik tutmuyor: %v", h, err)
		}
		grind(p, b, h, false)
		hdr = mustHeader(t, b)
		if err := checkPoW(p, &hdr, h); !errors.Is(err, ErrInsufficientPoW) {
			t.Fatalf("yükseklik %d: grind'in iş ispatsız bıraktığı başlık: %v, beklenen ErrInsufficientPoW", h, err)
		}
	}
	// İlk geçerli nonce'lar bağımsız betikle (scripts/pow_vektor.py) hesaplanmıştır: örnek başlıkta
	// yükseklik 0, 3, 4, 5 ve 7 için 38, 4, 23, 1 ve 0. Go'nun bulduğu aynı olmalıdır.
	for h, nonce := range map[int64]uint64{0: 38, 3: 4, 4: 23, 5: 1, 7: 0} {
		b := powTestBlock(h)
		if regrind(b); b.Nonce != nonce {
			t.Errorf("yükseklik %d: ilk geçerli nonce %d, betiğin bulduğu %d", h, b.Nonce, nonce)
		}
	}
}

// headerOf bloğun gövdesiz başlığıdır (eşin başlık yanıtında gönderdiği biçim).
func headerOf(b *Block) BlockHeader {
	return BlockHeader{Version: b.Version, Index: b.Index, Timestamp: b.Timestamp, PrevHash: b.PrevHash,
		MerkleRoot: b.MerkleRoot, Bits: b.Bits, Nonce: b.Nonce, Hash: b.Hash}
}

// Tek PoW giriş noktası (checkPoW). Girdi retleri (başlık yok, dönem tanımsız, yükseklik tohum alanının
// dışında, başlıktaki yükseklik başka, bits çözülemiyor) isabet hesaplanmadan döner: başlık iş ispatı
// taşısa da taşımasa da ret aynıdır ve hiçbiri ErrInsufficientPoW değildir. İsabet Autolykos v2'dir:
// yüksekliğin döneminin tohumuna bağlıdır (dönem sınırı bölümü) ve blok kimliğinden ayrı bir değerdir
// (son bölüm).
func TestCheckPoW(t *testing.T) {
	p := RegtestParams
	e := p.PowEpochBlocks
	last := (1<<32)*e - 1 // tohum alanındaki son yükseklik; koddaki sabitten türetilmez (TestPowSeed)

	// header, height yüksekliğini ilan eden örnek başlıktır: pow true ise o yüksekliğin tohumuyla
	// kazılmıştır, false ise isabeti hedefini karşılamaz. Tohum alanının dışındaki yükseklikte iş ispatı
	// tanımsızdır; yardımcı orada kırpılmış dönem numarasıyla kazar (testSeed) ve ret yine girdi
	// sınıfında beklenir.
	header := func(height int64, pow bool) *[HeaderSize]byte {
		b := powTestBlock(height)
		if pow {
			regrind(b)
		} else {
			withoutPoW(t, b)
		}
		hdr := mustHeader(t, b)
		return &hdr
	}
	// bitsHeader bits alanı verilen değer olan, kimliği geçerli örnek başlıktır.
	bitsHeader := func(bits uint32) *[HeaderSize]byte {
		b := powTestBlock(5)
		b.Bits = bits
		hdr := mustHeader(t, rehash(b))
		return &hdr
	}

	for _, h := range []int64{0, 5, e - 1, e, last} {
		hdr := header(h, true)
		if err := checkPoW(p, hdr, h); err != nil {
			t.Fatalf("yükseklik %d: %v", h, err)
		}
		if err := checkPoWDeclaredHeight(p, hdr); err != nil {
			t.Fatalf("yükseklik %d, ilan edilen yükseklikle: %v", h, err)
		}
	}

	zeroEpoch := *p
	zeroEpoch.PowEpochBlocks = 0
	for _, c := range []struct {
		name   string
		p      *Params
		hdr    *[HeaderSize]byte
		height int64
		want   error
	}{
		{"başlık yok", p, nil, 5, ErrBadHash},
		{"parametre yok", nil, header(5, true), 5, ErrBadParams},
		{"dönem sıfır", &zeroEpoch, header(5, true), 5, ErrBadParams},
		{"yükseklik bir altta", p, header(5, true), 4, ErrPowHeightMismatch},
		{"yükseklik bir üstte", p, header(5, true), 6, ErrPowHeightMismatch},
		{"yükseklik bir dönem ileride", p, header(5, true), 5 + e, ErrPowHeightMismatch},
		{"iş ispatı yok, yükseklik başka", p, header(5, false), 6, ErrPowHeightMismatch},
		{"negatif yükseklik", p, header(5, true), -1, ErrPowHeight},
		{"negatif yükseklik, başlıkta da", p, header(-1, true), -1, ErrPowHeight},
		{"iş ispatı yok, negatif yükseklik", p, header(-1, false), -1, ErrPowHeight},
		{"en küçük int64", p, header(math.MinInt64, true), math.MinInt64, ErrPowHeight},
		{"dönem tohuma sığmıyor", p, header(last+1, true), last + 1, ErrPowHeight},
		{"en büyük int64", p, header(math.MaxInt64, true), math.MaxInt64, ErrPowHeight},
		{"bits sıfır", p, bitsHeader(0), 5, ErrBadBits},
		{"bits işaret bitli", p, bitsHeader(0x20800001), 5, ErrBadBits},
		{"bits en kolay hedeften kolay", p, bitsHeader(easierThanLimitBits()), 5, ErrBadBits},
	} {
		err := checkPoW(c.p, c.hdr, c.height)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, beklenen %v", c.name, err, c.want)
		}
		if errors.Is(err, ErrInsufficientPoW) {
			t.Errorf("%s: girdi reddi ErrInsufficientPoW sınıfında döndü", c.name)
		}
	}

	// PoW sınıfı: girdiler geçerli, isabet hedefi karşılamıyor.
	weak := header(5, false)
	if err := checkPoW(p, weak, 5); !errors.Is(err, ErrInsufficientPoW) {
		t.Fatalf("iş ispatı olmayan başlık: %v, beklenen ErrInsufficientPoW", err)
	}
	if err := checkPoWDeclaredHeight(p, weak); !errors.Is(err, ErrInsufficientPoW) {
		t.Fatalf("iş ispatı olmayan başlık, ilan edilen yükseklikle: %v, beklenen ErrInsufficientPoW", err)
	}

	// İlan edilen yükseklik tohum alanının dışındaysa başlık iş ispatı taşısa da PoW'dan önce düşer.
	if err := checkPoWDeclaredHeight(p, nil); !errors.Is(err, ErrBadHash) {
		t.Errorf("başlık yok, ilan edilen yükseklikle: %v, beklenen ErrBadHash", err)
	}
	for _, h := range []int64{-1, math.MinInt64, last + 1, math.MaxInt64} {
		for _, pow := range []bool{true, false} {
			err := checkPoWDeclaredHeight(p, header(h, pow))
			if !errors.Is(err, ErrPowHeight) || errors.Is(err, ErrInsufficientPoW) {
				t.Errorf("ilan edilen yükseklik %d (iş ispatı %v): %v, beklenen ErrPowHeight", h, pow, err)
			}
		}
	}

	// Dönem sınırı (regtest'te E = 4): E - 1 ile E komşu yüksekliklerdir ama tabloları başkadır. Komşu
	// dönemin tohumuyla kazılmış başlık (başlıktaki yükseklik doğru, yalnızca tablo başka) kendi
	// yüksekliğinde ErrInsufficientPoW alır; aynı başlık kendi döneminin tohumuyla kazılınca geçer.
	for _, c := range []struct{ height, seedHeight int64 }{
		{0, e}, {e - 1, e}, {e, e - 1}, {e + 1, e - 1}, {e, 2 * e}, {2*e - 1, 2 * e}, {2 * e, 2*e - 1},
	} {
		b := powTestBlock(c.height)
		grindWrongSeed(p, b, c.seedHeight)
		hdr := mustHeader(t, b)
		if err := checkPoW(p, &hdr, c.height); !errors.Is(err, ErrInsufficientPoW) {
			t.Errorf("yükseklik %d, tohum yüksekliği %d: %v, beklenen ErrInsufficientPoW", c.height, c.seedHeight, err)
		}
		if err := checkPoWDeclaredHeight(p, &hdr); !errors.Is(err, ErrInsufficientPoW) {
			t.Errorf("yükseklik %d, tohum yüksekliği %d, ilan edilen yükseklikle: %v, beklenen ErrInsufficientPoW",
				c.height, c.seedHeight, err)
		}
		regrind(b)
		hdr = mustHeader(t, b)
		if err := checkPoW(p, &hdr, c.height); err != nil {
			t.Errorf("yükseklik %d, kendi döneminin tohumuyla: %v", c.height, err)
		}
	}

	// İsabet blok kimliğinden ayrı bir değerdir: karar başlığın Autolykos v2 isabetine bağlıdır; kimliğin
	// (SHA256d) hedefi karşılaması ne gereklidir ne yeterli. Örnek başlığın ilk 256 nonce'unda sınıfların
	// sayıları ve ilk örnekleri bağımsız betikle (scripts/pow_vektor.py) hesaplanmıştır: isabeti hedefi
	// karşılayan 14, kimliği karşılayan 15, ikisi birden 2 nonce. Nonce 0'da isabet karşılar, kimlik
	// karşılamaz; nonce 12'de kimlik karşılar, isabet karşılamaz.
	b := powTestBlock(7)
	target, err := TargetFromBits(b.Bits)
	if err != nil {
		t.Fatal(err)
	}
	var hitMet, idMet, bothMet int
	for b.Nonce = 0; b.Nonce < 256; b.Nonce++ {
		hdr := mustHeader(t, rehash(b))
		meets := hashMeetsTarget(testHit(p, &hdr, 7), target)
		idMeets := hashMeetsTarget(hashHeader(hdr[:]), target)
		if meets {
			hitMet++
		}
		if idMeets {
			idMet++
		}
		if meets && idMeets {
			bothMet++
		}
		got := checkPoW(p, &hdr, 7)
		if meets && got != nil || !meets && !errors.Is(got, ErrInsufficientPoW) {
			t.Fatalf("nonce %d: checkPoW %v; isabet hedefi karşılıyor mu: %v", b.Nonce, got, meets)
		}
		if b.Nonce == 0 && (!meets || idMeets) || b.Nonce == 12 && (meets || !idMeets) {
			t.Fatalf("nonce %d: isabet hedefi karşılıyor mu: %v, kimlik karşılıyor mu: %v; betiğin bulduğu tersi",
				b.Nonce, meets, idMeets)
		}
	}
	if hitMet != 14 || idMet != 15 || bothMet != 2 {
		t.Fatalf("256 nonce'ta isabeti karşılayan %d, kimliği karşılayan %d, ikisi %d; betiğin bulduğu 14, 15 ve 2",
			hitMet, idMet, bothMet)
	}
}

// Her yolun ilk adımı (checkedHeader): biçim → sürüm → kimlik. Hata yolunda başlık dizisi dönmez.
func TestCheckedHeaderOrder(t *testing.T) {
	good := rehash(powTestBlock(5))
	if hdr, err := good.checkedHeader(); err != nil || hdr != mustHeader(t, good) {
		t.Fatalf("geçerli başlık: %v", err)
	}
	other := rehash(powTestBlock(6))

	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"özet büyük harf", func(b *Block) { b.Hash = strings.ToUpper(b.Hash) }, ErrBadHash},
		{"özet kısa", func(b *Block) { b.Hash = b.Hash[:62] }, ErrBadHash},
		{"özet boş", func(b *Block) { b.Hash = "" }, ErrBadHash},
		{"önceki özet büyük harf", func(b *Block) { b.PrevHash = strings.ToUpper(b.PrevHash) }, ErrBadHash},
		{"Merkle kökü kısa", func(b *Block) { b.MerkleRoot = "ab" }, ErrBadHash},
		{"biçim ve sürüm", func(b *Block) { b.Version, b.MerkleRoot = 2, "ab" }, ErrBadHash},
		{"yalnız sürüm", func(b *Block) { b.Version = 2; rehash(b) }, ErrBadVersion},
		{"sürüm sıfır", func(b *Block) { b.Version = 0; rehash(b) }, ErrBadVersion},
		{"sürüm ve kimlik", func(b *Block) { b.Version = 2 }, ErrBadVersion},
		{"nonce değişti", func(b *Block) { b.Nonce++ }, ErrBadHash},
		{"yükseklik değişti", func(b *Block) { b.Index++ }, ErrBadHash},
		{"zaman değişti", func(b *Block) { b.Timestamp++ }, ErrBadHash},
		{"bits değişti", func(b *Block) { b.Bits++ }, ErrBadHash},
		{"önceki özet değişti", func(b *Block) { b.PrevHash = strings.Repeat("c3", 32) }, ErrBadHash},
		{"Merkle kökü değişti", func(b *Block) { b.MerkleRoot = strings.Repeat("d4", 32) }, ErrBadHash},
		{"başka bloğun özeti", func(b *Block) { b.Hash = other.Hash }, ErrBadHash},
	} {
		b := *good
		c.mut(&b)
		hdr, err := b.checkedHeader()
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, beklenen %v", c.name, err, c.want)
		}
		if hdr != ([HeaderSize]byte{}) {
			t.Errorf("%s: hata yolunda başlık dizisi döndü", c.name)
		}
	}
}

// Kimlik her karardan önce doğrulanır: dürüst bir bloğun özetini ilan eden başka bir başlık o özet
// adına hiçbir karar verdiremez (ret önbelleği, bilinen blok, yetim yanıtı); dürüst blok sonra kabul
// edilir.
func TestAcceptIdentityFirst(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t).AccountID
	g := genesisOf(t, bc)
	good := blockOn(t, bc, g, miner)

	checks := bc.bodyChecks.Load()
	for _, c := range []struct {
		name string
		mut  func(b *Block)
	}{
		{"yükseklik", func(b *Block) { b.Index = 7 }},
		{"negatif yükseklik", func(b *Block) { b.Index = -1 }},
		{"eski zaman", func(b *Block) { b.Timestamp = g.Timestamp }},
		{"ileri zaman", func(b *Block) { b.Timestamp += MaxFutureDrift + 1000 }},
		{"bilinmeyen ebeveyn", func(b *Block) { b.PrevHash = strings.Repeat("ab", 32) }},
		{"çözülemeyen bits", func(b *Block) { b.Bits = easierThanLimitBits() }},
		{"nonce", func(b *Block) { b.Nonce++ }},
		{"Merkle kökü", func(b *Block) { b.MerkleRoot = strings.Repeat("cd", 32) }},
		{"kanonik olmayan önceki özet", func(b *Block) { b.PrevHash = strings.ToUpper(b.PrevHash) }},
	} {
		forged := *good
		c.mut(&forged)
		for i := 0; i < 2; i++ {
			if err := bc.AcceptBlock(&forged); !errors.Is(err, ErrBadHash) {
				t.Fatalf("%s (deneme %d): %v, beklenen ErrBadHash", c.name, i, err)
			}
		}
		if bc.rejected.has(good.Hash) {
			t.Fatalf("%s: dürüst bloğun özeti ret önbelleğine yazıldı", c.name)
		}
	}
	if _, ok := bc.index[good.Hash]; ok || tipHash(t, bc) != g.Hash || bc.bodyChecks.Load() != checks {
		t.Fatal("sahte başlıklar durumu değiştirdi")
	}

	// Ret önbelleğindeki bir özeti ilan eden başka başlık da kimlikte düşer: "bilinen geçersiz" yanıtı
	// yalnızca gerçekten o özete sahip blok içindir.
	inflated := coinbaseTo(miner)
	inflated.Amount++
	bad := craftBlock(t, bc, []Transaction{inflated})
	if err := bc.AcceptBlock(bad); !errors.Is(err, ErrBadCoinbase) {
		t.Fatalf("şişirilmiş coinbase: %v, beklenen ErrBadCoinbase", err)
	}
	if !bc.rejected.has(bad.Hash) {
		t.Fatal("kimliği ve PoW'u geçerli, gövdesi geçersiz blok önbelleğe alınmadı")
	}
	alias := *good
	alias.Hash = bad.Hash
	if err := bc.AcceptBlock(&alias); !errors.Is(err, ErrBadHash) {
		t.Fatalf("önbellekteki özeti ilan eden başlık: %v, beklenen ErrBadHash", err)
	}
	if err := bc.AcceptBlock(bad); !errors.Is(err, ErrKnownInvalid) {
		t.Fatalf("önbellekteki blok: %v, beklenen ErrKnownInvalid", err)
	}

	// Bilinen bloğun özetini ilan eden başka başlık "bilinen blok" yanıtını alamaz.
	mustAccept(t, bc, good)
	known := *good
	known.Index = 9
	if err := bc.AcceptBlock(&known); !errors.Is(err, ErrBadHash) {
		t.Fatalf("bilinen özeti ilan eden başlık: %v, beklenen ErrBadHash", err)
	}
	if err := bc.AcceptBlock(good); !errors.Is(err, ErrKnownBlock) {
		t.Fatalf("bilinen blok: %v, beklenen ErrKnownBlock", err)
	}
	if tipHash(t, bc) != good.Hash {
		t.Fatal("dürüst blok uç olmadı")
	}
}

// PoW'dan önce dönen retler (madde 7): beklenen bits, yükseklik, medyan zaman, FTL ve geçersiz ebeveyn.
// Blok iş ispatı taşısa da taşımasa da aynı ret döner; hiçbiri ret önbelleğine yazılmaz, saklanmaz,
// gövde doğrulatmaz ve ucu değiştirmez.
func TestPrePoWRejectionsChangeNothing(t *testing.T) {
	bc := newTestChain(t)
	alice, bob := newKey(t), newKey(t)
	miner := newKey(t).AccountID
	g := genesisOf(t, bc)
	a1 := blockOn(t, bc, g, miner)
	mustAccept(t, bc, a1)
	// Durum kuralını çiğneyen blok saklanır ve geçersiz işaretlenir: çocukları ebeveynden reddedilir.
	inv := blockOn(t, bc, a1, miner, signedTx(t, alice, bob.AccountID, Coin, 1))
	if err := bc.AcceptBlock(inv); !errors.Is(err, ErrInsufficientBal) {
		t.Fatalf("bakiyesiz harcama: %v, beklenen ErrInsufficientBal", err)
	}
	if e, ok := bc.index[inv.Hash]; !ok || e.Status != statusInvalid {
		t.Fatal("durumu geçersiz blok işaretlenmedi")
	}
	harder, err := DifficultyToBits(2)
	if err != nil {
		t.Fatal(err)
	}

	onA1 := func() *Block { return blockOn(t, bc, a1, miner) }
	onInv := func() *Block { return blockOn(t, bc, inv, miner) }
	for _, c := range []struct {
		name string
		base func() *Block
		mut  func(b *Block)
		want error
	}{
		{"yükseklik bir fazla", onA1, func(b *Block) { b.Index++ }, ErrBadIndex},
		{"yükseklik bir eksik", onA1, func(b *Block) { b.Index-- }, ErrBadIndex},
		{"yükseklik negatif", onA1, func(b *Block) { b.Index = -1 }, ErrBadIndex},
		{"zaman medyanın gerisinde", onA1, func(b *Block) { b.Timestamp = g.Timestamp }, ErrTimestampOld},
		{"zaman FTL'in ötesinde", onA1, func(b *Block) { b.Timestamp += MaxFutureDrift + 1000 }, ErrTimestampFuture},
		{"beklenmeyen hedef", onA1, func(b *Block) { b.Bits = harder }, ErrBadDifficulty},
		{"geçersiz ebeveyn", onInv, func(b *Block) {}, ErrKnownInvalid},
	} {
		for _, pow := range []bool{true, false} {
			b := c.base()
			c.mut(b)
			if pow {
				regrind(b)
			} else {
				withoutPoW(t, b)
			}
			checks, tip := bc.bodyChecks.Load(), tipHash(t, bc)
			for i := 0; i < 2; i++ {
				if err := bc.AcceptBlock(b); !errors.Is(err, c.want) {
					t.Fatalf("%s (iş ispatı %v, deneme %d): %v, beklenen %v", c.name, pow, i, err, c.want)
				}
			}
			if bc.rejected.has(b.Hash) {
				t.Fatalf("%s (iş ispatı %v): PoW'dan önceki ret önbelleğe yazıldı", c.name, pow)
			}
			if _, ok := bc.index[b.Hash]; ok || bc.bodyChecks.Load() != checks || tipHash(t, bc) != tip {
				t.Fatalf("%s (iş ispatı %v): PoW'dan önceki ret durum değiştirdi", c.name, pow)
			}
		}
	}

	next := onA1()
	mustAccept(t, bc, next)
	if tipHash(t, bc) != next.Hash {
		t.Fatal("retlerden sonra geçerli blok uç olmadı")
	}
}

// Ebeveyni bilinmeyen blok "ebeveyni bilinmiyor" yanıtını (ağ katmanında senkronizasyon tetikler)
// ancak ilan ettiği yükseklikte PoW'unu taşıyorsa ve gövdesi başlığına bağlıysa alır. Blok saklanmaz
// ve önbelleğe alınmaz; ebeveyni gelince doğrulanmış yükseklikle baştan denetlenir. İlan edilen
// yükseklik tohumu belirler: başka dönemin tablosuyla kazılmış blok yanıtı alamaz.
func TestOrphanNeedsPoW(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t).AccountID
	g := genesisOf(t, bc)
	a1 := blockOn(t, bc, g, miner)
	a2 := blockOn(t, bc, a1, miner)
	e := bc.params.PowEpochBlocks
	last := (1<<32)*e - 1

	checks := bc.bodyChecks.Load()
	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"iş ispatı yok", func(b *Block) { withoutPoW(t, b) }, ErrInsufficientPoW},
		// a2 ilk dönemdedir (yükseklik 2 < E): bir sonraki dönemin tohumuyla kazılmış hâli iş taşımaz.
		{"sonraki dönemin tohumuyla kazılmış", func(b *Block) { grindWrongSeed(bc.params, b, e) }, ErrInsufficientPoW},
		// Başka dönemde bir yükseklik ilan eden ama gerçek yüksekliğinin tohumuyla kazılmış blok: tohumu
		// ilan edilen yükseklik belirler.
		{"ilan edilenin değil, gerçek yüksekliğin tohumuyla kazılmış", func(b *Block) { b.Index = e + 3; grindWrongSeed(bc.params, b, 2) }, ErrInsufficientPoW},
		{"gövde başlığa bağlı değil", func(b *Block) { b.Transactions = []Transaction{coinbaseTo(miner)} }, ErrBadMerkleRoot},
		{"gövde boş", func(b *Block) { b.Transactions = nil }, ErrBadCoinbase},
		{"negatif yükseklik", func(b *Block) { b.Index = -1; regrind(b) }, ErrPowHeight},
		{"negatif yükseklik, iş ispatı yok", func(b *Block) { b.Index = -1; withoutPoW(t, b) }, ErrPowHeight},
		{"yükseklik tohum alanının dışında", func(b *Block) { b.Index = last + 1; regrind(b) }, ErrPowHeight},
		{"çözülemeyen bits", func(b *Block) { b.Bits = easierThanLimitBits(); rehash(b) }, ErrBadBits},
		{"geçerli yetim", func(b *Block) {}, ErrBadPrevHash},
	} {
		orphan := *a2
		c.mut(&orphan)
		for i := 0; i < 2; i++ {
			if err := bc.AcceptBlock(&orphan); !errors.Is(err, c.want) {
				t.Fatalf("%s (deneme %d): %v, beklenen %v", c.name, i, err, c.want)
			}
		}
		if _, ok := bc.index[orphan.Hash]; ok || bc.rejected.has(orphan.Hash) {
			t.Fatalf("%s: ebeveyni bilinmeyen blok saklandı ya da önbelleğe alındı", c.name)
		}
	}
	if bc.bodyChecks.Load() != checks || tipHash(t, bc) != g.Hash {
		t.Fatal("ebeveyni bilinmeyen bloklar gövde doğrulattı ya da ucu değiştirdi")
	}

	// Yanlış yükseklik ilan eden blok, PoW'unu o yükseklikte (o yüksekliğin döneminin tohumuyla; 7 ikinci
	// dönemdedir) taşıyorsa "ebeveyni bilinmiyor" yanıtını alır (yükseklik henüz doğrulanamaz); ebeveyni
	// gelince doğrulanmış yükseklikle PoW'dan önce düşer.
	wrong := *a2
	wrong.Index = 7
	regrind(&wrong)
	if err := bc.AcceptBlock(&wrong); !errors.Is(err, ErrBadPrevHash) {
		t.Fatalf("yanlış yükseklikli yetim: %v, beklenen ErrBadPrevHash", err)
	}
	mustAccept(t, bc, a1)
	if err := bc.AcceptBlock(&wrong); !errors.Is(err, ErrBadIndex) {
		t.Fatalf("ebeveyni gelen yanlış yükseklikli blok: %v, beklenen ErrBadIndex", err)
	}
	if _, ok := bc.index[wrong.Hash]; ok || bc.rejected.has(wrong.Hash) {
		t.Fatal("yanlış yükseklikli blok saklandı ya da önbelleğe alındı")
	}
	mustAccept(t, bc, a2)
	if tipHash(t, bc) != a2.Hash {
		t.Fatal("ebeveyni gelen blok kabul edilmedi")
	}
}

// Ebeveyni bilinmeyen başlık (uç beklemesi) ebeveyni bilinmeyen blokla aynı kuraldan geçer: kimlik →
// zorluk kapısı → ilan edilen yükseklikte PoW. Yalnızca iş taşıyan başlık nil alır (ağ katmanında
// senkronizasyon tetikler); hiçbir sonuç durum değiştirmez. Kapının PoW'dan önce geldiğini
// TestOrphanEasierThanFloorRejected sabitler.
func TestCheckOrphanHeader(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t).AccountID
	g := genesisOf(t, bc)
	a2 := blockOn(t, bc, blockOn(t, bc, g, miner), miner)

	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"iş taşıyan başlık", func(b *Block) {}, nil},
		{"iş ispatı yok", func(b *Block) { withoutPoW(t, b) }, ErrInsufficientPoW},
		{"sonraki dönemin tohumuyla kazılmış", func(b *Block) { grindWrongSeed(bc.params, b, bc.params.PowEpochBlocks) }, ErrInsufficientPoW},
		{"ikinci dönemde iş taşıyan başlık", func(b *Block) { b.Index = 7; regrind(b) }, nil},
		{"ikinci dönemde, ilk dönemin tohumuyla kazılmış", func(b *Block) { b.Index = 7; grindWrongSeed(bc.params, b, 2) }, ErrInsufficientPoW},
		{"özet başlığa uymuyor", func(b *Block) { b.Nonce++ }, ErrBadHash},
		{"sürüm başka", func(b *Block) { b.Version = 2; regrind(b) }, ErrBadVersion},
		{"negatif yükseklik", func(b *Block) { b.Index = -1; regrind(b) }, ErrPowHeight},
		{"negatif yükseklik, iş ispatı yok", func(b *Block) { b.Index = -1; withoutPoW(t, b) }, ErrPowHeight},
		{"çözülemeyen bits", func(b *Block) { b.Bits = easierThanLimitBits(); rehash(b) }, ErrBadBits},
	} {
		b := *a2
		c.mut(&b)
		if err := bc.CheckOrphanHeader(headerOf(&b)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, beklenen %v", c.name, err, c.want)
		}
		if _, ok := bc.index[b.Hash]; ok || bc.rejected.has(b.Hash) {
			t.Errorf("%s: başlık saklandı ya da önbelleğe alındı", c.name)
		}
	}
	if tipHash(t, bc) != g.Hash {
		t.Fatal("ebeveyni bilinmeyen başlıklar ucu değiştirdi")
	}
}

// Başlık yolları (başlık senkronizasyonu ve ön-senkronizasyon) blok kabulüyle aynı sırayı uygular:
// yanlış ya da negatif yükseklik, beklenmeyen hedef ve zaman retleri PoW'dan önce döner (başlık iş
// ispatı taşısa da taşımasa da ret aynıdır); başka her şeyi geçerli ama iş ispatı olmayan ya da komşu
// dönemin tohumuyla kazılmış başlık ErrInsufficientPoW alır. Reddedilen başlıktan öncekiler oturumda
// kalır, reddedilen eklenmez. Değiştirilen başlık ikinci dönemin ilk bloğudur (yükseklik E): ondan
// öncekiler ilk dönemdedir, yani geçerli oturum dönem sınırını geçer.
func TestHeaderPathsCheckOrder(t *testing.T) {
	dst, src := forked(t, 25, 30) // dst'nin ucu ağır: ön-senkronizasyon ilk başlıklarda tamamlanmaz
	good := src.HeadersAfter(dst.Locator(), MaxHeadersPerMsg)
	if len(good) != 30 {
		t.Fatalf("başlık sayısı %d, beklenen 30", len(good))
	}
	const k = 3 // değiştirilen başlığın sırası; ondan önceki k başlık geçerlidir
	e := testParams.PowEpochBlocks
	if good[k-1].Index != e-1 || good[k].Index != e {
		t.Fatalf("değiştirilen başlık %d yüksekliğinde; dönem sınırında (%d) olmalı", good[k].Index, e)
	}
	harder, err := DifficultyToBits(2)
	if err != nil {
		t.Fatal(err)
	}

	type headerPath interface {
		Add(hs []BlockHeader) (int, error)
		Last() string
	}
	paths := []struct {
		name string
		open func() headerPath
	}{
		{"başlık senkronizasyonu", func() headerPath { return dst.NewHeaderSync() }},
		{"ön-senkronizasyon", func() headerPath { return dst.NewPresync(testWindow) }},
	}
	for _, path := range paths {
		if n, err := path.open().Add(good[:k+1]); err != nil || n != k+1 {
			t.Fatalf("%s: geçerli başlıklar: n=%d err=%v", path.name, n, err)
		}
	}

	// Başlığın denendiği iş biçimleri: ilan ettiği yüksekliğin tohumuyla kazılmış, iş ispatı olmayan,
	// önceki dönemin tohumuyla kazılmış (tablosunu değiştirmemiş kazıcı) ve sonraki dönemin tohumuyla
	// kazılmış. Son ikisi kendi yüksekliğinde iş taşımaz.
	const (
		ownSeed  = "kendi döneminin tohumuyla"
		noWork   = "iş ispatı yok"
		prevSeed = "önceki dönemin tohumuyla"
		nextSeed = "sonraki dönemin tohumuyla"
	)
	both := []string{ownSeed, noWork}
	for _, c := range []struct {
		name  string
		mut   func(h *BlockHeader)
		works []string
		want  error
	}{
		{"yükseklik bir fazla", func(h *BlockHeader) { h.Index++ }, both, ErrBadIndex},
		{"yükseklik negatif", func(h *BlockHeader) { h.Index = -1 }, both, ErrBadIndex},
		{"beklenmeyen hedef", func(h *BlockHeader) { h.Bits = harder }, both, ErrBadDifficulty},
		{"zaman medyanın gerisinde", func(h *BlockHeader) { h.Timestamp = good[0].Timestamp }, both, ErrTimestampOld},
		{"zaman FTL'in ötesinde", func(h *BlockHeader) { h.Timestamp += MaxFutureDrift + 100000 }, both, ErrTimestampFuture},
		{"yalnızca iş ispatı eksik", func(h *BlockHeader) {}, []string{noWork, prevSeed, nextSeed}, ErrInsufficientPoW},
	} {
		for _, path := range paths {
			for _, work := range c.works {
				h := good[k]
				c.mut(&h)
				b := h.asBlock()
				switch work {
				case ownSeed:
					regrind(b)
				case noWork:
					withoutPoW(t, b)
				case prevSeed:
					grindWrongSeed(testParams, b, b.Index-e)
				case nextSeed:
					grindWrongSeed(testParams, b, b.Index+e)
				}
				h.Nonce, h.Hash = b.Nonce, b.Hash
				hs := append(append([]BlockHeader(nil), good[:k]...), h)

				s := path.open()
				n, err := s.Add(hs)
				if !errors.Is(err, c.want) || n != k {
					t.Fatalf("%s, %s (%s): n=%d err=%v, beklenen n=%d err=%v", path.name, c.name, work, n, err, k, c.want)
				}
				if s.Last() != good[k-1].Hash {
					t.Fatalf("%s, %s (%s): reddedilen başlık oturuma eklendi ya da öncekiler düştü", path.name, c.name, work)
				}
			}
		}
	}
}

// Kazılan blok da aynı sıradan ve tek PoW giriş noktasından geçer (checkMined) ve ret önbelleğine
// yazmaz. Ebeveyni uç olmayan blok bayattır: iş ispatı denetlenmeden ErrStaleTemplate alır.
func TestSubmitBlockCheckOrder(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t).AccountID
	g := genesisOf(t, bc)
	inflated := coinbaseTo(miner)
	inflated.Amount++

	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"iş ispatı yok", func(b *Block) { withoutPoW(t, b) }, ErrInsufficientPoW},
		{"sonraki dönemin tohumuyla kazılmış", func(b *Block) { grindWrongSeed(bc.params, b, bc.params.PowEpochBlocks) }, ErrInsufficientPoW},
		{"özet başlığa uymuyor", func(b *Block) { b.Nonce++ }, ErrBadHash},
		{"yanlış yükseklik", func(b *Block) { b.Index = 5; regrind(b) }, ErrBadIndex},
		{"negatif yükseklik, iş ispatı yok", func(b *Block) { b.Index = -1; withoutPoW(t, b) }, ErrBadIndex},
		{"zaman medyanın gerisinde", func(b *Block) { b.Timestamp = g.Timestamp; regrind(b) }, ErrTimestampOld},
		{"zaman FTL'in ötesinde, iş ispatı yok", func(b *Block) { b.Timestamp += MaxFutureDrift + 1000; withoutPoW(t, b) }, ErrTimestampFuture},
		{"gövde boş", func(b *Block) { b.Transactions = nil }, ErrBadCoinbase},
		{"gövde başlığa bağlı değil", func(b *Block) { b.Transactions = []Transaction{inflated} }, ErrBadMerkleRoot},
	} {
		b := blockOn(t, bc, g, miner)
		c.mut(b)
		if err := bc.SubmitBlock(b); !errors.Is(err, c.want) {
			t.Fatalf("%s: %v, beklenen %v", c.name, err, c.want)
		}
		if _, ok := bc.index[b.Hash]; ok || bc.rejected.has(b.Hash) || tipHash(t, bc) != g.Hash {
			t.Fatalf("%s: reddedilen blok saklandı, önbelleğe alındı ya da uç oldu", c.name)
		}
	}

	// Gövdesi başlığına bağlı ama geçersiz kazılmış blok reddedilir; ret önbelleğe yazılmaz.
	bad := craftBlock(t, bc, []Transaction{inflated})
	if err := bc.SubmitBlock(bad); !errors.Is(err, ErrBadCoinbase) {
		t.Fatalf("şişirilmiş coinbase: %v, beklenen ErrBadCoinbase", err)
	}
	if bc.rejected.has(bad.Hash) {
		t.Fatal("kazılan bloğun reddi ret önbelleğine yazıldı")
	}

	first := blockOn(t, bc, g, miner)
	if err := bc.SubmitBlock(first); err != nil {
		t.Fatalf("geçerli blok: %v", err)
	}
	if tipHash(t, bc) != first.Hash {
		t.Fatal("kazılan blok uç olmadı")
	}
	// Uç değişti: genesis üzerine kurulu blok bayattır, iş ispatı taşısa da taşımasa da.
	for _, pow := range []bool{true, false} {
		stale := blockOn(t, bc, g, miner)
		if !pow {
			withoutPoW(t, stale)
		}
		if err := bc.SubmitBlock(stale); !errors.Is(err, ErrStaleTemplate) {
			t.Fatalf("bayat blok (iş ispatı %v): %v, beklenen ErrStaleTemplate", pow, err)
		}
	}
}

// Genesis de tek PoW giriş noktasından denetlenir (yükseklik 0, ilk dönemin tohumu): kimliği tutan ama
// iş ispatı, yüksekliği ya da gövdesi tutmayan genesis reddedilir ve düğüm öyle bir parametreyle açılmaz.
func TestGenesisNeedsPoW(t *testing.T) {
	p := RegtestParams
	g, err := NewGenesisBlock(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkGenesis(p, g); err != nil {
		t.Fatalf("regtest genesis'i: %v", err)
	}
	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"iş ispatı yok", func(b *Block) { withoutPoW(t, b) }, ErrInsufficientPoW},
		{"ikinci dönemin tohumuyla kazılmış", func(b *Block) { grindWrongSeed(p, b, p.PowEpochBlocks) }, ErrInsufficientPoW},
		{"yükseklik 1", func(b *Block) { b.Index = 1; regrind(b) }, ErrPowHeightMismatch},
		{"yükseklik ikinci dönemde", func(b *Block) { b.Index = p.PowEpochBlocks; regrind(b) }, ErrPowHeightMismatch},
		{"gövde başlığa bağlı değil", func(b *Block) { b.Transactions = []Transaction{coinbaseTo(p.GenesisReceiver())} }, ErrBadMerkleRoot},
		{"gövde boş", func(b *Block) { b.Transactions = nil }, ErrBadCoinbase},
		{"özet başlığa uymuyor", func(b *Block) { b.Nonce++ }, ErrBadHash},
		{"sürüm başka", func(b *Block) { b.Version = 2; regrind(b) }, ErrBadVersion},
	} {
		b := *g
		c.mut(&b)
		if err := checkGenesis(p, &b); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, beklenen %v", c.name, err, c.want)
		}
	}

	// Özeti parametrelerdekiyle aynı olan ama isabeti kendi hedefini karşılamayan genesis: düğüm açılmaz.
	// İkincisi iş ispatını ikinci dönemin tohumuyla taşır; genesis'in tohumu ilk döneminkidir.
	// Düğümün reddi yalnızca ErrBadGenesis'tir; nedenin iş ispatı olduğunu (özet parametrelerdekiyle
	// aynıdır, alıcı geçerlidir) checkGenesis'in hatası gösterir.
	for _, c := range []struct {
		name string
		mut  func(b *Block)
	}{
		{"iş ispatı olmayan genesis", func(b *Block) { withoutPoW(t, b) }},
		{"ikinci dönemin tohumuyla kazılmış genesis", func(b *Block) { grindWrongSeed(p, b, p.PowEpochBlocks) }},
	} {
		weak := *RegtestParams
		mined := genesisCandidate(&weak)
		c.mut(mined)
		weak.GenesisNonce, weak.GenesisHash = mined.Nonce, mined.Hash
		built, err := NewGenesisBlock(&weak)
		if err != nil || built.Hash != weak.GenesisHash {
			t.Fatalf("%s: parametrelerden kurulan genesis başka: %v", c.name, err)
		}
		if err := checkGenesis(&weak, built); !errors.Is(err, ErrInsufficientPoW) {
			t.Fatalf("%s: checkGenesis %v, beklenen ErrInsufficientPoW", c.name, err)
		}
		if _, err := NewBlockchain(t.TempDir(), &weak); !errors.Is(err, ErrBadGenesis) {
			t.Fatalf("%s: %v, beklenen ErrBadGenesis", c.name, err)
		}
	}
}

// İsabeti ve hedef karşılaştırmasını uzlaşma doğrulamasında yalnızca tek PoW giriş noktası kullanır. Test
// dışı kodda hashMeetsTarget yalnızca checkPoW'dan, kazıcının bayt karşılaştırması (meetsTargetBytes)
// yalnızca tarama döngüsünden (scanNonces) kullanılır. İsabetin çekirdeğini (powHitHeader) yalnızca
// checkPoW, tarama döngüsü ve dışa açık PowHit çağırır; Autolykos fonksiyonunu (AutolykosV2Hit) yalnızca
// çekirdek ve GPU arka ucunun bulduğu nonce'u konakta yeniden doğrulayan Scan. Yeni bir doğrulama yolu
// bunlardan biriyle PoW'u kendi başına hesaplar ya da karşılaştırırsa test kırmızıya döner: yol
// checkPoW'u çağırmalıdır. Yalnızca adı konmuş yardımcıları izler; satır içi karşılaştırmayı (lansman
// dosyasındaki Bitcoin başlığı) ve PowHit'in çağıranlarını yakalamaz.
func TestSinglePoWEntryPoint(t *testing.T) {
	watched := map[string]bool{"hashMeetsTarget": true, "meetsTargetBytes": true, "powHitHeader": true, "AutolykosV2Hit": true}
	var uses []string
	fset := token.NewFileSet()
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			// go aracının yok saydığı dizinler: adı "." ya da "_" ile başlayanlar ve testdata.
			if path != ".." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel("..", path)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			owner := "(paket düzeyi)"
			fn, isFunc := decl.(*ast.FuncDecl)
			if isFunc {
				owner = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || !watched[id.Name] {
					return true
				}
				if isFunc && id == fn.Name {
					return true // tanımın kendisi
				}
				uses = append(uses, id.Name+" <- "+filepath.ToSlash(rel)+" "+owner)
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(uses)
	want := []string{
		"AutolykosV2Hit <- core/pow.go powHitHeader",
		"AutolykosV2Hit <- gpu/autolykos_opencl.go Scan",
		"hashMeetsTarget <- core/pow.go checkPoW",
		"meetsTargetBytes <- core/minerworkers.go scanNonces",
		"powHitHeader <- core/minerworkers.go scanNonces",
		"powHitHeader <- core/pow.go PowHit",
		"powHitHeader <- core/pow.go checkPoW",
	}
	if strings.Join(uses, "\n") != strings.Join(want, "\n") {
		t.Fatalf("isabetin ve hedef karşılaştırmasının test dışı kullanımları:\n%s\nbeklenen:\n%s",
			strings.Join(uses, "\n"), strings.Join(want, "\n"))
	}
}
