package core

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Çok çekirdekli işlemci kazımı (yalnızca kazıcı; uzlaşma doğrulaması pow.go'daki checkPoW'dur ve
// kazıcının bulduğu her nonce blok sayılmadan önce oradan geçer).
//
// Tarama tablosuzdur (docs/MAINNET-ONCESI.md madde 7): her deneme isabeti uzlaşmanın kullandığı
// çekirdekten (powHitHeader) baştan hesaplar; tablonun 2 GiB'lık kopyası kurulmaz ve kazıcının ayrı
// bir PoW hesabı yoktur. Bir deneme 33 adet 8200 baytlık Blake2b256'dır (CI'da çekirdek başına
// yaklaşık 0,3 ms) ve süresi tablo boyundan bağımsızdır. İşlemci kazımı bu yüzden regtest ve küçük
// test ağları içindir; tabloyu kuran kazıcı GPU'dadır (gpu paketi).

// MaxMineWorkers kazım iş parçacığı sayısının üst sınırıdır.
const MaxMineWorkers = 1024

var (
	errBadMeasure = errors.New("geçersiz hashrate ölçümü parametresi")
	errZeroRound  = errors.New("kazım arka ucunun tur boyu sıfır")
)

// MineBackend nonce aramasını CPU dışında (ör. GPU) yapan arka uçtur. Mine onu yalnızca
// koordinatör parçacığından çağırır; durdurma, uç değişimi ve zaman damgası denetimleri
// turlar arasında aynen sürer. Bulunan her nonce CPU'da yeniden doğrulanır (checkNonce: tek PoW giriş
// noktası); hata ya da doğrulanamayan sonuç arka ucu kalıcı olarak devre dışı bırakır.
//
// Bugünkü tek gerçek arka uç (gpu/opencl.go) eski SHA256d çekirdeğidir ve bu zincirin PoW'u (Autolykos
// v2) için geçerli nonce bulamaz; düğüm onu kurmayı reddeder (main.go). Autolykos v2 arka ucunun
// bağlanması madde 7'nin sonraki adımıdır; tasarım arayüzü değiştirmez (Scan yüksekliği ve ağı
// taşımaz: arka uç yüksekliği başlıktaki alandan okur, ağın tablo parametrelerini kurulurken alır).
type MineBackend interface {
	// Scan başlığı [start, start+count) nonce'larıyla (taşma sarar) dener ve hedefi
	// (büyük-endian, isabet <= hedef) karşılayan bir nonce bulursa döndürür.
	Scan(header [HeaderSize]byte, target [32]byte, start, count uint64) (nonce uint64, found bool, err error)
	// RoundSize bir Scan çağrısındaki nonce sayısıdır (~50–200 ms'lik iş).
	RoundSize() uint64
	// Name loglar içindir.
	Name() string
}

type backendBox struct{ b MineBackend }

// SetMineBackend kazımda CPU yerine kullanılacak arka ucu ayarlar; nil CPU'ya döner.
func (bc *Blockchain) SetMineBackend(b MineBackend) {
	if b == nil {
		bc.mineBackend.Store(nil)
		return
	}
	bc.mineBackend.Store(&backendBox{b})
}

// MineBackendActive arka ucun hâlâ kullanımda olup olmadığını söyler (hata sonrası false).
func (bc *Blockchain) MineBackendActive() bool {
	return bc.mineBackend.Load() != nil
}

// checkNonce nonce'u başlığa yazar ve başlığın p ağında, height yüksekliğindeki iş ispatını tek PoW
// giriş noktasından (checkPoW) denetler; geçerliyse blok kimliğini (başlığın SHA256d özeti) döndürür.
// Kazım arka ucunun bulduğu nonce'a güvenilmez: blok sayılmadan önce buradan geçer. Hata checkPoW'un
// hatasıdır (isabet hedefi karşılamıyorsa ErrInsufficientPoW).
func checkNonce(p *Params, hdr [HeaderSize]byte, height int64, nonce uint64) ([32]byte, error) {
	binary.BigEndian.PutUint64(hdr[:headerNonceSize], nonce)
	if err := checkPoW(p, &hdr, height); err != nil {
		return [32]byte{}, err
	}
	return hashHeader(hdr[:]), nil
}

// MeasureBackendHashrate arka ucu en az d süre boyunca kazımla aynı turlarla çalıştırır ve
// saniyedeki deneme sayısını döndürür.
func MeasureBackendHashrate(be MineBackend, d time.Duration) (float64, error) {
	if be == nil || d <= 0 {
		return 0, errBadMeasure
	}
	count := be.RoundSize()
	if count == 0 {
		return 0, errZeroRound
	}
	var hdr [HeaderSize]byte
	var tgt [32]byte // sıfır hedef: pratikte hiçbir deneme karşılamaz
	var nonce, total uint64
	begin := time.Now()
	// En az bir tur her zaman çalışır (MeasureHashrate ile aynı): arka ucun hatası süreye bağlı olmadan
	// döner ve hiç denemeden "0 hash/sn" raporlanmaz.
	for {
		if _, _, err := be.Scan(hdr, tgt, nonce, count); err != nil {
			return 0, err
		}
		nonce += count
		total += count
		if time.Since(begin) >= d {
			break
		}
	}
	elapsed := time.Since(begin).Seconds()
	if elapsed <= 0 {
		return 0, errBadMeasure
	}
	return float64(total) / elapsed, nil
}

// DefaultMineWorkers varsayılan kazım iş parçacığı sayısıdır: tüm çekirdekler.
func DefaultMineWorkers() int {
	return min(max(runtime.NumCPU(), 1), MaxMineWorkers)
}

// SetMineWorkers kazımda kullanılacak iş parçacığı sayısını ayarlar.
func (bc *Blockchain) SetMineWorkers(n int) error {
	if n < 1 || n > MaxMineWorkers {
		return fmt.Errorf("kazım iş parçacığı sayısı 1 ile %d arasında olmalı: %d", MaxMineWorkers, n)
	}
	bc.mineWorkers.Store(int64(n))
	return nil
}

func (bc *Blockchain) mineWorkerCount() int {
	if n := bc.mineWorkers.Load(); n > 0 {
		return int(n)
	}
	return DefaultMineWorkers()
}

// targetBytes hedefi 32 baytlık büyük-endian diziye çevirir; böylece her denemede big.Int
// kurulmaz. 2^256'yı aşan hedef her özeti karşılar.
func targetBytes(t *big.Int) [32]byte {
	var b [32]byte
	if t.Sign() < 0 {
		return b
	}
	if t.BitLen() > 256 {
		for i := range b {
			b[i] = 0xff
		}
		return b
	}
	t.FillBytes(b[:])
	return b
}

// meetsTargetBytes hashMeetsTarget ile aynı kuraldır (isabet <= hedef), big.Int'siz. Yalnızca kazıcının
// taraması (scanNonces) kullanır; uzlaşma kararını checkPoW verir.
func meetsTargetBytes(h *[32]byte, tgt *[32]byte) bool {
	return bytes.Compare(h[:], tgt[:]) <= 0
}

// scanNonces başlığı p ağında, height yüksekliğinde [start, start+n) nonce'larıyla dener (taşma
// sarar) ve isabeti hedefi karşılayan ilk nonce'u döndürür. İsabet uzlaşmanın kullandığı çekirdekten
// (powHitHeader) gelir. done kurulursa her denemeden önce denetlenir (deneme ~0,3 ms sürer, denetim
// onun yanında bedavadır). tried denenen nonce sayısıdır.
//
// Hata powHitHeader'ın girdi hatasıdır (parametreler, tohum alanının dışındaki yükseklik, başlıktaki
// yükseklik alanı). Nonce'a bağlı değildir: sonraki denemeler de aynı hatayı verirdi, bu yüzden tarama
// ilk hatada durur ve hata çağırana iletilir.
func scanNonces(p *Params, hdr [HeaderSize]byte, height int64, start, n uint64, tgt *[32]byte, done *atomic.Bool) (nonce uint64, ok bool, tried uint64, err error) {
	for i := uint64(0); i < n; i++ {
		if done != nil && done.Load() {
			return 0, false, i, nil
		}
		nonce = start + i
		binary.BigEndian.PutUint64(hdr[:headerNonceSize], nonce)
		hit, herr := powHitHeader(p, &hdr, height)
		if herr != nil {
			return 0, false, i, herr
		}
		if meetsTargetBytes(&hit, tgt) {
			return nonce, true, i + 1, nil
		}
	}
	return 0, false, n, nil
}

// mineRound workers parçacıkla [start, start+workers·chunk) aralığını tarar; her parçacık
// kendi chunk'lık dilimini kendi başlık kopyasıyla dener. Biri bulunca ya da hata alınca diğerleri
// durur ve tüm parçacıklar bitmeden dönülmez. Aynı turda birden çok bulunursa en küçük dilim kazanır.
// Hata (scanNonces'inki: girdi hatası) bulunan nonce'tan önce gelir: girdi hatası her parçacıkta
// aynıdır, bulunan nonce'la birlikte dönmez.
func mineRound(p *Params, hdr [HeaderSize]byte, height int64, start, chunk uint64, workers int, tgt *[32]byte) (uint64, bool, error) {
	if workers <= 1 {
		n, ok, _, err := scanNonces(p, hdr, height, start, chunk, tgt, nil)
		return n, ok, err
	}
	type result struct {
		nonce uint64
		ok    bool
		err   error
	}
	res := make([]result, workers)
	var found atomic.Bool
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			n, ok, _, err := scanNonces(p, hdr, height, start+uint64(w)*chunk, chunk, tgt, &found)
			if ok || err != nil {
				res[w] = result{n, ok, err}
				found.Store(true)
			}
		}(w)
	}
	wg.Wait()
	for _, r := range res {
		if r.err != nil {
			return 0, false, r.err
		}
	}
	for _, r := range res {
		if r.ok {
			return r.nonce, true, nil
		}
	}
	return 0, false, nil
}

// nextRound sonraki turun başlangıç nonce'unu döndürür; 2^64 nonce tükendiyse false.
func nextRound(nonce, round uint64) (uint64, bool) {
	next := nonce + round
	return next, next > nonce
}

// MeasureHashrate workers parçacıkla en az d süre boyunca p ağının iş ispatını kazımla aynı
// turlarla (mineRound: tur başına parçacık başına mineChunk deneme, en yavaş parçacık
// beklenir) dener ve saniyedeki deneme (isabet) sayısını döndürür. Tarama tablosuzdur: sonuç
// işlemcinin tablosuz hızıdır, tabloyu kuran bir kazıcının hızı değildir. Lansmanda açıklanan
// hashrate'in herkesçe yeniden üretilmesi içindir (docs/MAINNET-ONCESI.md madde 6a). p geçersizse
// (nil, PoW dönemi ya da tablo boyu tanımsız) isabetin girdi hatası döner; ölçüm uydurulmaz.
func MeasureHashrate(p *Params, workers int, d time.Duration) (float64, error) {
	if workers < 1 || workers > MaxMineWorkers || d <= 0 {
		return 0, errBadMeasure
	}
	// Sıfır başlık: yükseklik alanı 0'dır, isabet 0 yüksekliğinde hesaplanır.
	var hdr [HeaderSize]byte
	var tgt [32]byte // sıfır hedef: pratikte hiçbir isabet karşılamaz, tur tam çalışır
	per := uint64(mineChunk) * uint64(workers)
	var nonce, total uint64
	begin := time.Now()
	// En az bir tur her zaman çalışır: geçersiz parametrenin hatası süreye (çok kısa d, zamanlayıcı
	// gecikmesi) bağlı olmadan döner ve hiç denemeden "0 hash/sn" raporlanmaz.
	for {
		if _, _, err := mineRound(p, hdr, 0, nonce, mineChunk, workers, &tgt); err != nil {
			return 0, err
		}
		nonce += per
		total += per
		if time.Since(begin) >= d {
			break
		}
	}
	elapsed := time.Since(begin).Seconds()
	if elapsed <= 0 {
		return 0, errBadMeasure
	}
	return float64(total) / elapsed, nil
}
