//go:build linux

package wallet

import (
	"errors"
	"os"
	"syscall"
)

// flockExclusive f'ye beklemeyen, dışlayıcı bir flock kilidi koyar; kilit başka bir açık dosya
// tanımındaysa (başka süreç ya da aynı süreçte ikinci bir açılış) errWouldBlock döner.
func flockExclusive(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			return errWouldBlock
		default:
			return err
		}
	}
}
