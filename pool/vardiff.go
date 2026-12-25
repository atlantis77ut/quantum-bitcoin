package pool

import (
	"math/big"
	"time"
)

// Pay zorluğu her bağlantı için ayrıdır ve bağlantı yaklaşık shareInterval'de bir pay verecek biçimde
// ayarlanır: her payın doğrulanması havuza bir tablosuz isabet (~0,3 ms) harcatır.
const (
	shareInterval = 10 * time.Second

	// firstShareWork girişteki ucun sabit pay zorluğudur (shareWork); ipucuna bakmaz. Hızlı kart saniyede
	// birkaç pay bulur, yavaş işlemci o uçta hiç bulmayabilir: beklenen kredi ikisinde de yapılan iştir.
	firstShareWork = 1 << 24
	// defaultShareWork hashrate ipucu vermeyen kazıcının giriş ucundan sonraki pay zorluğudur (beklenen deneme sayısı).
	defaultShareWork = 1 << 20
	// minShareWork en kolay paydır: çok kolay pay, geçerli paylarla doğrulama yükü bindirmenin yoludur.
	minShareWork = 1 << 16

	retargetWindow = 30 * time.Second
	retargetShares = 12
	maxRetarget    = 4.0 // bir adımda en çok bu kat değişir

	maxHashrateHint = 1e18
)

// vardiff bir bağlantının pay zorluğudur. Yalnızca uç değişince uygulanır (shareWork).
type vardiff struct {
	work   float64
	least  float64 // en kolay zorluk
	since  time.Time
	shares int     // since'ten beri geçerli paylar
	done   float64 // o payların toplam işi: paylar farklı zorlukta olabilir
}

func newVardiff(hashrate, least float64, now time.Time) vardiff {
	v := vardiff{work: defaultShareWork, least: least, since: now}
	if hashrate > 0 && hashrate <= maxHashrateHint {
		v.work = hashrate * shareInterval.Seconds()
	}
	v.work = max(v.work, least)
	return v
}

// count geçerli bir payı sayar.
func (v *vardiff) count(credit *big.Int) {
	work, _ := new(big.Float).SetInt(credit).Float64()
	v.shares++
	v.done += work
}

// next yeni verilecek işin zorluğudur. Pencere dolmadıysa ve yeterli pay yoksa zorluk değişmez.
func (v *vardiff) next(now time.Time) float64 {
	elapsed := now.Sub(v.since)
	if elapsed <= 0 || (elapsed < retargetWindow && v.shares < retargetShares) {
		return v.work
	}
	ratio := v.done * shareInterval.Seconds() / elapsed.Seconds() / v.work
	ratio = min(max(ratio, 1/maxRetarget), maxRetarget)
	if ratio < 0.5 || ratio > 2 {
		v.work = max(v.work*ratio, v.least)
	}
	v.since, v.shares, v.done = now, 0, 0
	return v.work
}
