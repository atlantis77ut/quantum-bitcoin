package wallet

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"quantum-bitcoin/address"
	"quantum-bitcoin/crypto"
)

// vector testdata/vectors.json'daki bir satırdır. Dosyayı scripts/cuzdan_vektor.py üretir ve
// denetler: tohum ve yedek kodu Python'ın standart kitaplığıyla, açık anahtar OpenSSL ile, hesap
// kimliği ve adres bağımsız adres betiğiyle (scripts/adres_vektor.py) hesaplanmıştır; buradaki
// hiçbir değer bu paketin kodundan çıkmamıştır.
type vector struct {
	Network      string `json:"network"`
	Index        uint32 `json:"index"`
	Master       string `json:"master"`
	Seed         string `json:"seed"`
	PublicKeySum string `json:"public_key_sha256"`
	AccountID    string `json:"account_id"`
	Address      string `json:"address"`
	RecoveryCode string `json:"recovery_code"`
}

func loadVectors(t *testing.T) []vector {
	t.Helper()
	data, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Comment string   `json:"comment"`
		Vectors []vector `json:"vectors"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // dosyaya eklenen ve burada okunmayan alan sınanmadan kalmasın
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Vectors) < 8 {
		t.Fatalf("%d vektör var, en az 8 bekleniyor", len(doc.Vectors))
	}
	return doc.Vectors
}

// Türetme formülü (ana sır → tohum → anahtar → hesap kimliği → adres) ve yedek kodu bağımsız
// vektörlere eşit olmalı: aynı yedek kodu bu sürümde de sonraki sürümlerde de aynı hesabı ve aynı
// adresi verir. Vektörlerin değişmesi, kâğıttaki kodların başka bir cüzdanı geri getirmesi demektir.
func TestDerivationVectors(t *testing.T) {
	networks := map[string]bool{}
	indexed := false
	for i, v := range loadVectors(t) {
		master, err := hex.DecodeString(v.Master)
		if err != nil || len(master) != MasterSize {
			t.Fatalf("vektör %d: ana sır çözülemedi: %v", i, err)
		}
		seed := accountSeed(master, v.Network, v.Index)
		if hex.EncodeToString(seed) != v.Seed {
			t.Errorf("vektör %d: tohum %x, beklenen %s", i, seed, v.Seed)
		}
		priv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seed)
		if err != nil {
			t.Fatalf("vektör %d: %v", i, err)
		}
		pub := priv.PublicKey().Bytes()
		if sum := sha256.Sum256(pub); hex.EncodeToString(sum[:]) != v.PublicKeySum {
			t.Errorf("vektör %d: açık anahtar özeti %x, beklenen %s", i, sum, v.PublicKeySum)
		}
		id := crypto.AccountIDFromPublicKey(pub)
		if id != v.AccountID {
			t.Errorf("vektör %d: hesap kimliği %s, beklenen %s", i, id, v.AccountID)
		}
		if addr, err := address.Encode(v.Network, id); err != nil || string(addr) != v.Address {
			t.Errorf("vektör %d: adres %s (%v), beklenen %s", i, addr, err, v.Address)
		}
		if back, err := address.Decode(v.Network, v.Address); err != nil || back != v.AccountID {
			t.Errorf("vektör %d: adres %s kimliğe çözülmedi: %q, %v", i, v.Address, back, err)
		}
		if code := EncodeRecovery(v.Network, master); code != v.RecoveryCode {
			t.Errorf("vektör %d: yedek kodu %q, beklenen %q", i, code, v.RecoveryCode)
		}
		network, decoded, err := DecodeRecovery(v.RecoveryCode)
		if err != nil || network != v.Network || !bytes.Equal(decoded, master) {
			t.Errorf("vektör %d: yedek kodu çözülemedi: %q %x, %v", i, network, decoded, err)
		}
		networks[v.Network] = true
		if v.Index != 0 {
			indexed = true
			continue
		}
		// Cüzdanın kendi yolu (KeyFromMaster) 0. sırayı kullanır ve aynı sonucu verir.
		k, err := KeyFromMaster(v.Network, master)
		if err != nil {
			t.Fatalf("vektör %d: %v", i, err)
		}
		if k.AccountID() != v.AccountID || string(k.Address()) != v.Address || k.Network() != v.Network || k.RecoveryCode() != v.RecoveryCode {
			t.Errorf("vektör %d: cüzdan %s %s %s, beklenen %s %s %s", i, k.Network(), k.AccountID(), k.Address(), v.Network, v.AccountID, v.Address)
		}
	}
	if !networks["testnet"] || !networks["regtest"] || !indexed {
		t.Fatalf("vektörler iki ağı ve sıfırdan farklı bir sırayı kapsamalı: %v, sıra %v", networks, indexed)
	}
}
