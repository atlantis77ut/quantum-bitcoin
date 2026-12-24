package wallet

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"quantum-bitcoin/core"
)

// testKDF sınamaların Argon2id parametreleridir; gerçek parametrelerle (256 MiB) her açılış
// saniyeler sürer. Gerçek parametreleri TestDefaultKDF dener.
var testKDF = KDFParams{Time: 1, MemoryKiB: 64, Threads: 1}

var testPassword = []byte("dogru at pil zimba 42")

func sealed(t *testing.T, k *Key) []byte {
	t.Helper()
	data, err := k.Seal(testPassword, testKDF)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// edit cüzdan dosyasının alanlarını değiştirir; dosyayı JSON nesnesi olarak ele alır, böylece
// biçimin tanımadığı alanlar da eklenebilir.
func edit(t *testing.T, data []byte, change func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	change(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSealOpen(t *testing.T) {
	k := testKey(t, "regtest")
	data := sealed(t, k)

	h, err := ReadHeader(data)
	if err != nil || h != testHeader(k) {
		t.Fatalf("başlık %+v, %v", h, err)
	}
	got, err := Open(data, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if got.Address() != k.Address() || got.Network() != k.Network() || got.RecoveryCode() != k.RecoveryCode() {
		t.Fatalf("açılan cüzdan %s %s, beklenen %s %s", got.Network(), got.Address(), k.Network(), k.Address())
	}
	// Açılan cüzdan imzalayabilir.
	tx := core.Transaction{Receiver: testKey(t, "regtest").AccountID(), Amount: 1, Fee: core.MempoolMinFee, ExpiryHeight: 200, Nonce: 1}
	if err := got.SignTx(&tx, core.RegtestParams); err != nil {
		t.Fatal(err)
	}

	for _, wrong := range []string{"", "dogru at pil zimba 43", "dogru at pil zimba 42 ", "DOGRU AT PIL ZIMBA 42"} {
		if _, err := Open(data, []byte(wrong)); !errors.Is(err, ErrWrongPassword) {
			t.Errorf("yanlış parola %q: %v", wrong, err)
		}
	}

	// Ana sır dosyada açık durmaz.
	for name, plain := range map[string]string{
		"base64":    base64.StdEncoding.EncodeToString(k.master),
		"onaltılık": hex.EncodeToString(k.master),
	} {
		if bytes.Contains(data, []byte(plain)) {
			t.Errorf("dosyada ana sır açık duruyor (%s)", name)
		}
	}
	// Her yazım yeni tuz ve nonce kullanır: aynı cüzdanın iki dosyası farklıdır.
	var a, b keyFile
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sealed(t, k), &b); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a.Salt, b.Salt) || bytes.Equal(a.Nonce, b.Nonce) || bytes.Equal(a.Ciphertext, b.Ciphertext) {
		t.Fatal("iki yazım aynı tuzu, nonce'u ya da şifreli metni üretti")
	}
	// Dosyada yalnızca biçimin alanları vardır.
	fields := map[string]any{}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"format", "version", "network", "address", "kdf", "kdf_params", "salt", "cipher", "nonce", "ciphertext"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("dosyada %s alanı yok", name)
		}
		delete(fields, name)
	}
	if len(fields) != 0 {
		t.Errorf("dosyada beklenmeyen alanlar: %v", fields)
	}
}

// Şifreli metin dışındaki alanlar da ana sırra bağlıdır: biri değişirse dosya açılmaz.
func TestOpenTampered(t *testing.T) {
	k, other := testKey(t, "regtest"), testKey(t, "regtest")
	data := sealed(t, k)
	flip := func(field string) func(m map[string]any) {
		return func(m map[string]any) {
			raw, err := base64.StdEncoding.DecodeString(m[field].(string))
			if err != nil {
				t.Fatal(err)
			}
			raw[len(raw)-1] ^= 1
			m[field] = base64.StdEncoding.EncodeToString(raw)
		}
	}
	params := func(name string, value int) func(m map[string]any) {
		return func(m map[string]any) { m["kdf_params"].(map[string]any)[name] = value }
	}
	for name, change := range map[string]func(m map[string]any){
		// Ağ ile adres birlikte, tutarlı biçimde değiştirilir (aynı hesabın testnet adresi): dosya
		// ayrıştırılır ama ek veri tutmaz. Yalnızca ağı değişen dosya daha önce, adres o ağın adresi
		// olmadığı için reddedilir (TestParseFileRejects).
		"ağ": func(m map[string]any) {
			m["network"], m["address"] = "testnet", string(headerOn(t, "testnet", k).Address)
		},
		"adres":             func(m map[string]any) { m["address"] = string(other.Address()) },
		"kdf geçişi":        params("time", 2),
		"kdf belleği":       params("memory_kib", 128),
		"kdf iş parçacığı":  params("threads", 2),
		"tuz":               flip("salt"),
		"nonce":             flip("nonce"),
		"şifreli metin":     flip("ciphertext"),
		"değişiklik yokken": func(m map[string]any) {},
	} {
		_, err := Open(edit(t, data, change), testPassword)
		if name == "değişiklik yokken" {
			if err != nil {
				t.Errorf("yeniden yazılmış ama değişmemiş dosya açılmadı: %v", err)
			}
			continue
		}
		if !errors.Is(err, ErrWrongPassword) {
			t.Errorf("%s değişmiş dosya: %v", name, err)
		}
	}
}

// Ana sır doğru çözüldüğü hâlde ondan türeyen adres dosyadakiyle uyuşmuyorsa (dosyayı yazan sürüm
// başka türetmişse) cüzdan açılmaz: yanlış adresle çalışmaktansa durur.
func TestOpenKeyMismatch(t *testing.T) {
	k, other := testKey(t, "regtest"), testKey(t, "regtest")
	var f keyFile
	if err := json.Unmarshal(sealed(t, k), &f); err != nil {
		t.Fatal(err)
	}
	f.Address = string(other.Address())
	aead, err := newAEAD(testPassword, f.Salt, f.KDFParams)
	if err != nil {
		t.Fatal(err)
	}
	f.Ciphertext = aead.Seal(nil, f.Nonce, k.master, f.aad())
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(data, testPassword); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("başka adrese bağlanmış ana sır: %v", err)
	}
}

func TestParseFileRejects(t *testing.T) {
	k := testKey(t, "regtest")
	data := sealed(t, k)
	text := string(k.Address())
	typo := text[:len(text)-1] + "q"
	if strings.HasSuffix(text, "q") {
		typo = text[:len(text)-1] + "p"
	}
	oldAddress := "QBTC" + strings.Repeat("0", 40)
	set := func(field string, value any) func(m map[string]any) {
		return func(m map[string]any) { m[field] = value }
	}
	params := func(time, memory, threads int) func(m map[string]any) {
		return set("kdf_params", map[string]any{"time": time, "memory_kib": memory, "threads": threads})
	}
	short := base64.StdEncoding.EncodeToString(make([]byte, 8))
	cases := map[string][]byte{
		"boş dosya":       nil,
		"JSON değil":      []byte("cüzdan"),
		"JSON dizisi":     []byte("[]"),
		"ikinci nesne":    append(bytes.Clone(data), "{}"...),
		"sondaki artık":   append(bytes.Clone(data), "x"...),
		"çok büyük":       append(bytes.Clone(data), bytes.Repeat([]byte(" "), maxFileBytes)...),
		"bilinmeyen alan": edit(t, data, set("master", "00")),
		"başka biçim":     edit(t, data, set("format", "qbtc-wallet-pending")),
		"başka sürüm":     edit(t, data, set("version", 3)),
		// Adres biçimi değişmeden önceki sürümün dosyası: sürüm 1 ve eski biçimli adres.
		"eski sürüm":    edit(t, data, func(m map[string]any) { m["version"], m["address"] = 1, oldAddress }),
		"başka kdf":     edit(t, data, set("kdf", "scrypt")),
		"başka şifre":   edit(t, data, set("cipher", "aes-256-gcm")),
		"mainnet":       edit(t, data, set("network", "mainnet")),
		"bilinmeyen ağ": edit(t, data, set("network", "signet")),
		"bozuk adres":   edit(t, data, set("address", "QBTC00")),
		// Adres alanı dosyanın ağının adresi olmalıdır, kanonik yazımıyla: hesap kimliği, eski
		// biçimli adres, yazımı bozuk adres, başka ağın adresi ve büyük harfli yazım geçmez.
		"eski biçimli adres": edit(t, data, set("address", oldAddress)),
		"hesap kimliği":      edit(t, data, set("address", k.AccountID())),
		"sağlaması bozuk":    edit(t, data, set("address", typo)),
		"başka ağın adresi":  edit(t, data, set("address", string(headerOn(t, "testnet", k).Address))),
		"yalnız ağ değişmiş": edit(t, data, set("network", "testnet")),
		"büyük harfli adres": edit(t, data, set("address", strings.ToUpper(text))),
		"boş adres":          edit(t, data, set("address", "")),
		"sıfır geçiş":        edit(t, data, params(0, 64, 1)),
		"çok geçiş":          edit(t, data, params(maxKDFTime+1, 64, 1)),
		"az bellek":          edit(t, data, params(1, 7, 1)),
		"çok bellek":         edit(t, data, params(1, maxMemoryKiB+1, 1)),
		"sıfır iş parçacığı": edit(t, data, params(1, 64, 0)),
		"çok iş parçacığı":   edit(t, data, params(1, 1024, maxKDFThreads+1)),
		"kısa tuz":           edit(t, data, set("salt", short)),
		"kısa nonce":         edit(t, data, set("nonce", short)),
		"kısa şifreli metin": edit(t, data, set("ciphertext", short)),
	}
	for name, bad := range cases {
		if _, err := Open(bad, testPassword); !errors.Is(err, ErrBadFile) {
			t.Errorf("%s (Open): %v", name, err)
		}
		if _, err := ReadHeader(bad); !errors.Is(err, ErrBadFile) {
			t.Errorf("%s (ReadHeader): %v", name, err)
		}
	}
	// Eski sürümün dosyası açılmaz; hata nedenini ve çıkış yolunu söyler: cüzdan yedek kodundan geri
	// getirilir, kod elde yoksa onu yalnızca eski sürüm gösterebilir.
	for _, open := range []func() error{
		func() error { _, err := ReadHeader(cases["eski sürüm"]); return err },
		func() error { _, err := Open(cases["eski sürüm"], testPassword); return err },
	} {
		err := open()
		if !errors.Is(err, ErrOldFile) || !strings.Contains(err.Error(), "qbtc-wallet restore") || !strings.Contains(err.Error(), "backup") {
			t.Errorf("eski sürümün dosyası: %v", err)
		}
	}
	// Sürümü bu sürümünki olan dosyada eski biçimli adres "eski dosya" sayılmaz: bozuk dosyadır.
	if _, err := ReadHeader(cases["eski biçimli adres"]); errors.Is(err, ErrOldFile) {
		t.Errorf("eski biçimli adres taşıyan sürüm 2 dosyası eski dosya sayıldı: %v", err)
	}
	// Mainnet dosyası bu sürümde açılmaz ve nedenini söyler.
	if _, err := ReadHeader(cases["mainnet"]); !errors.Is(err, ErrMainnetClosed) {
		t.Errorf("mainnet dosyası: %v", err)
	}
}

func TestKDFParams(t *testing.T) {
	if d := DefaultKDF(); d != (KDFParams{Time: 3, MemoryKiB: 256 << 10, Threads: 4}) || d.validate() != nil {
		t.Fatalf("varsayılan parametreler %+v, %v", d, d.validate())
	}
	k := testKey(t, "regtest")
	for _, p := range []KDFParams{
		{},
		{Time: 0, MemoryKiB: 64, Threads: 1},
		{Time: maxKDFTime + 1, MemoryKiB: 64, Threads: 1},
		{Time: 1, MemoryKiB: 7, Threads: 1},
		{Time: 1, MemoryKiB: 31, Threads: 4},
		{Time: 1, MemoryKiB: maxMemoryKiB + 1, Threads: 1},
		{Time: 1, MemoryKiB: 64, Threads: 0},
		{Time: 1, MemoryKiB: 1024, Threads: maxKDFThreads + 1},
	} {
		if _, err := k.Seal(testPassword, p); !errors.Is(err, ErrBadKDF) {
			t.Errorf("%+v: %v", p, err)
		}
	}
	for _, p := range []KDFParams{{Time: 1, MemoryKiB: 8, Threads: 1}, {Time: maxKDFTime, MemoryKiB: 32, Threads: 4}} {
		if err := p.validate(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
}

// Gerçek parametrelerle (256 MiB) yazılan dosya açılır.
func TestDefaultKDF(t *testing.T) {
	if testing.Short() {
		t.Skip("256 MiB'lık Argon2id iki kez çalışır")
	}
	k := testKey(t, "testnet")
	data, err := k.Seal(testPassword, DefaultKDF())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(data, testPassword)
	if err != nil || got.Address() != k.Address() {
		t.Fatalf("varsayılan parametrelerle açılış: %v", err)
	}
}

func TestWriteNew(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cuzdan.json")
	if err := WriteNew(path, []byte("bir")); err != nil {
		t.Fatal(err)
	}
	// Var olan dosyanın üzerine yazılmaz; içeriği değişmez.
	if err := WriteNew(path, []byte("iki")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("var olan dosyaya yazım: %v", err)
	}
	if got, err := ReadFile(path); err != nil || string(got) != "bir" {
		t.Fatalf("içerik %q, %v", got, err)
	}
	// Geçici dosya kalmaz: dizinde yalnızca yazılan dosya vardır.
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "cuzdan.json" {
		t.Fatalf("dizinde beklenmeyen dosyalar: %v, %v", entries, err)
	}
	// Dosya yalnızca sahibine açıktır.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("izinler %v", fi.Mode().Perm())
	}
	if err := CheckPrivate(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivate(path); !errors.Is(err, ErrLooseMode) {
		t.Fatalf("gruba açık dosya: %v", err)
	}
	if err := WriteNew(filepath.Join(dir, "yok", "cuzdan.json"), []byte("bir")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("olmayan dizine yazım: %v", err)
	}
	// Asıl addaki sembolik bağ izlenmez: hedefi olmasa da "dosya var" sayılır, hedef oluşmaz.
	target, link := filepath.Join(dir, "hedef.json"), filepath.Join(dir, "bag.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := WriteNew(link, []byte("bir")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("sembolik bağa yazım: %v", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sembolik bağın hedefi oluştu: %v", err)
	}
}

// WriteNew içeriği geçici adla yazıp asıl ada bağlar: asıl ad göründüğü anda içerik tamdır. Dizin
// diske indirilemezse dosya geri alınır.
func TestWriteNewAtomic(t *testing.T) {
	origLink, origSync := linkFile, syncParent
	t.Cleanup(func() { linkFile, syncParent = origLink, origSync })
	dir := t.TempDir()
	path, data := filepath.Join(dir, "kayit.json"), []byte("içeriğin tamamı")

	linked := false
	linkFile = func(tmp, target string) error {
		linked = true
		if _, err := os.Lstat(path); target != path || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("bağlanmadan önce: hedef %q, asıl ad: %v", target, err)
		}
		if got, err := os.ReadFile(tmp); err != nil || !bytes.Equal(got, data) {
			t.Errorf("geçici dosya bağlanırken tam değil: %q, %v", got, err)
		}
		return origLink(tmp, target)
	}
	if err := WriteNew(path, data); err != nil || !linked {
		t.Fatalf("WriteNew: %v (bağ kuruldu: %v)", err, linked)
	}
	if got, err := ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("içerik %q, %v", got, err)
	}

	// Dizin diske indirilemezse dosya asıl adda kalmaz ve hata döner.
	failed := errors.New("dizin diske indirilemedi")
	linkFile, syncParent = origLink, func(string) error { return failed }
	if err := WriteNew(filepath.Join(dir, "geri-alinan.json"), data); !errors.Is(err, failed) {
		t.Fatalf("diske indirilemeyen dosya: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "kayit.json" {
		t.Fatalf("dizinde beklenmeyen dosyalar: %v, %v", entries, err)
	}
}

func TestReadFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadFile(filepath.Join(dir, "yok.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("olmayan dosya: %v", err)
	}
	if _, err := ReadFile(dir); !errors.Is(err, ErrBadFile) {
		t.Fatalf("dizin: %v", err)
	}
	big := filepath.Join(dir, "buyuk.json")
	if err := os.WriteFile(big, make([]byte, maxFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(big); !errors.Is(err, ErrBadFile) {
		t.Fatalf("çok büyük dosya: %v", err)
	}
	limit := filepath.Join(dir, "sinir.json")
	if err := os.WriteFile(limit, make([]byte, maxFileBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadFile(limit); err != nil || len(data) != maxFileBytes {
		t.Fatalf("sınırdaki dosya: %d bayt, %v", len(data), err)
	}
}
