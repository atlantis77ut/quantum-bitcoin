// Package ergo Ergo ağının Autolykos v2 sabitleridir: M ve tablo boyu (N) takvimi.
//
// Bu depoda yalnızca ölçüm ve çapraz doğrulama içindir: GPU çekirdeği Ergo'nun vektörüne ve aynı
// aygıtta Ergo kazıcılarına karşı bu sabitlerle sınanır. Zincirin kendi M'si, tablo tohumu ve N
// takvimi bunlar değildir ve uzlaşma kodu bu paketi çağırmaz (docs/MAINNET-ONCESI.md madde 7).
package ergo

import "encoding/binary"

// MSize M'nin bayt uzunluğudur.
const MSize = 8192

// Ergo'nun N takvimi (ergoplatform/ergo, AutolykosPowScheme.calcN, başlık sürümü 2).
const (
	nBase          = 1 << 26
	increaseStart  = 600 * 1024
	increasePeriod = 50 * 1024
	increaseMax    = 4198400
)

// M Ergo'nun M sabitidir: 0..1023 sayılarının 8 baytlık büyük-endian kodlamalarının birleşimi.
// Her çağrı yeni bir dilim döndürür.
func M() []byte {
	m := make([]byte, MSize)
	for i := 0; i < MSize/8; i++ {
		binary.BigEndian.PutUint64(m[8*i:], uint64(i))
	}
	return m
}

// N Ergo'nun height yüksekliğindeki tablo boyudur: 614.400'e kadar 2^26, sonra her 51.200 blokta bir
// "100'e böl, 105 ile çarp" adımı (tamsayı bölmesi), 4.198.400'den sonra sabit (2.143.944.600).
func N(height uint32) uint32 {
	h := min(height, increaseMax)
	if h < increaseStart {
		return nBase
	}
	n := uint32(nBase)
	for i := uint32(0); i <= (h-increaseStart)/increasePeriod; i++ {
		n = n / 100 * 105
	}
	return n
}
