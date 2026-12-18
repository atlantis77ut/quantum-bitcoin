package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/blake2b"
)

// Zincirin M'sinin özetleri ile ilk ve son elemanı. Bağımsız betiğin (scripts/pow_vektor.py) hesabıdır;
// SHA256 özeti ile iki eleman ayrıca bash ve OpenSSL ile hesaplanmıştır. Go kodu bunları üretmez,
// yalnızca karşılaştırır.
const (
	powMSHA256     = "c32e512202a4d22d4fa5ec32eb869dc63d9e188471481956dc168e3caa714704"
	powMBlake2b256 = "a1b5bdd40f5343bef0d10e8eab04db1cfa976d8ccbdb50c42c70831ff382b4d8"
	powMFirst      = "9b7a5b959a1fc5e23d86567c117c0f848a5ab3ffcd8dba40303c7168120ee6ad"
	powMLast       = "1fed1f1960b98af6ac709dfc7b97d987f827d223edfe9aaf38770c43fbaf4a32"
)

// field(etiket) baytları, elle yazılmış: etiketin uzunluğu (4 bayt büyük-endian) ve ASCII baytları
// ("QBTC-POW-MSG-v1" 15 bayt, "QBTC-POW-M-v1" 13 bayt). writeField'in çıktısı bunlarla karşılaştırılır.
const (
	powMsgPrefixHex = "0000000f" + "514254432d504f572d4d53472d7631"
	powMPrefixHex   = "0000000d" + "514254432d504f572d4d2d7631"
)

// Ortak dosyadaki kayıt sayıları; dosya sessizce kısalırsa test kırmızıya döner.
const (
	powVectorCount   = 21
	powSeedCaseCount = 33
	powBoundaryCount = 9
)

// Başlıktaki nonce Autolykos'un nonce girdisiyle aynı boydadır; boylar ayrışırsa bu satır derlenmez.
var _ [headerNonceSize]byte = [AutolykosNonceSize]byte{}

// powTestBlock özet alanları kanonik olan işlemsiz bir örnek bloktur; PoW yalnızca başlığı okur.
func powTestBlock(height int64) *Block {
	return &Block{
		Version:    BlockVersion,
		Index:      height,
		Timestamp:  1794096000,
		PrevHash:   strings.Repeat("a1", 32),
		MerkleRoot: strings.Repeat("b2", 32),
		Bits:       0x200fffff,
		Nonce:      0x0102030405060708,
	}
}

// powNetworks vektör dosyasındaki ağ adlarının parametreleridir.
func powNetworks() map[string]*Params {
	return map[string]*Params{"mainnet": MainnetParams, "testnet": TestnetParams, "regtest": RegtestParams}
}

// powExpectRejected hata yolunun kapalı kaldığını denetler: beklenen hata döner, isabet 2^256 - 1'dir
// ve hiçbir hedefi karşılamaz (0x2100ffff compact kodlamanın çözebildiği en büyük değerdir). Girdi
// hatası "isabet hedefi karşılamıyor" sınıfında (ErrInsufficientPoW) dönmez: o kararı hedefle
// karşılaştıran çağıran verir.
func powExpectRejected(t *testing.T, name string, hit [32]byte, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: hata %v, beklenen %v", name, err, want)
	}
	if errors.Is(err, ErrInsufficientPoW) {
		t.Errorf("%s: girdi hatası ErrInsufficientPoW sınıfında döndü: %v", name, err)
	}
	if !bytes.Equal(hit[:], bytes.Repeat([]byte{0xff}, 32)) {
		t.Errorf("%s: hatayla birlikte dönen isabet %x; bütün baytlar 0xff olmalı", name, hit)
	}
	easiest, ok := compactToBig(0x2100ffff)
	if !ok {
		t.Fatal("en büyük compact değer çözülemedi")
	}
	if hashMeetsTarget(hit, powLimit) || hashMeetsTarget(hit, easiest) {
		t.Errorf("%s: hata yolundaki isabet bir hedefi karşılıyor", name)
	}
}

func mustHeader(t *testing.T, b *Block) [HeaderSize]byte {
	t.Helper()
	hdr, ok := b.headerBytes()
	if !ok {
		t.Fatal("başlık kodlanamadı")
	}
	return hdr
}

// TestPowChainM zincirin M'sini sabitler: alan kodlaması, uzunluğu, Ergo'nunkinden farklı olması,
// bağımsız betiğin verdiği özetler, tanımın elle kurulmuş hâli ve dışarıya verilen dilimin kopya olması.
func TestPowChainM(t *testing.T) {
	// Alan kodlaması işlem kimliğindekiyle aynıdır (writeField): uzunluk öneki ve etiket.
	for _, c := range []struct{ tag, want string }{
		{powMsgTag, powMsgPrefixHex},
		{powMTag, powMPrefixHex},
	} {
		var buf bytes.Buffer
		writeField(&buf, []byte(c.tag))
		if got := hex.EncodeToString(buf.Bytes()); got != c.want {
			t.Fatalf("field(%q) = %s, beklenen %s", c.tag, got, c.want)
		}
	}

	m := PowM()
	if len(m) != AutolykosMSize {
		t.Fatalf("M %d bayt, beklenen %d", len(m), AutolykosMSize)
	}
	if bytes.Equal(m, ergoAutolykosM()) {
		t.Fatal("zincirin M'si Ergo'nunkiyle aynı")
	}
	sum := sha256.Sum256(m)
	if got := hex.EncodeToString(sum[:]); got != powMSHA256 {
		t.Fatalf("M'nin SHA256 özeti %s, beklenen %s", got, powMSHA256)
	}
	b2 := blake2b.Sum256(m)
	if got := hex.EncodeToString(b2[:]); got != powMBlake2b256 || got == ergoMBlake2b256 {
		t.Fatalf("M'nin Blake2b256 özeti %s, beklenen %s", got, powMBlake2b256)
	}
	if got := hex.EncodeToString(m[:32]); got != powMFirst {
		t.Fatalf("M'nin ilk elemanı %s, beklenen %s", got, powMFirst)
	}
	if got := hex.EncodeToString(m[AutolykosMSize-32:]); got != powMLast {
		t.Fatalf("M'nin son elemanı %s, beklenen %s", got, powMLast)
	}

	// Tanım elle kurulur (etiket ve uzunluk öneki burada yeniden yazılmıştır, koddaki sabitlerden
	// alınmaz): eleman i = SHA256(00 00 00 0d ‖ "QBTC-POW-M-v1" ‖ i'nin 4 baytlık büyük-endian kodu).
	seen := make(map[[32]byte]bool)
	for i := 0; i < 256; i++ {
		pre := append([]byte{0, 0, 0, 13}, "QBTC-POW-M-v1"...)
		pre = append(pre, 0, 0, 0, byte(i))
		want := sha256.Sum256(pre)
		el := m[32*i:]
		if !bytes.Equal(el[:32], want[:]) {
			t.Fatalf("M'nin %d. elemanı tanımla eşleşmiyor: %x", i, el[:32])
		}
		seen[want] = true
	}
	if len(seen) != 256 {
		t.Fatalf("M'nin elemanları benzersiz değil: %d ayrı eleman", len(seen))
	}

	// Dönen dilim kopyadır: bozulması sonraki çağrıyı ve isabeti etkilemez.
	b := powTestBlock(5)
	before, err := b.PowHit(RegtestParams, 5)
	if err != nil {
		t.Fatal(err)
	}
	for i := range m {
		m[i] ^= 0xff
	}
	again := PowM()
	if &again[0] == &m[0] {
		t.Fatal("PowM iki çağrıda aynı diziyi verdi")
	}
	sum = sha256.Sum256(again)
	if got := hex.EncodeToString(sum[:]); got != powMSHA256 {
		t.Fatalf("dönen dilim bozulunca M değişti: %s", got)
	}
	after, err := b.PowHit(RegtestParams, 5)
	if err != nil || after != before {
		t.Fatalf("dönen dilim bozulunca isabet değişti: %x, %v", after, err)
	}
}

// TestPowMessage PoW girdisini (msg) sabitler: tanımın elle kurulmuş hâli, nonce'tan bağımsızlığı,
// başlığın geri kalan 88 baytının her birine bağlılığı ve blok kimliğiyle aynı 96 bayttan üretilmesi.
func TestPowMessage(t *testing.T) {
	b := powTestBlock(1441)
	hdr := mustHeader(t, b)
	base := powMessage(&hdr)

	// PoW'un başlıktan okuduğu alanlar header.go'daki düzendedir: nonce ilk 8 bayt, yükseklik [12:20].
	if binary.BigEndian.Uint64(hdr[:headerNonceSize]) != b.Nonce ||
		binary.BigEndian.Uint64(hdr[headerHeightStart:headerHeightEnd]) != uint64(b.Index) {
		t.Fatal("başlıktaki nonce ya da yükseklik alanı beklenen yerde değil")
	}

	// Tanım elle: msg = SHA256(00 00 00 0f ‖ "QBTC-POW-MSG-v1" ‖ başlık[8:96]).
	pre := append([]byte{0, 0, 0, 15}, "QBTC-POW-MSG-v1"...)
	pre = append(pre, hdr[8:]...)
	if len(pre) != 4+15+88 {
		t.Fatalf("ön görüntü %d bayt", len(pre))
	}
	if want := sha256.Sum256(pre); base != want {
		t.Fatalf("msg %x, tanıma göre %x", base, want)
	}

	// Kimlik aynı 96 baytın özetidir.
	id := hashHeader(hdr[:])
	if got := hex.EncodeToString(id[:]); got != b.CalculateHash() {
		t.Fatalf("kimlik %s, başlık baytlarının özeti %s", b.CalculateHash(), got)
	}

	// Nonce'un sekiz baytı msg'ye girmez (kimliğe girer).
	for i := 0; i < 8; i++ {
		mod := hdr
		mod[i] ^= 0x01
		if powMessage(&mod) != base {
			t.Fatalf("nonce baytı %d msg'yi değiştirdi", i)
		}
		if hashHeader(mod[:]) == id {
			t.Fatalf("nonce baytı %d kimliği değiştirmedi", i)
		}
	}
	// Geri kalan 88 baytın her biri msg'yi değiştirir.
	seen := map[[32]byte]int{base: -1}
	for i := 8; i < HeaderSize; i++ {
		mod := hdr
		mod[i] ^= 0x01
		msg := powMessage(&mod)
		if prev, dup := seen[msg]; dup {
			t.Fatalf("bayt %d çevrilince msg, %d ile aynı kaldı", i, prev)
		}
		seen[msg] = i
	}
	if hdr != mustHeader(t, b) {
		t.Fatal("powMessage başlığı değiştirdi")
	}

	// Alan düzeyinde: nonce dışındaki her başlık alanı hem kimliği hem msg'yi değiştirir; nonce
	// yalnızca kimliği.
	for _, c := range []struct {
		name    string
		mut     func(b *Block)
		wantMsg bool
	}{
		{"Nonce", func(b *Block) { b.Nonce++ }, false},
		{"Version", func(b *Block) { b.Version++ }, true},
		{"Index", func(b *Block) { b.Index++ }, true},
		{"Timestamp", func(b *Block) { b.Timestamp++ }, true},
		{"Bits", func(b *Block) { b.Bits++ }, true},
		{"PrevHash", func(b *Block) { b.PrevHash = strings.Repeat("c3", 32) }, true},
		{"MerkleRoot", func(b *Block) { b.MerkleRoot = strings.Repeat("d4", 32) }, true},
	} {
		other := *b
		c.mut(&other)
		otherHdr := mustHeader(t, &other)
		if other.CalculateHash() == b.CalculateHash() {
			t.Errorf("%s kimliği değiştirmedi", c.name)
		}
		if changed := powMessage(&otherHdr) != base; changed != c.wantMsg {
			t.Errorf("%s: msg değişti mi %v, beklenen %v", c.name, changed, c.wantMsg)
		}
	}
}

// TestPowSeed tablo tohumunun dönem sınırlarını üç ağın E değeriyle sınar: 0, E - 1, E, E + 1 ve son
// geçerli yükseklik (2^32 · E - 1) kabul; 2^32 · E, negatif ve int64 uçları ret.
func TestPowSeed(t *testing.T) {
	for _, p := range []*Params{MainnetParams, TestnetParams, RegtestParams} {
		e := p.PowEpochBlocks
		if e < 2 {
			t.Fatalf("%s: dönem %d blok; sınır testi en az 2 ister", p.Name, e)
		}
		// Son geçerli yükseklik 2^32 · E - 1'dir. Koddaki maxPowEpoch'tan türetilmez: sabit büyütülürse
		// dönem numarası tohumun dört baytına sığmaz ve başa sarar; bu test onu yakalamalıdır.
		last := (1<<32)*e - 1
		for _, c := range []struct {
			height int64
			want   string
		}{
			{0, "00000000"},
			{e - 1, "00000000"},
			{e, "00000001"},
			{e + 1, "00000001"},
			{2*e - 1, "00000001"},
			{2 * e, "00000002"},
			{last - e, "fffffffe"},
			{last - e + 1, "ffffffff"},
			{last, "ffffffff"},
		} {
			seed, err := p.PowSeed(c.height)
			if err != nil {
				t.Errorf("%s yükseklik %d: %v", p.Name, c.height, err)
				continue
			}
			if got := hex.EncodeToString(seed); got != c.want || len(seed) != AutolykosHeightSize {
				t.Errorf("%s yükseklik %d: tohum %s, beklenen %s", p.Name, c.height, got, c.want)
			}
		}
		for _, h := range []int64{last + 1, math.MaxInt64, -1, -e, math.MinInt64} {
			seed, err := p.PowSeed(h)
			if !errors.Is(err, ErrPowHeight) {
				t.Errorf("%s yükseklik %d: hata %v, beklenen ErrPowHeight", p.Name, h, err)
			}
			if seed != nil {
				t.Errorf("%s yükseklik %d: hatayla birlikte tohum döndü: %x", p.Name, h, seed)
			}
		}
		// Aynı yükseklik aynı tohumu verir ve dönen dilim paylaşılmaz.
		a, err := p.PowSeed(e)
		if err != nil {
			t.Fatalf("%s yükseklik %d: %v", p.Name, e, err)
		}
		a[3] ^= 0xff
		if again, err := p.PowSeed(e); err != nil || hex.EncodeToString(again) != "00000001" {
			t.Errorf("%s: dönen tohum bozulunca sonraki çağrı değişti: %x, %v", p.Name, again, err)
		}
	}

	// Dönemi tanımsız parametreler sıfıra bölmez, hata döner.
	zero, negative := *RegtestParams, *RegtestParams
	zero.PowEpochBlocks = 0
	negative.PowEpochBlocks = -4
	for _, p := range []*Params{nil, &zero, &negative} {
		for _, h := range []int64{0, 1, -1} {
			seed, err := p.PowSeed(h)
			if !errors.Is(err, ErrBadParams) || seed != nil {
				t.Errorf("dönemsiz parametre, yükseklik %d: tohum %x, hata %v", h, seed, err)
			}
		}
	}
}

// TestPowHitRejects isabet fonksiyonunun hata yollarını sınar: her birinde belirli hata ve en büyük
// isabet döner. Yükseklik uyuşmazlığı hem aynı dönemin içinde hem dönem sınırının iki yanında sınanır;
// yüksekliğin aralığı başlıkla karşılaştırmadan önce denetlenir.
func TestPowHitRejects(t *testing.T) {
	p := RegtestParams
	e := p.PowEpochBlocks
	// Son geçerli yükseklik (2^32 · E - 1); TestPowSeed'deki gibi koddaki sabitten türetilmez.
	last := (1<<32)*e - 1

	// Geçerli çağrılar: hata yok, isabet en büyük değer değil; blok üzerinden ve başlık dizisi
	// üzerinden hesap aynıdır.
	for _, h := range []int64{0, e - 1, e, e + 1, last} {
		b := powTestBlock(h)
		hit, err := b.PowHit(p, h)
		if err != nil {
			t.Fatalf("yükseklik %d: %v", h, err)
		}
		if bytes.Equal(hit[:], bytes.Repeat([]byte{0xff}, 32)) {
			t.Fatalf("yükseklik %d: geçerli çağrı en büyük isabeti döndürdü", h)
		}
		hdr := mustHeader(t, b)
		if direct, err := powHitHeader(p, &hdr, h); err != nil || direct != hit {
			t.Fatalf("yükseklik %d: başlık dizisinden isabet %x (%v), bloktan %x", h, direct, err, hit)
		}
	}

	upper := powTestBlock(5)
	upper.PrevHash = strings.ToUpper(upper.PrevHash)
	short := powTestBlock(5)
	short.MerkleRoot = short.MerkleRoot[:62]
	empty := powTestBlock(5)
	empty.PrevHash = ""
	var noBlock *Block

	zeroEpoch, zeroTable, bigTable := *p, *p, *p
	zeroEpoch.PowEpochBlocks = 0
	zeroTable.PowTableSize = 0
	bigTable.PowTableSize = AutolykosMaxN + 1

	for _, c := range []struct {
		name   string
		b      *Block
		p      *Params
		height int64
		want   error
	}{
		{"başlık bir üstte", powTestBlock(5), p, 4, ErrPowHeightMismatch},
		{"başlık bir altta", powTestBlock(5), p, 6, ErrPowHeightMismatch},
		{"aynı dönemde bir üstte", powTestBlock(e + 1), p, e, ErrPowHeightMismatch},
		{"aynı dönemde bir altta", powTestBlock(e), p, e + 1, ErrPowHeightMismatch},
		{"komşu dönemde bir üstte", powTestBlock(e), p, e - 1, ErrPowHeightMismatch},
		{"komşu dönemde bir altta", powTestBlock(e - 1), p, e, ErrPowHeightMismatch},
		{"başlık genesis, yükseklik 1", powTestBlock(0), p, 1, ErrPowHeightMismatch},
		{"başlık negatif, yükseklik geçerli", powTestBlock(-1), p, 5, ErrPowHeightMismatch},
		{"başlık en küçük int64, yükseklik 0", powTestBlock(math.MinInt64), p, 0, ErrPowHeightMismatch},
		{"başlık geçerli, yükseklik negatif", powTestBlock(5), p, -1, ErrPowHeight},
		{"başlık geçerli, dönem tohuma sığmıyor", powTestBlock(5), p, last + 1, ErrPowHeight},
		{"negatif yükseklik", powTestBlock(-1), p, -1, ErrPowHeight},
		{"en küçük int64", powTestBlock(math.MinInt64), p, math.MinInt64, ErrPowHeight},
		{"dönem tohuma sığmıyor", powTestBlock(last + 1), p, last + 1, ErrPowHeight},
		{"en büyük int64", powTestBlock(math.MaxInt64), p, math.MaxInt64, ErrPowHeight},
		{"önceki özet büyük harf", upper, p, 5, ErrBadHash},
		{"Merkle kökü kısa", short, p, 5, ErrBadHash},
		{"önceki özet boş", empty, p, 5, ErrBadHash},
		{"blok yok", noBlock, p, 0, ErrBadHash},
		{"parametre yok", powTestBlock(5), nil, 5, ErrBadParams},
		{"dönem sıfır", powTestBlock(5), &zeroEpoch, 5, ErrBadParams},
		{"tablo boyu sıfır", powTestBlock(5), &zeroTable, 5, ErrAutolykosInput},
		{"tablo boyu üst sınırın üstünde", powTestBlock(5), &bigTable, 5, ErrAutolykosInput},
	} {
		hit, err := c.b.PowHit(c.p, c.height)
		powExpectRejected(t, c.name, hit, err, c.want)
	}

	// Başlık dizisi üzerinden çağrı aynı hataları verir; dizi yoksa ErrBadHash.
	hdr := mustHeader(t, powTestBlock(5))
	for _, c := range []struct {
		name   string
		p      *Params
		hdr    *[HeaderSize]byte
		height int64
		want   error
	}{
		{"dizi yok", p, nil, 5, ErrBadHash},
		{"dizi: yükseklik uyuşmuyor", p, &hdr, 4, ErrPowHeightMismatch},
		{"dizi: negatif yükseklik", p, &hdr, -1, ErrPowHeight},
		{"dizi: parametre yok", nil, &hdr, 5, ErrBadParams},
		{"dizi: tablo boyu sıfır", &zeroTable, &hdr, 5, ErrAutolykosInput},
	} {
		hit, err := powHitHeader(c.p, c.hdr, c.height)
		powExpectRejected(t, c.name, hit, err, c.want)
	}
}

// TestPowHitConcurrent isabet fonksiyonunun paylaşılan durumu olmadığını sınar: aynı parametreler ve
// zincirin M'si ile eşzamanlı çağrılar sıralı hesapla aynı sonucu verir (CI'da yarış denetimiyle koşar).
func TestPowHitConcurrent(t *testing.T) {
	const workers, perWorker = 4, 6
	p := RegtestParams
	blockOf := func(k int) *Block {
		b := powTestBlock(int64(k))
		b.Nonce = uint64(k) * 0x9e3779b97f4a7c15
		return b
	}
	want := make([][32]byte, workers*perWorker)
	for k := range want {
		hit, err := blockOf(k).PowHit(p, int64(k))
		if err != nil {
			t.Fatal(err)
		}
		want[k] = hit
	}
	got := make([][32]byte, len(want))
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				k := w*perWorker + i
				hit, err := blockOf(k).PowHit(p, int64(k))
				if err != nil {
					errs[w] = err
					return
				}
				got[k] = hit
			}
		}(w)
	}
	wg.Wait()
	for w, err := range errs {
		if err != nil {
			t.Fatalf("işçi %d: %v", w, err)
		}
	}
	for k := range want {
		if got[k] != want[k] {
			t.Fatalf("blok %d: eşzamanlı %x, sıralı %x", k, got[k], want[k])
		}
	}
}

// powVectorFile bağımsız betiğin (scripts/pow_vektor.py) ürettiği ortak dosyadır:
// testdata/autolykos/pow_vectors.json. Betik Go kodunu çağırmaz: başlığı, kimliği, msg'yi, tohumu ve
// isabeti kendi hesaplar. Dosyanın betiğin üreteceği baytlarla aynı olduğunu CI'da betik denetler;
// buradaki test her değerin Go kodunun hesapladığıyla aynı olduğunu denetler.
type powVectorFile struct {
	Generator      string                      `json:"generator"`
	MsgTag         string                      `json:"msg_tag"`
	MTag           string                      `json:"m_tag"`
	MsgPrefix      string                      `json:"msg_prefix"`
	MPrefix        string                      `json:"m_prefix"`
	MFirst         string                      `json:"m_first"`
	MLast          string                      `json:"m_last"`
	MSHA256        string                      `json:"m_sha256"`
	MBlake2b256    string                      `json:"m_blake2b256"`
	Networks       map[string]powVectorNetwork `json:"networks"`
	Vectors        []powVector                 `json:"vectors"`
	Seeds          []powSeedCase               `json:"seeds"`
	TargetBoundary []powBoundaryCase           `json:"target_boundary"`
}

type powVectorNetwork struct {
	EpochBlocks int64  `json:"epoch_blocks"`
	TableSize   uint32 `json:"table_size"`
}

type powVector struct {
	Name       string `json:"name"`
	Network    string `json:"network"`
	Height     int64  `json:"height"`
	Version    uint32 `json:"version"`
	Timestamp  int64  `json:"timestamp"`
	Bits       string `json:"bits"`
	PrevHash   string `json:"prev_hash"`
	MerkleRoot string `json:"merkle_root"`
	Nonce      string `json:"nonce"`
	Header     string `json:"header"`
	ID         string `json:"id"`
	Msg        string `json:"msg"`
	Seed       string `json:"seed"`
	Hit        string `json:"hit"`
}

// powSeedCase bir dönem sınırıdır; Seed nil ise yükseklik reddedilmelidir.
type powSeedCase struct {
	Network string  `json:"network"`
	Height  int64   `json:"height"`
	Seed    *string `json:"seed"`
}

// powBoundaryCase hedef kuralının sınırıdır: Vector adlı vektörün isabeti Target'ı (256 bit) karşılar mı.
type powBoundaryCase struct {
	Vector string `json:"vector"`
	Target string `json:"target"`
	Meets  bool   `json:"meets"`
}

func loadPowVectors(t *testing.T) powVectorFile {
	t.Helper()
	const path = "testdata/autolykos/pow_vectors.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("vektör dosyası okunamadı: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f powVectorFile
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("%s çözülemedi: %v", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("%s: nesneden sonra artık veri var (%v)", path, err)
	}
	return f
}

// block vektörün başlık alanlarından işlemsiz bir blok kurar.
func (v powVector) block(t *testing.T) *Block {
	t.Helper()
	bits, err := strconv.ParseUint(v.Bits, 16, 32)
	if err != nil || len(v.Bits) != 8 {
		t.Fatalf("%s: bits %q çözülemedi: %v", v.Name, v.Bits, err)
	}
	nonce, err := strconv.ParseUint(v.Nonce, 16, 64)
	if err != nil || len(v.Nonce) != 16 {
		t.Fatalf("%s: nonce %q çözülemedi: %v", v.Name, v.Nonce, err)
	}
	return &Block{
		Version:    v.Version,
		Index:      v.Height,
		Timestamp:  v.Timestamp,
		PrevHash:   v.PrevHash,
		MerkleRoot: v.MerkleRoot,
		Bits:       uint32(bits),
		Nonce:      nonce,
	}
}

// TestPowVectorFile Go kodunu bağımsız betiğin vektörlerine karşı sınar: alan kodlaması, ağ
// parametreleri, zincirin M'si, her örnek başlığın baytları, kimliği, msg'si, tohumu ve isabeti; dönem
// sınırları (retler dahil) ve hedef kuralının sınırı (isabet = hedef kabul edilir).
func TestPowVectorFile(t *testing.T) {
	f := loadPowVectors(t)
	if f.Generator != "scripts/pow_vektor.py" {
		t.Fatalf("üretici %q", f.Generator)
	}
	// Etiketler iki adımda sabitlenir: dosyadakiler karar metnindeki dizelerle, koddakiler dosyadakilerle
	// aynıdır. Tek koşulda yazılmaz: aynı ifadeyi iki sabitle karşılaştıran || zinciri go vet'e takılır.
	if f.MsgTag != "QBTC-POW-MSG-v1" || f.MTag != "QBTC-POW-M-v1" {
		t.Fatalf("dosyadaki etiketler %q, %q", f.MsgTag, f.MTag)
	}
	if f.MsgTag != powMsgTag || f.MTag != powMTag {
		t.Fatalf("koddaki etiketler %q, %q; dosyada %q, %q", powMsgTag, powMTag, f.MsgTag, f.MTag)
	}
	// Betiğin kendi kodlamasıyla yazdığı field(etiket) baytları writeField'inkilerle aynıdır.
	for _, c := range []struct{ name, tag, file, want string }{
		{"msg_prefix", powMsgTag, f.MsgPrefix, powMsgPrefixHex},
		{"m_prefix", powMTag, f.MPrefix, powMPrefixHex},
	} {
		var buf bytes.Buffer
		writeField(&buf, []byte(c.tag))
		if got := hex.EncodeToString(buf.Bytes()); got != c.file || got != c.want {
			t.Fatalf("%s: writeField %s, dosyada %s, beklenen %s", c.name, got, c.file, c.want)
		}
	}
	m := PowM()
	if got := hex.EncodeToString(m[:32]); got != f.MFirst || got != powMFirst {
		t.Fatalf("M'nin ilk elemanı %s, dosyada %s", got, f.MFirst)
	}
	if got := hex.EncodeToString(m[AutolykosMSize-32:]); got != f.MLast || got != powMLast {
		t.Fatalf("M'nin son elemanı %s, dosyada %s", got, f.MLast)
	}
	sum := sha256.Sum256(m)
	if got := hex.EncodeToString(sum[:]); got != f.MSHA256 || got != powMSHA256 {
		t.Fatalf("M'nin SHA256 özeti %s, dosyada %s", got, f.MSHA256)
	}
	b2 := blake2b.Sum256(m)
	if got := hex.EncodeToString(b2[:]); got != f.MBlake2b256 || got != powMBlake2b256 {
		t.Fatalf("M'nin Blake2b256 özeti %s, dosyada %s", got, f.MBlake2b256)
	}

	nets := powNetworks()
	if len(f.Networks) != len(nets) {
		t.Fatalf("dosyada %d ağ, beklenen %d", len(f.Networks), len(nets))
	}
	for name, p := range nets {
		n, ok := f.Networks[name]
		if !ok || n.EpochBlocks != p.PowEpochBlocks || n.TableSize != p.PowTableSize {
			t.Fatalf("%s: dosyada E = %d, N = %d; parametrelerde E = %d, N = %d", name, n.EpochBlocks, n.TableSize,
				p.PowEpochBlocks, p.PowTableSize)
		}
	}

	if len(f.Vectors) != powVectorCount {
		t.Fatalf("%d vektör, beklenen %d", len(f.Vectors), powVectorCount)
	}
	type slot struct {
		network string
		height  int64
	}
	hits := make(map[string][32]byte)
	msgs := make(map[slot]string)
	for _, v := range f.Vectors {
		p, ok := nets[v.Network]
		if !ok {
			t.Fatalf("%s: bilinmeyen ağ %q", v.Name, v.Network)
		}
		if _, dup := hits[v.Name]; dup {
			t.Fatalf("yinelenen vektör adı %q", v.Name)
		}
		b := v.block(t)
		hdr := mustHeader(t, b)
		if got := hex.EncodeToString(hdr[:]); got != v.Header {
			t.Errorf("%s: başlık %s, beklenen %s", v.Name, got, v.Header)
		}
		if got := b.CalculateHash(); got != v.ID {
			t.Errorf("%s: kimlik %s, beklenen %s", v.Name, got, v.ID)
		}
		msg := powMessage(&hdr)
		if got := hex.EncodeToString(msg[:]); got != v.Msg {
			t.Errorf("%s: msg %s, beklenen %s", v.Name, got, v.Msg)
		}
		seed, err := p.PowSeed(v.Height)
		if err != nil {
			t.Fatalf("%s: tohum: %v", v.Name, err)
		}
		if got := hex.EncodeToString(seed); got != v.Seed {
			t.Errorf("%s: tohum %s, beklenen %s", v.Name, got, v.Seed)
		}
		hit, err := b.PowHit(p, v.Height)
		if err != nil {
			t.Fatalf("%s: isabet: %v", v.Name, err)
		}
		if got := hex.EncodeToString(hit[:]); got != v.Hit {
			t.Errorf("%s: isabet %s, beklenen %s", v.Name, got, v.Hit)
		}
		// Başlık dizisi üzerinden hesap (tek PoW giriş noktasının kullanacağı yol) aynı isabeti verir.
		fromHdr, err := powHitHeader(p, &hdr, v.Height)
		if err != nil || fromHdr != hit {
			t.Errorf("%s: başlık dizisinden isabet %x (%v), bloktan %x", v.Name, fromHdr, err, hit)
		}
		// Bileşim: isabet, dosyadaki msg ve tohumla AutolykosV2Hit'in verdiği değerdir.
		direct, err := AutolykosV2Hit(autolykosHex(t, v.Msg), hdr[:8], autolykosHex(t, v.Seed), p.PowTableSize, PowM())
		if err != nil || direct != hit {
			t.Errorf("%s: AutolykosV2Hit %x (%v), PowHit %x", v.Name, direct, err, hit)
		}
		// Tek PoW giriş noktasının kararı dosyadaki isabetten çıkar: isabet başlığın kendi hedefini (bits)
		// karşılıyorsa kabul, karşılamıyorsa ErrInsufficientPoW. Dosyadaki örnek başlıklar kazılmamıştır;
		// kabul edilen örnekleri genesis vektörleri (TestGenesisPinned) ve TestCheckPoW verir.
		target, err := TargetFromBits(b.Bits)
		if err != nil {
			t.Fatalf("%s: bits: %v", v.Name, err)
		}
		var fileHit [32]byte
		if n := copy(fileHit[:], autolykosHex(t, v.Hit)); n != len(fileHit) {
			t.Fatalf("%s: dosyadaki isabet %d bayt", v.Name, n)
		}
		meets := hashMeetsTarget(fileHit, target)
		if err := checkPoW(p, &hdr, v.Height); (err == nil) != meets || (err != nil && !errors.Is(err, ErrInsufficientPoW)) {
			t.Errorf("%s: checkPoW %v; dosyadaki isabet hedefi (%s) karşılıyor mu %v", v.Name, err, v.Bits, meets)
		}
		// Aynı ağ ve yükseklikteki vektörler aynı başlığın başka nonce'larıdır: msg aynı kalır.
		at := slot{v.Network, v.Height}
		if prev, seen := msgs[at]; seen && prev != v.Msg {
			t.Errorf("%s: aynı başlığın msg'si nonce ile değişti", v.Name)
		}
		msgs[at] = v.Msg
		hits[v.Name] = hit
	}
	// Her ağın dönem sınırı yükseklikleri dosyada olmalı (madde 7, tohum şartı); sonuncusu 2^32 · E - 1'dir
	// ve koddaki sabitten türetilmez.
	for name, p := range nets {
		e := p.PowEpochBlocks
		for _, h := range []int64{0, e - 1, e, e + 1, (1<<32)*e - 1} {
			if _, ok := msgs[slot{name, h}]; !ok {
				t.Errorf("%s: %d yüksekliği için vektör yok", name, h)
			}
		}
	}

	// Dönem sınırları: tohum, reddedilen yükseklikte nil.
	if len(f.Seeds) != powSeedCaseCount {
		t.Fatalf("%d tohum sınırı, beklenen %d", len(f.Seeds), powSeedCaseCount)
	}
	rejected := 0
	for _, s := range f.Seeds {
		p, ok := nets[s.Network]
		if !ok {
			t.Fatalf("tohum sınırı: bilinmeyen ağ %q", s.Network)
		}
		seed, err := p.PowSeed(s.Height)
		if s.Seed == nil {
			rejected++
			if !errors.Is(err, ErrPowHeight) || seed != nil {
				t.Errorf("%s yükseklik %d: tohum %x, hata %v; reddedilmeliydi", s.Network, s.Height, seed, err)
			}
			continue
		}
		if err != nil || hex.EncodeToString(seed) != *s.Seed {
			t.Errorf("%s yükseklik %d: tohum %x (%v), beklenen %s", s.Network, s.Height, seed, err, *s.Seed)
		}
	}
	if rejected != 4*len(nets) {
		t.Fatalf("%d reddedilen yükseklik, beklenen %d", rejected, 4*len(nets))
	}

	// Hedef kuralı isabet <= hedef'tir (Ergo'da <): hedef = isabet kabul, bir eksiği ret, bir fazlası
	// kabul edilir. Compact kodlama 256 bitlik bir isabete tam eşit bir hedef veremez; kural bu yüzden
	// hashMeetsTarget düzeyinde 256 bitlik hedefle sınanır.
	if len(f.TargetBoundary) != powBoundaryCount {
		t.Fatalf("%d hedef sınırı, beklenen %d", len(f.TargetBoundary), powBoundaryCount)
	}
	one := big.NewInt(1)
	seenDiff := make(map[int]int)
	for _, c := range f.TargetBoundary {
		hit, ok := hits[c.Vector]
		if !ok {
			t.Fatalf("hedef sınırı: bilinmeyen vektör %q", c.Vector)
		}
		raw := autolykosHex(t, c.Target)
		if len(raw) != 32 {
			t.Fatalf("%s: hedef %d bayt", c.Vector, len(raw))
		}
		target := new(big.Int).SetBytes(raw)
		if got := hashMeetsTarget(hit, target); got != c.Meets {
			t.Errorf("%s hedef %s: karşılıyor mu %v, beklenen %v", c.Vector, c.Target, got, c.Meets)
		}
		diff := new(big.Int).Sub(target, new(big.Int).SetBytes(hit[:]))
		if diff.CmpAbs(one) > 0 {
			t.Fatalf("%s: hedef isabetin bir yakınında değil", c.Vector)
		}
		if want := diff.Sign() >= 0; c.Meets != want {
			t.Errorf("%s hedef %s: dosyada %v, kurala göre %v", c.Vector, c.Target, c.Meets, want)
		}
		seenDiff[diff.Sign()]++
	}
	for _, sign := range []int{-1, 0, 1} {
		if seenDiff[sign] != len(nets) {
			t.Fatalf("hedef − isabet = %d durumu %d kez, beklenen %d", sign, seenDiff[sign], len(nets))
		}
	}
}

// TestPowParams ağların PoW tablo parametrelerini, ağ adına göre türetimi ve Validate'in yeni kurallarını
// sınar.
func TestPowParams(t *testing.T) {
	// Kararlar (2026-12-04): mainnet'te tohum günde bir, testnet'te saatte bir, regtest'te 4 blokta
	// bir değişir; tablo boyu 2^26, regtest'te 1024. Blok sayıları 60 sn'lik blok süresi içindir.
	for _, c := range []struct {
		p       *Params
		epoch   int64
		seconds int64
		table   uint32
	}{
		{MainnetParams, 1440, 86400, 1 << 26},
		{TestnetParams, 60, 3600, 1 << 26},
		{RegtestParams, 4, 240, 1024},
	} {
		if c.p.PowEpochBlocks != c.epoch || c.p.PowTableSize != c.table {
			t.Errorf("%s: E = %d, N = %d; beklenen %d, %d", c.p.Name, c.p.PowEpochBlocks, c.p.PowTableSize,
				c.epoch, c.table)
		}
		if got := c.p.PowEpochBlocks * c.p.TargetSpacing; got != c.seconds {
			t.Errorf("%s: dönem %d sn, beklenen %d", c.p.Name, got, c.seconds)
		}
		if err := c.p.Validate(); err != nil {
			t.Errorf("%s: %v", c.p.Name, err)
		}
	}

	// Türetim ağ adına göredir ve withEmission'ın son adımıdır: blok süresi değiştirilip yeniden
	// türetilen kopya kendi ağının dönemini korur (testnet saatlik, regtest 4 blok, diğer her ad günlük).
	for _, c := range []struct {
		name    string
		base    *Params
		spacing int64
		epoch   int64
		table   uint32
	}{
		{"testnet 30 sn", TestnetParams, 30, 120, 1 << 26},
		{"testnet 120 sn", TestnetParams, 120, 30, 1 << 26},
		{"regtest 30 sn", RegtestParams, 30, 4, 1024},
		{"mainnet 30 sn", MainnetParams, 30, 2880, 1 << 26},
		{"başka ad 30 sn", &Params{Name: "p30"}, 30, 2880, 1 << 26},
		{"başka ad 60 sn", &Params{Name: "p60"}, 60, 1440, 1 << 26},
	} {
		p := *c.base
		p.TargetSpacing = c.spacing
		withEmission(&p)
		if p.PowEpochBlocks != c.epoch || p.PowTableSize != c.table {
			t.Errorf("%s: E = %d, N = %d; beklenen %d, %d", c.name, p.PowEpochBlocks, p.PowTableSize, c.epoch, c.table)
		}
	}

	// Her yeni kuralın reddi. Taban parametreler geçerlidir; tek alan bozulur ve hata PoW kuralından
	// gelir. Böyle bir ağla düğüm de açılmaz. Çarpımda taşan dönem: (2^62 + 1440) · 60, 64 bitte
	// 86400'e sarar; kural bölmeyle denetlendiği için geçmez.
	for _, c := range []struct {
		name string
		base *Params
		mut  func(p *Params)
	}{
		{"dönem sıfır", RegtestParams, func(p *Params) { p.PowEpochBlocks = 0 }},
		{"dönem negatif", RegtestParams, func(p *Params) { p.PowEpochBlocks = -1 }},
		{"tablo boyu sıfır", RegtestParams, func(p *Params) { p.PowTableSize = 0 }},
		{"tablo boyu üst sınırın üstünde", RegtestParams, func(p *Params) { p.PowTableSize = AutolykosMaxN + 1 }},
		{"tablo boyu en büyük uint32", TestnetParams, func(p *Params) { p.PowTableSize = math.MaxUint32 }},
		{"testnet dönemi sıfır", TestnetParams, func(p *Params) { p.PowEpochBlocks = 0 }},
		{"mainnet dönemi sıfır", MainnetParams, func(p *Params) { p.PowEpochBlocks = 0 }},
		{"mainnet tablo boyu sıfır", MainnetParams, func(p *Params) { p.PowTableSize = 0 }},
		{"mainnet tablo boyu bir eksik", MainnetParams, func(p *Params) { p.PowTableSize = 1<<26 - 1 }},
		{"mainnet tablo boyu bir fazla", MainnetParams, func(p *Params) { p.PowTableSize = 1<<26 + 1 }},
		{"mainnet tablo boyu regtest'inki", MainnetParams, func(p *Params) { p.PowTableSize = 1024 }},
		{"mainnet tablo boyu iki katı", MainnetParams, func(p *Params) { p.PowTableSize = 1 << 27 }},
		{"mainnet dönemi bir eksik", MainnetParams, func(p *Params) { p.PowEpochBlocks-- }},
		{"mainnet dönemi bir fazla", MainnetParams, func(p *Params) { p.PowEpochBlocks++ }},
		{"mainnet dönemi saatlik", MainnetParams, func(p *Params) { p.PowEpochBlocks = 60 }},
		{"mainnet dönemi regtest'inki", MainnetParams, func(p *Params) { p.PowEpochBlocks = 4 }},
		{"mainnet dönemi çarpımda taşıyor", MainnetParams, func(p *Params) { p.PowEpochBlocks = 1<<62 + 1440 }},
	} {
		p := *c.base
		if err := p.Validate(); err != nil {
			t.Fatalf("%s: taban parametreler geçersiz: %v", c.name, err)
		}
		c.mut(&p)
		err := p.Validate()
		if !errors.Is(err, ErrBadParams) || !strings.Contains(err.Error(), "PoW") {
			t.Errorf("%s: Validate %v; PoW kuralından ErrBadParams bekleniyordu", c.name, err)
		}
		if _, err := NewBlockchain(t.TempDir(), &p); !errors.Is(err, ErrBadParams) {
			t.Errorf("%s: NewBlockchain %v", c.name, err)
		}
	}

	// Mainnet'te dönem blok süresinden türetilir: 30 sn'lik blokta günlük dönem 2880 bloktur ve 1440
	// (yarım gün) reddedilir.
	fast := withEmission(&Params{Name: "mainnet", Bits: MainnetParams.Bits, PowLimitBits: MainnetParams.PowLimitBits,
		TargetSpacing: 30})
	if fast.PowEpochBlocks != 2880 || fast.PowTableSize != 1<<26 {
		t.Fatalf("30 sn türetimi: E = %d, N = %d", fast.PowEpochBlocks, fast.PowTableSize)
	}
	if err := fast.Validate(); err != nil {
		t.Fatal(err)
	}
	fast.PowEpochBlocks = 1440
	if err := fast.Validate(); !errors.Is(err, ErrBadParams) || !strings.Contains(err.Error(), "PoW") {
		t.Fatalf("30 sn'de 1440 blokluk mainnet dönemi kabul edildi: %v", err)
	}
	// Günü tam bölmeyen blok süresi (7 sn) mainnet'te hiçbir dönemle geçmez.
	odd := *MainnetParams
	odd.TargetSpacing = 7
	for _, e := range []int64{86400 / 7, 86400/7 + 1} {
		odd.PowEpochBlocks = e
		if err := odd.Validate(); !errors.Is(err, ErrBadParams) || !strings.Contains(err.Error(), "PoW") {
			t.Fatalf("7 sn'lik blokta %d blokluk mainnet dönemi: %v", e, err)
		}
	}

	// Mainnet dışındaki ağlar başka dönem ve tablo boyu seçebilir (aralık içinde).
	other := *TestnetParams
	for _, c := range []struct {
		epoch int64
		table uint32
	}{
		{1, 1},
		{7, 1024},
		{math.MaxInt64, AutolykosMaxN},
	} {
		other.PowEpochBlocks, other.PowTableSize = c.epoch, c.table
		if err := other.Validate(); err != nil {
			t.Errorf("testnet E = %d, N = %d reddedildi: %v", c.epoch, c.table, err)
		}
	}

	// Dönem süresi blok süresine tam bölünmüyorsa (ya da değerlerden biri pozitif değilse) türetim
	// paket başlatılırken panikler; regtest'in dönemi blok sayısıdır, blok süresine bağlı değildir.
	if got := withPowEpoch(&Params{Name: "p", TargetSpacing: 30}, 3600).PowEpochBlocks; got != 120 {
		t.Fatalf("30 sn'de saatlik dönem %d blok", got)
	}
	if got := withPow(&Params{Name: "regtest", TargetSpacing: 7}); got.PowEpochBlocks != 4 || got.PowTableSize != 1024 {
		t.Fatalf("7 sn'lik regtest: E = %d, N = %d", got.PowEpochBlocks, got.PowTableSize)
	}
	mustPanic := func(name string, derive func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s kabul edildi", name)
			}
		}()
		derive()
	}
	for _, c := range []struct{ spacing, seconds int64 }{
		{7, 86400},
		{0, 86400},
		{-60, 86400},
		{60, 0},
		{60, -3600},
		{60, 86401},
	} {
		name := fmt.Sprintf("withPowEpoch: blok süresi %d sn, dönem %d sn", c.spacing, c.seconds)
		mustPanic(name, func() { withPowEpoch(&Params{Name: "p", TargetSpacing: c.spacing}, c.seconds) })
	}
	for _, name := range []string{"mainnet", "testnet", "p7"} {
		mustPanic("withPow: 7 sn'lik "+name, func() { withPow(&Params{Name: name, TargetSpacing: 7}) })
	}
}
