//go:build !opencl

package gpu

// OpenAutolykos OpenCL desteği olmadan derlenmiş ikilide ErrNoOpenCL döndürür.
func OpenAutolykos(device int, batch uint64) (AutolykosBackend, error) { return nil, ErrNoOpenCL }
