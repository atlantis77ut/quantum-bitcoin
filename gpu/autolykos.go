package gpu

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"

	"quantum-bitcoin/core"
)

// autolykosKernelSource çekirdeğin kaynağıdır; özeti KernelSHA256'dır.
//
//go:embed autolykos.cl
var autolykosKernelSource string

// Tablonun aygıttaki düzeni (gpu/autolykos.cl ile aynı olmalıdır). Eleman 32 bayttır: Blake2b256
// çıktısının tamamı; ilk bayt saklanır ama elemana girmez. Tablo en çok autolykosMaxChunks parçaya
// bölünür ve parça 2^shift elemandır (shift <= autolykosMaxShift). autolykosBuildSlice tabloyu kuran
// tek çekirdek başlatmasının eleman sayısıdır: başlatma kısa kalsın (masaüstünde sürücü zaman aşımı).
const (
	autolykosElemBytes  = 32
	autolykosMaxChunks  = 8
	autolykosMaxShift   = 31
	autolykosBuildSlice = 1 << 16
	autolykosOutWords   = 11
)

// TableBytes n elemanlık tablonun aygıt belleğinde kapladığı bayt sayısıdır (mainnet'in 2^26 elemanı 2 GiB).
// Araçların günlüğü ve hata metni içindir; tablonun aygıta sığıp sığmadığına SetTable karar verir.
func TableBytes(n uint32) uint64 { return uint64(n) * autolykosElemBytes }

// ErrAutolykosTable tablonun kimliği geçersiz ya da tablo aygıta sığmıyor.
var ErrAutolykosTable = errors.New("geçersiz Autolykos tablosu")

// ErrNoAutolykosTable tarama tablo kurulmadan istendi.
var ErrNoAutolykosTable = errors.New("Autolykos tablosu kurulmadı")

// AutolykosTable aygıtta kurulacak tablonun kimliğidir: N eleman sayısı, H dört baytlık tohum (Ergo'da
// yüksekliğin büyük-endian kodlaması), M her eleman özetine katılan 8192 bayttır. Zincirin N takvimi,
// M'si ve tohumu burada sabitlenmez; çağıran verir (docs/MAINNET-ONCESI.md madde 7).
type AutolykosTable struct {
	N uint32
	H [core.AutolykosHeightSize]byte
	M []byte
}

// AutolykosBackend Autolykos v2 için kapatılabilen bir tarama arka ucudur (zincirin iş ispatı,
// core/pow.go). Düğüme doğrudan bağlanmaz: Open onu core.MineBackend'i uygulayan yüze (miner.go) sarar;
// o yüz msg'yi ve tablo tohumunu başlıktan türetir ve tabloyu SetTable ile kurar.
type AutolykosBackend interface {
	// SetTable tabloyu kurar; kurulu tabloyla aynı kimlik verilirse bir şey yapmaz. Kimlik geçersizse
	// ya da tablo aygıta sığmıyorsa hata döner ve kurulu tablo yerinde kalır. Kurma aygıtta
	// başarısız olursa tablo kalmaz. M kopyalanır: çağıran dilimi sonradan değiştirebilir.
	SetTable(t AutolykosTable) error
	// Scan msg'yi [start, start+count) nonce'larıyla (taşma sarar) dener; isabeti hedefi
	// (büyük-endian, isabet <= hedef) karşılayan bir nonce bulursa onu ve isabetini döndürür. Bulunan
	// nonce konakta core.AutolykosV2Hit ile yeniden doğrulanır; tutmazsa hata döner.
	Scan(msg [core.AutolykosMsgSize]byte, target [32]byte, start, count uint64) (nonce uint64, hit [32]byte, found bool, err error)
	// RoundSize bir Scan çağrısındaki nonce sayısıdır.
	RoundSize() uint64
	// Name loglar içindir.
	Name() string
	Close() error
}

// autolykosPlan n elemanlık tabloyu parçalara böler: parça 2^shift elemandır ve tek ayırma
// (32 · 2^shift bayt) maxAlloc'u aşmaz; son parça kısa olabilir. Tablo autolykosMaxChunks parçaya
// sığmıyorsa ErrAutolykosTable döner.
func autolykosPlan(n uint32, maxAlloc uint64) (shift uint32, counts []uint64, err error) {
	if n == 0 || n > core.AutolykosMaxN {
		return 0, nil, fmt.Errorf("%w: N %d, 1 ile %d arasında olmalı", ErrAutolykosTable, n, core.AutolykosMaxN)
	}
	limit := maxAlloc / autolykosElemBytes
	if limit == 0 {
		return 0, nil, fmt.Errorf("%w: aygıtın tek ayırma sınırı %d bayt", ErrAutolykosTable, maxAlloc)
	}
	shift = uint32(bits.Len64(limit) - 1)
	if shift > autolykosMaxShift {
		shift = autolykosMaxShift
	}
	per := uint64(1) << shift
	if chunks := (uint64(n) + per - 1) / per; chunks > autolykosMaxChunks {
		return 0, nil, fmt.Errorf("%w: N %d, 2^%d elemanlık en çok %d parçaya sığmıyor (tek ayırma sınırı %d bayt)",
			ErrAutolykosTable, n, shift, autolykosMaxChunks, maxAlloc)
	}
	for left := uint64(n); left > 0; {
		c := min(left, per)
		counts = append(counts, c)
		left -= c
	}
	return shift, counts, nil
}

// autolykosJob çekirdeğin job arabelleğidir: msg'nin dört küçük-endian sözcüğü, ardından hedefin dört
// büyük-endian sözcüğü (en anlamlısı önce).
func autolykosJob(msg [core.AutolykosMsgSize]byte, target [32]byte) [8]uint64 {
	var job [8]uint64
	for i := 0; i < 4; i++ {
		job[i] = binary.LittleEndian.Uint64(msg[8*i:])
		job[4+i] = binary.BigEndian.Uint64(target[8*i:])
	}
	return job
}

// autolykosMWords M'nin 1024 küçük-endian sözcüğüdür (çekirdeğin mw arabelleği).
func autolykosMWords(m []byte) ([core.AutolykosMSize / 8]uint64, error) {
	var words [core.AutolykosMSize / 8]uint64
	if len(m) != core.AutolykosMSize {
		return words, fmt.Errorf("%w: M %d bayt, %d olmalı", ErrAutolykosTable, len(m), core.AutolykosMSize)
	}
	for i := range words {
		words[i] = binary.LittleEndian.Uint64(m[8*i:])
	}
	return words, nil
}

// autolykosHitBytes çekirdeğin out arabelleğindeki isabeti (sekiz büyük-endian 32 bitlik sözcük) 32
// bayta çevirir.
func autolykosHitBytes(words [8]uint32) [32]byte {
	var hit [32]byte
	for i, w := range words {
		binary.BigEndian.PutUint32(hit[4*i:], w)
	}
	return hit
}
