// Komut qbtc-wallet KuantBTC'nin komut satırı cüzdanıdır: anahtarı kullanıcının bilgisayarında
// tutar, işlemleri orada imzalar ve bir düğümün HTTP API'si üzerinden gönderir. Bu sürüm yalnızca
// test ağlarında (testnet, regtest) cüzdan açar. Kullanım, biçimler ve tehdit modeli:
// docs/CUZDAN.md.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"

	"golang.org/x/term"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
	"quantum-bitcoin/wallet"
)

// Çıkış kodları (docs/CUZDAN.md, betikler).
const (
	exitOK        = 0 // send: işlem imzalandı ve düğüm onu havuzuna aldı (henüz onaylanmadı); pending: kayıt yok
	exitError     = 1 // send: bu çağrıda hiçbir işlem gönderilmedi
	exitUsage     = 2
	exitOpen      = 3 // send: yeni işlem imzalanmadı (önceki işlemin kaydı duruyor ya da havuzda kaydı olmayan bir işlem var); pending: işlem açık
	exitConfirmed = 4 // pending: işlem onaylanmış (ödeme yapıldı); -close verildiyse kaydı da kapatıldı
	exitExpired   = 5 // pending: işlemin süresi dolmuş (ödeme yapılmadı); -close verildiyse kaydı da kapatıldı
	exitUnsure    = 6 // send: işlem imzalandı ve kaydedildi ama düğüm kabul etmedi ya da yanıtı alınamadı
)

const (
	// maxCodeLines yedek kodu okunurken beklenen en çok satır sayısıdır.
	maxCodeLines = 32
	// maxPasswordFile parola dosyasının en çok boyutudur.
	maxPasswordFile = 4 << 10
	// codeAttempts yeni cüzdanda yedek kodunu yeniden yazma denemesi sayısıdır.
	codeAttempts = 3
)

// errUsage seçenekler çözülemediğinde döner; iletiyi flag paketi yazmıştır.
var errUsage = errors.New("kullanım hatası")

const usageText = `qbtc-wallet: KuantBTC komut satırı cüzdanı (bu sürüm yalnızca test ağlarında cüzdan açar)

Kullanım: qbtc-wallet <komut> [seçenekler]

Komutlar:
  new      yeni cüzdan oluşturur ve yedek kodunu gösterir
  restore  cüzdanı yedek kodundan geri getirir
  backup   yedek kodunu yeniden gösterir; -verify ile kâğıttaki kodu denetler
  address  cüzdanın adresini yazar; -verify ile parolayla doğrular
  info     bakiyeyi ve açık işlemi gösterir
  send     ödeme gönderir
  pending  son işlemin sonucunu gösterir (açıksa aynı işlemi yeniden gönderir); -close ile sonuçlanan işlemin kaydını kapatır

Seçenekler için: qbtc-wallet <komut> -h
Ayrıntı ve uyarılar: docs/CUZDAN.md
`

// nonceMovedHelp wallet.ErrNonceMoved hatasının ardından yazılır: o kayıt kendiliğinden kapanmaz.
const nonceMovedHelp = `Cüzdan bu işlem için "ödeme yapıldı" da "yapılmadı" da diyemiyor; kayıt durdukça yeni işlem imzalamaz.
  1. İşlem onaylanmış, düğümün işlem sorgusu yanlış yanıt veriyor olabilir: komutu başka bir düğümle (-node) yeniden verin.
  2. Aynı nonce'la başka bir işlem gönderilmiş olabilir: cüzdanın başka bir kopyası göndermiştir ya da bu işlem eski bir
     nonce'la imzalanmıştır (zincirin gerisinde kalmış bir düğümle ya da onay sorusunda bekletilen bir send ile). O zaman
     her düğüm aynı yanıtı verir ve bu işlem hiçbir zaman onaylanmaz. Öteki işlem henüz düğümün havuzunda bekliyor olabilir
     (info çıktısında "Havuzda bekleyen: giden" sıfırdan büyükse): kaydı silmeden önce o işlemin sonuçlanmasını bekleyin.
     Sonra alıcının bakiyesine bakıp ödemenin yapılıp yapılmadığını kendiniz doğrulayın ve yukarıda yolu yazan
     kayıt dosyasını elle silin.
Ayrıntı: docs/CUZDAN.md, bekleyen işlem kaydı.
`

// badPendingHelp wallet.ErrBadPending hatasının ardından yazılır: okunamayan kaydı hiçbir komut silmez.
const badPendingHelp = `Cüzdan bu kaydı okuyamadığı sürece açık bir işlemi olup olmadığını bilemez ve yeni işlem imzalamaz; kaydı hiçbir komut silmez.
Kayıt, cüzdan dosyasının yanındaki <cüzdan dosyası>.pending.json dosyasıdır. Test ağı sıfırlandıysa (yeni genesis; adres
biçiminin değiştiği sürümde ikisi de sıfırlandı) eski zincirde imzalanmış işlem yeni zincirde geçemez: kayıt elle silinebilir.
Başka durumda dosyayı silmeden önce son ödemenizin alıcıya ulaşıp ulaşmadığını denetleyin: işlem hâlâ geçerliyse kaydı silmek
ikinci bir ödemeye yol açabilir.
Ayrıntı: docs/CUZDAN.md, bekleyen işlem kaydı.
`

type app struct {
	in  *bufio.Reader
	out io.Writer
	err io.Writer
	tty int // standart girdi bir terminalse dosya tanıtıcısı, değilse -1
	now func() time.Time
	kdf wallet.KDFParams
}

// tracked yazarken alınan ilk hatayı saklar: pending, sonucunu yazamadığı işlemin kaydını
// kapatmaz.
type tracked struct {
	w   io.Writer
	err error
}

func (t *tracked) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if err != nil && t.err == nil {
		t.err = err
	}
	return n, err
}

// outErr standart çıktıya yazılanın yerine ulaşmadığını gösteren hatadır: yazarken alınan ilk hata
// ya da çıktı olağan bir dosyaya yönlendirilmişse onu diske indirirken alınan hata.
func (a *app) outErr() error {
	t, ok := a.out.(*tracked)
	if !ok {
		return nil
	}
	if t.err != nil {
		return t.err
	}
	if f, ok := t.w.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
			return f.Sync()
		}
	}
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &app{in: bufio.NewReader(stdin), out: &tracked{w: stdout}, err: stderr, tty: -1, now: time.Now, kdf: wallet.DefaultKDF()}
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		a.tty = int(f.Fd())
	}
	return a.run(args)
}

func (a *app) run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.err, usageText)
		return exitUsage
	}
	var cmd func([]string) (int, error)
	switch args[0] {
	case "new":
		cmd = a.cmdNew
	case "restore":
		cmd = a.cmdRestore
	case "backup":
		cmd = a.cmdBackup
	case "address":
		cmd = a.cmdAddress
	case "info":
		cmd = a.cmdInfo
	case "send":
		cmd = a.cmdSend
	case "pending":
		cmd = a.cmdPending
	case "help", "-h", "-help", "--help":
		fmt.Fprint(a.out, usageText)
		return exitOK
	default:
		fmt.Fprintf(a.err, "bilinmeyen komut: %q\n\n%s", args[0], usageText)
		return exitUsage
	}
	// Anahtara dokunmadan önce iki ML-DSA-65 gerçeklemesi de denetlenir: liboqs (düğümün
	// doğrulayıcısı) ve cüzdanın imzalayıcısı (crypto/mldsa). Biri tutmazsa cüzdan çalışmaz.
	if err := crypto.SelfTest(); err != nil {
		fmt.Fprintln(a.err, "hata:", err)
		return exitError
	}
	if err := wallet.SelfTest(); err != nil {
		fmt.Fprintln(a.err, "hata:", err)
		return exitError
	}
	code, err := cmd(args[1:])
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil && !errors.Is(err, errUsage):
		fmt.Fprintln(a.err, "hata:", printable(err.Error()))
		switch {
		case errors.Is(err, wallet.ErrNonceMoved):
			fmt.Fprint(a.err, nonceMovedHelp)
		case errors.Is(err, wallet.ErrBadPending):
			fmt.Fprint(a.err, badPendingHelp)
		}
	}
	return code
}

// printable metinden terminali etkileyebilecek karakterleri (denetim ve biçim karakterleri) atar.
// Hata iletileri düğümden ya da dosyadan gelen parçalar taşıyabilir; ekrana bundan geçerek yazılır.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}

func (a *app) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("qbtc-wallet "+name, flag.ContinueOnError)
	fs.SetOutput(a.err)
	return fs
}

// parse seçenekleri çözer; seçenek olmayan argüman kabul edilmez.
func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("beklenmeyen argüman: %q", fs.Arg(0))
	}
	return nil
}

type nodeFlags struct {
	url      *string
	insecure *bool
}

func addNodeFlags(fs *flag.FlagSet) nodeFlags {
	return nodeFlags{
		url:      fs.String("node", wallet.DefaultNode, "düğümün API adresi"),
		insecure: fs.Bool("allow-insecure-http", false, "başka bir bilgisayardaki düğüme şifresiz http ile bağlanmaya izin ver (önerilmez)"),
	}
}

// connect cüzdanın ağının parametrelerini bulur, düğüme bağlanır ve düğümün aynı ağda olduğunu
// denetler.
func (a *app) connect(h wallet.Header, nf nodeFlags) (*wallet.Client, *core.Params, error) {
	p, err := wallet.ParamsFor(h.Network)
	if err != nil {
		return nil, nil, err
	}
	c, err := wallet.NewClient(*nf.url, *nf.insecure)
	if err != nil {
		return nil, nil, err
	}
	if err := c.CheckChain(p); err != nil {
		return nil, nil, err
	}
	return c, p, nil
}

// header cüzdan dosyasının parola gerektirmeyen alanlarını okur.
func (a *app) header(path string) (wallet.Header, error) {
	data, err := wallet.ReadFile(path)
	if err != nil {
		return wallet.Header{}, err
	}
	return wallet.ReadHeader(data)
}

// open cüzdan dosyasını parolayla açar.
func (a *app) open(path, passFile string) (*wallet.Key, error) {
	data, err := wallet.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Dosya açılamayacaksa (bozuk, başka sürümün dosyası) parola sorulmadan söylenir.
	if _, err := wallet.ReadHeader(data); err != nil {
		return nil, err
	}
	a.warnMode(path)
	pw, err := a.readPassword(passFile, "Parola: ")
	if err != nil {
		return nil, err
	}
	defer clear(pw)
	return wallet.Open(data, pw)
}

// warnMode dosya başka kullanıcılara açıksa uyarır (izinleri uygulamayan dosya sistemlerinde de
// böyle görünür).
func (a *app) warnMode(path string) {
	if err := wallet.CheckPrivate(path); err != nil {
		fmt.Fprintln(a.err, "uyarı:", printable(err.Error()))
	}
}

// readPassword parolayı okur: passFile verildiyse dosyadan, yoksa terminalden yankısız. Parola
// komut satırı seçeneğiyle ya da ortam değişkeniyle alınmaz (süreç listesinde ve kabuk
// geçmişinde görünürdü).
func (a *app) readPassword(passFile, prompt string) ([]byte, error) {
	if passFile != "" {
		f, err := os.Open(passFile)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxPasswordFile+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxPasswordFile {
			return nil, fmt.Errorf("parola dosyası %d bayttan büyük", maxPasswordFile)
		}
		return wallet.PasswordFromFile(data)
	}
	if a.tty < 0 {
		return nil, errors.New("parola terminalden okunur; betiklerde -password-file kullanın")
	}
	fmt.Fprint(a.err, prompt)
	pw, err := term.ReadPassword(a.tty)
	fmt.Fprintln(a.err)
	return pw, err
}

// newPassword yeni parolayı okur ve kuralını denetler; terminalde iki kez sorar.
func (a *app) newPassword(passFile string) ([]byte, error) {
	pw, err := a.readPassword(passFile, fmt.Sprintf("Yeni parola (en az %d karakter): ", wallet.MinPasswordLen))
	if err != nil {
		return nil, err
	}
	if err := wallet.CheckNewPassword(pw); err != nil {
		clear(pw)
		return nil, err
	}
	if passFile == "" {
		again, err := a.readPassword("", "Parola (yeniden): ")
		same := err == nil && bytes.Equal(pw, again)
		clear(again)
		if !same {
			clear(pw)
			if err == nil {
				err = errors.New("iki parola aynı değil")
			}
			return nil, err
		}
	}
	return pw, nil
}

// readCode yedek kodunu standart girdiden okur: kod tamamlanana (wallet.RecoveryFields parça),
// koddan sonraki ilk boş satıra ya da girdinin sonuna kadar satır toplar. Kod komut satırı
// seçeneğiyle alınmaz. Yazım denetimi wallet paketindedir.
func (a *app) readCode() string {
	var fields []string
	for lines := 0; lines < maxCodeLines && len(fields) < wallet.RecoveryFields; lines++ {
		line, err := a.in.ReadString('\n')
		f := strings.Fields(line)
		if len(f) == 0 && len(fields) > 0 {
			break
		}
		fields = append(fields, f...)
		if err != nil {
			break
		}
	}
	return strings.Join(fields, " ")
}

// confirm evet yanıtı bekler.
func (a *app) confirm(prompt string) bool {
	fmt.Fprint(a.err, prompt)
	line, _ := a.in.ReadString('\n')
	return strings.ToLower(strings.TrimSpace(line)) == "evet"
}

// printCode yedek kodunu uyarısıyla birlikte yazar.
func (a *app) printCode(k *wallet.Key) {
	fmt.Fprintf(a.out, "\nYEDEK KODU. Kâğıda yazın, fotoğrafını çekmeyin, kimseye göstermeyin.\n"+
		"Bu kodu bilen parayı harcar. Cüzdan dosyası ya da parolası kaybolursa parayı yalnızca bu kod geri getirir;\n"+
		"kod da kaybolursa para geri gelmez. İlk satır (etiket ve ağ adı) kodun parçasıdır.\n\n%s\n\n", k.RecoveryCode())
}

// create açılmış cüzdanı yeni bir dosyaya yazar, dosyayı diskten yeniden okuyup aynı parolayla
// açar ve aynı cüzdanı verdiğini denetler: yedek kodu gösterilmeden ya da adres bildirilmeden
// önce dosyanın açıldığı bilinir.
func (a *app) create(path string, k *wallet.Key, pw []byte) error {
	data, err := k.Seal(pw, a.kdf)
	if err != nil {
		return err
	}
	if err := wallet.WriteNew(path, data); err != nil {
		return err
	}
	stored, err := wallet.ReadFile(path)
	if err == nil {
		var again *wallet.Key
		if again, err = wallet.Open(stored, pw); err == nil {
			if again.Address() != k.Address() || again.RecoveryCode() != k.RecoveryCode() {
				err = errors.New("dosyadan açılan cüzdan yazılanla aynı değil")
			}
			again.Wipe()
		}
	}
	if err != nil {
		return fmt.Errorf("cüzdan dosyası yazıldı ama yeniden açılamadı, kullanmayın (%s): %w", path, err)
	}
	a.warnMode(path)
	return nil
}

func (a *app) cmdNew(args []string) (int, error) {
	fs := a.flags("new")
	path := fs.String("wallet", "", "oluşturulacak cüzdan dosyası")
	network := fs.String("network", "", "ağ: testnet ya da regtest")
	passFile := fs.String("password-file", "", "parolanın okunacağı dosya (betikler için)")
	skip := fs.Bool("skip-backup-check", false, "yedek kodunu yeniden yazdırma adımını atla (yalnızca betikler ve testler için)")
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" || *network == "" {
		return exitUsage, errors.New("-wallet ve -network gerekli")
	}
	if err := wallet.CheckNetwork(*network); err != nil {
		return exitError, err
	}
	if _, err := os.Lstat(*path); err == nil {
		return exitError, fmt.Errorf("%s zaten var; var olan bir dosyanın üzerine yazılmaz", *path)
	}
	pw, err := a.newPassword(*passFile)
	if err != nil {
		return exitError, err
	}
	defer clear(pw)
	k, err := wallet.NewKey(*network)
	if err != nil {
		return exitError, err
	}
	defer k.Wipe()
	if err := a.create(*path, k, pw); err != nil {
		return exitError, err
	}
	a.printCode(k)
	if !*skip {
		if err := a.confirmCode(k); err != nil {
			fmt.Fprintf(a.out, "Cüzdan dosyası oluşturuldu (%s) ama yedek kodu doğrulanmadı.\n"+
				"Kodu yeniden görmek için backup, kâğıdınızı denetlemek için backup -verify komutunu kullanın;\n"+
				"doğrulamadan bu adrese para göndermeyin.\n", *path)
			return exitError, err
		}
		fmt.Fprintln(a.out, "Yedek kodu doğru yazıldı.")
	}
	fmt.Fprintf(a.out, "Cüzdan hazır: %s\nAğ: %s\nAdres: %s\n", *path, k.Network(), k.Address())
	return exitOK, nil
}

// confirmCode kullanıcıdan yedek kodunu yeniden yazmasını ister; codeAttempts denemede tutmazsa
// hata döner.
func (a *app) confirmCode(k *wallet.Key) error {
	for try := 1; ; try++ {
		fmt.Fprintln(a.err, "Kodu kâğıda yazdıktan sonra, kâğıttan okuyarak buraya yeniden yazın (ilk satır dahil):")
		err := k.CheckRecovery(a.readCode())
		if err == nil {
			return nil
		}
		fmt.Fprintln(a.err, "Kod tutmadı:", printable(err.Error()))
		if try == codeAttempts {
			return errors.New("yedek kodu doğrulanamadı")
		}
	}
}

func (a *app) cmdRestore(args []string) (int, error) {
	fs := a.flags("restore")
	path := fs.String("wallet", "", "oluşturulacak cüzdan dosyası")
	passFile := fs.String("password-file", "", "yeni parolanın okunacağı dosya (betikler için)")
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" {
		return exitUsage, errors.New("-wallet gerekli")
	}
	if _, err := os.Lstat(*path); err == nil {
		return exitError, fmt.Errorf("%s zaten var; var olan bir dosyanın üzerine yazılmaz", *path)
	}
	fmt.Fprintln(a.err, "Yedek kodunu yazın (ilk satır etiket ve ağ adı, ardından gruplar):")
	text := a.readCode()
	network, master, err := wallet.DecodeRecovery(text)
	if err != nil {
		if errors.Is(err, wallet.ErrRecoveryChecksum) {
			a.suggestRepairs(text)
		}
		return exitError, err
	}
	k, err := wallet.KeyFromMaster(network, master)
	clear(master)
	if err != nil {
		return exitError, err
	}
	defer k.Wipe()
	fmt.Fprintf(a.out, "Kod geçerli.\nAğ: %s\nAdres: %s\n", k.Network(), k.Address())
	pw, err := a.newPassword(*passFile)
	if err != nil {
		return exitError, err
	}
	defer clear(pw)
	if err := a.create(*path, k, pw); err != nil {
		return exitError, err
	}
	fmt.Fprintf(a.out, "Cüzdan geri getirildi: %s\n"+
		"Not: bu cüzdanın başka bir dosyasından gönderilip sonucu belli olmayan bir işlem varsa kaydı o dosyanın yanında kalır, bu dosyaya gelmez.\n"+
		"Yanıtını göremediğiniz bir ödemeyi bu dosyadan yeniden göndermeden önce info ile bakiyeyi denetleyin.\n", *path)
	return exitOK, nil
}

// suggestRepairs sağlaması tutmayan kod için bir ya da iki hanelik düzeltme önerilerini yazar.
// Öneri kanıt değildir; kullanıcı kâğıdıyla karşılaştırır ve komutu düzeltilmiş kodla yeniden verir.
func (a *app) suggestRepairs(text string) {
	repairs, err := wallet.RepairRecovery(text)
	if err != nil || len(repairs) == 0 {
		fmt.Fprintln(a.err, "Bir ya da iki hanesi değiştirilerek sağlaması tutan bir kod bulunamadı; kâğıdı baştan sona karşılaştırın.")
		return
	}
	typed := strings.Fields(strings.ToLower(text))
	fmt.Fprintln(a.err, "Sağlama şu değişikliklerle tutuyor. Kâğıdınızla karşılaştırın; orada da öyle yazıyorsa kodu düzeltip komutu yeniden verin:")
	for i, r := range repairs {
		fixed := strings.Fields(r.Code)
		var parts []string
		for _, g := range r.Groups {
			parts = append(parts, fmt.Sprintf("%d. grup %s yerine %s", g, typed[g+1], fixed[g+1]))
		}
		fmt.Fprintf(a.err, "  öneri %d: %s\n", i+1, strings.Join(parts, ", "))
	}
}

func (a *app) cmdBackup(args []string) (int, error) {
	fs := a.flags("backup")
	path := fs.String("wallet", "", "cüzdan dosyası")
	passFile := fs.String("password-file", "", "parolanın okunacağı dosya (betikler için)")
	verify := fs.Bool("verify", false, "kodu gösterme; kâğıttaki kodu yazdırıp cüzdanınkiyle karşılaştır")
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" {
		return exitUsage, errors.New("-wallet gerekli")
	}
	k, err := a.open(*path, *passFile)
	if err != nil {
		return exitError, err
	}
	defer k.Wipe()
	if !*verify {
		a.printCode(k)
		fmt.Fprintf(a.out, "Ağ: %s\nAdres: %s\n", k.Network(), k.Address())
		return exitOK, nil
	}
	fmt.Fprintln(a.err, "Kâğıttaki yedek kodunu yazın (ilk satır dahil):")
	if err := k.CheckRecovery(a.readCode()); err != nil {
		return exitError, err
	}
	fmt.Fprintf(a.out, "Kâğıttaki kod doğru: bu cüzdanı (%s) geri getirir.\n", k.Address())
	return exitOK, nil
}

func (a *app) cmdAddress(args []string) (int, error) {
	fs := a.flags("address")
	path := fs.String("wallet", "", "cüzdan dosyası")
	verify := fs.Bool("verify", false, "parolayı sor ve adresi ana sırdan türeterek doğrula")
	passFile := fs.String("password-file", "", "-verify için parolanın okunacağı dosya (betikler için)")
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" {
		return exitUsage, errors.New("-wallet gerekli")
	}
	// -verify'ı unutan betik doğrulanmamış adresi sessizce almasın.
	if *passFile != "" && !*verify {
		return exitUsage, errors.New("-password-file yalnızca -verify ile kullanılır (address -verify adresi parolayla doğrular)")
	}
	if *verify {
		k, err := a.open(*path, *passFile)
		if err != nil {
			return exitError, err
		}
		defer k.Wipe()
		fmt.Fprintln(a.out, k.Address())
		fmt.Fprintf(a.err, "(%s ağı; adres parolayla açılan ana sırdan türetildi)\n", k.Network())
		return exitOK, nil
	}
	h, err := a.header(*path)
	if err != nil {
		return exitError, err
	}
	fmt.Fprintln(a.out, h.Address)
	fmt.Fprintf(a.err, "(%s ağı; adres dosyadan okundu, parolayla doğrulanmadı: doğrulamak için address -verify)\n", h.Network)
	return exitOK, nil
}

func (a *app) cmdInfo(args []string) (int, error) {
	fs := a.flags("info")
	path := fs.String("wallet", "", "cüzdan dosyası")
	nf := addNodeFlags(fs)
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" {
		return exitUsage, errors.New("-wallet gerekli")
	}
	h, err := a.header(*path)
	if err != nil {
		return exitError, err
	}
	c, p, err := a.connect(h, nf)
	if err != nil {
		return exitError, err
	}
	bal, err := c.Balance(h.Address)
	if err != nil {
		return exitError, err
	}
	fmt.Fprintf(a.out, "Ağ: %s\nAdres: %s\nDüğüm: %s (uç %d)\n", h.Network, h.Address, printable(*nf.url), bal.TipHeight)
	fmt.Fprintf(a.out, "Onaylı bakiye: %s KUANT\nOlgunlaşmamış kazım ödülü: %s KUANT\n", core.FormatAmount(bal.Confirmed), core.FormatAmount(bal.Immature))
	fmt.Fprintf(a.out, "Havuzda bekleyen: giden %s KUANT, gelen %s KUANT\nHarcanabilir: %s KUANT\n",
		core.FormatAmount(bal.PendingOutgoing), core.FormatAmount(bal.PendingIncoming), core.FormatAmount(*bal.Spendable))
	fmt.Fprintln(a.out, "Bu değerler düğümün bildirdiğidir; cüzdan bunları kendisi doğrulamaz.")
	rep, err := wallet.ResolvePending(c, wallet.PendingPath(*path), h, p, false)
	if err != nil {
		return exitError, err
	}
	if rep == nil {
		if err := wallet.PoolBusy(bal); err != nil {
			fmt.Fprintf(a.out, "Açık işlem: %v.\n", err)
		} else {
			fmt.Fprintln(a.out, "Açık işlem yok.")
		}
		return exitOK, nil
	}
	a.printPending(rep, p)
	if rep.State == wallet.PendingOpen {
		fmt.Fprintf(a.out, "İzlemek ve aynı işlemi yeniden göndermek için: qbtc-wallet pending -wallet %s\n", *path)
	} else {
		fmt.Fprintf(a.out, "Kaydı kapatmak için: qbtc-wallet pending -close -wallet %s\n", *path)
	}
	return exitOK, nil
}

// settledCode sonuçlanan işlemin sonucunu çıkış koduna çevirir: betikler "ödeme yapıldı" ile
// "ödeme yapılmadı"yı çıkış kodundan ayırır. Kayıt durdukça sonuç yeniden sorulabilir; kapandıktan
// sonra sorulamaz.
func settledCode(s wallet.PendingState) int {
	if s == wallet.PendingConfirmed {
		return exitConfirmed
	}
	return exitExpired
}

// roughly blok sayısını ağın hedef blok süresiyle yaklaşık süreye çevirir.
func roughly(blocks int64, p *core.Params) string {
	minutes := blocks * p.TargetSpacing / 60
	if minutes < 120 {
		return fmt.Sprintf("yaklaşık %d dakika", max(minutes, 1))
	}
	return fmt.Sprintf("yaklaşık %d saat", (minutes+30)/60)
}

// printPending bekleyen işlemi ve düğüme göre durumunu yazar.
func (a *app) printPending(r *wallet.PendingReport, p *core.Params) {
	tx := &r.Pending.Tx
	fmt.Fprintf(a.out, "Cüzdanın son işlemi: %s\n  Alıcı: %s\n  Tutar: %s KUANT, ücret: %s KUANT, nonce: %d\n  İmzalandı: %s, son geçerli yükseklik: %d\n",
		r.Pending.TxID, wallet.AddressText(p.Name, tx.Receiver), core.FormatAmount(tx.Amount), core.FormatAmount(tx.Fee), tx.Nonce,
		r.Pending.Created.UTC().Format("2006-01-02 15:04 MST"), tx.ExpiryHeight)
	switch r.State {
	case wallet.PendingConfirmed:
		fmt.Fprintf(a.out, "Durum: ONAYLANDI. %d yüksekliğindeki blokta, %d onay (düğümün ucu %d).\n", r.Height, r.Confirmations, r.TipHeight)
	case wallet.PendingExpired:
		fmt.Fprintf(a.out, "Durum: SÜRESİ DOLDU. Düğümün ucu %d; işlem zincire girmedi ve artık giremez: bu ödeme yapılmadı.\n", r.TipHeight)
	default:
		// Süre dolumu, uç son kullanma yüksekliğini wallet.ExpiryDepth bloktan fazla geçince ilan edilir.
		left := tx.ExpiryHeight + wallet.ExpiryDepth + 1 - r.TipHeight
		if r.TipHeight >= tx.ExpiryHeight {
			fmt.Fprintf(a.out, "Durum: AÇIK. Düğümün zincirinde onaylanmadı ve artık yeni bir bloğa giremez (düğümün ucu %d). "+
				"Zincirin son blokları değişebileceğinden süresi dolmuş sayılması için %d blok daha (%s) beklenir.\n",
				r.TipHeight, left, roughly(left, p))
			return
		}
		fmt.Fprintf(a.out, "Durum: AÇIK. Henüz onaylanmadı (düğümün ucu %d). Onaylanmazsa %d blok sonra (%s) süresi dolmuş sayılır.\n",
			r.TipHeight, left, roughly(left, p))
		var ne *wallet.NodeError
		switch {
		case !r.Resubmitted:
		case r.SubmitErr == nil:
			fmt.Fprintln(a.out, "Aynı işlem düğüme yeniden gönderildi ve havuza alındı.")
		case errors.As(r.SubmitErr, &ne) && ne.Status == http.StatusConflict:
			fmt.Fprintf(a.out, "Aynı işlem düğüme yeniden gönderildi; düğüm onu zaten biliyor ya da aynı nonce için başka bir işlem bekletiyor (yanıt: %s).\n", printable(ne.Message))
		default:
			fmt.Fprintf(a.out, "Aynı işlem düğüme yeniden gönderildi; yanıt: %s\n", printable(r.SubmitErr.Error()))
		}
	}
}

func (a *app) cmdPending(args []string) (int, error) {
	fs := a.flags("pending")
	path := fs.String("wallet", "", "cüzdan dosyası")
	closeRecord := fs.Bool("close", false, "sonuçlanan (onaylanmış ya da süresi dolmuş) işlemin kaydını kapat")
	nf := addNodeFlags(fs)
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" {
		return exitUsage, errors.New("-wallet gerekli")
	}
	h, err := a.header(*path)
	if err != nil {
		return exitError, err
	}
	c, p, err := a.connect(h, nf)
	if err != nil {
		return exitError, err
	}
	pendingPath := wallet.PendingPath(*path)
	rep, err := wallet.ResolvePending(c, pendingPath, h, p, true)
	if err != nil {
		return exitError, err
	}
	if rep == nil {
		bal, err := c.Balance(h.Address)
		if err != nil {
			return exitError, err
		}
		if err := wallet.PoolBusy(bal); err != nil {
			fmt.Fprintf(a.out, "Açık işlem: %v.\n", err)
			return exitOpen, nil
		}
		fmt.Fprintln(a.out, "Açık işlem yok.")
		return exitOK, nil
	}
	a.printPending(rep, p)
	if rep.State == wallet.PendingOpen {
		fmt.Fprintln(a.out, "İşlem sonuçlanıp kaydı kapatılana kadar bu cüzdan yeni işlem imzalamaz.")
		if *closeRecord {
			fmt.Fprintln(a.out, "Kayıt kapatılmadı: sonucu belli olmayan işlemin kaydı kapatılmaz.")
		}
		return exitOpen, nil
	}
	// Kayıt yalnızca açıkça istenince kapatılır: kapandıktan sonra cüzdan bu işlemi hatırlamaz ve
	// sonucu görmeyen kullanıcı aynı ödemeyi yeniden gönderebilir. Gözetimsiz çalışan bir pending
	// (zamanlanmış görev) böylece kimsenin görmediği bir sonucu silemez; kayıt durdukça sonuç
	// yeniden sorulabilir.
	if !*closeRecord {
		fmt.Fprintf(a.out, "Kayıt duruyor: sonuç yeniden sorulabilir, cüzdan ise yeni işlem imzalamaz.\n"+
			"Sonucu gördükten sonra kaydı kapatmak için: qbtc-wallet pending -close -wallet %s\n", *path)
		return settledCode(rep.State), nil
	}
	// Sonucun tamamı kapatmadan önce yazılır ve yerine ulaştığı denetlenir; kapattıktan sonra
	// standart çıktıya bir şey yazılmaz: okuyucusu kapanmış bir boruya yazan süreç, kaydı sildiği
	// halde çıkış kodunu veremeden sonlandırılırdı. Bu yüzden ileti "kapatıldı" demez: kapatma
	// başarısız olursa komut hata verir ve kayıt durur.
	fmt.Fprintln(a.out, "Kayıt kapatılıyor; bu komut hata vermeden biterse cüzdan yeni işlem imzalayabilir.")
	if err := a.outErr(); err != nil {
		return exitError, fmt.Errorf("sonuç yazılamadı, kayıt kapatılmadı: %w", err)
	}
	if err := wallet.ClosePending(pendingPath, h, p, rep); err != nil {
		return exitError, err
	}
	return settledCode(rep.State), nil
}

func (a *app) cmdSend(args []string) (int, error) {
	fs := a.flags("send")
	path := fs.String("wallet", "", "cüzdan dosyası")
	nf := addNodeFlags(fs)
	passFile := fs.String("password-file", "", "parolanın okunacağı dosya (betikler için)")
	to := fs.String("to", "", "alıcı adresi (cüzdanın ağının adresi: testnet tkuant1..., regtest rkuant1...)")
	amountText := fs.String("amount", "", "tutar, KUANT (örnek: 12.5)")
	feeText := fs.String("fee", "", "işlem ücreti, KUANT (verilmezse en az ücret)")
	lifetime := fs.Int64("lifetime", 0, "işlemin geçerli kalacağı blok sayısı (verilmezse ağın varsayılanı, yaklaşık 1 gün)")
	yes := fs.Bool("yes", false, "özeti sormadan onayla (betikler için)")
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" || *to == "" || *amountText == "" {
		return exitUsage, errors.New("-wallet, -to ve -amount gerekli")
	}
	req := wallet.SendRequest{Fee: wallet.FeeAuto, Lifetime: *lifetime}
	var err error
	if req.Amount, err = core.ParseAmount(*amountText); err != nil {
		return exitUsage, err
	}
	if *feeText != "" {
		if req.Fee, err = core.ParseAmount(*feeText); err != nil {
			return exitUsage, err
		}
	}
	if *lifetime < 0 {
		return exitUsage, errors.New("-lifetime negatif olamaz")
	}

	h, err := a.header(*path)
	if err != nil {
		return exitError, err
	}
	// Alıcı adresi bir kez, cüzdanın ağıyla çözülür: yazım denetimi ve ağ öneki burada, düğüme
	// sorulmadan denetlenir. Bundan sonra alıcı hesap kimliğidir (işleme yazılan ve imzalanan ad);
	// receiver verilen adresin kanonik yazımıdır ve imzadan önce işlemdeki kimlikle karşılaştırılır
	// (checkReceiver).
	if req.Receiver, err = address.Decode(h.Network, *to); err != nil {
		return exitError, fmt.Errorf("alıcı adresi geçerli değil: %w", err)
	}
	receiver, err := address.Encode(h.Network, req.Receiver)
	if err != nil {
		return exitError, fmt.Errorf("alıcı adresi geçerli değil: %w", err)
	}
	c, p, err := a.connect(h, nf)
	if err != nil {
		return exitError, err
	}
	pendingPath := wallet.PendingPath(*path)
	// Önce önceki işlemin kaydı: kayıt durdukça (işlem açık da olsa, sonucu belli olmuş da olsa) bu
	// komut yeni işlem imzalamaz ve kaydı kapatmaz; kaydı yalnızca pending -close kapatır. Böylece
	// sonucunu göremediği gönderimi yineleyen kullanıcı, komutu kaç kez verirse versin ikinci bir
	// ödeme değil, öncekinin durumunu görür.
	rep, err := wallet.ResolvePending(c, pendingPath, h, p, true)
	if err != nil {
		return exitError, err
	}
	if rep != nil {
		a.printPending(rep, p)
		switch rep.State {
		case wallet.PendingOpen:
			fmt.Fprintln(a.out, "Yeni işlem imzalanmadı: önceki işlemin sonucu belli olmadan ikinci bir ödeme imzalanmaz.")
		case wallet.PendingConfirmed:
			fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: önceki ödeme yapıldı, kaydı henüz kapatılmadı. Aynı ödemeyi yeniden göndermeyin.\n"+
				"Başka bir ödeme için önce kaydı kapatın: qbtc-wallet pending -close -wallet %s\n", *path)
		default:
			fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: önceki ödeme yapılmadı, kaydı henüz kapatılmadı.\n"+
				"Yeniden göndermek için önce kaydı kapatın: qbtc-wallet pending -close -wallet %s\n", *path)
		}
		// Yanıtını göremediği ya da yarıda kesilen komutu yineleyen kullanıcı ve betik için: duran
		// kayıt, şimdi istenen ödemenin kendisi olabilir.
		if tx := &rep.Pending.Tx; rep.State != wallet.PendingExpired && tx.Receiver == req.Receiver && tx.Amount == req.Amount {
			fmt.Fprintln(a.out, "DİKKAT: kayıttaki işlem bu komutla istenenle aynı alıcıya ve aynı tutarda: istediğiniz ödeme büyük olasılıkla bu işlemin kendisidir. "+
				"Kayıt kapatıldıktan sonra aynı komutu yinelemek ikinci bir ödeme olur.")
		}
		return exitOpen, nil
	}

	q, err := wallet.Prepare(c, h, p, req, a.now())
	if errors.Is(err, wallet.ErrPoolBusy) {
		fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: %v.\n", err)
		return exitOpen, nil
	}
	if err != nil {
		return exitError, err
	}
	if err := checkReceiver(h.Network, &q.Tx, receiver); err != nil {
		return exitError, err
	}
	// Özet, onay sorusunun yazıldığı yere yazılır: standart çıktısı dosyaya yönlendirilmiş bir
	// komutta kullanıcı neyi onayladığını görmeden "evet" yazmasın.
	summary := a.out
	if !*yes {
		summary = a.err
	}
	printQuote(summary, h, q, p)
	if !*yes && !a.confirm("Göndermek için evet yazın: ") {
		fmt.Fprintln(a.out, "Vazgeçildi; hiçbir şey imzalanmadı.")
		return exitError, nil
	}
	k, err := a.open(*path, *passFile)
	if err != nil {
		return exitError, err
	}
	defer k.Wipe()
	if k.Address() != h.Address || k.Network() != h.Network {
		return exitError, errors.New("cüzdan dosyası işlem hazırlanırken değişti; hiçbir şey imzalanmadı")
	}
	res, err := wallet.Send(c, k, p, q, pendingPath, a.now())
	if err != nil {
		return exitError, fmt.Errorf("hiçbir şey gönderilmedi: %w", err)
	}
	fmt.Fprintf(a.out, "İşlem imzalandı. Kimlik: %s\n", res.TxID)
	if res.SubmitErr != nil {
		fmt.Fprintf(a.out, "Düğüm işlemi kabul etmedi ya da yanıtı alınamadı: %s\n", printable(res.SubmitErr.Error()))
		fmt.Fprintf(a.out, "İşlem %d yüksekliğine kadar geçerlidir ve ağa ulaşmış olabilir; kaydı saklandı (%s).\n"+
			"İşlem sonuçlanıp kaydı kapatılana kadar bu cüzdan yeni işlem imzalamaz.\n"+
			"Aynı işlemi yeniden göndermek ve sonucu izlemek için: qbtc-wallet pending -wallet %s\n", res.Tx.ExpiryHeight, pendingPath, *path)
		return exitUnsure, nil
	}
	fmt.Fprintf(a.out, "Düğüm işlemi havuza aldı; henüz onaylanmadı.\nSonucu görmek için: qbtc-wallet pending -wallet %s (sonuçlanan işlemin kaydını -close kapatır)\n", *path)
	return exitOK, nil
}

// checkReceiver imzalanacak işlemin alıcısının, kullanıcının verdiği adresin gösterdiği hesap
// olduğunu denetler: işlemdeki hesap kimliği adrese yeniden yazılır ve verilen adresin kanonik
// yazımıyla karşılaştırılır. Çözme ile işlemin kurulması arasında bir hata alıcıyı değiştirdiyse
// hiçbir şey gösterilmez ve imzalanmaz.
func checkReceiver(network string, tx *core.Transaction, want address.Address) error {
	got, err := address.Encode(network, tx.Receiver)
	if err != nil || got != want {
		return errors.New("hazırlanan işlemin alıcısı verilen adresle aynı değil; hiçbir şey imzalanmadı")
	}
	return nil
}

// printQuote imzalanacak işlemin özetini yazar. Alıcı, işlemdeki hesap kimliğinden yeniden yazılan
// adrestir: kullanıcı imzalanacak şeyi görür, yazdığı metnin yankısını değil.
func printQuote(w io.Writer, h wallet.Header, q *wallet.Quote, p *core.Params) {
	tx := &q.Tx
	receiver := wallet.AddressText(h.Network, tx.Receiver)
	fmt.Fprintf(w, "Gönderim özeti (%s ağı)\n  Gönderen: %s\n  Alıcı:    %s\n            %s\n", h.Network, h.Address, receiver, groupAddress(receiver))
	fmt.Fprintf(w, "  Tutar:    %s KUANT\n  Ücret:    %s KUANT\n  Toplam:   %s KUANT (gönderimden sonra harcanabilir: %s KUANT)\n",
		core.FormatAmount(tx.Amount), core.FormatAmount(tx.Fee), core.FormatAmount(tx.Amount+tx.Fee), core.FormatAmount(q.Remaining))
	fmt.Fprintf(w, "  Nonce %d; %d yüksekliğine kadar geçerli (düğümün ucu %d)\n", tx.Nonce, tx.ExpiryHeight, q.TipHeight)
	fmt.Fprintf(w, "İşlem onaylanmazsa cüzdan %s boyunca yeni işlem imzalamaz (-lifetime ile kısaltılır, en az %d blok).\n",
		roughly(tx.ExpiryHeight+wallet.ExpiryDepth+1-q.TipHeight, p), wallet.MinTxLifetime())
	if wallet.UnusualFee(tx.Fee) {
		fmt.Fprintf(w, "DİKKAT: ücret olağan en az ücretin (%s KUANT) çok üstünde.\n", core.FormatAmount(core.MempoolMinFee))
	}
	fmt.Fprintln(w, "Adresin yazım denetimi tuttu: yazımı bozuk ya da başka ağa ait bir adres reddedilirdi. Denetim, doğru yazılmış ama "+
		"başka birine ait adresi yakalamaz (yanlış kopyalanan adres, panodaki adresi değiştiren zararlı yazılım): alıcı adresini kaynağıyla karşılaştırın.")
}

// groupAddress adresi gözle karşılaştırmayı kolaylaştırmak için ağ önekine (ayırıcı "1" dahil) ve
// beşer karakterlik gruplara böler. Yalnızca gösterim içindir; adres biçimi değildir ve gruplanmış
// yazım adres olarak kabul edilmez. Ayırıcı metindeki son "1"dir (adresin veri alfabesinde "1"
// yoktur); ayırıcısı olmayan metin olduğu gibi döner.
func groupAddress(addr string) string {
	const group = 5
	sep := strings.LastIndexByte(addr, '1')
	if sep < 0 {
		return addr
	}
	parts := []string{addr[:sep+1]}
	for rest := addr[sep+1:]; rest != ""; {
		n := min(group, len(rest))
		parts = append(parts, rest[:n])
		rest = rest[n:]
	}
	return strings.Join(parts, " ")
}
