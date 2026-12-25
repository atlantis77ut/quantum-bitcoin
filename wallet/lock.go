package wallet

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrLocked cüzdan dosyasının kilidini başka bir qbtc-wallet komutu tutarken döner.
var ErrLocked = errors.New("cüzdan dosyasını şu anda başka bir qbtc-wallet komutu kullanıyor")

// errWouldBlock flockExclusive'in "kilit başkasında" yanıtıdır.
var errWouldBlock = errors.New("kilit başka bir süreçte")

// lockPoll kilit başkasındayken yeniden deneme aralığıdır.
const lockPoll = 100 * time.Millisecond

// FileLock cüzdan dosyasının süreçler arası kilididir (Lock).
type FileLock struct {
	f *os.File
}

// Lock cüzdan dosyasına süreçler arası bir kilit koyar. Bekleyen işlem kaydını ve geçmiş
// dosyasını okuyup değiştiren komutlar (send, pending, review) kilidi tutarken çalışır: iki komut aynı
// kayıtları aynı anda okuyup birbirinin yazdığını ezemez, biri kaydı kapatırken öteki yeni işlem
// imzalayamaz. Kilit başkasındaysa en çok wait kadar beklenir (zamanlanmış bir pending'e denk gelen
// send hemen hata almasın); süre dolunca ErrLocked döner. wait sıfırsa hiç beklenmez.
//
// Kilit cüzdan dosyasının kendisine konur (flock): ayrı bir kilit dosyası yoktur, geride silinecek
// bir şey kalmaz ve kilidi tutan süreç ölürse çekirdek kilidi kendiliğinden bırakır. Cüzdan
// dosyasının içeriğine dokunulmaz. Dosya önce yazmaya açık açılır: bazı ağ dosya sistemleri (NFS)
// dışlayıcı kilidi yalnızca öyle verir; açılamazsa (salt okunur dosya ya da dosya sistemi) salt
// okunur açılır. Kilit dosyanın kendisine bağlıdır, yoluna değil: aynı dosyaya başka bir yoldan
// (sembolik bağ, sabit bağ) erişen komut da aynı kilidi görür; cüzdanın başka bir dosyası (kopya,
// restore) görmez. flock desteklemeyen dosya sistemlerinde hata döner ve cüzdan o dosyayla send,
// pending ve review çalıştırmaz.
func Lock(walletPath string, wait time.Duration) (*FileLock, error) {
	// Tür dosya açılmadan önce denetlenir: yazanı olmayan bir boruyu (FIFO) açmak süresiz beklerdi.
	fi, err := os.Stat(walletPath)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s düzenli bir dosya değil", ErrBadFile, walletPath)
	}
	f, err := os.OpenFile(walletPath, os.O_RDWR, 0)
	if err != nil {
		if f, err = os.Open(walletPath); err != nil {
			return nil, err
		}
	}
	if fi, err = f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%w: %s düzenli bir dosya değil", ErrBadFile, walletPath)
	}
	deadline := time.Now().Add(wait)
	for {
		err := flockExclusive(f)
		if err == nil {
			return &FileLock{f: f}, nil
		}
		if !errors.Is(err, errWouldBlock) {
			f.Close()
			return nil, fmt.Errorf("cüzdan dosyası kilitlenemedi (%s): %w", walletPath, err)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("%w (%s); o komut bitince yeniden deneyin", ErrLocked, walletPath)
		}
		time.Sleep(lockPoll)
	}
}

// Unlock kilidi bırakır. Birden çok kez çağrılabilir; nil kilitte bir şey yapmaz.
func (l *FileLock) Unlock() {
	if l == nil || l.f == nil {
		return
	}
	// Dosya tanıtıcısı kapanınca çekirdek kilidi bırakır.
	l.f.Close()
	l.f = nil
}
