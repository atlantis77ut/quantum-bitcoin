package address

import (
	"errors"
	"strings"
)

// Bech32m (BIP-350) kodlaması: adres metninin (address.go) alfabesi ve sağlaması. Bir dizge üç
// parçadır: görünen önek, ayırıcı "1" ve 32 harflik alfabeyle yazılmış veri; verinin son altı
// karakteri önek ile verinin tamamı üzerinden hesaplanan sağlamadır. Sağlama, dört karaktere
// kadar her yazım hatasını yakalar; daha çok hatayı gözden kaçırma olasılığı milyarda birin
// altındadır. Alfabede karıştırılan harfler (1, b, i, o) yoktur.
//
// Buradaki kodlayıcı ve çözücü geneldir (BIP-350'nin vektörleriyle sınanır); hesap kimliğinin
// nasıl paketlendiği, hangi önekin hangi ağa ait olduğu ve uzunluk kuralları address.go'dadır.
// Bitcoin'in segwit adres düzeni (sürüm hanesi + program) kullanılmaz.
const (
	bech32Charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
	// bech32mConst sağlamanın Bech32m sabitidir (Bech32'de 1).
	bech32mConst = 0x2bc830a3
	// bech32ChecksumLen sağlamanın karakter sayısıdır.
	bech32ChecksumLen = 6
	// bech32MaxLen bir dizgenin en çok uzunluğudur: sağlamanın hata yakalama güvencesi bu
	// uzunluğa kadar geçerlidir.
	bech32MaxLen = 90
)

var (
	errBech32Length    = errors.New("uzunluk beklenenden farklı")
	errBech32Char      = errors.New("adres alfabesinde olmayan karakter (adreslerde b, i, o harfleri ve ayırıcı dışında 1 rakamı bulunmaz)")
	errBech32MixedCase = errors.New("büyük ve küçük harf karışık")
	errBech32Separator = errors.New("önek ya da ayırıcı yok")
	errBech32Checksum  = errors.New("yazım denetimi (sağlama) tutmuyor")
	errBech32Padding   = errors.New("dolgu bitleri geçersiz")
)

var bech32Generator = [5]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}

// bech32Rev alfabedeki her karakterin 5 bitlik değeridir; alfabede olmayan baytlar için -1.
var bech32Rev = func() (rev [128]int8) {
	for i := range rev {
		rev[i] = -1
	}
	for i := 0; i < len(bech32Charset); i++ {
		rev[bech32Charset[i]] = int8(i)
	}
	return rev
}()

func bech32PolymodStep(chk uint32, v byte) uint32 {
	top := chk >> 25
	chk = (chk&0x1ffffff)<<5 ^ uint32(v)
	for i, g := range bech32Generator {
		if top>>uint(i)&1 == 1 {
			chk ^= g
		}
	}
	return chk
}

// bech32Polymod sağlama çokterimini önek (BIP-173'teki açılımıyla) ve 5 bitlik değerler üzerinden
// hesaplar.
func bech32Polymod(hrp string, values []byte) uint32 {
	chk := uint32(1)
	for i := 0; i < len(hrp); i++ {
		chk = bech32PolymodStep(chk, hrp[i]>>5)
	}
	chk = bech32PolymodStep(chk, 0)
	for i := 0; i < len(hrp); i++ {
		chk = bech32PolymodStep(chk, hrp[i]&31)
	}
	for _, v := range values {
		chk = bech32PolymodStep(chk, v)
	}
	return chk
}

// bech32mEncode öneki ve 5 bitlik değerleri sağlamasıyla birlikte yazar. Önek küçük harfli
// yazdırılabilir ASCII olmalıdır; çıktı hep küçük harflidir.
func bech32mEncode(hrp string, values []byte) (string, error) {
	if len(hrp) < 1 || len(hrp)+1+len(values)+bech32ChecksumLen > bech32MaxLen {
		return "", errBech32Length
	}
	for i := 0; i < len(hrp); i++ {
		if c := hrp[i]; c < 33 || c > 126 || (c >= 'A' && c <= 'Z') {
			return "", errBech32Char
		}
	}
	padded := make([]byte, len(values), len(values)+bech32ChecksumLen)
	for i, v := range values {
		if v > 31 {
			return "", errBech32Char
		}
		padded[i] = v
	}
	padded = append(padded, 0, 0, 0, 0, 0, 0)
	mod := bech32Polymod(hrp, padded) ^ bech32mConst
	var b strings.Builder
	b.Grow(len(hrp) + 1 + len(padded))
	b.WriteString(hrp)
	b.WriteByte('1')
	for _, v := range values {
		b.WriteByte(bech32Charset[v])
	}
	for i := 0; i < bech32ChecksumLen; i++ {
		b.WriteByte(bech32Charset[mod>>uint(5*(bech32ChecksumLen-1-i))&31])
	}
	return b.String(), nil
}

// bech32mDecode dizgeyi öneke ve 5 bitlik değerlere (sağlama hariç) çözer. Tümü küçük ya da tümü
// büyük harfli dizge kabul edilir, karışık harf reddedilir; dönen önek hep küçük harflidir.
func bech32mDecode(s string) (hrp string, values []byte, err error) {
	if len(s) > bech32MaxLen {
		return "", nil, errBech32Length
	}
	var lower, upper bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c < 33 || c > 126:
			return "", nil, errBech32Char
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		}
	}
	if lower && upper {
		return "", nil, errBech32MixedCase
	}
	if upper {
		s = strings.ToLower(s) // yalnızca ASCII: yukarıda denetlendi
	}
	// Ayırıcı son "1"dir: alfabede "1" yoktur, önekte olabilir.
	pos := strings.LastIndexByte(s, '1')
	if pos < 1 {
		return "", nil, errBech32Separator
	}
	if len(s)-pos-1 < bech32ChecksumLen {
		return "", nil, errBech32Length
	}
	hrp = s[:pos]
	values = make([]byte, len(s)-pos-1)
	for i := range values {
		v := bech32Rev[s[pos+1+i]]
		if v < 0 {
			return "", nil, errBech32Char
		}
		values[i] = byte(v)
	}
	if bech32Polymod(hrp, values) != bech32mConst {
		return "", nil, errBech32Checksum
	}
	return hrp, values[:len(values)-bech32ChecksumLen], nil
}

// toBase32 baytları 5 bitlik değerlere çevirir; son değer gerekirse sıfır bitle doldurulur.
func toBase32(data []byte) []byte {
	out := make([]byte, 0, (len(data)*8+4)/5)
	var acc uint32
	var bits uint
	for _, b := range data {
		acc = acc<<8 | uint32(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out = append(out, byte(acc>>bits&31))
		}
	}
	if bits > 0 {
		out = append(out, byte(acc<<(5-bits)&31))
	}
	return out
}

// fromBase32 5 bitlik değerleri baytlara çevirir. Dolgu 5 bitten kısa ve sıfır olmalıdır: aynı
// baytların tek bir yazımı vardır.
func fromBase32(values []byte) ([]byte, error) {
	out := make([]byte, 0, len(values)*5/8)
	var acc uint32
	var bits uint
	for _, v := range values {
		acc = acc<<5 | uint32(v)
		bits += 5
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(acc>>bits))
		}
	}
	if bits >= 5 || acc&(1<<bits-1) != 0 {
		return nil, errBech32Padding
	}
	return out, nil
}
