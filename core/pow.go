package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

// Zincirin PoW bağlaması: Autolykos v2'nin (autolykos.go) girdileri başlıktan ve yükseklikten bu dosyada
// türetilir (docs/MAINNET-ONCESI.md madde 7, "Bağlama tasarımı"). Blok kimliği SHA256d(başlık) olarak
// kalır; PoW ayrı hesaplanır: isabet = AutolykosV2Hit(msg, nonce, tohum, N, M) ve kural isabet <= hedef.
//
// Uzlaşmaya bağlı değildir: blok doğrulaması, kazım, genesis ve ağ bugün SHA256d'dir ve bu dosyadaki
// hiçbir fonksiyonu çağırmaz. Algoritma değişiminde (madde 7, A2b) tek PoW giriş noktasından
// çağrılacaktır; hedefle karşılaştırma da orada yapılır.

// powMsgTag ve powMTag PoW girdisinin (msg) ve zincirin M sabitinin alan ayırıcı etiketleridir. Ağdan
// bağımsızdır: msg ve M bütün ağlarda aynı biçimde türetilir. Birinin değişmesi bütün PoW çözümlerini
// geçersiz kılar.
const (
	powMsgTag = "QBTC-POW-MSG-v1"
	powMTag   = "QBTC-POW-M-v1"
)

// Başlığın PoW'un okuduğu alanları (düzen header.go'da): nonce başlığın ilk headerNonceSize baytıdır,
// msg'ye girmez ve Autolykos'a nonce olarak verilir; yükseklik alanı isabetin hesaplandığı yükseklikle
// karşılaştırılır.
const (
	headerNonceSize   = 8
	headerHeightStart = 12
	headerHeightEnd   = 20
)

// maxPowEpoch tablo tohumuna sığan en büyük dönem numarasıdır: tohum AutolykosHeightSize (4) bayttır.
const maxPowEpoch = 1<<32 - 1

// ErrPowHeight yükseklik PoW tohumunun tanımlı alanının dışında: negatif, ya da dönem numarası
// maxPowEpoch'u aşıyor.
var ErrPowHeight = errors.New("yükseklik PoW tohumu için geçersiz")

// ErrPowHeightMismatch başlıktaki yükseklik alanı isabetin hesaplanacağı yükseklikle aynı değil.
var ErrPowHeightMismatch = errors.New("başlıktaki yükseklik PoW yüksekliğiyle eşleşmiyor")

// powM zincirin M sabitidir: her tablo elemanının özetine katılan 8192 bayt. Ergo'nunkinden farklıdır
// (hazır Autolykos kazıcıları bu zincirde çalışmaz; bu bir güvenlik önlemi değildir) ve bütün ağlarda
// aynıdır. Paket başlatılırken bir kez hesaplanır ve sonra yalnızca okunur; dışarıya kopyası verilir
// (PowM).
var powM = buildPowM()

// buildPowM M'yi türetir: i = 0..255 için SHA256(field(powMTag) ‖ i) özetlerinin birleşimi. i 4 baytlık
// büyük-endian sayaçtır; field işlem kimliğindeki uzunluk önekli kodlamadır (writeField).
func buildPowM() [AutolykosMSize]byte {
	var buf bytes.Buffer
	writeField(&buf, []byte(powMTag))
	prefix := buf.Len()
	var m [AutolykosMSize]byte
	var counter [4]byte
	for i := 0; i < AutolykosMSize/sha256.Size; i++ {
		binary.BigEndian.PutUint32(counter[:], uint32(i))
		buf.Truncate(prefix)
		buf.Write(counter[:])
		digest := sha256.Sum256(buf.Bytes())
		copy(m[i*sha256.Size:], digest[:])
	}
	return m
}

// PowM zincirin M sabitinin (AutolykosMSize bayt) bir kopyasını döndürür. Her çağrı yeni bir dilim
// verir: çağıran onu değiştirse de isabet hesabının kullandığı sabit değişmez.
//
// Uzlaşmaya bağlı değildir: algoritma değişiminde (madde 7, A2b) tek PoW giriş noktasının kullandığı
// sabittir.
func PowM() []byte {
	m := powM
	return m[:]
}

// powMessage PoW girdisidir (Autolykos msg): SHA256(field(powMsgTag) ‖ başlık[8:96]). Başlığın nonce
// dışındaki 88 baytını (sürüm, yükseklik, zaman, bits, önceki özet, Merkle kökü) kapsar; nonce
// Autolykos'a ayrı girdi olarak verilir. hdr blok kimliğinin de özetlendiği 96 baytlık dizidir
// (headerBytes): kimlik ile msg aynı baytlardan üretilir, ikinci bir serileştirici yoktur.
//
// Uzlaşmaya bağlı değildir: algoritma değişiminde (madde 7, A2b) tek PoW giriş noktasından
// powHitHeader üzerinden çağrılacaktır.
func powMessage(hdr *[HeaderSize]byte) [32]byte {
	var buf bytes.Buffer
	writeField(&buf, []byte(powMsgTag))
	buf.Write(hdr[headerNonceSize:])
	return sha256.Sum256(buf.Bytes())
}

// PowSeed height yüksekliğindeki bloğun tablo tohumudur (Autolykos h): dönem numarasının
// (height / PowEpochBlocks) AutolykosHeightSize baytlık büyük-endian kodlaması. Tohum yalnızca
// yüksekliğe bağlıdır ve öngörülebilirdir; dönem içindeki bütün bloklar aynı tabloyu kullanır. Tohumun
// hesaplandığı tek yer burasıdır.
//
// Yükseklik negatifse ya da dönem numarası maxPowEpoch'u aşıyorsa ErrPowHeight, dönem tanımsızsa
// (nil parametre, PowEpochBlocks < 1) ErrBadParams döner. Hata yolunda dönen dilim nil'dir: dört baytın
// her değeri geçerli bir tohum olduğundan "geçersiz tohum" değeri yoktur; nil dilim, hatayı yok sayan
// çağıranı AutolykosV2Hit'in uzunluk denetiminde durdurur.
//
// Uzlaşmaya bağlı değildir: algoritma değişiminde (madde 7, A2b) tek PoW giriş noktasından
// powHitHeader üzerinden çağrılacaktır.
func (p *Params) PowSeed(height int64) ([]byte, error) {
	if p == nil || p.PowEpochBlocks < 1 {
		return nil, fmt.Errorf("%w: PoW dönemi tanımsız", ErrBadParams)
	}
	if height < 0 {
		return nil, fmt.Errorf("%w: %d negatif", ErrPowHeight, height)
	}
	epoch := height / p.PowEpochBlocks
	if epoch > maxPowEpoch {
		return nil, fmt.Errorf("%w: %d, dönem %d en çok %d olabilir", ErrPowHeight, height, epoch, int64(maxPowEpoch))
	}
	seed := make([]byte, AutolykosHeightSize)
	binary.BigEndian.PutUint32(seed, uint32(epoch))
	return seed, nil
}

// powHitHeader hdr başlığının p ağında, height yüksekliğindeki Autolykos v2 isabetini hesaplar:
// AutolykosV2Hit(msg, nonce, tohum, p.PowTableSize, M). msg powMessage(hdr), nonce başlığın ilk 8 baytı,
// tohum p.PowSeed(height), M zincirin sabitidir. Dönen 32 bayt büyük-endian işaretsiz tamsayı olarak
// okunur; hedefle karşılaştırmak (isabet <= hedef) çağıranın işidir.
//
// hdr blok kimliğinin de özetlendiği dizidir (headerBytes): tek PoW giriş noktası başlığı bir kez
// kodlar, kimliği ve isabeti aynı diziden üretir. height tablonun yüksekliğidir ve çağıran verir:
// durumlu doğrulamada doğrulanmış ebeveynin yüksekliği + 1'dir, başlıktan okunmaz. Başlıktaki yükseklik
// alanı height ile aynı değilse ErrPowHeightMismatch döner: msg'nin taahhüt ettiği yükseklik ile
// tablonun yüksekliği ayrışamaz.
//
// Dönen her hata bir girdi hatasıdır, isabet hesaplanmamıştır: ErrBadHash (başlık yok), ErrBadParams
// (dönem tanımsız), ErrPowHeight (yükseklik tohum alanının dışında), ErrPowHeightMismatch ve
// ErrAutolykosInput (tablo boyu aralık dışında). Hepsinde hatayla birlikte en büyük isabet (2^256 - 1)
// döner; bu değer hiçbir hedefi karşılamaz (bkz. AutolykosV2Hit). Hata yine de her çağrıda
// denetlenmelidir: err != nil ise PoW geçersizdir. İsabetin hedefi karşılamaması bu fonksiyonun hatası
// değildir; o kararı hedefle karşılaştıran çağıran verir ve iki durumu ayrı tutar: girdi hatası PoW'un
// denetlendiği anlamına gelmez (madde 7: PoW'dan önce dönen ret durum değiştirmez).
//
// Uzlaşmaya bağlı değildir (bu dosyanın başındaki not).
func powHitHeader(p *Params, hdr *[HeaderSize]byte, height int64) ([32]byte, error) {
	if hdr == nil {
		return autolykosMaxHit(), fmt.Errorf("%w: başlık yok", ErrBadHash)
	}
	// Tohum önce hesaplanır: parametreleri ve yüksekliğin aralığını denetler. Ardından gelen
	// karşılaştırmada height negatif olamaz, işaretsize çevirmek değerini değiştirmez.
	seed, err := p.PowSeed(height)
	if err != nil {
		return autolykosMaxHit(), err
	}
	if declared := binary.BigEndian.Uint64(hdr[headerHeightStart:headerHeightEnd]); declared != uint64(height) {
		return autolykosMaxHit(), fmt.Errorf("%w: başlıkta %d, beklenen %d", ErrPowHeightMismatch, declared, height)
	}
	msg := powMessage(hdr)
	return AutolykosV2Hit(msg[:], hdr[:headerNonceSize], seed, p.PowTableSize, powM[:])
}

// PowHit b'nin başlığının p ağında, height yüksekliğindeki Autolykos v2 isabetidir (powHitHeader).
// Başlığı blok kimliğini üreten fonksiyon (headerBytes) kodlar; işlemler okunmaz. Blok yoksa ya da özet
// alanları kanonik değilse (başlık kodlanamıyor) ErrBadHash döner; diğer hatalar powHitHeader'ınkilerdir.
// Her hata yolunda en büyük isabet döner.
//
// Uzlaşmaya bağlı değildir (bu dosyanın başındaki not).
func (b *Block) PowHit(p *Params, height int64) ([32]byte, error) {
	if b == nil {
		return autolykosMaxHit(), fmt.Errorf("%w: blok yok", ErrBadHash)
	}
	hdr, ok := b.headerBytes()
	if !ok {
		return autolykosMaxHit(), fmt.Errorf("%w: başlık kodlanamıyor", ErrBadHash)
	}
	return powHitHeader(p, &hdr, height)
}
