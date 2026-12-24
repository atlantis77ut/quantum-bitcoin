package crypto

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// Hesap kimliği bir hesabın zincirdeki adıdır ve uzlaşma verisidir: işlem gövdesine, imzalanan
// iletiye ve defter anahtarlarına bu dizge girer. Kimlik bir tür baytı ile 32 baytlık özetten
// oluşur ve 66 küçük harf hex karakterle yazılır:
//
//	kimlik = 0x01 ‖ SHA-256(field("QBTC-ADDR-v1") ‖ açık anahtar)
//
// field(x), x'in 4 baytlık büyük-endian uzunluğu ve ardından x'tir. Tür baytı hesabın nasıl
// harcandığını söyler; bugün tek tür vardır (AccountTypeMLDSA65). Yeni bir tür (başka bir imza
// şeması, çoklu imza) yeni bir bayt değeriyle gelir ve uzlaşma değişikliğidir. Özet kısaltılmaz
// (256 bit).
//
// Kimlikte ağ adı ve yazım denetimi yoktur; ikisi de adres metnindedir (address paketi). İnsanlar
// ve düğümün API'si kimliği değil adresi görür; kimlik zincirin içinde (blok, işlem, defter, P2P)
// dolaşır. core paketinde "address" adlı değişkenler ve "adres" diyen yorumlar hesap kimliğini
// kasteder.
const (
	// AccountTypeMLDSA65 ML-DSA-65 açık anahtarının özetiyle adlandırılan hesabın tür baytıdır.
	AccountTypeMLDSA65 byte = 0x01
	// AccountIDSize hesap kimliğinin bayt boyudur: tür baytı ve SHA-256 özeti.
	AccountIDSize = 1 + sha256.Size
	// AccountIDLen hesap kimliğinin zincirdeki yazımının (küçük harf hex) uzunluğudur.
	AccountIDLen = 2 * AccountIDSize

	// accountIDTag kimlik özetinin alan ayırıcı etiketidir.
	accountIDTag = "QBTC-ADDR-v1"
	// accountTypeHex tür baytının zincirdeki yazımıdır (kimliğin ilk iki karakteri).
	accountTypeHex = "01"
)

// AccountIDFromPublicKey açık anahtardan hesap kimliğini türetir.
func AccountIDFromPublicKey(publicKey []byte) string {
	h := sha256.New()
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(accountIDTag)))
	h.Write(n[:])
	h.Write([]byte(accountIDTag))
	h.Write(publicKey)
	id := make([]byte, 1, AccountIDSize)
	id[0] = AccountTypeMLDSA65
	return hex.EncodeToString(h.Sum(id))
}

// AccountIDFromDigest tür baytını hazır bir 32 baytlık özetin önüne koyar. Özet bir açık
// anahtardan AccountIDFromPublicKey kuralıyla türetilmediyse hesabı harcayacak anahtar
// bilinmez: genesis coinbase'inin alıcısı böyle kurulur (core.Params.GenesisReceiver).
func AccountIDFromDigest(digest [sha256.Size]byte) string {
	id := make([]byte, 1, AccountIDSize)
	id[0] = AccountTypeMLDSA65
	return hex.EncodeToString(append(id, digest[:]...))
}

// IsValidAccountID dizgenin kanonik bir hesap kimliği olup olmadığını söyler: 66 karakter,
// bilinen tür baytı, küçük harf hex. Kimliğe karşılık gelen bir anahtar olduğunu söylemez.
// Adres metni hesap kimliği değildir ve buradan geçmez.
func IsValidAccountID(id string) bool {
	if len(id) != AccountIDLen || id[:len(accountTypeHex)] != accountTypeHex {
		return false
	}
	for i := len(accountTypeHex); i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
