//go:build opencl

package gpu

/*
#ifdef __APPLE__
#include <OpenCL/opencl.h>
#else
#include <CL/cl.h>
#endif
#include <stdlib.h>
#include <string.h>

#define QA_MAX_PLAT 16
#define QA_MAX_DEV 64
#define QA_MAX_CHUNKS 8
#define QA_OUT_WORDS 11
#define QA_M_WORDS 1024
#define QA_JOB_WORDS 8
#define QA_ELEM_WORDS 4

// qa_device platformlar boyunca düz sıralanmış idx'inci aygıtı bulur (opencl.go'daki sıra).
static cl_int qa_device(int idx, cl_device_id *dev) {
	cl_platform_id plats[QA_MAX_PLAT];
	cl_uint np = 0;
	cl_int err = clGetPlatformIDs(QA_MAX_PLAT, plats, &np);
	if (err != CL_SUCCESS) return err;
	if (np > QA_MAX_PLAT) np = QA_MAX_PLAT;
	int seen = 0;
	for (cl_uint p = 0; p < np; p++) {
		cl_device_id devs[QA_MAX_DEV];
		cl_uint nd = 0;
		if (clGetDeviceIDs(plats[p], CL_DEVICE_TYPE_ALL, QA_MAX_DEV, devs, &nd) != CL_SUCCESS) continue;
		if (nd > QA_MAX_DEV) nd = QA_MAX_DEV;
		if (idx >= seen && idx < seen + (int)nd) {
			*dev = devs[idx - seen];
			return CL_SUCCESS;
		}
		seen += (int)nd;
	}
	return CL_DEVICE_NOT_FOUND;
}

typedef struct {
	cl_context ctx;
	cl_command_queue q;
	cl_program prog;
	cl_kernel k_build, k_scan, k_hits;
	cl_mem mw, job, out;
	cl_mem chunk[QA_MAX_CHUNKS];
	cl_uint nchunk;
	cl_ulong max_alloc;
	cl_ulong mem_size;
} qa_gpu;

// qa_free_table tablo parçalarını bırakır.
static void qa_free_table(qa_gpu *g) {
	for (cl_uint i = 0; i < QA_MAX_CHUNKS; i++) {
		if (g->chunk[i]) clReleaseMemObject(g->chunk[i]);
		g->chunk[i] = NULL;
	}
	g->nchunk = 0;
}

static void qa_close(qa_gpu *g) {
	qa_free_table(g);
	if (g->out) clReleaseMemObject(g->out);
	if (g->job) clReleaseMemObject(g->job);
	if (g->mw) clReleaseMemObject(g->mw);
	if (g->k_hits) clReleaseKernel(g->k_hits);
	if (g->k_scan) clReleaseKernel(g->k_scan);
	if (g->k_build) clReleaseKernel(g->k_build);
	if (g->prog) clReleaseProgram(g->prog);
	if (g->q) clReleaseCommandQueue(g->q);
	if (g->ctx) clReleaseContext(g->ctx);
	memset(g, 0, sizeof *g);
}

// qa_open aygıtı açar ve çekirdeği derler; derleme hatasında günlük log'a (NUL ile biten, gerekirse
// kesilmiş) yazılır. Her hata yolunda o ana kadar alınan kaynaklar bırakılır.
static cl_int qa_open(int idx, const char *src, size_t srclen, qa_gpu *g, char *log, size_t logn) {
	memset(g, 0, sizeof *g);
	if (logn > 0) log[0] = 0;
	cl_device_id d;
	cl_int err = qa_device(idx, &d);
	if (err != CL_SUCCESS) return err;
	err = clGetDeviceInfo(d, CL_DEVICE_MAX_MEM_ALLOC_SIZE, sizeof g->max_alloc, &g->max_alloc, NULL);
	if (err != CL_SUCCESS) return err;
	err = clGetDeviceInfo(d, CL_DEVICE_GLOBAL_MEM_SIZE, sizeof g->mem_size, &g->mem_size, NULL);
	if (err != CL_SUCCESS) return err;
	g->ctx = clCreateContext(NULL, 1, &d, NULL, NULL, &err);
	if (err != CL_SUCCESS) goto fail;
	g->q = clCreateCommandQueue(g->ctx, d, 0, &err);
	if (err != CL_SUCCESS) goto fail;
	g->prog = clCreateProgramWithSource(g->ctx, 1, &src, &srclen, &err);
	if (err != CL_SUCCESS) goto fail;
	err = clBuildProgram(g->prog, 1, &d, "", NULL, NULL);
	if (err != CL_SUCCESS) {
		size_t need = 0;
		if (logn > 1 && clGetProgramBuildInfo(g->prog, d, CL_PROGRAM_BUILD_LOG, 0, NULL, &need) == CL_SUCCESS && need > 0) {
			char *buf = malloc(need);
			if (buf != NULL) {
				if (clGetProgramBuildInfo(g->prog, d, CL_PROGRAM_BUILD_LOG, need, buf, NULL) == CL_SUCCESS) {
					size_t m = need < logn - 1 ? need : logn - 1;
					memcpy(log, buf, m);
					log[m] = 0;
				}
				free(buf);
			}
		}
		goto fail;
	}
	g->k_build = clCreateKernel(g->prog, "build", &err);
	if (err != CL_SUCCESS) goto fail;
	g->k_scan = clCreateKernel(g->prog, "scan", &err);
	if (err != CL_SUCCESS) goto fail;
	g->k_hits = clCreateKernel(g->prog, "hits", &err);
	if (err != CL_SUCCESS) goto fail;
	g->mw = clCreateBuffer(g->ctx, CL_MEM_READ_ONLY, QA_M_WORDS * sizeof(cl_ulong), NULL, &err);
	if (err != CL_SUCCESS) goto fail;
	g->job = clCreateBuffer(g->ctx, CL_MEM_READ_ONLY, QA_JOB_WORDS * sizeof(cl_ulong), NULL, &err);
	if (err != CL_SUCCESS) goto fail;
	g->out = clCreateBuffer(g->ctx, CL_MEM_READ_WRITE, QA_OUT_WORDS * sizeof(cl_uint), NULL, &err);
	if (err != CL_SUCCESS) goto fail;
	return CL_SUCCESS;
fail:
	qa_close(g);
	return err;
}

// qa_alloc eski tabloyu bırakır, M'yi yükler ve counts[i] elemanlık nchunk parçayı ayırır. Hata
// yolunda aygıtta tablo kalmaz.
static cl_int qa_alloc(qa_gpu *g, const cl_ulong *counts, cl_uint nchunk, const cl_ulong *mw) {
	qa_free_table(g);
	if (nchunk == 0 || nchunk > QA_MAX_CHUNKS) return CL_INVALID_VALUE;
	cl_int err = clEnqueueWriteBuffer(g->q, g->mw, CL_TRUE, 0, QA_M_WORDS * sizeof(cl_ulong), mw, 0, NULL, NULL);
	if (err != CL_SUCCESS) return err;
	for (cl_uint i = 0; i < nchunk; i++) {
		g->chunk[i] = clCreateBuffer(g->ctx, CL_MEM_READ_WRITE, (size_t)counts[i] * QA_ELEM_WORDS * sizeof(cl_ulong), NULL, &err);
		if (err != CL_SUCCESS) {
			g->chunk[i] = NULL;
			qa_free_table(g);
			return err;
		}
		g->nchunk = i + 1;
	}
	return CL_SUCCESS;
}

// qa_build chunk'ın [off, off + count) elemanlarını kurar ve bitmesini bekler; base parçanın ilk
// elemanının tablo indeksidir.
static cl_int qa_build(qa_gpu *g, cl_uint chunk, cl_uint base, cl_uint hle, size_t off, size_t count) {
	if (chunk >= g->nchunk) return CL_INVALID_VALUE;
	cl_int err;
	if ((err = clSetKernelArg(g->k_build, 0, sizeof(cl_mem), &g->chunk[chunk])) != CL_SUCCESS) return err;
	if ((err = clSetKernelArg(g->k_build, 1, sizeof(cl_mem), &g->mw)) != CL_SUCCESS) return err;
	if ((err = clSetKernelArg(g->k_build, 2, sizeof(cl_uint), &hle)) != CL_SUCCESS) return err;
	if ((err = clSetKernelArg(g->k_build, 3, sizeof(cl_uint), &base)) != CL_SUCCESS) return err;
	if ((err = clEnqueueNDRangeKernel(g->q, g->k_build, 1, &off, &count, NULL, 0, NULL, NULL)) != CL_SUCCESS) {
		clFinish(g->q);
		return err;
	}
	return clFinish(g->q);
}

// qa_bind tarama ve isabet çekirdeklerinin ortak argümanlarını verir: sekiz tablo parçası
// (kullanılmayanlara ilk parça), job, N, shift ve nonce aralığının başı.
static cl_int qa_bind(qa_gpu *g, cl_kernel k, const cl_ulong *job, cl_uint n, cl_uint shift, cl_uint hi, cl_uint lo) {
	if (g->nchunk == 0) return CL_INVALID_OPERATION;
	cl_int err = clEnqueueWriteBuffer(g->q, g->job, CL_TRUE, 0, QA_JOB_WORDS * sizeof(cl_ulong), job, 0, NULL, NULL);
	if (err != CL_SUCCESS) return err;
	for (cl_uint i = 0; i < QA_MAX_CHUNKS; i++) {
		if ((err = clSetKernelArg(k, i, sizeof(cl_mem), &g->chunk[i < g->nchunk ? i : 0])) != CL_SUCCESS) return err;
	}
	if ((err = clSetKernelArg(k, 8, sizeof(cl_mem), &g->job)) != CL_SUCCESS) return err;
	if ((err = clSetKernelArg(k, 9, sizeof(cl_uint), &n)) != CL_SUCCESS) return err;
	if ((err = clSetKernelArg(k, 10, sizeof(cl_uint), &shift)) != CL_SUCCESS) return err;
	if ((err = clSetKernelArg(k, 11, sizeof(cl_uint), &hi)) != CL_SUCCESS) return err;
	return clSetKernelArg(k, 12, sizeof(cl_uint), &lo);
}

// qa_scan tarama çekirdeğini count iş öğesiyle çalıştırır ve sonucu engelleyici okumayla out'a
// alır. Go belleğine işaret eden hiçbir komut çağrı dönünce kuyrukta kalmaz.
static cl_int qa_scan(qa_gpu *g, const cl_ulong *job, cl_uint n, cl_uint shift, cl_uint hi, cl_uint lo,
		size_t count, cl_uint *out) {
	cl_uint zero[QA_OUT_WORDS];
	memset(zero, 0, sizeof zero);
	cl_int err = qa_bind(g, g->k_scan, job, n, shift, hi, lo);
	if (err != CL_SUCCESS) return err;
	if ((err = clEnqueueWriteBuffer(g->q, g->out, CL_TRUE, 0, sizeof zero, zero, 0, NULL, NULL)) != CL_SUCCESS) return err;
	if ((err = clSetKernelArg(g->k_scan, 13, sizeof(cl_mem), &g->out)) != CL_SUCCESS) return err;
	if ((err = clEnqueueNDRangeKernel(g->q, g->k_scan, 1, NULL, &count, NULL, 0, NULL, NULL)) != CL_SUCCESS) {
		clFinish(g->q);
		return err;
	}
	return clEnqueueReadBuffer(g->q, g->out, CL_TRUE, 0, QA_OUT_WORDS * sizeof(cl_uint), out, 0, NULL, NULL);
}

// qa_hits [start, start + count) nonce'larının isabetlerini res'e (nonce başına dört sözcük) okur.
static cl_int qa_hits(qa_gpu *g, const cl_ulong *job, cl_uint n, cl_uint shift, cl_uint hi, cl_uint lo,
		size_t count, cl_ulong *res) {
	cl_int err = qa_bind(g, g->k_hits, job, n, shift, hi, lo);
	if (err != CL_SUCCESS) return err;
	size_t size = count * QA_ELEM_WORDS * sizeof(cl_ulong);
	cl_mem buf = clCreateBuffer(g->ctx, CL_MEM_READ_WRITE, size, NULL, &err);
	if (err != CL_SUCCESS) return err;
	err = clSetKernelArg(g->k_hits, 13, sizeof(cl_mem), &buf);
	if (err == CL_SUCCESS) err = clEnqueueNDRangeKernel(g->q, g->k_hits, 1, NULL, &count, NULL, 0, NULL, NULL);
	if (err == CL_SUCCESS) {
		err = clEnqueueReadBuffer(g->q, buf, CL_TRUE, 0, size, res, 0, NULL, NULL);
	} else {
		clFinish(g->q);
	}
	clReleaseMemObject(buf);
	return err;
}

// qa_elem chunk'ın index'inci elemanının dört sözcüğünü okur.
static cl_int qa_elem(qa_gpu *g, cl_uint chunk, size_t index, cl_ulong *elem) {
	if (chunk >= g->nchunk) return CL_INVALID_VALUE;
	size_t size = QA_ELEM_WORDS * sizeof(cl_ulong);
	return clEnqueueReadBuffer(g->q, g->chunk[chunk], CL_TRUE, index * size, size, elem, 0, NULL, NULL);
}
*/
import "C"

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"quantum-bitcoin/core"
)

// autolykosHitsMax hits yardımcısının tek çağrıda kabul ettiği nonce sayısıdır (yalnızca testler).
const autolykosHitsMax = 1 << 16

// autolykosMiner AutolykosBackend'in OpenCL uygulamasıdır. mu tek komut kuyruğunu sıralar. auto ise
// tur boyu her tablo kurulduktan sonra ölçülerek seçilir. table kurulu tablonun kimliğidir (M
// kopyadır) ve table.N == 0 tablo yok demektir. maxAlloc aygıtın tek ayırma sınırıdır; testler
// parçalı tabloyu sınamak için küçültür.
type autolykosMiner struct {
	mu       sync.Mutex
	g        C.qa_gpu
	open     bool
	auto     bool
	batch    uint64
	name     string
	table    AutolykosTable
	shift    uint32
	maxAlloc uint64
}

// OpenAutolykos device'ı açar ve Autolykos çekirdeğini derler; tablo SetTable ile kurulur. batch bir
// Scan çağrısının nonce sayısıdır; 0 ise her tablo kurulduktan sonra tek başlatma ~tuneTarget sürecek
// biçimde ölçülerek seçilir.
func OpenAutolykos(device int, batch uint64) (AutolykosBackend, error) {
	if device < 0 {
		return nil, fmt.Errorf("geçersiz OpenCL aygıtı: %d", device)
	}
	if batch != 0 && (batch < MinBatch || batch > MaxBatch) {
		return nil, fmt.Errorf("GPU tur boyu %d ile %d arasında olmalı: %d", MinBatch, MaxBatch, batch)
	}
	m := &autolykosMiner{name: fmt.Sprintf("OpenCL aygıtı %d (Autolykos v2)", device), auto: batch == 0, batch: batch}
	src := C.CString(autolykosKernelSource)
	defer C.free(unsafe.Pointer(src))
	var log [buildLogSize]C.char
	if rc := C.qa_open(C.int(device), src, C.size_t(len(autolykosKernelSource)), &m.g, &log[0], C.size_t(len(log))); rc != C.CL_SUCCESS {
		return nil, fmt.Errorf("OpenCL aygıtı %d açılamadı (hata %d): %s", device, int(rc), C.GoString(&log[0]))
	}
	m.open = true
	m.maxAlloc = uint64(m.g.max_alloc)
	if name := deviceInfo(device, false, C.CL_DEVICE_NAME); name != "?" {
		m.name = fmt.Sprintf("OpenCL aygıtı %d (%s, Autolykos v2)", device, name)
	}
	return m, nil
}

func (m *autolykosMiner) RoundSize() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.batch
}

func (m *autolykosMiner) Name() string { return m.name }

// SetTable AutolykosBackend'i uygular.
func (m *autolykosMiner) SetTable(t AutolykosTable) error {
	// M bir kez kopyalanır: aygıta yüklenen sözcükler de saklanan kimlik de bu kopyadandır, çağıran
	// dilimi eşzamanlı değiştirse bile ikisi ayrışmaz. Yanlış uzunluktaki M kopyalanmadan reddedilir.
	if len(t.M) == core.AutolykosMSize {
		t.M = bytes.Clone(t.M)
	}
	words, err := autolykosMWords(t.M)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.open {
		return errClosed
	}
	if m.table.N != 0 && m.table.N == t.N && m.table.H == t.H && bytes.Equal(m.table.M, t.M) {
		return nil
	}
	shift, counts, err := autolykosPlan(t.N, m.maxAlloc)
	if err != nil {
		return err
	}
	if total := uint64(t.N) * autolykosElemBytes; total > uint64(m.g.mem_size) {
		return fmt.Errorf("%w: tablo %d bayt, aygıt belleği %d bayt", ErrAutolykosTable, total, uint64(m.g.mem_size))
	}
	m.table = AutolykosTable{}
	var cc [autolykosMaxChunks]C.cl_ulong
	for i, c := range counts {
		cc[i] = C.cl_ulong(c)
	}
	var mw [core.AutolykosMSize / 8]C.cl_ulong
	for i, w := range words {
		mw[i] = C.cl_ulong(w)
	}
	if rc := C.qa_alloc(&m.g, &cc[0], C.cl_uint(len(counts)), &mw[0]); rc != C.CL_SUCCESS {
		return fmt.Errorf("Autolykos tablosu ayrılamadı (hata %d)", int(rc))
	}
	hle := C.cl_uint(binary.LittleEndian.Uint32(t.H[:]))
	for c, count := range counts {
		base := C.cl_uint(uint64(c) << shift)
		for off := uint64(0); off < count; off += autolykosBuildSlice {
			n := min(autolykosBuildSlice, count-off)
			if rc := C.qa_build(&m.g, C.cl_uint(c), base, hle, C.size_t(off), C.size_t(n)); rc != C.CL_SUCCESS {
				C.qa_free_table(&m.g)
				return fmt.Errorf("Autolykos tablosu kurulamadı (hata %d)", int(rc))
			}
		}
	}
	m.table = t
	m.shift = shift
	if m.auto {
		if err := m.tuneLocked(); err != nil {
			C.qa_free_table(&m.g)
			m.table = AutolykosTable{}
			return err
		}
	}
	return nil
}

// tuneLocked tur boyunu MinBatch'ten ikiye katlayarak tek başlatma tuneTarget'ı geçene (ya da
// MaxBatch'e) kadar büyütür. Hedef sıfırdır: hiçbir isabet karşılamaz, aralığın tamamı taranır.
func (m *autolykosMiner) tuneLocked() error {
	var msg [core.AutolykosMsgSize]byte
	var zero [32]byte
	for b := uint64(MinBatch); ; b *= 2 {
		start := time.Now()
		if _, _, _, err := m.scanLocked(msg, zero, 0, b); err != nil {
			return err
		}
		if time.Since(start) >= tuneTarget || b >= MaxBatch {
			m.batch = b
			return nil
		}
	}
}

// Scan AutolykosBackend'i uygular.
func (m *autolykosMiner) Scan(msg [core.AutolykosMsgSize]byte, target [32]byte, start, count uint64) (uint64, [32]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	nonce, hit, found, err := m.scanLocked(msg, target, start, count)
	if err != nil || !found {
		return 0, [32]byte{}, false, err
	}
	// Çekirdeğin çıktısına güvenilmez: isabet konakta yeniden hesaplanır ve hedefle karşılaştırılır.
	var nb [core.AutolykosNonceSize]byte
	binary.BigEndian.PutUint64(nb[:], nonce)
	want, err := core.AutolykosV2Hit(msg[:], nb[:], m.table.H[:], m.table.N, m.table.M)
	if err != nil {
		return 0, [32]byte{}, false, err
	}
	if want != hit || bytes.Compare(want[:], target[:]) > 0 {
		return 0, [32]byte{}, false, fmt.Errorf("OpenCL isabeti doğrulanamadı: nonce %d, çekirdek %x, konak %x", nonce, hit, want)
	}
	return nonce, hit, true, nil
}

// scanLocked çekirdeğin bulduğu nonce'u ve hesapladığı isabeti doğrulamadan döndürür.
func (m *autolykosMiner) scanLocked(msg [core.AutolykosMsgSize]byte, target [32]byte, start, count uint64) (nonce uint64, hit [32]byte, found bool, err error) {
	if !m.open {
		return 0, hit, false, errClosed
	}
	if m.table.N == 0 {
		return 0, hit, false, ErrNoAutolykosTable
	}
	if count == 0 || count > MaxBatch {
		return 0, hit, false, fmt.Errorf("GPU tur boyu geçersiz: %d", count)
	}
	job := m.job(msg, target)
	var out [autolykosOutWords]C.cl_uint
	if rc := C.qa_scan(&m.g, &job[0], C.cl_uint(m.table.N), C.cl_uint(m.shift), C.cl_uint(start>>32), C.cl_uint(start), C.size_t(count), &out[0]); rc != C.CL_SUCCESS {
		return 0, hit, false, fmt.Errorf("OpenCL taraması başarısız (hata %d)", int(rc))
	}
	if out[0] == 0 {
		return 0, hit, false, nil
	}
	nonce = uint64(out[1])<<32 | uint64(out[2])
	if nonce-start >= count { // sarma dahil [start, start+count) dışında: sürücü/çekirdek hatası
		return 0, hit, false, fmt.Errorf("OpenCL aralık dışı nonce döndürdü: %d (başlangıç %d, sayı %d)", nonce, start, count)
	}
	var words [8]uint32
	for i := range words {
		words[i] = uint32(out[3+i])
	}
	return nonce, autolykosHitBytes(words), true, nil
}

// job çekirdeğin job arabelleğini C türleriyle kurar.
func (m *autolykosMiner) job(msg [core.AutolykosMsgSize]byte, target [32]byte) [8]C.cl_ulong {
	var job [8]C.cl_ulong
	for i, w := range autolykosJob(msg, target) {
		job[i] = C.cl_ulong(w)
	}
	return job
}

// hits [start, start+count) nonce'larının isabetlerini çekirdekten okur (testler içindir).
func (m *autolykosMiner) hits(msg [core.AutolykosMsgSize]byte, start, count uint64) ([][32]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.open {
		return nil, errClosed
	}
	if m.table.N == 0 {
		return nil, ErrNoAutolykosTable
	}
	if count == 0 || count > autolykosHitsMax {
		return nil, fmt.Errorf("isabet sayısı geçersiz: %d", count)
	}
	job := m.job(msg, [32]byte{})
	res := make([]C.cl_ulong, 4*count)
	if rc := C.qa_hits(&m.g, &job[0], C.cl_uint(m.table.N), C.cl_uint(m.shift), C.cl_uint(start>>32), C.cl_uint(start), C.size_t(count), &res[0]); rc != C.CL_SUCCESS {
		return nil, fmt.Errorf("OpenCL isabet çekirdeği başarısız (hata %d)", int(rc))
	}
	out := make([][32]byte, count)
	for i := range out {
		for w := 0; w < 4; w++ {
			binary.LittleEndian.PutUint64(out[i][8*w:], uint64(res[4*i+w]))
		}
	}
	return out, nil
}

// element tablonun index'inci elemanının 32 baytını (Blake2b256 çıktısı, ilk bayt dahil) aygıttan
// okur (testler içindir).
func (m *autolykosMiner) element(index uint32) ([32]byte, error) {
	var el [32]byte
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.open {
		return el, errClosed
	}
	if index >= m.table.N {
		return el, fmt.Errorf("eleman indeksi tablo dışında: %d", index)
	}
	mask := uint32(1)<<m.shift - 1
	var w [4]C.cl_ulong
	if rc := C.qa_elem(&m.g, C.cl_uint(index>>m.shift), C.size_t(index&mask), &w[0]); rc != C.CL_SUCCESS {
		return el, fmt.Errorf("OpenCL eleman okuması başarısız (hata %d)", int(rc))
	}
	for i := range w {
		binary.LittleEndian.PutUint64(el[8*i:], uint64(w[i]))
	}
	return el, nil
}

// chunks kurulu tablonun parça sayısıdır (testler içindir).
func (m *autolykosMiner) chunks() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int(m.g.nchunk)
}

// Close OpenCL kaynaklarını bırakır; sonraki çağrılar hata döner.
func (m *autolykosMiner) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.open {
		C.qa_close(&m.g)
		m.open = false
		m.table = AutolykosTable{}
	}
	return nil
}
