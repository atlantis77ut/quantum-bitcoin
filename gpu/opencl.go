//go:build opencl

package gpu

/*
#cgo CFLAGS: -DCL_TARGET_OPENCL_VERSION=120
#cgo !darwin LDFLAGS: -lOpenCL
#cgo darwin LDFLAGS: -framework OpenCL
#ifdef __APPLE__
#include <OpenCL/opencl.h>
#else
#include <CL/cl.h>
#endif
#include <stdlib.h>
#include <string.h>

#define QB_MAX_PLAT 16
#define QB_MAX_DEV 64

// qb_device platformlar boyunca düz sıralanmış idx'inci aygıtı bulur.
static cl_int qb_device(int idx, cl_device_id *dev) {
	cl_platform_id plats[QB_MAX_PLAT];
	cl_uint np = 0;
	cl_int err = clGetPlatformIDs(QB_MAX_PLAT, plats, &np);
	if (err != CL_SUCCESS) return err;
	if (np > QB_MAX_PLAT) np = QB_MAX_PLAT;
	int seen = 0;
	for (cl_uint p = 0; p < np; p++) {
		cl_device_id devs[QB_MAX_DEV];
		cl_uint nd = 0;
		if (clGetDeviceIDs(plats[p], CL_DEVICE_TYPE_ALL, QB_MAX_DEV, devs, &nd) != CL_SUCCESS) continue;
		if (nd > QB_MAX_DEV) nd = QB_MAX_DEV;
		if (idx >= seen && idx < seen + (int)nd) {
			*dev = devs[idx - seen];
			return CL_SUCCESS;
		}
		seen += (int)nd;
	}
	return CL_DEVICE_NOT_FOUND;
}

// qb_device_count aygıt sayısını ya da negatif OpenCL hata kodunu döndürür.
static int qb_device_count(void) {
	cl_platform_id plats[QB_MAX_PLAT];
	cl_uint np = 0;
	cl_int err = clGetPlatformIDs(QB_MAX_PLAT, plats, &np);
	if (err != CL_SUCCESS) return err < 0 ? err : -1;
	if (np > QB_MAX_PLAT) np = QB_MAX_PLAT;
	int n = 0;
	for (cl_uint p = 0; p < np; p++) {
		cl_uint nd = 0;
		if (clGetDeviceIDs(plats[p], CL_DEVICE_TYPE_ALL, 0, NULL, &nd) != CL_SUCCESS) continue;
		if (nd > QB_MAX_DEV) nd = QB_MAX_DEV;
		n += (int)nd;
	}
	return n;
}

// qb_info idx'inci aygıtın (plat != 0 ise aygıtın platformunun) param dizgesini buf'a yazar.
// buf her durumda NUL ile biter; dizge sığmazsa CL_INVALID_VALUE döner.
static cl_int qb_info(int idx, int plat, cl_uint param, char *buf, size_t n) {
	if (n == 0) return CL_INVALID_VALUE;
	memset(buf, 0, n);
	cl_device_id d;
	cl_int err = qb_device(idx, &d);
	if (err != CL_SUCCESS) return err;
	size_t need = 0;
	if (plat) {
		cl_platform_id p;
		err = clGetDeviceInfo(d, CL_DEVICE_PLATFORM, sizeof p, &p, NULL);
		if (err != CL_SUCCESS) return err;
		err = clGetPlatformInfo(p, (cl_platform_info)param, 0, NULL, &need);
		if (err != CL_SUCCESS) return err;
		if (need >= n) return CL_INVALID_VALUE;
		return clGetPlatformInfo(p, (cl_platform_info)param, n - 1, buf, NULL);
	}
	err = clGetDeviceInfo(d, (cl_device_info)param, 0, NULL, &need);
	if (err != CL_SUCCESS) return err;
	if (need >= n) return CL_INVALID_VALUE;
	return clGetDeviceInfo(d, (cl_device_info)param, n - 1, buf, NULL);
}

// qb_device_type idx'inci aygıtın CL_DEVICE_TYPE bit alanını okur.
static cl_int qb_device_type(int idx, cl_device_type *t) {
	cl_device_id d;
	cl_int err = qb_device(idx, &d);
	if (err != CL_SUCCESS) return err;
	return clGetDeviceInfo(d, CL_DEVICE_TYPE, sizeof *t, t, NULL);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"time"
)

// Aygıt listesi ve paket genelindeki OpenCL ayarları. Kazıcının kendisi autolykos_opencl.go'dadır;
// cgo bağlama bayrakları (yukarıda) paketin tamamı için buradadır.

// tuneTarget otomatik tur boyunun hedeflediği tek başlatma süresidir: durdurma ve uç
// değişimi en geç bu kadar gecikir.
const tuneTarget = 100 * time.Millisecond

const buildLogSize = 16 << 10

var errClosed = errors.New("GPU kazıcısı kapatıldı")

// Devices sistemdeki OpenCL aygıtlarını platformlar boyunca düz sırayla listeler.
func Devices() ([]Device, error) {
	n := int(C.qb_device_count())
	if n < 0 {
		return nil, fmt.Errorf("OpenCL platformu bulunamadı (hata %d): ICD yükleyicisi ve sürücü kurulu mu?", n)
	}
	devs := make([]Device, 0, n)
	for i := 0; i < n; i++ {
		devs = append(devs, Device{
			Index:           i,
			Name:            deviceInfo(i, false, C.CL_DEVICE_NAME),
			Type:            deviceType(i),
			Platform:        deviceInfo(i, true, C.CL_PLATFORM_NAME),
			PlatformVersion: deviceInfo(i, true, C.CL_PLATFORM_VERSION),
			DeviceVersion:   deviceInfo(i, false, C.CL_DEVICE_VERSION),
			Driver:          deviceInfo(i, false, C.CL_DRIVER_VERSION),
		})
	}
	return devs, nil
}

// deviceInfo aygıtın (plat ise platformunun) bir dizge özelliğidir; okunamazsa "?".
func deviceInfo(idx int, plat bool, param C.cl_uint) string {
	var buf [512]C.char
	p := C.int(0)
	if plat {
		p = 1
	}
	if C.qb_info(C.int(idx), p, param, &buf[0], C.size_t(len(buf))) != C.CL_SUCCESS {
		return "?"
	}
	return C.GoString(&buf[0])
}

// deviceType CL_DEVICE_TYPE'ı Type* sabitlerinden birine çevirir; okunamazsa TypeOther.
func deviceType(idx int) string {
	var t C.cl_device_type
	if C.qb_device_type(C.int(idx), &t) != C.CL_SUCCESS {
		return TypeOther
	}
	switch {
	case t&C.CL_DEVICE_TYPE_GPU != 0:
		return TypeGPU
	case t&C.CL_DEVICE_TYPE_CPU != 0:
		return TypeCPU
	case t&C.CL_DEVICE_TYPE_ACCELERATOR != 0:
		return TypeAccelerator
	}
	return TypeOther
}
