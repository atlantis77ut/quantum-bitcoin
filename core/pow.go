package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

// Zincirin PoW bağlaması (docs/MAINNET-ONCESI.md madde 7, "Bağlama tasarımı"). Blok kimliği
// SHA256d(başlık) olarak kalır; PoW ayrı denetlenir ve kural isabet <= hedef(bits)'tir.
//
// Tek PoW giriş noktası checkPoW'dur: blok kabulü, başlık senkronizasyonu, ön-senkronizasyon, kazılan
// bloğun eklenmesi, genesis ve lansman dosyası PoW'u yalnızca oradan denetler (ebeveyni bilinmeyen
// blok, ilan edilen yüksekliği kullanan checkPoWDeclaredHeight üzerinden). İsabet Autolykos v2'dir
// (madde 7, A2b): isabet = AutolykosV2Hit(msg, nonce, tohum, N, M). Fonksiyon autolykos.go'dadır;
// girdileri başlıktan ve yükseklikten bu dosyada türetilir (powMessage, PowSeed, powM) ve isabeti
// yalnızca powHitHeader kurar. İsabet blok kimliğinden ayrı bir değerdir: kimlik hedefle
// karşılaştırılmaz, isabet de hiçbir yerde kimlik olarak kullanılmaz.
//
// Bu dosyadaki her şey uzlaşmaya bağlıdır: etiketlerden, M'den, msg'nin kapsadığı baytlardan, tohumdan
// ya da girdi denetiminden (powInputs) birinin değişmesi bütün PoW çözümlerini geçersiz kılar. İşlemci
// kazımı da (minerworkers.go) isabeti powHitHeader'dan alır; kazıcının bulduğu nonce checkPoW'dan
// geçmeden blok sayılmaz.

// powMsgTag ve powMTag PoW girdisinin (msg) ve zincirin M sabitinin alan ayırıcı etiketleridir. Ağdan
// bağımsızdır: msg ve M bütün ağlarda aynı biçimde türetilir. Birinin değişmesi bütün PoW çözümlerini
// geçersiz kılar.
const (
	powMsgTag = "QBTC-POW-MSG-v1"
	powMTag   = "QBTC-POW-M-v1"
)

// Başlığın PoW'un okuduğu alanları (düzen header.go'da): nonce başlığın ilk headerNonceSize baytıdır,
// msg'ye girmez ve Autolykos'a nonce olarak verilir; yükseklik alanı isabetin hesaplandığı yükseklikle
// karşılaştırılır; hedef bits alanından çözülür.
const (
	headerNonceSize   = 8
	headerHeightStart = 12
	headerHeightEnd   = 20
	headerBitsStart   = 28
	headerBitsEnd     = 32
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
// Uzlaşmaya bağlıdır: isabet (powHitHeader) bu sabitle hesaplanır.
func PowM() []byte {
	m := powM
	return m[:]
}

// powMessage PoW girdisidir (Autolykos msg): SHA256(field(powMsgTag) ‖ başlık[8:96]). Başlığın nonce
// dışındaki 88 baytını (sürüm, yükseklik, zaman, bits, önceki özet, Merkle kökü) kapsar; nonce
// Autolykos'a ayrı girdi olarak verilir. hdr blok kimliğinin de özetlendiği 96 baytlık dizidir
// (headerBytes): kimlik ile msg aynı baytlardan üretilir, ikinci bir serileştirici yoktur.
//
// Uzlaşmaya bağlıdır: isabetin girdisidir (powHitHeader).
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
// Yükseklik aralığı ve tohum uzlaşmaya bağlıdır: tek PoW giriş noktası (checkPoW) girdileri powInputs
// ile denetler, yüksekliği tohum alanının dışındaki başlığı PoW'dan önce reddeder ve isabeti bu
// tohumla hesaplar (powHitHeader).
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

// powInputs PoW'un girdi denetimidir ve height yüksekliğinin tablo tohumunu döndürür. Sırayla: başlık
// var mı (yoksa ErrBadHash), tohum (p.PowSeed: dönem tanımsızsa ErrBadParams, yükseklik negatifse ya
// da dönem numarası tohuma sığmıyorsa ErrPowHeight), başlıktaki yükseklik alanı height ile aynı mı
// (değilse ErrPowHeightMismatch: msg'nin taahhüt ettiği yükseklik ile tablonun yüksekliği ayrışamaz).
// Hata yolunda dönen dilim nil'dir.
//
// Buradaki her ret PoW'dan ÖNCE döner, isabet hesaplanmamıştır: girdi reddi PoW'un denetlendiği
// anlamına gelmez (madde 7: PoW'dan önce dönen ret durum değiştirmez). Tek PoW giriş noktası (checkPoW)
// ile isabetin çekirdeği (powHitHeader) aynı denetimi buradan yapar; denetimin ikinci bir kopyası
// yoktur.
func powInputs(p *Params, hdr *[HeaderSize]byte, height int64) ([]byte, error) {
	if hdr == nil {
		return nil, fmt.Errorf("%w: başlık yok", ErrBadHash)
	}
	// Tohum önce hesaplanır: parametreleri ve yüksekliğin aralığını denetler. Ardından gelen
	// karşılaştırmada height negatif olamaz, işaretsize çevirmek değerini değiştirmez.
	seed, err := p.PowSeed(height)
	if err != nil {
		return nil, err
	}
	if declared := binary.BigEndian.Uint64(hdr[headerHeightStart:headerHeightEnd]); declared != uint64(height) {
		return nil, fmt.Errorf("%w: başlıkta %d, beklenen %d", ErrPowHeightMismatch, declared, height)
	}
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
// alanı height ile aynı değilse ErrPowHeightMismatch döner (powInputs).
//
// Dönen her hata bir girdi hatasıdır, isabet hesaplanmamıştır: powInputs'un retleri (ErrBadHash:
// başlık yok, ErrBadParams: dönem tanımsız, ErrPowHeight: yükseklik tohum alanının dışında,
// ErrPowHeightMismatch) ve ErrAutolykosInput (tablo boyu aralık dışında). Hepsinde hatayla birlikte en
// büyük isabet (2^256 - 1) döner; bu değer hiçbir hedefi karşılamaz (bkz. AutolykosV2Hit). Hata yine
// de her çağrıda denetlenmelidir: err != nil ise PoW geçersizdir. İsabetin hedefi karşılamaması bu
// fonksiyonun hatası değildir; o kararı hedefle karşılaştıran çağıran (checkPoW) verir ve iki durumu
// ayrı tutar.
//
// Uzlaşmaya bağlıdır: isabetin kurulduğu tek yer burasıdır. Doğrulama (checkPoW) ve işlemci kazımı
// (scanNonces) isabeti yalnızca buradan alır.
func powHitHeader(p *Params, hdr *[HeaderSize]byte, height int64) ([32]byte, error) {
	seed, err := powInputs(p, hdr, height)
	if err != nil {
		return autolykosMaxHit(), err
	}
	msg := powMessage(hdr)
	return AutolykosV2Hit(msg[:], hdr[:headerNonceSize], seed, p.PowTableSize, powM[:])
}

// checkPoW tek PoW giriş noktasıdır: hdr başlığının p ağında, height yüksekliğinde iş ispatını
// taşıdığını denetler. Kural: isabet <= hedef; hedef başlığın bits alanından çözülür (bits kimliğe
// bağlıdır; beklenen değere eşitliğini çağıran daha önce denetler).
//
// hdr blok kimliğinin de özetlendiği dizidir (Block.checkedHeader): çağıran başlığı bir kez kodlar,
// kimliği doğrular ve aynı diziyi buraya verir. height tablonun yüksekliğidir ve çağıran verir:
// durumlu yollarda doğrulanmış ebeveynin yüksekliği + 1 (genesis'te 0); başlıktan okunmaz. Ebeveyni
// bilinmeyen blok için ilan edilen yüksekliği kullanan ayrı fonksiyon checkPoWDeclaredHeight'tır.
//
// Çağıran bu fonksiyondan önce ucuz denetimleri bitirmiş olmalıdır; sıra her yolda aynıdır: biçim →
// sürüm → kimlik → beklenen bits → yükseklik → zaman → PoW → Merkle ve gövde. PoW'dan önce dönen
// hiçbir ret durum değiştirmez (ret önbelleği, senkronizasyon tetikleme).
//
// Hatalar iki sınıftır ve ayrı tutulur. Girdi retleri (powInputs'unkiler, bits çözülemiyorsa
// ErrBadBits, tablo boyu aralık dışındaysa ErrAutolykosInput): isabet hedefle karşılaştırılmamıştır.
// ErrInsufficientPoW: girdiler geçerlidir, isabet hedefi karşılamıyor. İkisinde de başlık reddedilir;
// hiçbiri ret önbelleğine yazdırmaz.
//
// Maliyet: geçerli girdide her çağrı bir Autolykos v2 isabeti hesaplar (tablosuz; süre tablo boyundan
// bağımsızdır, autolykos.go). Bu yüzden ucuz denetimler çağıranda ve bu fonksiyonun başında isabetten
// önce biter.
//
// Uzlaşma koduna "PoW atla" kancası eklenmez: testler de bu fonksiyondan geçer.
func checkPoW(p *Params, hdr *[HeaderSize]byte, height int64) error {
	// Hata önceliği girdi → bits → isabettir. powHitHeader aynı girdi denetimini (powInputs) yeniden
	// yapar; maliyeti isabetin yanında önemsizdir ve isabetin kurulduğu tek yer orası kalır.
	if _, err := powInputs(p, hdr, height); err != nil {
		return err
	}
	target, err := TargetFromBits(binary.BigEndian.Uint32(hdr[headerBitsStart:headerBitsEnd]))
	if err != nil {
		return err
	}
	hit, err := powHitHeader(p, hdr, height)
	if err != nil {
		return err
	}
	if !hashMeetsTarget(hit, target) {
		return ErrInsufficientPoW
	}
	return nil
}

// checkPoWDeclaredHeight ebeveyni bilinmeyen bloğun PoW denetimidir: yükseklik doğrulanamadığından
// başlığın ilan ettiği yükseklik kullanılır. Yalnızca "ebeveyni bilinmiyor" yanıtından (ErrBadPrevHash;
// ağ katmanında senkronizasyon tetikler) önce çağrılır: PoW'suz bir blok o yanıtı alamaz. Blok bu
// denetimle kabul edilmez; ebeveyni öğrenilince durumlu yoldan, doğrulanmış ebeveyn + 1 ile baştan
// denetlenir. Sahte yükseklik PoW'u ucuzlatmaz: tablo boyu sabittir, yükseklik yalnızca tohumu (dönemi)
// seçer. İlan edilen yükseklik negatifse ya da tohum alanının dışındaysa PoW'dan önce ErrPowHeight
// döner.
func checkPoWDeclaredHeight(p *Params, hdr *[HeaderSize]byte) error {
	if hdr == nil {
		return fmt.Errorf("%w: başlık yok", ErrBadHash)
	}
	return checkPoW(p, hdr, int64(binary.BigEndian.Uint64(hdr[headerHeightStart:headerHeightEnd])))
}

// PowJob kazım arka uçlarının (gpu paketi) girdisidir: hdr başlığının PoW girdisi (msg) ve başlıktaki
// yükseklik alanının dönemine ait tablo tohumu. Kazım arka ucu yüksekliği taşımaz (MineBackend): yükseklik
// başlıktan okunur ve girdi denetimi isabetle aynıdır (powInputs: yükseklik negatifse ya da tohum alanının
// dışındaysa ErrPowHeight, dönem tanımsızsa ErrBadParams). msg ve tohum isabetin kullandığı fonksiyonlardan
// (powMessage, PowSeed) gelir; ikinci bir serileştirici yoktur. Hata yolunda dönen tohum nil'dir.
//
// Uzlaşma kararı değildir: arka ucun bu girdilerle bulduğu nonce blok sayılmadan önce tek PoW giriş
// noktasından (checkPoW, doğrulanmış yükseklikle) geçer (checkNonce).
func PowJob(p *Params, hdr *[HeaderSize]byte) (msg [AutolykosMsgSize]byte, seed []byte, err error) {
	if hdr == nil {
		return msg, nil, fmt.Errorf("%w: başlık yok", ErrBadHash)
	}
	// 2^63'ten büyük alan negatif yüksekliğe döner ve powInputs onu ErrPowHeight ile reddeder.
	declared := int64(binary.BigEndian.Uint64(hdr[headerHeightStart:headerHeightEnd]))
	if seed, err = powInputs(p, hdr, declared); err != nil {
		return msg, nil, err
	}
	return powMessage(hdr), seed, nil
}

// PowHit b'nin başlığının p ağında, height yüksekliğindeki Autolykos v2 isabetidir (powHitHeader).
// Başlığı blok kimliğini üreten fonksiyon (headerBytes) kodlar; işlemler okunmaz. Blok yoksa ya da özet
// alanları kanonik değilse (başlık kodlanamıyor) ErrBadHash döner; diğer hatalar powHitHeader'ınkilerdir.
// Her hata yolunda en büyük isabet döner.
//
// Doğrulama yolları bunu çağırmaz: PoW yalnızca checkPoW'dan denetlenir. İsabeti görmek isteyen araçlar
// ve testler içindir; değer aynı çekirdekten (powHitHeader) gelir.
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
