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

// PoW bağlaması A2a'nın saldırı testleri (docs/MAINNET-ONCESI.md madde 7): denetim sırası (biçim →
// sürüm → kimlik → beklenen bits → yükseklik → zaman → PoW → Merkle ve gövde), tek PoW giriş noktası,
// ret önbelleği ve yetim kuralları. Negatif testler belirli hatayı bekler: PoW'un algoritması
// değişince (A2b) yanlış nedenle geçen test kalmasın.

// rehash başlık alanları değiştirilmiş bloğun özetini yeniden hesaplar: kimlik tutar, iş aranmaz.
func rehash(b *Block) *Block {
	b.Hash = b.CalculateHash()
	return b
}

// withoutPoW b'nin nonce'unu, özeti kendi hedefini karşılamayana kadar artırır: kimliği geçerli ama iş
// ispatı olmayan blok. Regtest hedefinde 16 nonce'un 15'i böyledir; hedefi çözülemeyen blok ilk
// denemede döner.
func withoutPoW(t *testing.T, b *Block) *Block {
	t.Helper()
	for b.Nonce = 0; b.Nonce < 1000; b.Nonce++ {
		if !MeetsTarget(rehash(b).Hash, b.Bits) {
			return b
		}
	}
	t.Fatal("iş ispatı olmayan nonce bulunamadı")
	return nil
}

// headerOf bloğun gövdesiz başlığıdır (eşin başlık yanıtında gönderdiği biçim).
func headerOf(b *Block) BlockHeader {
	return BlockHeader{Version: b.Version, Index: b.Index, Timestamp: b.Timestamp, PrevHash: b.PrevHash,
		MerkleRoot: b.MerkleRoot, Bits: b.Bits, Nonce: b.Nonce, Hash: b.Hash}
}

// Tek PoW giriş noktası (checkPoW). Girdi retleri (başlık yok, dönem tanımsız, yükseklik tohum alanının
// dışında, başlıktaki yükseklik başka, bits çözülemiyor) isabet hesaplanmadan döner: başlık iş ispatı
// taşısa da taşımasa da ret aynıdır ve hiçbiri ErrInsufficientPoW değildir. A2a'da isabet başlığın
// SHA256d özetidir, yani blok kimliğiyle aynı değerdir.
func TestCheckPoW(t *testing.T) {
	p := RegtestParams
	e := p.PowEpochBlocks
	last := (1<<32)*e - 1 // tohum alanındaki son yükseklik; koddaki sabitten türetilmez (TestPowSeed)

	// header, height yüksekliğini ilan eden örnek başlıktır; pow false ise hedefini karşılamaz.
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

	// A2a: isabet başlığın SHA256d özetidir. Karar, blok kimliğinin başlıktaki hedefi karşılamasıyla
	// birebir aynıdır; algoritma değişiminde (A2b) bu döngü yeni isabete göre yeniden yazılır.
	b := powTestBlock(7)
	met := 0
	for b.Nonce = 0; b.Nonce < 256; b.Nonce++ {
		hdr := mustHeader(t, rehash(b))
		meets := MeetsTarget(b.Hash, b.Bits)
		if meets {
			met++
		}
		err := checkPoW(p, &hdr, 7)
		if meets && err != nil || !meets && !errors.Is(err, ErrInsufficientPoW) {
			t.Fatalf("nonce %d: checkPoW %v; kimlik hedefi karşılıyor mu: %v", b.Nonce, err, meets)
		}
	}
	if met == 0 || met == 256 {
		t.Fatalf("256 nonce'un %d tanesi hedefi karşılıyor; örnek iki sınıfı da içermeli", met)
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
	miner := newKey(t).Address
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
	miner := newKey(t).Address
	g := genesisOf(t, bc)
	a1 := blockOn(t, bc, g, miner)
	mustAccept(t, bc, a1)
	// Durum kuralını çiğneyen blok saklanır ve geçersiz işaretlenir: çocukları ebeveynden reddedilir.
	inv := blockOn(t, bc, a1, miner, signedTx(t, alice, bob.Address, Coin, 1))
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
// ve önbelleğe alınmaz; ebeveyni gelince doğrulanmış yükseklikle baştan denetlenir.
func TestOrphanNeedsPoW(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t).Address
	g := genesisOf(t, bc)
	a1 := blockOn(t, bc, g, miner)
	a2 := blockOn(t, bc, a1, miner)
	last := (1<<32)*bc.params.PowEpochBlocks - 1

	checks := bc.bodyChecks.Load()
	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"iş ispatı yok", func(b *Block) { withoutPoW(t, b) }, ErrInsufficientPoW},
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

	// Yanlış yükseklik ilan eden blok, PoW'unu o yükseklikte taşıyorsa "ebeveyni bilinmiyor" yanıtını
	// alır (yükseklik henüz doğrulanamaz); ebeveyni gelince doğrulanmış yükseklikle PoW'dan önce düşer.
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
	miner := newKey(t).Address
	g := genesisOf(t, bc)
	a2 := blockOn(t, bc, blockOn(t, bc, g, miner), miner)

	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"iş taşıyan başlık", func(b *Block) {}, nil},
		{"iş ispatı yok", func(b *Block) { withoutPoW(t, b) }, ErrInsufficientPoW},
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
// ispatı taşısa da taşımasa da ret aynıdır); başka her şeyi geçerli ama iş ispatı olmayan başlık
// ErrInsufficientPoW alır. Reddedilen başlıktan öncekiler oturumda kalır, reddedilen eklenmez.
func TestHeaderPathsCheckOrder(t *testing.T) {
	dst, src := forked(t, 25, 30) // dst'nin ucu ağır: ön-senkronizasyon ilk başlıklarda tamamlanmaz
	good := src.HeadersAfter(dst.Locator(), MaxHeadersPerMsg)
	if len(good) != 30 {
		t.Fatalf("başlık sayısı %d, beklenen 30", len(good))
	}
	const k = 3 // değiştirilen başlığın sırası; ondan önceki k başlık geçerlidir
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

	// pows başlığın denendiği biçimlerdir: iş ispatı taşıyan (true) ve taşımayan (false).
	both := []bool{true, false}
	for _, c := range []struct {
		name string
		mut  func(h *BlockHeader)
		pows []bool
		want error
	}{
		{"yükseklik bir fazla", func(h *BlockHeader) { h.Index++ }, both, ErrBadIndex},
		{"yükseklik negatif", func(h *BlockHeader) { h.Index = -1 }, both, ErrBadIndex},
		{"beklenmeyen hedef", func(h *BlockHeader) { h.Bits = harder }, both, ErrBadDifficulty},
		{"zaman medyanın gerisinde", func(h *BlockHeader) { h.Timestamp = good[0].Timestamp }, both, ErrTimestampOld},
		{"zaman FTL'in ötesinde", func(h *BlockHeader) { h.Timestamp += MaxFutureDrift + 100000 }, both, ErrTimestampFuture},
		{"yalnızca iş ispatı eksik", func(h *BlockHeader) {}, []bool{false}, ErrInsufficientPoW},
	} {
		for _, path := range paths {
			for _, pow := range c.pows {
				h := good[k]
				c.mut(&h)
				b := h.asBlock()
				if pow {
					regrind(b)
				} else {
					withoutPoW(t, b)
				}
				h.Nonce, h.Hash = b.Nonce, b.Hash
				hs := append(append([]BlockHeader(nil), good[:k]...), h)

				s := path.open()
				n, err := s.Add(hs)
				if !errors.Is(err, c.want) || n != k {
					t.Fatalf("%s, %s (iş ispatı %v): n=%d err=%v, beklenen n=%d err=%v", path.name, c.name, pow, n, err, k, c.want)
				}
				if s.Last() != good[k-1].Hash {
					t.Fatalf("%s, %s (iş ispatı %v): reddedilen başlık oturuma eklendi ya da öncekiler düştü", path.name, c.name, pow)
				}
			}
		}
	}
}

// Kazılan blok da aynı sıradan ve tek PoW giriş noktasından geçer (checkMined) ve ret önbelleğine
// yazmaz. Ebeveyni uç olmayan blok bayattır: iş ispatı denetlenmeden ErrStaleTemplate alır.
func TestSubmitBlockCheckOrder(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t).Address
	g := genesisOf(t, bc)
	inflated := coinbaseTo(miner)
	inflated.Amount++

	for _, c := range []struct {
		name string
		mut  func(b *Block)
		want error
	}{
		{"iş ispatı yok", func(b *Block) { withoutPoW(t, b) }, ErrInsufficientPoW},
		{"özet başlığa uymuyor", func(b *Block) { b.Nonce++ }, ErrBadHash},
		{"yanlış yükseklik", func(b *Block) { b.Index = 5; regrind(b) }, ErrBadIndex},
		{"negatif yükseklik, iş ispatı yok", func(b *Block) { b.Index = -1; withoutPoW(t, b) }, ErrBadIndex},
		{"zaman medyanın gerisinde", func(b *Block) { b.Timestamp = g.Timestamp; regrind(b) }, ErrTimestampOld},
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

// Genesis de tek PoW giriş noktasından denetlenir (yükseklik 0): kimliği tutan ama iş ispatı,
// yüksekliği ya da gövdesi tutmayan genesis reddedilir ve düğüm öyle bir parametreyle açılmaz.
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
		{"yükseklik 1", func(b *Block) { b.Index = 1; regrind(b) }, ErrPowHeightMismatch},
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

	// Özeti parametrelerdekiyle aynı olan ama kendi hedefini karşılamayan genesis: düğüm açılmaz.
	weak := *RegtestParams
	for weak.GenesisNonce = 0; ; weak.GenesisNonce++ {
		if c := genesisCandidate(&weak); !MeetsTarget(c.Hash, c.Bits) {
			weak.GenesisHash = c.Hash
			break
		}
	}
	if _, err := NewBlockchain(t.TempDir(), &weak); !errors.Is(err, ErrBadGenesis) {
		t.Fatalf("iş ispatı olmayan genesis: %v, beklenen ErrBadGenesis", err)
	}
}

// Hedef karşılaştırmasını uzlaşma doğrulamasında yalnızca tek PoW giriş noktası yapar. Test dışı kodda
// hashMeetsTarget yalnızca checkPoW'dan ve yardımcı MeetsTarget'tan, kazıcının bayt karşılaştırması
// (meetsTargetBytes) yalnızca kazım döngüsünden kullanılır; MeetsTarget hiçbir yerden kullanılmaz. Yeni
// bir doğrulama yolu bu yardımcılardan biriyle PoW'u kendi başına karşılaştırırsa test kırmızıya döner:
// yol checkPoW'u çağırmalıdır. Yalnızca adı konmuş yardımcıları izler; satır içi karşılaştırmayı
// (kazıcıda MineBlock, lansman dosyasındaki Bitcoin başlığı) yakalamaz.
func TestSinglePoWEntryPoint(t *testing.T) {
	watched := map[string]bool{"hashMeetsTarget": true, "MeetsTarget": true, "meetsTargetBytes": true}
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
		"hashMeetsTarget <- core/pow.go checkPoW",
		"hashMeetsTarget <- core/target.go MeetsTarget",
		"meetsTargetBytes <- core/minerworkers.go checkNonce",
		"meetsTargetBytes <- core/minerworkers.go scanNonces",
	}
	if strings.Join(uses, "\n") != strings.Join(want, "\n") {
		t.Fatalf("hedef karşılaştırmasının test dışı kullanımları:\n%s\nbeklenen:\n%s",
			strings.Join(uses, "\n"), strings.Join(want, "\n"))
	}
}
