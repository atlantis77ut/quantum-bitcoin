package core

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"math/rand"
	"os"
	"sync"
	"testing"

	"golang.org/x/crypto/blake2b"
)

// Ergo'nun resmî Autolykos v2 vektörü (ergoplatform/ergo, AutolykosPowSchemeSpec.scala, "test vectors
// for first increase in N value (height 614,400)"). ergoVectorB o başlığın hedefidir (b = q / zorluk;
// q secp256k1'in grup mertebesi, zorluk 16384); Ergo'da geçerlilik isabet < b'dir.
const (
	ergoVectorMsg    = "548c3e602a8f36f8f2738f5f643b02425038044d98543a51cabaa9785e7e864f"
	ergoVectorNonce  = "0000000000003105"
	ergoVectorHeight = 614400
	ergoVectorN      = 70464240
	ergoVectorHit    = "0002fcb113fe65e5754959872dfdbffea0489bf830beb4961ddc0e9e66a1412a"
	ergoVectorB      = "7067388259113537318333190002971674063283542741642755394446115914399301849"
)

// ergoMBlake2b256 Ergo'nun M sabitinin Blake2b256 özetidir (bağımsız betiğin hesabı).
const ergoMBlake2b256 = "7ceb9f68dcbf0c5a6c4dc7737810d73766f1c9ec87e72dedd70638def097a930"

// autolykosVectorCount ortak dosyadaki vektör sayısıdır; dosya sessizce kısalırsa test kırmızıya döner.
const autolykosVectorCount = 45

// autolykosSink benchmark sonucunun derleyici tarafından atılmasını önler.
var autolykosSink [32]byte

func autolykosHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex çözülemedi (%q): %v", s, err)
	}
	return b
}

func autolykosBE32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

// ergoAutolykosM Ergo'nun M sabitidir: 0..1023 sayılarının 8 baytlık büyük-endian kodlamalarının
// birleşimi. Yalnızca testte durur: zincirin kendi M'si kararlaştırılmadı ve Ergo'nunki üretim koduna
// girmez ki yanlışlıkla uzlaşmaya bağlanmasın (docs/MAINNET-ONCESI.md madde 7).
func ergoAutolykosM() []byte {
	m := make([]byte, AutolykosMSize)
	for i := 0; i < AutolykosMSize/8; i++ {
		binary.BigEndian.PutUint64(m[8*i:], uint64(i))
	}
	return m
}

// ergoAutolykosN Ergo'nun tablo boyu takvimidir (AutolykosPowScheme.calcN, başlık sürümü 2): 614.400'e
// kadar 2^26, sonra her 51.200 blokta bir "100'e böl, 105 ile çarp" adımı, 4.198.400'den sonra sabit.
// Yalnızca testte durur: kendi N takvimimiz Ergo'dan kopyalanmaz.
func ergoAutolykosN(height uint32) uint32 {
	const (
		nBase          = 1 << 26
		increaseStart  = 600 * 1024
		increasePeriod = 50 * 1024
		maxHeight      = 4198400
	)
	if height > maxHeight {
		height = maxHeight
	}
	if height < increaseStart {
		return nBase
	}
	iters := (height-increaseStart)/increasePeriod + 1
	n := uint32(nBase)
	for i := uint32(0); i < iters; i++ {
		n = n / 100 * 105
	}
	return n
}

// autolykosTestM vektör dosyasındaki bir M deseninin 8192 baytıdır. "ergo" Ergo'nun sabitidir; diğer
// ikisi yalnızca M'nin parametre olduğunu ve bütün baytlarının özete girdiğini sınayan desenlerdir,
// zincir sabiti değildir.
func autolykosTestM(t testing.TB, pattern string) []byte {
	t.Helper()
	m := ergoAutolykosM()
	switch pattern {
	case "ergo":
	case "ergo-first-byte-flipped":
		m[0] ^= 0xff
	case "ergo-last-byte-flipped":
		m[len(m)-1] ^= 0xff
	default:
		t.Fatalf("bilinmeyen M deseni: %q", pattern)
	}
	return m
}

// TestAutolykosV2ErgoVector Go uygulamasını Ergo sabitleriyle Ergo'nun resmî vektörüne karşı sınar
// (madde 7, şart f). Bu yalnızca zincire özgü sabitlerle değişmeyecek kısmı doğrular.
func TestAutolykosV2ErgoVector(t *testing.T) {
	n := ergoAutolykosN(ergoVectorHeight)
	if n != ergoVectorN {
		t.Fatalf("N = %d, beklenen %d", n, ergoVectorN)
	}
	hit, err := AutolykosV2Hit(autolykosHex(t, ergoVectorMsg), autolykosHex(t, ergoVectorNonce),
		autolykosBE32(ergoVectorHeight), n, ergoAutolykosM())
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(hit[:]); got != ergoVectorHit {
		t.Fatalf("isabet %s, beklenen %s", got, ergoVectorHit)
	}
	b, ok := new(big.Int).SetString(ergoVectorB, 10)
	if !ok {
		t.Fatal("b çözülemedi")
	}
	if new(big.Int).SetBytes(hit[:]).Cmp(b) >= 0 {
		t.Fatalf("isabet b'den küçük olmalı: isabet %x, b %x", hit, b)
	}
}

// TestAutolykosErgoCalcN Ergo'nun calcN vektörleridir (AutolykosPowSchemeSpec.scala, "calcN test
// vectors"); testteki Ergo takvimini, dolayısıyla resmî vektörün N'sini sabitler.
func TestAutolykosErgoCalcN(t *testing.T) {
	for _, c := range []struct{ height, n uint32 }{
		{0, 67108864},
		{500000, 67108864},
		{600000, 67108864},
		{614399, 67108864},
		{614400, 70464240},
		{665600, 73987410},
		{700000, 73987410},
		{788400, 81571035},
		{1051200, 104107290},
		{4198400, 2143944600},
		{41984000, 2143944600},
		{0xffffffff, 2143944600},
	} {
		if got := ergoAutolykosN(c.height); got != c.n {
			t.Errorf("yükseklik %d: N = %d, beklenen %d", c.height, got, c.n)
		}
	}
	if ergoAutolykosN(0xffffffff) > AutolykosMaxN {
		t.Fatal("Ergo'nun en büyük N'si AutolykosMaxN'yi aşıyor")
	}
}

// TestAutolykosErgoM testteki Ergo M'sini sabitler: düzeni ve bağımsız betiğin hesapladığı özeti.
func TestAutolykosErgoM(t *testing.T) {
	m := ergoAutolykosM()
	if len(m) != AutolykosMSize {
		t.Fatalf("M %d bayt", len(m))
	}
	if got := hex.EncodeToString(m[:16]); got != "00000000000000000000000000000001" {
		t.Fatalf("M'nin ilk 16 baytı %s", got)
	}
	if got := hex.EncodeToString(m[AutolykosMSize-8:]); got != "00000000000003ff" {
		t.Fatalf("M'nin son 8 baytı %s", got)
	}
	digest := blake2b.Sum256(m)
	if got := hex.EncodeToString(digest[:]); got != ergoMBlake2b256 {
		t.Fatalf("M özeti %s, beklenen %s", got, ergoMBlake2b256)
	}
}

// autolykosVectorFile bağımsız betiğin (scripts/autolykos_vektor.py) ürettiği ortak vektör dosyasıdır:
// testdata/autolykos/v2_vectors.json. Betik Go kodunu çağırmaz; isabetleri Ergo'nun Scala kaynağının
// büyük tamsayılı çevirisiyle hesaplar. Dosyanın betiğin üreteceği baytlarla aynı olduğunu CI'da betik
// denetler; buradaki test her isabetin Go kodunun hesapladığıyla aynı olduğunu denetler. M dosyada
// adıyla ve özetiyle geçer; baytlarını Go kendisi üretir.
type autolykosVectorFile struct {
	Generator   string            `json:"generator"`
	MBlake2b256 map[string]string `json:"m_blake2b256"`
	Vectors     []autolykosVector `json:"vectors"`
}

type autolykosVector struct {
	Name  string `json:"name"`
	Msg   string `json:"msg"`
	Nonce string `json:"nonce"`
	H     string `json:"h"`
	N     uint32 `json:"n"`
	M     string `json:"m"`
	Hit   string `json:"hit"`
}

func loadAutolykosVectors(t *testing.T) autolykosVectorFile {
	t.Helper()
	const path = "testdata/autolykos/v2_vectors.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("vektör dosyası okunamadı: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f autolykosVectorFile
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("%s çözülemedi: %v", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("%s: nesneden sonra artık veri var (%v)", path, err)
	}
	return f
}

func TestAutolykosV2VectorFile(t *testing.T) {
	f := loadAutolykosVectors(t)
	if f.Generator != "scripts/autolykos_vektor.py" {
		t.Fatalf("üretici %q", f.Generator)
	}

	// M desenleri: Go'nun ürettiği baytların özeti dosyadakiyle aynı olmalı.
	patterns := make(map[string][]byte)
	for name, want := range f.MBlake2b256 {
		m := autolykosTestM(t, name)
		digest := blake2b.Sum256(m)
		if got := hex.EncodeToString(digest[:]); got != want {
			t.Fatalf("M deseni %q: özet %s, dosyada %s", name, got, want)
		}
		patterns[name] = m
	}
	if len(patterns) != 3 || f.MBlake2b256["ergo"] != ergoMBlake2b256 {
		t.Fatalf("M desenleri beklenen gibi değil: %v", f.MBlake2b256)
	}

	if len(f.Vectors) != autolykosVectorCount {
		t.Fatalf("%d vektör, beklenen %d", len(f.Vectors), autolykosVectorCount)
	}
	first := f.Vectors[0]
	if first.Name != "ergo-614400" || first.Msg != ergoVectorMsg || first.Nonce != ergoVectorNonce ||
		first.H != "00096000" || first.N != ergoVectorN || first.M != "ergo" || first.Hit != ergoVectorHit {
		t.Fatalf("ilk vektör Ergo'nun resmî vektörü değil: %+v", first)
	}

	names := make(map[string]bool)
	used := make(map[string]bool)
	sawMinN, sawMaxN := false, false
	for _, v := range f.Vectors {
		if names[v.Name] {
			t.Fatalf("yinelenen vektör adı %q", v.Name)
		}
		names[v.Name] = true
		m, ok := patterns[v.M]
		if !ok {
			t.Fatalf("%s: bilinmeyen M deseni %q", v.Name, v.M)
		}
		used[v.M] = true
		sawMinN = sawMinN || v.N == 1
		sawMaxN = sawMaxN || v.N == AutolykosMaxN
		hit, err := AutolykosV2Hit(autolykosHex(t, v.Msg), autolykosHex(t, v.Nonce), autolykosHex(t, v.H), v.N, m)
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		if got := hex.EncodeToString(hit[:]); got != v.Hit {
			t.Errorf("%s: isabet %s, beklenen %s", v.Name, got, v.Hit)
		}
	}
	if len(used) != len(patterns) {
		t.Fatalf("kullanılmayan M deseni var: %v", used)
	}
	if !sawMinN || !sawMaxN {
		t.Fatal("N = 1 ya da N = AutolykosMaxN vektörü yok")
	}
}

func TestAutolykosV2RejectsBadInput(t *testing.T) {
	msg := autolykosHex(t, ergoVectorMsg)
	nonce := autolykosHex(t, ergoVectorNonce)
	h := autolykosBE32(ergoVectorHeight)
	m := ergoAutolykosM()
	if _, err := AutolykosV2Hit(msg, nonce, h, ergoVectorN, m); err != nil {
		t.Fatalf("geçerli girdi reddedildi: %v", err)
	}
	longer := func(b []byte) []byte {
		return append(append([]byte{}, b...), 0)
	}
	cases := []struct {
		name          string
		msg, nonce, h []byte
		n             uint32
		m             []byte
	}{
		{"N sıfır", msg, nonce, h, 0, m},
		{"N üst sınırın bir üstünde", msg, nonce, h, AutolykosMaxN + 1, m},
		{"N en büyük uint32", msg, nonce, h, 0xffffffff, m},
		{"msg kısa", msg[:31], nonce, h, ergoVectorN, m},
		{"msg uzun", longer(msg), nonce, h, ergoVectorN, m},
		{"msg boş", nil, nonce, h, ergoVectorN, m},
		{"nonce kısa", msg, nonce[:7], h, ergoVectorN, m},
		{"nonce uzun", msg, longer(nonce), h, ergoVectorN, m},
		{"nonce boş", msg, nil, h, ergoVectorN, m},
		{"h kısa", msg, nonce, h[:3], ergoVectorN, m},
		{"h uzun", msg, nonce, longer(h), ergoVectorN, m},
		{"h boş", msg, nonce, nil, ergoVectorN, m},
		{"M kısa", msg, nonce, h, ergoVectorN, m[:len(m)-1]},
		{"M uzun", msg, nonce, h, ergoVectorN, longer(m)},
		{"M boş", msg, nonce, h, ergoVectorN, nil},
		{"msg ile nonce yer değiştirmiş", nonce, msg, h, ergoVectorN, m},
	}
	// Hata yolu kapalı kalmalıdır: dönen isabet 2^256 - 1'dir ve hiçbir hedefi karşılamaz. Sıfır
	// dönseydi özet <= hedef kuralında (hashMeetsTarget) hatayı yok sayan çağıran her hedefi geçerdi.
	// 0x2100ffff compact kodlamanın çözebildiği en büyük değerdir (2^256 - 2^240); uzlaşmanın kabul
	// ettiği en kolay hedef powLimit'tir.
	worst := bytes.Repeat([]byte{0xff}, 32)
	easiest, ok := compactToBig(0x2100ffff)
	if !ok {
		t.Fatal("en büyük compact değer çözülemedi")
	}
	wantEasiest := new(big.Int).Lsh(big.NewInt(1), 256)
	wantEasiest.Sub(wantEasiest, new(big.Int).Lsh(big.NewInt(1), 240))
	if easiest.Cmp(wantEasiest) != 0 {
		t.Fatalf("en büyük compact değer %x, beklenen 2^256 - 2^240", easiest)
	}
	for _, c := range cases {
		hit, err := AutolykosV2Hit(c.msg, c.nonce, c.h, c.n, c.m)
		if !errors.Is(err, ErrAutolykosInput) {
			t.Errorf("%s: hata %v, beklenen ErrAutolykosInput", c.name, err)
		}
		if !bytes.Equal(hit[:], worst) {
			t.Errorf("%s: hatayla birlikte dönen isabet %x; bütün baytlar 0xff olmalı", c.name, hit)
		}
		if hashMeetsTarget(hit, powLimit) || hashMeetsTarget(hit, easiest) {
			t.Errorf("%s: hata yolundaki isabet bir hedefi karşılıyor", c.name)
		}
	}
}

// TestAutolykosV2EveryInputChangesHit farklı nonce'un (ve diğer her girdinin tek bitinin) farklı
// isabet verdiğini, aynı girdinin aynı isabeti verdiğini ve girdilerin değişmediğini sınar.
func TestAutolykosV2EveryInputChangesHit(t *testing.T) {
	msg := autolykosHex(t, ergoVectorMsg)
	nonce := autolykosHex(t, ergoVectorNonce)
	h := autolykosBE32(ergoVectorHeight)
	m := ergoAutolykosM()
	base, err := AutolykosV2Hit(msg, nonce, h, ergoVectorN, m)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[[32]byte]string{base: "resmî vektör"}
	check := func(name string, msg, nonce, h []byte, n uint32, m []byte) {
		t.Helper()
		hit, err := AutolykosV2Hit(msg, nonce, h, n, m)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if prev, dup := seen[hit]; dup {
			t.Fatalf("%s: isabet %q ile aynı", name, prev)
		}
		seen[hit] = name
	}
	flip := func(b []byte, i int) []byte {
		out := append([]byte{}, b...)
		out[i] ^= 0x01
		return out
	}
	check("nonce + 1", msg, autolykosHex(t, "0000000000003106"), h, ergoVectorN, m)
	check("nonce ilk bayt", msg, flip(nonce, 0), h, ergoVectorN, m)
	check("msg ilk bayt", flip(msg, 0), nonce, h, ergoVectorN, m)
	check("msg son bayt", flip(msg, 31), nonce, h, ergoVectorN, m)
	check("h ilk bayt", msg, nonce, flip(h, 0), ergoVectorN, m)
	check("h son bayt", msg, nonce, flip(h, 3), ergoVectorN, m)
	check("N - 1", msg, nonce, h, ergoVectorN-1, m)
	check("N + 1", msg, nonce, h, ergoVectorN+1, m)
	check("M ilk bayt", msg, nonce, h, ergoVectorN, flip(m, 0))
	check("M orta bayt", msg, nonce, h, ergoVectorN, flip(m, 4096))
	check("M son bayt", msg, nonce, h, ergoVectorN, flip(m, AutolykosMSize-1))

	again, err := AutolykosV2Hit(msg, nonce, h, ergoVectorN, m)
	if err != nil || again != base {
		t.Fatalf("aynı girdi farklı sonuç verdi: %x, %v", again, err)
	}
	if !bytes.Equal(msg, autolykosHex(t, ergoVectorMsg)) || !bytes.Equal(nonce, autolykosHex(t, ergoVectorNonce)) ||
		!bytes.Equal(h, autolykosBE32(ergoVectorHeight)) || !bytes.Equal(m, ergoAutolykosM()) {
		t.Fatal("fonksiyon girdilerini değiştirdi")
	}
}

// TestAutolykosV2Concurrent fonksiyonun paylaşılan durumu olmadığını sınar: aynı msg, h ve M
// dilimleriyle eşzamanlı çağrılar sıralı hesapla aynı sonucu verir (CI'da yarış denetimiyle koşar).
func TestAutolykosV2Concurrent(t *testing.T) {
	msg := autolykosHex(t, ergoVectorMsg)
	h := autolykosBE32(ergoVectorHeight)
	m := ergoAutolykosM()
	const workers, perWorker = 4, 8
	nonceOf := func(k int) []byte {
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, uint64(k))
		return b
	}
	want := make([][32]byte, workers*perWorker)
	for k := range want {
		hit, err := AutolykosV2Hit(msg, nonceOf(k), h, ergoVectorN, m)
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
				hit, err := AutolykosV2Hit(msg, nonceOf(k), h, ergoVectorN, m)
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
			t.Fatalf("nonce %d: eşzamanlı %x, sıralı %x", k, got[k], want[k])
		}
	}
}

// TestAutolykosAdd dört uzuvlu toplayıcıyı math/big ile karşılaştırır: en büyük toplam (32 eleman,
// her biri 2^248 - 1), ilk baytın elemana girmemesi ve rastgele elemanlar.
func TestAutolykosAdd(t *testing.T) {
	var ones [32]byte
	for i := range ones {
		ones[i] = 0xff
	}
	var sum [4]uint64
	for i := 0; i < AutolykosK; i++ {
		autolykosAdd(&sum, &ones)
	}
	total := autolykosSumBytes(&sum)
	// 32 · (2^248 - 1) = 2^253 - 32
	if got, want := hex.EncodeToString(total[:]), "1f"+string(bytes.Repeat([]byte("ff"), 30))+"e0"; got != want {
		t.Fatalf("en büyük toplam %s, beklenen %s", got, want)
	}
	maxSum := new(big.Int).Lsh(big.NewInt(1), 253)
	maxSum.Sub(maxSum, big.NewInt(32))
	if new(big.Int).SetBytes(total[:]).Cmp(maxSum) != 0 {
		t.Fatalf("en büyük toplam 2^253 - 32 değil: %x", total)
	}

	var firstOnly [32]byte
	firstOnly[0] = 0xff
	sum = [4]uint64{}
	autolykosAdd(&sum, &firstOnly)
	if sum != ([4]uint64{}) {
		t.Fatalf("ilk bayt toplama girdi: %v", sum)
	}

	rng := rand.New(rand.NewSource(1))
	for round := 0; round < 200; round++ {
		sum = [4]uint64{}
		want := new(big.Int)
		for i := 0; i < AutolykosK; i++ {
			var el [32]byte
			rng.Read(el[:])
			if round%4 == 1 {
				// taşıma zincirleri: alt uzuvların çoğu 0xff
				for j := 8 + rng.Intn(24); j < 32; j++ {
					el[j] = 0xff
				}
			}
			autolykosAdd(&sum, &el)
			want.Add(want, new(big.Int).SetBytes(el[1:]))
		}
		var wantBytes [32]byte
		want.FillBytes(wantBytes[:])
		if got := autolykosSumBytes(&sum); got != wantBytes {
			t.Fatalf("tur %d: toplam %x, math/big %x", round, got, wantBytes)
		}
	}
}

// BenchmarkAutolykosV2Hit başlık başına doğrulama süresidir: Ergo'nun N ve M sabitleriyle bir isabet
// (33 adet 8200 baytlık ve 3 kısa Blake2b256, tablo yok). Her yinelemede nonce değişir.
func BenchmarkAutolykosV2Hit(b *testing.B) {
	msg := autolykosHex(b, ergoVectorMsg)
	h := autolykosBE32(ergoVectorHeight)
	m := ergoAutolykosM()
	nonce := make([]byte, 8)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		binary.BigEndian.PutUint64(nonce, uint64(i))
		hit, err := AutolykosV2Hit(msg, nonce, h, ergoVectorN, m)
		if err != nil {
			b.Fatal(err)
		}
		autolykosSink = hit
	}
}
