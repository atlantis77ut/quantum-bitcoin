//go:build !opencl

package gpu

// Devices OpenCL desteği olmadan derlenmiş ikilide ErrNoOpenCL döndürür.
func Devices() ([]Device, error) { return nil, ErrNoOpenCL }
