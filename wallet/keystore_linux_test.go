//go:build linux

package wallet

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"

	"quantum-bitcoin/core"
)

// Yazanı olmayan bir boru (FIFO) açılmadan reddedilir: açmak süresiz beklerdi ve komut hata
// vermeden asılı kalırdı.
func TestReadFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "boru")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(fifo); !errors.Is(err, ErrBadFile) {
		t.Fatalf("cüzdan dosyası yerine boru: %v", err)
	}
	k := testKey(t, "regtest")
	if pend, err := LoadPending(fifo, testHeader(k), core.RegtestParams); !errors.Is(err, ErrBadPending) || pend != nil {
		t.Fatalf("bekleyen işlem kaydı yerine boru: %v", err)
	}
}
