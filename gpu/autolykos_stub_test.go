//go:build !opencl

package gpu

import (
	"errors"
	"testing"
)

func TestAutolykosStubReportsNoOpenCL(t *testing.T) {
	if b, err := OpenAutolykos(0, 0); b != nil || !errors.Is(err, ErrNoOpenCL) {
		t.Fatalf("OpenAutolykos: %v %v", b, err)
	}
}
