package crypto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// Bilinen yanıtlar bağımsız betikten (scripts/adres_vektor.py) alınmıştır; aynı değerler
// address/testdata/vectors.json dosyasındadır ve address paketinin sınamaları dosyanın tamamını
// bu işlevle karşılaştırır.
func TestAccountIDFromPublicKeyKAT(t *testing.T) {
	for _, c := range []struct {
		key  []byte
		want string
	}{
		{nil, "01fb5af45bce3b1ff54fd3ba1283037e24736d0fe509a221aeabfdaec407cb7504"},
		{[]byte{}, "01fb5af45bce3b1ff54fd3ba1283037e24736d0fe509a221aeabfdaec407cb7504"},
		{[]byte{0}, "010f55b58740c20c66cf50cebcec3843bad859e0824bccc9ba49de4412e1bab49b"},
		{make([]byte, 32), "014be4346d067587ea330aca4aa50c69d45383c4a1425691b4367f640c659048c0"},
	} {
		if got := AccountIDFromPublicKey(c.key); got != c.want {
			t.Errorf("AccountIDFromPublicKey(%x) = %s, beklenen %s", c.key, got, c.want)
		}
	}
}

// Kimlik kuralı burada elle yeniden kurulur: tür baytı ‖ SHA-256(00 00 00 0c ‖ "QBTC-ADDR-v1" ‖
// açık anahtar), küçük harf hex.
func TestAccountIDRule(t *testing.T) {
	if AccountIDSize != 33 || AccountIDLen != 66 || AccountTypeMLDSA65 != 0x01 {
		t.Fatalf("kimlik sabitleri değişmiş: %d bayt, %d karakter, tür %#02x", AccountIDSize, AccountIDLen, AccountTypeMLDSA65)
	}
	kp, err := GenerateQuantumKeys()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range [][]byte{kp.PublicKey, bytes.Repeat([]byte{0xa5}, PublicKeySize), []byte("kısa anahtar")} {
		pre := append([]byte{0, 0, 0, 12}, "QBTC-ADDR-v1"...)
		sum := sha256.Sum256(append(pre, key...))
		want := "01" + hex.EncodeToString(sum[:])
		got := AccountIDFromPublicKey(key)
		if got != want || len(got) != AccountIDLen || !IsValidAccountID(got) {
			t.Fatalf("kimlik %s, kuraldan hesaplanan %s", got, want)
		}
		// Etiketsiz özet (eski biçimin kuralı) ile aynı değildir: özet alan ayırıcı taşır.
		plain := sha256.Sum256(key)
		if got[2:] == hex.EncodeToString(plain[:]) || strings.Contains(got, hex.EncodeToString(plain[:20])) {
			t.Fatal("kimlik etiketsiz SHA-256(açık anahtar) ile aynı")
		}
		// Özet kısaltılmaz: açık anahtarın tek biti değişince kimlik değişir.
		other := append([]byte(nil), key...)
		other[len(other)-1] ^= 1
		if AccountIDFromPublicKey(other) == got {
			t.Fatal("farklı anahtar aynı kimliği verdi")
		}
	}
	if kp.AccountID != AccountIDFromPublicKey(kp.PublicKey) {
		t.Fatalf("anahtar çiftinin kimliği %s, açık anahtardan türetilen %s", kp.AccountID, AccountIDFromPublicKey(kp.PublicKey))
	}
}

func TestAccountIDFromDigest(t *testing.T) {
	var digest [sha256.Size]byte
	for i := range digest {
		digest[i] = byte(0xf0 + i)
	}
	id := AccountIDFromDigest(digest)
	if id != "01"+hex.EncodeToString(digest[:]) || !IsValidAccountID(id) {
		t.Fatalf("özetten kurulan kimlik %s", id)
	}
	// Çağıranın dizisi değişmez ve iki çağrı aynı sonucu verir.
	if again := AccountIDFromDigest(digest); again != id || digest[0] != 0xf0 {
		t.Fatalf("ikinci çağrı %s verdi", again)
	}
	if zero := AccountIDFromDigest([sha256.Size]byte{}); zero != "01"+strings.Repeat("00", 32) || !IsValidAccountID(zero) {
		t.Fatalf("sıfır özetin kimliği %s", zero)
	}
}

func TestIsValidAccountID(t *testing.T) {
	good := "01" + strings.Repeat("a1", 32)
	for id, want := range map[string]bool{
		good:                                 true,
		"01" + strings.Repeat("0", 64):       true,
		"01" + strings.Repeat("f", 64):       true,
		"01" + strings.Repeat("9", 64):       true,
		"01" + strings.Repeat("A1", 32):      false, // büyük harf kanonik değil
		"01" + strings.Repeat("a", 63):       false, // bir karakter kısa
		"01" + strings.Repeat("a", 65):       false, // bir karakter uzun
		"01" + strings.Repeat("a", 62):       false, // bir bayt kısa
		"01" + strings.Repeat("a", 66):       false, // bir bayt uzun
		"01" + strings.Repeat("g", 64):       false, // hex değil
		"01" + strings.Repeat("a", 63) + "G": false,
		"00" + strings.Repeat("a1", 32):      false, // bilinmeyen tür
		"02" + strings.Repeat("a1", 32):      false,
		"ff" + strings.Repeat("a1", 32):      false,
		"1" + strings.Repeat("a1", 32):       false,
		"0x01" + strings.Repeat("a", 62):     false,
		"0X" + strings.Repeat("a", 64):       false,
		strings.Repeat("a1", 32):             false, // tür baytı olmayan 64 hex (işlem kimliği gibi)
		strings.Repeat("a1", 33):             false, // 66 hex ama tür baytı yok
		"QBTC" + strings.Repeat("a", 40):     false, // eski biçim
		"QBTC" + strings.Repeat("a", 62):     false, // eski önek, yeni uzunluk
		"SYSTEM_REWARD":                      false, // coinbase göndereni hesap değildir
		"":                                   false,
		" " + good[1:]:                       false,
		good[:65] + " ":                      false,
		good[:65] + "\n":                     false,
		good + "\n":                          false,
		good[:64] + "０":                      false, // tam genişlikli rakam: 3 bayt, toplam 67
		good[:63] + "é1":                     false, // ASCII dışı bayt, toplam 66
		good[:65] + "\x00":                   false,
		"01" + strings.Repeat("a", 31) + "-" + strings.Repeat("a", 32): false,
		// Adres metni (üç ağ) hesap kimliği değildir; testnet ve regtest adresi 66 karakterdir.
		"kuant1q8a44azmeca3la206wap9qcr0cj8xmg0u5y6ygdw4076a3q8ed6sgg70aya":  false,
		"tkuant1q8a44azmeca3la206wap9qcr0cj8xmg0u5y6ygdw4076a3q8ed6sgt955km": false,
	} {
		if got := IsValidAccountID(id); got != want {
			t.Errorf("IsValidAccountID(%q) = %v, beklenen %v", id, got, want)
		}
	}
}
