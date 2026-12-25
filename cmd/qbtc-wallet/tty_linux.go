//go:build linux

package main

import (
	"os"
	"os/signal"
	"time"

	"golang.org/x/sys/unix"
)

// ttyQueue bir terminalin girdi kuyruğudur (inputQueue); değeri terminalin dosya tanıtıcısıdır.
type ttyQueue int

// brokenPipe SIGPIPE'ın istendiği kanaldır (mute); okunmaz.
var brokenPipe = make(chan os.Signal, 1)

// mute terminalin sinyal ve akış denetimi tuşlarını susturur (ISIG ve IXON kapatılır): Ctrl-C, Ctrl-\,
// Ctrl-Z, Ctrl-S ve Ctrl-Q, basılsa da yapıştırılan metinde gelse de, komutu öldürmez, durdurmaz ve
// çıktısını kesmez; girdinin baytı olur. IXON açıkken terminal Ctrl-S ve Ctrl-Q'yu kuyruğa koymadan yutar:
// öyle bir bayt seli gelirken kuyruk boş görünürdü. Kesme karakteri (çoğunlukla Ctrl-C) ek satır sonu
// yapılır (VEOL): o tuşa basıldığında okuma satır sonunu beklemeden döner ve bayt satırın sonunda okunur.
// intr o bayttır; terminalde kesme karakteri yoksa -1. restore terminali eski kipine döndürür.
//
// Terminali susturan komut, kuyruğunu boşaltmadan ölmemelidir (app.finish): bekleyen girdi kabuğa, terminal
// de susturulmuş kalırdı. Standart çıktısı ya da hatası, okuyanı çıkmış bir boru olan komutu ("... | true")
// Go, oraya ilk yazışında SIGPIPE ile öldürür; sinyal bir kanala istenince yazma hata döndürür ve komut
// sürer. Bu, restore'dan sonra da komutun sonuna kadar böyle kalır: sorular arasında yazılan çıktı da
// komutu son boşaltmadan önce öldürmemelidir.
func (q ttyQueue) mute() (int, func() error, error) {
	old, err := unix.IoctlGetTermios(int(q), unix.TCGETS)
	if err != nil {
		return -1, nil, err
	}
	signal.Notify(brokenPipe, unix.SIGPIPE)
	muted := *old
	muted.Lflag &^= unix.ISIG
	muted.Iflag &^= unix.IXON
	muted.Cc[unix.VEOL] = old.Cc[unix.VINTR]
	if err := unix.IoctlSetTermios(int(q), unix.TCSETS, &muted); err != nil {
		return -1, nil, err
	}
	intr := -1
	if c := old.Cc[unix.VINTR]; c != 0 {
		intr = int(c)
	}
	return intr, func() error { return unix.IoctlSetTermios(int(q), unix.TCSETS, old) }, nil
}

// raw susturulmuş terminali ham kipe alır: satır düzenleme (ICANON) ve yankı (ECHO) kapanır, okuma
// beklemez (VMIN ve VTIME sıfır). Olağan kipte terminal yalnızca tamamlanmış satırları verir ve silme
// tuşlarını (Ctrl-U, Ctrl-W, DEL) satırı düzenleyip iz bırakmadan yutar: satır sonu gelmemiş metin
// görünmez, o tuşlardan oluşan bir bayt seli gelirken kuyruk boş görünürdü. Ham kipte gelen her bayt
// kuyrukta kalır. Yankı da kapanır: atılacak metin terminal programına geri yazılmaz. cooked terminali
// raw'dan önceki kipe döndürür.
func (q ttyQueue) raw() (func() error, error) {
	old, err := unix.IoctlGetTermios(int(q), unix.TCGETS)
	if err != nil {
		return nil, err
	}
	raw := *old
	raw.Lflag &^= unix.ICANON | unix.ECHO
	raw.Iflag &^= unix.IGNCR
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 0, 0
	if err := unix.IoctlSetTermios(int(q), unix.TCSETS, &raw); err != nil {
		return nil, err
	}
	return func() error { return unix.IoctlSetTermios(int(q), unix.TCSETS, old) }, nil
}

// discard ham kipteki terminale window süresince gelen bütün girdiyi okuyup atar: girdi beklenir (poll) ve
// geldikçe okunur, okuyan beklemediği için uzun bir metin de terminal programının yazabildiği hızda
// boşalır. Süre dolduğunda kuyruğa beklemeden bir kez daha bakılır: süresi, süreç çalıştırılmadığı için
// (yüklü makine, durdurulup sürdürülen süreç) kuyruğa hiç bakılmadan dolan tur sessiz sayılmaz. Atılan
// baytların sayısını ve içlerinde ne olduğunu döner (tailKind). Terminal kapandıysa (okuma sıfır bayt
// verir) beklemeden döner.
func (q ttyQueue) discard(window time.Duration, intr int) (n int, text, cut bool, err error) {
	var buf [4096]byte
	fds := []unix.PollFd{{Fd: int32(q), Events: unix.POLLIN}}
	for deadline := time.Now().Add(window); ; {
		left := max(time.Until(deadline), 0)
		// Kalan süre milisaniyeye yukarı yuvarlanır: sıfıra yuvarlanan süre beklemeden dönerdi.
		ready, err := unix.Poll(fds, int((left+time.Millisecond-1)/time.Millisecond))
		switch {
		case err == unix.EINTR:
			continue
		case err != nil:
			return n, text, cut, err
		case ready == 0:
			return n, text, cut, nil
		}
		got, err := unix.Read(int(q), buf[:])
		switch {
		case err == unix.EINTR:
			continue
		case err != nil:
			return n, text, cut, err
		case got == 0:
			return n, text, cut, nil
		}
		n += got
		more, again := tailKind(buf[:got], intr)
		if text, cut = text || more, cut || again; left == 0 {
			return n, text, cut, nil
		}
	}
}

// interrupt kesme tuşunun (Ctrl-C) olağan etkisini üretir. Susturulmuş terminalde tuş sinyal üretmez:
// komut onu sorunun yanıtında görür, terminali boşaltır ve SIGINT'i, terminalin yapacağı gibi, terminalin
// ön plandaki süreç grubuna gönderir. Komut sinyalle ölür; kabuk ve komutu çağıran betik tuşa basıldığını
// böyle anlar (bir döngü böyle kesilir). SIGINT yok sayılıyorsa (arka planda başlatılmış komut) dönülür.
//
// Sinyal yalnızca o grup komutun kendi grubuysa gönderilir. tty komutun denetleyen terminali değilse
// (TIOCGPGRP reddedilir) ya da ön planda başka bir grup varsa terminal de tuşla bu gruba sinyal
// göndermezdi: komutu bir sahte terminalle, kendi süreç grubunda çalıştıran program (bir sınama aracı)
// komutla birlikte ölürdü. Grupların karşılaştırılması ek önlemdir ve sınanamaz: arka plandaki bir grup
// denetleyen terminalinden soru okuyamaz (SIGTTIN) ve kipini değiştiremez (SIGTTOU); karşılaştırma
// yalnızca ön plandaki grubun, komutun son kip değişikliğinden sonra değiştiği anı kapsar.
func interrupt(tty int) {
	if pgrp, err := unix.IoctlGetUint32(tty, unix.TIOCGPGRP); err != nil || int(pgrp) != unix.Getpgrp() {
		return
	}
	unix.Kill(0, unix.SIGINT)
	time.Sleep(time.Second)
}
