package gpu

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"quantum-bitcoin/core"
)

// Düğüme bağlanan GPU kazıcısı (docs/MAINNET-ONCESI.md madde 7, B). core.MineBackend yüksekliği ve ağı
// taşımaz: bu yüz ağın tablo parametrelerini (N, dönem, zincirin M'si) kurulurken alır, her taramada
// yüksekliği başlıktaki alandan okur ve msg ile tablo tohumunu uzlaşmanın fonksiyonlarından türetir
// (core.PowJob). Tablo dönem değişince yeniden kurulur; kurma süresi o turun süresine eklenir (N = 2^26'da
// GTX 1050 Ti'de ~9 sn, günde bir kez): durdurma ve uç değişimi o turda kurma kadar gecikir.
//
// Bulunan nonce'a burada da güvenilmez: AutolykosBackend isabeti konakta yeniden hesaplar, core onu
// blok saymadan önce tek PoW giriş noktasından (checkPoW, doğrulanmış yükseklikle) geçirir. Hata ya da
// doğrulanamayan sonuç kazımda arka ucu kalıcı olarak devre dışı bırakır ve kazım işlemciyle sürer
// (core/mining.go); genesis kazımında işlemciye dönülmez (core/launchmine.go).

var errMinerParams = errors.New("GPU kazıcısı için geçersiz ağ parametreleri")

// errStalled aygıt çağrısı dönmediği için Close'un aygıta dokunmadığını söyler.
var errStalled = errors.New("GPU kazıcısı yanıt vermiyor; aygıt bırakılmadı")

// stallTimeout bir aygıt çağrısının (açma, tablo kurma, tarama) asılı sayılmadan önceki en uzun
// süresidir (testler küçültür). Tarama turu ~50–200 ms, tablo kurma N = 2^26'da saniyeler sürer.
var stallTimeout = 5 * time.Minute

// guard call'u çalıştırır; call stallTimeout içinde dönmezse bir kez hata satırı yazar ve dönene kadar
// stuck'ı kurar. Çağrı kesilemez (cgo): süreci kazan makinedeki izleyici yeniden başlatır
// (deploy/testnet/qbtc-gpu-izle.sh, bu satırın metnini arar). Süren çağrı yoksa, ör. kazım beklerken
// ya da adres boşken, satır yazılmaz.
func guard(stuck *atomic.Bool, device, op string, call func()) {
	var mu sync.Mutex
	done := false
	limit := stallTimeout
	timer := time.AfterFunc(limit, func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		stuck.Store(true)
		slog.Error("kazım arka ucu yanıt vermiyor; ekran kartı asılmış olabilir", "arka_uc", device, "islem", op, "sinir_sn", limit.Seconds())
	})
	defer func() {
		timer.Stop()
		mu.Lock()
		defer mu.Unlock()
		done = true
		stuck.Store(false)
	}()
	call()
}

// Open device'taki Autolykos v2 kazıcısını açar, p ağının height yüksekliğinin dönemindeki tabloyu
// kurar ve onu düğümün kazımına bağlanacak yüze sarar. batch bir Scan çağrısının nonce sayısıdır; 0 ise
// her tablo kurulduktan sonra ölçülerek seçilir (OpenAutolykos). height ilk tablonun yüksekliğidir:
// ölçüm ve genesis için 0 (ölçüm sıfır başlıkla tarar), kazım için ucun bir üstü. Tablo kurulamazsa
// (ör. aygıta sığmıyor) aygıt kapatılır ve hata döner: düğüm açılışta durur, kazımda sessizce işlemciye
// düşmez.
func Open(p *core.Params, device int, batch uint64, height int64) (Backend, error) {
	if _, err := minerSeed(p, height); err != nil {
		return nil, err
	}
	var be AutolykosBackend
	var err error
	guard(new(atomic.Bool), fmt.Sprintf("OpenCL aygıtı %d", device), "açma", func() {
		be, err = OpenAutolykos(device, batch)
	})
	if err != nil {
		return nil, err
	}
	m, err := NewMiner(p, be, height)
	if err != nil {
		be.Close()
		return nil, err
	}
	return m, nil
}

// NewMiner be'yi p ağının kazımına bağlar ve height yüksekliğinin dönemindeki tabloyu kurar. Hata
// dönerse be kapatılmaz (çağıranındır).
func NewMiner(p *core.Params, be AutolykosBackend, height int64) (Backend, error) {
	if be == nil {
		return nil, fmt.Errorf("%w: arka uç yok", errMinerParams)
	}
	seed, err := minerSeed(p, height)
	if err != nil {
		return nil, err
	}
	m := &miner{p: p, be: be, n: p.PowTableSize, m: core.PowM()}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.tableLocked(seed); err != nil {
		return nil, err
	}
	return m, nil
}

// minerSeed ağın kazıma uygun olduğunu denetler ve height yüksekliğinin tablo tohumunu döndürür.
func minerSeed(p *core.Params, height int64) ([]byte, error) {
	if p == nil {
		return nil, fmt.Errorf("%w: ağ yok", errMinerParams)
	}
	if p.PowTableSize == 0 || p.PowTableSize > core.AutolykosMaxN {
		return nil, fmt.Errorf("%w: %s tablo boyu %d", errMinerParams, p.Name, p.PowTableSize)
	}
	seed, err := p.PowSeed(height)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errMinerParams, err)
	}
	return seed, nil
}

// miner AutolykosBackend'i core.MineBackend olarak sunar. n ve m tablonun ağa bağlı kimliğidir (N,
// zincirin M'si); seed kurulu tablonun tohumudur, have false ise kurulu tablo bilinmiyor demektir (ilk
// kurma ya da başarısız kurma sonrası). mu tabloyu ve taramayı sıralar.
type miner struct {
	mu   sync.Mutex
	p    *core.Params
	be   AutolykosBackend
	n    uint32
	m    []byte
	seed [core.AutolykosHeightSize]byte
	have bool
	// stuck süren bir aygıt çağrısının stallTimeout'u aştığını söyler; mu o çağrıda tutulduğu için
	// kilitsiz okunur.
	stuck atomic.Bool
}

// tableLocked tohumu seed olan tabloyu kurar; kurulu tablo bu tohumdaysa bir şey yapmaz. Kurma
// başarısız olursa kurulu tablo bilinmiyor sayılır: sonraki tarama yeniden kurmayı dener, hiçbir
// tarama eski tabloyla yapılmaz.
func (m *miner) tableLocked(seed []byte) error {
	if m.have && bytes.Equal(m.seed[:], seed) {
		return nil
	}
	t := AutolykosTable{N: m.n, M: m.m}
	if len(seed) != len(t.H) {
		return fmt.Errorf("%w: tohum %d bayt", ErrAutolykosTable, len(seed))
	}
	copy(t.H[:], seed)
	m.have = false
	var err error
	guard(&m.stuck, m.be.Name(), "tablo kurma", func() { err = m.be.SetTable(t) })
	if err != nil {
		return fmt.Errorf("Autolykos tablosu kurulamadı (N %d, tohum %x): %w", t.N, t.H, err)
	}
	m.seed, m.have = t.H, true
	return nil
}

// Scan core.MineBackend'i uygular: msg ve tohum başlıktan (core.PowJob), tablo gerekirse yeniden
// kurulur, tarama AutolykosBackend'e verilir. Girdi ya da tablo hatası taramadan önce döner.
func (m *miner) Scan(hdr [core.HeaderSize]byte, target [32]byte, start, count uint64) (uint64, bool, error) {
	msg, seed, err := core.PowJob(m.p, &hdr)
	if err != nil {
		return 0, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.tableLocked(seed); err != nil {
		return 0, false, err
	}
	var nonce uint64
	var found bool
	guard(&m.stuck, m.be.Name(), "tarama", func() { nonce, _, found, err = m.be.Scan(msg, target, start, count) })
	if err != nil || !found {
		return 0, false, err
	}
	return nonce, true, nil
}

// RoundSize bir taramanın nonce sayısıdır (tablo kurulduktan sonra bilinir; NewMiner kurar).
func (m *miner) RoundSize() uint64 { return m.be.RoundSize() }

// Name loglar içindir.
func (m *miner) Name() string { return m.be.Name() }

// Close aygıtı bırakır. Aygıt çağrısı asılıysa beklemez: arka ucun kilidi o çağrıdadır, düğümün
// kapanışı burada takılıp veritabanını kapatamadan SIGKILL yerdi. Aygıtı süreç çıkışı bırakır.
func (m *miner) Close() error {
	if m.stuck.Load() {
		return errStalled
	}
	return m.be.Close()
}
