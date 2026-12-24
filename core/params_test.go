package core

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"quantum-bitcoin/crypto"
)

// Bağımsız Python uygulamasıyla (Go kodundan ayrı yazılmış; scripts/genesis_vektor.py) üretilmiş
// bilinen-yanıt vektörleri. Params'taki sabitlerden ayrı tutulur: biri değişirse test kırmızıya
// döner. Betiğin ürettiği dosyalar testdata altındadır (TestGenesisVectorFiles); buradaki
// sabitler elle yazılır ve betikle birlikte yeniden üretilmez. hash blok kimliğidir (başlığın SHA256d
// özeti), hit iş ispatıdır (Autolykos v2 isabeti, yükseklik 0); nonce'lar betiğin 0'dan başlayarak
// bulduğu ilk geçerli değerlerdir (madde 7, A2b: genesis'ler Autolykos v2 ile yeniden kazıldı; adres
// biçimi değişikliğinde, 2026-12-24, alıcı hesap kimliği olduğu için bir kez daha).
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
		receiver: "014e6964f9e432957c47b419629131c28aea8f3e6ecccbed9892f3b981f5e41074",
		txid:     "3506b150698e094a0731bd2d971afba20931211c2342eef89fc11dfe8a567dcf",
		merkle:   "3061a335b80b0e6fc1c7153021f2d8aca2b6becf4f0a549933e83d412449e965",
		nonce:    25,
		hash:     "6e39d104ec1abc4880af2570b710e2c6e076a7dd20f42fc1c3686bf5224362bc",
		hit:      "09294dfacf6de7f5f906f1b439f40eb254c058d5c161faf62c355281752ab60a",
	},
	{
		p:        TestnetParams,
		receiver: "0117b6cab076cad1dfa1d55a3484e9549ee20c7b71fdfad4d7846a91c7f68926e3",
		txid:     "56c54993ce7246ee90578e8719e22655561fd6cc42418abf0e8d347f6f4a72a9",
		merkle:   "dd8e596d4926981a55c9248a439a0a13171fe3710fa70a0be13eb10ba5dc97b8",
		nonce:    26666,
		hash:     "2ad551d94f71e350dd577e639f7a5d66a3698b6393166228564d6aa09f004996",
		hit:      "00006b5cdb9804fb9277ee1bd050305ebaa551646cf8e2493b195256e26b03e5",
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
			if cb.Receiver != v.receiver || !crypto.IsValidAccountID(cb.Receiver) {
				t.Fatalf("alıcı %q, beklenen %q (geçerli hesap kimliği olmalı)", cb.Receiver, v.receiver)
			}
			// Alıcı mesajın özetinden kurulur (tür baytı ‖ SHA-256(mesaj)), bir açık anahtardan değil.
			if sum := sha256.Sum256([]byte(v.p.GenesisMessage)); cb.Receiver != "01"+hex.EncodeToString(sum[:]) {
				t.Fatalf("alıcı %q mesajın özetinden kurulmamış", cb.Receiver)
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
		Sender:       "01" + strings.Repeat("11", 32),
		Receiver:     "01" + strings.Repeat("22", 32),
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
	if id := tx.ID(); id != "c10b9ede6b18a8a8e83a805877dc944398859f9624e1b8482f2af3707d0a397d" {
		t.Fatalf("işlem kimliği %s", id)
	}
	want := map[*Params]string{
		RegtestParams: "250d5c50772ca6a058c3ff40af65a2f5425e36a9e1625f500b6f65dd66a69741",
		TestnetParams: "e584b2f0c3e6064e38b6eb9a833ca1b608f0ee9fbb081373ba8ab02db3c66968",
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
