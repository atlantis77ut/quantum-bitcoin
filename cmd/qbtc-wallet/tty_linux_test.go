//go:build linux

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPTY bir sahte terminal çifti açar: uç (slave) komutun standart girdisi olur, ana uca (master)
// yazılan satır klavyeden yazılmış gibi okunur. Sahte terminal açılamayan ortamda sınama atlanır.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("sahte terminal açılamadı: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	// Ucun kilidi açılır ve numarası okunur (unlockpt, ptsname).
	var unlock, number int32
	for _, call := range []struct {
		request uintptr
		arg     *int32
	}{{syscall.TIOCSPTLCK, &unlock}, {syscall.TIOCGPTN, &number}} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), call.request, uintptr(unsafe.Pointer(call.arg))); errno != 0 {
			t.Skipf("sahte terminal açılamadı: %v", errno)
		}
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("sahte terminal açılamadı: %v", err)
	}
	t.Cleanup(func() { slave.Close() })
	return master, slave
}

// Öteki sınamalar terminali bir tanıtıcı sayısıyla taklit eder (fakeTTY). Komutun gerçek girişi (run)
// standart girdisinin terminal olduğunu kendisi anlar: girdi bir terminalse (burada sahte terminal)
// review orada yazılan "incelendi" ile işaretler. Terminal olmayan girdiyi TestReviewNeedsTerminal sınar.
func TestReviewOnTerminal(t *testing.T) {
	master, slave := openPTY(t)
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	w.pay(n, to, "3", miner)
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1)).unsigned(t)
	if _, err := master.WriteString("incelendi\n"); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := run([]string{"review", "-wallet", w.path, "-to", to, "-amount", "3"}, slave, &out, &errb)
	if code != exitOK || !strings.Contains(errb.String(), reviewPrompt) || !strings.Contains(out.String(), "İşaretlendi: 1 ödeme gözden geçirildi sayılır.") {
		t.Fatalf("terminalden yanıtlanan review: çıkış kodu %d\n--- stdout\n%s--- stderr\n%s", code, out.String(), errb.String())
	}
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
}

// keyboard sahte terminalin ucundan okur ve klavyenin başındaki kişiyi taklit eder. Komut, terminalin
// kuyruğu boşken okumaya geldiğinde sıradaki adım çalışır: o ana kadar standart hataya yazılanları görür
// ve döndürdüğü metin ana uca yazılır (klavyeden yazılmış ya da yapıştırılmış gibi). Kuyrukta bekleyen
// satır varken gelen okuma o satırı alır; klavyeye dokunulmaz. Adımlar bittikten sonra, kuyruk boşken
// gelen her okumaya boş satır yazılır: beklenmeyen bir soru sınamayı asılı bırakmaz. Boş metin döndüren
// adım terminale kendisi yazmıştır (pasteParts).
type keyboard struct {
	t             *testing.T
	master, slave *os.File
	stderr        *bytes.Buffer
	steps         []func(stderr string) string
}

func (k *keyboard) Read(p []byte) (int, error) {
	waiting, err := unix.IoctlGetInt(int(k.slave.Fd()), unix.TIOCINQ)
	if err != nil {
		k.t.Errorf("sahte terminalin kuyruğu okunamadı: %v", err)
	}
	if waiting == 0 {
		text := "\n"
		if len(k.steps) > 0 {
			text = k.steps[0](k.stderr.String())
			k.steps = k.steps[1:]
		}
		if text != "" {
			if _, err := k.master.WriteString(text); err != nil {
				k.t.Errorf("sahte terminale yazılamadı: %v", err)
			}
		}
	}
	return k.slave.Read(p)
}

// ptyResult sahte terminalde çalıştırılan komutun sonucudur; left komut bittikten sonra terminalin
// kuyruğunda kalan, komutu çalıştıran kabuğun okuyacağı girdidir; interrupted komutun, biterken kesme
// tuşunun etkisini kaç kez ürettiğidir (sınamada sinyal gönderilmez).
type ptyResult struct {
	result
	left        string
	interrupted int
}

// leftover terminalin kuyruğunda bekleyen girdiyi okur: ana uca bir işaret satırı yazar ve uçtan o
// satıra kadar olanı alır (yarım kalmış bir satır işaretin önünde görünür). İşaret ayrı bir eşyordamda
// yazılır: terminalin arabelleği doluysa yazma, kuyruk okundukça ilerler.
func leftover(t *testing.T, master, slave *os.File) string {
	t.Helper()
	const mark = "<kuyruğun sonu>\n"
	go master.WriteString(mark)
	var got []byte
	buf := make([]byte, 4096)
	for !bytes.HasSuffix(got, []byte(mark)) {
		n, err := slave.Read(buf)
		if err != nil {
			t.Fatalf("sahte terminal okunamadı: %v", err)
		}
		got = append(got, buf[:n]...)
	}
	return string(got[:len(got)-len(mark)])
}

// termiosOf terminalin kipini okur.
func termiosOf(t *testing.T, f *os.File) unix.Termios {
	t.Helper()
	state, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatalf("sahte terminalin kipi okunamadı: %v", err)
	}
	return *state
}

// echoed terminalin ana uca yazdıklarını (yankı) okur: wait süresince bir şey gelmeyene kadar.
func echoed(t *testing.T, master *os.File, wait time.Duration) string {
	t.Helper()
	var got []byte
	buf := make([]byte, 4096)
	for {
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}, int(wait/time.Millisecond))
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			t.Fatalf("sahte terminalin ana ucu beklenemedi: %v", err)
		}
		if ready == 0 {
			return string(got)
		}
		n, err := master.Read(buf)
		if err != nil {
			t.Fatalf("sahte terminalin ana ucu okunamadı: %v", err)
		}
		got = append(got, buf[:n]...)
	}
}

// drained discard'ın döndürdükleridir.
type drained struct {
	n         int
	text, cut bool
	err       error
}

// within discard'ı ayrı bir goroutine'de çağırır ve limit içinde dönmesini bekler: dönmeyen bir çağrı sınamayı
// asmaz, başarısız kılar.
func within(t *testing.T, limit time.Duration, q ttyQueue, window time.Duration, intr int) drained {
	t.Helper()
	done := make(chan drained, 1)
	go func() {
		n, text, cut, err := q.discard(window, intr)
		done <- drained{n, text, cut, err}
	}()
	select {
	case d := <-done:
		return d
	case <-time.After(limit):
		t.Fatalf("discard %v içinde dönmedi", limit)
		return drained{}
	}
}

// Girdi kuyruğunun gerçeği (ttyQueue), sahte terminalde. Susturulan terminalde sinyal ve akış denetimi
// tuşları girdinin baytıdır ve kesme karakteri satırı bitirir. Ham kipte hiçbir bayt yutulmaz ve
// yankılanmaz, satır sonu gelmemiş metin de okunur; discard verilen süre boyunca bekler, süresi dolmuşsa da
// kuyruğa bir kez bakar ve girdi kesilmeden gelirken süresi dolunca döner. Her kip geri alınır. Okunamayan
// terminal sessiz sayılmaz.
func TestTerminalQueue(t *testing.T) {
	master, slave := openPTY(t)
	q := ttyQueue(slave.Fd())
	write := func(text string) {
		t.Helper()
		if _, err := master.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	line := func() string {
		t.Helper()
		buf := make([]byte, 4096)
		n, err := slave.Read(buf)
		if err != nil {
			t.Fatalf("sahte terminal okunamadı: %v", err)
		}
		return string(buf[:n])
	}
	// Ana uca yazılan bayt öteki uca hemen varmaz: süresi kısa bir turdan önce kuyruğa varması beklenir.
	arrived := func() {
		t.Helper()
		for fds := []unix.PollFd{{Fd: int32(slave.Fd()), Events: unix.POLLIN}}; ; {
			ready, err := unix.Poll(fds, 5000)
			if err == unix.EINTR {
				continue
			}
			if err != nil || ready == 0 {
				t.Fatalf("yazılan bayt sahte terminalin kuyruğuna varmadı (%v)", err)
			}
			return
		}
	}
	// CR'yi kuyruğa koymadan yutan bir terminal (IGNCR): ham kip bunu da kapatmalıdır.
	ignoring := termiosOf(t, slave)
	ignoring.Iflag |= unix.IGNCR
	if err := unix.IoctlSetTermios(int(slave.Fd()), unix.TCSETS, &ignoring); err != nil {
		t.Fatal(err)
	}
	start := termiosOf(t, slave)
	if start.Lflag&unix.ISIG == 0 || start.Lflag&unix.ICANON == 0 || start.Lflag&unix.ECHO == 0 || start.Iflag&unix.IXON == 0 || start.Iflag&unix.IGNCR == 0 ||
		start.Cc[unix.VINTR] != 0x03 {
		t.Fatalf("sahte terminal beklenen kipte açılmadı: %+v", start)
	}
	intr, restore, err := q.mute()
	if err != nil || intr != 0x03 {
		t.Fatalf("terminal susturulamadı: kesme karakteri %#x (%v)", intr, err)
	}
	muted, want := termiosOf(t, slave), start
	want.Lflag &^= unix.ISIG
	want.Iflag &^= unix.IXON
	want.Cc[unix.VEOL] = 0x03
	if muted != want {
		t.Fatalf("susturulan terminalin kipi:\n%+v\nbeklenen:\n%+v", muted, want)
	}
	// Ctrl-Q, Ctrl-S, Ctrl-Z ve Ctrl-\ satırın baytıdır; Ctrl-C satırı bitirir ve sonunda okunur.
	write("a\x11\x13\x1a\x1cb\nx\x03")
	if first, second := line(), line(); first != "a\x11\x13\x1a\x1cb\n" || second != "x\x03" {
		t.Fatalf("susturulmuş terminalden okunan satırlar: %q, %q", first, second)
	}
	cooked, err := q.raw()
	if err != nil {
		t.Fatalf("terminal ham kipe alınamadı: %v", err)
	}
	raw := termiosOf(t, slave)
	want.Lflag &^= unix.ICANON | unix.ECHO
	want.Iflag &^= unix.IGNCR
	want.Cc[unix.VMIN], want.Cc[unix.VTIME] = 0, 0
	if raw != want {
		t.Fatalf("ham kipteki terminalin kipi:\n%+v\nbeklenen:\n%+v", raw, want)
	}
	// Boş kuyrukta discard süre boyunca bekler.
	began := time.Now()
	if n, text, cut, err := q.discard(linkQuiet, intr); n != 0 || text || cut || err != nil || time.Since(began) < linkQuiet {
		t.Fatalf("boş kuyruk: %d bayt, metin: %v, kesme: %v, %v beklendi (%v)", n, text, cut, time.Since(began), err)
	}
	// Ham kipte hiçbir bayt yutulmaz (silme, akış denetimi ve sinyal karakterleri de, CR de) ve
	// yankılanmaz. 256 bayt değerinin içinde kesme karakteri de, başka baytlar da vardır.
	echoed(t, master, 50*time.Millisecond)
	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}
	write(string(every))
	arrived()
	if n, text, cut, err := q.discard(linkQuiet, intr); n != len(every) || !text || !cut || err != nil {
		t.Fatalf("256 bayt değerinin hepsi: %d bayt okundu, metin: %v, kesme: %v (%v)", n, text, cut, err)
	}
	if echo := echoed(t, master, 50*time.Millisecond); echo != "" {
		t.Fatalf("ham kipteki terminal girdiyi yankıladı: %q", echo)
	}
	// Boşluk sayılır ama metin değildir. Kesme karakteri de metin değildir, ayrıca bildirilir; kesme
	// karakteri olmayan terminalde (-1) aynı bayt metindir.
	for _, c := range []struct {
		written   string
		intr      int
		text, cut bool
	}{
		{" \t\r\n", intr, false, false},
		{" \x03\n\x03", intr, false, true},
		{"\x03", -1, true, false},
		{"\n\x03x", intr, true, true},
	} {
		write(c.written)
		arrived()
		if n, text, cut, err := q.discard(linkQuiet, c.intr); n != len(c.written) || text != c.text || cut != c.cut || err != nil {
			t.Fatalf("yazılan %q (kesme karakteri %#x): %d bayt, metin: %v, kesme: %v (%v)", c.written, c.intr, n, text, cut, err)
		}
	}
	// Satır sonu gelmemiş metin de okunur; süre içinde gelen girdi beklenir.
	go func() {
		time.Sleep(linkQuiet / 3)
		master.WriteString("yarım")
	}()
	if n, text, cut, err := q.discard(10*linkQuiet, intr); n != len("yarım") || !text || cut || err != nil {
		t.Fatalf("süre içinde gelen yarım satır: %d bayt, metin: %v, kesme: %v (%v)", n, text, cut, err)
	}
	// Süresi dolmuş tur da kuyruğa bir kez bakar: süre, süreç çalıştırılmadığı için kuyruğa bakılmadan
	// dolduysa kuyruk boş sayılmamalıdır.
	write("x")
	arrived()
	if n, text, cut, err := q.discard(0, intr); n != 1 || !text || cut || err != nil {
		t.Fatalf("süresi dolmuş tur: %d bayt, metin: %v, kesme: %v (%v)", n, text, cut, err)
	}
	// Tur boyunca gelenler birlikte sınıflanır: önce gelen metin ve kesme karakteri, ardından gelen boşlukla
	// unutulmaz.
	write("x\x03")
	go func() {
		time.Sleep(linkQuiet / 3)
		master.WriteString(" \n")
	}()
	if n, text, cut, err := q.discard(10*linkQuiet, intr); n != 4 || !text || !cut || err != nil {
		t.Fatalf("iki parçada gelen girdi: %d bayt, metin: %v, kesme: %v (%v)", n, text, cut, err)
	}
	// Girdi kesilmeden gelirken de discard süresi dolunca döner: turlar sayılabilsin (settleLink) ve süren
	// boşaltma kullanıcıya söylenebilsin (finish).
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := master.WriteString("x"); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	if d := within(t, 20*linkQuiet, q, linkQuiet, intr); d.n == 0 || d.err != nil {
		t.Fatalf("kesilmeyen girdi: %d bayt okundu (%v)", d.n, d.err)
	}
	close(stop)
	<-stopped
	for n := 1; n != 0; {
		if n, _, _, err = q.discard(linkQuiet, intr); err != nil {
			t.Fatalf("kesilen girdinin kalanı okunamadı: %v", err)
		}
	}
	if err := cooked(); err != nil || termiosOf(t, slave) != muted {
		t.Fatalf("terminal ham kipten döndürülemedi (%v): %+v", err, termiosOf(t, slave))
	}
	if err := restore(); err != nil || termiosOf(t, slave) != start {
		t.Fatalf("terminal eski kipine döndürülemedi (%v): %+v", err, termiosOf(t, slave))
	}
	// Okunacak baytı hiç bitmeyen bir girdide de (burada /dev/zero) discard süresi dolunca döner: kuyruk
	// boşalana kadar okumaz.
	zero, err := os.Open("/dev/zero")
	if err != nil {
		t.Fatal(err)
	}
	defer zero.Close()
	if d := within(t, 20*linkQuiet, ttyQueue(zero.Fd()), linkQuiet, -1); d.n == 0 || !d.text || d.err != nil {
		t.Fatalf("bitmeyen girdi: %d bayt okundu, metin: %v (%v)", d.n, d.text, d.err)
	}
	// Terminal kapandıktan sonra discard süreyi beklemez ve dönmemezlik etmez.
	master.Close()
	if d := within(t, 5*time.Second, q, 10*time.Second, intr); d.n != 0 || d.text {
		t.Fatalf("kapanan terminal: %d bayt, metin: %v", d.n, d.text)
	}
	// Okunamayan terminal (burada: öteki ucu kapanmış bir ana uç) hata döndürür; susmuş sayılmaz.
	lone, gone := openPTY(t)
	gone.Close()
	if d := within(t, 5*time.Second, ttyQueue(lone.Fd()), 10*time.Second, -1); d.err == nil {
		t.Fatalf("okunamayan terminal hata döndürmedi: %d bayt", d.n)
	}
}

// ptyRun komutu, standart girdisi verilen (sahte) terminal olacak biçimde çalıştırır; komut gerçek bekleme
// süreleriyle çalışır. queue verilmemişse girdi kuyruğu o terminalin kuyruğudur. Komut döndüğünde terminal
// girdiği kipte olmalıdır.
func ptyRun(t *testing.T, master, slave *os.File, queue inputQueue, steps []func(stderr string) string, args ...string) ptyResult {
	t.Helper()
	if queue == nil {
		queue = ttyQueue(slave.Fd())
	}
	var out, errb bytes.Buffer
	interrupted := 0
	a := &app{
		in:        bufio.NewReader(&keyboard{t: t, master: master, slave: slave, stderr: &errb, steps: steps}),
		out:       &out,
		err:       &errb,
		tty:       int(slave.Fd()),
		now:       func() time.Time { return testNow },
		kdf:       testKDF,
		queue:     queue,
		interrupt: func() { interrupted++ },
	}
	before := termiosOf(t, slave)
	code := a.run(args)
	if after := termiosOf(t, slave); after != before {
		t.Fatalf("komut terminali girdiği kipte bırakmadı:\nönce  %+v\nsonra %+v", before, after)
	}
	return ptyResult{result{code, out.String(), errb.String()}, leftover(t, master, slave), interrupted}
}

// cliPTY komutu yeni bir sahte terminalde, klavyeden steps yazılarak çalıştırır.
func cliPTY(t *testing.T, steps []func(stderr string) string, args ...string) ptyResult {
	t.Helper()
	master, slave := openPTY(t)
	return ptyRun(t, master, slave, nil, steps, args...)
}

// latePaste gerçek terminalin kuyruğudur; yapıştırılan metnin kalanı, komut bağlantıdan sonra gelen girdiye
// bakarken, wait tur sessiz geçtikten sonraki turun başında terminale varır.
type latePaste struct {
	ttyQueue
	wait   int
	arrive func()
}

func (q *latePaste) discard(window time.Duration, intr int) (int, bool, bool, error) {
	if q.arrive != nil {
		if q.wait == 0 {
			q.arrive()
			q.arrive = nil
		}
		q.wait--
	}
	return q.ttyQueue.discard(window, intr)
}

// pasteParts yapıştırılan metni terminale parça parça yazan bir klavye adımıdır: ilk parça komut okumaya
// geldiğinde, kalanı ayrı bir eşyordamda ve her birinden önce gap kadar beklenerek yazılır. Sahte
// terminalin arabelleği küçüktür (yaklaşık 12 KB): dolunca yazan, komut okuyana kadar bekler; terminal
// programı da uzun bir yapıştırmayı böyle yazar. Dönen kanal, yazma bitince sonucunu verir.
func pasteParts(master *os.File, gap time.Duration, parts ...string) (func(string) string, <-chan error) {
	done := make(chan error, 1)
	return func(string) string {
		if _, err := master.WriteString(parts[0]); err != nil {
			done <- err
			return "\n"
		}
		go func() {
			for _, part := range parts[1:] {
				time.Sleep(gap)
				if _, err := master.WriteString(part); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		return ""
	}, done
}

// Ödeme bağlantısı çoğunlukla yapıştırılır ve başkasının yazdığı metindir. Terminal satırları tek tek
// verir: yapıştırılan çok satırlı metnin ilk satırı bağlantı olarak okunur, kalanı terminalin kuyruğunda
// bekler; orada bırakılırsa sıradaki soruya yazılmış sayılır ve komut bitince kabuğa komut olarak kalır.
// Öteki sınamalar bunu bir okuyucuyla taklit eder; burada gerçek bir terminalin kuyruğuyla sınanır:
// bağlantıdan başka bir şey taşıyan metin reddedilir ve kuyrukta hiçbir şey kalmaz, onay yalnızca soruyla
// birlikte üretilen kodla verilir, komut terminali girdiği kipte bırakır.
func TestSendLinkOnTerminal(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	before := w.records()
	link := linkTo(to, "?amount=7")
	base := []string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass}
	const shell = "echo kabuğa kalan komut\n"
	clean := func(r ptyResult, what string) {
		t.Helper()
		if r.left != "" {
			t.Fatalf("%s: komut bittikten sonra terminalin kuyruğunda kabuğa kalan girdi var: %q\n%v", what, r.left, r.result)
		}
	}
	rejected := func(r ptyResult, what string) {
		t.Helper()
		r.want(t, exitUsage, "Ödeme bağlantısı: ", manyLines, "Terminal susana kadar gelen girdi atılır; hiçbir şey imzalanmadı").unsigned(t).
			lacks(t, "Gönderim özeti", linkAsk, "Vazgeçildi", "Parola", "uyarı")
		clean(r, what)
		if r.interrupted != 0 {
			t.Fatalf("%s: komut kesme tuşunun etkisini üretti", what)
		}
	}
	// Çok satırlı metin: bağlantı okunmuş sayılmaz, hiçbir şey sorulmaz ve kalan girdi atılır. İlk satırı
	// bağlantı olmayan metin de öyle (ikinci satırındaki komut kabuğa, üçüncüsündeki "evet" o komutun
	// sorusuna kalırdı); satır sonu gelmemiş ikinci satır da (satırlara bölünmüş bir bağlantının kırpılan
	// tutarı geçerli bir başka tutardır). Komutu öldüren (Ctrl-C, Ctrl-\), durduran (Ctrl-Z), çıktısını
	// kesen (Ctrl-S) ya da girdiyi bitmiş gösteren (Ctrl-D) karakterler metinde sıradan bayttır.
	for _, pasted := range []string{
		link + "\nevet\n",
		"bozuk\n./qbtc-wallet send -wallet x -to " + to + " -amount 9\nevet\n",
		linkTo(to, "?amount=1") + "\n2.5",
		link + "\n\x03" + shell,
		link + "\n\x04evet\n",
		link + "\n\x1a\x1c",
		link + "\n\x11\x11\x13",
		"\x03" + shell,
	} {
		rejected(cliPTY(t, []func(string) string{typed(pasted)}, append(base, "-uri", "-")...), fmt.Sprintf("yapıştırılan %q", pasted))
	}
	// Terminalin arabelleğine sığmayan ya da parça parça varan metin de sonuna kadar atılır: komut, girdi
	// kesilmeden dönmez. İlk parça bağlantı satırıyla birlikte, kalanı ardından varır.
	chunk := strings.Repeat("x", 200)
	for _, c := range []struct {
		name  string
		gap   time.Duration
		parts []string
	}{
		{"arabelleğe sığmayan metin", 0, []string{link + "\n", strings.Repeat(strings.Repeat("x", 99)+"\n", 400) + shell}},
		{"parça parça varan tek uzun satır", 40 * time.Millisecond, slices.Concat([]string{link + "\n" + chunk}, slices.Repeat([]string{chunk}, 15), []string{"\n" + shell})},
		{"aralıklarla varan satırlar", 400 * time.Millisecond, []string{link + "\nbir\n", "iki\n", shell}},
	} {
		master, slave := openPTY(t)
		step, pasted := pasteParts(master, c.gap, c.parts...)
		rejected(ptyRun(t, master, slave, nil, []func(string) string{step}, append(base, "-uri", "-")...), c.name)
		select {
		case err := <-pasted:
			if err != nil {
				t.Fatalf("%s: sahte terminale yazılamadı: %v", c.name, err)
			}
		case <-time.After(sessionWait):
			t.Fatalf("%s: yapıştırılan metnin hepsi yazılamadı", c.name)
		}
	}
	// Metnin kalanı, komut bağlantıdan sonra gelen girdiye bakarken varsa da görülür: terminal susmuş
	// sayılmadan önceki son turda varan satır da (metnin ortasında takılan bir uzak bağlantı). Silme tuşları
	// (Ctrl-U) da: terminal o sırada ham kiptedir; olağan kipte satırı düzenleyip iz bırakmadan yutulurlardı.
	for _, c := range []struct {
		tail string
		wait int
	}{{"evet\n", 0}, {"\x15\x15\x15", 0}, {"evet\n", linkSilence - 1}} {
		master, slave := openPTY(t)
		late := ptyRun(t, master, slave, &latePaste{ttyQueue: ttyQueue(slave.Fd()), wait: c.wait, arrive: func() {
			if _, err := master.WriteString(c.tail); err != nil {
				t.Error(err)
			}
		}}, []func(string) string{typed(link + "\n")}, append(base, "-uri", "-")...)
		rejected(late, fmt.Sprintf("%d sessiz turdan sonra varan %q", c.wait, c.tail))
	}
	// Yalnızca boşluk taşıyan ikinci satır (satır sonu CR LF olan yapıştırma) girdi sayılmaz: bağlantı
	// okunur ve soru sorulur. Soruya yazılan "evet" onay değildir; onunla birlikte yazılan satırlar da,
	// komutu öldürecek bir Ctrl-C taşısalar da, komut biterken atılır.
	for _, pasted := range []string{link + "\n", link + "\r\n", link + "\n \t\n\n"} {
		r := cliPTY(t, []func(string) string{typed(pasted), typed("evet\nkalan\n\x03" + shell)}, append(base, "-uri", "-")...)
		r.want(t, exitError, "Ödeme bağlantısı: ", "Alıcı:    "+to, "Tutar:    7.00000000 KUANTBTC", linkSummary, linkAsk, "Vazgeçildi; hiçbir şey imzalanmadı.").unsigned(t)
		clean(r, fmt.Sprintf("yapıştırılan %q", pasted))
		if r.interrupted != 0 {
			t.Fatalf("yapıştırılan %q: komut kesme tuşunun etkisini üretti", pasted)
		}
	}
	// Soru sırasında basılan Ctrl-C satır sonu beklenmeden görülür ve soruyu keser: komut terminali
	// boşaltır ve tuşun etkisini biterken üretir. İki kez ya da bağlantı satırının hemen ardından basılan tuş
	// da öyle; onay sorusunda da.
	for _, steps := range [][]func(string) string{
		{typed("\x03")},
		{typed("\x03\x03")},
		{typed(link + "\x03")},
		{typed(link + "\n\x03")},
		{typed(link + "\n"), typed("\x03")},
		{typed(link + "\n"), answer(t, linkPrompt, func(code string) string { return code + "\x03" })},
	} {
		r := cliPTY(t, steps, append(base, "-uri", "-")...)
		r.want(t, exitError, "Ödeme bağlantısı: ", "Vazgeçildi; hiçbir şey imzalanmadı.").unsigned(t).lacks(t, manyLines, "hata:", "uyarı")
		clean(r, fmt.Sprintf("%d. adımda basılan Ctrl-C", len(steps)))
		if r.interrupted != 1 {
			t.Fatalf("%d. adımda basılan Ctrl-C: komut tuşun etkisini %d kez üretti\n%v", len(steps), r.interrupted, r.result)
		}
	}
	// Ctrl-\ ve Ctrl-S o sırada sıradan karakterlerdir: bağlantıyı bozarlar.
	for _, keys := range []string{"\x1c\n", "\x13" + link + "\x11\n"} {
		cliPTY(t, []func(string) string{typed(keys)}, append(base, "-uri", "-")...).want(t, exitUsage, "geçersiz ödeme bağlantısı").unsigned(t).
			lacks(t, "Gönderim özeti", "Vazgeçildi")
	}
	if n.pooled() != 0 || !w.same(before) {
		t.Fatalf("yapıştırılan yanıtla işlem imzalandı (havuzda %d) ya da kayıtlar değişti", n.pooled())
	}
	// Bağlantı komut satırında verildiğinde de onay terminalden, kodla verilir.
	cliPTY(t, []func(string) string{typed("evet\n")}, append(base, "-uri", link)...).want(t, exitError, linkAsk, "Vazgeçildi").unsigned(t).
		lacks(t, "Ödeme bağlantısı: ")
	// Tek satırlık bağlantı okunur ve sorulan kodla ödeme onaylanır.
	paid := cliPTY(t, []func(string) string{typed(link + "\n"), code(t)}, append(base, "-uri", "-")...)
	paid.want(t, exitOK, "Ödeme bağlantısı: ", linkSummary, "Nonce 1;", "Düğüm işlemi havuza aldı").lacks(t, "uyarı")
	clean(paid, "onaylanan ödeme")
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed, "Durum: ONAYLANDI.")
	// -yes ile bağlantı terminalden de okunabilir; beklenen alıcı ve tutar yine gerekir ve girdide
	// bağlantıdan başka bir satır olamaz.
	other := newAddress(t)
	script := append(base, "-yes", "-uri", "-", "-to", other, "-amount", "2")
	rejected(cliPTY(t, []func(string) string{typed(linkTo(other, "?amount=2") + "\nfazla\n")}, script...), "-yes ile fazladan satır")
	cliPTY(t, []func(string) string{typed(linkTo(other, "?amount=2") + "\n")}, script...).
		want(t, exitOK, "Ödeme bağlantısı: ", "Alıcı:    "+other, linkSummary, "Nonce 2;", "Düğüm işlemi havuza aldı").lacks(t, linkAsk)
	cliPTY(t, []func(string) string{typed(linkTo(other, "?amount=2") + "\n")}, append(base, "-yes", "-uri", "-", "-to", to, "-amount", "2")...).
		want(t, exitUsage, "-to ile verilen adres ödeme bağlantısındaki alıcı değil").lacks(t, "Gönderim özeti")
	if n.pooled() != 1 {
		t.Fatalf("havuzda %d işlem var, beklenen 1", n.pooled())
	}
}

// walletCommand ortam değişkeni verilmişse sınama ikilisi cüzdan komutunun kendisi olarak çalışır.
const walletCommand = "QBTC_WALLET_TEST_COMMAND"

// sessionWait bir sorunun sorulması ya da komutun bitmesi için en çok beklenen süredir.
const sessionWait = 30 * time.Second

// TestMain sınama ikilisini, istenirse cüzdan komutu olarak çalıştırır (session).
func TestMain(m *testing.M) {
	if os.Getenv(walletCommand) != "" {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// session ayrı bir süreçte çalışan cüzdan komutudur; denetleyen terminali sahte terminaldir: kabuğun
// başlattığı komut gibi. Ana uca yazılan Ctrl-C, Ctrl-\ ve Ctrl-Z, terminalin sinyal tuşları açıksa, o
// sürece sinyal olarak ulaşır (sınama sürecinin içinde çalışan komuta ulaşmaz). Komutun çıktısı terminale
// değil sınamaya gider. start terminalin, komut başlamadan önceki kipidir.
type session struct {
	t             *testing.T
	master, slave *os.File
	cmd           *exec.Cmd
	start         unix.Termios
	stdout        bytes.Buffer
	mu            sync.Mutex
	stderr        []byte
}

// startSession komutu başlatır. detached verilirse sahte terminal komutun yalnızca standart girdisidir,
// denetleyen terminali değildir: komutu sahte terminalle çalıştıran bir program böyle de başlatabilir. deaf
// verilirse komutun standart çıktısı, okuyanı çıkmış bir borudur ("... | true").
func startSession(t *testing.T, detached, deaf bool, args ...string) *session {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &session{t: t}
	s.master, s.slave = openPTY(t)
	s.cmd = exec.Command(exe, args...)
	s.cmd.Env = append(os.Environ(), walletCommand+"=1", "GOTRACEBACK=single")
	s.cmd.Stdin, s.cmd.Stdout, s.cmd.Stderr = s.slave, &s.stdout, s
	if deaf {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
		defer w.Close()
		s.cmd.Stdout = w
	}
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: !detached}
	// Kip komut başlamadan önce okunur: komut terminali ilk işinde susturur.
	s.start = termiosOf(t, s.slave)
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.cmd.Process.Kill() })
	return s
}

// Write komutun standart hatasını biriktirir.
func (s *session) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stderr = append(s.stderr, p...)
	return len(p), nil
}

func (s *session) seen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.stderr)
}

// paste komut prompt sorusunu sorana kadar bekler, sonra text'i terminale yazar (yapıştırılmış ya da
// klavyeden yazılmış gibi).
func (s *session) paste(prompt, text string) {
	s.t.Helper()
	for deadline := time.Now().Add(sessionWait); !strings.Contains(s.seen(), prompt); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("komut %q sorusunu sormadı\n--- stderr\n%s", prompt, s.seen())
		}
	}
	if _, err := s.master.WriteString(text); err != nil {
		s.t.Fatal(err)
	}
}

// wait komutun bitmesini bekler: sonucunu, bir sinyalle öldüyse o sinyali ve komut bittikten sonra
// terminalin kuyruğunda kalan, komutu çalıştıran kabuğun okuyacağı girdiyi döndürür. Komut bittiğinde
// terminal, başladığı kipte olmalıdır.
func (s *session) wait() (r result, killed syscall.Signal, left string) {
	s.t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(sessionWait):
		s.cmd.Process.Kill()
		<-done
		s.t.Fatalf("komut bitmedi (durdurulmuş ya da girdi bekliyor olabilir)\n--- stderr\n%s", s.seen())
	}
	if status := s.cmd.ProcessState.Sys().(syscall.WaitStatus); status.Signaled() {
		killed = status.Signal()
	}
	r = result{s.cmd.ProcessState.ExitCode(), s.stdout.String(), s.seen()}
	if after := termiosOf(s.t, s.slave); after != s.start {
		s.t.Fatalf("komut terminali başladığı kipte bırakmadı:\nönce  %+v\nsonra %+v\n%v", s.start, after, r)
	}
	return r, killed, leftover(s.t, s.master, s.slave)
}

// Kabuğun başlattığı komut: standart girdisi terminal olan komut bağlantıyı sorar, okur ve o terminalin
// kuyruğunu denetler; komut bittikten sonra kuyrukta kabuğa hiçbir şey kalmaz.
//
// Yapıştırılan metin terminalin sinyal üreten karakterlerini de taşıyabilir: Ctrl-C ve Ctrl-\ komutu o an
// öldürür, Ctrl-Z durdururdu ve metnin kalanı kuyrukta kabuğa kalırdı. Sorular susturulmuş terminalden
// okunur: karakterler girdinin baytıdır, komut ölmez ve durmaz, metin reddedilir. Soruda basılan Ctrl-C ise
// komutu keser: komut terminali boşaltır, eski kipine döndürür ve SIGINT ile ölür (kabuk ve komutu çağıran
// betik, tuşa basıldığını böyle anlar). Sinyal, terminalin tuşla yapacağı gibi, yalnızca terminalin ön
// plandaki süreç grubuna gönderilir: terminal komutun denetleyen terminali değilse komut 1 ile biter.
// Susturulmuş terminalde komutu SIGPIPE da öldürmez.
func TestSendLinkProcess(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to := newAddress(t)
	n.fund(w.address)
	before := w.records()
	link := linkTo(to, "?amount=7")
	args := []string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass, "-uri", "-"}
	const prompt, shell = "Ödeme bağlantısı: ", "echo kabuğa kalan komut\n"
	const cancelled = "Vazgeçildi; hiçbir şey imzalanmadı."
	for _, c := range []struct {
		name string
		// pasted bağlantı sorusuna, answer (boş değilse) onay sorusuna yazılır.
		pasted, answer string
		code           int
		killed         syscall.Signal
		message        string
		// detached ve deaf komutun nasıl başlatıldığıdır (startSession).
		detached, deaf bool
	}{
		// Başka ağın adresini taşıyan bağlantı düğüme sorulmadan reddedilir.
		{"başka ağın adresi", linkTo(addressOn(t, "testnet", to), "?amount=3") + "\n", "", exitError, 0, "adres başka bir ağa ait", false, false},
		{"çok satırlı metin", linkTo(addressOn(t, "testnet", to), "?amount=3") + "\nevet\n", "", exitUsage, 0, manyLines, false, false},
		{"bozuk ilk satır ve yarım son satır", "bozuk\n./qbtc-wallet send -to " + to + " -amount 9\nevet\nyarım", "", exitUsage, 0, manyLines, false, false},
		{"Ctrl-C ve ardından komut", link + "\n\x03" + shell, "", exitUsage, 0, manyLines, false, false},
		{"Ctrl-\\ ve ardından komut", link + "\n\x1c" + shell, "", exitUsage, 0, manyLines, false, false},
		{"Ctrl-Z ve ardından komut", link + "\n\x1a" + shell, "", exitUsage, 0, manyLines, false, false},
		{"ilk satırda Ctrl-C ve ardından komut", "\x03" + shell, "", exitUsage, 0, manyLines, false, false},
		{"onay sorusuna yanlış yanıt, Ctrl-C ve komut", link + "\n", "yanlış\n\x03" + shell, exitError, 0, cancelled, false, false},
		// Basılan Ctrl-C: komut vazgeçtiğini yazar, terminali boşaltır ve SIGINT ile ölür. İki kez ya da
		// bağlantı satırının hemen ardından basılan tuş da öyle.
		{"bağlantı sorusunda basılan Ctrl-C", "\x03", "", -1, syscall.SIGINT, cancelled, false, false},
		{"bağlantı sorusunda iki kez basılan Ctrl-C", "\x03\x03", "", -1, syscall.SIGINT, cancelled, false, false},
		{"bağlantının hemen ardından basılan Ctrl-C", link + "\n\x03", "", -1, syscall.SIGINT, cancelled, false, false},
		{"onay sorusunda basılan Ctrl-C", link + "\n", "\x03", -1, syscall.SIGINT, cancelled, false, false},
		// Terminal komutun denetleyen terminali değilse tuş o terminalde bu komuta sinyal üretmezdi: komut
		// vazgeçer, sinyal göndermez.
		{"denetleyen terminali olmayan komutta basılan Ctrl-C", "\x03", "", exitError, 0, cancelled, true, false},
		{"denetleyen terminali olmayan komut, çok satırlı metin", link + "\n\x03" + shell, "", exitUsage, 0, manyLines, true, false},
		// Standart çıktısı, okuyanı çıkmış bir boru olan komut: oraya yazılan "Vazgeçildi" komutu SIGPIPE ile
		// öldürmez; komut terminali yine boşaltır ve eski kipine döndürür.
		{"okuyanı çıkmış boruya yazan komut", link + "\n", "yanlış\n\x03" + shell, exitError, 0, linkAsk, false, true},
	} {
		s := startSession(t, c.detached, c.deaf, args...)
		s.paste(prompt, c.pasted)
		if c.answer != "" {
			s.paste(linkAsk, c.answer)
		}
		r, killed, left := s.wait()
		if killed != c.killed {
			t.Fatalf("%s: komut %v sinyaliyle öldü (beklenen %v)\n%v", c.name, killed, c.killed, r)
		}
		r.want(t, c.code, prompt, c.message).unsigned(t).lacks(t, needsTerminal, "Parola", "uyarı")
		if left != "" {
			t.Fatalf("%s: komut bittikten sonra terminalin kuyruğunda kabuğa kalan girdi var: %q\n%v", c.name, left, r)
		}
	}
	if n.pooled() != 0 || !w.same(before) {
		t.Fatalf("işlem imzalandı (havuzda %d) ya da kayıtlar değişti", n.pooled())
	}
}
