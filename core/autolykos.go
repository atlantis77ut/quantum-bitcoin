package core

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"

	"golang.org/x/crypto/blake2b"
)

// Autolykos v2 boyutları. Fonksiyon Ergo'nun Autolykos v2'sidir (normatif kaynak: ergoplatform/ergo,
// AutolykosPowScheme.scala) ve bu boyutlar oradakilerdir. AutolykosK bir çözümde toplanan tablo
// elemanı sayısıdır (k). AutolykosMsgSize, AutolykosNonceSize ve AutolykosHeightSize msg, nonce ve h
// girdilerinin, AutolykosMSize her eleman özetine katılan M'nin bayt uzunluğudur. AutolykosMaxN kabul
// edilen en büyük tablo boyudur: Ergo N'yi işaretli 32 bit tutar, ötesi normatif kaynakta tanımsızdır.
//
// Zincire özgü olan N (tablo boyu) takvimi, M'nin içeriği ve tablo tohumu burada sabitlenmez; çağıran
// parametre olarak verir (docs/MAINNET-ONCESI.md madde 7).
const (
	AutolykosK          = 32
	AutolykosMsgSize    = 32
	AutolykosNonceSize  = 8
	AutolykosHeightSize = 4
	AutolykosMSize      = 8192
	AutolykosMaxN       = 1<<31 - 1
)

// autolykosElemInputSize tablo elemanının ön görüntüsünün uzunluğudur: indeks (4) ‖ h ‖ M.
const autolykosElemInputSize = 4 + AutolykosHeightSize + AutolykosMSize

// autolykosSeedSize indeks tohumunun ön görüntüsünün uzunluğudur: f (31) ‖ msg ‖ nonce.
const autolykosSeedSize = 31 + AutolykosMsgSize + AutolykosNonceSize

// ErrAutolykosInput Autolykos v2 girdilerinden biri tanımlı alanın dışında: msg, nonce, h ya da M
// yanlış uzunlukta, veya N sıfır ya da AutolykosMaxN'den büyük.
var ErrAutolykosInput = errors.New("geçersiz Autolykos girdisi")

// AutolykosV2Hit Autolykos v2 isabetini hesaplar; Ergo'nun hitForVersion2ForMessage, genIndexes ve
// genElement fonksiyonlarının birebir karşılığıdır. msg 32 baytlık başlık özeti, nonce 8 bayt, h
// tablonun 4 baytlık tohumu (Ergo'da yüksekliğin büyük-endian kodlaması), n tablo boyu (N), m 8192
// baytlık M'dir. Dönen 32 bayt büyük-endian işaretsiz tamsayı olarak okunur; hedefle karşılaştırmak
// bu fonksiyonun işi değildir.
//
// Doğrulayıcı tabloyu kurmaz: k = 32 elemanı tek tek hesaplar (33 adet 8200 baytlık ve 3 kısa
// Blake2b256). Fonksiyon saftır: girdilerini değiştirmez, paylaşılan durumu yoktur, eşzamanlı
// çağrılabilir.
//
// Girdi tanımlı alanın dışındaysa ErrAutolykosInput'u saran bir hata ve en büyük isabet (2^256 - 1,
// bütün baytlar 0xff) döner. Bu değer hiçbir hedefi karşılamaz (compact kodlamanın çözebildiği en
// büyük değer 2^256 - 2^240'tır); böylece hatayı yok sayan bir çağıran PoW'u geçerli sayamaz. Hata
// yine de her çağrıda denetlenmelidir: err != nil ise PoW geçersizdir.
//
// Uzlaşmaya bağlıdır: zincirin iş ispatı bu fonksiyondur (docs/MAINNET-ONCESI.md madde 7). Girdilerini
// (msg, tohum, N, zincirin M'si) pow.go türetir ve doğrulama onu yalnızca oradan çağırır
// (powHitHeader, tek PoW giriş noktası checkPoW üzerinden).
func AutolykosV2Hit(msg, nonce, h []byte, n uint32, m []byte) ([32]byte, error) {
	if err := autolykosCheckInput(msg, nonce, h, n, m); err != nil {
		return autolykosMaxHit(), err
	}

	// Tablo elemanının ön görüntüsü: indeks (4) ‖ h (4) ‖ M (8192). Elemandan elemana yalnızca ilk
	// dört bayt değişir.
	buf := make([]byte, autolykosElemInputSize)
	copy(buf[4:], h)
	copy(buf[4+AutolykosHeightSize:], m)

	// İndeks tohumunun ön görüntüsü: f (31) ‖ msg (32) ‖ nonce (8). Son 40 baytı msg ‖ nonce'tur.
	var seed [autolykosSeedSize]byte
	copy(seed[31:], msg)
	copy(seed[31+AutolykosMsgSize:], nonce)

	// 1. i = (Blake2b256(msg ‖ nonce)'un son 8 baytı, işaretsiz büyük-endian) mod N.
	d := blake2b.Sum256(seed[31:])
	prei8 := binary.BigEndian.Uint64(d[24:])
	i := uint32(prei8 % uint64(n))

	// 2. f = Blake2b256(i ‖ h ‖ M)'nin son 31 baytı.
	binary.BigEndian.PutUint32(buf, i)
	f := blake2b.Sum256(buf)
	copy(seed[:31], f[1:])

	// 3. e = Blake2b256(f ‖ msg ‖ nonce); ext = e ‖ e[0:3]; idx_j = (ext[j:j+4] büyük-endian) mod N.
	e := blake2b.Sum256(seed[:])
	var ext [35]byte
	copy(ext[:], e[:])
	copy(ext[32:], e[:3])

	// 4. eleman_j = Blake2b256(idx_j ‖ h ‖ M)'nin son 31 baytı; k eleman tamsayı olarak toplanır
	// (mod alınmaz).
	var sum [4]uint64
	for j := 0; j < AutolykosK; j++ {
		idx := binary.BigEndian.Uint32(ext[j:]) % n
		binary.BigEndian.PutUint32(buf, idx)
		el := blake2b.Sum256(buf)
		autolykosAdd(&sum, &el)
	}

	// 5. İsabet = Blake2b256(toplam, 32 bayt büyük-endian).
	total := autolykosSumBytes(&sum)
	return blake2b.Sum256(total[:]), nil
}

// autolykosCheckInput girdilerin tanımlı alanda olduğunu denetler; AutolykosV2Hit hiçbir bayt
// okumadan ve hiçbir özet hesaplamadan önce çağırır.
func autolykosCheckInput(msg, nonce, h []byte, n uint32, m []byte) error {
	switch {
	case len(msg) != AutolykosMsgSize:
		return fmt.Errorf("%w: msg %d bayt, %d olmalı", ErrAutolykosInput, len(msg), AutolykosMsgSize)
	case len(nonce) != AutolykosNonceSize:
		return fmt.Errorf("%w: nonce %d bayt, %d olmalı", ErrAutolykosInput, len(nonce), AutolykosNonceSize)
	case len(h) != AutolykosHeightSize:
		return fmt.Errorf("%w: h %d bayt, %d olmalı", ErrAutolykosInput, len(h), AutolykosHeightSize)
	case len(m) != AutolykosMSize:
		return fmt.Errorf("%w: M %d bayt, %d olmalı", ErrAutolykosInput, len(m), AutolykosMSize)
	case n == 0 || n > AutolykosMaxN:
		return fmt.Errorf("%w: N %d, 1 ile %d arasında olmalı", ErrAutolykosInput, n, AutolykosMaxN)
	}
	return nil
}

// autolykosMaxHit hata yolunda dönen isabettir: 2^256 - 1. Sıfır dönseydi özet <= hedef kuralında
// (hashMeetsTarget) hatayı yok sayan bir çağıran her hedefi karşılamış olurdu.
func autolykosMaxHit() [32]byte {
	var hit [32]byte
	for i := range hit {
		hit[i] = 0xff
	}
	return hit
}

// autolykosAdd el'in son 31 baytını (tablo elemanı: büyük-endian işaretsiz 248 bit) sum'a ekler; el'in
// ilk baytı elemana girmez. sum küçük-endian dört uzuvdur (sum[0] en düşük 64 bit). En çok k = 32
// eleman toplandığından (32 · 2^248 = 2^253) en üst uzuv taşmaz.
func autolykosAdd(sum *[4]uint64, el *[32]byte) {
	top := binary.BigEndian.Uint64(el[:8]) & 0x00ffffffffffffff
	var c uint64
	sum[0], c = bits.Add64(sum[0], binary.BigEndian.Uint64(el[24:]), 0)
	sum[1], c = bits.Add64(sum[1], binary.BigEndian.Uint64(el[16:]), c)
	sum[2], c = bits.Add64(sum[2], binary.BigEndian.Uint64(el[8:]), c)
	sum[3], _ = bits.Add64(sum[3], top, c)
}

// autolykosSumBytes toplamı 32 baytlık büyük-endian diziye yazar (Ergo'da asUnsignedByteArray(32, f2)).
func autolykosSumBytes(sum *[4]uint64) [32]byte {
	var out [32]byte
	binary.BigEndian.PutUint64(out[0:], sum[3])
	binary.BigEndian.PutUint64(out[8:], sum[2])
	binary.BigEndian.PutUint64(out[16:], sum[1])
	binary.BigEndian.PutUint64(out[24:], sum[0])
	return out
}
