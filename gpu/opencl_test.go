//go:build opencl

package gpu

import (
	"os"
	"strconv"
	"testing"
)

// testDevice sınanacak aygıttır: QBTC_GPU_DEVICE ya da 0.
func testDevice(t *testing.T) int {
	t.Helper()
	s := os.Getenv("QBTC_GPU_DEVICE")
	if s == "" {
		return 0
	}
	d, err := strconv.Atoi(s)
	if err != nil || d < 0 {
		t.Fatalf("geçersiz QBTC_GPU_DEVICE: %q", s)
	}
	return d
}

// requireDevices sistemdeki OpenCL aygıtlarını döndürür. CI'da (QBTC_REQUIRE_OPENCL) aygıt yoksa test
// başarısız olur; yerelde atlanır.
func requireDevices(t *testing.T) []Device {
	t.Helper()
	devs, err := Devices()
	if err != nil || len(devs) == 0 {
		if os.Getenv("QBTC_REQUIRE_OPENCL") != "" {
			t.Fatalf("OpenCL aygıtı yok: %v", err)
		}
		t.Skipf("OpenCL aygıtı yok: %v", err)
	}
	return devs
}

// decrement 32 baytlık büyük-endian sayıdan bir çıkarır; sayı sıfırsa false.
func decrement(b [32]byte) ([32]byte, bool) {
	for i := 31; i >= 0; i-- {
		if b[i] > 0 {
			b[i]--
			return b, true
		}
		b[i] = 0xff
	}
	return b, false
}

// Devices her aygıt için türü ve sürüm bilgisini doldurur (ölçüm raporunun girdisi).
func TestDevicesInfo(t *testing.T) {
	for _, d := range requireDevices(t) {
		switch d.Type {
		case TypeGPU, TypeCPU, TypeAccelerator, TypeOther:
		default:
			t.Fatalf("aygıt %d: bilinmeyen tür %q", d.Index, d.Type)
		}
		for _, v := range []string{d.Name, d.Platform, d.Driver, d.DeviceVersion, d.PlatformVersion} {
			if v == "" || v == "?" {
				t.Fatalf("aygıt %d: eksik bilgi %+v", d.Index, d)
			}
		}
		t.Logf("%+v", d)
	}
	if len(KernelSHA256()) != 64 {
		t.Fatal("çekirdek özeti 64 hex değil")
	}
}
