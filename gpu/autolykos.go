package gpu

import (
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"

	"quantum-bitcoin/core"
)

//go:embed autolykos.cl
var autolykosKernelSource string

// AutolykosKernelSHA256 Autolykos çekirdeğinin kaynağının (gpu/autolykos.cl) SHA-256'sıdır; ölçüm
// raporunda commit'in yanında yer alır.
func AutolykosKernelSHA256() string {
	s := sha256.Sum256([]byte(autolykosKernelSource))
	return hex.EncodeToString(s[:])
}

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

// AutolykosBackend Autolykos v2 için kapatılabilen bir tarama arka ucudur. Zincirin iş ispatı bu
// fonksiyondur (core/pow.go), ama arka uç düğümün kazımına henüz bağlı değildir: core.MineBackend'e
// bağlanması geçişin sonraki adımıdır (docs/MAINNET-ONCESI.md madde 7). O zamana kadar düğüm GPU ile
// kazmaz.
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
