//go:build linux

package wallet

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Kilit dosyanın açık tanıtıcısına bağlıdır (flock): aynı süreçteki ikinci bir Lock çağrısı, başka
// bir sürecin çağrısı gibi dışarıda kalır.
func TestLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cuzdan.json")
	content := []byte("cüzdan dosyası")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}

	l, err := Lock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(path, 0); !errors.Is(err, ErrLocked) {
		t.Fatalf("kilitliyken ikinci kilit: %v", err)
	}
	// Bekleme süresi dolana kadar denenir.
	start := time.Now()
	if _, err := Lock(path, 250*time.Millisecond); !errors.Is(err, ErrLocked) || time.Since(start) < 250*time.Millisecond {
		t.Fatalf("beklemeli ikinci kilit: %v (%s sonra)", err, time.Since(start))
	}
	// Aynı dosyaya başka bir yoldan erişen de aynı kilidi görür.
	soft, hard := filepath.Join(dir, "bag.json"), filepath.Join(dir, "sabit-bag.json")
	if err := os.Symlink(path, soft); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, hard); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{soft, hard} {
		if _, err := Lock(other, 0); !errors.Is(err, ErrLocked) {
			t.Fatalf("%s üzerinden ikinci kilit: %v", filepath.Base(other), err)
		}
	}
	// Dosyanın kopyası ayrı bir dosyadır: kilidi görmez.
	twin := filepath.Join(dir, "kopya.json")
	if err := os.WriteFile(twin, content, 0o600); err != nil {
		t.Fatal(err)
	}
	lt, err := Lock(twin, 0)
	if err != nil {
		t.Fatalf("kopyanın kilidi: %v", err)
	}
	lt.Unlock()

	// Kilit bırakılınca bekleyen alır.
	released := make(chan struct{})
	go func() {
		time.Sleep(150 * time.Millisecond)
		l.Unlock()
		close(released)
	}()
	l2, err := Lock(path, 10*time.Second)
	if err != nil {
		t.Fatalf("bırakılan kilidi beklemek: %v", err)
	}
	<-released
	// Unlock yinelenebilir; nil kilitte bir şey yapmaz.
	l.Unlock()
	l2.Unlock()
	l2.Unlock()
	var none *FileLock
	none.Unlock()
	if l3, err := Lock(path, 0); err != nil {
		t.Fatalf("bırakılan kilit yeniden alınamadı: %v", err)
	} else {
		l3.Unlock()
	}

	// Kilit dosyanın içeriğine dokunmaz ve geride dosya bırakmaz.
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("kilitlenen dosyanın içeriği değişti: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 4 {
		t.Fatalf("dizinde beklenmeyen dosyalar: %v, %v", entries, err)
	}

	// Salt okunur dosya da kilitlenir.
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	lr, err := Lock(path, 0)
	if err != nil {
		t.Fatalf("salt okunur dosyanın kilidi: %v", err)
	}
	if _, err := Lock(path, 0); !errors.Is(err, ErrLocked) {
		t.Fatalf("salt okunur dosyada ikinci kilit: %v", err)
	}
	lr.Unlock()

	// Olmayan dosya ve düzenli olmayan dosya kilitlenmez.
	if _, err := Lock(filepath.Join(dir, "yok.json"), 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("olmayan dosya: %v", err)
	}
	if _, err := Lock(dir, 0); !errors.Is(err, ErrBadFile) {
		t.Fatalf("dizin: %v", err)
	}
}
