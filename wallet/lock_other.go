//go:build !linux

package wallet

import (
	"errors"
	"fmt"
	"os"
)

// flockExclusive Linux dışında yoktur (cüzdan yalnızca Linux'ta desteklenir): kilit olmadan send
// ve pending çalışmaz.
func flockExclusive(*os.File) error {
	return fmt.Errorf("bu işletim sisteminde cüzdan dosyası kilidi yok: %w", errors.ErrUnsupported)
}
