package wallet

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
)

func testKey(t *testing.T, network string) *Key {
	t.Helper()
	k, err := NewKey(network)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// flipGroup yedek kodunun group numaralı grubunun (1'den başlar) pos numaralı hanesini değiştirir.
func flipGroup(code string, group, pos int) string {
	fields := strings.Fields(code)
	g := []byte(fields[group+1])
	if g[pos] == '0' {
		g[pos] = '1'
	} else {
		g[pos] = '0'
	}
	fields[group+1] = string(g)
	return strings.Join(fields, " ")
}

func TestSelfTest(t *testing.T) {
	if err := crypto.SelfTest(); err != nil {
		t.Fatal(err)
	}
	if err := SelfTest(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckNetwork(t *testing.T) {
	for _, name := range []string{"testnet", "regtest"} {
		if err := CheckNetwork(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if p, err := ParamsFor(name); err != nil || p.Name != name {
			t.Errorf("%s: parametreler %v, %v", name, p, err)
		}
	}
	// Mainnet bilerek kapalıdır: anahtar üretilmez, parametre verilmez.
	if err := CheckNetwork("mainnet"); !errors.Is(err, ErrMainnetClosed) {
		t.Errorf("mainnet: %v", err)
	}
	if _, err := NewKey("mainnet"); !errors.Is(err, ErrMainnetClosed) {
		t.Errorf("mainnet anahtarı: %v", err)
	}
	if _, err := KeyFromMaster("mainnet", make([]byte, MasterSize)); !errors.Is(err, ErrMainnetClosed) {
		t.Errorf("mainnet ana sırrı: %v", err)
	}
	if _, err := ParamsFor("mainnet"); !errors.Is(err, ErrMainnetClosed) {
		t.Errorf("mainnet parametreleri: %v", err)
	}
	for _, name := range []string{"", "Testnet", "regtest ", "signet"} {
		if err := CheckNetwork(name); !errors.Is(err, ErrUnknownNetwork) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestKeyFromMaster(t *testing.T) {
	master := bytes.Repeat([]byte{7}, MasterSize)
	a, err := KeyFromMaster("regtest", master)
	if err != nil {
		t.Fatal(err)
	}
	b, err := KeyFromMaster("regtest", master)
	if err != nil {
		t.Fatal(err)
	}
	if a.Address() != b.Address() || a.AccountID() != b.AccountID() || !crypto.IsValidAccountID(a.AccountID()) {
		t.Fatalf("aynı ana sır iki adres verdi: %s, %s", a.Address(), b.Address())
	}
	// Adres, hesap kimliğinin cüzdanın ağındaki yazımıdır: çözülünce aynı kimliği verir, kimliğin
	// kendisi değildir ve başka ağda çözülmez.
	if id, err := address.Decode("regtest", string(a.Address())); err != nil || id != a.AccountID() || string(a.Address()) == a.AccountID() {
		t.Fatalf("adres %s kimliğe çözülmedi: %q, %v", a.Address(), id, err)
	}
	if _, err := address.Decode("testnet", string(a.Address())); !errors.Is(err, address.ErrWrongNetwork) {
		t.Fatalf("regtest cüzdanının adresi testnet'te çözüldü: %v", err)
	}
	// Ağ adı türetmeye girer: aynı ana sır başka ağda başka adrestir.
	other, err := KeyFromMaster("testnet", master)
	if err != nil {
		t.Fatal(err)
	}
	if other.Address() == a.Address() || other.AccountID() == a.AccountID() {
		t.Fatal("aynı ana sır iki ağda aynı adresi verdi")
	}
	// Cüzdan ana sırrı kopyalar: çağıranın dilimi silinince cüzdan bozulmaz.
	code := a.RecoveryCode()
	clear(master)
	if a.RecoveryCode() != code {
		t.Fatal("cüzdan çağıranın ana sır dilimini paylaşıyor")
	}
	for _, n := range []int{0, MasterSize - 1, MasterSize + 1} {
		if _, err := KeyFromMaster("regtest", make([]byte, n)); !errors.Is(err, ErrBadMaster) {
			t.Errorf("%d baytlık ana sır: %v", n, err)
		}
	}
	// Yeni cüzdanlar birbirinden farklıdır.
	if x, y := testKey(t, "regtest"), testKey(t, "regtest"); x.Address() == y.Address() {
		t.Fatal("iki yeni cüzdan aynı adresi aldı")
	}
}

func TestSignTx(t *testing.T) {
	k, other := testKey(t, "regtest"), testKey(t, "regtest")
	tx := core.Transaction{Receiver: other.AccountID(), Amount: core.Coin, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1}
	if err := k.SignTx(&tx, core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	if tx.Sender != k.AccountID() || len(tx.PublicKey) != crypto.PublicKeySize || len(tx.Signature) != crypto.SignatureSize {
		t.Fatalf("imzalı işlem eksik: gönderen %s, açık anahtar %d, imza %d", tx.Sender, len(tx.PublicKey), len(tx.Signature))
	}
	// Düğümün yolu (liboqs) imzayı kabul eder; imza ağa bağlıdır, başka ağın alanında geçmez.
	if err := tx.VerifyStateless(core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	if err := tx.VerifyStateless(core.TestnetParams); !errors.Is(err, core.ErrBadSignature) {
		t.Fatalf("regtest imzası testnet'te: %v", err)
	}
	// İmzalanan alanlardan biri değişirse imza düşer.
	changed := tx
	changed.Amount++
	if err := changed.VerifyStateless(core.RegtestParams); !errors.Is(err, core.ErrBadSignature) {
		t.Fatalf("tutarı değişmiş işlem: %v", err)
	}

	// İmzalama korumalıdır (her imzaya rastgelelik katılır): aynı işlemin iki imzası farklıdır,
	// ikisi de geçerlidir. İşlem kimliği imzayı da kapsadığından kimlikler de farklıdır.
	again := tx
	if err := k.SignTx(&again, core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(again.Signature, tx.Signature) || again.ID() == tx.ID() {
		t.Error("aynı işlemin iki imzası aynı: imzalama korumalı kipte değil")
	}

	// Cüzdan yalnızca kendi ağının imza alanında imzalar.
	wrong := core.Transaction{Receiver: other.AccountID(), Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1}
	if err := k.SignTx(&wrong, core.TestnetParams); !errors.Is(err, ErrNetworkMismatch) || wrong.Signature != nil {
		t.Fatalf("başka ağın parametreleriyle imza: %v", err)
	}
	if err := k.SignTx(&wrong, nil); !errors.Is(err, ErrNetworkMismatch) {
		t.Fatalf("parametresiz imza: %v", err)
	}

	// Düğümün reddedeceği işlem cüzdandan imzalı çıkmaz.
	for name, bad := range map[string]core.Transaction{
		"kendine transfer": {Receiver: k.AccountID(), Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1},
		"sıfır tutar":      {Receiver: other.AccountID(), Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1},
		"süresiz":          {Receiver: other.AccountID(), Amount: 1, Fee: core.MempoolMinFee, Nonce: 1},
		"bozuk alıcı":      {Receiver: "QBTC00", Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1},
		// İşlemde alıcı hesap kimliğidir: adres metni ve eski biçimli adres imzalanmaz.
		"adres metni alıcı": {Receiver: string(other.Address()), Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1},
		"eski biçim alıcı":  {Receiver: "QBTC0000000000000000000000000000000000000000", Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1},
	} {
		if err := k.SignTx(&bad, core.RegtestParams); !errors.Is(err, ErrSignCheck) || bad.Signature != nil {
			t.Errorf("%s: hata %v, imza %d bayt", name, err, len(bad.Signature))
		}
	}
}

func TestCheckRecovery(t *testing.T) {
	k := testKey(t, "regtest")
	code := k.RecoveryCode()
	if err := k.CheckRecovery(code); err != nil {
		t.Fatal(err)
	}
	if err := k.CheckRecovery(strings.ToUpper(strings.ReplaceAll(code, "\n", "  "))); err != nil {
		t.Fatalf("büyük harf ve tek satır: %v", err)
	}
	// Yanlış yazılan gruplar adıyla söylenir.
	err := k.CheckRecovery(flipGroup(flipGroup(code, 3, 1), 14, 0))
	if !errors.Is(err, ErrRecoveryMismatch) || !strings.HasSuffix(err.Error(), "yanlış gruplar: 3, 14") {
		t.Fatalf("iki yanlış grup: %v", err)
	}
	// Başka cüzdanın ve başka ağın kodu.
	if err := k.CheckRecovery(testKey(t, "regtest").RecoveryCode()); !errors.Is(err, ErrRecoveryMismatch) {
		t.Fatalf("başka cüzdanın kodu: %v", err)
	}
	if err := k.CheckRecovery(testKey(t, "testnet").RecoveryCode()); !errors.Is(err, ErrRecoveryMismatch) {
		t.Fatalf("başka ağın kodu: %v", err)
	}
	if err := k.CheckRecovery("kuantbtc-yedek-v1 regtest 0001"); !errors.Is(err, ErrBadRecovery) {
		t.Fatalf("eksik kod: %v", err)
	}
	if err := k.CheckRecovery(""); !errors.Is(err, ErrBadRecovery) {
		t.Fatalf("boş kod: %v", err)
	}
}

func TestWipe(t *testing.T) {
	k := testKey(t, "regtest")
	k.Wipe()
	if !bytes.Equal(k.master, make([]byte, MasterSize)) {
		t.Fatal("ana sır silinmedi")
	}
}
