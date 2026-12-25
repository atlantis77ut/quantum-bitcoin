package explorer

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Düğümün HTTP API'si istemci IP'si başına saniyede 10 jeton, en çok 20 ani jeton verir; /block ve
// /transaction, blok düğümün önbelleğinde değilse 1 + 5 jeton harcar (network/api.go,
// network/readgate.go). Gezginin bütün ziyaretçileri düğüme tek IP'den gider. Aşağıdaki iki bütçe
// birlikte düğümün verdiğinin altında kalır; artan pay aynı bilgisayardaki cüzdan gibi istemcilerindir.
// Uç bütçesi ayrıdır: eski bloklarda dolaşan bir ziyaretçi seli ana sayfayı, durum sayfasını ve alarm
// uyarısını düşüremez.
const (
	tipRate   = 2.0
	tipBurst  = 4.0
	pageRate  = 6.0
	pageBurst = 14.0

	costLight = 1.0 // başlık, bakiye, geçmiş, ağ durumu
	costBody  = 6.0 // blok gövdesi okutan istek (en pahalı hâliyle)

	// maxBudgetWait bir isteğin bütçede bekleyebileceği en uzun süredir; sırası daha geç gelecek
	// istek hiç beklemeden errBusy alır. Bekleyen istek sayısını da bu sınırlar.
	maxBudgetWait = 3 * time.Second

	// fetchTimeout bütçe beklemesi dahil bir düğüm okumasının süresidir.
	fetchTimeout = maxBudgetWait + nodeTimeout

	maxCacheEntries = 512
)

// budget jeton kovasıdır: rate hızla dolar, en çok burst birikir. Borçlanabilir; borç bekleme süresidir.
type budget struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
	now    func() time.Time
}

func newBudget(rate, burst float64, now func() time.Time) *budget {
	return &budget{rate: rate, burst: burst, tokens: burst, last: now(), now: now}
}

// reserve cost jeton ayırır ve isteğin ne kadar bekleyeceğini söyler. Bekleme maxBudgetWait'i
// aşacaksa jeton harcamadan false döner.
func (b *budget) reserve(cost float64) (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if d := now.Sub(b.last); d > 0 {
		b.tokens = min(b.burst, b.tokens+d.Seconds()*b.rate)
		b.last = now
	}
	left := b.tokens - cost
	if left >= 0 {
		b.tokens = left
		return 0, true
	}
	wait := time.Duration(-left / b.rate * float64(time.Second))
	if wait > maxBudgetWait {
		return 0, false
	}
	b.tokens = left
	return wait, true
}

// wait cost jeton ayırıp sırası gelene kadar bekler.
func (b *budget) wait(ctx context.Context, cost float64) error {
	d, ok := b.reserve(cost)
	if !ok {
		return errBudget
	}
	if d == 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cache düğümden okunan ve denetlenmiş değerleri kısa süre saklar. Aynı anahtarı aynı anda isteyen
// ziyaretçiler tek okumayı paylaşır. Özetiyle okunan blok bile süresiz saklanmaz: onay sayısı ve
// bloğun ana zincirde olup olmadığı değişir. Bulunamadı yanıtı da saklanır; öteki hatalar saklanmaz.
// Saklanan değerler paylaşılır, değiştirilmemelidir.
type cache struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   *list.List // başta en son kullanılan
	max     int
	now     func() time.Time
}

type cacheEntry struct {
	key     string
	done    chan struct{} // okuma bitince kapanır; value, err ve expires ondan sonra okunur
	value   any
	err     error
	expires time.Time
}

func newCache(size int, now func() time.Time) *cache {
	return &cache{entries: map[string]*list.Element{}, order: list.New(), max: size, now: now}
}

// fresh girdinin kullanılabilir olduğunu söyler: okunuyor ya da süresi dolmamış.
func (c *cache) fresh(e *cacheEntry) bool {
	select {
	case <-e.done:
		return c.now().Before(e.expires)
	default:
		return true
	}
}

// do anahtarın değerini saklananlardan ya da fetch ile döndürür. fetch çağıranın isteğinden bağımsız
// sürer: ziyaretçinin bağlantıyı koparması aynı okumayı bekleyen ötekileri düşürmez.
func (c *cache) do(ctx context.Context, key string, ttl time.Duration, fetch func(context.Context) (any, error)) (any, error) {
	c.mu.Lock()
	var e *cacheEntry
	if el, ok := c.entries[key]; ok {
		if old := el.Value.(*cacheEntry); c.fresh(old) {
			e = old
			c.order.MoveToFront(el)
		} else {
			c.removeLocked(el)
		}
	}
	if e == nil {
		e = &cacheEntry{key: key, done: make(chan struct{})}
		c.entries[key] = c.order.PushFront(e)
		for c.order.Len() > c.max {
			c.removeLocked(c.order.Back())
		}
		go c.fill(e, ttl, fetch)
	}
	c.mu.Unlock()

	select {
	case <-e.done:
		return e.value, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *cache) fill(e *cacheEntry, ttl time.Duration, fetch func(context.Context) (any, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	value, err := safely(ctx, fetch)

	c.mu.Lock()
	defer c.mu.Unlock()
	e.value, e.err, e.expires = value, err, c.now().Add(ttl)
	close(e.done)
	if err != nil && !errors.Is(err, errNotFound) {
		if el, ok := c.entries[e.key]; ok && el.Value.(*cacheEntry) == e {
			c.removeLocked(el)
		}
	}
}

// safely fetch'teki bir paniği hataya çevirir: okuma, net/http'nin panik yakaladığı istek
// goroutine'inde değil kendi goroutine'inde koşar ve yakalanmayan panik süreci kapatırdı.
func safely(ctx context.Context, fetch func(context.Context) (any, error)) (value any, err error) {
	defer func() {
		if r := recover(); r != nil {
			value, err = nil, fmt.Errorf("okuma sırasında panik: %v", r)
		}
	}()
	return fetch(ctx)
}

func (c *cache) removeLocked(el *list.Element) {
	c.order.Remove(el)
	delete(c.entries, el.Value.(*cacheEntry).key)
}
