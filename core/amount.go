package core

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// AmountDecimals, KUANTBTC'nin ondalık basamak sayısıdır (Coin = 10^AmountDecimals).
const AmountDecimals = 8

// ErrBadAmountText ParseAmount'un kabul etmediği tutar yazımıdır.
var ErrBadAmountText = errors.New("geçersiz tutar yazımı")

// FormatAmount taban birim cinsinden tutarı "12.34000000" biçiminde KUANTBTC'ye çevirir.
// Kayan nokta kullanılmaz; math.MinInt64 dahil tüm int64 değerleri doğru biçimlenir.
func FormatAmount(v int64) string {
	sign := ""
	u := uint64(v)
	if v < 0 {
		sign = "-"
		u = -u // ikiye tümleyen: MinInt64 için de doğru mutlak değeri verir
	}
	return fmt.Sprintf("%s%d.%0*d", sign, u/uint64(Coin), AmountDecimals, u%uint64(Coin))
}

// ParseAmount "12.34" biçimindeki KUANTBTC tutarını taban birime çevirir (FormatAmount'un negatif
// olmayan çıktılarının tersi). Cüzdan ve araçlar içindir; uzlaşmada kullanılmaz. Kayan nokta
// kullanılmaz. Kabul edilen tek yazım: en az bir rakamlı tamsayı kısmı (baştaki fazladan sıfır
// olmadan), isteğe bağlı nokta ve ardından 1 ile AmountDecimals arası rakam. İşaret, boşluk,
// virgül, binlik ayırıcı, üs ve ASCII dışı rakam reddedilir; int64'e sığmayan tutar da.
// Sıfır geçerlidir (ücret sıfır olabilir); tutarın pozitifliği çağıranın denetimidir.
func ParseAmount(s string) (int64, error) {
	whole, frac, hasDot := strings.Cut(s, ".")
	if !isDigits(whole) || (len(whole) > 1 && whole[0] == '0') || (hasDot && (!isDigits(frac) || len(frac) > AmountDecimals)) {
		return 0, fmt.Errorf("%w: %q (örnek: 12.5; ondalık ayırıcı nokta, en çok %d ondalık basamak)", ErrBadAmountText, s, AmountDecimals)
	}
	w, err := strconv.ParseUint(whole, 10, 64)
	if err != nil || w > math.MaxInt64/uint64(Coin) {
		return 0, fmt.Errorf("%w: %q çok büyük", ErrBadAmountText, s)
	}
	f, err := strconv.ParseUint(frac+strings.Repeat("0", AmountDecimals-len(frac)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %q", ErrBadAmountText, s)
	}
	v := w*uint64(Coin) + f
	if v > math.MaxInt64 {
		return 0, fmt.Errorf("%w: %q çok büyük", ErrBadAmountText, s)
	}
	return int64(v), nil
}

// isDigits s'nin boş olmadığını ve yalnızca ASCII rakamlardan oluştuğunu söyler.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
