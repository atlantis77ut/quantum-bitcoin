package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

// Bağımsız test vektörleri (Python hashlib ile transaction.go'daki düzen yorumundan, Go
// kodundan ayrı yazıldı; aynı betik eski v2 genesis'ini de birebir üretti). Gönderen ve alıcı
// hesap kimliğidir (66 hex); değerler adres biçimi değişikliğinde (2026-12-24) aynı hesapla
// yeniden üretildi. Tanık yolunu
// (açık anahtar ve imzanın uzunluk önekleri ve sırası), v5 imza mesajını ve coinbase taahhüt
// yuvasının içeriğini sabitler: genesis vektörleri yalnızca boş tanıklı, sıfır taahhütlü
// coinbase'i kapsar.
func TestTxIDVectors(t *testing.T) {
	tx := Transaction{
		Sender: "01" + hexRepeat("11", 32), Receiver: "01" + hexRepeat("22", 32),
		Amount: 100_000_000, Fee: 1000, ExpiryHeight: 500, Nonce: 7,
		PublicKey: bytes.Repeat([]byte{1}, 1952), Signature: bytes.Repeat([]byte{2}, 3309),
	}
	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s %s, beklenen %s", name, got, want)
		}
	}
	bh, wh := tx.bodyHash(), tx.witnessHash()
	check("gövde özeti", hex.EncodeToString(bh[:]), "3daf7f9ba17afdc8d284b52d6d54cebef572ba41b8f8c1e9c2820c21b4aca553")
	check("tanık özeti", hex.EncodeToString(wh[:]), "32622eed00a269bafcaba302f679c97f8b1c25629b834218eca8f28a2114374a")
	check("kimlik", tx.ID(), "e76739edfbd2770e9314027046e7b788299d2b69e152ea5e24255673bc0cf434")
	dom, err := TestnetParams.SigDomain()
	if err != nil {
		t.Fatal(err)
	}
	// İmza alanı ağın genesis özetini taşır (QBTC-SIG-v5|testnet|özet): testnet genesis'i yeniden
	// kazıldığında bu değer de değişir. Değer aynı bağımsız hesabın yeni genesis özetiyle verdiğidir
	// (eski özetle eski sabiti verir).
	sb := sha256.Sum256(tx.SigningBytes(dom))
	check("imzalanan mesaj", hex.EncodeToString(sb[:]), "3ad33670f28e8b7c6e54d025ba16f1ddff31ed5700274c9efb1b2de1bfc2bf2a")

	commit := make([]byte, CoinbaseCommitmentSize)
	for i := range commit {
		commit[i] = byte(i)
	}
	cb := Transaction{Sender: CoinbaseSender, Receiver: "01" + hexRepeat("33", 32), Amount: 500_000_000,
		Nonce: 12, IsCoinbase: true, Commitment: commit}
	check("taahhütlü coinbase kimliği", cb.ID(), "7c26a7d94986878fcc1af3005f7ca2edb04dc4afa67a347b73ba7d40fdbd1f64")
}

func hexRepeat(s string, n int) string {
	var b bytes.Buffer
	for i := 0; i < n; i++ {
		b.WriteString(s)
	}
	return b.String()
}

// Kimlik imzayı ve açık anahtarı kapsar, imzalanan mesaj kapsamaz (tanık ayrı özetlenir).
func TestTxIDCoversWitness(t *testing.T) {
	alice, bob := newKey(t), newKey(t)
	tx := signedTx(t, alice, bob.AccountID, Coin, 1)
	dom, err := testParams.SigDomain()
	if err != nil {
		t.Fatal(err)
	}
	id, msg := tx.ID(), string(tx.SigningBytes(dom))
	for _, m := range []struct {
		name string
		mut  func(*Transaction)
	}{
		{"imza", func(c *Transaction) { c.Signature[0] ^= 1 }},
		{"açık anahtar", func(c *Transaction) { c.PublicKey[0] ^= 1 }},
	} {
		name := m.name
		c := tx
		c.Signature = append([]byte(nil), tx.Signature...)
		c.PublicKey = append([]byte(nil), tx.PublicKey...)
		m.mut(&c)
		if c.ID() == id {
			t.Fatalf("%s değişti, kimlik aynı kaldı", name)
		}
		if string(c.SigningBytes(dom)) != msg {
			t.Fatalf("%s imzalanan mesajı değiştirdi", name)
		}
	}
}

// Coinbase taahhüdü tam 32 bayt olmalı, içeriği denetlenmez (ileride yumuşak çatalla bağlanır).
func TestCoinbaseCommitmentRule(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
		ok   bool
	}{
		{"boş", 0, false},
		{"31 bayt", 31, false},
		{"33 bayt", 33, false},
		{"sıfır olmayan 32 bayt", 32, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			bc := newTestChain(t)
			cb := coinbaseTo(newKey(t).AccountID)
			cb.Commitment = make([]byte, c.n)
			for i := range cb.Commitment {
				cb.Commitment[i] = byte(0xa0 + i)
			}
			err := bc.AcceptBlock(craftBlock(t, bc, []Transaction{cb}))
			if c.ok && err != nil || !c.ok && !errors.Is(err, ErrBadCoinbase) {
				t.Fatalf("hata %v", err)
			}
		})
	}
}

// Coinbase dışı işlemde taahhüt yuvası boş olmalı: hem durumsuz doğrulama (havuz yolu) hem blok
// doğrulaması reddeder.
func TestNonCoinbaseCommitmentRejected(t *testing.T) {
	bc := newTestChain(t)
	alice, bob := newKey(t), newKey(t)
	// Biçim kontrolü bakiyeden önce çalışır; gönderenin fonu gerekmez.
	tx := Transaction{Receiver: bob.AccountID, Amount: Coin, ExpiryHeight: testExpiry, Nonce: 1,
		Commitment: make([]byte, CoinbaseCommitmentSize)}
	if err := tx.Sign(alice, testParams); err != nil {
		t.Fatal(err)
	}
	if err := tx.VerifyStateless(testParams); !errors.Is(err, ErrUnexpectedCommit) {
		t.Fatalf("durumsuz doğrulama: %v", err)
	}
	err := bc.AcceptBlock(craftBlock(t, bc, []Transaction{coinbaseTo(bob.AccountID), tx}))
	if !errors.Is(err, ErrUnexpectedCommit) {
		t.Fatalf("blok: %v", err)
	}
}
