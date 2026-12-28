package gpu

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"quantum-bitcoin/core"
)

// Asılı kart bekçisinin sınamaları (miner.go, guard): dönmeyen çağrı günlüğe bir kez yazılır ve Close
// beklemez; süresi içinde dönen çağrılar, ne kadar çok olurlarsa olsunlar, hiçbir şey yazmaz.

const stallLine = `"level":"ERROR","msg":"kazım arka ucu yanıt vermiyor; `

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// captureStalls varsayılan günlüğü düğümünki gibi JSON'a ve süre sınırını limit'e çevirir.
func captureStalls(t *testing.T, limit time.Duration) *syncBuffer {
	t.Helper()
	log, old, oldLimit := &syncBuffer{}, slog.Default(), stallTimeout
	slog.SetDefault(slog.New(slog.NewJSONHandler(log, nil)))
	stallTimeout = limit
	t.Cleanup(func() {
		slog.SetDefault(old)
		stallTimeout = oldLimit
	})
	return log
}

// hangingAutolykos kanalı kurulu çağrıda kanal kapanana kadar döner gibi yapmaz; delay her çağrıyı
// geciktirir.
type hangingAutolykos struct {
	fakeAutolykos
	hangSet, hangScan chan struct{}
	delay             time.Duration
}

func (h *hangingAutolykos) SetTable(t AutolykosTable) error {
	time.Sleep(h.delay)
	if h.hangSet != nil {
		<-h.hangSet
	}
	return h.fakeAutolykos.SetTable(t)
}

func (h *hangingAutolykos) Scan([core.AutolykosMsgSize]byte, [32]byte, uint64, uint64) (uint64, [32]byte, bool, error) {
	time.Sleep(h.delay)
	if h.hangScan != nil {
		<-h.hangScan
	}
	return 0, [32]byte{}, false, nil
}

func waitStall(t *testing.T, log *syncBuffer, op string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !strings.Contains(log.String(), stallLine); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("asılı %s günlüğe yazılmadı: %q", op, log.String())
		}
	}
	if !strings.Contains(log.String(), `"islem":"`+op+`"`) {
		t.Fatalf("işlem %q değil: %s", op, log.String())
	}
}

func TestStalledScanIsLoggedAndCloseDoesNotWait(t *testing.T) {
	p := core.RegtestParams
	be := &hangingAutolykos{}
	m, err := NewMiner(p, be, 1)
	if err != nil {
		t.Fatal(err)
	}
	log := captureStalls(t, 20*time.Millisecond)
	release := make(chan struct{})
	be.hangScan = release
	done := make(chan error, 1)
	go func() {
		_, _, err := m.Scan(headerAt(1), [32]byte{}, 0, 1)
		done <- err
	}()
	waitStall(t, log, "tarama")
	time.Sleep(60 * time.Millisecond)
	if n := strings.Count(log.String(), stallLine); n != 1 {
		t.Fatalf("satır %d kez yazıldı", n)
	}
	if err := m.Close(); !errors.Is(err, errStalled) || be.closed {
		t.Fatalf("asılı aygıtta Close: err %v, kapatıldı %v", err, be.closed)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Çağrı döndüyse aygıt yeniden bırakılabilir.
	if err := m.Close(); err != nil || !be.closed {
		t.Fatalf("dönen çağrıdan sonra Close: err %v, kapatıldı %v", err, be.closed)
	}
}

func TestStalledTableBuildIsLogged(t *testing.T) {
	log := captureStalls(t, 20*time.Millisecond)
	release := make(chan struct{})
	be := &hangingAutolykos{hangSet: release}
	done := make(chan error, 1)
	go func() {
		_, err := NewMiner(core.RegtestParams, be, 1)
		done <- err
	}()
	waitStall(t, log, "tablo kurma")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Sınır tek çağrınındır: yavaş ama dönen tablo kurulumu ve toplamı sınırı kat kat aşan taramalar (uzun
// blok aralığı) alarm vermez; çağrı yokken de (kazım beklerken) süre işlemez.
func TestSlowButReturningCallsAreNotStalls(t *testing.T) {
	log := captureStalls(t, 250*time.Millisecond)
	be := &hangingAutolykos{delay: 30 * time.Millisecond}
	m, err := NewMiner(core.RegtestParams, be, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if _, _, err := m.Scan(headerAt(1), [32]byte{}, 0, 1); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(400 * time.Millisecond)
	if s := log.String(); strings.Contains(s, stallLine) {
		t.Fatalf("yanlış alarm: %s", s)
	}
}
