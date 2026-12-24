// Package address hesap kimliğini (crypto/account.go) insanların gördüğü adres metnine çevirir ve
// adres metnini hesap kimliğine çözer.
//
// Adres yalnızca metin katmanındadır: cüzdan, düğümün HTTP API'si ve -mine seçeneği adres gösterir
// ve adres kabul eder. Zincire (işlem gövdesi, imza, defter, P2P iletileri) adres yazılmaz; orada
// hesap kimliği dolaşır. Bu yüzden uzlaşma kodu (core paketi) bu paketi kullanmaz ve Bech32m'i,
// ağ öneklerini görmez; core/addressdep_test.go bunu denetler.
//
// Kurallar bağımsız bir Python betiğinde (scripts/adres_vektor.py) yeniden yazılmıştır; betiğin
// ürettiği testdata/vectors.json bu paketin sınamalarının girdisidir.
package address

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"quantum-bitcoin/crypto"
)

// Address bir hesabın belli bir ağ için yazılmış adres metnidir. Hesap kimliğinin 33 baytı (tür
// baytı ve özet), ağın önekiyle birlikte Bech32m (bech32m.go) ile yazılır:
//
//	adres = Bech32m(ağ öneki, tür baytı ‖ özet)
//
// Mainnet adresi "kuant1" ile başlar ve 65 karakterdir; testnet ("tkuant1") ve regtest ("rkuant1")
// adresleri 66 karakterdir. Önek ağı gösterir ve sağlamaya dahildir: bir ağın adresi başka bir
// ağda çözülmez. Sağlama yazım hatalarını yakalar; geçerli ama yanlış bir adresi (başka birinin
// adresi, panodaki adresi değiştiren zararlı yazılım) yakalamaz.
//
// Ayrı bir türdür: hesap kimliği (string) beklenen yere adres, adres beklenen yere kimlik
// verilirse derleyici durdurur. Değerini yalnızca Encode üretir; dışarıdan gelen metin (komut
// satırı, API girdisi, dosya) string olarak kalır ve Decode'dan geçer.
type Address string

var (
	// ErrInvalid adres metni çözülemediğinde döner: yazım hatası, başka bir biçim ya da başka bir
	// ağın adresi.
	ErrInvalid = errors.New("geçersiz adres")
	// ErrWrongNetwork metin başka bir ağın geçerli adresiyse ErrInvalid ile birlikte döner.
	ErrWrongNetwork = errors.New("adres başka bir ağa ait")
	// ErrUnknownNetwork adres öneki tanımlı olmayan bir ağ adı verildiğinde döner.
	ErrUnknownNetwork = errors.New("adres öneki tanımlı olmayan ağ")
	// ErrAccountID adrese çevrilmek istenen dizge kanonik bir hesap kimliği değilse döner.
	ErrAccountID = errors.New("geçersiz hesap kimliği")
)

// prefixes ağ adından (core.Params.Name) adresin görünen önekine. Testnet ve regtest önekleri
// mainnet önekinden tek harf uzaktadır; ayrımı sağlama yapar, çünkü önek sağlamaya dahildir: bir
// adresin başına harf eklemek ya da baştaki harfi silmek sağlamayı bozar.
var prefixes = map[string]string{
	"mainnet": "kuant",
	"testnet": "tkuant",
	"regtest": "rkuant",
}

// Prefix ağın adres önekini döndürür.
func Prefix(network string) (string, error) {
	p, ok := prefixes[network]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownNetwork, network)
	}
	return p, nil
}

// Encode hesap kimliğini network ağının adres metnine çevirir.
func Encode(network, accountID string) (Address, error) {
	prefix, err := Prefix(network)
	if err != nil {
		return "", err
	}
	if !crypto.IsValidAccountID(accountID) {
		return "", ErrAccountID
	}
	raw, err := hex.DecodeString(accountID)
	if err != nil {
		return "", ErrAccountID
	}
	text, err := bech32mEncode(prefix, toBase32(raw))
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrAccountID, err)
	}
	return Address(text), nil
}

// networkOf önekin hangi ağa ait olduğunu söyler.
func networkOf(prefix string) (string, bool) {
	for name, p := range prefixes {
		if p == prefix {
			return name, true
		}
	}
	return "", false
}

// Decode network ağının adres metnini hesap kimliğine çözer. Metin tümü küçük ya da tümü büyük
// harfli olabilir; baştaki ya da sondaki boşluk dahil başka hiçbir sapma kabul edilmez. Her ret
// ErrInvalid'dir; metin başka bir ağın geçerli adresiyse (yalnızca öneki değil, tamamı) ayrıca
// ErrWrongNetwork'tür. Hata iletisi girdinin kendisini içermez. Ağ adı tanınmıyorsa hata
// ErrUnknownNetwork'tür ve ErrInvalid değildir: o çağıranın hatasıdır, adresin değil.
func Decode(network, text string) (string, error) {
	want, err := Prefix(network)
	if err != nil {
		return "", err
	}
	prefix, values, err := bech32mDecode(text)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	owner, known := networkOf(prefix)
	if !known {
		return "", fmt.Errorf("%w: önek tanınmıyor, beklenen %s", ErrInvalid, want)
	}
	raw, err := fromBase32(values)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if len(raw) != crypto.AccountIDSize {
		return "", fmt.Errorf("%w: %w", ErrInvalid, errBech32Length)
	}
	if raw[0] != crypto.AccountTypeMLDSA65 {
		return "", fmt.Errorf("%w: bilinmeyen hesap türü %#02x", ErrInvalid, raw[0])
	}
	id := hex.EncodeToString(raw)
	// Kuşak ve askı: kabul edilen her metin, kimliğinden yeniden üretilen metnin kendisidir (harf
	// büyüklüğü dışında). Çözücü ile kodlayıcı ayrışırsa adres reddedilir, yanlış hesaba gitmez.
	again, err := Encode(owner, id)
	if err != nil || string(again) != strings.ToLower(text) {
		return "", fmt.Errorf("%w: yeniden yazılan adres girdiyle aynı değil", ErrInvalid)
	}
	if owner != network {
		return "", fmt.Errorf("%w: %w: %s adresi (önek %s), beklenen ağ %s (önek %s)",
			ErrInvalid, ErrWrongNetwork, owner, prefix, network, want)
	}
	return id, nil
}
