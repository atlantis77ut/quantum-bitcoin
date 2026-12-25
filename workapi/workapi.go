// Package workapi düğümün kazım arayüzünün (network.MiningAPI) istek ve yanıt türleridir: düğüm bir
// işi bu türlerle verir, havuz sunucusu (pool paketi) bu türlerle okur ve bulunan bloğu gönderir.
// Arayüzün davranışı ve güvenlik sınırları: docs/HAVUZ.md.
package workapi

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

// Arayüzün yolları.
const (
	PathWork   = "/work"   // GET ?known=<iş kimliği>: iş known'dan farklı olana kadar bekletilir
	PathSubmit = "/submit" // POST Submit
)

// Work kazılacak iştir. Blok gövdesi düğümde kalır: başlık gövdeyi Merkle köküyle bağlar.
type Work struct {
	ID          string `json:"id"`           // işin kimliği; Submit'te aynen geri verilir
	Network     string `json:"network"`      // ağın adı
	GenesisHash string `json:"genesis_hash"` // ağın genesis özeti
	Address     string `json:"address"`      // ödülün gideceği adres
	Height      int64  `json:"height"`       // bloğun yüksekliği (başlıktakiyle aynı)
	Header      string `json:"header"`       // 96 baytlık başlık, nonce alanı sıfır (192 küçük harf hex)
	TxCount     int    `json:"tx_count"`     // coinbase dahil işlem sayısı
	Reward      int64  `json:"reward"`       // coinbase tutarı: ödül + ücretler, taban birim
}

// Submit bulunan nonce'tur.
type Submit struct {
	ID    string `json:"id"`
	Nonce string `json:"nonce"` // 16 küçük harf hex
}

// Result zincire eklenen bloktur.
type Result struct {
	Hash   string `json:"hash"`
	Height int64  `json:"height"`
}

const (
	minTokenLen = 32
	maxTokenLen = 256
)

// ErrToken erişim anahtarı dosyası kullanılamaz.
var ErrToken = errors.New("erişim anahtarı dosyası kullanılamaz")

// ReadToken erişim anahtarını dosyadan okur; baştaki ve sondaki boşluklar atılır. Anahtar 32–256
// yazdırılabilir ASCII karakterdir. Unix'te dosya sahibi ve grubu dışındakilere açıksa reddedilir.
// Hata metni anahtarı içermez.
func ReadToken(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrToken, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrToken, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s olağan bir dosya değil", ErrToken, path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o007 != 0 {
		return "", fmt.Errorf("%w: %s herkese açık (izinler %#o); chmod 600 ile kapatın", ErrToken, path, info.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, 4<<10))
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrToken, err)
	}
	token := strings.TrimSpace(string(data))
	if err := CheckToken(token); err != nil {
		return "", err
	}
	return token, nil
}

// CheckToken anahtarın biçimini denetler.
func CheckToken(token string) error {
	if len(token) < minTokenLen || len(token) > maxTokenLen {
		return fmt.Errorf("%w: anahtar %d–%d karakter olmalı (örnek: openssl rand -hex 32)", ErrToken, minTokenLen, maxTokenLen)
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= ' ' || token[i] > '~' {
			return fmt.Errorf("%w: anahtarda boşluk ya da ASCII dışı karakter var", ErrToken)
		}
	}
	return nil
}
