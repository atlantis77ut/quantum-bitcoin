package wallet

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/core"
)

// signedTx k'nin regtest için imzaladığı geçerli bir işlemdir.
func signedTx(t *testing.T, k *Key, nonce uint64) core.Transaction {
	t.Helper()
	tx := core.Transaction{Receiver: testKey(t, "regtest").AccountID(), Amount: 3 * core.Coin, Fee: core.MempoolMinFee, ExpiryHeight: 500, Nonce: nonce}
	if err := k.SignTx(&tx, core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestPendingPath(t *testing.T) {
	if got := PendingPath("/veri/cuzdan.json"); got != "/veri/cuzdan.json.pending.json" {
		t.Fatal(got)
	}
}

func TestSaveLoadPending(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := PendingPath(filepath.Join(t.TempDir(), "cuzdan.json"))

	if pend, err := LoadPending(path, h, p); pend != nil || err != nil {
		t.Fatalf("kayıt yokken: kayıt %v, hata %v", pend != nil, err)
	}
	tx := signedTx(t, k, 1)
	now := time.Date(2026, 12, 24, 10, 30, 15, 999, time.FixedZone("TRT", 3*60*60))
	if err := SavePending(path, p, "", &tx, now); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivate(path); err != nil {
		t.Fatal(err)
	}
	pend, err := LoadPending(path, h, p)
	if err != nil {
		t.Fatal(err)
	}
	if pend.TxID != tx.ID() || !reflect.DeepEqual(pend.Tx, tx) || !pend.Created.Equal(now.Truncate(time.Second)) {
		t.Fatalf("okunan kayıt yazılanla aynı değil: kimlik %s, zaman %s", pend.TxID, pend.Created)
	}

	// İkinci kayıt yazılamaz; ilki değişmez.
	second := signedTx(t, k, 2)
	if err := SavePending(path, p, "", &second, now); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("ikinci kayıt: %v", err)
	}
	if pend, err := LoadPending(path, h, p); err != nil || pend.TxID != tx.ID() {
		t.Fatalf("ikinci yazımdan sonra ilk kayıt okunamadı: %v", err)
	}

	// Kayıt yalnızca beklenen işlemin kaydıysa silinir: başka bir işlemin kimliğiyle silinmez.
	if err := RemovePending(path, h, p, second.ID()); !errors.Is(err, ErrPendingChanged) {
		t.Fatalf("başka işlemin kimliğiyle silme: %v", err)
	}
	if pend, err := LoadPending(path, h, p); err != nil || pend == nil || pend.TxID != tx.ID() {
		t.Fatalf("reddedilen silmeden sonra kayıt yerinde değil: %v", err)
	}
	if err := RemovePending(path, h, p, tx.ID()); err != nil {
		t.Fatal(err)
	}
	if pend, err := LoadPending(path, h, p); pend != nil || err != nil {
		t.Fatalf("silindikten sonra: kayıt %v, hata %v", pend != nil, err)
	}
	// Olmayan kayıt silinmiş sayılır: başka bir komut kapatmıştır.
	if err := RemovePending(path, h, p, tx.ID()); err != nil {
		t.Fatalf("olmayan kaydı silmek: %v", err)
	}

	// Kayıt (sürüm 3) zincirin genesis'ini ve isteğin kimliğini taşır; ikisi de geri okunur.
	const request = "fatura-2026.12:7_a"
	if err := SavePending(path, p, request, &tx, now); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f pendingFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Version != 3 || f.Genesis != p.GenesisHash || f.RequestID != request {
		t.Fatalf("kayıt dosyası: sürüm %d, genesis %q, istek kimliği %q (%v)", f.Version, f.Genesis, f.RequestID, err)
	}
	if pend, err := LoadPending(path, h, p); err != nil || pend.RequestID != request || pend.TxID != tx.ID() {
		t.Fatalf("istek kimlikli kayıt: %v", err)
	}
	// Önceki sürümün (2) kaydı genesis ve istek kimliği taşımaz; okunur: o sürümle imzalanmış açık
	// bir işlem yeni sürümle izlenip kapatılabilir.
	older := edit(t, raw, func(m map[string]any) {
		m["version"] = 2
		delete(m, "genesis")
		delete(m, "request_id")
	})
	if err := os.WriteFile(path, older, 0o600); err != nil {
		t.Fatal(err)
	}
	if pend, err := LoadPending(path, h, p); err != nil || pend.RequestID != "" || pend.TxID != tx.ID() {
		t.Fatalf("önceki sürümün kaydı: %v", err)
	}
	// İstek kimliğinin yazımı.
	for id, ok := range map[string]bool{"a": true, "A1_.:-z": true, strings.Repeat("k", 64): true, "": false, "-a": false, ".a": false,
		"a b": false, "ödeme": false, "a/b": false, "a\n": false, strings.Repeat("k", 65): false} {
		if err := CheckRequestID(id); (err == nil) != ok || (err != nil && !errors.Is(err, ErrBadRequestID)) {
			t.Errorf("istek kimliği %q: %v", id, err)
		}
	}
}

// Doğrulanamayan kayıt okunmaz: açık bir işlem olup olmadığı bilinemez, cüzdan yeni işlem
// imzalamaz. Kayıt kendiliğinden silinmez.
func TestLoadPendingRejects(t *testing.T) {
	k, other := testKey(t, "regtest"), testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	dir := t.TempDir()
	path := filepath.Join(dir, "cuzdan.json.pending.json")
	tx := signedTx(t, k, 1)
	if err := SavePending(path, p, "", &tx, time.Unix(1800000000, 0)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "kayit.json")
	load := func(content []byte, h Header, p *core.Params) error {
		t.Helper()
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
		pend, err := LoadPending(file, h, p)
		if (err == nil) == (pend == nil) {
			t.Fatalf("kayıt %v, hata %v: tam biri dönmeli", pend != nil, err)
		}
		if _, statErr := os.Stat(file); statErr != nil {
			t.Fatalf("kayıt okunurken silindi: %v", statErr)
		}
		return err
	}
	// Yeniden yazılmış ama değişmemiş kayıt okunur: aşağıdaki retler değişiklikten gelir.
	if err := load(edit(t, data, func(m map[string]any) {}), h, p); err != nil {
		t.Fatal(err)
	}

	set := func(name string, value any) func(m map[string]any) {
		return func(m map[string]any) { m[name] = value }
	}
	inTx := func(name string, value any) func(m map[string]any) {
		return func(m map[string]any) { m["transaction"].(map[string]any)[name] = value }
	}
	flipped := bytes.Clone(tx.Signature)
	flipped[len(flipped)-1] ^= 1
	second := signedTx(t, k, 2)
	cases := map[string][]byte{
		"boş dosya":                nil,
		"JSON değil":               []byte("kayıt"),
		"ikinci nesne":             append(bytes.Clone(data), "{}"...),
		"çok büyük":                append(bytes.Clone(data), bytes.Repeat([]byte(" "), maxPendingBytes)...),
		"bilinmeyen alan":          edit(t, data, set("note", "x")),
		"başka biçim":              edit(t, data, set("format", "qbtc-wallet")),
		"başka sürüm":              edit(t, data, set("version", 4)),
		"başka zincir":             edit(t, data, set("genesis", strings.Repeat("0", 64))),
		"genesis yok":              edit(t, data, func(m map[string]any) { delete(m, "genesis") }),
		"önceki sürüm, genesis'li": edit(t, data, set("version", 2)),
		"bozuk istek kimliği":      edit(t, data, set("request_id", "iki sözcük")),
		"eski sürüm, kimlik":       edit(t, data, set("version", 1)),
		"eski sürüm": edit(t, data, func(m map[string]any) {
			set("version", 1)(m)
			inTx("sender", "QBTC"+strings.Repeat("0", 40))(m)
		}),
		"başka ağ":          edit(t, data, set("network", "testnet")),
		"bozuk zaman":       edit(t, data, set("created", "dün")),
		"başka kimlik":      edit(t, data, set("txid", second.ID())),
		"değişmiş tutar":    edit(t, data, inTx("amount", 1)),
		"değişmiş ücret":    edit(t, data, inTx("fee", 0)),
		"değişmiş alıcı":    edit(t, data, inTx("receiver", other.AccountID())),
		"değişmiş nonce":    edit(t, data, inTx("nonce", 2)),
		"değişmiş süre":     edit(t, data, inTx("expiry_height", 501)),
		"değişmiş gönderen": edit(t, data, inTx("sender", other.AccountID())),
		// Kayıttaki işlem zincirdeki biçimindedir: gönderen ve alıcı hesap kimliğidir, adres metni
		// (aynı hesabınki bile) geçmez.
		"alıcı adres metni":    edit(t, data, inTx("receiver", AddressText("regtest", tx.Receiver))),
		"gönderen adres metni": edit(t, data, inTx("sender", string(k.Address()))),
		"bozuk imza":           edit(t, data, inTx("signature", base64.StdEncoding.EncodeToString(flipped))),
		"imzasız":              edit(t, data, inTx("signature", "")),
		"coinbase":             edit(t, data, inTx("is_coinbase", true)),
	}
	for name, bad := range cases {
		if err := load(bad, h, p); !errors.Is(err, ErrBadPending) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := LoadPending(dir, h, p); !errors.Is(err, ErrBadPending) {
		t.Errorf("dizin: %v", err)
	}
	// Hedefi olmayan sembolik bağ "kayıt yok" sayılmaz: o adda bir şey vardır, yerine kayıt yazılamaz.
	dangling := filepath.Join(dir, "bag.pending.json")
	if err := os.Symlink(filepath.Join(dir, "yok"), dangling); err != nil {
		t.Fatal(err)
	}
	if pend, err := LoadPending(dangling, h, p); !errors.Is(err, ErrBadPending) || pend != nil {
		t.Errorf("hedefsiz sembolik bağ: %v", err)
	}
	if pend, err := LoadPending(filepath.Join(dir, "hic-yok.pending.json"), h, p); err != nil || pend != nil {
		t.Errorf("olmayan dosya: %v", err)
	}
	// Adres biçimi değişmeden önce yazılmış kayıt (sürüm 1): hata dosyanın yolunu ve elle
	// silinebileceğini söyler; okuyan onu silmez (load bunu her kayıtta denetler).
	if err := load(cases["eski sürüm"], h, p); err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "elle silinebilir") {
		t.Errorf("eski sürümün kaydı: %v", err)
	}
	// Göndereni hesap kimliği olan sürüm 1 kaydı da okunmaz, ama işlemi bu zincirde geçerli
	// olabilir: silinebileceği söylenmez.
	// Göndereni ikisi de olmayan (bozulmuş) kayıtta da söylenmez.
	broken := edit(t, data, func(m map[string]any) { set("version", 1)(m); inTx("sender", "bozuk")(m) })
	for name, content := range map[string][]byte{"hesap kimlikli": cases["eski sürüm, kimlik"], "göndereni bozuk": broken} {
		if err := load(content, h, p); !errors.Is(err, ErrBadPending) || strings.Contains(err.Error(), "silinebilir") {
			t.Errorf("%s sürüm 1 kaydı: %v", name, err)
		}
	}

	// Kayıt başka cüzdanın ya da başka ağın başlığıyla okunmaz.
	for name, tc := range map[string]struct {
		h Header
		p *core.Params
	}{
		"başka cüzdan":       {testHeader(other), p},
		"başka ağın cüzdanı": {headerOn(t, "testnet", k), core.TestnetParams},
		"başka parametre":    {h, core.TestnetParams},
		"parametresiz":       {h, nil},
	} {
		if err := load(data, tc.h, tc.p); !errors.Is(err, ErrBadPending) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Başka ağ için imzalanmış işlem bu ağın kaydında geçmez. Aynı kuruluş, işlem bu ağ için
	// imzalandığında okunur.
	record := func(k *Key, p *core.Params) []byte {
		t.Helper()
		foreign := core.Transaction{Receiver: other.AccountID(), Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 500, Nonce: 1}
		if err := k.SignTx(&foreign, p); err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(pendingFile{Format: pendingFormat, Version: pendingVersion, Network: "regtest", Genesis: core.RegtestParams.GenesisHash, TxID: foreign.ID(),
			Created: "2026-12-24T00:00:00Z", Transaction: foreign})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := load(record(k, core.RegtestParams), h, p); err != nil {
		t.Fatalf("elle kurulan kayıt: %v", err)
	}
	tk := testKey(t, "testnet")
	if err := load(record(tk, core.TestnetParams), headerOn(t, "regtest", tk), p); !errors.Is(err, ErrBadPending) {
		t.Errorf("başka ağ için imzalanmış işlem: %v", err)
	}
}
