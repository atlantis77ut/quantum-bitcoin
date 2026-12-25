// Package payuri ödeme bağlantısını (kuantbtc:<adres>[?amount=<tutar>]) ayrıştırır ve üretir.
//
// Ödeme bağlantısı bir adresi ve isteğe bağlı bir tutarı tek bir metinde taşır: QR koduna konur,
// iletiyle gönderilir, cüzdana yapıştırılır. Adres gibi yalnızca metin katmanındadır; zincire
// yazılmaz ve uzlaşma kodu onu görmez (bu paket core'u kullanır, core bu paketi içe aktaramaz).
//
// Biçim (kullanıcı kararı 2026-12-25; docs/CUZDAN.md, ödeme bağlantısı):
//
//	bağlantı  = şema ":" adres [ "?" parametre *( "&" parametre ) ]
//	şema      = "kuantbtc"                 harf büyüklüğüne bakılmaz; bütün ağlarda aynıdır
//	adres     = ağın adresi                address paketi; tümü küçük ya da tümü büyük harf
//	parametre = "amount" "=" tutar         en çok bir kez
//	          | "opt-" ad "=" değer        yok sayılır; aynı ad en çok bir kez
//	tutar     = core.ParseAmount'un yazımı KUANTBTC; değeri sıfırdan büyük
//	ad        = [a-z0-9] [a-z0-9-]{0,31}
//	değer     = ( [A-Za-z0-9._~-] | "%" HEX HEX )*
//
// Ağı adresin öneki gösterir; şema ağa göre değişmez. Parametre adlarının harf büyüklüğüne
// bakılmaz. Yüzde kaçışı yalnızca opt- değerlerinde geçer ve çözülmez: şema, adres, "amount" adı
// ve tutar kaçışla yazılamaz, yani bir bağlantının iki ayrı okunuşu yoktur.
//
// Bağlantı not, etiket, açıklama ya da istek kimliği taşımaz: işlemlerde böyle bir alan yoktur
// (karar 2026-12-24) ve zincire yazılacakmış gibi görünen bir parametre ödeyeni yanıltırdı.
// Tanınmayan her parametre (memo, label, message, id, req-...) bağlantıyı geçersiz kılar; cüzdan
// parametreyi atıp ödemez. "opt-" ile başlayan adlar ileride eklenebilecek isteğe bağlı alanlara
// ayrılmıştır: bugün hiçbiri tanımlı değildir, hepsi yok sayılır ve sayıları Request.Ignored'da
// döner. Böylece ileride eklenen isteğe bağlı bir alan bu sürümü kullanan cüzdanları bozmaz.
//
// Ayrıştırma sırası sabittir (ilk hata döner): uzunluk, karakterler, şema, adres metninin biçimi,
// adresin çözülmesi, soldan sağa parametreler. Adresin çözülmesindeki ret address.ErrInvalid'dir
// (yazımı bozuk ya da başka ağa ait adres); öteki retler değildir. Hata iletileri girdinin
// kendisini taşımaz; tanınmayan parametrenin adı yalnızca harf, rakam ve tireden oluşuyorsa yazılır.
//
// Biçim deneyseldir (CheckNetwork): mainnet'te kabul edilmez ve üretilmez. Mainnet'e açılması
// cüzdanın mainnet kilidinden (wallet.CheckNetwork) ayrı bir karardır.
//
// Kurallar bağımsız bir Python betiğinde (scripts/odeme_baglantisi_vektor.py) yeniden yazılmıştır;
// betiğin ürettiği testdata/vectors.json bu paketin sınamalarının girdisidir.
package payuri

import (
	"errors"
	"fmt"
	"strings"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
)

const (
	// Scheme bağlantının şemasıdır. Bütün ağlarda aynıdır; ağı adresin öneki gösterir.
	Scheme = "kuantbtc"
	// MaxLen bir bağlantının en çok bayt uzunluğudur.
	MaxLen = 2048
	// AmountParam tutarı taşıyan parametrenin adıdır.
	AmountParam = "amount"
	// OptionalPrefix yok sayılan (isteğe bağlı) parametre adlarının önekidir.
	OptionalPrefix = "opt-"
	// OptionalNameMax opt- önekinden sonraki adın en çok uzunluğudur.
	OptionalNameMax = 32
)

var (
	// ErrInvalid metin bir ödeme bağlantısı olarak kabul edilmediğinde döner. Ret adresin
	// çözülmesinden geliyorsa hata ayrıca address.ErrInvalid'dir.
	ErrInvalid = errors.New("geçersiz ödeme bağlantısı")
	// ErrUnknownParameter bağlantı tanınmayan bir parametre taşıdığında ErrInvalid ile birlikte döner.
	ErrUnknownParameter = errors.New("tanınmayan parametre")
	// ErrMainnetClosed mainnet için bağlantı ayrıştırılmak ya da üretilmek istendiğinde döner.
	ErrMainnetClosed = errors.New("ödeme bağlantısı mainnet'te kapalı: biçim deneysel ve lansmana kadar değişebilir")
)

// amountHelp geçersiz tutarın iletisidir. core.ParseAmount'un hatası sarılmaz: o hata girdiyi yazar.
const amountHelp = "tutar geçerli değil: ondalık ayırıcı nokta, en çok 8 ondalık basamak, en çok 92233720368.54775807; " +
	"işaret, boşluk, üs ve kaçış olmaz (örnek: amount=12.5)"

// unknownHelp tanınmayan parametrenin iletisinin sonudur.
const unknownHelp = "KuantBTC işlemleri not, etiket ya da ödeme kimliği taşımaz; parametre atılıp ödeme yapılmaz. " +
	"Adresi elle kopyalayıp ödemeyin: alıcı ödemenizi bu bilgi olmadan ayırt edemeyebilir. Alıcıdan parametresiz bir bağlantı ya da adres isteyin"

// Request ayrıştırılmış bir ödeme bağlantısıdır.
type Request struct {
	// Address alıcının adresidir: kanonik (küçük harfli) yazımıyla, bağlantının ayrıştırıldığı ağda.
	Address address.Address
	// AccountID adresin gösterdiği hesap kimliğidir (işleme yazılan ad).
	AccountID string
	// Amount taban birim cinsinden tutardır; bağlantı tutar taşımıyorsa sıfırdır (bağlantıdaki
	// tutar sıfır olamaz).
	Amount int64
	// Ignored yok sayılan opt- parametrelerinin sayısıdır.
	Ignored int
}

// CheckNetwork ağın ödeme bağlantısına açık olduğunu denetler. Mainnet bilerek kapalıdır (kullanıcı
// kararı 2026-12-25): biçim deneyseldir ve mainnet'e açılması için şema adı üzerine marka vekili
// görüşünün alınmış, bağlantının ve QR yazımının Android ve iOS'ta kamera ve tarayıcıyla denenmiş
// olması gerekir. Bu, cüzdanın mainnet kilidinden (wallet.CheckNetwork) ayrı bir karardır: o kilit
// kalkarken bu şartlar sağlanmadıysa mainnet buraya eklenmez. Mainnet buraya eklendiği an biçim donar.
func CheckNetwork(network string) error {
	switch network {
	case "testnet", "regtest":
		return nil
	case "mainnet":
		return ErrMainnetClosed
	}
	return fmt.Errorf("%w: %q", address.ErrUnknownNetwork, network)
}

// Parse text'i network ağının ödeme bağlantısı olarak ayrıştırır. Metin olduğu gibi denetlenir:
// baştaki ya da sondaki boşluk dahil hiçbir sapma kabul edilmez. Her ret ErrInvalid'dir; ret adresten
// geliyorsa (yazım hatası, başka ağın adresi) ayrıca address.ErrInvalid'dir. Ağ bağlantıya kapalıysa
// (CheckNetwork) metne bakılmaz.
func Parse(network, text string) (Request, error) {
	if err := CheckNetwork(network); err != nil {
		return Request{}, err
	}
	return parse(network, text)
}

// Format to adresine ödeme için kanonik bağlantıyı üretir: şema ve adres küçük harf, tutar en kısa
// yazımıyla. amount sıfırsa bağlantı tutar taşımaz; negatif olamaz.
func Format(network string, to address.Address, amount int64) (string, error) {
	if err := CheckNetwork(network); err != nil {
		return "", err
	}
	return format(network, to, amount, false)
}

// FormatQR bağlantının QR koduna konacak yazımını üretir: şema küçük, adres büyük harf. Adres büyük
// yazılır, çünkü QR'ın alfasayısal kipi yalnızca büyük harf taşır ve kod küçülür; şema küçük kalır,
// çünkü Android'in amaç süzgeci şemayı harf büyüklüğüne bakarak eşler ve tarayıcılar yalnızca şemayı
// küçültür. İki yazım da aynı bağlantıdır: Parse ikisini de aynı Request'e çözer.
func FormatQR(network string, to address.Address, amount int64) (string, error) {
	if err := CheckNetwork(network); err != nil {
		return "", err
	}
	return format(network, to, amount, true)
}

// invalid ErrInvalid'i nedenle birlikte döndürür. Neden sabit bir metindir; girdiyi taşımaz.
func invalid(why string) error {
	return fmt.Errorf("%w: %s", ErrInvalid, why)
}

// parse Parse'ın ağ kilidinden bağımsız gövdesidir: adres öneki tanımlı her ağda çalışır. Vektörler
// mainnet yazımını da bununla sabitler.
func parse(network, text string) (Request, error) {
	if _, err := address.Prefix(network); err != nil {
		return Request{}, err
	}
	switch {
	case text == "":
		return Request{}, invalid("metin boş")
	case len(text) > MaxLen:
		return Request{}, invalid(fmt.Sprintf("metin %d bayttan uzun", MaxLen))
	}
	for i := 0; i < len(text); i++ {
		if text[i] < 0x21 || text[i] > 0x7e {
			return Request{}, invalid("metinde boşluk, satır sonu ya da ASCII dışı bir karakter var")
		}
	}
	// Şema ilk ":" işaretine, adres metni ondan sonraki ilk "?" işaretine kadardır.
	scheme, rest, found := strings.Cut(text, ":")
	if !found || lowerASCII(scheme) != Scheme {
		return Request{}, invalid(`metin "` + Scheme + `:" ile başlamıyor`)
	}
	addrText, query, hasQuery := strings.Cut(rest, "?")
	if !isAlnum(addrText) {
		return Request{}, invalid(`şemadan hemen sonra adres gelmiyor ("//" ya da başka bir ayırıcı olmaz)`)
	}
	id, err := address.Decode(network, addrText)
	if err != nil {
		return Request{}, fmt.Errorf("%w: alıcı adresi: %w", ErrInvalid, err)
	}
	addr, err := address.Encode(network, id)
	if err != nil {
		return Request{}, fmt.Errorf("%w: alıcı adresi: %w: %w", ErrInvalid, address.ErrInvalid, err)
	}
	req := Request{Address: addr, AccountID: id}
	if !hasQuery {
		return req, nil
	}
	seen := make(map[string]bool)
	for _, part := range strings.Split(query, "&") {
		if part == "" {
			return Request{}, invalid(`sorguda boş parametre var (sonda "?" ya da fazladan "&")`)
		}
		name, value, found := strings.Cut(part, "=")
		if !found {
			return Request{}, invalid("parametre ad=değer biçiminde değil")
		}
		name = lowerASCII(name)
		switch {
		case name == AmountParam:
			if seen[name] {
				return Request{}, invalid("amount parametresi birden çok kez verilmiş")
			}
			amount, err := core.ParseAmount(value)
			if err != nil {
				return Request{}, invalid(amountHelp)
			}
			if amount == 0 {
				return Request{}, invalid("tutar sıfır olamaz (tutar belirtmeyen bağlantı amount parametresi taşımaz)")
			}
			req.Amount = amount
		case isOptionalName(name):
			if seen[name] {
				return Request{}, invalid("aynı opt- parametresi birden çok kez verilmiş")
			}
			if !isOptionalValue(value) {
				return Request{}, invalid("opt- parametresinin değeri geçersiz (harf, rakam, - . _ ~ ve %HH kaçışı olabilir)")
			}
			req.Ignored++
		default:
			return Request{}, unknownParameter(name)
		}
		seen[name] = true
	}
	return req, nil
}

// format Format ve FormatQR'ın ağ kilidinden bağımsız gövdesidir. Üretilen metin yeniden ayrıştırılır:
// üretici ile ayrıştırıcı ayrışırsa bağlantı verilmez, yanlış alıcıyı ya da tutarı göstermez.
func format(network string, to address.Address, amount int64, qr bool) (string, error) {
	id, err := address.Decode(network, string(to))
	if err != nil {
		return "", fmt.Errorf("ödeme bağlantısı üretilemedi: alıcı adresi: %w", err)
	}
	addr, err := address.Encode(network, id)
	if err != nil {
		return "", fmt.Errorf("ödeme bağlantısı üretilemedi: alıcı adresi: %w", err)
	}
	if amount < 0 {
		return "", errors.New("ödeme bağlantısı üretilemedi: tutar negatif olamaz")
	}
	text := string(addr)
	if qr {
		text = strings.ToUpper(text)
	}
	link := Scheme + ":" + text
	if amount > 0 {
		link += "?" + AmountParam + "=" + shortAmount(amount)
	}
	back, err := parse(network, link)
	if err != nil || back.Address != addr || back.AccountID != id || back.Amount != amount || back.Ignored != 0 {
		return "", errors.New("ödeme bağlantısı üretilemedi: üretilen metin ayrıştırılınca aynı alıcıyı ve tutarı vermiyor")
	}
	return link, nil
}

// shortAmount tutarın bağlantıya yazılan en kısa yazımıdır: ondalık kısmın sonundaki sıfırlar,
// ondalık kısım kalmadıysa nokta da atılır (1250000000 -> "12.5", 1000000000 -> "10"). Yalnızca
// noktanın sağındaki sıfırlar atılır: core.FormatAmount her zaman nokta ve sekiz basamak yazar.
func shortAmount(v int64) string {
	return strings.TrimSuffix(strings.TrimRight(core.FormatAmount(v), "0"), ".")
}

// unknownParameter tanınmayan parametrenin hatasıdır. Ad başkasının yazdığı metindir: yalnızca harf,
// rakam ve tireden oluşan kısa bir adsa yazılır.
func unknownParameter(name string) error {
	shown := ""
	if isPlainName(name) {
		shown = " (" + name + ")"
	}
	return fmt.Errorf("%w: %w%s. %s", ErrInvalid, ErrUnknownParameter, shown, unknownHelp)
}

// lowerASCII yalnızca A-Z harflerini küçültür. strings.ToLower ve strings.EqualFold kullanılmaz:
// Unicode'un harf eşlemesi ASCII dışı karakterleri ASCII harflere indirger (U+212A Kelvin işareti "k"
// olur) ve şema ile parametre adı karşılaştırması ASCII dışı bir metni kabul ederdi.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// isAlnum s'nin boş olmadığını ve yalnızca ASCII harf ve rakamlardan oluştuğunu söyler.
func isAlnum(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
			return false
		}
	}
	return true
}

// isNameChar küçük harfe çevrilmiş bir parametre adında geçebilen karakterdir (tire dışında).
func isNameChar(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'z'
}

// isPlainName adın iletide yazılabilecek kadar yalın olduğunu söyler: 1-32 küçük harf, rakam ya da tire.
func isPlainName(name string) bool {
	if len(name) < 1 || len(name) > OptionalNameMax {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isNameChar(name[i]) && name[i] != '-' {
			return false
		}
	}
	return true
}

// isOptionalName küçük harfe çevrilmiş adın yok sayılan bir parametrenin adı olduğunu söyler: "opt-"
// öneki ve ardından harf ya da rakamla başlayan, harf, rakam ve tireden oluşan 1-32 karakter.
func isOptionalName(name string) bool {
	rest, found := strings.CutPrefix(name, OptionalPrefix)
	if !found || len(rest) < 1 || len(rest) > OptionalNameMax || !isNameChar(rest[0]) {
		return false
	}
	for i := 1; i < len(rest); i++ {
		if !isNameChar(rest[i]) && rest[i] != '-' {
			return false
		}
	}
	return true
}

// isOptionalValue yok sayılan parametrenin değerinin yazımını denetler: ayrılmamış karakterler
// (harf, rakam, - . _ ~) ve %HH kaçışları. Değer boş olabilir; kaçışlar çözülmez.
func isOptionalValue(value string) bool {
	for i := 0; i < len(value); {
		c := value[i]
		switch {
		case '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '-' || c == '.' || c == '_' || c == '~':
			i++
		case c == '%' && i+2 < len(value) && isHex(value[i+1]) && isHex(value[i+2]):
			i += 3
		default:
			return false
		}
	}
	return true
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
