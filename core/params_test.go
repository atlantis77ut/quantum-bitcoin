package core

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"quantum-bitcoin/crypto"
)

// Bağımsız Python uygulamasıyla (Go kodundan ayrı yazılmış; scripts/genesis_vektor.py) üretilmiş
// bilinen-yanıt vektörleri. Params'taki sabitlerden ayrı tutulur: biri değişirse test kırmızıya
// döner. Betiğin ürettiği dosyalar testdata altındadır (TestGenesisVectorFiles); buradaki
// sabitler elle yazılır ve betikle birlikte yeniden üretilmez. hash blok kimliğidir (başlığın SHA256d
// özeti), hit iş ispatıdır (Autolykos v2 isabeti, yükseklik 0); nonce'lar betiğin 0'dan başlayarak
// bulduğu ilk geçerli değerlerdir (madde 7, A2b: genesis'ler Autolykos v2 ile yeniden kazıldı).
var genesisVectors = []struct {
	p        *Params
	receiver string
	txid     string
	merkle   string
	nonce    uint64
	hash     string
	hit      string
}{
	{
		p:        RegtestParams,
		receiver: "QBTC4e6964f9e432957c47b419629131c28aea8f3e6e",
		txid:     "63a8d5fbe5f111b7aca94c3cac5210d99d4765b98924229404a3f9a57ddb554b",
		merkle:   "82ab1a2dd38881206fbdbf76cc3c03a76694e3994d6a4c2241d3d3068f4d5d72",
		nonce:    8,
		hash:     "1d1ac86e67c7bce3d53e9b83eb2bb8a9eda21a8e46874712034e604a4ac4c2a5",
		hit:      "088d1106969c03e0e875ca91b3f64cfd65cdea9f2861e3609bfebb87cdb08d17",
	},
	{
		p:        TestnetParams,
		receiver: "QBTCd3a378937e0e43e9baf18c21b24dd539e398f1bf",
		txid:     "239630bf032f8b41f44ee5bac43d6b4026bf4acd9995fe6d9f13e5001c7789ed",
		merkle:   "9329198a9da4c1a5ca1e84fd22da73c0d1ae5ad091cc8ea6ebf8f00996a2db45",
		nonce:    31135,
		hash:     "115ee75cfd0e4ab13498244a5d9f6a2ee9fd972706cf04b6a7f0254c272d07e2",
		hit:      "0000224589fde8a3f230d7935616d9531f3a85fba22d6adc0ff95024b22bfa5d",
	},
}

// grindGenesis teşhis içindir: eşleşmezse bu kodlamayla ilk geçerli nonce'u ve o nonce'taki blok
// kimliğini test çıktısına yazdırır. İş ispatı isabettir (testHit, yükseklik 0); arama 2^20 denemeyle
// sınırlıdır (testnet hedefinde beklenen deneme 2^16, yaklaşık 20 sn).
func grindGenesis(p *Params, b *Block) (uint64, string) {
	c := *b
	target, ok := compactToBig(c.Bits)
	if !ok {
		return 0, ""
	}
	for c.Nonce = 0; c.Nonce < 1<<20; c.Nonce++ {
		hdr, ok := c.headerBytes()
		if !ok {
			return 0, ""
		}
		if hashMeetsTarget(testHit(p, &hdr, 0), target) {
			return c.Nonce, c.CalculateHash()
		}
	}
	return 0, ""
}

func TestGenesisPinned(t *testing.T) {
	for _, v := range genesisVectors {
		t.Run(v.p.Name, func(t *testing.T) {
			g, err := NewGenesisBlock(v.p)
			if err != nil {
				t.Fatal(err)
			}
			cb := g.Transactions[0]
			if len(g.Transactions) != 1 || !cb.IsCoinbase || cb.Amount != 0 || cb.Fee != 0 {
				t.Fatalf("genesis sıfır değerli tek coinbase değil: %+v", g.Transactions)
			}
			if cb.Receiver != v.receiver || !crypto.IsValidAddress(cb.Receiver) {
				t.Fatalf("alıcı %q, beklenen %q (geçerli adres olmalı)", cb.Receiver, v.receiver)
			}
			if id := cb.ID(); id != v.txid {
				t.Fatalf("coinbase kimliği %s, beklenen %s", id, v.txid)
			}
			if g.MerkleRoot != v.merkle {
				t.Fatalf("Merkle kökü %s, beklenen %s", g.MerkleRoot, v.merkle)
			}
			if g.Nonce != v.nonce || g.Hash != v.hash || g.Hash != v.p.GenesisHash {
				n, h := grindGenesis(v.p, g)
				t.Fatalf("genesis %s (nonce %d); beklenen %s; bu kodlamayla doğru nonce %d, özet %s",
					g.Hash, g.Nonce, v.hash, n, h)
			}
			// İş ispatı isabettir: bağımsız betiğin verdiği değerdir ve hedefi o karşılar. Blok kimliği iş
			// ispatı değildir; bu iki ağın genesis'inde kimlik hedefi karşılamaz, yani genesis'i geçerli
			// kılan yalnızca isabettir (SHA256d'ye göre denetleyen bir düğüm bu genesis'i reddederdi).
			target, err := TargetFromBits(v.p.Bits)
			if err != nil {
				t.Fatal(err)
			}
			hit, err := g.PowHit(v.p, 0)
			if err != nil || hex.EncodeToString(hit[:]) != v.hit {
				t.Fatalf("genesis isabeti %x (%v), beklenen %s", hit, err, v.hit)
			}
			hdr := mustHeader(t, g)
			if hit != testHit(v.p, &hdr, 0) || !hashMeetsTarget(hit, target) {
				t.Fatal("genesis isabeti kendi hedefini karşılamıyor")
			}
			if hashMeetsTarget(hashHeader(hdr[:]), target) {
				t.Fatal("genesis'in kimliği de hedefi karşılıyor; örnek iki değeri ayırmıyor")
			}
			if err := checkGenesis(v.p, g); err != nil {
				t.Fatalf("genesis başlık kontrolünden geçmedi: %v", err)
			}
			// Nonce 0'dan başlayan ilk geçerli değerdir (betik öyle aradı): hemen öncekiler iş ispatı
			// taşımaz ve öyle bir genesis reddedilir.
			for n := v.nonce - min(v.nonce, 8); n < v.nonce; n++ {
				q := *v.p
				q.GenesisNonce = n
				if err := checkGenesis(&q, genesisCandidate(&q)); !errors.Is(err, ErrInsufficientPoW) {
					t.Fatalf("nonce %d: %v, beklenen ErrInsufficientPoW", n, err)
				}
			}
		})
	}
}

func TestParamsBits(t *testing.T) {
	cases := []struct {
		p          *Params
		difficulty int
	}{
		{RegtestParams, 1},
		{TestnetParams, 4},
		// Mainnet başlangıç hedefi lansmanda seçilir (yer tutucu, powlimit_test.go).
	}
	for _, c := range cases {
		want, err := DifficultyToBits(c.difficulty)
		if err != nil || c.p.Bits != want {
			t.Errorf("%s bits %#x, beklenen %#x (%v)", c.p.Name, c.p.Bits, want, err)
		}
	}
}

// katTx bağımsız betikteki (scripts/genesis_vektor.py, KAT_* sabitleri) sabit baytlı işlemdir;
// imzası geçerli olmak zorunda değildir.
func katTx() Transaction {
	pub := make([]byte, 32)
	for i := range pub {
		pub[i] = byte(i)
	}
	sig := make([]byte, 16)
	for i := range sig {
		sig[i] = 0xAB
	}
	return Transaction{
		Sender:       "QBTC" + "1111111111111111111111111111111111111111",
		Receiver:     "QBTC" + "2222222222222222222222222222222222222222",
		Amount:       123456789,
		Fee:          1000,
		ExpiryHeight: 500000,
		Nonce:        7,
		PublicKey:    pub,
		Signature:    sig,
	}
}

func TestTransactionKAT(t *testing.T) {
	tx := katTx()
	if id := tx.ID(); id != "f9ac5dab63d144232a87371c58c0795d67bfd7ba5ec573c2dcb0c708bb07765f" {
		t.Fatalf("işlem kimliği %s", id)
	}
	want := map[*Params]string{
		RegtestParams: "c9b25fd62f2c7fe79c4b8005d708b208f6cb3c22e7512b1a4140eef1ce6e1e37",
		TestnetParams: "0e5326701f89050661734344db085b262d6ab996061bc62f1923a999f7f55a8e",
	}
	for p, w := range want {
		d, err := p.SigDomain()
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(tx.SigningBytes(d))
		if got := hex.EncodeToString(h[:]); got != w {
			t.Errorf("%s imza mesajı özeti %s, beklenen %s", p.Name, got, w)
		}
	}
}

// İmza ağa ve genesis'e bağlıdır: başka ağın veya eski alan etiketlerinin imzası geçersizdir.
func TestSignatureBoundToNetwork(t *testing.T) {
	alice, bob := newKey(t), newKey(t)
	tx := Transaction{Receiver: bob.AccountID, Amount: Coin, Fee: 7, ExpiryHeight: testExpiry, Nonce: 1}
	if err := tx.Sign(alice, TestnetParams); err != nil {
		t.Fatal(err)
	}
	if err := tx.VerifyStateless(TestnetParams); err != nil {
		t.Fatalf("testnet imzası testnet'te reddedildi: %v", err)
	}
	if err := tx.VerifyStateless(RegtestParams); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("testnet imzası regtest'te: %v", err)
	}

	// Kimlik ağdan bağımsızdır; imzalanan mesaj ağa bağlıdır.
	dt, _ := TestnetParams.SigDomain()
	dr, _ := RegtestParams.SigDomain()
	if string(tx.SigningBytes(dt)) == string(tx.SigningBytes(dr)) {
		t.Fatal("imza mesajı ağdan bağımsız")
	}

	dt3 := "QBTC-SIG-v3|testnet|" + TestnetParams.GenesisHash // v3 gövdesiyle bayt düzeyinde çakışabilirdi
	dt4 := "QBTC-SIG-v4|testnet|" + TestnetParams.GenesisHash // v4 gövdesi açık anahtarı içeriyordu
	for _, old := range []string{"QBTC-TX-v1|qbtc-mainnet", "QBTC-TX-v2|qbtc-mainnet", dt3, dt4} {
		legacy := tx
		sig, err := crypto.Sign(alice.SecretKey, legacy.SigningBytes(old))
		if err != nil {
			t.Fatal(err)
		}
		legacy.Signature = sig
		for _, p := range []*Params{TestnetParams, RegtestParams} {
			if err := legacy.VerifyStateless(p); !errors.Is(err, ErrBadSignature) {
				t.Errorf("%q imzası %s'te kabul edildi: %v", old, p.Name, err)
			}
		}
	}
}

// Genesis'i tanımsız ağ ne başlatılabilir ne de onun için imza atılabilir/doğrulanabilir. Test
// mainnet'in genesis'siz bir kopyasıyla çalışır: lansman dosyası (mainnet.json) dolduktan sonra da
// aynı kalır. Dosya boşken gerçek MainnetParams da aynı şekilde reddedilir (TestMainnetLaunchFile
// dosya ile MainnetParams'ın tutarlılığını denetler).
func TestNetworkWithoutGenesisRefused(t *testing.T) {
	bare := withEmission(&Params{Name: "mainnet", Bits: MainnetParams.Bits, PowLimitBits: MainnetParams.PowLimitBits,
		TargetSpacing: MainnetParams.TargetSpacing})
	networks := []*Params{bare}
	if MainnetParams.GenesisHash == "" {
		networks = append(networks, MainnetParams)
	}
	alice, bob := newKey(t), newKey(t)
	for _, p := range networks {
		if _, err := NewBlockchain(t.TempDir(), p); !errors.Is(err, ErrNoGenesis) {
			t.Fatalf("NewBlockchain: %v", err)
		}
		if _, err := NewGenesisBlock(p); !errors.Is(err, ErrNoGenesis) {
			t.Fatalf("NewGenesisBlock: %v", err)
		}
		tx := Transaction{Receiver: bob.AccountID, Amount: Coin, ExpiryHeight: testExpiry, Nonce: 1}
		if err := tx.Sign(alice, p); !errors.Is(err, ErrNoGenesis) {
			t.Fatalf("Sign: %v", err)
		}
		if err := tx.Sign(alice, RegtestParams); err != nil {
			t.Fatal(err)
		}
		if err := tx.VerifyStateless(p); !errors.Is(err, ErrNoGenesis) {
			t.Fatalf("VerifyStateless: %v", err)
		}
	}
	if _, err := ParamsByName("yoknet"); err == nil {
		t.Fatal("bilinmeyen ağ adı kabul edildi")
	}
}

// Kodlama sessizce değişirse (ya da sabitler tutarsızsa) düğüm başlamaz.
func TestBadGenesisParamsRefused(t *testing.T) {
	wrongNonce := *RegtestParams
	wrongNonce.GenesisNonce++
	wrongHash := *RegtestParams
	wrongHash.GenesisHash = TestnetParams.GenesisHash
	for name, p := range map[string]*Params{"nonce": &wrongNonce, "özet": &wrongHash} {
		if _, err := NewBlockchain(t.TempDir(), p); !errors.Is(err, ErrBadGenesis) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Bir ağın veri dizini başka ağın parametreleriyle açılamaz; eski şema reddedilir.
func TestDataDirBoundToNetwork(t *testing.T) {
	dir := t.TempDir()
	bc, err := NewBlockchain(dir, RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := bc.db.Get([]byte(keyGenesis), nil); err != nil || string(v) != RegtestParams.GenesisHash {
		t.Fatalf("genesis anahtarı yazılmadı: %q %v", v, err)
	}
	if got := mustBalance(t, bc, RegtestParams.GenesisReceiver()); got != 0 {
		t.Fatalf("genesis alıcısına %d yazıldı (premine yok)", got)
	}
	bc.Close()
	if _, err := NewBlockchain(dir, TestnetParams); !errors.Is(err, ErrGenesisMismatch) {
		t.Fatalf("regtest dizini testnet ile açıldı: %v", err)
	}
	bc, err = NewBlockchain(dir, RegtestParams)
	if err != nil {
		t.Fatalf("aynı ağla yeniden açılamadı: %v", err)
	}
	if err := bc.db.Put([]byte(keySchema), []byte("2"), nil); err != nil {
		t.Fatal(err)
	}
	bc.Close()
	if _, err := NewBlockchain(dir, RegtestParams); !errors.Is(err, ErrSchemaMismatch) {
		t.Fatalf("şema 2 dizini açıldı: %v", err)
	}

	dir2 := t.TempDir()
	bc2, err := NewBlockchain(dir2, RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	if err := bc2.db.Delete([]byte(keyGenesis), nil); err != nil {
		t.Fatal(err)
	}
	bc2.Close()
	if _, err := NewBlockchain(dir2, RegtestParams); !errors.Is(err, ErrGenesisMismatch) {
		t.Fatalf("genesis anahtarsız dizin açıldı: %v", err)
	}

	// Son blok kaydı silinmiş ama kayıt içeren dizine yeni genesis yazılmaz.
	dir3 := t.TempDir()
	bc3, err := NewBlockchain(dir3, RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	if err := bc3.db.Delete([]byte(keyLastHash), nil); err != nil {
		t.Fatal(err)
	}
	bc3.Close()
	if _, err := NewBlockchain(dir3, TestnetParams); !errors.Is(err, ErrSchemaMismatch) {
		t.Fatalf("boş olmayan dizine genesis yazıldı: %v", err)
	}
	if _, err := NewBlockchain(t.TempDir(), nil); !errors.Is(err, ErrNoGenesis) {
		t.Fatalf("nil parametre: %v", err)
	}
}
