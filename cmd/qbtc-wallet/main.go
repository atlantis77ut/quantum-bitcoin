// Komut qbtc-wallet KuantBTC'nin komut satırı cüzdanıdır: anahtarı kullanıcının bilgisayarında
// tutar, işlemleri orada imzalar ve bir düğümün HTTP API'si üzerinden gönderir. Bu sürüm yalnızca
// test ağlarında (testnet, regtest) cüzdan açar. Kullanım, biçimler ve tehdit modeli:
// docs/CUZDAN.md.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/term"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
	"quantum-bitcoin/payuri"
	"quantum-bitcoin/wallet"
)

// Çıkış kodları (docs/CUZDAN.md, betikler).
const (
	exitOK        = 0 // send: işlem imzalandı ve düğüm onu havuzuna aldı (henüz onaylanmadı); pending: kayıt yok
	exitError     = 1 // send: bu çağrıda hiçbir işlem gönderilmedi
	exitUsage     = 2
	exitOpen      = 3 // send: yeni işlem imzalanmadı (önceki işlemin kaydı duruyor ya da havuzda kaydı olmayan bir işlem var); pending: işlem açık
	exitConfirmed = 4 // pending: işlem onaylanmış (ödeme yapıldı); -close verildiyse kaydı da kapatıldı. send -id: bu kimlikle ödeme zaten yapılmış, yeni işlem imzalanmadı
	exitExpired   = 5 // pending: işlemin süresi dolmuş (ödeme yapılmadı); -close verildiyse kaydı da kapatıldı
	exitUnsure    = 6 // send: işlem imzalandı ve kaydedildi ama düğüm kabul etmedi ya da yanıtı alınamadı
	exitConflict  = 7 // send: istek cüzdanın geçmişiyle çelişiyor (onaysız yinelenen ödeme, gözden geçirilmemiş kimliksiz ödeme varken kimlikli istek, başka ödemede kullanılmış kimlik); hiçbir şey imzalanmadı ve insan araya girmedikçe (review, -repeat-of) aynı komut aynı sonucu verir
)

const (
	// maxCodeLines yedek kodu okunurken beklenen en çok satır sayısıdır.
	maxCodeLines = 32
	// maxPasswordFile parola dosyasının en çok boyutudur.
	maxPasswordFile = 4 << 10
	// codeAttempts yeni cüzdanda yedek kodunu yeniden yazma denemesi sayısıdır.
	codeAttempts = 3
	// lockWait cüzdan dosyasının kilidi başka bir komuttayken en çok beklenen süredir.
	lockWait = 20 * time.Second
	// confirmDigits ödeme bağlantısıyla gönderimde sorulan onay kodunun hane sayısıdır (confirmLink).
	confirmDigits = 4
	// maxLinkLine standart girdiden okunan ödeme bağlantısı satırının, satır sonuyla birlikte en çok
	// boyudur; terminal bir satırda bundan fazlasını vermez (linkLine).
	maxLinkLine = 4 << 10
	// maxLinkTail standart girdiden okunan ödeme bağlantısının ardından gelebilecek en çok bayttır;
	// yalnızca boşluk ve satır sonu olabilir (readLink).
	maxLinkTail = 1 << 10
	// linkBlank ödeme bağlantısı satırının çevresinde ve ardında girdi sayılmayan karakterlerdir.
	linkBlank = " \t\r\n"
	// linkQuiet terminalden okunan ödeme bağlantısının ardından bir turun süresidir: tur boyunca gelen
	// girdi okunur; hiçbir bayt gelmeyen tur sessizdir (settleLink, finish).
	linkQuiet = 150 * time.Millisecond
	// linkSilence terminalin susmuş sayılması için art arda geçmesi gereken sessiz tur sayısıdır (yaklaşık
	// bir saniye): yapıştırılan metnin kalanı yolda olabilir. Bağlantı ancak bu sessizlikten sonra okunmuş
	// sayılır (settleLink); bağlantıyı terminalden okuyan komut biterken de bu sessizliği bekler, çünkü komut
	// çıktıktan sonra varan satır kabuğa kalır (finish).
	linkSilence = 7
	// linkSettleRounds bağlantıdan sonra gelen boşluğun (boş satırlar) en çok kaç tur sürebileceğidir: bu
	// kadar turdur kesilmeyen girdi reddedilir. Komut biterken süren boşaltma bu kadar turu aşarsa
	// beklendiği kullanıcıya söylenir (finish).
	linkSettleRounds = 20
)

// errUsage seçenekler çözülemediğinde döner; iletiyi flag paketi yazmıştır.
var errUsage = errors.New("kullanım hatası")

const usageText = `qbtc-wallet: KuantBTC komut satırı cüzdanı (bu sürüm yalnızca test ağlarında cüzdan açar)

Kullanım: qbtc-wallet <komut> [seçenekler]

Komutlar:
  new      yeni cüzdan oluşturur ve yedek kodunu gösterir
  restore  cüzdanı yedek kodundan geri getirir
  backup   yedek kodunu yeniden gösterir; -verify ile kâğıttaki kodu denetler
  address  cüzdanın adresini yazar; -verify ile parolayla doğrular, -uri ile ödeme bağlantısı olarak yazar
  info     bakiyeyi, açık işlemi ve cüzdanın sayacını gösterir
  send     ödeme gönderir; -id ile isteğe kimlik verilir (aynı kimlikle ikinci bir ödeme imzalanmaz),
           -uri ile alıcı ve tutar bir ödeme bağlantısından okunur
  pending  son işlemin sonucunu gösterir (açıksa aynı işlemi yeniden gönderir); -close sonuçlanan işlemin kaydını kapatır,
           -id bir isteğin sonucunu sorar, -reconcile cüzdanın geçmişini düğümün zinciriyle uzlaştırır
  review   bir alıcıya bir tutarda istek kimliği verilmeden yapılmış ödemeleri gösterir ve terminalden yazılan onayla
           "gözden geçirildi" diye işaretler (işaretlenene kadar o alıcıya o tutardaki send -id istekleri sorulmadan imzalanmaz)

Seçenekler için: qbtc-wallet <komut> -h
Ayrıntı ve uyarılar: docs/CUZDAN.md
`

// nonceMovedHelp wallet.ErrNonceMoved hatasının ardından yazılır: o kayıt kendiliğinden kapanmaz.
const nonceMovedHelp = `Cüzdan bu işlem için "ödeme yapıldı" da "yapılmadı" da diyemiyor; kayıt durdukça yeni işlem imzalamaz.
  1. İşlem onaylanmış, düğümün işlem sorgusu yanlış yanıt veriyor olabilir: komutu başka bir düğümle (-node) yeniden verin.
  2. Aynı nonce'la başka bir işlem onaylanmış olabilir (cüzdanın başka bir kopyası göndermiştir). O zaman her düğüm aynı
     yanıtı verir ve bu işlem hiçbir zaman onaylanmaz. Nonce'u harcayan işlemi görmek ve kaydı kapatmak için:
       qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>
     Uzlaştırma o işlemi düğümden okur, imzasını doğrular, size gösterir ve onayınızla kaydı "çakıştı" sonucuyla kapatır.
     Kayıt dosyasını elle silmeyin: cüzdan o ödemeyi unutur.
Ayrıntı: docs/CUZDAN.md, uzlaştırma.
`

// badPendingHelp wallet.ErrBadPending hatasının ardından yazılır: okunamayan kaydı hiçbir komut silmez.
const badPendingHelp = `Cüzdan bu kaydı okuyamadığı sürece açık bir işlemi olup olmadığını bilemez ve yeni işlem imzalamaz; kaydı hiçbir komut silmez.
Kayıt, cüzdan dosyasının yanındaki <cüzdan dosyası>.pending.json dosyasıdır. Test ağı sıfırlandıysa (yeni genesis; adres
biçiminin değiştiği sürümde ikisi de sıfırlandı) eski zincirde imzalanmış işlem yeni zincirde geçemez: kayıt elle silinebilir.
Başka durumda dosyayı silmeden önce son ödemenizin alıcıya ulaşıp ulaşmadığını denetleyin: işlem hâlâ geçerliyse kaydı silmek
ikinci bir ödemeye yol açabilir.
Ayrıntı: docs/CUZDAN.md, bekleyen işlem kaydı.
`

// badHistoryHelp wallet.ErrBadHistory hatasının ardından yazılır: okunamayan geçmişi hiçbir komut silmez.
const badHistoryHelp = `Cüzdan geçmiş dosyasını okuyamadığı sürece hangi ödemeleri yaptığını bilemez: yeni işlem imzalamaz, kayıt kapatmaz ve dosyayı
kendiliğinden silmez. Geçmiş, cüzdan dosyasının yanındaki <cüzdan dosyası>.history.json dosyasıdır.
Dosya başka bir cüzdana ya da sıfırlanmış bir test ağının eski zincirine aitse başka bir ada taşıyın (silmeyin). Geçmişi olmayan
cüzdan, bu adresten zincire girmiş ödemeleri yeniden öğrenene kadar imzalamaz:
  qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>
Uzlaştırma zincirdeki ödemeleri geri getirir; istek kimlikleri (-id) ve sonuçsuz kalmış denemeler geri gelmez. Taşıdığınız
dosyadaki bir isteği yinelemeden önce sonucunu kendiniz denetleyin.
Ayrıntı: docs/CUZDAN.md, geçmiş dosyası.
`

// reconcileHelp cüzdanın geçmişi düğümün zinciriyle uyuşmadığında yazılır (wallet.ErrUnreconciled,
// wallet.ErrRequestUnsure, sayaç farkı): fark kendiliğinden kapatılmaz.
const reconcileHelp = `Cüzdanın geçmişi düğümün zinciriyle uyuşmuyor; cüzdan bu farkı kendiliğinden kapatmaz ve o zamana kadar imzalamaz.
Farkı görmek ve onayınızla geçmişe yazmak için:
  qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>          (bir istek kimliği için: -reconcile -id <kimlik>)
Düğüm zincirin gerisindeyse uzlaştırma bunu söyler ve hiçbir şeyi değiştirmez: düğümün yakalamasını bekleyin ya da başka bir düğüm kullanın (-node).
Ayrıntı: docs/CUZDAN.md, uzlaştırma.
`

type app struct {
	in  *bufio.Reader
	out io.Writer
	err io.Writer
	tty int // standart girdi bir terminalse dosya tanıtıcısı, değilse -1
	now func() time.Time
	kdf wallet.KDFParams
	// queue standart girdi bir terminalse onun girdi kuyruğudur: terminalden okunan ödeme bağlantısının
	// ardından gelen girdi oradan okunur ve atılır (settleLink, finish).
	queue inputQueue
	// muted terminal bir soru için susturulmuşken onu eski kipine döndürür (hush, unhush); intr o sıradaki
	// kesme karakteridir, yoksa -1.
	muted func() error
	intr  int
	// drain ödeme bağlantısının terminalden okunduğunu söyler: komut biterken terminal susana kadar gelen
	// girdi atılır (finish). cut bir sorunun kesme tuşuyla (Ctrl-C) kesildiğini söyler.
	drain, cut bool
	// interrupt, verilmişse, kesme tuşuyla kesilen komut biterken çağrılır ve tuşun olağan etkisini üretir
	// (SIGINT). Sınama sürecinin içinde çalışan komuta sinyal göndermeyen bir sayaç verilir.
	interrupt func()
	// lockWait cüzdan dosyasının kilidi için en çok bekleme süresidir (wallet.Lock).
	lockWait time.Duration
}

// inputQueue bir terminalin girdi kuyruğudur: klavyeden yazılmış ya da yapıştırılmış, komutun henüz
// okumadığı girdi. Gerçeği ttyQueue'dur (yalnızca Linux).
type inputQueue interface {
	// mute terminalin sinyal ve akış denetimi tuşlarını susturur (Ctrl-C, Ctrl-\, Ctrl-Z, Ctrl-S, Ctrl-Q):
	// basılan ya da yapıştırılan karakter komutu öldürmez, durdurmaz ve çıktısını kesmez; girdinin baytı
	// olur. Kesme karakteri (Ctrl-C) ayrıca satırı bitirir; intr onun baytıdır, terminalde böyle bir
	// karakter yoksa -1. restore terminali eski kipine döndürür.
	mute() (intr int, restore func() error, err error)
	// raw susturulmuş terminali ham kipe alır: satır düzenleme ve yankı kapanır, gelen her bayt olduğu gibi
	// kuyrukta kalır. Olağan kipte terminal silme tuşlarını iz bırakmadan yutar ve satır sonu gelmemiş
	// metni göstermez. cooked terminali raw'dan önceki kipe döndürür.
	raw() (cooked func() error, err error)
	// discard ham kipteki terminale window süresince gelen bütün girdiyi okuyup atar; süre dolmuşsa da
	// kuyruğa bir kez bakar. Atılan baytların sayısını ve içlerinde ne olduğunu döner (tailKind): cut kesme
	// karakteri (intr; yoksa -1), text boşluktan ve kesme karakterinden başka bir bayt.
	discard(window time.Duration, intr int) (n int, text, cut bool, err error)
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
	a := &app{in: bufio.NewReader(stdin), out: &tracked{w: stdout}, err: stderr, tty: -1, now: time.Now, kdf: wallet.DefaultKDF(), lockWait: lockWait}
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		a.tty = int(f.Fd())
		a.queue = ttyQueue(a.tty)
		a.interrupt = func() { interrupt(a.tty) }
	}
	return a.run(args)
}

func (a *app) run(args []string) int {
	// Komutun son işi: ödeme bağlantısı terminalden okunduysa terminal, hata iletisi de yazıldıktan sonra,
	// boşaltılır ve eski kipine döner.
	defer a.finish()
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
	case "review":
		cmd = a.cmdReview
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
		a.report(err)
	}
	return code
}

// report hatayı ve, türüne göre, yapılacak şeyi standart hataya yazar.
func (a *app) report(err error) {
	fmt.Fprintln(a.err, "hata:", printable(err.Error()))
	switch {
	case errors.Is(err, wallet.ErrNonceMoved):
		fmt.Fprint(a.err, nonceMovedHelp)
	case errors.Is(err, wallet.ErrBadPending):
		fmt.Fprint(a.err, badPendingHelp)
	case errors.Is(err, wallet.ErrBadHistory):
		fmt.Fprint(a.err, badHistoryHelp)
	case errors.Is(err, wallet.ErrUnreconciled), errors.Is(err, wallet.ErrRequestUnsure), errors.Is(err, wallet.ErrNonceMismatch),
		errors.Is(err, wallet.ErrHistoryStale):
		fmt.Fprint(a.err, reconcileHelp)
	}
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

// given seçeneğin komut satırında verildiğini söyler (değeri boş olsa da).
func given(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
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
	return a.confirmWord(prompt, "evet")
}

// confirmWord verilen sözcüğün yazılmasını bekler.
func (a *app) confirmWord(prompt, word string) bool {
	fmt.Fprint(a.err, prompt)
	line, _ := a.in.ReadString('\n')
	return strings.ToLower(strings.TrimSpace(line)) == word
}

// confirmLink ödeme bağlantısıyla gönderimin onay sorusudur: "evet" yerine, o anda üretilen ve soruyla
// birlikte gösterilen kod istenir; yinelenen ödemede (repeat) "yinele" sözcüğüyle birlikte. Bağlantı
// başkasının yazdığı metindir ve çoğunlukla yapıştırılır: çok satırlı bir metnin bağlantıdan sonraki
// satırları terminalin kuyruğunda bekler ve sıradaki soruyu, kullanıcı özeti görmeden yanıtlar. Sabit
// bir sözcük o metne önceden yazılabilir; soru sorulurken üretilen kod yazılamaz.
//
// Bağlantı terminalden okunduysa soru da susturulmuş terminalden okunur (hush): metnin geç varan kalanı bu
// soruya yazılmış sayılır ve içindeki bir Ctrl-C komutu öldürmemelidir. Soru sırasında basılan Ctrl-C
// errLinkCut döndürür. Doğru yanıtın ardından terminal eski kipine döner; yanıt tutmazsa susturulmuş kalır
// ve komut biterken boşaltılır (finish).
func (a *app) confirmLink(repeat bool) (bool, error) {
	limit := int64(1)
	for i := 0; i < confirmDigits; i++ {
		limit *= 10
	}
	n, err := rand.Int(rand.Reader, big.NewInt(limit))
	if err != nil {
		return false, fmt.Errorf("onay kodu üretilemedi; hiçbir şey imzalanmadı: %w", err)
	}
	code := fmt.Sprintf("%0*d", confirmDigits, n.Int64())
	prompt, word := fmt.Sprintf("Göndermek için onay kodunu yazın (%s): ", code), code
	if repeat {
		prompt, word = fmt.Sprintf("Bu komut İKİNCİ bir ödeme gönderir. Bilerek yinelemek için yinele sözcüğünü ve onay kodunu yazın (yinele %s): ", code), "yinele "+code
	}
	intr := -1
	if a.drain {
		if err := a.hush(); err != nil {
			return false, fmt.Errorf("onay bu terminalden okunamıyor; hiçbir şey imzalanmadı: %w", err)
		}
		intr = a.intr
	}
	fmt.Fprint(a.err, prompt)
	line, cut, _ := a.linkLine(intr)
	switch {
	case cut:
		return false, errLinkCut
	case strings.ToLower(strings.TrimSpace(string(line))) != word:
		return false, nil
	}
	if err := a.unhush(); err != nil {
		return false, fmt.Errorf("%w; hiçbir şey imzalanmadı", err)
	}
	return true, nil
}

// errLinkCut terminalden okunan bir sorunun kesme tuşuyla (Ctrl-C) kesildiğini söyler (readLink,
// confirmLink).
var errLinkCut = errors.New("soru kesme tuşuyla kesildi")

// hush terminali bir soru için susturur (queue.mute). Ödeme bağlantısı başkasının yazdığı metindir ve
// çoğunlukla yapıştırılır: içindeki bir Ctrl-C ya da Ctrl-\ komutu öldürür, Ctrl-Z durdurur, Ctrl-S
// çıktısını keserdi ve metnin kalanı, komut onu atamadan, kabuğa komut olarak kalırdı. Yanıt kabul edilirse
// terminal hemen eski kipine döner (unhush) ve komut çalışırken tuşlar olağan işler; edilmezse susturulmuş
// kalır ve komut biterken, kuyruk boşaltıldıktan sonra döner (finish).
func (a *app) hush() error {
	if a.muted != nil {
		return nil
	}
	intr, restore, err := a.queue.mute()
	if err != nil {
		return err
	}
	a.intr, a.muted = intr, restore
	return nil
}

// unhush susturulmuş terminali eski kipine döndürür.
func (a *app) unhush() error {
	if a.muted == nil {
		return nil
	}
	restore := a.muted
	a.muted = nil
	if err := restore(); err != nil {
		return fmt.Errorf("terminal eski kipine döndürülemedi (tuşlar beklendiği gibi çalışmıyorsa \"stty sane\" yazın): %w", err)
	}
	return nil
}

// readLink ödeme bağlantısını standart girdiden okur (send -uri -): tek satır. Satır sonu ve satırın
// başındaki, sonundaki boşluklar atılır (PowerShell ve cmd.exe boruları CR, cmd.exe ayrıca boşluk
// ekler); bağlantının içindeki boşluğu ayrıştırıcı reddeder. Satırdan sonra boşluktan başka bir şey
// gelmemelidir: ikinci bir satır, satırlara bölünmüş bir bağlantıyı (kırpılan tutar geçerli bir başka
// tutardır), bu komut için yazılmamış bir girdiyi ya da yapıştırılmış çok satırlı bir metni gösterir.
//
// Girdi bir terminalse soru sorulmadan önce terminal susturulur (hush) ve satırdan sonra gelen girdiye
// bakılır (settleLink). Soru sırasında basılan Ctrl-C satırı bitirir ve errLinkCut döner; satırın hemen
// ardından ya da ikinci kez basılan Ctrl-C de öyle. Ardından başka girdi geldiyse o bir tuş değil,
// yapıştırılmış bir metindir. Bağlantı okunduysa terminal eski kipine döner; okunmadıysa susturulmuş kalır
// ve komut biterken boşaltılır (finish).
func (a *app) readLink() (string, error) {
	intr := -1
	if a.tty >= 0 {
		// Kip, soru sorulmadan önce değiştirilir: kuyruğu denetlenemeyen bir terminale metin
		// yapıştırılması istenmez.
		if err := a.hush(); err != nil {
			return "", fmt.Errorf("ödeme bağlantısı bu terminalden okunamıyor (girdi kuyruğu denetlenemiyor); hiçbir şey sorulmadı: %w", err)
		}
		// Bundan sonra komut, hangi yoldan biterse bitsin, terminal susana kadar gelen girdiyi atar.
		a.drain = true
		intr = a.intr
		fmt.Fprint(a.err, "Ödeme bağlantısı: ")
	}
	line, cut, rerr := a.linkLine(intr)
	text := strings.Trim(string(line), linkBlank)
	extra := false
	if a.tty >= 0 {
		var qerr error
		if extra, cut, qerr = a.settleLink(intr, cut); qerr != nil {
			return "", fmt.Errorf("terminalin girdi kuyruğu denetlenemedi (ödeme bağlantısının ardından bekleyen girdi olabilir); hiçbir şey imzalanmadı: %w", qerr)
		}
	}
	switch {
	case errors.Is(rerr, bufio.ErrBufferFull):
		return "", fmt.Errorf("standart girdideki satır bir ödeme bağlantısı olamayacak kadar uzun (en çok %d bayt)", payuri.MaxLen)
	case rerr != nil && !errors.Is(rerr, io.EOF):
		return "", fmt.Errorf("ödeme bağlantısı standart girdiden okunamadı: %w", rerr)
	case extra:
		return "", errors.New("terminalden tek satır beklenirken birden çok satır geldi (çok satırlı bir metin yapıştırılmış olabilir): ödeme bağlantısı tek satırdır. " +
			"Terminal susana kadar gelen girdi atılır; hiçbir şey imzalanmadı")
	case cut:
		return "", errLinkCut
	case text == "":
		return "", errors.New("standart girdide ödeme bağlantısı yok: ilk satır boş")
	}
	if a.tty >= 0 {
		// Bağlantı okundu ve terminal sustu: komut çalışırken tuşlar olağan işler.
		if err := a.unhush(); err != nil {
			return "", fmt.Errorf("%w; hiçbir şey imzalanmadı", err)
		}
		return text, nil
	}
	rest, err := io.ReadAll(io.LimitReader(a.in, maxLinkTail+1))
	if err != nil {
		return "", fmt.Errorf("ödeme bağlantısı standart girdiden okunamadı: %w", err)
	}
	if len(rest) > maxLinkTail || strings.Trim(string(rest), linkBlank) != "" {
		return "", errors.New("standart girdide ödeme bağlantısından sonra başka girdi var: bağlantı tek satırdır ve girdide ondan başka bir şey olmamalıdır")
	}
	return text, nil
}

// linkLine standart girdiden bir satır okur: satır sonuna, girdinin sonuna ya da intr baytına kadar. intr
// susturulmuş terminalin kesme karakteridir (hush), yoksa -1; cut satırın o baytla kesildiğini söyler.
// Okunan bayt sınırlıdır: maxLinkLine baytta bitmeyen satır için bufio.ErrBufferFull döner.
func (a *app) linkLine(intr int) (line []byte, cut bool, err error) {
	for len(line) < maxLinkLine {
		b, rerr := a.in.ReadByte()
		if rerr != nil {
			return line, false, rerr
		}
		if int(b) == intr {
			return line, true, nil
		}
		if line = append(line, b); b == '\n' {
			return line, false, nil
		}
	}
	return line, false, bufio.ErrBufferFull
}

// settleLink terminalden okunan ödeme bağlantısı satırının ardından gelen girdiye bakar; boşluktan başka
// bir şey geldiyse extra döner. Çok satırlı bir metnin kalan satırları terminalin kuyruğunda bekler. Orada
// bırakılırsa sıradaki soruya yazılmış sayılır ve komut çıkınca kabuğa komut olarak kalır: ilk satırı bozuk
// bir bağlantı, ikincisi bir cüzdan komutu, üçüncüsü "evet" olan metin, kullanıcıya özet göstermeden
// yalnızca parolasını sordururdu.
//
// Terminal ham kipe alınır (queue.raw) ve turlar boyunca gelen her bayt okunur (queue.discard): metin
// terminale parça parça varabilir. Terminal susunca, yani art arda linkSilence tur hiçbir bayt gelmeyince,
// bağlantı okunmuş sayılır. Daha kısa bir sessizliği, metnin ortasında takılan bir uzak bağlantı (yitip
// yeniden gönderilen bir paket) da üretir: bağlantı okunduktan sonra tuşlar olağan çalışır, o sırada varan
// bir Ctrl-C komutu öldürür ve kalan satırlar kabuğa kalırdı. Yalnızca boşluk taşıyan girdi sayılmaz: satır
// sonunu CR LF ile veren bir yapıştırma boş bir ikinci satır bırakır. Boşluktan başka bir bayt, maxLinkTail
// baytı aşan ya da linkSettleRounds turdur kesilmeyen girdi reddedilir; kalanı komut biterken atılır
// (finish).
//
// Kesme karakteri (intr; yoksa -1) ayrı sayılır: boşluktan başka yalnızca o geldiyse girdi yapıştırılmış
// bir metin değil, basılan (iki kez basılan, basılı tutulan) tuştur ve soru kesilmiştir. cut satırın o
// tuşla bitip bitmediğidir (linkLine); dönen cancel ardından gelen girdiyi de katar.
//
// Denetim zamana dayanır: metnin ortasında bu sessizlikten uzun susan bir terminali susmuş sayar. Sonradan
// gelen satırlar onay sorusunu yanıtlayamaz (confirmLink) ve komut biterken atılır.
func (a *app) settleLink(intr int, cut bool) (extra, cancel bool, err error) {
	// Okuyucunun arabelleğinde kalan da gelen girdidir: terminal satırları tek tek verir, ama içine satır
	// sonu gömülmüş (Ctrl-V) bir satırın ve komut başlamadan önce yazılmış girdinin kalanı burada durur.
	total := a.in.Buffered()
	rest, _ := a.in.Peek(total)
	text, again := tailKind(rest, intr)
	a.in.Discard(total)
	if cut = cut || again; text || total > maxLinkTail {
		return text || !cut, cut, nil
	}
	cooked, err := a.queue.raw()
	if err != nil {
		return false, cut, err
	}
	defer func() {
		if cerr := cooked(); err == nil {
			err = cerr
		}
	}()
	for round, quiet := 1, 0; quiet < linkSilence; round++ {
		n, text, again, err := a.queue.discard(linkQuiet, intr)
		if err != nil {
			return false, cut, err
		}
		if n == 0 {
			quiet++
			continue
		}
		quiet, cut = 0, cut || again
		if total += n; text || total > maxLinkTail || round >= linkSettleRounds {
			return text || !cut, cut, nil
		}
	}
	return false, cut, nil
}

// tailKind terminalden okunan ödeme bağlantısı satırının ardından gelen baytları sınıflar: cut aralarında
// kesme karakteri (intr; yoksa -1), text boşluktan (linkBlank) ve kesme karakterinden başka bir bayt
// olduğunu söyler.
func tailKind(tail []byte, intr int) (text, cut bool) {
	for _, b := range tail {
		switch {
		case int(b) == intr:
			cut = true
		case strings.IndexByte(linkBlank, b) < 0:
			text = true
		}
	}
	return text, cut
}

// finish komutun son işidir (run). Ödeme bağlantısı terminalden okunduysa terminal susana kadar gelen girdi
// okunup atılır: yapıştırılan metnin kalanı ve sorulara yanıtla birlikte yazılmış satırlar, komut çıktıktan
// sonra kabuğa komut olarak kalmasın. Metnin kalanı yolda olabilir: art arda linkSilence tur hiçbir bayt
// gelmeyene kadar beklenir. Üst sınırı yoktur: girdi kesilmeden komut çıkmaz. Terminal bu sırada
// susturulmuştur (hush): sinyal tuşları açık olsaydı, atılan metindeki bir Ctrl-C komutu boşaltma bitmeden
// öldürürdü. Sonra terminal eski kipine döner ve, bir soru kesme tuşuyla kesildiyse, tuşun olağan etkisi
// üretilir (interrupt).
//
// Zamana dayanan bir denetimdir: metnin ortasında bu süreden uzun susan bir terminalde (takılan bir uzak
// bağlantı) komut çıktıktan sonra varan girdi kabuğa kalır.
func (a *app) finish() {
	if !a.drain {
		return
	}
	if err := a.hush(); err == nil {
		if cooked, err := a.queue.raw(); err == nil {
			told := false
			for round, quiet := 1, 0; quiet < linkSilence; round++ {
				n, _, _, err := a.queue.discard(linkQuiet, -1)
				if err != nil {
					break
				}
				if n == 0 {
					quiet++
					continue
				}
				quiet = 0
				if round > linkSettleRounds && !told {
					told = true
					fmt.Fprintln(a.err, "Terminalden girdi gelmeyi sürdürüyor; kesilene kadar bekleniyor.")
				}
			}
			// Kip aşağıda bütünüyle geri alınır; geri alınamazsa hata orada görülür.
			cooked()
		}
	}
	if err := a.unhush(); err != nil {
		fmt.Fprintln(a.err, "uyarı:", err)
	}
	if a.cut && a.interrupt != nil {
		a.interrupt()
	}
}

// cancelled terminalden okunan bir soru kesme tuşuyla (Ctrl-C) kesildiğinde komutun sonucudur. Tuş,
// susturulmuş terminalde sinyal üretmez: etkisi komut biterken, terminal boşaltıldıktan sonra üretilir
// (finish).
func (a *app) cancelled() (int, error) {
	a.cut = true
	// Soru satırında yankılanan tuşun (^C) ardından yeni satıra geçilir.
	fmt.Fprintln(a.err)
	fmt.Fprintln(a.out, "Vazgeçildi; hiçbir şey imzalanmadı.")
	return exitError, nil
}

// lock cüzdan dosyasının kilidini alır (wallet.Lock): bekleyen işlem kaydını ve geçmişi okuyup
// değiştiren komutlar kilidi tutarken çalışır. Kullanıcıdan yanıt beklenirken kilit tutulmaz.
func (a *app) lock(path string) (*wallet.FileLock, error) {
	return wallet.Lock(path, a.lockWait)
}

// leftovers yeni cüzdan dosyasının yolunda önceki bir cüzdandan kalmış kayıt dosyası varsa uyarır.
func (a *app) leftovers(path string) {
	for _, f := range []string{wallet.PendingPath(path), wallet.HistoryPath(path)} {
		if _, err := os.Lstat(f); err == nil {
			fmt.Fprintf(a.err, "uyarı: %s zaten var: bu yolda daha önce duran bir cüzdandan kalmış. Bu cüzdana aitse kullanılır; "+
				"başka bir cüzdana aitse send ve pending hata verir, o zaman dosyayı başka bir ada taşıyın.\n", printable(f))
		}
	}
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
	a.leftovers(*path)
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
		"Yanıtını göremediğiniz bir ödemeyi bu dosyadan yeniden göndermeden önce info ile bakiyeyi denetleyin.\n"+
		"Ödeme geçmişi de o dosyanın yanında kalır. Bu adresten daha önce ödeme yapıldıysa send, zincirdeki ödemeler bu dosyanın geçmişine\n"+
		"aktarılana kadar imzalamaz: qbtc-wallet pending -reconcile -wallet %s\n", *path, *path)
	a.leftovers(*path)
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
	asLink := fs.Bool("uri", false, "adresi ödeme bağlantısı olarak yaz: kuantbtc:<adres> (biçim deneyseldir)")
	amountText := fs.String("amount", "", "-uri ile: bağlantıya yazılacak tutar, KUANTBTC (örnek: 12.5)")
	qr := fs.Bool("qr", false, "QR koduna konacak yazımı yaz: adres büyük harfle (kod küçülür); QR görseli üretilmez")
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
	// Tutar yalnızca bağlantıya yazılır. Boş ya da sıfır verilen -amount (betikte boş kalmış bir değişken)
	// "verilmedi" sayılmaz: tutar taşıması istenen bağlantı sessizce tutarsız yazılmaz.
	var amount int64
	if given(fs, "amount") {
		if !*asLink {
			return exitUsage, errors.New("-amount yalnızca -uri ile kullanılır (address -uri -amount tutarlı bir ödeme bağlantısı yazar)")
		}
		var err error
		if amount, err = core.ParseAmount(*amountText); err != nil {
			return exitUsage, err
		}
		if amount == 0 {
			return exitUsage, errors.New("-amount sıfır olamaz (tutarsız bir bağlantı için -amount vermeyin)")
		}
	}
	var (
		network, note string
		addr          address.Address
	)
	if *verify {
		k, err := a.open(*path, *passFile)
		if err != nil {
			return exitError, err
		}
		defer k.Wipe()
		network, addr, note = k.Network(), k.Address(), "adres parolayla açılan ana sırdan türetildi"
	} else {
		h, err := a.header(*path)
		if err != nil {
			return exitError, err
		}
		network, addr, note = h.Network, h.Address, "adres dosyadan okundu, parolayla doğrulanmadı: doğrulamak için address -verify"
	}
	text, err := addressOutput(network, addr, *asLink, amount, *qr)
	if err != nil {
		return exitError, err
	}
	fmt.Fprintln(a.out, text)
	fmt.Fprintf(a.err, "(%s ağı; %s)\n", network, note)
	if *asLink {
		fmt.Fprintln(a.err, "(ödeme bağlantısı biçimi deneyseldir ve mainnet'ten önce değişebilir; bağlantı not ya da ödeme etiketi taşımaz: docs/CUZDAN.md)")
	}
	if *qr {
		fmt.Fprintln(a.err, "(QR yazımı: adres büyük harfle yazıldı, aynı adrestir. Cüzdan QR görseli üretmez; görseli çevrimdışı bir araçla üretin: "+
			"çevrimiçi bir üreteç adresi görür ve başka bir adresin kodunu verebilir)")
	}
	return exitOK, nil
}

// addressOutput address komutunun standart çıktıya yazdığı metindir: adres, ödeme bağlantısı (link) ya
// da bunların QR koduna konacak yazımı (qr). amount yalnızca bağlantıya yazılır; sıfırsa yazılmaz.
func addressOutput(network string, addr address.Address, link bool, amount int64, qr bool) (string, error) {
	switch {
	case link && qr:
		return payuri.FormatQR(network, addr, amount)
	case link:
		return payuri.Format(network, addr, amount)
	case qr:
		// Bech32m metni tümü büyük harfle de aynı adrestir; yazılmadan önce yine de çözülür.
		upper := strings.ToUpper(string(addr))
		id, err := address.Decode(network, upper)
		if err != nil {
			return "", fmt.Errorf("adresin büyük harfli yazımı çözülemedi; hiçbir şey yazılmadı: %w", err)
		}
		if back, err := address.Encode(network, id); err != nil || back != addr {
			return "", errors.New("adresin büyük harfli yazımı aynı adrese çözülmedi; hiçbir şey yazılmadı")
		}
		return upper, nil
	}
	return string(addr), nil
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
	fmt.Fprintf(a.out, "Onaylı bakiye: %s KUANTBTC\nOlgunlaşmamış kazım ödülü: %s KUANTBTC\n", core.FormatAmount(bal.Confirmed), core.FormatAmount(bal.Immature))
	fmt.Fprintf(a.out, "Havuzda bekleyen: giden %s KUANTBTC, gelen %s KUANTBTC\nHarcanabilir: %s KUANTBTC\n",
		core.FormatAmount(bal.PendingOutgoing), core.FormatAmount(bal.PendingIncoming), core.FormatAmount(*bal.Spendable))
	fmt.Fprintln(a.out, "Bu değerler düğümün bildirdiğidir; cüzdan bunları kendisi doğrulamaz.")
	// info yalnızca okur: kilit almaz, kayıt açmaz ve işlem yeniden göndermez.
	hist, err := wallet.LoadHistory(wallet.HistoryPath(*path), h, p)
	if err != nil {
		return exitError, err
	}
	rep, err := wallet.ResolvePending(c, wallet.PendingPath(*path), hist, h, p, false)
	if err != nil {
		return exitError, err
	}
	a.printCounter(hist, p)
	if rep == nil {
		if err := wallet.PoolBusy(bal); err != nil {
			fmt.Fprintf(a.out, "Açık işlem: %v.\n", err)
			return exitOK, nil
		}
		fmt.Fprintln(a.out, "Açık işlem yok.")
		pol, err := c.Policy(h.Address)
		if err != nil {
			return exitError, err
		}
		a.nonceNote(hist, pol.NextNonce, *path)
		if err := a.staleNote(c, hist, pol.NextNonce, *path); err != nil {
			return exitError, err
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
// sonra sonuç geçmişte durur ve istek kimliği verilmiş ödemeler için pending -id ile sorulur.
func settledCode(s wallet.PendingState) int {
	if s == wallet.PendingConfirmed {
		return exitConfirmed
	}
	return exitExpired
}

// outcomeText geçmişteki bir kaydın sonucunu yazar.
func outcomeText(r *wallet.Record) string {
	switch r.Outcome {
	case wallet.OutcomeConfirmed:
		return fmt.Sprintf("ONAYLANDI (%d yüksekliğindeki blokta)", r.Height)
	case wallet.OutcomeExpired:
		return "SÜRESİ DOLDU (ödeme yapılmadı)"
	case wallet.OutcomeConflicted:
		return fmt.Sprintf("ÇAKIŞTI (ödeme bu işlemle yapılmadı; nonce'unu %s işlemi harcadı)", r.ConflictWith)
	}
	return printable(r.Outcome)
}

// recordLine geçmişteki bir kaydı tek satırda yazar.
func recordLine(r *wallet.Record, p *core.Params) string {
	id := ""
	if r.RequestID != "" {
		id = ", istek kimliği " + r.RequestID
	}
	return fmt.Sprintf("%s (nonce %d, alıcı %s, tutar %s KUANTBTC%s): %s", r.TxID, r.Nonce, wallet.AddressText(p.Name, r.Receiver),
		core.FormatAmount(r.Amount), id, outcomeText(r))
}

// printCounter cüzdanın sayacını ve kapattığı son kaydı yazar.
func (a *app) printCounter(hist *wallet.History, p *core.Params) {
	fmt.Fprintf(a.out, "Cüzdanın sayacı: sıradaki nonce %d (geçmişte %d kayıt).\n", hist.NextNonce(), hist.Len())
	if last := hist.Last(); last != nil {
		fmt.Fprintf(a.out, "Son kapatılan işlem: %s\n", recordLine(&last.Record, p))
	}
}

// nonceNote cüzdanın sayacı düğümün bildirdiği sıradaki nonce'u (node) tutmuyorsa bunu ve yapılacak
// şeyi yazar. Havuzda bu adresten işlem beklemezken çağrılır.
func (a *app) nonceNote(hist *wallet.History, node uint64, path string) {
	switch cnt := hist.NextNonce(); {
	case node > cnt:
		fmt.Fprintf(a.out, "DİKKAT: düğümün bildirdiği sıradaki nonce %d, cüzdanın sayacı %d. Bu adresten, bu cüzdan dosyasının bilmediği %d işlem "+
			"onaylanmış (cüzdanın başka bir kopyası ödeme yapmış ya da bu dosyanın geçmişi yok). send bu durumda imzalamaz.\n"+
			"Farkı görmek ve onayınızla geçmişe yazmak için: qbtc-wallet pending -reconcile -wallet %s\n", node, cnt, node-cnt, path)
	case node < cnt:
		fmt.Fprintf(a.out, "DİKKAT: düğümün bildirdiği sıradaki nonce %d, cüzdanın sayacı %d. Düğüm zincirin gerisinde olabilir ya da cüzdanın "+
			"onaylandığını bildiği işlemler zincirden düşmüştür. send bu durumda imzalamaz.\n"+
			"Ayrıntı için: qbtc-wallet pending -reconcile -wallet %s\n", node, cnt, path)
	}
}

// staleNote sayaç düğümün sıradaki nonce'unu (node) tuttuğu hâlde sayacın altındaki kesinleşmemiş
// bir kaydın düğümün zincirinde olmadığını (wallet.CheckRecent) ve yapılacak şeyi yazar. Havuzda bu
// adresten işlem beklemezken çağrılır.
func (a *app) staleNote(c *wallet.Client, hist *wallet.History, node uint64, path string) error {
	if node != hist.NextNonce() {
		return nil
	}
	err := wallet.CheckRecent(c, hist)
	if !errors.Is(err, wallet.ErrHistoryStale) {
		return err
	}
	fmt.Fprintf(a.out, "DİKKAT: %s. send bu durumda imzalamaz.\n"+
		"Farkı görmek ve onayınızla geçmişe yazmak için: qbtc-wallet pending -reconcile -wallet %s\n", printable(err.Error()), path)
	return nil
}

// printResubmissions düğümün zincirinde görünmediği için yeniden gönderilen önceki işlemleri yazar.
func (a *app) printResubmissions(rs []wallet.Resubmission) {
	for _, r := range rs {
		if r.Err == nil {
			fmt.Fprintf(a.out, "Düğümün zincirinde görünmeyen önceki işlem (nonce %d, %s) yeniden gönderildi ve havuza alındı.\n", r.Nonce, r.TxID)
			continue
		}
		fmt.Fprintf(a.out, "Düğümün zincirinde görünmeyen önceki işlem (nonce %d, %s) yeniden gönderildi; yanıt: %s\n", r.Nonce, r.TxID,
			printable(r.Err.Error()))
	}
}

// openRecord cüzdanın bekleyen işlem kaydını düğüme sorar (açık işlemi yeniden gönderir). Kayıt
// yoksa kapatılmış kayıtları düğümün söylediğiyle karşılaştırır (wallet.WatchLast): çelişen varsa
// kayıt o işlemle yeniden açılır ve açılan kayıt çözülür. Kayıt yoksa ve açılmadıysa nil döner.
func (a *app) openRecord(c *wallet.Client, hist *wallet.History, pendingPath string, h wallet.Header, p *core.Params) (*wallet.PendingReport, error) {
	rep, err := wallet.ResolvePending(c, pendingPath, hist, h, p, true)
	if err != nil || rep != nil {
		return rep, err
	}
	reopened, err := wallet.WatchLast(c, hist, pendingPath, h, p)
	if err != nil || reopened == nil {
		return nil, err
	}
	// Açıldığı, kayıt çözülmeden önce söylenir: çözüm hata verirse de (ör. nonce'u harcanmış kayıt)
	// kullanıcı kaydın neden yerinde olduğunu bilir.
	which := "Kapatılmış son işlemin"
	if last := hist.Last(); last == nil || last.Record.TxID != reopened.Record.TxID {
		which = "Kapatılmış bir işlemin (son kapatılandan önceki)"
	}
	if reopened.Record.Outcome == wallet.OutcomeConfirmed {
		fmt.Fprintf(a.out, "%s kaydı yeniden açıldı: geçmişte onaylandı yazıyor, düğüm ise işlemi zincirinde göstermiyor "+
			"(zincirin son blokları değişmiş olabilir; işlem havuza dönmüş olabilir).\n", which)
	} else {
		fmt.Fprintf(a.out, "%s kaydı yeniden açıldı: geçmişte ödeme yapılmadı yazıyor, düğüm ise işlemi zincirinde gösteriyor "+
			"(işlem sonradan onaylanmış).\n", which)
	}
	fmt.Fprintf(a.out, "İşlem yeniden sonuçlanıp kaydı kapatılana kadar cüzdan yeni işlem imzalamaz (%s).\n", printable(pendingPath))
	return wallet.ResolvePending(c, pendingPath, hist, h, p, true)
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
	fmt.Fprintf(a.out, "Cüzdanın son işlemi: %s\n  Alıcı: %s\n  Tutar: %s KUANTBTC, ücret: %s KUANTBTC, nonce: %d\n  İmzalandı: %s, son geçerli yükseklik: %d\n",
		r.Pending.TxID, wallet.AddressText(p.Name, tx.Receiver), core.FormatAmount(tx.Amount), core.FormatAmount(tx.Fee), tx.Nonce,
		r.Pending.Created.UTC().Format("2006-01-02 15:04 MST"), tx.ExpiryHeight)
	if r.Pending.RequestID != "" {
		fmt.Fprintf(a.out, "  İstek kimliği: %s\n", r.Pending.RequestID)
	}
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
		a.printResubmissions(r.Earlier)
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
	closeRecord := fs.Bool("close", false, "sonuçlanan (onaylanmış ya da süresi dolmuş) işlemin kaydını kapat ve sonucunu geçmişe yaz")
	id := fs.String("id", "", "yalnızca bu istek kimliğiyle (send -id) gönderilen ödemenin sonucunu sor")
	reconcile := fs.Bool("reconcile", false, "cüzdanın geçmişini düğümün zinciriyle karşılaştır, farkı göster ve onayla geçmişe yaz")
	nf := addNodeFlags(fs)
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" {
		return exitUsage, errors.New("-wallet gerekli")
	}
	if given(fs, "id") {
		if err := wallet.CheckRequestID(*id); err != nil {
			return exitUsage, err
		}
	}
	if *reconcile && *closeRecord {
		return exitUsage, errors.New("-reconcile ile -close birlikte kullanılmaz")
	}
	h, err := a.header(*path)
	if err != nil {
		return exitError, err
	}
	c, p, err := a.connect(h, nf)
	if err != nil {
		return exitError, err
	}
	lock, err := a.lock(*path)
	if err != nil {
		return exitError, err
	}
	defer lock.Unlock()
	pendingPath := wallet.PendingPath(*path)
	hist, err := wallet.LoadHistory(wallet.HistoryPath(*path), h, p)
	if err != nil {
		return exitError, err
	}
	if *reconcile {
		return a.reconcile(c, hist, lock, *path, h, p, *id)
	}
	rep, err := a.openRecord(c, hist, pendingPath, h, p)
	if err != nil {
		return exitError, err
	}
	if *id != "" && (rep == nil || rep.Pending.RequestID != *id) {
		// Kayıt yok ya da başka bir isteğin: bu komut yalnızca sorulan kimliği yanıtlar, o kaydı kapatmaz.
		return a.requestResult(c, hist, h, p, *id, *path, rep)
	}
	if rep == nil {
		a.printCounter(hist, p)
		bal, err := c.Balance(h.Address)
		if err != nil {
			return exitError, err
		}
		if err := wallet.PoolBusy(bal); err != nil {
			fmt.Fprintf(a.out, "Açık işlem: %v.\n", err)
			return exitOpen, nil
		}
		fmt.Fprintln(a.out, "Açık işlem yok.")
		pol, err := c.Policy(h.Address)
		if err != nil {
			return exitError, err
		}
		a.nonceNote(hist, pol.NextNonce, *path)
		if err := a.staleNote(c, hist, pol.NextNonce, *path); err != nil {
			return exitError, err
		}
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
	// Kayıt yalnızca açıkça istenince kapatılır: kapanınca cüzdan yeniden imzalayabilir ve sonucu
	// görmeyen kullanıcı aynı ödemeyi yeniden isteyebilir. Gözetimsiz çalışan bir pending (zamanlanmış
	// görev) böylece kimsenin görmediği bir sonucun kilidini kaldıramaz; kayıt durdukça sonuç yeniden
	// sorulabilir. Kapatılan kaydın sonucu geçmişte durur.
	//
	// İstek kimliğiyle sorulduğunda "ödenmedi" (5) yalnızca bu işlemin değil isteğin sonucudur: aynı
	// kimlikle yeni bir deneme imzalanabilecekse söylenir (requestResult). Kayıt, işlemin süresi dolduğu
	// için yine kapatılır; komut isteğin sonucuyla biter.
	code, verdict := settledCode(rep.State), error(nil)
	if *id != "" && rep.State == wallet.PendingExpired {
		code, verdict = a.requestResult(c, hist, h, p, *id, *path, rep)
	}
	// Kayıt yalnızca açıkça istenince kapatılır (yukarıdaki gerekçe).
	if !*closeRecord {
		fmt.Fprintf(a.out, "Kayıt duruyor: sonuç yeniden sorulabilir, cüzdan ise yeni işlem imzalamaz.\n"+
			"Sonucu gördükten sonra kaydı kapatmak için: qbtc-wallet pending -close -wallet %s\n", *path)
		return code, verdict
	}
	// Kesinleşme sınırı kapatmadan önce düğümden gözlenir ve sonuçla aynı yazımda geçmişe işlenir:
	// kayıt kapandıktan sonra düğüme soru sorulmaz.
	settled := wallet.Observe(c, hist)
	// Sonucun tamamı kapatmadan önce yazılır ve yerine ulaştığı denetlenir; kapattıktan sonra
	// standart çıktıya ve standart hataya bir şey yazılmaz: okuyucusu kapanmış bir boruya yazan süreç,
	// kaydı sildiği halde çıkış kodunu veremeden sonlandırılırdı. Bu yüzden ileti "kapatıldı" demez:
	// kapatma başarısız olursa komut hata verir ve kayıt durur.
	if verdict != nil {
		// Hata isteğin sonucudur; kayıt, işlemin kendi sonucu belli olduğu için yine kapatılır ve komut o
		// hatayla biter. Kapatmanın kendisi başarısız olursa ayrıca "kayıt kapatılmadı" yazılır.
		a.report(verdict)
		fmt.Fprintln(a.out, "Kayıt kapatılıyor (işlemin süresi doldu; bildirilen hata isteğin sonucuyla ilgili). Ardından \"kayıt kapatılmadı\" "+
			"hatası yazılmazsa sonuç geçmişe yazılmıştır.")
	} else {
		fmt.Fprintln(a.out, "Kayıt kapatılıyor; bu komut hata vermeden biterse sonuç geçmişe yazılmıştır ve cüzdan yeni işlem imzalayabilir.")
	}
	if err := a.outErr(); err != nil {
		return exitError, fmt.Errorf("sonuç yazılamadı, kayıt kapatılmadı: %w", err)
	}
	if err := wallet.ClosePending(pendingPath, hist, h, p, rep, settled, a.now()); err != nil {
		return exitError, fmt.Errorf("kayıt kapatılmadı: %w", err)
	}
	return code, nil
}

// requestResult bir istek kimliğinin sonucunu yazar (pending -id): ödendiyse exitConfirmed, bütün
// denemeleri sonuçsuz kaldıysa exitExpired, bu kimlikle hiç işlem yoksa exitOK.
//
// open cüzdanın duran kaydıdır (yoksa nil): ya başka bir isteğin kaydı (bu komut onu kapatmaz) ya da
// bu kimliğin, süresi dolmuş işleminin kaydı (çağıran kapatır; işlem kimliğin sonuçsuz kalan son
// denemesi sayılır).
//
// "Ödenmedi" (exitExpired) betiğe "aynı kimlikle yeniden gönder" demektir; bu yüzden yalnızca
// cüzdanın durumu yeni bir denemeye engel değilse söylenir: cüzdanda başka bir işlemin kaydı
// durmuyor, o alıcıya o tutarda gözden geçirilmemiş kimliksiz bir ödeme yok (varsa istenen ödeme
// kimlik verilmeden ya da cüzdanın başka bir kopyasından yapılmış olabilir; send'in yineleme
// denetimiyle aynı kural, needsRepeat), geçmiş düğümün zincirini açıklıyor (wallet.InStep) ve
// geçmişte yeni denemeye yer var. Değilse komut nedenini söyleyip hatayla biter:
// betik "ödenmedi" diye kaydetmez, insan bakar. İsteğin kendi denetimleri (bakiye, ücret, süre)
// burada yapılmaz: send yapar. Kimliğin duran kaydı için verilen "ödenmedi", o kayıt kapatıldıktan
// sonrası içindir (kayıt durdukça send imzalamaz).
func (a *app) requestResult(c *wallet.Client, hist *wallet.History, h wallet.Header, p *core.Params, id, path string, open *wallet.PendingReport) (int, error) {
	own := open != nil && open.Pending.RequestID == id
	if open != nil && !own {
		fmt.Fprintf(a.out, "Cüzdanın kapatılmamış kaydı başka bir işleme ait (%s): bu komut yalnızca sorulan kimliği yanıtlar, o kaydı kapatmaz.\n",
			open.Pending.TxID)
	}
	rr, err := wallet.ResolveRequest(c, hist, id)
	if err != nil {
		return exitError, err
	}
	switch rr.State {
	case wallet.RequestNone:
		if own {
			break
		}
		fmt.Fprintf(a.out, "İstek kimliği %s: bu cüzdan dosyası bu kimlikle işlem imzalamadı (açık ya da kapatılmış kayıt yok).\n", id)
		return exitOK, nil
	case wallet.RequestPaid:
		fmt.Fprintf(a.out, "İstek kimliği %s: ÖDENDİ. İşlem %s, %d yüksekliğindeki blokta, %d onay.\n  Alıcı: %s\n  Tutar: %s KUANTBTC\n", id, rr.Paid.TxID,
			rr.Height, rr.Confirmations, wallet.AddressText(p.Name, rr.Paid.Receiver), core.FormatAmount(rr.Paid.Amount))
		if rr.Paid.Outcome != wallet.OutcomeConfirmed {
			fmt.Fprintf(a.out, "Not: geçmişte bu işlem için ödeme yapılmadı yazıyor (işlem sonradan onaylanmış). Geçmişi düzeltmek için: "+
				"qbtc-wallet pending -reconcile -wallet %s\n", path)
		}
		return exitConfirmed, nil
	case wallet.RequestPaidElsewhere:
		return exitError, fmt.Errorf("istek kimliği %s ile imzalanan işlem onaylanmadı, ama nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem "+
			"(%s) harcadı. Bu ödeme büyük olasılıkla o işlemle yapıldı (kimlik verilmeden ya da cüzdanın başka bir kopyasından); cüzdan bu istek için "+
			"\"yapıldı\" da \"yapılmadı\" da diyemiyor. Alıcıyla doğrulayın", id, rr.Paid.TxID)
	}
	// Kimliğin bütün denemeleri sonuçsuz. Yeni deneme şimdi imzalanabilir mi?
	attempts, receiver, amount := len(rr.Attempts), "", int64(0)
	if own {
		attempts, receiver, amount = attempts+1, open.Pending.Tx.Receiver, open.Pending.Tx.Amount
	} else {
		receiver, amount = rr.Attempts[attempts-1].Receiver, rr.Attempts[attempts-1].Amount
	}
	const unsure = "istek kimliği %s ile imzalanan %d deneme sonuçsuz kaldı, ama cüzdan bu istek için \"ödenmedi\" diyemiyor: "
	if open != nil && !own {
		return exitError, fmt.Errorf(unsure+"cüzdanda başka bir işlemin (%s) kaydı duruyor ve o kapatılmadan yeni deneme imzalanmaz. "+
			"O kayıt kapatıldıktan sonra yeniden sorun", id, attempts, open.Pending.TxID)
	}
	dup, err := wallet.FindDuplicate(c, hist, receiver, amount)
	if err != nil {
		return exitError, err
	}
	if dup != nil && (dup.Record.RequestID == id || needsRepeat(dup, id, false)) {
		// Engel gözden geçirilmemiş kimliksiz ödemelerse onların en yenisi yazılır (yapılmış son ödeme
		// kimlikli, ayrı bir ödeme olabilir) ve engeli kaldıran komut söylenir. İleti tek satırdır
		// (report satır sonlarını atar).
		shown, review := &dup.Record, ""
		if dup.Record.RequestID != id && len(dup.Unreviewed) > 0 {
			shown = &dup.Unreviewed[0]
			review = fmt.Sprintf(". O alıcıya o tutarda istek kimliği verilmeden yapılmış, gözden geçirilmemiş %d ödeme var; görmek ve gözden "+
				"geçirildi diye işaretlemek için: qbtc-wallet review -wallet %s -to %s -amount %s", len(dup.Unreviewed), path,
				wallet.AddressText(p.Name, receiver), core.FormatAmount(amount))
		}
		return exitError, fmt.Errorf(unsure+"aynı alıcıya aynı tutarda bir ödeme yapılmış görünüyor (%s). İstenen ödeme o işlemle yapılmış "+
			"olabilir (kimlik verilmeden ya da cüzdanın başka bir kopyasından). Alıcıyla doğrulayın%s", id, attempts, recordLine(shown, p), review)
	}
	if err := wallet.InStep(c, hist, h.Address); errors.Is(err, wallet.ErrPoolBusy) {
		fmt.Fprintf(a.out, "İstek kimliği %s: denemeleri sonuçsuz kaldı, ama düğümün havuzunda bu adresten bir işlem bekliyor.\nAçık işlem: %v.\n", id, err)
		return exitOpen, nil
	} else if err != nil {
		return exitError, fmt.Errorf(unsure+"%w", id, attempts, err)
	}
	// Geçmişte yeni denemeye yer olmalı (send dolu geçmişle imzalamaz); kimliğin duran kaydı
	// kapatılırken bir kayıt daha yazılır.
	closing := 0
	if own {
		closing = 1
	}
	if err := hist.CheckRoom(closing); err != nil {
		return exitError, fmt.Errorf(unsure+"%w", id, attempts, err)
	}
	if own {
		fmt.Fprintf(a.out, "İstek kimliği %s: ÖDENMEDİ. %d deneme sonuçsuz kaldı; sonuncusu yukarıdaki işlem.\n", id, attempts)
		return exitExpired, nil
	}
	last := rr.Attempts[attempts-1]
	fmt.Fprintf(a.out, "İstek kimliği %s: ÖDENMEDİ. %d deneme sonuçsuz kaldı; sonuncusu:\n  %s\n", id, attempts, recordLine(&last, p))
	return exitExpired, nil
}

// needsRepeat aynı alıcıya aynı tutarda daha önce yapılmış ödemeler (dup) varken, id istek kimliğiyle
// (boş olabilir) istenen ödemenin ancak açık istekle imzalanacağını söyler.
//
// Kimliksiz istek: yapılmış her aynı ödeme yinelemedir. Kimlikli istek: istek kimliği taşıyan iki
// ödeme ayrı ödemelerdir; kimliksiz bir ödeme ise bu isteğin kendisi olabilir. Bu yüzden o alıcıya o
// tutarda gözden geçirilmemiş kimliksiz bir ödeme varken (dup.Unreviewed; yalnızca en yenisi değil,
// hepsi: araya kimlikli başka bir ödeme girmiş olsa da) kimlikli istek sorulur. Kullanıcı o ödemeleri
// gözden geçirildi diye işaretleyince (review) sorulmaz. Yapılmış son ödeme kimliksizse ve geçmişte
// "yapılmadı" yazıyorsa (dup.Late: sonradan onaylanmış) işaret onu kapsamaz ve yine sorulur.
// elsewhere: kimliğin kendi denemesinin nonce'unu aynı ödeme harcamış; işaret bunu da açmaz.
func needsRepeat(dup *wallet.Duplicate, id string, elsewhere bool) bool {
	return dup != nil && (id == "" || elsewhere || len(dup.Unreviewed) > 0 || (dup.Late && dup.Record.RequestID == ""))
}

// reconcile pending -reconcile komutunu yürütür: cüzdanın geçmişi ile düğümün zinciri arasındaki
// farkı okur, gösterir ve kullanıcı onaylarsa geçmişe yazar. Onayı sormadan önce kilidi bırakır;
// yazmadan önce kilidi yeniden alır ve kayıtların bu arada değişmediğini denetler. Cüzdan düğümle
// aynı yerdeyse (ya da uzlaştırmadan sonra oraya geldiyse) exitOK, değilse exitError döner.
func (a *app) reconcile(c *wallet.Client, hist *wallet.History, lock *wallet.FileLock, path string, h wallet.Header, p *core.Params, id string) (int, error) {
	pendingPath := wallet.PendingPath(path)
	fmt.Fprintln(a.err, "Bu adresin zincirdeki işlemleri düğümden okunuyor (çok işlem varsa uzun sürebilir)...")
	plan, err := wallet.Reconcile(c, hist, pendingPath, h, p, id, a.now())
	if err != nil {
		return exitError, err
	}
	// Onaylanacak plan, onay sorusunun yazıldığı yere yazılır (send'in özeti gibi): standart çıktısı
	// bir dosyaya yönlendirilmiş komutta kullanıcı neyi onayladığını görmeden "evet" yazmasın.
	list := a.out
	if !plan.Empty() {
		list = a.err
	}
	printPlan(list, plan, p)
	if plan.Empty() {
		// Onay gerektiren bir şey yok. Düğümden gözlenen kesinleşme sınırı sorulmadan yazılır: yalnızca
		// hangi kayıtların artık yeniden sorulmayacağını söyler.
		if plan.Settled != hist.Settled() {
			if err := wallet.ApplyReconcile(hist, pendingPath, h, p, plan, a.now()); err != nil {
				return exitError, fmt.Errorf("kesinleşme sınırı geçmişe yazılamadı: %w", err)
			}
		}
		if plan.Agrees() {
			fmt.Fprintln(a.out, "Cüzdanın geçmişi düğümün zinciriyle uyumlu; değiştirilecek bir şey yok.")
			return exitOK, nil
		}
		return exitError, disagreement(plan)
	}
	snapshot := hist.Snapshot()
	lock.Unlock()
	if !a.confirm("Bu değişiklikleri cüzdanın geçmişine yazmak için evet yazın: ") {
		fmt.Fprintln(a.out, "Vazgeçildi; hiçbir şey değişmedi.")
		return exitError, nil
	}
	again, err := a.lock(path)
	if err != nil {
		return exitError, fmt.Errorf("hiçbir şey yazılmadı: %w", err)
	}
	defer again.Unlock()
	cur, err := wallet.LoadHistory(wallet.HistoryPath(path), h, p)
	if err != nil {
		return exitError, err
	}
	pend, err := wallet.LoadPending(pendingPath, h, p)
	if err != nil {
		return exitError, err
	}
	open := ""
	if pend != nil {
		open = pend.TxID
	}
	if !bytes.Equal(cur.Snapshot(), snapshot) || open != plan.PendingTxID() {
		return exitError, errors.New("cüzdanın kayıtları onay beklenirken değişti (başka bir qbtc-wallet komutu çalışmış); hiçbir şey yazılmadı, komutu yeniden verin")
	}
	if err := wallet.ApplyReconcile(cur, pendingPath, h, p, plan, a.now()); err != nil {
		return exitError, fmt.Errorf("uzlaştırma tamamlanmadı, komutu yeniden verin: %w", err)
	}
	fmt.Fprintf(a.out, "Geçmiş güncellendi. Cüzdanın sayacı: sıradaki nonce %d.\n", cur.NextNonce())
	if !plan.Agrees() {
		return exitError, disagreement(plan)
	}
	return exitOK, nil
}

// disagreement uzlaştırmadan sonra cüzdanın düğümle neden hâlâ aynı yerde olmadığını söyler.
func disagreement(plan *wallet.ReconcilePlan) error {
	switch {
	case plan.Remaining > 0 && plan.Stopped != nil:
		return fmt.Errorf("düğümden okunamayan %d işlem daha var (%v); komutu yeniden verin", plan.Remaining, plan.Stopped)
	case plan.Remaining > 0:
		return fmt.Errorf("düğümden okunmayan %d işlem daha var (bir çalıştırmada sınırlı sayıda işlem okunur); komutu yeniden verin", plan.Remaining)
	case len(plan.Behind) > 0:
		return fmt.Errorf("düğümün zincirinin sonundan ötede, hâlâ zincire girebilecek %d kayıt var: düğüm zincirin gerisinde olabilir. Sayaç geri "+
			"alınmadı ve cüzdan imzalamaz. Düğümün zinciri yakalamasını bekleyin, başka bir düğüm kullanın (-node) ya da o işlemlerin süresi "+
			"dolduktan sonra yeniden deneyin", len(plan.Behind))
	case plan.Gap:
		return errors.New("düğüm cüzdanın sayacının gerisinde, ama geçmiş aradaki nonce'ların hepsini açıklamıyor (geçmiş dosyası elle " +
			"değiştirilmiş olabilir); sayaç geri alınmadı ve cüzdan imzalamaz (docs/CUZDAN.md, geçmiş dosyası)")
	}
	return fmt.Errorf("cüzdanın sayacı (%d) düğümün bildirdiği sıradaki nonce'u (%d) tutmuyor", plan.NewCounter, plan.NodeNonce)
}

// printPlan uzlaştırma planını out'a yazar: kullanıcı neyi onayladığını satır satır görür.
func printPlan(out io.Writer, plan *wallet.ReconcilePlan, p *core.Params) {
	fmt.Fprintf(out, "Uzlaştırma: düğümün ucu %d, düğümün bildirdiği sıradaki nonce %d, cüzdanın sayacı %d.\n", plan.TipHeight, plan.NodeNonce, plan.Counter)
	if len(plan.Imports) > 0 {
		fmt.Fprintf(out, "Geçmişe aktarılacak işlemler: %d. Bu adresten zincire girmiş, bu cüzdan dosyasının bilmediği işlemler; "+
			"imzaları doğrulandı (cüzdanın anahtarıyla imzalanmışlar), zincirde oldukları düğümün sözüdür.\n", len(plan.Imports))
		for i := range plan.Imports {
			r := &plan.Imports[i]
			fmt.Fprintf(out, "  nonce %d: %s\n    alıcı %s, tutar %s KUANTBTC, ücret %s KUANTBTC, %d yüksekliğindeki blokta\n", r.Nonce, r.TxID,
				wallet.AddressText(p.Name, r.Receiver), core.FormatAmount(r.Amount), core.FormatAmount(r.Fee), r.Height)
		}
	}
	if len(plan.Changes) > 0 {
		fmt.Fprintf(out, "Sonucu değişecek kayıtlar: %d.\n", len(plan.Changes))
		for i := range plan.Changes {
			ch := &plan.Changes[i]
			fmt.Fprintf(out, "  %s\n    yeni sonuç: %s\n", recordLine(&ch.Old, p), outcomeText(&ch.New))
		}
	}
	if plan.Close != nil {
		tx := &plan.Close.Tx
		fmt.Fprintf(out, "Kapatılacak açık kayıt: %s (nonce %d, alıcı %s, tutar %s KUANTBTC).\n  Sonuç: ÇAKIŞTI. Bu işlem onaylanmadı ve artık "+
			"onaylanamaz; nonce'unu %s işlemi harcadı.\n", plan.Close.TxID, tx.Nonce, wallet.AddressText(p.Name, tx.Receiver),
			core.FormatAmount(tx.Amount), plan.CloseWith)
	}
	if len(plan.Waiting) > 0 {
		fmt.Fprintf(out, "Bekletilen kayıtlar: %d. Geçmişte onaylandı yazıyor, zincirde yerlerinde başka bir işlem var; süreleri dolmadığı için "+
			"zincire dönebilirler. Değiştirilmediler: süreleri dolunca uzlaştırmayı yeniden çalıştırın.\n", len(plan.Waiting))
		for i := range plan.Waiting {
			w := &plan.Waiting[i]
			fmt.Fprintf(out, "  %s\n    zincirde yerinde: %s; %d yüksekliğine kadar geçerli\n", recordLine(&w.Record, p), w.By, w.Record.ExpiryHeight)
		}
	}
	if len(plan.Behind) > 0 {
		fmt.Fprintf(out, "Düğümün zincirinin sonundan ötede duran, hâlâ zincire girebilecek kayıtlar: %d. Değiştirilmediler.\n", len(plan.Behind))
		for i := range plan.Behind {
			r := &plan.Behind[i]
			fmt.Fprintf(out, "  %s\n    %d yüksekliğine kadar geçerli\n", recordLine(r, p), r.ExpiryHeight)
		}
	}
	if plan.NewCounter != plan.Counter {
		fmt.Fprintf(out, "Cüzdanın sayacı: %d yerine %d olacak.\n", plan.Counter, plan.NewCounter)
	}
}

// cmdReview bir alıcıya bir tutarda istek kimliği verilmeden yapılmış ödemeleri gösterir ve kullanıcı
// "incelendi" yazarsa gözden geçirildi diye işaretler (wallet.History.Review).
//
// Neden: kimliksiz bir ödeme, o alıcıya o tutardaki kimlikli isteklerden (send -id) birinin elle ya
// da cüzdanın başka bir kopyasından yapılmış ödemesi olabilir ve cüzdan hangisi olduğunu bilemez; o
// yüzden öyle bir ödeme varken o alıcıya o tutardaki kimlikli istekler 7 ile durur (needsRepeat).
// İşaret, soruyu kullanıcının yanıtladığını söyler: gösterilen ödemelerden hiçbiri, betiğin göndereceği
// ya da yeniden göndereceği bir isteğin ödemesi değildir. Yanlış konan işaret o isteği iki kez ödetir;
// bu yüzden komutun -yes seçeneği yoktur, yanıt yalnızca terminalden okunur (standart girdisi terminal
// olmayan komut listeyi yazar ve işaretlemez) ve işaretin kapsayacağı ödemelerin hepsi gösterilir.
// Terminal şartı bir engeldir, kanıt değil: sahte terminal açan bir araçla bilerek aşılabilir.
//
// Düğüme bağlanmaz: yalnızca geçmişte "onaylandı" yazan ödemelere bakar. Onayı sormadan önce kilidi
// bırakır; yazmadan önce yeniden alır ve geçmişin gösterildiği gibi durduğunu denetler. Bekleyen
// işlem kaydı işaretlemeye engel değildir: işaret, kaydı duran işlemi yalnızca geçmişte "onaylandı"
// yazıyorsa (yeniden açılmış kayıt; listelenir) kapsar. Gözden geçirilecek ödeme yoksa ya da işaret
// yazıldıysa exitOK; vazgeçildiyse, terminal yoksa ya da işaret yazılamadıysa exitError döner.
func (a *app) cmdReview(args []string) (int, error) {
	fs := a.flags("review")
	path := fs.String("wallet", "", "cüzdan dosyası")
	to := fs.String("to", "", "ödemelerin alıcısı (cüzdanın ağının adresi: testnet tkuant1..., regtest rkuant1...)")
	amountText := fs.String("amount", "", "ödemelerin tutarı, KUANTBTC (örnek: 12.5)")
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	if *path == "" || *to == "" || *amountText == "" {
		return exitUsage, errors.New("-wallet, -to ve -amount gerekli")
	}
	amount, err := core.ParseAmount(*amountText)
	if err != nil {
		return exitUsage, err
	}
	if amount == 0 {
		return exitUsage, errors.New("-amount sıfır olamaz")
	}
	h, err := a.header(*path)
	if err != nil {
		return exitError, err
	}
	account, err := address.Decode(h.Network, *to)
	if err != nil {
		return exitError, fmt.Errorf("alıcı adresi geçerli değil: %w", err)
	}
	p, err := wallet.ParamsFor(h.Network)
	if err != nil {
		return exitError, err
	}
	lock, err := a.lock(*path)
	if err != nil {
		return exitError, err
	}
	defer lock.Unlock()
	historyPath := wallet.HistoryPath(*path)
	hist, err := wallet.LoadHistory(historyPath, h, p)
	if err != nil {
		return exitError, err
	}
	pend, err := wallet.LoadPending(wallet.PendingPath(*path), h, p)
	if err != nil {
		return exitError, err
	}
	fresh, reviewed := hist.Unidentified(account, amount)
	// Onaylanacak liste, onay sorusunun yazıldığı yere yazılır (uzlaştırmanın planı gibi): standart
	// çıktısı bir dosyaya yönlendirilmiş komutta kullanıcı neyi onayladığını görmeden yanıt yazmasın.
	list := a.out
	if len(fresh) > 0 {
		list = a.err
	}
	who := fmt.Sprintf("%s adresine %s KUANTBTC tutarında", wallet.AddressText(p.Name, account), core.FormatAmount(amount))
	if len(fresh) > 0 {
		fmt.Fprintf(list, "%s, istek kimliği verilmeden yapılmış ve gözden geçirilmemiş ödemeler: %d.\n", who, len(fresh))
		printPayments(list, fresh, p)
	} else {
		fmt.Fprintf(list, "%s, istek kimliği verilmeden yapılmış ve gözden geçirilmemiş ödeme yok.\n", who)
	}
	if len(reviewed) > 0 {
		fmt.Fprintf(list, "Daha önce gözden geçirildi diye işaretlenmiş ödemeler: %d.\n", len(reviewed))
		printPayments(list, reviewed, p)
	}
	if pend != nil && pend.RequestID == "" && pend.Tx.Receiver == account && pend.Tx.Amount == amount {
		// Kaydı duran işlem geçmişte "onaylandı" yazıyorsa (zincirden düşüp kaydı yeniden açılmış ya da
		// kapatılması yarıda kalmış) yukarıda listelenmiştir ve işaret onu kapsar: başka bir blokta
		// yeniden onaylanırsa aynı ödemedir. Yazmıyorsa (hiç kapatılmamış ya da "yapılmadı" diye
		// kapatılıp yeniden açılmış) işaret onu kapsamaz.
		open := func(r wallet.Record) bool { return r.TxID == pend.TxID }
		if slices.ContainsFunc(fresh, open) || slices.ContainsFunc(reviewed, open) {
			fmt.Fprintf(list, "Not: yukarıdaki ödemelerden %s işleminin kaydı kapatılmamış (zincirden düşüp yeniden açılmış olabilir). Geçmişte onaylandı "+
				"yazdığı için işaret onu da kapsar: yeniden onaylanırsa gözden geçirilmiş kalır.\n", pend.TxID)
		} else {
			fmt.Fprintf(list, "Not: cüzdanın kapatılmamış kaydındaki işlem (%s) de bu alıcıya bu tutarda ve istek kimliği taşımıyor. İşaret onu kapsamaz: "+
				"kaydı kapatılıp ödeme geçmişe yazılınca yeniden gözden geçirilir.\n", pend.TxID)
		}
	}
	if len(fresh) == 0 {
		return exitOK, nil
	}
	// İşaretten sonra yeniden gönderilebilecek istekler: denemeleri sonuçsuz kalmış kimlikler. pending -id
	// onlar için "ödenmedi" derse betik aynı kimlikle yeniden gönderir; yukarıdaki ödemelerden biri o
	// isteğin elle yapılmış ödemesiyse ikinci ödeme o olur.
	if ids := hist.UnpaidRequests(account, amount); len(ids) > 0 {
		fmt.Fprintf(list, "Bu alıcıya bu tutarda, bu cüzdan dosyasında denemeleri sonuçsuz kalmış istek kimlikleri: %d. İşaretten sonra pending -id "+
			"bunlar için \"ödenmedi\" (5) diyebilir ve betik aynı kimlikle yeniden gönderir.\n", len(ids))
		for _, id := range ids {
			fmt.Fprintf(list, "  %s\n", id)
		}
	}
	// Kaydı duran kimlikli işlem de sonuçsuz kalabilir. Yukarıdaki liste kapatılmış kayıtlardandır: o
	// kimlik orada ancak önceki bir denemesi sonuçsuz kapatılmışsa yazar.
	if pend != nil && pend.RequestID != "" && pend.Tx.Receiver == account && pend.Tx.Amount == amount {
		fmt.Fprintf(list, "Cüzdanın kapatılmamış kaydındaki işlem de bu alıcıya bu tutarda, %s istek kimliğiyle gönderildi: sonuçsuz kalırsa işaretten "+
			"sonra aynı kimlikle yeniden gönderilebilir.\n", pend.RequestID)
	}
	fmt.Fprint(list, "İşaretlenirse bu alıcıya bu tutardaki istek kimlikli istekler (send -id) yukarıdaki ödemeler yüzünden durdurulmaz ve sorulmadan "+
		"imzalanır.\nYukarıdaki ödemelerden biri, betiğinizin göndereceği ya da yeniden göndereceği bir isteğin ödemesiyse önce o isteği betiğin kendi "+
		"kaydında kapatın: yoksa o istek ikinci kez ödenir.\n")
	if slices.ContainsFunc(fresh, func(r wallet.Record) bool { return r.Signed == "" }) {
		fmt.Fprintln(list, "Uzlaştırmayla öğrenilen ödemeler, cüzdanın başka bir dosyasının istek kimliğiyle yaptığı ödemeler olabilir: istek kimliği zincirde yazmaz.")
	}
	// İşaret insanın beyanıdır: yanıt yalnızca terminalden okunur (parola gibi), borudan ya da dosyadan
	// değil. Liste yukarıda yazılmıştır; terminal yoksa hiçbir şey değişmez.
	if a.tty < 0 {
		return exitError, errors.New("yanıt yalnızca terminalden okunur ve standart girdi bir terminal değil: gözden geçirme insanın adımıdır, bir betikten " +
			"yanıtlanamaz. Hiçbir şey değişmedi; komutu bir terminalde, standart girdisini yönlendirmeden çalıştırın")
	}
	snapshot := hist.Snapshot()
	lock.Unlock()
	if !a.confirmWord("Bu ödemeleri gözden geçirildi diye işaretlemek için incelendi yazın: ", "incelendi") {
		fmt.Fprintln(a.out, "Vazgeçildi; hiçbir şey değişmedi.")
		return exitError, nil
	}
	again, err := a.lock(*path)
	if err != nil {
		return exitError, fmt.Errorf("hiçbir şey yazılmadı: %w", err)
	}
	defer again.Unlock()
	cur, err := wallet.LoadHistory(historyPath, h, p)
	if err != nil {
		return exitError, err
	}
	if !bytes.Equal(cur.Snapshot(), snapshot) {
		return exitError, errors.New("cüzdanın geçmişi onay beklenirken değişti (başka bir qbtc-wallet komutu çalışmış); hiçbir şey yazılmadı, komutu yeniden verin")
	}
	if err := cur.Review(account, amount, a.now()); err != nil {
		// Dosya yerine konup dizini diske indirilemediyse işaret yazılmış olabilir (replaceFile):
		// yinelenen komut o durumda gözden geçirilecek ödeme kalmadığını söyler.
		return exitError, fmt.Errorf("işaret yazılamadı ya da yazıldığı doğrulanamadı; komutu yeniden verin: %w", err)
	}
	fmt.Fprintf(a.out, "İşaretlendi: %d ödeme gözden geçirildi sayılır. Bu alıcıya bu tutarda sonradan yapılan ya da öğrenilen kimliksiz ödeme yeniden "+
		"gözden geçirilir.\n", len(fresh))
	return exitOK, nil
}

func (a *app) cmdSend(args []string) (int, error) {
	fs := a.flags("send")
	path := fs.String("wallet", "", "cüzdan dosyası")
	nf := addNodeFlags(fs)
	passFile := fs.String("password-file", "", "parolanın okunacağı dosya (betikler için)")
	to := fs.String("to", "", "alıcı adresi (cüzdanın ağının adresi: testnet tkuant1..., regtest rkuant1...)")
	amountText := fs.String("amount", "", "tutar, KUANTBTC (örnek: 12.5)")
	uri := fs.String("uri", "", "ödeme bağlantısı, kuantbtc:<adres>[?amount=<tutar>] (biçim deneyseldir): alıcı ve tutar bağlantıdan okunur; - verilirse "+
		"bağlantı standart girdiden okunur (tek satır). Birlikte verilen -to ve -amount bağlantıdakilerle aynı olmalıdır; -yes ile ikisi de gerekir ve "+
		"bağlantı yalnızca standart girdiden okunur; -repeat-of bağlantıyla yalnızca -yes ile verilir")
	feeText := fs.String("fee", "", "işlem ücreti, KUANTBTC (verilmezse en az ücret)")
	lifetime := fs.Int64("lifetime", 0, "işlemin geçerli kalacağı blok sayısı (verilmezse ağın varsayılanı, yaklaşık 1 gün)")
	yes := fs.Bool("yes", false, "özeti sormadan onayla (betikler için)")
	id := fs.String("id", "", "isteğin kimliği (betikler için): aynı kimlikle ikinci bir ödeme imzalanmaz, ödenmişse komut 4 ile biter")
	repeatOf := fs.String("repeat-of", "", "aynı alıcıya aynı tutarda daha önce yapılmış ödemeyi bilerek yinele: o ödemenin işlem kimliği")
	if err := parse(fs, args); err != nil {
		return exitUsage, err
	}
	byLink := given(fs, "uri")
	if byLink {
		if err := a.checkLinkFlags(fs, *path, *uri, *to, *amountText, *yes); err != nil {
			return exitUsage, err
		}
	} else if *path == "" || *to == "" || *amountText == "" {
		return exitUsage, errors.New("-wallet, -to ve -amount gerekli (-to ve -amount yerine -uri ile bir ödeme bağlantısı verilebilir)")
	}
	// Boş verilen -id ya da -repeat-of (betikte boş kalmış bir değişken) "verilmedi" sayılmaz: kimliksiz
	// imzalanan ödeme istek kimliğinin korumasını sessizce yitirirdi.
	if given(fs, "id") {
		if err := wallet.CheckRequestID(*id); err != nil {
			return exitUsage, err
		}
	}
	if given(fs, "repeat-of") && !core.IsHashHex(*repeatOf) {
		return exitUsage, errors.New("-repeat-of bir işlem kimliği olmalı (64 küçük harf hex)")
	}
	req := wallet.SendRequest{Fee: wallet.FeeAuto, Lifetime: *lifetime, ID: *id}
	var err error
	// Bağlantıyla gönderimde -amount verilmeyebilir (tutar bağlantıdadır); verildiyse burada çözülür.
	if *amountText != "" {
		if req.Amount, err = core.ParseAmount(*amountText); err != nil {
			return exitUsage, err
		}
	}
	if *feeText != "" {
		if req.Fee, err = core.ParseAmount(*feeText); err != nil {
			return exitUsage, err
		}
	}
	if *lifetime < 0 {
		return exitUsage, errors.New("-lifetime negatif olamaz")
	}
	// Standart girdideki bağlantı seçenekler denetlendikten sonra, cüzdan dosyasına, düğüme ve kilide
	// dokunulmadan önce okunur.
	linkText := *uri
	if byLink && *uri == "-" {
		if linkText, err = a.readLink(); errors.Is(err, errLinkCut) {
			return a.cancelled()
		} else if err != nil {
			return exitUsage, err
		}
	}

	h, err := a.header(*path)
	if err != nil {
		return exitError, err
	}
	// Alıcı adresi bir kez, cüzdanın ağıyla çözülür: yazım denetimi ve ağ öneki burada, düğüme
	// sorulmadan denetlenir. Bundan sonra alıcı hesap kimliğidir (işleme yazılan ve imzalanan ad);
	// receiver verilen adresin kanonik yazımıdır ve imzadan önce işlemdeki kimlikle karşılaştırılır
	// (checkReceiver). Ödeme bağlantısında alıcı ve tutar bağlantıdan gelir (resolveLink).
	var (
		receiver address.Address
		link     *linkSource
	)
	if byLink {
		var code int
		if receiver, link, code, err = resolveLink(h.Network, linkText, *to, *amountText != "", &req); err != nil {
			return code, err
		}
	} else {
		if req.Receiver, err = address.Decode(h.Network, *to); err != nil {
			return exitError, fmt.Errorf("alıcı adresi geçerli değil: %w", err)
		}
		if receiver, err = address.Encode(h.Network, req.Receiver); err != nil {
			return exitError, fmt.Errorf("alıcı adresi geçerli değil: %w", err)
		}
	}
	c, p, err := a.connect(h, nf)
	if err != nil {
		return exitError, err
	}
	pendingPath := wallet.PendingPath(*path)
	// Kayıtlar kilit altında okunur. Kilit özet gösterilince bırakılır (kullanıcının yanıtı beklenirken
	// tutulmaz) ve imzadan önce yeniden alınır; kayıtlar arada değiştiyse hiçbir şey imzalanmaz.
	lock, err := a.lock(*path)
	if err != nil {
		return exitError, err
	}
	defer lock.Unlock()
	hist, err := wallet.LoadHistory(wallet.HistoryPath(*path), h, p)
	if err != nil {
		return exitError, err
	}
	// İstek kimliği: aynı kimlik aynı ödemedir. Kimlik başka bir alıcı ya da tutarla kullanıldıysa
	// istek reddedilir (7): kimliği taşıyan işlem kapatılmış da olsa, cüzdanın duran kaydındaki işlem
	// de olsa (aşağıda). Kayıt dururken de 3 değil 7 döner: 3'ü "kayıt bu isteğin" diye okuyan betik
	// başka tutardaki ödemeyi kendi isteğinin ödemesi sayardı.
	const reused = "Yeni işlem imzalanmadı: istek kimliği %s daha önce başka bir ödeme için kullanıldı%s\n" +
		"Aynı kimlik aynı ödeme demektir; başka bir ödeme için başka bir kimlik verin.\n"
	if *id != "" {
		if r := hist.RequestMismatch(*id, req.Receiver, req.Amount); r != nil {
			fmt.Fprintf(a.out, reused, *id, ":\n  "+recordLine(r, p))
			return exitConflict, nil
		}
	}
	// Önce önceki işlemin kaydı: kayıt durdukça (işlem açık da olsa, sonucu belli olmuş da olsa) bu
	// komut yeni işlem imzalamaz ve kaydı kapatmaz; kaydı yalnızca pending -close kapatır. Böylece
	// sonucunu göremediği gönderimi yineleyen kullanıcı, komutu kaç kez verirse versin ikinci bir
	// ödeme değil, öncekinin durumunu görür. Kayıt yoksa kapatılmış son kayıt düğüme yeniden sorulur
	// ve çelişiyorsa yeniden açılır (openRecord).
	rep, err := a.openRecord(c, hist, pendingPath, h, p)
	if err != nil {
		return exitError, err
	}
	if rep != nil {
		a.printPending(rep, p)
		if tx := &rep.Pending.Tx; *id != "" && rep.Pending.RequestID == *id && (tx.Receiver != req.Receiver || tx.Amount != req.Amount) {
			fmt.Fprintf(a.out, reused, *id, " (cüzdanın yukarıdaki, kaydı kapatılmamış işlemi).")
			return exitConflict, nil
		}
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
		if *id != "" && rep.Pending.RequestID == *id {
			fmt.Fprintf(a.out, "Kayıttaki işlem bu istek kimliğiyle (%s) imzalandı.\n", *id)
		}
		return exitOpen, nil
	}

	// Kimliğin kapatılmış denemeleri: biri zincirdeyse ödeme yapılmıştır ve yeni işlem imzalanmaz.
	// elsewhere: kimliğin bir denemesinin nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem
	// harcamış; yeni deneme ancak açık istekle imzalanır (aşağıda, yinelenen ödeme).
	elsewhere := false
	if *id != "" {
		rr, err := wallet.ResolveRequest(c, hist, *id)
		if err != nil {
			return exitError, err
		}
		switch rr.State {
		case wallet.RequestPaid:
			fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: istek kimliği %s ile ödeme zaten yapıldı. İşlem %s, %d yüksekliğindeki blokta, %d onay.\n", *id,
				rr.Paid.TxID, rr.Height, rr.Confirmations)
			if rr.Paid.Outcome != wallet.OutcomeConfirmed {
				fmt.Fprintf(a.out, "Not: geçmişte bu işlem için ödeme yapılmadı yazıyor (işlem sonradan onaylanmış). Geçmişi düzeltmek için: "+
					"qbtc-wallet pending -reconcile -wallet %s\n", *path)
			}
			return exitConfirmed, nil
		case wallet.RequestPaidElsewhere:
			elsewhere = true
			fmt.Fprintf(a.out, "DİKKAT: istek kimliği %s ile imzalanan işlem onaylanmadı, ama nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem "+
				"(%s) harcadı: bu ödeme büyük olasılıkla o işlemle yapıldı (kimlik verilmeden ya da cüzdanın başka bir kopyasından).\n", *id, rr.Paid.TxID)
		case wallet.RequestUnpaid:
			fmt.Fprintf(a.out, "İstek kimliği %s: önceki %d deneme sonuçsuz kaldı (ödeme yapılmadı); yeni deneme hazırlanıyor.\n", *id, len(rr.Attempts))
		}
	}

	// Yinelenen ödeme: aynı alıcıya aynı tutarda bir ödeme daha önce yapıldıysa aynısı ancak açık
	// onayla imzalanır: etkileşimli kullanımda "yinele" yazılarak, betikte (-yes) yinelenen ödemenin
	// kimliği -repeat-of ile verilerek. İstek kimliği taşıyan iki ödeme ayrı ödemelerdir; kimliksiz
	// (ör. elle yapılmış ya da cüzdanın başka bir kopyasının yaptığı, uzlaştırmayla öğrenilen) bir ödeme
	// ise kimlikli isteğin kendisi olabilir: gözden geçirilmemiş kimliksiz bir ödeme varken kimlikli
	// istek, araya kimlikli başka ödemeler girmiş olsa da sorulur (needsRepeat). -repeat-of yalnızca
	// verildiği isteği geçirir; kimliksiz ödemeleri review işaretleyene kadar sonraki istekler yine
	// sorulur. Kimliğin kendi denemesinin nonce'unu aynı ödeme harcadıysa (elsewhere) işaretten sonra
	// da sorulur.
	dup, err := wallet.FindDuplicate(c, hist, req.Receiver, req.Amount)
	if err != nil {
		return exitError, err
	}
	if dup != nil && *id != "" && dup.Record.RequestID == *id {
		// Kimliğin zincirdeki denemesini yukarıdaki sorgu (ResolveRequest) bulur; buraya ancak düğümün
		// zinciri iki sorgu arasında değiştiyse gelinir. Aynı kimlikle ikinci bir işlem imzalanmaz.
		return exitError, fmt.Errorf("istek kimliği %s ile gönderilen %s işleminin durumu bu sırada değişti (düğümün zinciri ilerledi); "+
			"hiçbir şey imzalanmadı, komutu yeniden verin", *id, dup.Record.TxID)
	}
	if elsewhere && dup == nil {
		// Olmaması gerekir: nonce'u harcayan işlem geçmişte bu alıcıya bu tutarda, "onaylandı" yazar.
		return exitError, errors.New("isteğin nonce'unu harcayan ödeme geçmişte bulunamadı; hiçbir şey imzalanmadı")
	}
	needRepeat := needsRepeat(dup, *id, elsewhere)
	// unreviewed: isteği gözden geçirilmemiş kimliksiz ödemeler durduruyor; review ile açılır. Kimliksiz
	// isteği ve kimliğin kendi denemesinin yerini alan ödemeyi (elsewhere) işaret açmaz: onlarda
	// review önerilmez.
	unreviewed := needRepeat && *id != "" && !elsewhere && len(dup.Unreviewed) > 0
	switch {
	case *repeatOf != "" && dup == nil:
		fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: -repeat-of ile verilen işlem (%s) yinelenemez; cüzdanın geçmişinde bu alıcıya bu tutarda "+
			"yapılmış bir ödeme yok.\n", *repeatOf)
		return exitConflict, nil
	case *repeatOf != "" && dup.Record.TxID != *repeatOf:
		fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: -repeat-of ile verilen işlem (%s), bu alıcıya bu tutarda yapılmış son ödeme değil. Son ödeme:\n  %s\n",
			*repeatOf, recordLine(&dup.Record, p))
		return exitConflict, nil
	case needRepeat && *repeatOf == "" && *yes:
		printRepeat(a.out, dup, unreviewed, p)
		fmt.Fprintf(a.out, "Yeni işlem imzalanmadı. Aynı ödemeyi bilerek yinelemek için komuta şunu ekleyin: -repeat-of %s\n", dup.Record.TxID)
		if unreviewed {
			fmt.Fprintf(a.out, reviewHelp, *path, receiver, core.FormatAmount(req.Amount))
		}
		return exitConflict, nil
	}
	askRepeat := needRepeat && *repeatOf == ""

	if err := hist.CheckRoom(0); err != nil {
		return exitError, err
	}
	if n := hist.Len(); n >= wallet.HistoryWarn {
		fmt.Fprintf(a.err, "uyarı: geçmiş dosyasında %d kayıt var, sınır %d. Sınıra varınca send yeni işlem imzalamaz (docs/CUZDAN.md, geçmiş dosyası).\n",
			n, wallet.HistoryLimit)
	}
	// Cüzdan kendi sayacıyla imzalar; düğümün bildirdiği sıradaki nonce onu tutmuyorsa imzalamaz.
	nonce, err := hist.SigningNonce()
	if err != nil {
		return exitError, err
	}
	q, err := wallet.Prepare(c, h, p, req, nonce, a.now())
	switch {
	case errors.Is(err, wallet.ErrPoolBusy):
		fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: %v.\n", err)
		return exitOpen, nil
	case errors.Is(err, wallet.ErrNonceMismatch):
		return exitError, fmt.Errorf("hiçbir şey imzalanmadı: %w", err)
	case err != nil:
		return exitError, err
	}
	// Nonce sayısı tutuyor; içerik de tutmalı: sayacın altındaki kesinleşmemiş kayıtlar düğümün
	// zincirinde olmalıdır. Sığ bir reorg birinin yerine cüzdanın başka bir kopyasının ödemesini
	// koyduysa yukarıdaki yineleme denetimi o ödemeyi görmemiştir. İmzadan hemen önce yeniden sorulur
	// (wallet.Send); burada sorulması, özet ve parola istenmeden önce söylemek içindir.
	if err := wallet.CheckRecent(c, hist); err != nil {
		return exitError, fmt.Errorf("hiçbir şey imzalanmadı: %w", err)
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
	printQuote(summary, h, q, p, link)
	// İki ayrı istek kimliği iki ayrı ödemedir ve sorulmadan imzalanır. Aynı alıcıya aynı tutar yakın
	// zamanda ödendiyse yine de söylenir: yanlışlıkla yeni kimlik verilmiş bir yineleme olabilir. Son
	// ödeme kimliksizse buraya ancak gözden geçirildi diye işaretlenmişse gelinir.
	if dup != nil && !needRepeat && *repeatOf == "" && paidRecently(dup, q.TipHeight, p) {
		if dup.Record.RequestID == "" {
			fmt.Fprintf(summary, "Not: bu alıcıya bu tutarda bir ödeme yakın zamanda istek kimliği verilmeden yapıldı ve gözden geçirildi diye işaretlendi:\n  %s\n"+
				"İşaret nedeniyle bu istek ayrı bir ödeme sayılır.\n", recordLine(&dup.Record, p))
		} else {
			fmt.Fprintf(summary, "Not: bu alıcıya bu tutarda bir ödeme yakın zamanda başka bir istek kimliğiyle yapıldı:\n  %s\n"+
				"İstek kimlikleri farklı olduğu için bu istek ayrı bir ödeme sayılır.\n", recordLine(&dup.Record, p))
		}
	}
	snapshot := hist.Snapshot()
	lock.Unlock()
	switch {
	case *yes:
	case link != nil:
		// Ödeme bağlantısıyla gönderim sabit bir sözcükle değil, soruyla birlikte üretilen kodla onaylanır
		// (confirmLink); yanıtın terminalden okunduğu seçeneklerle birlikte denetlendi (checkLinkFlags).
		if askRepeat {
			printRepeat(a.err, dup, unreviewed, p)
			if unreviewed {
				fmt.Fprintf(a.err, reviewHelp, *path, receiver, core.FormatAmount(req.Amount))
			}
		}
		confirmed, err := a.confirmLink(askRepeat)
		switch {
		case errors.Is(err, errLinkCut):
			return a.cancelled()
		case err != nil:
			return exitError, err
		case !confirmed:
			fmt.Fprintln(a.out, "Vazgeçildi; hiçbir şey imzalanmadı.")
			return exitError, nil
		}
	case askRepeat:
		printRepeat(a.err, dup, unreviewed, p)
		if unreviewed {
			fmt.Fprintf(a.err, reviewHelp, *path, receiver, core.FormatAmount(req.Amount))
		}
		if !a.confirmWord("Bu komut İKİNCİ bir ödeme gönderir. Bilerek yinelemek için yinele yazın: ", "yinele") {
			fmt.Fprintln(a.out, "Vazgeçildi; hiçbir şey imzalanmadı.")
			return exitError, nil
		}
	default:
		if !a.confirm("Göndermek için evet yazın: ") {
			fmt.Fprintln(a.out, "Vazgeçildi; hiçbir şey imzalanmadı.")
			return exitError, nil
		}
	}
	k, err := a.open(*path, *passFile)
	if err != nil {
		return exitError, err
	}
	defer k.Wipe()
	if k.Address() != h.Address || k.Network() != h.Network {
		return exitError, errors.New("cüzdan dosyası işlem hazırlanırken değişti; hiçbir şey imzalanmadı")
	}
	// İmza: kilit yeniden alınır ve kayıtların özet hazırlanırken okunduğu gibi durduğu denetlenir.
	// Arada başka bir komut işlem imzaladıysa ya da kayıt kapattıysa özet bayattır.
	signing, err := a.lock(*path)
	if err != nil {
		return exitError, fmt.Errorf("hiçbir şey imzalanmadı: %w", err)
	}
	defer signing.Unlock()
	if err := unchanged(*path, h, p, snapshot); err != nil {
		return exitError, err
	}
	res, err := wallet.Send(c, k, p, q, hist, pendingPath, a.now())
	if errors.Is(err, wallet.ErrPoolBusy) {
		fmt.Fprintf(a.out, "Yeni işlem imzalanmadı: %v.\n", err)
		return exitOpen, nil
	}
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

// unchanged onay beklenirken cüzdanın kayıtlarının değişmediğini denetler: bekleyen işlem kaydı yok
// ve geçmiş dosyası, özet hazırlanırken okunan içeriği (snapshot) taşıyor.
func unchanged(path string, h wallet.Header, p *core.Params, snapshot []byte) error {
	pend, err := wallet.LoadPending(wallet.PendingPath(path), h, p)
	if err != nil {
		return err
	}
	hist, err := wallet.LoadHistory(wallet.HistoryPath(path), h, p)
	if err != nil {
		return err
	}
	if pend != nil || !bytes.Equal(hist.Snapshot(), snapshot) {
		return errors.New("cüzdanın kayıtları özet gösterildikten sonra değişti (başka bir qbtc-wallet komutu çalışmış); hiçbir şey imzalanmadı, komutu yeniden verin")
	}
	return nil
}

const (
	// lateNote geçmişte "yapılmadı" yazdığı hâlde düğümün zincirde gösterdiği ödemenin altına yazılır.
	lateNote = "  Geçmişte bu işlem için ödeme yapılmadı yazıyor, ama düğüm onu %d yüksekliğindeki blokta gösteriyor: işlem sonradan onaylanmış.\n"
	// importNote bu cüzdan dosyasının imzalamadığı ödemenin altına yazılır.
	importNote = "Bu ödemeyi bu cüzdan dosyası imzalamadı (uzlaştırmayla öğrenildi): cüzdanın başka bir kopyası yapmış olabilir."
	// reviewHelp gözden geçirilmemiş kimliksiz ödemeler yüzünden durdurulan kimlikli isteğin iletisine
	// eklenir: cüzdan dosyası, alıcı adresi, tutar.
	reviewHelp = "Bu alıcıya bu tutardaki kimliksiz ödemeler gözden geçirildi diye işaretlenince istek kimlikli istekler onlar yüzünden durdurulmaz. " +
		"Ödemeleri görmek ve işaretlemek için: qbtc-wallet review -wallet %s -to %s -amount %s\n"
	// unreviewedShown send'in iletisinde tek tek yazılan gözden geçirilmemiş ödeme sayısıdır; hepsini
	// review yazar.
	unreviewedShown = 5
)

// printRepeat sorulmadan imzalanmayan isteğin nedenini yazar: isteği gözden geçirilmemiş kimliksiz
// ödemeler durduruyorsa (unreviewed) onları, değilse aynı alıcıya aynı tutarda yapılmış son ödemeyi.
func printRepeat(w io.Writer, d *wallet.Duplicate, unreviewed bool, p *core.Params) {
	if unreviewed {
		printUnreviewed(w, d, p)
		return
	}
	printDuplicate(w, d, p)
}

// printDuplicate aynı alıcıya aynı tutarda daha önce yapılmış ödemeyi yazar.
func printDuplicate(w io.Writer, d *wallet.Duplicate, p *core.Params) {
	fmt.Fprintf(w, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı:\n  %s\n", recordLine(&d.Record, p))
	switch {
	case d.Late:
		fmt.Fprintf(w, lateNote, d.Height)
	case d.Record.Source == wallet.SourceImport:
		fmt.Fprintln(w, "  "+importNote)
	}
}

// printUnreviewed kimlikli bir isteği durduran, gözden geçirilmemiş kimliksiz ödemeleri yazar (en
// yeni unreviewedShown tanesini). Aynı alıcıya aynı tutarda yapılmış son ödeme (-repeat-of ile
// verilen) onlardan biri değilse (kimlikli bir ödeme ya da sonradan onaylanmış bir işlem) ayrıca
// yazılır: neden o değildir.
func printUnreviewed(w io.Writer, d *wallet.Duplicate, p *core.Params) {
	n := len(d.Unreviewed)
	fmt.Fprintf(w, "DİKKAT: bu alıcıya bu tutarda, istek kimliği verilmeden yapılmış ve gözden geçirilmemiş %d ödeme var; bu istek onlardan "+
		"birinin ödemesi olabilir:\n", n)
	printPayments(w, d.Unreviewed[:min(n, unreviewedShown)], p)
	if n > unreviewedShown {
		fmt.Fprintf(w, "  ... ve %d ödeme daha (hepsini qbtc-wallet review gösterir)\n", n-unreviewedShown)
	}
	if d.Record.TxID != d.Unreviewed[0].TxID {
		fmt.Fprintf(w, "Bu alıcıya bu tutarda yapılmış son ödeme:\n  %s\n", recordLine(&d.Record, p))
		if d.Late {
			fmt.Fprintf(w, lateNote, d.Height)
		}
	}
}

// printPayments geçmişteki ödemeleri satır satır yazar; bu cüzdan dosyasının imzalamadığını (imza
// zamanı yok: uzlaştırmayla öğrenilmiş) belirtir.
func printPayments(w io.Writer, recs []wallet.Record, p *core.Params) {
	for i := range recs {
		fmt.Fprintf(w, "  %s\n", recordLine(&recs[i], p))
		if recs[i].Signed == "" {
			fmt.Fprintln(w, "    "+importNote)
		}
	}
}

// paidRecently aynı alıcıya aynı tutardaki önceki ödemenin (d) bloğunun, düğümün ucundan (tip) bir
// günlük bloktan (ağın varsayılan işlem süresi) az geride olduğunu söyler.
func paidRecently(d *wallet.Duplicate, tip int64, p *core.Params) bool {
	height := d.Record.Height
	if d.Late {
		height = d.Height
	}
	return tip-height < p.DefaultTxLifetime()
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

// linkSource alıcının (ve tutarın) bir ödeme bağlantısından okunduğunu özete yazmak içindir.
type linkSource struct {
	amount  bool // tutar da bağlantıdan okundu; değilse bağlantı tutar taşımıyordu ve -amount ile verildi
	ignored int  // bağlantıdaki, yok sayılan opt- parametrelerinin sayısı
}

// checkLinkFlags send -uri ile birlikte verilen seçenekleri hiçbir şey okunmadan denetler.
//
// Ödeme bağlantısı başkasının yazdığı metindir. Onu ödeyen ya özeti okuyan bir insandır ya da beklediği
// alıcıyı ve tutarı kendisi bilen bir betiktir (kullanıcı kararı 2026-12-25):
//   - -yes ile -to ve -amount da verilir ve bağlantıdakilerle aynı olmalıdır (resolveLink). Bağlantı
//     yalnızca standart girdiden okunur (-uri -): komut satırına yazılan bağlantı, tırnaksız bırakılmış
//     bir değişkende boşluklardan bölünür ve sözcükleri seçenek olur (-fee, -node, beklenen değeri ezen
//     ikinci bir -to); standart girdiden okunan metin seçenek olamaz.
//   - -yes yoksa onay yalnızca terminalden okunur (review gibi): bağlantıyla aynı borudan gelen bir yanıt
//     satırı, bağlantıyı yazanın onayı olurdu. -repeat-of de verilmez: yinelenen ödeme terminalde sorulur
//     ("yinele" ve kod). Komut satırına tırnaksız yapıştırılan bağlantı metninin sözcükleri seçenek olur;
//     alıcı, kendisine yapılmış son ödemenin kimliğini zincirden bilir ve metne ekleyeceği -repeat-of ile
//     o soruyu ve ikinci ödeme uyarısını kaldırırdı.
//
// Boş verilen -uri, -to ya da -amount (betikte boş kalmış bir değişken) "verilmedi" sayılmaz: boş kalan
// beklenen değer, karşılaştırmayı sessizce kaldırırdı.
func (a *app) checkLinkFlags(fs *flag.FlagSet, path, uri, to, amount string, yes bool) error {
	switch {
	case path == "":
		return errors.New("-wallet gerekli")
	case uri == "":
		return errors.New("-uri boş: ödeme bağlantısını ya da onu standart girdiden okumak için - verin")
	case given(fs, "to") && to == "":
		return errors.New("-to boş: -uri ile birlikte verilen -to, bağlantıdaki alıcının beklenen adresidir")
	case given(fs, "amount") && amount == "":
		return errors.New("-amount boş: -uri ile birlikte verilen -amount, bağlantıdaki tutarın beklenen değeridir (bağlantı tutar taşımıyorsa tutarın kendisi)")
	case yes && (to == "" || amount == ""):
		return errors.New("-yes ile ödeme bağlantısı ancak beklenen alıcı ve tutar verilerek ödenir: -to ve -amount gerekli (bağlantıdakilerle aynı olmalıdır)")
	case yes && uri != "-":
		return errors.New("-yes ile ödeme bağlantısı komut satırından alınmaz: bağlantıyı standart girdiden verin (-uri -)")
	case !yes && a.tty < 0:
		return errors.New("ödeme bağlantısıyla gönderimde onay yalnızca terminalden okunur ve standart girdi bir terminal değil; betikte -yes, -to, -amount ve -uri - " +
			"birlikte kullanılır. Hiçbir şey okunmadı ve imzalanmadı")
	case !yes && given(fs, "repeat-of"):
		return errors.New("-repeat-of ödeme bağlantısıyla yalnızca -yes ile (betikte) verilir: etkileşimli gönderimde yinelenen ödeme terminalde sorulur ve orada onaylanır. " +
			"Hiçbir şey imzalanmadı")
	}
	return nil
}

// resolveLink ödeme bağlantısını cüzdanın ağında ayrıştırır, alıcıyı ve tutarı isteğe (req) yazar ve
// alıcının kanonik adresini döndürür. -to (to) ve -amount (amountGiven; değeri req.Amount'ta) bağlantıyla
// birlikte verildiyse beklenen değerlerdir: bağlantıdakilerle aynı olmalıdır. Adres hesap kimliğiyle,
// tutar taban birimle karşılaştırılır: yazım farkı (büyük harfli adres, "12.50") uyuşmazlık değildir.
// Bağlantı tutar taşımıyorsa tutar -amount'tur.
//
// Dönen çıkış kodu hata varsa anlamlıdır. Bağlantıdaki adresin reddi (yazımı bozuk, başka ağın adresi)
// -to'nun reddi gibi 1'dir; bağlantının öteki retleri ve beklenen değerle uyuşmazlık, -amount'un yazım
// hatası gibi 2'dir. Hiçbiri düğüme ya da cüzdanın kayıtlarına bakılmadan önce döner.
func resolveLink(network, text, to string, amountGiven bool, req *wallet.SendRequest) (address.Address, *linkSource, int, error) {
	l, err := payuri.Parse(network, text)
	switch {
	case errors.Is(err, address.ErrInvalid):
		return "", nil, exitError, err
	case errors.Is(err, payuri.ErrInvalid):
		if _, bare := address.Decode(network, text); bare == nil {
			return "", nil, exitUsage, fmt.Errorf("%w (bu metin bir adres, ödeme bağlantısı değil: adres -to ile verilir)", err)
		}
		return "", nil, exitUsage, err
	case err != nil:
		// Ağ ödeme bağlantısına kapalı (payuri.CheckNetwork).
		return "", nil, exitError, err
	}
	if to != "" {
		want, err := address.Decode(network, to)
		if err != nil {
			return "", nil, exitError, fmt.Errorf("alıcı adresi geçerli değil: %w", err)
		}
		if want != l.AccountID {
			return "", nil, exitUsage, fmt.Errorf("-to ile verilen adres ödeme bağlantısındaki alıcı değil (bağlantıdaki alıcı %s); hiçbir şey imzalanmadı", l.Address)
		}
	}
	switch {
	case l.Amount == 0 && !amountGiven:
		return "", nil, exitUsage, errors.New("ödeme bağlantısı tutar taşımıyor: tutarı -amount ile verin")
	case l.Amount != 0 && amountGiven && req.Amount != l.Amount:
		return "", nil, exitUsage, fmt.Errorf("-amount ile verilen tutar (%s KUANTBTC) ödeme bağlantısındaki tutar değil (%s KUANTBTC); hiçbir şey imzalanmadı",
			core.FormatAmount(req.Amount), core.FormatAmount(l.Amount))
	case l.Amount != 0:
		req.Amount = l.Amount
	}
	req.Receiver = l.AccountID
	return l.Address, &linkSource{amount: l.Amount != 0, ignored: l.Ignored}, exitOK, nil
}

// printQuote imzalanacak işlemin özetini yazar. Alıcı, işlemdeki hesap kimliğinden yeniden yazılan
// adrestir: kullanıcı imzalanacak şeyi görür, yazdığı metnin yankısını değil. link verildiyse alıcı
// (ve tutar) bir ödeme bağlantısından okunmuştur ve özet bunu söyler.
func printQuote(w io.Writer, h wallet.Header, q *wallet.Quote, p *core.Params, link *linkSource) {
	tx := &q.Tx
	receiver := wallet.AddressText(h.Network, tx.Receiver)
	fmt.Fprintf(w, "Gönderim özeti (%s ağı)\n  Gönderen: %s\n  Alıcı:    %s\n            %s\n", h.Network, h.Address, receiver, groupAddress(receiver))
	fmt.Fprintf(w, "  Tutar:    %s KUANTBTC\n  Ücret:    %s KUANTBTC\n  Toplam:   %s KUANTBTC (gönderimden sonra harcanabilir: %s KUANTBTC)\n",
		core.FormatAmount(tx.Amount), core.FormatAmount(tx.Fee), core.FormatAmount(tx.Amount+tx.Fee), core.FormatAmount(q.Remaining))
	fmt.Fprintf(w, "  Nonce %d; %d yüksekliğine kadar geçerli (düğümün ucu %d)\n", tx.Nonce, tx.ExpiryHeight, q.TipHeight)
	if q.RequestID != "" {
		fmt.Fprintf(w, "  İstek kimliği: %s\n", q.RequestID)
	}
	fmt.Fprintf(w, "İşlem onaylanmazsa cüzdan %s boyunca yeni işlem imzalamaz (-lifetime ile kısaltılır, en az %d blok).\n",
		roughly(tx.ExpiryHeight+wallet.ExpiryDepth+1-q.TipHeight, p), wallet.MinTxLifetime())
	if wallet.UnusualFee(tx.Fee) {
		fmt.Fprintf(w, "DİKKAT: ücret olağan en az ücretin (%s KUANTBTC) çok üstünde.\n", core.FormatAmount(core.MempoolMinFee))
	}
	if link == nil {
		fmt.Fprintln(w, "Adresin yazım denetimi tuttu: yazımı bozuk ya da başka ağa ait bir adres reddedilirdi. Denetim, doğru yazılmış ama "+
			"başka birine ait adresi yakalamaz (yanlış kopyalanan adres, panodaki adresi değiştiren zararlı yazılım): alıcı adresini kaynağıyla karşılaştırın.")
		return
	}
	// Bağlantıda "kaynağıyla karşılaştırın" demek yetmez: değiştirilmiş olabilecek kaynak bağlantının
	// kendisidir. Tutarın sağlaması da yoktur: bir hanesi değişen tutar başka bir geçerli tutardır.
	if link.amount {
		fmt.Fprintln(w, "Alıcı ve tutar bir ödeme bağlantısından okundu.")
	} else {
		fmt.Fprintln(w, "Alıcı bir ödeme bağlantısından okundu; bağlantı tutar taşımıyor, tutar -amount ile verildi.")
	}
	if link.ignored > 0 {
		fmt.Fprintf(w, "Bağlantıda bu cüzdanın tanımadığı %d isteğe bağlı parametre (opt-) vardı; yok sayıldı.\n", link.ignored)
	}
	fmt.Fprintln(w, "Bağlantının yazımı ve adresin yazım denetimi tuttu. Denetim, değiştirilmiş ya da sahte bir bağlantıyı yakalamaz (üstüne başka bir kod "+
		"yapıştırılmış QR, yolda değiştirilmiş ileti, panodaki metni değiştiren zararlı yazılım) ve tutarın yazım denetimi yoktur: alıcı adresini ve "+
		"tutarı, bağlantının geldiği yoldan bağımsız bir kaynakla karşılaştırın.")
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
