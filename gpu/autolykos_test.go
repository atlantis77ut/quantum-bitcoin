package gpu

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"quantum-bitcoin/core"
	"quantum-bitcoin/ergo"
)

// Tablo planı: parça 2^shift elemandır, tek ayırma sınırı aşılmaz, son parça kısa olabilir ve en çok
// sekiz parça vardır. 1023 MiB, 4 GB'lık bir kartın (GTX 1050 Ti) bildirdiği sınırdır: Ergo'nun taban
// tablosu (2^26 eleman, 2 GiB) dört, 614.400 yüksekliğindeki tablosu beş parçaya bölünür.
func TestAutolykosPlan(t *testing.T) {
	const gtx1050 = 1023 << 20
	cases := []struct {
		name     string
		n        uint32
		maxAlloc uint64
		shift    uint32
		counts   []uint64
	}{
		{"tek parça", 65536, 1 << 30, 25, []uint64{65536}},
		{"tek eleman", 1, 32, 0, []uint64{1}},
		{"dört tam parça", 1 << 26, gtx1050, 24, []uint64{1 << 24, 1 << 24, 1 << 24, 1 << 24}},
		{"kısa son parça", 70464240, gtx1050, 24, []uint64{1 << 24, 1 << 24, 1 << 24, 1 << 24, 3355376}},
		{"küçük sınır", 5000, 32 << 10, 10, []uint64{1024, 1024, 1024, 1024, 904}},
		{"tam sekiz parça", 8192, 32 << 10, 10, []uint64{1024, 1024, 1024, 1024, 1024, 1024, 1024, 1024}},
		{"shift üst sınırı", core.AutolykosMaxN, 1 << 63, 31, []uint64{core.AutolykosMaxN}},
	}
	for _, c := range cases {
		shift, counts, err := autolykosPlan(c.n, c.maxAlloc)
		if err != nil || shift != c.shift || !slices.Equal(counts, c.counts) {
			t.Errorf("%s: shift %d, parçalar %v, err %v; beklenen %d, %v", c.name, shift, counts, err, c.shift, c.counts)
		}
		var total uint64
		for _, count := range counts {
			if count == 0 || count > 1<<shift || count*autolykosElemBytes > c.maxAlloc {
				t.Errorf("%s: parça %d eleman, sınır dışı", c.name, count)
			}
			total += count
		}
		if total != uint64(c.n) {
			t.Errorf("%s: parçaların toplamı %d, N %d", c.name, total, c.n)
		}
	}

	bad := []struct {
		name     string
		n        uint32
		maxAlloc uint64
	}{
		{"N sıfır", 0, 1 << 30},
		{"N çok büyük", core.AutolykosMaxN + 1, 1 << 40},
		{"sınır bir elemandan küçük", 16, 31},
		{"dokuz parça", 8193, 32 << 10},
		{"Ergo tavanı 4 GB'lık kartta", 2143944600, gtx1050},
	}
	for _, c := range bad {
		if _, counts, err := autolykosPlan(c.n, c.maxAlloc); !errors.Is(err, ErrAutolykosTable) || counts != nil {
			t.Errorf("%s: parçalar %v, err %v; beklenen ErrAutolykosTable", c.name, counts, err)
		}
	}
}

// Tablonun bayt boyu eleman başına 32 bayttır: mainnet ve testnet tablosu 2 GiB, regtest tablosu 32 KiB.
// En büyük tablo boyu 64 bitte taşmaz.
func TestTableBytes(t *testing.T) {
	for _, c := range []struct {
		n    uint32
		want uint64
	}{
		{0, 0},
		{1, 32},
		{core.RegtestParams.PowTableSize, 32 << 10},
		{core.TestnetParams.PowTableSize, 2 << 30},
		{core.MainnetParams.PowTableSize, 2 << 30},
		{core.AutolykosMaxN, 32 * (1<<31 - 1)},
	} {
		if got := TableBytes(c.n); got != c.want {
			t.Errorf("N %d: %d bayt, beklenen %d", c.n, got, c.want)
		}
	}
}

// job arabelleği: msg küçük-endian, hedef büyük-endian sözcüklerdir (gpu/autolykos.cl).
func TestAutolykosJob(t *testing.T) {
	var msg [core.AutolykosMsgSize]byte
	var target [32]byte
	for i := range msg {
		msg[i] = byte(i)
		target[i] = byte(0x80 + i)
	}
	want := [8]uint64{
		0x0706050403020100, 0x0f0e0d0c0b0a0908, 0x1716151413121110, 0x1f1e1d1c1b1a1918,
		0x8081828384858687, 0x88898a8b8c8d8e8f, 0x9091929394959697, 0x98999a9b9c9d9e9f,
	}
	if got := autolykosJob(msg, target); got != want {
		t.Fatalf("job %x, beklenen %x", got, want)
	}
}

// M'nin sözcükleri küçük-endian okunur: Ergo'nun M'sinde k'inci sözcük k'nin bayt sırası çevrilmiş
// hâlidir. Yanlış uzunluk reddedilir.
func TestAutolykosMWords(t *testing.T) {
	words, err := autolykosMWords(ergo.M())
	if err != nil {
		t.Fatal(err)
	}
	if words[0] != 0 || words[1] != 0x0100000000000000 || words[1023] != 0xff03000000000000 {
		t.Fatalf("sözcükler %x %x %x", words[0], words[1], words[1023])
	}
	for _, size := range []int{0, core.AutolykosMSize - 1, core.AutolykosMSize + 1} {
		if _, err := autolykosMWords(make([]byte, size)); !errors.Is(err, ErrAutolykosTable) {
			t.Fatalf("%d baytlık M: %v", size, err)
		}
	}
}

func TestAutolykosHitBytes(t *testing.T) {
	hit := autolykosHitBytes([8]uint32{0x00010203, 0x04050607, 0x08090a0b, 0x0c0d0e0f, 0x10111213, 0x14151617, 0x18191a1b, 0x1c1d1e1f})
	for i, b := range hit {
		if b != byte(i) {
			t.Fatalf("isabet %x", hit)
		}
	}
}

// Ölçüm raporundaki ve lansman kaydındaki çekirdek özeti gömülü Autolykos çekirdeğininkidir.
func TestAutolykosKernelSHA256(t *testing.T) {
	want := sha256.Sum256([]byte(autolykosKernelSource))
	if sum := KernelSHA256(); sum != hex.EncodeToString(want[:]) || !strings.Contains(autolykosKernelSource, "__kernel") {
		t.Fatalf("çekirdek özeti %q", sum)
	}
}
