package gpu

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
)

// Kazıcı yüzünün (miner.go) sınamaları OpenCL'siz koşar: AutolykosBackend'in sahtesi isabeti işlemcide
// uzlaşmanın fonksiyonuyla (core.AutolykosV2Hit) kurulu tablonun kimliğinden hesaplar. Gerçek çekirdekle
// aynı sınamalar miner_opencl_test.go'dadır.

// foundHit arka ucun "buldum" dediği nonce'tur.
type foundHit struct {
	msg   [core.AutolykosMsgSize]byte
	nonce uint64
	hit   [32]byte
}

// fakeAutolykos AutolykosBackend'in işlemcideki sahtesidir. lie ise hedefi KARŞILAMAYAN ilk nonce'u
// "buldum" diye döndürür (doğrulanmamış isabet); setErr kurulursa SetTable onu döndürür ve kurulu
// tabloyu bırakır (gerçek arka uçtaki aygıt hatası gibi).
type fakeAutolykos struct {
	table   AutolykosTable
	builds  []AutolykosTable
	setErr  error
	lie     bool
	scans   int
	found   []foundHit
	closed  bool
	setCall int
}

func (f *fakeAutolykos) SetTable(t AutolykosTable) error {
	f.setCall++
	if f.setErr != nil {
		f.table = AutolykosTable{}
		return f.setErr
	}
	if f.table.N == t.N && f.table.H == t.H && bytes.Equal(f.table.M, t.M) {
		return nil
	}
	t.M = bytes.Clone(t.M)
	f.table = t
	f.builds = append(f.builds, t)
	return nil
}

func (f *fakeAutolykos) Scan(msg [core.AutolykosMsgSize]byte, target [32]byte, start, count uint64) (uint64, [32]byte, bool, error) {
	f.scans++
	if f.table.N == 0 {
		return 0, [32]byte{}, false, ErrNoAutolykosTable
	}
	for i := uint64(0); i < count; i++ {
		n := start + i
		var nb [core.AutolykosNonceSize]byte
		binary.BigEndian.PutUint64(nb[:], n)
		hit, err := core.AutolykosV2Hit(msg[:], nb[:], f.table.H[:], f.table.N, f.table.M)
		if err != nil {
			return 0, [32]byte{}, false, err
		}
		if meets := bytes.Compare(hit[:], target[:]) <= 0; meets != f.lie {
			f.found = append(f.found, foundHit{msg, n, hit})
			return n, hit, true, nil
		}
	}
	return 0, [32]byte{}, false, nil
}

func (f *fakeAutolykos) RoundSize() uint64 { return 64 }

func (f *fakeAutolykos) Name() string { return "sahte Autolykos" }

func (f *fakeAutolykos) Close() error {
	f.closed = true
	return nil
}

// headerAt yükseklik alanı height olan, öteki baytları dolu bir başlıktır. Alanın yeri core/header.go'daki
// düzendir (bayt 12–20, büyük-endian); yanlışsa core.PowJob'un tohumu beklenenle tutmaz ve sınama düşer.
func headerAt(height uint64) [core.HeaderSize]byte {
	var hdr [core.HeaderSize]byte
	for i := range hdr {
		hdr[i] = byte(5*i + 1)
	}
	binary.BigEndian.PutUint64(hdr[12:20], height)
	return hdr
}

// epochSeed height yüksekliğinin tablo tohumudur (uzlaşmanın hesabıyla).
func epochSeed(t *testing.T, p *core.Params, height int64) [core.AutolykosHeightSize]byte {
	t.Helper()
	s, err := p.PowSeed(height)
	if err != nil {
		t.Fatal(err)
	}
	var h [core.AutolykosHeightSize]byte
	copy(h[:], s)
	return h
}

// checkBuilds kurulan tabloların sırasıyla verilen yüksekliklerin dönemlerinde, ağın tablo boyunda ve
// zincirin M'siyle kurulduğunu denetler.
func checkBuilds(t *testing.T, p *core.Params, builds []AutolykosTable, heights ...int64) {
	t.Helper()
	if len(builds) != len(heights) {
		t.Fatalf("%d tablo kuruldu, beklenen %d (%v)", len(builds), len(heights), heights)
	}
	for i, b := range builds {
		if want := epochSeed(t, p, heights[i]); b.H != want || b.N != p.PowTableSize || !bytes.Equal(b.M, core.PowM()) {
			t.Fatalf("tablo %d: N %d, tohum %x; beklenen N %d, tohum %x (yükseklik %d), zincirin M'si %v", i, b.N, b.H,
				p.PowTableSize, want, heights[i], bytes.Equal(b.M, core.PowM()))
		}
	}
}

// newMinerChain geçici dizinde bir regtest zinciri açar.
func newMinerChain(t *testing.T) *core.Blockchain {
	t.Helper()
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	return bc
}

// minerAddress kazım ödülünün biçimce geçerli adresidir.
var minerAddress = crypto.AccountIDFromPublicKey([]byte("gpu kazıcı sınaması"))

// meetsBits isabetin bloğun bits alanındaki hedefi karşıladığını söyler.
func meetsBits(t *testing.T, hit [32]byte, bits uint32) bool {
	t.Helper()
	target, err := core.TargetFromBits(bits)
	if err != nil {
		t.Fatal(err)
	}
	return new(big.Int).SetBytes(hit[:]).Cmp(target) <= 0
}

// Tablo dönem sınırında yeniden kurulur, dönem içinde kurulmaz: regtest dönemi 4 bloktur. Dönem sınırını
// geçen reorg'da (uç 8'den 7'ye iner, sonra yeniden 8'e çıkar) tablo iki yönde yeniden kurulur. Kurma
// başarısız olursa tarama yapılmaz ve sonraki tarama kurmayı yeniden dener. Yükseklik alanı tohum
// alanının dışındaysa ne tablo kurulur ne tarama yapılır.
func TestMinerRebuildsTableAtEpochBoundary(t *testing.T) {
	p := core.RegtestParams
	f := &fakeAutolykos{}
	mb, err := NewMiner(p, f, 3)
	if err != nil {
		t.Fatal(err)
	}
	checkBuilds(t, p, f.builds, 3)
	var tgt [32]byte // sıfır hedef: tarama tam çalışır, bulgu yok
	heights := []int64{3, 3, 4, 7, 8, 11, 7, 8, 3}
	for _, h := range heights {
		if _, found, err := mb.Scan(headerAt(uint64(h)), tgt, 0, 4); err != nil || found {
			t.Fatalf("yükseklik %d: %v %v", h, found, err)
		}
	}
	checkBuilds(t, p, f.builds, 3, 4, 8, 7, 8, 3)
	if f.scans != len(heights) {
		t.Fatalf("tarama %d, beklenen %d", f.scans, len(heights))
	}

	// Kurma hatası: tarama yapılmaz, hata döner; hata kalkınca aynı dönemin tablosu yeniden kurulur.
	boom := errors.New("aygıt belleği yetmedi")
	f.setErr = boom
	scans := f.scans
	if _, _, err := mb.Scan(headerAt(12), tgt, 0, 4); !errors.Is(err, boom) || f.scans != scans {
		t.Fatalf("kurma hatası: %v (tarama %d → %d)", err, scans, f.scans)
	}
	f.setErr = nil
	if _, _, err := mb.Scan(headerAt(12), tgt, 0, 4); err != nil || f.scans != scans+1 {
		t.Fatalf("kurma hatasından sonra: %v (tarama %d → %d)", err, scans, f.scans)
	}
	checkBuilds(t, p, f.builds, 3, 4, 8, 7, 8, 3, 12)

	// Tohum alanının dışındaki yükseklik (negatif): girdi hatası, kurma ve tarama yok.
	calls, scans := f.setCall, f.scans
	if _, _, err := mb.Scan(headerAt(1<<63), tgt, 0, 4); !errors.Is(err, core.ErrPowHeight) || f.setCall != calls || f.scans != scans {
		t.Fatalf("geçersiz yükseklik: %v (kurma %d → %d, tarama %d → %d)", err, calls, f.setCall, scans, f.scans)
	}
	if mb.RoundSize() != 64 || mb.Name() != "sahte Autolykos" {
		t.Fatalf("tur %d, ad %q", mb.RoundSize(), mb.Name())
	}
	if err := mb.Close(); err != nil || !f.closed {
		t.Fatalf("kapatma: %v %v", err, f.closed)
	}
}

// Kazıcı yüzüyle kazılan bloklar geçerlidir ve arka ucun bulduğu isabet uzlaşmanın isabetiyle
// (Block.PowHit, doğrulanmış yükseklikte) aynıdır: msg ve tohum başlıktan doğru türetilir. Dokuz blok üç
// dönemi geçer; tablo her dönemde bir kez kurulur ve arka uç hiç devre dışı kalmaz.
func TestMinerHitMatchesConsensus(t *testing.T) {
	p := core.RegtestParams
	bc := newMinerChain(t)
	f := &fakeAutolykos{}
	mb, err := NewMiner(p, f, 1)
	if err != nil {
		t.Fatal(err)
	}
	bc.SetMineBackend(mb)
	for h := int64(1); h <= 9; h++ {
		b, err := bc.AddBlock(nil, minerAddress)
		if err != nil {
			t.Fatalf("yükseklik %d: %v", h, err)
		}
		if b.Index != h || len(f.found) == 0 {
			t.Fatalf("blok %d, bulgu %d", b.Index, len(f.found))
		}
		last := f.found[len(f.found)-1]
		hit, err := b.PowHit(p, b.Index)
		if err != nil {
			t.Fatal(err)
		}
		if last.nonce != b.Nonce || last.hit != hit || !meetsBits(t, hit, b.Bits) {
			t.Fatalf("yükseklik %d: arka uç nonce %d isabet %x, blok nonce %d isabet %x", h, last.nonce, last.hit, b.Nonce, hit)
		}
	}
	if !bc.MineBackendActive() {
		t.Fatal("arka uç devre dışı kaldı")
	}
	checkBuilds(t, p, f.builds, 1, 4, 8)
}

// minerVector bağımsız betiğin (scripts/pow_vektor.py) ürettiği dosyadaki bir vektörün bu sınamada okunan
// alanlarıdır (core/testdata/autolykos/pow_vectors.json). Dosyanın bütün alanlarını Go koduna karşı
// core/pow_test.go (TestPowVectorFile) sınar.
type minerVector struct {
	Name    string `json:"name"`
	Network string `json:"network"`
	Height  int64  `json:"height"`
	Nonce   string `json:"nonce"`
	Header  string `json:"header"`
	Seed    string `json:"seed"`
	Hit     string `json:"hit"`
}

// decodeHex s'yi dst'nin tamamına çözer; uzunluk tutmuyorsa ya da s hex değilse false döner.
func decodeHex(dst []byte, s string) bool {
	if len(s) != 2*len(dst) {
		return false
	}
	_, err := hex.Decode(dst, []byte(s))
	return err == nil
}

// Kazıcı yüzü üç ağın parametreleriyle de bağımsız betiğin vektörlerini verir: lansman aracı onu mainnet
// parametreleriyle açar (genesismine.go openMainnetGPU), lansman ölçümü testnet'le yapılır; öteki sınamalar
// yalnızca regtest'i kullanır. Her vektörde kurulan tablo ağın tablo boyunda, vektörün tohumunda ve zincirin
// M'siyledir; hedef vektörün isabeti olunca tam o nonce o isabetle bulunur, hedef bir eksiği olunca
// bulunmaz. Sahte arka uç isabeti işlemcide tablosuz hesaplar: 2^26 elemanlık tablo burada kurulmaz.
func TestMinerMatchesIndependentVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "core", "testdata", "autolykos", "pow_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Vectors []minerVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	networks := map[string]*core.Params{"mainnet": core.MainnetParams, "testnet": core.TestnetParams, "regtest": core.RegtestParams}
	seen := map[string]int{}
	for _, v := range file.Vectors {
		p := networks[v.Network]
		if p == nil {
			t.Fatalf("%s: bilinmeyen ağ %q", v.Name, v.Network)
		}
		var hdr [core.HeaderSize]byte
		var seed [core.AutolykosHeightSize]byte
		var hit [32]byte
		if !decodeHex(hdr[:], v.Header) || !decodeHex(seed[:], v.Seed) || !decodeHex(hit[:], v.Hit) {
			t.Fatalf("%s: başlık, tohum ya da isabet çözülemedi", v.Name)
		}
		nonce, err := strconv.ParseUint(v.Nonce, 16, 64)
		if err != nil {
			t.Fatalf("%s: nonce %q: %v", v.Name, v.Nonce, err)
		}
		f := &fakeAutolykos{}
		mb, err := NewMiner(p, f, v.Height)
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		// Tarama nonce'u başlıktan okumaz: aralığı çağıran verir, msg başlığın nonce dışındaki baytlarından
		// türetilir (core.PowJob).
		got, found, err := mb.Scan(hdr, hit, nonce, 1)
		if err != nil || !found || got != nonce || len(f.found) != 1 || f.found[0].hit != hit {
			t.Fatalf("%s: hedef = isabet: nonce %d (beklenen %d), bulundu %v, hata %v, arka ucun bulgusu %d adet", v.Name, got,
				nonce, found, err, len(f.found))
		}
		below := new(big.Int).Sub(new(big.Int).SetBytes(hit[:]), big.NewInt(1))
		if below.Sign() < 0 {
			t.Fatalf("%s: isabet sıfır", v.Name)
		}
		var tgt [32]byte
		below.FillBytes(tgt[:])
		if _, found, err := mb.Scan(hdr, tgt, nonce, 1); err != nil || found {
			t.Fatalf("%s: hedef = isabet - 1: bulundu %v, hata %v", v.Name, found, err)
		}
		if len(f.builds) != 1 || f.builds[0].N != p.PowTableSize || f.builds[0].H != seed || !bytes.Equal(f.builds[0].M, core.PowM()) {
			t.Fatalf("%s: %d tablo kuruldu; beklenen tek tablo, N %d, tohum %x, zincirin M'si", v.Name, len(f.builds),
				p.PowTableSize, seed)
		}
		seen[v.Network]++
	}
	for name := range networks {
		if seen[name] == 0 {
			t.Errorf("%s için vektör yok", name)
		}
	}
}

// Lansman yolu: mainnet parametreleriyle 0 yüksekliğinde açılan kazıcı tek bir tablo kurar; genesis, 1. ve
// 2. blok ve ilk dönemin son bloğu o tabloyla taranır. Tablo ancak ikinci dönemin ilk bloğunda yeniden
// kurulur. Mainnet'in genesis'i tanımlı değilken de kazıcı açılır (genesis bu kazıcıyla kazılır).
func TestMinerMainnetLaunchTable(t *testing.T) {
	p := core.MainnetParams
	f := &fakeAutolykos{}
	mb, err := NewMiner(p, f, 0)
	if err != nil {
		t.Fatal(err)
	}
	var tgt [32]byte // sıfır hedef: tarama tam çalışır, bulgu yok
	last := uint64(p.PowEpochBlocks - 1)
	for _, h := range []uint64{0, 1, 2, last} {
		if _, found, err := mb.Scan(headerAt(h), tgt, 0, 2); err != nil || found {
			t.Fatalf("yükseklik %d: %v %v", h, found, err)
		}
	}
	checkBuilds(t, p, f.builds, 0)
	if b := f.builds[0]; b.H != [core.AutolykosHeightSize]byte{} {
		t.Fatalf("lansman tablosunun tohumu %x, beklenen sıfır (N %d)", b.H, b.N)
	}
	if _, found, err := mb.Scan(headerAt(last+1), tgt, 0, 2); err != nil || found {
		t.Fatalf("yükseklik %d: %v %v", last+1, found, err)
	}
	checkBuilds(t, p, f.builds, 0, p.PowEpochBlocks)
	if f.builds[1].H != [core.AutolykosHeightSize]byte{0, 0, 0, 1} || f.scans != 5 {
		t.Fatalf("ikinci dönemin tohumu %x, tarama %d", f.builds[1].H, f.scans)
	}
}

// Doğrulanmamış isabet (hedefi karşılamayan nonce) ve tablo kurma hatası kazımda arka ucu kalıcı olarak
// devre dışı bırakır; blok o turda işlemciyle kazılır ve geçerlidir.
func TestMinerFailureFallsBackToCPU(t *testing.T) {
	p := core.RegtestParams
	t.Run("doğrulanmamış isabet", func(t *testing.T) {
		bc := newMinerChain(t)
		f := &fakeAutolykos{lie: true}
		mb, err := NewMiner(p, f, 1)
		if err != nil {
			t.Fatal(err)
		}
		bc.SetMineBackend(mb)
		b, err := bc.AddBlock(nil, minerAddress)
		if err != nil {
			t.Fatal(err)
		}
		hit, err := b.PowHit(p, b.Index)
		if err != nil {
			t.Fatal(err)
		}
		if f.scans != 1 || len(f.found) != 1 || bc.MineBackendActive() {
			t.Fatalf("tarama %d, bulgu %d, etkin %v", f.scans, len(f.found), bc.MineBackendActive())
		}
		if lied := f.found[0]; meetsBits(t, lied.hit, b.Bits) || b.Nonce == lied.nonce || !meetsBits(t, hit, b.Bits) {
			t.Fatalf("sahte nonce %d (isabet %x), blok nonce %d (isabet %x)", lied.nonce, lied.hit, b.Nonce, hit)
		}
		// Sonraki blok doğrudan işlemciyle kazılır.
		if _, err := bc.AddBlock(nil, minerAddress); err != nil || f.scans != 1 {
			t.Fatalf("ikinci blok: %v (tarama %d)", err, f.scans)
		}
	})
	t.Run("dönem sınırında tablo kurulamadı", func(t *testing.T) {
		bc := newMinerChain(t)
		f := &fakeAutolykos{}
		mb, err := NewMiner(p, f, 1)
		if err != nil {
			t.Fatal(err)
		}
		bc.SetMineBackend(mb)
		for h := 1; h <= 3; h++ {
			if _, err := bc.AddBlock(nil, minerAddress); err != nil {
				t.Fatal(err)
			}
		}
		f.setErr = errors.New("aygıt belleği yetmedi")
		scans := f.scans
		b, err := bc.AddBlock(nil, minerAddress)
		if err != nil {
			t.Fatal(err)
		}
		hit, err := b.PowHit(p, b.Index)
		if err != nil {
			t.Fatal(err)
		}
		if b.Index != 4 || f.scans != scans || bc.MineBackendActive() || !meetsBits(t, hit, b.Bits) {
			t.Fatalf("blok %d, tarama %d → %d, etkin %v", b.Index, scans, f.scans, bc.MineBackendActive())
		}
	})
}

// Geçersiz ağ ya da arka uç aygıt açılmadan reddedilir; ilk tablonun kurma hatası NewMiner'dan döner.
func TestNewMinerRejects(t *testing.T) {
	f := &fakeAutolykos{}
	for _, c := range []struct {
		name   string
		p      *core.Params
		be     AutolykosBackend
		height int64
	}{
		{"ağ yok", nil, f, 0},
		{"arka uç yok", core.RegtestParams, nil, 0},
		{"tablo boyu sıfır", &core.Params{Name: "bozuk", PowEpochBlocks: 4}, f, 0},
		{"dönem tanımsız", &core.Params{Name: "bozuk", PowTableSize: 1024}, f, 0},
		{"negatif yükseklik", core.RegtestParams, f, -1},
	} {
		if m, err := NewMiner(c.p, c.be, c.height); m != nil || !errors.Is(err, errMinerParams) {
			t.Fatalf("%s: %v %v", c.name, m, err)
		}
		if c.be == nil {
			continue
		}
		if m, err := Open(c.p, 0, 0, c.height); m != nil || !errors.Is(err, errMinerParams) {
			t.Fatalf("Open, %s: %v %v", c.name, m, err)
		}
	}
	if f.setCall != 0 {
		t.Fatalf("geçersiz girdide tablo kurulmaya çalışıldı (%d)", f.setCall)
	}
	boom := errors.New("aygıt belleği yetmedi")
	f.setErr = boom
	if m, err := NewMiner(core.RegtestParams, f, 0); m != nil || !errors.Is(err, boom) || f.closed {
		t.Fatalf("kurma hatası: %v %v (kapatıldı %v)", m, err, f.closed)
	}
}
