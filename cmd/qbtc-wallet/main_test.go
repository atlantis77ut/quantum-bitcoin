package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/network"
	"quantum-bitcoin/wallet"
)

// testKDF sınamaların Argon2id parametreleridir; gerçek parametrelerle (256 MiB) her açılış
// saniyeler sürer.
var testKDF = wallet.KDFParams{Time: 1, MemoryKiB: 64, Threads: 1}

// testNow komutların gördüğü saattir: regtest genesis'inden otuz gün sonrası.
var testNow = time.Unix(core.RegtestParams.GenesisTimestamp+30*24*60*60, 0)

const testPassword = "dogru at pil zimba 42"

// result bir komutun çıkış kodu ve iki çıktısıdır.
type result struct {
	code     int
	out, err string
}

func (r result) String() string {
	return fmt.Sprintf("çıkış kodu %d\n--- stdout\n%s--- stderr\n%s", r.code, r.out, r.err)
}

// want çıkış kodunu ve çıktıda (stdout ya da stderr) geçmesi gereken parçaları denetler.
func (r result) want(t *testing.T, code int, parts ...string) result {
	t.Helper()
	if r.code != code {
		t.Fatalf("çıkış kodu %d, beklenen %d\n%v", r.code, code, r)
	}
	for _, part := range parts {
		if !strings.Contains(r.out+r.err, part) {
			t.Fatalf("çıktıda %q yok\n%v", part, r)
		}
	}
	return r
}

// lazyReader içeriğini ilk okumada üretir: yanıtı komutun o ana kadarki çıktısına bağlı girdiler
// (ekrandan okunup yeniden yazılan yedek kodu) için.
type lazyReader struct {
	fill func() string
	r    *strings.Reader
}

func (l *lazyReader) Read(p []byte) (int, error) {
	if l.r == nil {
		l.r = strings.NewReader(l.fill())
	}
	return l.r.Read(p)
}

// cliReply komutu sınama ortamında çalıştırır: standart girdi bir terminal değildir, saat
// testNow'dır, cüzdan dosyaları hızlı parametrelerle şifrelenir. Girdi, ilk okunduğu anda
// reply'ın komutun o ana kadarki standart çıktısından ürettiği metindir.
func cliReply(t *testing.T, reply func(out string) string, args ...string) result {
	t.Helper()
	return cliOn(t, -1, reply, args...)
}

// fakeTTY sınamalarda "standart girdi bir terminal" demek için verilen tanıtıcıdır. Açık bir dosyayı
// göstermez: girdi yine reply'dan okunur, parolayı terminalden okumaya kalkan komut hata alır.
const fakeTTY = 1 << 30

// noQueue sahte terminalin (fakeTTY) girdi kuyruğudur: boştur ve beklemez. Sahte terminalde komutun
// henüz okumadığı girdi okuyucunun arabelleğinde durur.
type noQueue struct{}

// fakeIntr sahte terminallerin kesme karakteridir (Ctrl-C).
const fakeIntr = 0x03

func (noQueue) mute() (int, func() error, error) {
	return fakeIntr, func() error { return nil }, nil
}

func (noQueue) raw() (func() error, error) {
	return func() error { return nil }, nil
}

func (noQueue) discard(time.Duration, int) (int, bool, bool, error) {
	return 0, false, false, nil
}

// cliOn cliReply'ın gövdesidir; tty komutun standart girdi için gördüğü terminal tanıtıcısıdır
// (terminal değilse -1).
func cliOn(t *testing.T, tty int, reply func(out string) string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	a := &app{
		in:    bufio.NewReader(&lazyReader{fill: func() string { return reply(out.String()) }}),
		out:   &out,
		err:   &errb,
		tty:   tty,
		now:   func() time.Time { return testNow },
		kdf:   testKDF,
		queue: noQueue{},
	}
	code := a.run(args)
	return result{code, out.String(), errb.String()}
}

// cli komutu stdin girdisiyle çalıştırır.
func cli(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	return cliReply(t, func(string) string { return stdin }, args...)
}

// cliTTY komutu, standart girdisi bir terminalmiş ve stdin oradan yazılmış gibi çalıştırır: yanıtını
// yalnızca terminalden okuyan komut (review) için.
func cliTTY(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	return cliOn(t, fakeTTY, func(string) string { return stdin }, args...)
}

// passFile parolayı taşıyan bir dosya yazar ve yolunu döndürür.
func passFile(t *testing.T, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "parola")
	if err := os.WriteFile(path, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// codeIn komutun çıktısındaki yedek kodunu (etiket satırı ve üç grup satırı) bulur.
func codeIn(t *testing.T, out string) string {
	t.Helper()
	i := strings.Index(out, "kuantbtc-yedek-v1 ")
	if i < 0 {
		t.Fatalf("çıktıda yedek kodu yok:\n%s", out)
	}
	lines := strings.SplitN(out[i:], "\n", 5)
	if len(lines) < 5 {
		t.Fatalf("çıktıdaki yedek kodu eksik:\n%s", out)
	}
	return strings.Join(lines[:4], "\n")
}

// flipDigit kodun group numaralı grubunun (1'den başlar) pos numaralı hanesini değiştirir; kodu
// tek satırda döndürür.
func flipDigit(code string, group, pos int) string {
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

// newWallet regtest'te cüzdan oluşturur; dosyanın yolunu, adresini ve yedek kodunu döndürür.
func newWallet(t *testing.T, pass string) (path, address, code string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "cuzdan.json")
	r := cli(t, "", "new", "-wallet", path, "-network", "regtest", "-password-file", pass, "-skip-backup-check").want(t, exitOK, "Cüzdan hazır")
	address = strings.TrimSpace(cli(t, "", "address", "-wallet", path).want(t, exitOK).out)
	return path, address, codeIn(t, r.out)
}

// newAddress yeni bir regtest adresidir (alıcı ya da madenci olarak).
func newAddress(t *testing.T) string {
	t.Helper()
	k, err := wallet.NewKey("regtest")
	if err != nil {
		t.Fatal(err)
	}
	return string(k.Address())
}

// regtestAddress regtest adresinin yazımıdır: önek, ayırıcı ve adres alfabesinden 59 karakter.
var regtestAddress = regexp.MustCompile(`^rkuant1[qpzry9x8gf2tvdw0s3jn54khce6mua7l]{59}$`)

// accountOf regtest adresinin gösterdiği hesap kimliğidir. Sınamalar kullanıcının gördüğü adres
// metnini taşır; düğümün içi (zincir, havuz) hesap kimliğiyle çalışır.
func accountOf(t *testing.T, text string) string {
	t.Helper()
	id, err := address.Decode("regtest", text)
	if err != nil {
		t.Fatalf("%q regtest adresi değil: %v", text, err)
	}
	return id
}

// addressOn regtest adresinin gösterdiği hesabın network ağındaki adresidir.
func addressOn(t *testing.T, network, text string) string {
	t.Helper()
	out, err := address.Encode(network, accountOf(t, text))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// node sınamaların düğümüdür: regtest zinciri ve işlem havuzu, düğümün gerçek HTTP API'siyle
// sunulur.
type node struct {
	t  *testing.T
	bc *core.Blockchain
	mp *core.Mempool
}

func newNode(t *testing.T) *node {
	t.Helper()
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	return &node{t: t, bc: bc, mp: core.NewMempool(bc)}
}

// url düğümün API'sini yeni bir sunucuda açar ve adresini döndürür. Her komut yeni bir adrese
// gider: her sunucunun kendi istek sınırlayıcısı vardır, sınamalar düğümün istek sınırına
// takılmaz. wrap verilirse API'nin önüne geçer (araya giren arızalar için).
func (n *node) url(wrap ...func(http.Handler) http.Handler) string {
	n.t.Helper()
	api := network.NewAPIServer(":0", n.bc)
	api.Mempool = n.mp
	h := api.Handler()
	for _, w := range wrap {
		h = w(h)
	}
	srv := httptest.NewServer(h)
	n.t.Cleanup(srv.Close)
	return srv.URL
}

// mine havuzdaki işlemleri alarak count blok kazar; ödüller miner adresine gider.
func (n *node) mine(count int, miner string) {
	n.t.Helper()
	id := accountOf(n.t, miner)
	for i := 0; i < count; i++ {
		txs, err := n.mp.Select(core.MaxTxPerBlock)
		if err != nil {
			n.t.Fatal(err)
		}
		if _, err := n.bc.AddBlock(txs, id); err != nil {
			n.t.Fatal(err)
		}
	}
}

// fund addr'ye harcanabilir bir kazım ödülü (regtest'te 50 KUANTBTC) kazandırır.
func (n *node) fund(addr string) {
	n.t.Helper()
	n.mine(1, addr)
	n.mine(int(core.RegtestParams.CoinbaseMaturity), newAddress(n.t))
}

// pooled havuzda bekleyen işlem sayısıdır.
func (n *node) pooled() int {
	n.t.Helper()
	count, err := n.mp.Len()
	if err != nil {
		n.t.Fatal(err)
	}
	return count
}

// balance adresin onaylı bakiyesidir.
func (n *node) balance(addr string) int64 {
	n.t.Helper()
	bal, err := n.bc.GetBalance(accountOf(n.t, addr))
	if err != nil {
		n.t.Fatal(err)
	}
	return bal
}

func TestUsage(t *testing.T) {
	cli(t, "").want(t, exitUsage, "Kullanım:")
	cli(t, "", "help").want(t, exitOK, "Kullanım:")
	cli(t, "", "mint").want(t, exitUsage, `bilinmeyen komut: "mint"`)
	for _, cmd := range []string{"new", "restore", "backup", "address", "info", "send", "pending", "review"} {
		cli(t, "", cmd, "-h").want(t, exitOK, "-wallet")
		cli(t, "", cmd).want(t, exitUsage, "gerekli")
		cli(t, "", cmd, "-boyle-secenek-yok").want(t, exitUsage)
		cli(t, "", cmd, "-wallet", "x", "fazla").want(t, exitUsage, "beklenmeyen argüman")
	}
	// Birlikte kullanılamayan ya da yazımı bozuk seçenekler dosyaya ve düğüme bakılmadan reddedilir.
	cli(t, "", "pending", "-wallet", "x", "-reconcile", "-close").want(t, exitUsage, "-reconcile ile -close birlikte kullanılmaz")
	cli(t, "", "pending", "-wallet", "x", "-id", "iki sözcük").want(t, exitUsage, "istek kimliği geçersiz")
	cli(t, "", "send", "-wallet", "x", "-to", "y", "-amount", "1", "-id", strings.Repeat("a", 65)).want(t, exitUsage, "istek kimliği geçersiz")
	cli(t, "", "send", "-wallet", "x", "-to", "y", "-amount", "1", "-repeat-of", "abc").want(t, exitUsage, "-repeat-of bir işlem kimliği olmalı")
	var out, errb bytes.Buffer
	if code := run([]string{"help"}, strings.NewReader(""), &out, &errb); code != exitOK || !strings.Contains(out.String(), "Kullanım:") {
		t.Fatalf("run: çıkış kodu %d\n%s%s", code, out.String(), errb.String())
	}
}

func TestHelpers(t *testing.T) {
	p := core.RegtestParams // blok süresi 60 sn
	for blocks, want := range map[int64]string{
		0:    "yaklaşık 1 dakika",
		1:    "yaklaşık 1 dakika",
		119:  "yaklaşık 119 dakika",
		120:  "yaklaşık 2 saat",
		149:  "yaklaşık 2 saat",
		150:  "yaklaşık 3 saat",
		1447: "yaklaşık 24 saat",
	} {
		if got := roughly(blocks, p); got != want {
			t.Errorf("roughly(%d) = %q, beklenen %q", blocks, got, want)
		}
	}
	// Adres önek (ayırıcıyla) ve beşer karakterlik gruplar olarak gösterilir; ayırıcısı olmayan
	// metin olduğu gibi kalır. Gruplar yalnızca gösterimdir: boşluklar atılınca adresin kendisidir.
	for addr, want := range map[string]string{
		"":               "",
		"rkuant":         "rkuant",
		"rkuant1":        "rkuant1",
		"rkuant1qpzry9x": "rkuant1 qpzry 9x",
		"kuant1qpzry":    "kuant1 qpzry",
		testReceiver:     "rkuant1 q8a44 azmec a3la2 06wap 9qcr0 cj8xm g0u5y 6ygdw 4076a 3q8ed 6sg6x j3gf",
	} {
		if got := groupAddress(addr); got != want {
			t.Errorf("groupAddress(%q) = %q, beklenen %q", addr, got, want)
		}
	}
	for i := 0; i < 5; i++ {
		addr := newAddress(t)
		parts := strings.Fields(groupAddress(addr))
		if strings.Join(parts, "") != addr || parts[0] != "rkuant1" || len(parts) != 13 || len(parts[12]) != 4 {
			t.Errorf("groupAddress(%q) = %q", addr, groupAddress(addr))
		}
	}
	// Düğümden ya da dosyadan gelen metin ekrana yazılmadan önce terminali etkileyen
	// karakterlerden arındırılır.
	if got := printable("a\x1b[31mb\nc\u202ed\x00"); got != "a[31mbcd" {
		t.Errorf("printable = %q", got)
	}
	// Yedek kodu boş satıra ya da girdinin sonuna kadar okunur; baştaki boş satırlar atlanır.
	a := &app{in: bufio.NewReader(strings.NewReader("\n\n  a b\nc\n\nd\n"))}
	if first, second, third := a.readCode(), a.readCode(), a.readCode(); first != "a b c" || second != "d" || third != "" {
		t.Errorf("readCode: %q, %q, %q", first, second, third)
	}
	// Başka bir istek kimliğiyle yapılmış aynı ödeme, bloğu düğümün ucundan bir günlük bloktan az
	// gerideyse "yakın zamanda" sayılır; sonradan onaylanmış kayıtta düğümün gösterdiği blok geçerlidir.
	day := p.DefaultTxLifetime()
	paid := &wallet.Duplicate{Record: wallet.Record{Height: 100}}
	late := &wallet.Duplicate{Late: true, Height: 100}
	for tip, want := range map[int64]bool{50: true, 100: true, 100 + day - 1: true, 100 + day: false, 100 + 10*day: false} {
		if paidRecently(paid, tip, p) != want || paidRecently(late, tip, p) != want {
			t.Errorf("paidRecently(uç %d): beklenen %v", tip, want)
		}
	}
}

// Bağımsız betiğin (scripts/adres_vektor.py) boş açık anahtar için verdiği hesap kimliği ve onun
// regtest adresi (address/testdata/vectors.json).
const (
	testReceiverID = "01fb5af45bce3b1ff54fd3ba1283037e24736d0fe509a221aeabfdaec407cb7504"
	testReceiver   = "rkuant1q8a44azmeca3la206wap9qcr0cj8xmg0u5y6ygdw4076a3q8ed6sg6xj3gf"
)

// printPending'in her durum için yazdığı özet.
func TestPrintPending(t *testing.T) {
	p := core.RegtestParams
	report := func(state wallet.PendingState, tip int64) *wallet.PendingReport {
		tx := core.Transaction{Receiver: testReceiverID, Amount: 7 * core.Coin, Fee: 1000, ExpiryHeight: 500, Nonce: 3}
		return &wallet.PendingReport{State: state, TipHeight: tip, Pending: &wallet.Pending{TxID: strings.Repeat("ab", 32), Created: testNow, Tx: tx}}
	}
	show := func(r *wallet.PendingReport) string {
		var out bytes.Buffer
		(&app{out: &out}).printPending(r, p)
		return out.String()
	}
	check := func(name, out string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(out, part) {
				t.Errorf("%s: çıktıda %q yok:\n%s", name, part, out)
			}
		}
	}

	// Açık işlemde kalan süre: son geçerli yükseklik + ExpiryDepth + 1 − uç.
	open := show(report(wallet.PendingOpen, 400))
	check("açık", open, strings.Repeat("ab", 32), "Tutar: 7.00000000 KUANTBTC, ücret: 0.00001000 KUANTBTC, nonce: 3", "son geçerli yükseklik: 500",
		"Durum: AÇIK. Henüz onaylanmadı (düğümün ucu 400)", "107 blok sonra (yaklaşık 107 dakika)", "  Alıcı: "+testReceiver+"\n")
	// Kayıttaki işlem alıcıyı hesap kimliğiyle taşır; kullanıcıya adres gösterilir, kimlik değil.
	if strings.Contains(open, testReceiverID) {
		t.Errorf("özet hesap kimliğini gösteriyor:\n%s", open)
	}
	if strings.Contains(open, "yeniden gönderildi") {
		t.Errorf("yeniden gönderilmeyen işlem için gönderim satırı yazıldı:\n%s", open)
	}
	for tip, want := range map[int64]string{500: "7 blok daha (yaklaşık 7 dakika)", 506: "1 blok daha (yaklaşık 1 dakika)"} {
		check(fmt.Sprintf("uç %d", tip), show(report(wallet.PendingOpen, tip)), "Durum: AÇIK.", "artık yeni bir bloğa giremez", want)
	}
	check("süresi dolmuş", show(report(wallet.PendingExpired, 507)), "Durum: SÜRESİ DOLDU.", "bu ödeme yapılmadı")
	confirmed := report(wallet.PendingConfirmed, 450)
	confirmed.Height, confirmed.Confirmations = 440, 11
	check("onaylanmış", show(confirmed), "Durum: ONAYLANDI. 440 yüksekliğindeki blokta, 11 onay (düğümün ucu 450).")

	// Yeniden gönderimin sonucu.
	again := report(wallet.PendingOpen, 400)
	again.Resubmitted = true
	check("havuza alındı", show(again), "yeniden gönderildi ve havuza alındı")
	again.SubmitErr = &wallet.NodeError{Status: http.StatusConflict, Message: "işlem zaten havuzda"}
	check("zaten havuzda", show(again), "düğüm onu zaten biliyor", "(yanıt: işlem zaten havuzda)")
	again.SubmitErr = &wallet.NodeError{Status: http.StatusServiceUnavailable, Message: "düğüm senkronize değil\x1b[2J"}
	out := show(again)
	check("reddedildi", out, "yeniden gönderildi; yanıt: düğüm 503 döndürdü: düğüm senkronize değil[2J")
	if strings.Contains(out, "\x1b") {
		t.Errorf("düğümün metni süzülmeden yazıldı: %q", out)
	}
}

func TestNewWallet(t *testing.T) {
	pass := passFile(t, testPassword)
	path := filepath.Join(t.TempDir(), "cuzdan.json")
	// Yedek kodu ekrandan okunup yeniden yazılır (kâğıda yazıp kâğıttan okumanın yerine).
	typed := func(out string) string { return codeIn(t, out) + "\n" }
	r := cliReply(t, typed, "new", "-wallet", path, "-network", "regtest", "-password-file", pass).
		want(t, exitOK, "YEDEK KODU", "Yedek kodu doğru yazıldı.", "Cüzdan hazır: "+path, "Ağ: regtest")
	code := codeIn(t, r.out)
	if err := wallet.CheckPrivate(path); err != nil {
		t.Fatal(err)
	}

	// address parola istemez; standart çıktıya yalnızca adresi yazar (betikler için).
	addr := cli(t, "", "address", "-wallet", path).want(t, exitOK, "regtest ağı")
	address := strings.TrimSpace(addr.out)
	if addr.out != address+"\n" || !regtestAddress.MatchString(address) || !strings.Contains(r.out, "Adres: "+address+"\n") {
		t.Fatalf("address çıktısı %q, new çıktısı:\n%s", addr.out, r.out)
	}
	// address -verify adresi parolayla açılan ana sırdan türetir ve yedek kodunu göstermez.
	verified := cli(t, "", "address", "-wallet", path, "-verify", "-password-file", pass).want(t, exitOK, "ana sırdan türetildi")
	if verified.out != address+"\n" || strings.Contains(verified.out+verified.err, "kuantbtc-yedek-v1") {
		t.Fatalf("address -verify çıktısı:\n%v", verified)
	}
	cli(t, "", "address", "-wallet", path, "-verify", "-password-file", passFile(t, "baska bir parola 99")).want(t, exitError, "parola yanlış")
	// -verify'ı unutan betik doğrulanmamış adresi sessizce almaz.
	cli(t, "", "address", "-wallet", path, "-password-file", pass).want(t, exitUsage, "-password-file yalnızca -verify ile kullanılır")
	// Dosyadaki açık adres alanı değiştirilirse address onu olduğu gibi yazar; address -verify
	// reddeder.
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	forged, other := filepath.Join(t.TempDir(), "sahte.json"), newAddress(t)
	if err := os.WriteFile(forged, bytes.Replace(stored, []byte(address), []byte(other), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	cli(t, "", "address", "-wallet", forged).want(t, exitOK, other)
	cli(t, "", "address", "-wallet", forged, "-verify", "-password-file", pass).want(t, exitError, "cüzdan dosyası değiştirilmiş")

	// backup kodu yeniden gösterir.
	b := cli(t, "", "backup", "-wallet", path, "-password-file", pass).want(t, exitOK, "Adres: "+address)
	if codeIn(t, b.out) != code {
		t.Fatal("backup başka bir kod gösterdi")
	}
	// backup -verify kâğıttaki kodu denetler ve kodu göstermez.
	v := cli(t, code+"\n", "backup", "-wallet", path, "-password-file", pass, "-verify").want(t, exitOK, "Kâğıttaki kod doğru")
	if strings.Contains(v.out+v.err, "kuantbtc-yedek-v1") {
		t.Fatal("backup -verify kodu gösterdi")
	}
	// Yanlış yazılmış kodda hangi grubun yanlış olduğu söylenir.
	cli(t, flipDigit(code, 5, 1)+"\n", "backup", "-wallet", path, "-password-file", pass, "-verify").want(t, exitError, "yanlış gruplar: 5")
	cli(t, "", "backup", "-wallet", path, "-password-file", pass, "-verify").want(t, exitError)

	// Yanlış parola ya da parolasız çağrı kodu göstermez.
	for _, r := range []result{
		cli(t, "", "backup", "-wallet", path, "-password-file", passFile(t, "baska bir parola 99")).want(t, exitError, "parola yanlış"),
		cli(t, testPassword+"\n", "backup", "-wallet", path).want(t, exitError, "-password-file"),
	} {
		if strings.Contains(r.out+r.err, "kuantbtc-yedek-v1") {
			t.Fatalf("kod gösterildi:\n%v", r)
		}
	}
	cli(t, "", "backup", "-wallet", filepath.Join(t.TempDir(), "yok.json"), "-password-file", pass).want(t, exitError)
	cli(t, "", "address", "-wallet", pass).want(t, exitError, "cüzdan dosyası geçersiz")
}

func TestNewWalletRejects(t *testing.T) {
	pass := passFile(t, testPassword)
	dir := t.TempDir()
	path := filepath.Join(dir, "cuzdan.json")
	create := func(extra ...string) result {
		t.Helper()
		return cli(t, "", append([]string{"new", "-wallet", path, "-skip-backup-check"}, extra...)...)
	}
	// Bu sürüm mainnet cüzdanı açmaz.
	create("-network", "mainnet", "-password-file", pass).want(t, exitError, "mainnet cüzdanı bu sürümle açılamaz")
	create("-network", "signet", "-password-file", pass).want(t, exitError, "bilinmeyen ağ")
	create("-password-file", pass).want(t, exitUsage, "-wallet ve -network gerekli")
	// Parola kuralı.
	create("-network", "regtest", "-password-file", passFile(t, "kisa parola")).want(t, exitError, "parola kurala uymuyor")
	create("-network", "regtest", "-password-file", passFile(t, "türkçe harfli parola")).want(t, exitError, "parola kurala uymuyor")
	create("-network", "regtest", "-password-file", filepath.Join(dir, "yok")).want(t, exitError)
	create("-network", "regtest").want(t, exitError, "-password-file")
	if fileExists(t, path) {
		t.Fatal("reddedilen komut cüzdan dosyası oluşturdu")
	}

	// Var olan dosyanın üzerine yazılmaz.
	if err := os.WriteFile(path, []byte("başka bir dosya"), 0o600); err != nil {
		t.Fatal(err)
	}
	create("-network", "regtest", "-password-file", pass).want(t, exitError, "zaten var")
	cli(t, "", "restore", "-wallet", path, "-password-file", pass).want(t, exitError, "zaten var")
	if data, err := os.ReadFile(path); err != nil || string(data) != "başka bir dosya" {
		t.Fatalf("var olan dosya değişti: %q, %v", data, err)
	}

	// Yedek kodu üç denemede doğru yazılmazsa komut hata verir; dosya oluşmuştur ve kod backup
	// ile yeniden görülebilir.
	path = filepath.Join(dir, "dogrulanmamis.json")
	wrong := func(out string) string {
		bad := flipDigit(codeIn(t, out), 3, 0)
		return bad + "\n" + bad + "\n" + bad + "\n" + codeIn(t, out) + "\n"
	}
	r := cliReply(t, wrong, "new", "-wallet", path, "-network", "regtest", "-password-file", pass).
		want(t, exitError, "yedek kodu doğrulanmadı", "yanlış gruplar: 3", "yedek kodu doğrulanamadı")
	if strings.Count(r.err, "Kod tutmadı") != codeAttempts || strings.Contains(r.out, "Cüzdan hazır") {
		t.Fatalf("üç yanlış deneme:\n%v", r)
	}
	if b := cli(t, "", "backup", "-wallet", path, "-password-file", pass).want(t, exitOK); codeIn(t, b.out) != codeIn(t, r.out) {
		t.Fatal("doğrulanmamış cüzdanın kodu backup ile görülemedi")
	}
	// İkinci denemede doğru yazılan kod kabul edilir.
	path = filepath.Join(dir, "ikinci-deneme.json")
	retry := func(out string) string {
		return flipDigit(codeIn(t, out), 18, 3) + "\n\n" + codeIn(t, out) + "\n"
	}
	r = cliReply(t, retry, "new", "-wallet", path, "-network", "regtest", "-password-file", pass).
		want(t, exitOK, "yanlış gruplar: 18", "Yedek kodu doğru yazıldı.")
	if strings.Count(r.err, "Kod tutmadı") != 1 {
		t.Fatalf("bir yanlış deneme:\n%v", r)
	}
}

func TestRestore(t *testing.T) {
	pass := passFile(t, testPassword)
	orig, address, code := newWallet(t, pass)
	dir := t.TempDir()
	restore := func(name, typed, pw string) result {
		t.Helper()
		return cli(t, typed, "restore", "-wallet", filepath.Join(dir, name), "-password-file", pw)
	}

	// Kod başka bir dosyaya, başka bir parolayla aynı cüzdanı geri getirir.
	newPass := passFile(t, "yepyeni bir parola 7")
	restore("geri.json", code+"\n", newPass).want(t, exitOK, "Kod geçerli.", "Ağ: regtest", "Adres: "+address, "Cüzdan geri getirildi")
	path := filepath.Join(dir, "geri.json")
	if err := wallet.CheckPrivate(path); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(cli(t, "", "address", "-wallet", path).want(t, exitOK).out); got != address {
		t.Fatalf("geri getirilen cüzdanın adresi %s, beklenen %s", got, address)
	}
	if b := cli(t, "", "backup", "-wallet", path, "-password-file", newPass).want(t, exitOK); codeIn(t, b.out) != code {
		t.Fatal("geri getirilen cüzdanın kodu farklı")
	}
	cli(t, "", "backup", "-wallet", path, "-password-file", pass).want(t, exitError, "parola yanlış")
	// Büyük harf ve dağınık boşluk kabul edilir.
	restore("daginik.json", "\n  "+strings.ToUpper(strings.ReplaceAll(code, " ", "\t  "))+"\n", pass).want(t, exitOK, "Adres: "+address)

	// Tek hanesi yanlış kodla cüzdan oluşmaz; sağlamayı tutturan düzeltme önerilir.
	bad := flipDigit(code, 5, 2)
	suggestion := "öneri 1: 5. grup " + strings.Fields(bad)[6] + " yerine " + strings.Fields(code)[6]
	r := restore("tek-hane.json", bad+"\n", pass).want(t, exitError, "sağlaması tutmuyor", suggestion)
	if strings.Contains(r.err, "öneri 2") || strings.Contains(r.out, "Adres:") {
		t.Fatalf("tek hanesi yanlış kod:\n%v", r)
	}
	// Yazımı bozuk kod: hangi grubun bozuk olduğu söylenir.
	fields := strings.Fields(code)
	restore("eksik.json", strings.Join(fields[:19], " ")+"\n", pass).want(t, exitError, "17 grup var, 18 olmalı")
	short := append([]string(nil), fields...)
	short[4] = short[4][:3]
	restore("kisa-grup.json", strings.Join(short, " ")+"\n", pass).want(t, exitError, "3. grup")
	restore("bos.json", "", pass).want(t, exitError, "kuantbtc-yedek-v1")
	// Başka ağın adıyla yazılan kod geçmez: ağ adı sağlamanın parçasıdır. Mainnet kodu bu sürümle
	// açılmaz.
	restore("baska-ag.json", strings.Replace(code, "regtest", "testnet", 1)+"\n", pass).want(t, exitError, "sağlaması tutmuyor")
	restore("mainnet.json", strings.Replace(code, "regtest", "mainnet", 1)+"\n", pass).want(t, exitError, "mainnet cüzdanı bu sürümle açılamaz")
	// Parola kurala uymuyorsa dosya yazılmaz.
	restore("kisa-parola.json", code+"\n", passFile(t, "kisa")).want(t, exitError, "parola kurala uymuyor")
	for _, name := range []string{"tek-hane.json", "eksik.json", "kisa-grup.json", "bos.json", "baska-ag.json", "mainnet.json", "kisa-parola.json"} {
		if fileExists(t, filepath.Join(dir, name)) {
			t.Errorf("reddedilen geri getirme %s dosyasını oluşturdu", name)
		}
	}
	cli(t, code+"\n", "restore", "-wallet", orig, "-password-file", pass).want(t, exitError, "zaten var")
}

// Gönderimin bütün yolu, düğümün gerçek API'si, havuzu ve zinciriyle.
func TestSendFlow(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, _ := newWallet(t, pass)
	to, miner := newAddress(t), newAddress(t)
	n.fund(address)
	funds := 50 * core.Coin
	pendingPath := wallet.PendingPath(path)
	send := func(stdin string, extra ...string) result {
		t.Helper()
		return cli(t, stdin, append([]string{"send", "-wallet", path, "-node", n.url(), "-password-file", pass, "-to", to}, extra...)...)
	}
	pending := func(extra ...string) result {
		t.Helper()
		return cli(t, "", append([]string{"pending", "-wallet", path, "-node", n.url()}, extra...)...)
	}
	info := func() result {
		t.Helper()
		return cli(t, "", "info", "-wallet", path, "-node", n.url())
	}

	info().want(t, exitOK, "Ağ: regtest", "Adres: "+address, "(uç 4)", "Onaylı bakiye: 50.00000000 KUANTBTC", "Harcanabilir: 50.00000000 KUANTBTC", "Açık işlem yok.",
		"Cüzdanın sayacı: sıradaki nonce 1 (geçmişte 0 kayıt).")
	pending().want(t, exitOK, "Açık işlem yok.", "Cüzdanın sayacı: sıradaki nonce 1 (geçmişte 0 kayıt).")

	// Özet gösterilir; "evet" yazılmadıkça hiçbir şey imzalanmaz.
	for _, answer := range []string{"hayır\n", "\n", "", "e\n"} {
		send(answer, "-amount", "7").want(t, exitError, "Gönderim özeti (regtest ağı)", "Vazgeçildi; hiçbir şey imzalanmadı.")
	}
	if n.pooled() != 0 || fileExists(t, pendingPath) {
		t.Fatal("vazgeçilen gönderim işlem imzaladı")
	}

	asked := send("evet\n", "-amount", "7").want(t, exitOK,
		"Gönderen: "+address, "Alıcı:    "+to, groupAddress(to),
		"Tutar:    7.00000000 KUANTBTC", "Ücret:    0.00001000 KUANTBTC", "Toplam:   7.00001000 KUANTBTC (gönderimden sonra harcanabilir: 42.99999000 KUANTBTC)",
		"Nonce 1; 1444 yüksekliğine kadar geçerli (düğümün ucu 4)", "cüzdan yaklaşık 24 saat boyunca yeni işlem imzalamaz",
		"Adresin yazım denetimi tuttu", "alıcı adresini kaynağıyla karşılaştırın", "İşlem imzalandı. Kimlik: ", "Düğüm işlemi havuza aldı")
	// Özet ve çıktı hesapları adresle gösterir; zincirdeki ad olan hesap kimliği hiçbir yerde yazılmaz.
	for _, id := range []string{accountOf(t, to), accountOf(t, address)} {
		if strings.Contains(asked.out+asked.err, id) {
			t.Fatalf("çıktıda hesap kimliği %s var:\n%v", id, asked)
		}
	}
	// Onay sorulurken özet, sorunun yazıldığı yere (standart hata) yazılır.
	if !strings.Contains(asked.err, "Gönderim özeti") || strings.Contains(asked.out, "Gönderim özeti") {
		t.Fatalf("özet onay sorusunun yazıldığı yerde değil:\n%v", asked)
	}
	if n.pooled() != 1 {
		t.Fatalf("havuzda %d işlem", n.pooled())
	}
	if err := wallet.CheckPrivate(pendingPath); err != nil {
		t.Fatal(err)
	}

	// İşlem açıkken yeni işlem imzalanmaz: aynı komut ikinci ödeme yapmaz.
	send("evet\n", "-amount", "7").want(t, exitOpen, "Durum: AÇIK. Henüz onaylanmadı (düğümün ucu 4)", "1447 blok sonra (yaklaşık 24 saat)",
		"düğüm onu zaten biliyor", "Yeni işlem imzalanmadı", "DİKKAT: kayıttaki işlem bu komutla istenenle aynı alıcıya ve aynı tutarda")
	pending().want(t, exitOpen, "Durum: AÇIK.", "bu cüzdan yeni işlem imzalamaz")
	// Açık işlemin kaydı -close ile de kapatılmaz.
	pending("-close").want(t, exitOpen, "Durum: AÇIK.", "Kayıt kapatılmadı: sonucu belli olmayan işlemin kaydı kapatılmaz.")
	info().want(t, exitOK, "Cüzdanın son işlemi: ", "Alıcı: "+to, "Havuzda bekleyen: giden 7.00001000 KUANTBTC", "Harcanabilir: 42.99999000 KUANTBTC", "Durum: AÇIK.")
	if n.pooled() != 1 || !fileExists(t, pendingPath) {
		t.Fatalf("havuzda %d işlem ya da açık işlemin kaydı kapanmış", n.pooled())
	}

	// Onaylandıktan sonra info, send ve pending yalnızca sonucu bildirir: kaydı kapatmazlar, sonuç
	// yeniden sorulabilir ve send kaç kez verilirse verilsin yeni işlem imzalamaz. Kaydı yalnızca
	// pending -close kapatır; yeni ödeme ondan sonra gönderilir.
	n.mine(1, miner)
	info().want(t, exitOK, "Durum: ONAYLANDI. 5 yüksekliğindeki blokta, 1 onay (düğümün ucu 5).", "qbtc-wallet pending -close -wallet "+path)
	for i := 0; i < 2; i++ {
		// Başka bir ödeme (1.5 KUANTBTC) istenirse aynı ödeme uyarısı yazılmaz; aynısı istenirse yazılır.
		other := send("evet\n", "-amount", "1.5").want(t, exitOpen, "Durum: ONAYLANDI.", "Yeni işlem imzalanmadı: önceki ödeme yapıldı", "qbtc-wallet pending -close -wallet "+path)
		if strings.Contains(other.out, "DİKKAT") {
			t.Fatalf("başka bir ödemede aynı ödeme uyarısı:\n%v", other)
		}
		send("evet\n", "-amount", "7").want(t, exitOpen, "Yeni işlem imzalanmadı: önceki ödeme yapıldı", "DİKKAT: kayıttaki işlem bu komutla istenenle aynı alıcıya ve aynı tutarda")
		// Aynı adresin büyük harfli yazımı aynı alıcıdır: uyarı yine yazılır.
		send("evet\n", "-to", strings.ToUpper(to), "-amount", "7").want(t, exitOpen, "DİKKAT: kayıttaki işlem bu komutla istenenle aynı alıcıya ve aynı tutarda")
		pending().want(t, exitConfirmed, "Durum: ONAYLANDI.", "Kayıt duruyor", "qbtc-wallet pending -close -wallet "+path)
	}
	if n.pooled() != 0 || !fileExists(t, pendingPath) || n.balance(to) != 7*core.Coin {
		t.Fatalf("onaydan sonra: havuzda %d işlem, alıcının bakiyesi %d ya da kayıt kapanmış", n.pooled(), n.balance(to))
	}
	pending("-close").want(t, exitConfirmed, "Durum: ONAYLANDI.", "Kayıt kapatılıyor; bu komut hata vermeden biterse sonuç geçmişe yazılmıştır ve cüzdan yeni işlem imzalayabilir.")
	if fileExists(t, pendingPath) {
		t.Fatal("pending -close kaydı kapatmadı")
	}
	// Kapatılan kaydın sonucu geçmişe yazıldı: dosya yalnızca sahibine açık, sayaç bir ilerledi.
	if err := wallet.CheckPrivate(wallet.HistoryPath(path)); err != nil {
		t.Fatal(err)
	}
	for _, r := range []result{info(), pending()} {
		r.want(t, exitOK, "Açık işlem yok.", "Cüzdanın sayacı: sıradaki nonce 2 (geçmişte 1 kayıt).", "Son kapatılan işlem: ", "(nonce 1, alıcı "+to+", tutar 7.00000000 KUANTBTC): ONAYLANDI (5 yüksekliğindeki blokta)")
		if strings.Contains(r.out, "DİKKAT") {
			t.Fatalf("düğümle uyumlu cüzdanda uyarı:\n%v", r)
		}
	}

	// İkinci ödeme: açık ücret ve süre, onay sorulmadan; özet standart çıktıya yazılır.
	// Alıcı büyük harfle yazılmış: aynı adrestir, özette kanonik (küçük harf) yazımıyla görünür.
	unasked := send("", "-to", strings.ToUpper(to), "-amount", "1.5", "-fee", "0.002", "-lifetime", "150", "-yes").want(t, exitOK,
		"Alıcı:    "+to+"\n", "Tutar:    1.50000000 KUANTBTC", "Ücret:    0.00200000 KUANTBTC", "Nonce 2; 155 yüksekliğine kadar geçerli (düğümün ucu 5)",
		"cüzdan yaklaşık 3 saat boyunca yeni işlem imzalamaz", "DİKKAT: ücret olağan en az ücretin (0.00001000 KUANTBTC) çok üstünde.", "Düğüm işlemi havuza aldı")
	if !strings.Contains(unasked.out, "Gönderim özeti") || strings.Contains(unasked.err, "Gönderim özeti") {
		t.Fatalf("-yes ile özet standart çıktıda değil:\n%v", unasked)
	}
	n.mine(1, miner)
	pending("-close").want(t, exitConfirmed, "Durum: ONAYLANDI. 6 yüksekliğindeki blokta, 1 onay", "Kayıt kapatılıyor; bu komut hata vermeden biterse sonuç geçmişe yazılmıştır ve cüzdan yeni işlem imzalayabilir.")
	pending("-close").want(t, exitOK, "Açık işlem yok.")
	if got := n.balance(to); got != 7*core.Coin+150_000_000 {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
	if got := n.balance(address); got != funds-7*core.Coin-core.MempoolMinFee-150_000_000-200_000 {
		t.Fatalf("gönderenin bakiyesi %d", got)
	}
}

// Reddedilen gönderimler hiçbir şey imzalamaz.
func TestSendRejects(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, _ := newWallet(t, pass)
	to := newAddress(t)
	n.fund(address)
	send := func(args ...string) result {
		t.Helper()
		return cli(t, "evet\n", append([]string{"send", "-wallet", path, "-node", n.url()}, args...)...)
	}

	// Yazımı bozuk seçenekler düğüme gidilmeden reddedilir.
	send("-password-file", pass, "-to", to, "-amount", "1,5").want(t, exitUsage, "geçersiz tutar yazımı")
	send("-password-file", pass, "-to", to, "-amount", "-1").want(t, exitUsage, "geçersiz tutar yazımı")
	send("-password-file", pass, "-to", to, "-amount", "1", "-fee", "1e-5").want(t, exitUsage, "geçersiz tutar yazımı")
	send("-password-file", pass, "-to", to, "-amount", "1", "-lifetime", "-5").want(t, exitUsage, "-lifetime negatif olamaz")
	send("-password-file", pass, "-to", to).want(t, exitUsage, "-wallet, -to ve -amount gerekli")
	send("-password-file", pass, "-amount", "1").want(t, exitUsage, "-wallet, -to ve -amount gerekli")
	// İstek ya da bakiye uygun değil.
	send("-password-file", pass, "-to", to, "-amount", "0").want(t, exitError, "tutar sıfırdan büyük olmalı")
	send("-password-file", pass, "-to", to, "-amount", "50").want(t, exitError, "bakiye yetersiz")
	send("-password-file", pass, "-to", to, "-amount", "1", "-fee", "0").want(t, exitError, "en az ücret 0.00001000 KUANTBTC")
	send("-password-file", pass, "-to", to, "-amount", "1", "-lifetime", "119").want(t, exitError, "120 ile 10080 arasında olmalı")
	send("-password-file", pass, "-to", address, "-amount", "1").want(t, exitError, "alıcı cüzdanın kendi adresi")
	send("-password-file", pass, "-to", strings.ToUpper(address), "-amount", "1").want(t, exitError, "alıcı cüzdanın kendi adresi")
	// Büyük harfli yazım aynı adrestir: adres denetiminden geçer, ret bakiyeden gelir.
	send("-password-file", pass, "-to", strings.ToUpper(to), "-amount", "50").want(t, exitError, "bakiye yetersiz")
	// Parola yanlış ya da okunamıyor: özet gösterilir ama imza atılmaz.
	send("-password-file", passFile(t, "baska bir parola 99"), "-to", to, "-amount", "1").want(t, exitError, "Gönderim özeti", "parola yanlış")
	send("-to", to, "-amount", "1").want(t, exitError, "parola terminalden okunur")
	send("-to", to, "-amount", "1", "-yes").want(t, exitError, "parola terminalden okunur")

	// Düğüm adresi ve düğümün ağı.
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	via := func(url string) result {
		t.Helper()
		return cli(t, "", "send", "-wallet", path, "-node", url, "-password-file", pass, "-to", to, "-amount", "1", "-yes")
	}
	via(down.URL).want(t, exitError, "düğüme ulaşılamadı")
	// Alıcı adresi düğüme gidilmeden, cüzdanın ağıyla denetlenir: düğüm kapalıyken de ret adresten
	// gelir. Yazım denetimi tek hanelik hatayı, ağ öneki başka ağın adresini yakalar; hesap kimliği
	// (zincirdeki ad), eski biçimli adres ve gruplanmış gösterim adres sayılmaz.
	typo := to[:len(to)-1] + "q"
	if strings.HasSuffix(to, "q") {
		typo = to[:len(to)-1] + "p"
	}
	for name, c := range map[string]struct{ to, want string }{
		"tek hanesi yanlış":  {typo, "yazım denetimi (sağlama) tutmuyor"},
		"son hanesi eksik":   {to[:len(to)-1], "geçersiz adres"},
		"bir hane fazla":     {to + "q", "geçersiz adres"},
		"karışık harf":       {strings.ToUpper(to[:12]) + to[12:], "büyük ve küçük harf karışık"},
		"testnet adresi":     {addressOn(t, "testnet", to), "adres başka bir ağa ait: testnet adresi (önek tkuant), beklenen ağ regtest (önek rkuant)"},
		"mainnet adresi":     {addressOn(t, "mainnet", to), "adres başka bir ağa ait: mainnet adresi (önek kuant), beklenen ağ regtest (önek rkuant)"},
		"hesap kimliği":      {accountOf(t, to), "geçersiz adres"},
		"eski biçimli adres": {"QBTC" + strings.Repeat("0", 40), "geçersiz adres"},
		"gruplanmış adres":   {groupAddress(to), "geçersiz adres"},
		"öneksiz adres":      {to[len("rkuant1"):], "geçersiz adres"},
	} {
		r := cli(t, "evet\n", "send", "-wallet", path, "-node", down.URL, "-password-file", pass, "-to", c.to, "-amount", "1")
		if r.code != exitError || !strings.Contains(r.err, "alıcı adresi geçerli değil") || !strings.Contains(r.err, c.want) ||
			strings.Contains(r.out+r.err, "Gönderim özeti") || strings.Contains(r.err, "düğüme ulaşılamadı") {
			t.Errorf("%s: adres düğüme gidilmeden, nedeniyle reddedilmedi (beklenen neden %q):\n%v", name, c.want, r)
		}
	}
	via("http://dugum.example:9001").want(t, exitError, "şifresiz (http) bağlantı yalnızca bu bilgisayardaki düğüme açılır")
	via("ftp://127.0.0.1:9001").want(t, exitError, "düğüm adresi geçersiz")
	via(n.url()+"/api").want(t, exitError, "düğüm adresi geçersiz")
	// Araya giren bir sunucunun yanıtı düğümün yanıtı sayılmaz.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>giriş yapın</html>", http.StatusOK)
	}))
	defer proxy.Close()
	via(proxy.URL).want(t, exitError, "düğümün yanıtı beklenen biçimde değil")
	// Testnet cüzdanı regtest düğümüyle çalışmaz.
	testnet := filepath.Join(t.TempDir(), "testnet.json")
	cli(t, "", "new", "-wallet", testnet, "-network", "testnet", "-password-file", pass, "-skip-backup-check").want(t, exitOK, "Ağ: testnet")
	for _, cmd := range []string{"info", "pending"} {
		cli(t, "", cmd, "-wallet", testnet, "-node", n.url()).want(t, exitError, "düğüm cüzdanın ağında değil")
	}
	cli(t, "", "send", "-wallet", testnet, "-node", n.url(), "-password-file", pass, "-to", addressOn(t, "testnet", to), "-amount", "1", "-yes").
		want(t, exitError, "düğüm cüzdanın ağında değil")
	// Testnet cüzdanına regtest adresi verilirse ret adresten gelir: adres cüzdanın ağının değildir.
	cli(t, "", "send", "-wallet", testnet, "-node", n.url(), "-password-file", pass, "-to", to, "-amount", "1", "-yes").
		want(t, exitError, "alıcı adresi geçerli değil", "adres başka bir ağa ait: regtest adresi (önek rkuant), beklenen ağ testnet (önek tkuant)")
	// İşlem kabulü kapalı düğümle (havuzsuz) gönderim yapılamaz.
	api := network.NewAPIServer(":0", n.bc)
	closed := httptest.NewServer(api.Handler())
	defer closed.Close()
	via(closed.URL).want(t, exitError, "işlem kabulü kapalı")

	if n.pooled() != 0 || fileExists(t, wallet.PendingPath(path)) || fileExists(t, wallet.PendingPath(testnet)) {
		t.Fatalf("reddedilen gönderimlerden sonra havuzda %d işlem ya da bir bekleyen işlem kaydı var", n.pooled())
	}
}

// Gönderimin yanıtı kaybolursa (düğüm işlemi aldı ama yanıtı cüzdana ulaşmadı) komutu yeniden
// veren kullanıcı ikinci bir ödeme yapmaz.
func TestSendLostReply(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, _ := newWallet(t, pass)
	to, miner := newAddress(t), newAddress(t)
	n.fund(address)
	send := func(url string) result {
		t.Helper()
		return cli(t, "", "send", "-wallet", path, "-node", url, "-password-file", pass, "-to", to, "-amount", "7", "-yes")
	}
	// drop işlemi düğüme ulaştırır, yanıtın yerine araya giren bir sunucunun hatasını döndürür.
	drop := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/tx" {
				next.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(w, "ağ geçidi zaman aşımı", http.StatusGatewayTimeout)
		})
	}

	send(n.url(drop)).want(t, exitUnsure, "İşlem imzalandı. Kimlik: ", "Düğüm işlemi kabul etmedi ya da yanıtı alınamadı: düğüm 504 döndürdü",
		"1444 yüksekliğine kadar geçerlidir", "qbtc-wallet pending -wallet "+path)
	if n.pooled() != 1 {
		t.Fatalf("havuzda %d işlem: işlem düğüme varmış olmalıydı", n.pooled())
	}
	// Kullanıcı sonucu göremediği komutu yeniden verir.
	send(n.url()).want(t, exitOpen, "Durum: AÇIK.", "Yeni işlem imzalanmadı")
	send(n.url()).want(t, exitOpen, "Yeni işlem imzalanmadı")
	if n.pooled() != 1 {
		t.Fatalf("havuzda %d işlem", n.pooled())
	}
	n.mine(1, miner)
	// Onaydan sonra da aynı komut ödemeyi yinelemez: kayıt pending -close ile kapatılana kadar
	// yalnızca sonucu bildirir.
	send(n.url()).want(t, exitOpen, "Durum: ONAYLANDI.", "önceki ödeme yapıldı")
	send(n.url()).want(t, exitOpen, "önceki ödeme yapıldı")
	if n.pooled() != 0 || n.balance(to) != 7*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d: ödeme bir kez yapılmalıydı", n.pooled(), n.balance(to))
	}
	// Kayıt pending -close ile kapatıldıktan sonra da aynı komut ödemeyi yinelemez: ödeme cüzdanın
	// geçmişinde durur ve betik aynı ödemeyi ancak onu açıkça göstererek (-repeat-of) yineleyebilir.
	cli(t, "", "pending", "-close", "-wallet", path, "-node", n.url()).want(t, exitConfirmed, "Kayıt kapatılıyor")
	for i := 0; i < 2; i++ {
		send(n.url()).want(t, exitConflict, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı", "Yeni işlem imzalanmadı", "-repeat-of ")
	}
	if n.pooled() != 0 || fileExists(t, wallet.PendingPath(path)) || n.balance(to) != 7*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d: ödeme bir kez yapılmalıydı", n.pooled(), n.balance(to))
	}
}

// Düğüm işlemi hiç almadıysa (ulaşılamadı) kayıt yine yazılmıştır; pending aynı işlemi yeniden
// gönderir. Kayıt bozulursa cüzdan yeni işlem imzalamaz.
func TestSendUnreachable(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, _ := newWallet(t, pass)
	to := newAddress(t)
	n.fund(address)
	// vanish /tx isteğinde bağlantıyı yanıt vermeden keser; işlem düğüme ulaşmaz.
	vanish := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/tx" {
				panic(http.ErrAbortHandler)
			}
			next.ServeHTTP(w, r)
		})
	}
	cli(t, "", "send", "-wallet", path, "-node", n.url(vanish), "-password-file", pass, "-to", to, "-amount", "2", "-yes").
		want(t, exitUnsure, "İşlem imzalandı. Kimlik: ", "Düğüm işlemi kabul etmedi ya da yanıtı alınamadı: düğüme ulaşılamadı")
	if n.pooled() != 0 {
		t.Fatalf("havuzda %d işlem", n.pooled())
	}
	cli(t, "", "pending", "-wallet", path, "-node", n.url()).want(t, exitOpen, "Aynı işlem düğüme yeniden gönderildi ve havuza alındı.")
	if n.pooled() != 1 {
		t.Fatalf("yeniden gönderimden sonra havuzda %d işlem", n.pooled())
	}

	// Bozulan kayıt: açık işlem olup olmadığı bilinemez, hiçbir komut onu silmez ve yeni işlem
	// imzalanmaz.
	pendingPath := wallet.PendingPath(path)
	if err := os.WriteFile(pendingPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"info", "pending"} {
		cli(t, "", cmd, "-wallet", path, "-node", n.url()).want(t, exitError, "bekleyen işlem kaydı geçersiz", "kaydı hiçbir komut silmez")
	}
	cli(t, "", "send", "-wallet", path, "-node", n.url(), "-password-file", pass, "-to", to, "-amount", "2", "-yes").want(t, exitError, "bekleyen işlem kaydı geçersiz")
	if data, err := os.ReadFile(pendingPath); err != nil || string(data) != "{}" || n.pooled() != 1 {
		t.Fatalf("bozuk kayıt değişti (%q, %v) ya da havuzda %d işlem var", data, err, n.pooled())
	}
}

// Cüzdanın kayıtsız bir kopyası (yedek kodundan başka bir dosyaya geri getirilen cüzdan), ilk
// dosyadan gönderilen işlem düğümün havuzunda beklerken yeni işlem imzalamaz ve aynı ödemeyi
// yinelememesi için uyarır. İşlem onaylandıktan sonra da imzalamaz: sayacı düğümün sıradaki
// nonce'unun gerisindedir. Zincirdeki ödemeyi uzlaştırmayla öğrenir ve ondan sonra aynı ödemeyi
// ancak açıkça gösterilerek (-repeat-of) yineler (docs/CUZDAN.md, "Kayıt dosyaya bağlıdır").
func TestSendFromCopy(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, code := newWallet(t, pass)
	to, miner := newAddress(t), newAddress(t)
	n.fund(address)
	run := func(file, cmd string, extra ...string) result {
		t.Helper()
		return cli(t, "", append([]string{cmd, "-wallet", file, "-node", n.url()}, extra...)...)
	}
	pay := []string{"-password-file", pass, "-to", to, "-amount", "7", "-yes"}

	run(path, "send", pay...).want(t, exitOK, "Nonce 1;", "Düğüm işlemi havuza aldı")

	// Bekleyen işlem kaydı ilk dosyanın yanında kalır; geri getirme bunu söyler.
	second := filepath.Join(t.TempDir(), "kopya.json")
	cli(t, code+"\n", "restore", "-wallet", second, "-password-file", pass).want(t, exitOK, "Cüzdan geri getirildi", "kaydı o dosyanın yanında kalır")
	const busy = "düğümün havuzunda bu adresten giden bir işlem bekliyor (7.00001000 KUANTBTC)"
	run(second, "send", pay...).want(t, exitOpen, "Yeni işlem imzalanmadı: "+busy, "alıcıya ulaşıp ulaşmadığına bakmadan yeniden göndermeyin")
	run(second, "pending").want(t, exitOpen, "Açık işlem: "+busy)
	run(second, "info").want(t, exitOK, "Açık işlem: "+busy)
	if n.pooled() != 1 || fileExists(t, wallet.PendingPath(second)) {
		t.Fatalf("kopyadan gönderim: havuzda %d işlem ya da kopyanın bekleyen işlem kaydı var", n.pooled())
	}

	// İşlem onaylanınca ilk dosya kendi kaydını kapatır. Kopya o ödemeyi bilmez: sayacı 1, düğümün
	// sıradaki nonce'u 2. info ve pending bunu söyler; send imzalamaz, kayıt yazmaz, düğüme işlem
	// göndermez.
	n.mine(1, miner)
	const behind = "DİKKAT: düğümün bildirdiği sıradaki nonce 2, cüzdanın sayacı 1. Bu adresten, bu cüzdan dosyasının bilmediği 1 işlem onaylanmış"
	reconcile := "qbtc-wallet pending -reconcile -wallet " + second
	run(second, "pending").want(t, exitOK, "Açık işlem yok.", behind, reconcile)
	run(second, "info").want(t, exitOK, "Açık işlem yok.", behind, reconcile)
	run(path, "pending", "-close").want(t, exitConfirmed, "Durum: ONAYLANDI.")
	for i := 0; i < 2; i++ {
		r := run(second, "send", pay...).want(t, exitError, "hiçbir şey imzalanmadı: cüzdanın sayacı düğümün bildirdiği sıradaki nonce'u tutmuyor",
			"cüzdanın sayacı 1, düğümün bildirdiği sıradaki nonce 2", "qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>")
		if strings.Contains(r.out, "İşlem imzalandı") {
			t.Fatalf("sayacı geride kalan kopya imzaladı:\n%v", r)
		}
	}
	if n.pooled() != 0 || fileExists(t, wallet.PendingPath(second)) || fileExists(t, wallet.HistoryPath(second)) {
		t.Fatalf("geride kalan kopyadan gönderim: havuzda %d işlem ya da kopyanın kayıt dosyası var", n.pooled())
	}

	// Uzlaştırma ilk dosyanın ödemesini gösterir; "evet" denince kopyanın geçmişine yazılır.
	cli(t, "evet\n", "pending", "-reconcile", "-wallet", second, "-node", n.url()).want(t, exitOK, "Geçmişe aktarılacak işlemler: 1",
		"alıcı "+to+", tutar 7.00000000 KUANTBTC", "Cüzdanın sayacı: 1 yerine 2 olacak.", "Geçmiş güncellendi. Cüzdanın sayacı: sıradaki nonce 2.")
	// Kopya artık o ödemeyi bilir: aynı komut ikinci bir ödeme olurdu, reddedilir.
	refused := run(second, "send", pay...).want(t, exitConflict, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı",
		"Bu ödemeyi bu cüzdan dosyası imzalamadı (uzlaştırmayla öğrenildi)", "-repeat-of ")
	first := repeatOf(t, refused)
	if n.pooled() != 0 || fileExists(t, wallet.PendingPath(second)) {
		t.Fatalf("reddedilen yinelemeden sonra havuzda %d işlem ya da kayıt var", n.pooled())
	}
	// Bilerek yinelenen ödeme sıradaki nonce ile imzalanır. O havuzdayken bu kez ilk dosya kayıtsız
	// kopyadır: başka bir ödemesi havuz boşalana kadar imzalanmaz.
	run(second, "send", append(pay, "-repeat-of", first)...).want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
	run(path, "send", "-password-file", pass, "-to", to, "-amount", "3", "-yes").want(t, exitOpen, "Yeni işlem imzalanmadı: "+busy)
	n.mine(1, miner)
	if got := n.balance(to); got != 14*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// repeatOf reddedilen yinelenen ödemenin çıktısından, yinelemek için verilecek işlem kimliğini okur.
func repeatOf(t *testing.T, r result) string {
	t.Helper()
	m := regexp.MustCompile(`-repeat-of ([0-9a-f]{64})\n`).FindStringSubmatch(r.out)
	if m == nil {
		t.Fatalf("çıktıda -repeat-of önerisi yok:\n%v", r)
	}
	return m[1]
}

// Onaylanmayan işlem komut satırından: süre dolana kadar cüzdan kilitlidir; dolunca sonuç "ödeme
// yapılmadı" çıkış koduyla bildirilir, kayıt kapatılır ve ödeme aynı nonce ile yeniden gönderilir.
func TestSendExpired(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, _ := newWallet(t, pass)
	to, miner := newAddress(t), newAddress(t)
	n.fund(address)
	pendingPath := wallet.PendingPath(path)
	send := func() result {
		t.Helper()
		return cli(t, "", "send", "-wallet", path, "-node", n.url(), "-password-file", pass, "-to", to, "-amount", "1", "-lifetime", "120", "-yes")
	}
	pending := func(extra ...string) result {
		t.Helper()
		return cli(t, "", append([]string{"pending", "-wallet", path, "-node", n.url()}, extra...)...)
	}
	// idle havuzdaki işlemi almayan madencilerin kazdığı blokları ekler.
	idle := func(count int) {
		t.Helper()
		for i := 0; i < count; i++ {
			if _, err := n.bc.AddBlock(nil, accountOf(t, miner)); err != nil {
				t.Fatal(err)
			}
		}
	}

	send().want(t, exitOK, "Nonce 1; 124 yüksekliğine kadar geçerli (düğümün ucu 4)")
	// Uç son kullanma yüksekliğini geçti ama pay dolmadı: işlem artık giremez, kayıt yine de açık.
	idle(126)
	pending().want(t, exitOpen, "artık yeni bir bloğa giremez (düğümün ucu 130)", "1 blok daha")
	send().want(t, exitOpen, "Yeni işlem imzalanmadı")
	// Pay doldu. info, send ve pending yalnızca bildirir, kaydı kapatmaz: "ödeme yapılmadı" kodu
	// yeniden sorulabilir. Kaydı pending -close kapatır.
	idle(1)
	cli(t, "", "info", "-wallet", path, "-node", n.url()).want(t, exitOK, "Durum: SÜRESİ DOLDU.", "bu ödeme yapılmadı", "Kaydı kapatmak için")
	expired := send().want(t, exitOpen, "Durum: SÜRESİ DOLDU.", "önceki ödeme yapılmadı", "qbtc-wallet pending -close -wallet "+path)
	// Yapılmayan ödemeyi yeniden göndermek doğrudur: aynı ödeme uyarısı yazılmaz.
	if strings.Contains(expired.out, "DİKKAT") {
		t.Fatalf("süresi dolan ödemede aynı ödeme uyarısı:\n%v", expired)
	}
	for i := 0; i < 2; i++ {
		pending().want(t, exitExpired, "Durum: SÜRESİ DOLDU.", "Kayıt duruyor")
	}
	if !fileExists(t, pendingPath) || n.pooled() != 0 {
		t.Fatalf("süre dolumundan sonra: havuzda %d işlem ya da kayıt kapanmış", n.pooled())
	}
	pending("-close").want(t, exitExpired, "Durum: SÜRESİ DOLDU.", "Kayıt kapatılıyor; bu komut hata vermeden biterse sonuç geçmişe yazılmıştır ve cüzdan yeni işlem imzalayabilir.")
	pending().want(t, exitOK, "Açık işlem yok.")
	if fileExists(t, pendingPath) || n.pooled() != 0 || n.balance(to) != 0 {
		t.Fatalf("süre dolumundan sonra: havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
	send().want(t, exitOK, "Nonce 1; 251 yüksekliğine kadar geçerli (düğümün ucu 131)")
	n.mine(1, miner)
	pending().want(t, exitConfirmed, "Durum: ONAYLANDI.")
	if got := n.balance(to); got != core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// Süresi dolan işlemin nonce'unu cüzdanın başka bir kopyası harcadıysa cüzdan "ödeme yapılmadı"
// demez: kayıt durur, yeni işlem imzalanmaz ve kullanıcıya ne yapacağı söylenir. Kaydı uzlaştırma
// kapatır: nonce'u harcayan işlemi düğümden okur, gösterir ve onayla kaydı "çakıştı" diye yazar.
// Ondan sonra aynı ödeme yeniden istenirse cüzdan onu kopyanın ödemesi olarak tanır.
func TestPendingNonceMoved(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, code := newWallet(t, pass)
	to, miner := newAddress(t), newAddress(t)
	n.fund(address)
	pendingPath := wallet.PendingPath(path)
	pay := func(file string) result {
		t.Helper()
		return cli(t, "", "send", "-wallet", file, "-node", n.url(), "-password-file", pass, "-to", to, "-amount", "1", "-lifetime", "120", "-yes")
	}

	pay(path).want(t, exitOK, "Nonce 1; 124 yüksekliğine kadar geçerli (düğümün ucu 4)")
	// İşlem onaylanmadan süresi dolar; düğüm onu havuzundan düşürür.
	for i := 0; i < 127; i++ {
		if _, err := n.bc.AddBlock(nil, accountOf(t, miner)); err != nil {
			t.Fatal(err)
		}
	}
	// Kopya ödemeyi aynı nonce ile gönderir ve onaylanır.
	second := filepath.Join(t.TempDir(), "kopya.json")
	cli(t, code+"\n", "restore", "-wallet", second, "-password-file", pass).want(t, exitOK, "Cüzdan geri getirildi")
	pay(second).want(t, exitOK, "Nonce 1;", "Düğüm işlemi havuza aldı")
	reconcile := func(answer string) result {
		t.Helper()
		return cli(t, answer, "pending", "-reconcile", "-wallet", path, "-node", n.url())
	}
	// Kopyanın işlemi henüz havuzda: düğümün sıradaki nonce'u onu da sayar. Cüzdan yine "ödeme
	// yapılmadı" demez; uzlaştırma da o işlem sonuçlanmadan zinciri sayamaz.
	cli(t, "", "pending", "-wallet", path, "-node", n.url()).want(t, exitError, "sıradaki nonce'u bu işlemi geçmiş", "qbtc-wallet pending -reconcile")
	reconcile("evet\n").want(t, exitError, "düğümün havuzunda bu adresten giden bir işlem bekliyor")
	n.mine(1, miner)

	// İlk dosyanın işlemi zincirde yok ama nonce'u harcanmış.
	for _, args := range [][]string{{"info"}, {"pending"}, {"pending", "-close"}} {
		cli(t, "", append(args, "-wallet", path, "-node", n.url())...).want(t, exitError, "sıradaki nonce'u bu işlemi geçmiş",
			"tutar 1.00000000 KUANTBTC, nonce 1), düğümün bildirdiği sıradaki nonce 2", pendingPath, "Kayıt dosyasını elle silmeyin")
	}
	pay(path).want(t, exitError, "sıradaki nonce'u bu işlemi geçmiş")
	if !fileExists(t, pendingPath) || n.pooled() != 0 || n.balance(to) != core.Coin || fileExists(t, wallet.HistoryPath(path)) {
		t.Fatalf("nonce'u harcanmış işlem: havuzda %d işlem, alıcının bakiyesi %d ya da kayıt kapanmış", n.pooled(), n.balance(to))
	}

	// Uzlaştırma nonce'u harcayan işlemi gösterir; onaylanmazsa hiçbir şey değişmez.
	const plan = "Kapatılacak açık kayıt: "
	reconcile("hayır\n").want(t, exitError, "Geçmişe aktarılacak işlemler: 1", plan, "Sonuç: ÇAKIŞTI.", "Vazgeçildi; hiçbir şey değişmedi.")
	if !fileExists(t, pendingPath) || fileExists(t, wallet.HistoryPath(path)) {
		t.Fatal("onaylanmayan uzlaştırma kayıtları değiştirdi")
	}
	reconcile("evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1", plan, "Cüzdanın sayacı: 1 yerine 2 olacak.", "Geçmiş güncellendi. Cüzdanın sayacı: sıradaki nonce 2.")
	if fileExists(t, pendingPath) {
		t.Fatal("uzlaştırma nonce'u harcanmış kaydı kapatmadı")
	}
	cli(t, "", "pending", "-wallet", path, "-node", n.url()).want(t, exitOK, "Açık işlem yok.", "Son kapatılan işlem: ", "ÇAKIŞTI (ödeme bu işlemle yapılmadı; nonce'unu ")
	reconcile("").want(t, exitOK, "Cüzdanın geçmişi düğümün zinciriyle uyumlu; değiştirilecek bir şey yok.")
	// Aynı ödeme yeniden istenirse cüzdan kopyanın ödemesini tanır: ikinci ödeme imzalanmaz.
	pay(path).want(t, exitConflict, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı", "uzlaştırmayla öğrenildi", "-repeat-of ")
	if n.pooled() != 0 || fileExists(t, pendingPath) || n.balance(to) != core.Coin {
		t.Fatalf("uzlaştırmadan sonra: havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
}

// failWriter her yazımda hata verir (ör. dolu disk).
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) {
	return 0, errors.New("aygıtta yer kalmadı")
}

// pending -close, sonucunu yazamadığı işlemin kaydını kapatmaz: sonuç görülmeden kapanan kayıttan
// sonra ödemenin yapılıp yapılmadığı cüzdandan öğrenilemezdi.
func TestPendingResultNotWritten(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, address, _ := newWallet(t, pass)
	to, miner := newAddress(t), newAddress(t)
	n.fund(address)
	cli(t, "", "send", "-wallet", path, "-node", n.url(), "-password-file", pass, "-to", to, "-amount", "1", "-yes").want(t, exitOK, "Düğüm işlemi havuza aldı")
	n.mine(1, miner)

	var errb bytes.Buffer
	a := &app{
		in:  bufio.NewReader(strings.NewReader("")),
		out: &tracked{w: failWriter{}},
		err: &errb,
		tty: -1,
		now: func() time.Time { return testNow },
		kdf: testKDF,
	}
	if code := a.run([]string{"pending", "-close", "-wallet", path, "-node", n.url()}); code != exitError || !strings.Contains(errb.String(), "sonuç yazılamadı, kayıt kapatılmadı") {
		t.Fatalf("yazılamayan sonuç: çıkış kodu %d\n%s", code, errb.String())
	}
	if !fileExists(t, wallet.PendingPath(path)) {
		t.Fatal("sonucu yazılamayan işlemin kaydı kapatıldı")
	}

	// run standart çıktıyı izleyerek bağlar: olağan bir dosyaya yönlendirilen sonuç diske
	// indirildikten sonra kayıt kapatılır.
	out, err := os.Create(filepath.Join(t.TempDir(), "sonuc.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	errb.Reset()
	if code := run([]string{"pending", "-close", "-wallet", path, "-node", n.url()}, strings.NewReader(""), out, &errb); code != exitConfirmed {
		t.Fatalf("dosyaya yazılan sonuç: çıkış kodu %d\n%s", code, errb.String())
	}
	written, err := os.ReadFile(out.Name())
	if err != nil || !strings.Contains(string(written), "Durum: ONAYLANDI.") || !strings.Contains(string(written), "Kayıt kapatılıyor") {
		t.Fatalf("sonuç dosyası: %q, %v", written, err)
	}
	if fileExists(t, wallet.PendingPath(path)) {
		t.Fatal("pending -close kaydı kapatmadı")
	}
}

// İmzadan önceki son denetim: hazırlanan işlemin alıcısı, verilen adresin gösterdiği hesap değilse
// hiçbir şey imzalanmaz.
func TestCheckReceiver(t *testing.T) {
	to, other := newAddress(t), newAddress(t)
	tx := core.Transaction{Receiver: accountOf(t, to)}
	if err := checkReceiver("regtest", &tx, address.Address(to)); err != nil {
		t.Fatalf("aynı alıcı reddedildi: %v", err)
	}
	for name, c := range map[string]struct {
		network, receiver, want string
	}{
		"başka hesap":        {"regtest", accountOf(t, other), to},
		"alıcı adres metni":  {"regtest", to, to},
		"boş alıcı":          {"regtest", "", to},
		"başka ağın adresi":  {"regtest", accountOf(t, to), addressOn(t, "testnet", to)},
		"başka ağ":           {"testnet", accountOf(t, to), to},
		"büyük harfli istek": {"regtest", accountOf(t, to), strings.ToUpper(to)},
	} {
		tx := core.Transaction{Receiver: c.receiver}
		if err := checkReceiver(c.network, &tx, address.Address(c.want)); err == nil || !strings.Contains(err.Error(), "hiçbir şey imzalanmadı") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Adres biçimi değişmeden önceki sürümün dosyaları: bekleyen işlem kaydı (sürüm 1) ve cüzdan dosyası
// (sürüm 1) okunmaz. Hata nedeni ve çıkış yolunu söyler; hiçbir komut dosyayı değiştirmez ya da silmez.
func TestOldVersionFiles(t *testing.T) {
	n := newNode(t)
	pass := passFile(t, testPassword)
	path, addr, code := newWallet(t, pass)
	to := newAddress(t)
	n.fund(addr)

	// Eski sürümün kaydı: yeni işlem imzalanmaz, kayıt yerinde kalır; ileti dosyanın yolunu ve elle
	// silinebileceğini söyler.
	pendingPath := wallet.PendingPath(path)
	old := []byte(`{"format":"qbtc-wallet-pending","version":1,"network":"regtest","txid":"` + strings.Repeat("ab", 32) +
		`","created":"2026-12-01T00:00:00Z","transaction":{"sender":"QBTC` + strings.Repeat("1", 40) + `","receiver":"QBTC` + strings.Repeat("2", 40) +
		`","amount":1,"fee":1000,"expiry_height":5,"nonce":1,"public_key":"","signature":"","is_coinbase":false}}`)
	if err := os.WriteFile(pendingPath, old, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"info", "pending"} {
		cli(t, "", cmd, "-wallet", path, "-node", n.url()).want(t, exitError, "bekleyen işlem kaydı geçersiz",
			"adres biçimi değişmeden önceki sürümle yazılmış", pendingPath, "elle silinebilir", "kaydı hiçbir komut silmez")
	}
	send := func(file string) result {
		t.Helper()
		return cli(t, "", "send", "-wallet", file, "-node", n.url(), "-password-file", pass, "-to", to, "-amount", "2", "-yes")
	}
	send(path).want(t, exitError, "adres biçimi değişmeden önceki sürümle yazılmış", "elle silinebilir")
	if data, err := os.ReadFile(pendingPath); err != nil || !bytes.Equal(data, old) || n.pooled() != 0 {
		t.Fatalf("eski kayıt değişti (%v) ya da havuzda %d işlem var", err, n.pooled())
	}
	// Kullanıcı dosyayı elle siler; cüzdan yeniden gönderebilir.
	if err := os.Remove(pendingPath); err != nil {
		t.Fatal(err)
	}
	send(path).want(t, exitOK, "Düğüm işlemi havuza aldı")

	// Eski sürümün cüzdan dosyası (sürüm 1, eski biçimli adres): hiçbir komut açmaz ve parola
	// sormaz; ileti yedek kodundan geri getirmeyi, kod elde yoksa eski sürümün backup komutunu söyler.
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(stored, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["version"] != float64(2) || fields["address"] != addr {
		t.Fatalf("cüzdan dosyası sürüm %v, adres %v; beklenen sürüm 2 ve %s", fields["version"], fields["address"], addr)
	}
	fields["version"], fields["address"] = 1, "QBTC"+strings.Repeat("0", 40)
	v1, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	oldWallet := filepath.Join(t.TempDir(), "eski.json")
	if err := os.WriteFile(oldWallet, v1, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]result{
		"address": cli(t, "", "address", "-wallet", oldWallet),
		"info":    cli(t, "", "info", "-wallet", oldWallet, "-node", n.url()),
		"pending": cli(t, "", "pending", "-wallet", oldWallet, "-node", n.url()),
		"send":    send(oldWallet),
		// Parola dosyası verilmedi: dosya açılamayacağı için parola hiç sorulmaz.
		"backup": cli(t, "", "backup", "-wallet", oldWallet),
	} {
		if r.code != exitError || !strings.Contains(r.err, "adres biçimi değişmeden önceki sürümle yazılmış") ||
			!strings.Contains(r.err, "qbtc-wallet restore") || !strings.Contains(r.err, "backup komutu") ||
			strings.Contains(r.out+r.err, "kuantbtc-yedek-v1") || strings.Contains(r.err, "parola") {
			t.Errorf("%s: eski cüzdan dosyası beklenen iletiyle reddedilmedi:\n%v", name, r)
		}
	}
	if data, err := os.ReadFile(oldWallet); err != nil || !bytes.Equal(data, v1) {
		t.Fatalf("eski cüzdan dosyası değişti: %v", err)
	}
	// Çıkış yolu çalışır: yedek kodu yeni bir dosyaya aynı hesabı, yeni biçimli adresiyle geri getirir.
	restored := filepath.Join(t.TempDir(), "yeni.json")
	cli(t, code+"\n", "restore", "-wallet", restored, "-password-file", pass).want(t, exitOK, "Adres: "+addr)
}
