package apitx

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
)

// Görünüm core.Transaction ile alan alan aynıdır: ad, sıra, tür ve JSON etiketi. core.Transaction'a
// bir alan eklenip burası unutulursa API o alanı sessizce düşürürdü (ve POST /tx onu bilinmeyen
// alan diye reddederdi).
func TestFieldParity(t *testing.T) {
	ct, at := reflect.TypeOf(core.Transaction{}), reflect.TypeOf(Tx{})
	if ct.NumField() != at.NumField() {
		t.Fatalf("core.Transaction %d alan, apitx.Tx %d alan", ct.NumField(), at.NumField())
	}
	for i := 0; i < ct.NumField(); i++ {
		c, a := ct.Field(i), at.Field(i)
		if c.Name != a.Name || c.Type != a.Type || c.Tag.Get("json") != a.Tag.Get("json") {
			t.Errorf("alan %d: core %s %s %q, apitx %s %s %q", i, c.Name, c.Type, c.Tag.Get("json"), a.Name, a.Type, a.Tag.Get("json"))
		}
	}
}

// filled her alanı sıfırdan farklı ve birbirinden ayırt edilir bir değerle doldurulmuş bir işlem
// döndürür (yansımayla: yeni eklenen alan da dolar). Gönderen ve alıcı geçerli hesap kimliğidir.
func filled(t *testing.T) core.Transaction {
	t.Helper()
	var tx core.Transaction
	v := reflect.ValueOf(&tx).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString("01" + strings.Repeat(string(rune('a'+i)), 64))
		case reflect.Int64:
			f.SetInt(int64(1000 + i))
		case reflect.Uint64:
			f.SetUint(uint64(2000 + i))
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Slice:
			f.SetBytes(bytes.Repeat([]byte{byte(0x10 + i)}, 3+i))
		default:
			t.Fatalf("alan %s: sınamanın bilmediği tür %s", v.Type().Field(i).Name, f.Kind())
		}
	}
	if !crypto.IsValidAccountID(tx.Sender) || !crypto.IsValidAccountID(tx.Receiver) || tx.Sender == tx.Receiver {
		t.Fatalf("sınama işlemi hazırlanamadı: %q %q", tx.Sender, tx.Receiver)
	}
	return tx
}

// Çevrim hiçbir alanı düşürmez ve değiştirmez: kimlik → adres → kimlik aynı işlemi verir, JSON'dan
// geçtikten sonra da.
func TestRoundTripKeepsEveryField(t *testing.T) {
	for _, network := range []string{"mainnet", "testnet", "regtest"} {
		tx := filled(t)
		view, err := FromCore(network, &tx)
		if err != nil {
			t.Fatalf("%s: %v", network, err)
		}
		prefix, err := address.Prefix(network)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(view.Sender, prefix+"1") || !strings.HasPrefix(view.Receiver, prefix+"1") {
			t.Fatalf("%s: görünümde adres yok: %q %q", network, view.Sender, view.Receiver)
		}
		if view.Sender == tx.Sender || view.Receiver == tx.Receiver {
			t.Fatalf("%s: görünüm hesap kimliğini olduğu gibi taşıyor", network)
		}
		back, err := view.ToCore(network)
		if err != nil || !reflect.DeepEqual(back, tx) {
			t.Fatalf("%s: geri çevrilen işlem farklı (%v):\n%+v\n%+v", network, err, back, tx)
		}
		data, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(tx.Sender)) || bytes.Contains(data, []byte(tx.Receiver)) {
			t.Fatalf("%s: JSON'da hesap kimliği var: %s", network, data)
		}
		var decoded Tx
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&decoded); err != nil {
			t.Fatal(err)
		}
		back, err = decoded.ToCore(network)
		if err != nil || !reflect.DeepEqual(back, tx) {
			t.Fatalf("%s: JSON'dan geri çevrilen işlem farklı (%v)", network, err)
		}
		// Görünümün JSON alanları core.Transaction'ınkilerle aynıdır.
		var viewFields, coreFields map[string]json.RawMessage
		coreData, err := json.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		if json.Unmarshal(data, &viewFields) != nil || json.Unmarshal(coreData, &coreFields) != nil || len(viewFields) != len(coreFields) {
			t.Fatalf("%s: JSON alanları sayılamadı ya da sayıları farklı", network)
		}
		for name, value := range coreFields {
			got, ok := viewFields[name]
			if !ok {
				t.Errorf("%s: görünümde %q alanı yok", network, name)
			} else if name != "sender" && name != "receiver" && !bytes.Equal(got, value) {
				t.Errorf("%s: %q alanı farklı: %s, beklenen %s", network, name, got, value)
			}
		}
	}
}

// İmzalı gerçek bir işlem API'den geçince kimliği ve imzası aynı kalır: cüzdanın gönderdiği
// görünümden düğümün kurduğu işlem, cüzdanın imzaladığı işlemdir.
func TestSignedTransactionSurvives(t *testing.T) {
	p := core.RegtestParams
	domain, err := p.SigDomain()
	if err != nil {
		t.Fatal(err)
	}
	alice, err := crypto.GenerateQuantumKeys()
	if err != nil {
		t.Fatal(err)
	}
	bob, err := crypto.GenerateQuantumKeys()
	if err != nil {
		t.Fatal(err)
	}
	tx := core.Transaction{Sender: alice.AccountID, Receiver: bob.AccountID, Amount: core.Coin, Fee: core.MempoolMinFee,
		ExpiryHeight: 500, Nonce: 1, PublicKey: append([]byte(nil), alice.PublicKey...)}
	if tx.Signature, err = crypto.Sign(alice.SecretKey, tx.SigningBytes(domain)); err != nil {
		t.Fatal(err)
	}
	if err := tx.VerifyStateless(p); err != nil {
		t.Fatal(err)
	}
	view, err := FromCore(p.Name, &tx)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Tx
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	back, err := decoded.ToCore(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if back.ID() != tx.ID() || back.VerifyStateless(p) != nil {
		t.Fatalf("API'den geçen işlem değişti: kimlik %s, beklenen %s (%v)", back.ID(), tx.ID(), back.VerifyStateless(p))
	}
	// Büyük harfle yazılmış adres aynı hesaptır.
	decoded.Receiver = strings.ToUpper(decoded.Receiver)
	if back, err = decoded.ToCore(p.Name); err != nil || back.ID() != tx.ID() {
		t.Fatalf("büyük harfli alıcı: %v", err)
	}
	// Başka ağın düğümü aynı görünümü almaz: adresler o ağın adresi değildir.
	for _, other := range []string{"testnet", "mainnet"} {
		if _, err := view.ToCore(other); !errors.Is(err, ErrSender) || !errors.Is(err, address.ErrWrongNetwork) {
			t.Fatalf("%s: regtest adresli işlem çevrildi ya da hata sınıfı yanlış: %v", other, err)
		}
	}
}

// Coinbase'in göndereni bir hesap değildir: sabit olduğu gibi geçer, ama yalnızca coinbase
// işaretiyle. Alıcısı her işlemdeki gibi çevrilir.
func TestCoinbaseSender(t *testing.T) {
	receiver := "01" + strings.Repeat("ab", 32)
	cb := core.Transaction{Sender: core.CoinbaseSender, Receiver: receiver, Amount: 5 * core.Coin, Nonce: 7, IsCoinbase: true,
		Commitment: bytes.Repeat([]byte{9}, core.CoinbaseCommitmentSize)}
	view, err := FromCore("testnet", &cb)
	if err != nil {
		t.Fatal(err)
	}
	want, err := address.Encode("testnet", receiver)
	if err != nil {
		t.Fatal(err)
	}
	if view.Sender != core.CoinbaseSender || view.Receiver != string(want) {
		t.Fatalf("coinbase görünümü: %q %q", view.Sender, view.Receiver)
	}
	back, err := view.ToCore("testnet")
	if err != nil || !reflect.DeepEqual(back, cb) {
		t.Fatalf("coinbase geri çevrilemedi: %v", err)
	}
	// İşaretsiz işlemde sabit bir gönderen değildir.
	plain := cb
	plain.IsCoinbase = false
	if _, err := FromCore("testnet", &plain); !errors.Is(err, ErrSender) {
		t.Fatalf("coinbase işareti olmayan işlemde sabit geçti: %v", err)
	}
	view.IsCoinbase = false
	if _, err := view.ToCore("testnet"); !errors.Is(err, ErrSender) || !errors.Is(err, address.ErrInvalid) {
		t.Fatalf("coinbase işareti olmayan görünümde sabit geçti: %v", err)
	}
}

// Görünüme adres yerine başka bir şey yazılamaz: hesap kimliği (eski API'nin girdisi), eski biçim,
// başka ağın adresi, bozuk sağlama. Zincirden gelen işlemde kimlik olmayan dizge de adrese
// çevrilmez.
func TestRejects(t *testing.T) {
	id := "01" + strings.Repeat("cd", 32)
	other := "01" + strings.Repeat("ef", 32)
	good, err := address.Encode("regtest", id)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := address.Encode("testnet", id)
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := address.Encode("regtest", other)
	if err != nil {
		t.Fatal(err)
	}
	typo := string(good[:len(good)-1]) + "q"
	if good[len(good)-1] == 'q' {
		typo = string(good[:len(good)-1]) + "p"
	}
	bad := map[string]string{
		"hesap kimliği":      id,
		"eski biçim":         "QBTC" + strings.Repeat("0", 40),
		"başka ağın adresi":  string(foreign),
		"bozuk sağlama":      typo,
		"boş":                "",
		"çevresinde boşluk":  " " + string(good),
		"sonunda yeni satır": string(good) + "\n",
		"coinbase sabiti":    core.CoinbaseSender,
	}
	for name, text := range bad {
		view := Tx{Sender: text, Receiver: string(receiver)}
		if _, err := view.ToCore("regtest"); !errors.Is(err, ErrSender) || !errors.Is(err, address.ErrInvalid) {
			t.Errorf("gönderen %s: %v", name, err)
		}
		view = Tx{Sender: string(good), Receiver: text}
		if _, err := view.ToCore("regtest"); !errors.Is(err, ErrReceiver) || !errors.Is(err, address.ErrInvalid) {
			t.Errorf("alıcı %s: %v", name, err)
		}
	}
	if _, err := (&Tx{Sender: string(good), Receiver: string(receiver)}).ToCore("devnet"); !errors.Is(err, address.ErrUnknownNetwork) {
		t.Errorf("bilinmeyen ağ: %v", err)
	}
	for name, text := range map[string]string{"adres metni": string(good), "eski biçim": "QBTC" + strings.Repeat("0", 40),
		"büyük harfli kimlik": strings.ToUpper(id), "boş": ""} {
		if _, err := FromCore("regtest", &core.Transaction{Sender: text, Receiver: other}); !errors.Is(err, ErrSender) {
			t.Errorf("zincirden gönderen %s: %v", name, err)
		}
		if _, err := FromCore("regtest", &core.Transaction{Sender: id, Receiver: text}); !errors.Is(err, ErrReceiver) {
			t.Errorf("zincirden alıcı %s: %v", name, err)
		}
	}
}
