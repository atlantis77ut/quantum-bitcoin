// Package gpu KuantBTC'nin iş ispatı (Autolykos v2, zincirin kendi sabitleriyle) için OpenCL 1.2
// referans kazıcısıdır (docs/MAINNET-ONCESI.md madde 7).
//
// Varsayılan derlemede yalnızca saplama vardır (ErrNoOpenCL); OpenCL desteği `-tags opencl`
// ile derlenir ve sistemde OpenCL ICD yükleyicisi ile bir sürücü gerektirir (Linux:
// ocl-icd-libopencl1 + üretici sürücüsü ya da pocl).
//
// Katmanlar: çekirdek gpu/autolykos.cl'dir (tabloyu kurar, nonce tarar); AutolykosBackend onu msg,
// hedef ve tablo kimliğiyle sürer (autolykos_opencl.go) ve bulduğu isabeti konakta
// core.AutolykosV2Hit ile yeniden hesaplar. Düğüme bağlanan yüz Open'ın döndürdüğü Backend'dir
// (miner.go): core.MineBackend'i uygular, msg'yi ve tablo tohumunu başlıktan türetir (core.PowJob) ve
// dönem değişince tabloyu yeniden kurar. Bulduğu her nonce core tarafından tek PoW giriş noktasından
// (checkPoW) yeniden doğrulanır.
package gpu

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"quantum-bitcoin/core"
)

// KernelSHA256 kazıcının kullandığı çekirdek kaynağının (gpu/autolykos.cl) SHA-256'sıdır; ölçüm
// raporunda ve lansman kaydında commit'in yanında yer alır.
func KernelSHA256() string {
	s := sha256.Sum256([]byte(autolykosKernelSource))
	return hex.EncodeToString(s[:])
}

// ErrNoOpenCL ikili OpenCL desteği olmadan derlendiğinde döner.
var ErrNoOpenCL = errors.New("OpenCL desteği olmadan derlendi; -tags opencl ile derleyin")

// Bir Scan çağrısının (tek çekirdek başlatmasının) nonce sınırları.
const (
	MinBatch = 1 << 10
	MaxBatch = 1 << 30
)

// Device türleri (CL_DEVICE_TYPE).
const (
	TypeGPU         = "GPU"
	TypeCPU         = "CPU"
	TypeAccelerator = "ACCELERATOR"
	TypeOther       = "OTHER"
)

// Device bir OpenCL aygıtıdır; Index -gpu-device bayrağına verilir. Okunamayan alanlar "?" olur.
type Device struct {
	Index           int    `json:"index"`
	Name            string `json:"name"`
	Type            string `json:"type"` // TypeGPU, TypeCPU, TypeAccelerator ya da TypeOther
	Platform        string `json:"platform"`
	PlatformVersion string `json:"platform_version"`
	DeviceVersion   string `json:"device_version"`
	Driver          string `json:"driver"`
}

// Backend kapatılabilen bir kazım arka ucudur.
type Backend interface {
	core.MineBackend
	Close() error
}
