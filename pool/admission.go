package pool

import (
	"crypto/rand"
	"encoding/binary"
	"math/big"
	"net"
	"time"
)

// Bağlantı yuvaları, IP sınırları ve nonce önekleri. Buradaki her şey Server.mu ile korunur.

const (
	maxConns      = 1000
	maxConnsPerIP = 256 // tek IP arkasındaki çiftlik için geniş

	// IP başına yeni bağlantı hızı. Patlama payı, havuz yeniden açılınca bir çiftliğin bütün kazıcılarının
	// aynı anda bağlanabilmesi içindir.
	connsPerSec = 2.0
	connBurst   = maxConnsPerIP

	// Bir bağlantı maxInvalid geçersiz paydan sonra, geçersizleri geçerlilerinden çoksa kapatılır ve
	// IP'si banPeriod boyunca alınmaz. Süre kısadır: aynı IP'nin arkasında başka kazıcılar olabilir,
	// süre başına maliyet ise birkaç isabettir.
	maxInvalid = 10
	banPeriod  = time.Minute

	// maxPeers hatırlanan IP'lerin sınırıdır; aşılınca bağlantısı olmayanlar unutulur.
	maxPeers = 50_000

	// prefixTries boş önek için rastgele deneme sayısıdır; tükenirse giriş reddedilir.
	prefixTries = 256

	// evictMinAge bağlantı verimi hesaplanırken en kısa süredir: yeni bağlantının ilk payı verimini
	// şişirmesin.
	evictMinAge = time.Minute
)

// peer bir IP'nin (IPv6'da /64) sınır kaydıdır.
type peer struct {
	conns  int
	tokens float64 // yeni bağlantı hakkı
	last   time.Time
	banned time.Time // bu ana kadar alınmaz
}

func (p *peer) refill(now time.Time) {
	p.tokens = min(p.tokens+max(now.Sub(p.last).Seconds(), 0)*connsPerSec, connBurst)
	p.last = now
}

// admit bağlantıya yuva ayırır; sınır doluysa ya da IP yasaklıysa nil döner. Yuvaların hepsi doluysa
// makeRoom'un seçtiği bağlantı kapatılır.
func (s *Server) admit(nc net.Conn) *conn {
	key, group := clientKey(nc.RemoteAddr())
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.peers[key]
	if p == nil {
		if len(s.peers) >= maxPeers {
			for k, old := range s.peers {
				if old.conns == 0 {
					delete(s.peers, k)
				}
			}
		}
		p = &peer{tokens: connBurst, last: now}
		s.peers[key] = p
	}
	p.refill(now)
	if now.Before(p.banned) || p.conns >= maxConnsPerIP || p.tokens < 1 {
		return nil
	}
	p.tokens--
	if len(s.conns) >= maxConns {
		victim := s.makeRoom(group, now)
		if victim == nil {
			return nil
		}
		s.dropLocked(victim)
		victim.close()
	}
	c := &conn{s: s, c: nc, key: key, group: group, out: make(chan []byte, sendQueue), done: make(chan struct{}),
		since: now, lastGood: now, targets: map[string]*big.Int{}, total: new(big.Int)}
	s.conns[c] = struct{}{}
	p.conns++
	s.wg.Add(2)
	return c
}

// makeRoom havuz doluyken kapatılacak bağlantıyı seçer: en çok bağlantısı olan ağ grubunun en az iş yapanı.
// Yeni gelenin grubu ondan belirgin küçük değilse nil döner. Böylece birkaç ağdan bütün yuvaları tutan
// biri başka ağdan gelen kazıcıyı dışarıda bırakamaz.
func (s *Server) makeRoom(group string, now time.Time) *conn {
	sizes := map[string]int{}
	for c := range s.conns {
		sizes[c.group]++
	}
	largest := group
	for g, n := range sizes {
		if n > sizes[largest] {
			largest = g
		}
	}
	if sizes[largest] <= sizes[group]+1 {
		return nil
	}
	var victim *conn
	var least float64
	for c := range s.conns {
		if c.group != largest {
			continue
		}
		c.mu.Lock()
		total, _ := new(big.Float).SetInt(c.total).Float64()
		c.mu.Unlock()
		if rate := total / max(now.Sub(c.since), evictMinAge).Seconds(); victim == nil || rate < least {
			victim, least = c, rate
		}
	}
	return victim
}

func (s *Server) release(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropLocked(c)
}

// dropLocked bağlantının yuvasını bırakır; ikinci çağrı etkisizdir. Öneki süren işlerde yeniden verilmez.
func (s *Server) dropLocked(c *conn) {
	if _, ok := s.conns[c]; !ok {
		return
	}
	delete(s.conns, c)
	if p := s.peers[c.key]; p != nil {
		p.conns--
	}
	if s.prefixes[c.prefix] == c {
		delete(s.prefixes, c.prefix)
		for _, w := range s.works {
			w.used[c.prefix] = struct{}{}
		}
	}
}

// assignPrefix bağlantıya nonce önekini verir; boş önek bulunamazsa ya da bağlantı bırakılmışsa false
// döner. Kazıcı bulduğu nonce'un hedefini sonradan seçebilirse yaptığından çok iş yazdırır. Girişteki
// ucun hedefi bu yüzden sabittir (shareWork); önek de girişte ve rastgele verilir, süren bir işte
// daha önce kullanılmışsa verilmez: aynı aralık ikinci bir hedefle satılamaz.
func (s *Server) assignPrefix(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.conns[c]; !ok {
		return false
	}
next:
	for i := 0; i < prefixTries; i++ {
		p := s.randPrefix()
		if s.prefixes[p] != nil {
			continue
		}
		for _, w := range s.works {
			if _, used := w.used[p]; used {
				continue next
			}
		}
		c.prefix, s.prefixes[p] = p, c
		c.work = s.firstShare
		if s.cur.block != nil { // iş yokken (duraklama, açılış) giren, ilk ucu dışarıdan biliyor olabilir
			c.tip = s.tip
		}
		return true
	}
	return false
}

func randomPrefix() uint16 {
	var raw [2]byte
	rand.Read(raw[:]) // hata döndürmez (Go 1.24+): rastgelelik yoksa süreç durur
	return binary.BigEndian.Uint16(raw[:])
}

func (s *Server) ban(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.peers[key]; p != nil {
		p.banned = time.Now().Add(banPeriod)
	}
}

// forgetPeers bağlantısı, yasağı ve harcanmış hakkı kalmayan IP'leri siler.
func (s *Server) forgetPeers(now time.Time) {
	for k, p := range s.peers {
		if p.refill(now); p.conns == 0 && p.tokens >= connBurst && !now.Before(p.banned) {
			delete(s.peers, k)
		}
	}
}

// clientKey bağlantının sınır anahtarı ile ağ grubudur: IPv4'te adres ve /24, IPv6'da /64 ve /48.
func clientKey(a net.Addr) (key, group string) {
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String(), a.String()
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return host, host
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String(), v4.Mask(net.CIDRMask(24, 32)).String() + "/24"
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64", ip.Mask(net.CIDRMask(48, 128)).String() + "/48"
}
