package core

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"

	"quantum-bitcoin/crypto"
)

// Params bir ağın uzlaşma kimliğidir: ad, başlangıç hedefi ve genesis bloğu.
// Genesis değerleri sabittir ve GenesisHash testlerde bağımsız (Python) vektörlerle sabitlenir
// (scripts/genesis_vektor.py, testdata/<ağ>_vector.json).
type Params struct {
	Name             string
	Bits             uint32 // başlangıç hedefi: 1. ve 2. blok bunu taşır, ASERT çapasıdır
	PowLimitBits     uint32 // ağın en kolay hedefi (taban): ASERT buna kırpar; Bits bundan kolay olamaz
	GenesisTimestamp int64
	GenesisMessage   string // genesis'in bu andan önce bilinemeyeceğini gösteren taahhüt
	GenesisNonce     uint64
	GenesisHash      string // boşsa ağ henüz başlatılamaz (lansman öncesi mainnet)

	// Emisyon (bkz. emission.go). Değerler TargetSpacing'den withEmission ile türetilir.
	TargetSpacing   int64 // hedef blok aralığı, saniye; lansmandan önce dondurulur
	InitialSubsidy  int64 // ilk dönem blok ödülü, taban birim
	TailSubsidy     int64 // kuyruk emisyonu: yarılanmış ödülün altına inemeyeceği taban
	HalvingInterval int64 // yarılanma aralığı, blok
	SlowStartBlocks int64 // ödülün 0'dan InitialSubsidy'ye doğrusal yükseldiği ilk blok sayısı

	// CoinbaseMaturity: H bloğunun ödülü + ücretleri H+CoinbaseMaturity bloğu bağlanırken
	// alacaklandırılır (ertelenmiş ödeme). Değer TargetSpacing'den türetilir (~4 saat).
	CoinbaseMaturity int64

	// ReorgAlarmDepth: bu kadar bloktan derin reorg kalıcı alarm verir (düğüm politikası,
	// uzlaşma kuralı değil). TargetSpacing'den türetilir (~2 saat); CoinbaseMaturity'den
	// küçük olmalı: olgunluktan derin reorg ertelenmiş ödemeleri geri alır.
	ReorgAlarmDepth int64

	// Zorluk (bkz. asert.go): HalfLife ASERT yarı ömrüdür (saniye). NoRetarget yalnızca
	// regtest içindir: hedef Bits'te sabit kalır, testler hızlı ve öngörülebilir olsun.
	HalfLife   int64
	NoRetarget bool

	// MinChainWork sürüme gömülü en az zincir işidir (düğüm politikası, bkz. minwork.go);
	// nil ise 0. Başlığa ve genesis'e girmez.
	MinChainWork *big.Int

	// PoW tablosu (bkz. pow.go; kararlar 2026-12-04). PowEpochBlocks tablo tohumunun değiştiği
	// dönemin blok sayısıdır (E): tohum yükseklik / E'dir. PowTableSize Autolykos tablosunun eleman
	// sayısıdır (N). İkisi de ağ adından ve TargetSpacing'den withPow ile türetilir. Uzlaşmaya
	// bağlıdır: isabet bu tohum ve tablo boyuyla hesaplanır (docs/MAINNET-ONCESI.md madde 7).
	PowEpochBlocks int64
	PowTableSize   uint32
}

// 60 sn blok süresi için emisyon (kullanıcı kararı, 2026-11-08): 5 KUANTBTC ilk ödül,
// 2.100.000 blokta (~4 yıl) bir yarılanma, 0,1 KUANTBTC kuyruk, 20.000 blokluk başlangıç
// rampası. Başka bir blok süresinde ödüller süreyle orantılı, aralıklar ters orantılı
// ölçeklenir; böylece zamana göre emisyon eğrisi aynı kalır. Blok süresi zincir ortasında
// değiştirilmez: lansmandan önce ölçülüp dondurulur.
const (
	referenceSpacing         int64 = 60
	referenceInitialSubsidy  int64 = 5 * Coin
	referenceTailSubsidy     int64 = Coin / 10
	referenceHalvingInterval int64 = 2_100_000
	referenceSlowStartBlocks int64 = 20_000

	// Coinbase olgunluğu (kullanıcı kararı, 2026-11-08): 60 sn'de 240 blok (~4 saat).
	referenceCoinbaseMaturity int64 = 240

	// Derin reorg alarmı (kullanıcı kararı, 2026-11-11): 60 sn'de 120 blok (~2 saat).
	referenceReorgAlarmDepth int64 = 120
)

// PoW tablo parametreleri (kullanıcı kararları, 2026-12-04; docs/MAINNET-ONCESI.md madde 7). Tablo
// tohumu mainnet'te günde bir, testnet'te saatte bir değişir: dönemin blok sayısı süre /
// TargetSpacing'dir (60 sn'de 1440 ve 60). Tablo boyu ikisinde de 2^26 elemandır (2 GiB) ve
// büyümez. Regtest sabit 4 blokluk dönem ve 1024 elemanlık tablo kullanır: dönem sınırı ve tablolu
// kazım testleri kısa zincirde koşsun (doğrulama maliyeti tablo boyundan bağımsızdır).
const (
	mainnetPowEpochSeconds int64  = 86400
	testnetPowEpochSeconds int64  = 3600
	regtestPowEpochBlocks  int64  = 4
	powTableSize           uint32 = 1 << 26
	regtestPowTableSize    uint32 = 1024
)

// withEmission emisyon değerlerini p.TargetSpacing'den türetir. Ölçekleme tam bölünmüyorsa
// paket başlatılırken panikler: bu bir kod sabiti hatasıdır ve sessizce yuvarlanmamalıdır.
// Son adımda PoW tablo parametrelerini de türetir (withPow): blok süresine bağlı her değer bu
// tek yoldan çıkar, blok süresi değiştirilip yeniden türetilen bir kopyada hiçbiri eski kalmaz.
func withEmission(p *Params) *Params {
	s := p.TargetSpacing
	if s <= 0 || referenceInitialSubsidy*s%referenceSpacing != 0 ||
		referenceTailSubsidy*s%referenceSpacing != 0 ||
		referenceHalvingInterval*referenceSpacing%s != 0 ||
		referenceSlowStartBlocks*referenceSpacing%s != 0 ||
		referenceCoinbaseMaturity*referenceSpacing%s != 0 ||
		referenceReorgAlarmDepth*referenceSpacing%s != 0 {
		panic(fmt.Sprintf("%s: blok süresi %d sn emisyonu tam ölçeklemiyor", p.Name, s))
	}
	p.InitialSubsidy = referenceInitialSubsidy * s / referenceSpacing
	p.TailSubsidy = referenceTailSubsidy * s / referenceSpacing
	p.HalvingInterval = referenceHalvingInterval * referenceSpacing / s
	p.SlowStartBlocks = referenceSlowStartBlocks * referenceSpacing / s
	p.CoinbaseMaturity = referenceCoinbaseMaturity * referenceSpacing / s
	p.ReorgAlarmDepth = referenceReorgAlarmDepth * referenceSpacing / s
	p.HalfLife = referenceHalfLife
	return withPow(p)
}

// withPow PoW tablo parametrelerini ağ adından ve p.TargetSpacing'den türetir: testnet saatlik,
// regtest sabit 4 blokluk dönem kullanır; diğer her ad (mainnet ve testlerde ondan türetilen
// ağlar) günlük dönem ve 2^26 elemanlık tablo alır.
func withPow(p *Params) *Params {
	switch p.Name {
	case "regtest":
		p.PowEpochBlocks = regtestPowEpochBlocks
		p.PowTableSize = regtestPowTableSize
		return p
	case "testnet":
		p.PowTableSize = powTableSize
		return withPowEpoch(p, testnetPowEpochSeconds)
	}
	p.PowTableSize = powTableSize
	return withPowEpoch(p, mainnetPowEpochSeconds)
}

// withPowEpoch dönemin blok sayısını saniye cinsinden süresinden türetir. Süre blok süresine tam
// bölünmüyorsa paket başlatılırken panikler (withEmission ile aynı gerekçe): dönem sessizce
// yuvarlanırsa tohum takvimi kayar.
func withPowEpoch(p *Params, seconds int64) *Params {
	s := p.TargetSpacing
	if s <= 0 || seconds <= 0 || seconds%s != 0 {
		panic(fmt.Sprintf("%s: blok süresi %d sn, %d sn'lik PoW dönemini tam bölmüyor", p.Name, s, seconds))
	}
	p.PowEpochBlocks = seconds / s
	return p
}

// ErrBadParams ağ parametreleri tutarsız.
var ErrBadParams = errors.New("geçersiz ağ parametreleri")

// Validate emisyon parametrelerinin ödül fonksiyonunu tanımsız bırakmadığını denetler
// (sıfıra bölme, negatif ödül, kuyruğun ilk ödülden büyük olması vb.).
func (p *Params) Validate() error {
	switch {
	case p == nil:
		return ErrBadParams
	case p.TargetSpacing <= 0:
		return fmt.Errorf("%w: %s blok aralığı %d", ErrBadParams, p.Name, p.TargetSpacing)
	case p.InitialSubsidy <= 0 || p.InitialSubsidy > maxSubsidy:
		return fmt.Errorf("%w: %s ilk ödül %d", ErrBadParams, p.Name, p.InitialSubsidy)
	case p.TailSubsidy <= 0 || p.TailSubsidy > p.InitialSubsidy:
		return fmt.Errorf("%w: %s kuyruk ödülü %d", ErrBadParams, p.Name, p.TailSubsidy)
	case p.HalvingInterval <= 0:
		return fmt.Errorf("%w: %s yarılanma aralığı %d", ErrBadParams, p.Name, p.HalvingInterval)
	case p.SlowStartBlocks < 0 || p.SlowStartBlocks > maxSlowStart || p.SlowStartBlocks >= p.HalvingInterval:
		return fmt.Errorf("%w: %s başlangıç rampası %d", ErrBadParams, p.Name, p.SlowStartBlocks)
	case p.CoinbaseMaturity < 1:
		return fmt.Errorf("%w: %s coinbase olgunluğu %d", ErrBadParams, p.Name, p.CoinbaseMaturity)
	case p.ReorgAlarmDepth < 1 || p.ReorgAlarmDepth >= p.CoinbaseMaturity:
		return fmt.Errorf("%w: %s reorg alarm derinliği %d, coinbase olgunluğundan (%d) küçük olmalı",
			ErrBadParams, p.Name, p.ReorgAlarmDepth, p.CoinbaseMaturity)
	case p.HalfLife < minHalfLifePerFTL*MaxFutureDrift:
		// Tek bloğun zaman damgasını FTL kadar ileri atmanın kazancı 2^(FTL/yarı ömür) − 1.
		return fmt.Errorf("%w: %s yarı ömür %d sn, FTL için en az %d", ErrBadParams, p.Name,
			p.HalfLife, minHalfLifePerFTL*MaxFutureDrift)
	case p.NoRetarget && p.Name != "regtest":
		return fmt.Errorf("%w: %s yeniden hedeflemesiz olamaz", ErrBadParams, p.Name)
	case p.MinChainWork != nil && p.MinChainWork.Sign() < 0:
		return fmt.Errorf("%w: %s en az zincir işi negatif", ErrBadParams, p.Name)
	}
	start, err := TargetFromBits(p.Bits)
	if err != nil {
		return fmt.Errorf("%w: %s başlangıç hedefi %08x", ErrBadParams, p.Name, p.Bits)
	}
	limit, err := TargetFromBits(p.PowLimitBits)
	if err != nil {
		return fmt.Errorf("%w: %s zorluk tabanı %08x", ErrBadParams, p.Name, p.PowLimitBits)
	}
	if start.Cmp(limit) > 0 {
		return fmt.Errorf("%w: %s başlangıç hedefi %08x tabandan (%08x) kolay", ErrBadParams, p.Name,
			p.Bits, p.PowLimitBits)
	}
	if p.Name == "mainnet" {
		if maxT, _ := TargetFromBits(mainnetMaxPowLimitBits); limit.Cmp(maxT) > 0 {
			return fmt.Errorf("%w: mainnet tabanı %08x, en kolay %08x", ErrBadParams, p.PowLimitBits,
				mainnetMaxPowLimitBits)
		}
	}
	// PoW tablosu (pow.go): dönem en az bir blok, tablo boyu Autolykos'un kabul ettiği aralıkta
	// olmalıdır. Test ağlarının değerleri bunun dışında serbesttir (kısa dönem, küçük tablo).
	switch {
	case p.PowEpochBlocks < 1:
		return fmt.Errorf("%w: %s PoW dönemi %d blok", ErrBadParams, p.Name, p.PowEpochBlocks)
	case p.PowTableSize == 0 || p.PowTableSize > AutolykosMaxN:
		return fmt.Errorf("%w: %s PoW tablo boyu %d, 1 ile %d arasında olmalı", ErrBadParams, p.Name,
			p.PowTableSize, AutolykosMaxN)
	}
	if p.Name == "mainnet" {
		// Mainnet'te ikisi de karardır (2026-12-04): tablo 2^26 elemanlıdır ve tohum tam bir günde
		// bir değişir, yani blok süresi günü tam bölmelidir. Dönem · blok süresi çarpımı taşabileceği
		// için bölmeyle denetlenir; TargetSpacing > 0 yukarıda denetlendi.
		switch {
		case p.PowTableSize != powTableSize:
			return fmt.Errorf("%w: mainnet PoW tablo boyu %d, %d olmalı", ErrBadParams, p.PowTableSize,
				powTableSize)
		case mainnetPowEpochSeconds%p.TargetSpacing != 0:
			return fmt.Errorf("%w: mainnet blok süresi %d sn, PoW dönemini (%d sn) tam bölmüyor",
				ErrBadParams, p.TargetSpacing, mainnetPowEpochSeconds)
		case p.PowEpochBlocks != mainnetPowEpochSeconds/p.TargetSpacing:
			return fmt.Errorf("%w: mainnet PoW dönemi %d blok, %d olmalı (%d sn)", ErrBadParams,
				p.PowEpochBlocks, mainnetPowEpochSeconds/p.TargetSpacing, mainnetPowEpochSeconds)
		}
	}
	return nil
}

// powLimitTarget ağın zorluk tabanıdır (Validate geçerliliğini denetler).
func (p *Params) powLimitTarget() *big.Int {
	t, err := TargetFromBits(p.PowLimitBits)
	if err != nil {
		return new(big.Int).Set(powLimit) // Validate'ten geçmiş parametrelerde gelinmez
	}
	return t
}

// mainnetMaxPowLimitBits mainnet tabanının olabileceği en kolay hedeftir: ≈2^224 (Bitcoin
// zorluk 1, blok başına ~2^32 özet, 60 sn'de ~72 MH/s). Kullanıcı kararları (2026-11-08,
// 2026-11-12): mainnet tabanı lansmanda başlangıç hedefiyle birlikte, hedef cinsinden
// taban = min(başlangıç · 2^16, 0x1d00ffff) olarak seçilir; Validate yalnızca tavanı ve
// başlangıç ≤ taban sırasını denetler, 2^16 oranı lansman kontrol listesindedir. Referans
// donanım Bitcoin ASIC'i değil, KuantBTC başlığında ölçülmüş açık kaynak GPU kazıcısıdır
// (core/header.go midstate varsayımını bozar; donanımda test edilmedi). GPU ölçeğinde bir
// lansmanda (~1–5 GH/s varsayımı, ölçülmedi; oran GPU sayısıyla büyür) oran yalnızca
// ~2^4–2^6 olur ve bu kabul edildi: zincir takvimin 8–12 saat gerisine düşünce taban dolar,
// bu oranı aşan kalıcı hashrate düşüşünde bloklar süresiz yavaş kalır. Taban düşük zorluklu
// başlık spam'ine ya da uzun menzilli yeniden yazıma karşı savunma DEĞİLDİR (taban hedefi tek
// bir GPU için ucuzdur); onlara karşı en az zincir işi / başlık ön-senkronizasyonu gerekir.
// Taban yalnızca duraklama sonrası hedefin ne kadar kolaylaşabileceğini sınırlar. Mutlak
// ASERT kırpılınca açığı silmez, biriktirir.
const mainnetMaxPowLimitBits = 0x1d00ffff

// mainnetTargetsChosen MainnetParams'taki başlangıç hedefi ile tabanın ölçülen hashrate'ten seçilip
// yazıldığını söyler; lansmandan günler önceki hedef değişikliğiyle birlikte true yapılır
// (docs/LANSMAN.md §3.4). false iken değerler yer tutucudur ve dolu bir lansman dosyası reddedilir
// (launch.go). Yer tutucu değerler taban kuralını tuttuğundan, bu işaret olmasa hedefleri
// seçilmemiş bir lansmanı yalnızca veri getiren lansman commit'inde hiçbir denetim yakalamazdı.
// TestMainnetLaunchFile hedefler değişip işaret false kalırsa kırmızıya döner.
const mainnetTargetsChosen = false

// sigTag imza alanının sürüm etiketidir. v5'te açık anahtar imzalanan gövdeden çıktı ve gövdeye
// taahhüt yuvası eklendi (transaction.go).
const sigTag = "QBTC-SIG-v5"

var (
	// MainnetParams: genesis bu kaynakta kasıtlı olarak tanımsızdır. Genesis bugünden sabitlenirse
	// onu bilen herkes lansmana kadar gizlice zincir kazıp "premine yok" vaadini delebilir. Mainnet
	// genesis'i lansman anında öngörülemez bir mesajla (bir onay almış bir Bitcoin bloğunun özeti)
	// üretilir ve gömülü lansman dosyasıyla gelir (mainnet.json, launch.go): lansman commit'i bu
	// kaynağa dokunmaz. Dosya boşken ağ genesis'sizdir ve başlatılamaz. Başlangıç hedefi ve taban
	// lansmandan günler önce ölçülen hashrate'ten seçilip buraya yazılır (LaunchTargets); bugünkü
	// değerler yer tutucudur.
	MainnetParams = mustLaunch(withEmission(&Params{Name: "mainnet", Bits: 0x1d00ffff, PowLimitBits: 0x1d00ffff,
		TargetSpacing: 60}), mainnetLaunchJSON, mainnetLaunchRules)

	// TestnetParams: herkese açık test ağı (hedef eski zorluk 4'e eşdeğer). Taban başlangıçtan
	// 2^8 kat kolaydır: kırpma ve başlangıcın altına kolaylaşma yolu testnette sınanır.
	//
	// Genesis nonce'ları (testnet ve regtest) bağımsız betikle kazılır (0'dan başlayan ilk geçerli
	// nonce; iş ispatı Autolykos v2 isabetidir). GenesisHash blok kimliğidir (SHA256d) ve hedefi
	// karşılaması gerekmez; hedefi karşılayan isabettir (vektördeki pow_hit). Hedefler (Bits,
	// PowLimitBits) SHA256d döneminden bilerek aynen korundu: testnet başlangıç hedefi yaklaşık 2^16
	// isabettir.
	//
	// İki genesis de adres biçimi değişikliğinde (2026-12-24) yeniden kazıldı: genesis coinbase'inin
	// alıcısı bir hesap kimliğidir ve kimliğin biçimi değişti (GenesisReceiver). Testnet o sırada
	// sıfırlandı ve yeni bir damga ile mesaj aldı; regtest'in damgası ve mesajı aynı kaldı.
	TestnetParams = withEmission(&Params{
		Name:             "testnet",
		Bits:             0x1f00ffff,
		PowLimitBits:     0x2000ffff,
		GenesisTimestamp: 1798070400, // 2026-12-24T00:00:00Z
		GenesisMessage:   "Q-BTC testnet genesis 2026-12-24",
		GenesisNonce:     26666,
		GenesisHash:      "2ad551d94f71e350dd577e639f7a5d66a3698b6393166228564d6aa09f004996",
		TargetSpacing:    60,
	})

	// RegtestParams: yerel geliştirme ve testler için en kolay hedef (powLimit'e yakın).
	// Yalnızca testler içindir: ilk ödül 50 KUANTBTC (mevcut tutar testleri bu ölçekte yazılı),
	// yarılanma 150 blokta bir ve rampa yok; testler dönem ve kuyruk geçişlerini (1350.
	// blok) kısa zincirde görebilsin. Coinbase olgunluğu 3 blok: testler sınırı ve olgunluğu
	// aşan reorg'ları kısa zincirde sınayabilsin. Hedef sabittir (NoRetarget); ASERT testleri
	// yeniden hedeflemeli bir kopya kullanır. Mainnet/testnet bundan etkilenmez.
	RegtestParams = regtestEmission(withEmission(&Params{
		Name:             "regtest",
		Bits:             0x200fffff,
		PowLimitBits:     0x200fffff,
		GenesisTimestamp: 1794096000, // 2026-11-08T00:00:00Z
		GenesisMessage:   "Q-BTC regtest genesis",
		GenesisNonce:     25,
		GenesisHash:      "6e39d104ec1abc4880af2570b710e2c6e076a7dd20f42fc1c3686bf5224362bc",
		TargetSpacing:    60,
	}))
)

func regtestEmission(p *Params) *Params {
	p.InitialSubsidy = 50 * Coin
	p.HalvingInterval = 150
	p.SlowStartBlocks = 0
	p.CoinbaseMaturity = 3
	p.ReorgAlarmDepth = 2
	p.NoRetarget = true
	return p
}

// ParamsByName komut satırındaki ağ adını parametrelere çevirir.
func ParamsByName(name string) (*Params, error) {
	for _, p := range []*Params{MainnetParams, TestnetParams, RegtestParams} {
		if p.Name == name {
			return p, nil
		}
	}
	return nil, fmt.Errorf("bilinmeyen ağ: %q (mainnet, testnet, regtest)", name)
}

// SigDomain imzaları bu ağa ve genesis'ine bağlayan alan etiketidir.
func (p *Params) SigDomain() (string, error) {
	if p == nil || p.GenesisHash == "" {
		return "", ErrNoGenesis
	}
	return sigTag + "|" + p.Name + "|" + p.GenesisHash, nil
}

// GenesisReceiver genesis coinbase'inin alıcısıdır: mesajın özetinden kurulmuş, biçimce geçerli
// bir hesap kimliği (tür baytı ‖ SHA-256(mesaj)). Bir açık anahtardan türetilmediği için onu
// harcayacak anahtar bilinmez; genesis tutarı da sıfırdır.
func (p *Params) GenesisReceiver() string {
	return crypto.AccountIDFromDigest(sha256.Sum256([]byte(p.GenesisMessage)))
}
