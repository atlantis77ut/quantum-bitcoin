package wallet

import (
	"bytes"
	"errors"
	"fmt"
)

// MinPasswordLen yeni bir cüzdan parolasının en az uzunluğudur. Dosyayı ele geçiren biri parolayı
// çevrimdışı ve sınırsız deneyebilir; Argon2id yalnızca her denemeyi pahalılaştırır.
const MinPasswordLen = 12

var ErrBadPassword = errors.New("parola kurala uymuyor")

// CheckNewPassword yeni cüzdan parolasının kuralını denetler: en az MinPasswordLen karakter ve
// yalnızca yazdırılabilir ASCII (boşluk dahil). ASCII dışı harfler (ç, ğ, ı, ö, ş, ü dahil)
// klavye düzenine, terminalin kodlamasına ve Unicode biçimine göre farklı baytlara dönüşebilir;
// o zaman doğru yazılan parola dosyayı açmaz. Kural yalnızca yeni parolaya uygulanır: dosya
// biçimi parolayı bayt dizisi olarak alır, kural sonradan gevşetilebilir.
func CheckNewPassword(password []byte) error {
	if len(password) < MinPasswordLen {
		return fmt.Errorf("%w: en az %d karakter olmalı", ErrBadPassword, MinPasswordLen)
	}
	if !printableASCII(password) {
		return fmt.Errorf("%w: yalnızca İngilizce harf, rakam, noktalama ve boşluk kullanılabilir (ç, ğ, ı, ö, ş, ü olmaz)", ErrBadPassword)
	}
	return nil
}

// PasswordFromFile parola dosyasının içeriğinden parolayı çıkarır: sondaki tek satır sonu (LF ya
// da CRLF) atılır. Kalan içerik boşsa ya da yazdırılabilir ASCII dışında bir bayt taşıyorsa
// (BOM, sekme, ikinci satır) reddedilir: bu cüzdanın kabul ettiği hiçbir parola öyle bir bayt
// taşımaz, yani dosya yanlış hazırlanmıştır.
func PasswordFromFile(data []byte) ([]byte, error) {
	data = bytes.TrimSuffix(data, []byte("\n"))
	data = bytes.TrimSuffix(data, []byte("\r"))
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: parola dosyası boş", ErrBadPassword)
	}
	if !printableASCII(data) {
		return nil, fmt.Errorf("%w: parola dosyası tek satır yazdırılabilir ASCII olmalı (BOM, sekme ya da ikinci satır olmamalı)", ErrBadPassword)
	}
	return data, nil
}

// printableASCII b'nin yalnızca 0x20–0x7E aralığındaki baytlardan oluştuğunu söyler.
func printableASCII(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}
