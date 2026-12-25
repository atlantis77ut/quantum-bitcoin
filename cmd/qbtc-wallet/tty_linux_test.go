//go:build linux

package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// openPTY bir sahte terminal çifti açar: uç (slave) komutun standart girdisi olur, ana uca (master)
// yazılan satır klavyeden yazılmış gibi okunur. Sahte terminal açılamayan ortamda sınama atlanır.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("sahte terminal açılamadı: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	// Ucun kilidi açılır ve numarası okunur (unlockpt, ptsname).
	var unlock, number int32
	for _, call := range []struct {
		request uintptr
		arg     *int32
	}{{syscall.TIOCSPTLCK, &unlock}, {syscall.TIOCGPTN, &number}} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), call.request, uintptr(unsafe.Pointer(call.arg))); errno != 0 {
			t.Skipf("sahte terminal açılamadı: %v", errno)
		}
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("sahte terminal açılamadı: %v", err)
	}
	t.Cleanup(func() { slave.Close() })
	return master, slave
}

// Öteki sınamalar terminali bir tanıtıcı sayısıyla taklit eder (fakeTTY). Komutun gerçek girişi (run)
// standart girdisinin terminal olduğunu kendisi anlar: girdi bir terminalse (burada sahte terminal)
// review orada yazılan "incelendi" ile işaretler. Terminal olmayan girdiyi TestReviewNeedsTerminal sınar.
func TestReviewOnTerminal(t *testing.T) {
	master, slave := openPTY(t)
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	w.pay(n, to, "3", miner)
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1)).unsigned(t)
	if _, err := master.WriteString("incelendi\n"); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := run([]string{"review", "-wallet", w.path, "-to", to, "-amount", "3"}, slave, &out, &errb)
	if code != exitOK || !strings.Contains(errb.String(), reviewPrompt) || !strings.Contains(out.String(), "İşaretlendi: 1 ödeme gözden geçirildi sayılır.") {
		t.Fatalf("terminalden yanıtlanan review: çıkış kodu %d\n--- stdout\n%s--- stderr\n%s", code, out.String(), errb.String())
	}
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
}
