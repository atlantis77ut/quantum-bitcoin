//go:build !linux

package main

import (
	"errors"
	"fmt"
	"time"
)

// ttyQueue Linux dışında yoktur (cüzdan yalnızca Linux'ta desteklenir): terminalin girdi kuyruğu
// denetlenemediği için ödeme bağlantısı terminalden sorulmaz ve okunmaz (send -uri -).
type ttyQueue int

var errNoQueue = fmt.Errorf("bu işletim sisteminde terminalin girdi kuyruğu denetlenemiyor: %w", errors.ErrUnsupported)

func (ttyQueue) mute() (int, func() error, error) {
	return -1, nil, errNoQueue
}

func (ttyQueue) raw() (func() error, error) {
	return nil, errNoQueue
}

func (ttyQueue) discard(time.Duration, int) (int, bool, bool, error) {
	return 0, false, false, errNoQueue
}

// interrupt yalnızca susturulmuş terminalde kesilen komut için çağrılır; burada terminal susturulamaz.
func interrupt(int) {}
