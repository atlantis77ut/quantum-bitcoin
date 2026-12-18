#!/usr/bin/env python3
"""Autolykos v2 OpenCL çekirdeğini (gpu/autolykos.cl) gerçek bir aygıtta bağımsız Python
referansına (scripts/autolykos_vektor.py) karşı sınar ve hızını ölçer.

Düğümü derlemeden çalışır: yalnızca standart kitaplık (ctypes) ve sistemdeki OpenCL ICD yükleyicisi
gerekir. Go testleri (gpu/autolykos_opencl_test.go) aynı çekirdeği doğrulayıcıya (core/autolykos.go)
karşı sınar; bu betik ikinci, bağımsız bir denetimdir ve Go'nun kurulu olmadığı makinede gerçek
GPU'da çalışır.

Örnekler:
  python3 scripts/autolykos_cl.py --liste
  python3 scripts/autolykos_cl.py --aygit 0 --n 5000 --parca-us 10
  python3 scripts/autolykos_cl.py --aygit 0 --n 67108864 --olcum 10
  python3 scripts/autolykos_cl.py --aygit 0 --ergo-vektoru
  python3 scripts/autolykos_cl.py --aygit 0 --zincir mainnet --olcum 10

--zincir verilmezse tablo tohumu verilen yükseklik, M Ergo'nunkidir (çekirdeğin Ergo'ya karşı
sınaması). --zincir AĞ zincirin kendi sabitleriyle sınar (docs/MAINNET-ONCESI.md madde 7): tablo boyu
ağınkidir (mainnet ve testnet 2^26 eleman, 2 GiB; regtest 1024), M zincirin M'sidir ve tohumlar ile
vektörler bağımsız betikten (scripts/pow_vektor.py) alınır. O ağın her vektörü için çekirdek aynı
isabeti vermeli, tarama o nonce'u hedef = isabet ile bulmalı, hedef = isabet - 1 ile bulmamalıdır;
vektörlerin her tohumu için tablo yeniden kurulur (mainnet'te üç tohum, ilki genesis ile 1. ve 2.
bloğun dönemi). Lansman kartında mainnet tablosunun kurulup kurulmadığı, kurma süresi ve zincirin
sabitleriyle hashrate düğüm derlenmeden bununla görülür; lansman ölçümünün yerini tutmaz
(scripts/gpu-olcum.sh).

Çıkış kodu: 0 tamam, 1 doğrulama tutmadı, 2 ortam ya da kullanım hatası.
"""
import argparse
import ctypes
import importlib.util
import os
import random
import sys
import time

cl_int = ctypes.c_int32
cl_uint = ctypes.c_uint32
cl_ulong = ctypes.c_uint64
size_t = ctypes.c_size_t
vp = ctypes.c_void_p
P = ctypes.POINTER

CL_DEVICE_TYPE_ALL = 0xFFFFFFFF
CL_DEVICE_NAME = 0x102B
CL_DEVICE_MAX_MEM_ALLOC_SIZE = 0x1010
CL_DEVICE_GLOBAL_MEM_SIZE = 0x101F
CL_PROGRAM_BUILD_LOG = 0x1183
CL_MEM_READ_WRITE = 1
CL_MEM_READ_ONLY = 4

# gpu/autolykos.cl ve gpu/autolykos.go ile aynı olmalıdır.
OUT_WORDS = 11
MAX_CHUNKS = 8
MAX_SHIFT = 31
ELEM_BYTES = 32
MAX_N = 2 ** 31 - 1

HERE = os.path.dirname(os.path.abspath(__file__))
DEFAULT_KERNEL = os.path.join(os.path.dirname(HERE), "gpu", "autolykos.cl")
DEFAULT_REFERENCE = os.path.join(HERE, "autolykos_vektor.py")
DEFAULT_CHAIN = os.path.join(HERE, "pow_vektor.py")
CHAIN_NETWORKS = ("mainnet", "testnet", "regtest")
DEFAULT_N = 5000
DEFAULT_HEIGHT = 614400


class CLError(Exception):
    """OpenCL çağrısı başarısız ya da tablo aygıta sığmıyor."""


def plan(n, max_alloc, forced_shift=None):
    """n elemanlık tabloyu parçalara böler: (shift, parça eleman sayıları). Parça 2^shift elemandır
    ve tek ayırma (32 · 2^shift bayt) max_alloc'u aşmaz (gpu/autolykos.go, autolykosPlan)."""
    if type(n) is not int or not 1 <= n <= MAX_N:
        raise CLError("N 1 ile %d arasında olmalı: %r" % (MAX_N, n))
    if forced_shift is None:
        limit = max_alloc // ELEM_BYTES
        if limit == 0:
            raise CLError("aygıtın tek ayırma sınırı %d bayt" % max_alloc)
        shift = min(MAX_SHIFT, limit.bit_length() - 1)
    else:
        if type(forced_shift) is not int or not 0 <= forced_shift <= MAX_SHIFT:
            raise CLError("parça üssü 0 ile %d arasında olmalı: %r" % (MAX_SHIFT, forced_shift))
        shift = forced_shift
    per = 1 << shift
    if (n + per - 1) // per > MAX_CHUNKS:
        raise CLError("N = %d, 2^%d elemanlık en çok %d parçaya sığmıyor" % (n, shift, MAX_CHUNKS))
    return shift, [min(per, n - start) for start in range(0, n, per)]


def job_words(msg, target):
    """Çekirdeğin job arabelleği: msg'nin dört küçük-endian, hedefin dört büyük-endian sözcüğü."""
    if len(msg) != 32 or len(target) != 32:
        raise CLError("msg ve hedef 32 bayt olmalı")
    words = [int.from_bytes(msg[8 * i:8 * i + 8], "little") for i in range(4)]
    words += [int.from_bytes(target[8 * i:8 * i + 8], "big") for i in range(4)]
    return b"".join(w.to_bytes(8, "little") for w in words)


def load_library():
    if sys.platform == "win32":
        lib = ctypes.WinDLL("OpenCL.dll")
    elif sys.platform == "darwin":
        lib = ctypes.CDLL("/System/Library/Frameworks/OpenCL.framework/OpenCL")
    else:
        lib = ctypes.CDLL("libOpenCL.so.1")
    protos = {
        "clGetPlatformIDs": (cl_int, [cl_uint, P(vp), P(cl_uint)]),
        "clGetDeviceIDs": (cl_int, [vp, cl_ulong, cl_uint, P(vp), P(cl_uint)]),
        "clGetDeviceInfo": (cl_int, [vp, cl_uint, size_t, vp, P(size_t)]),
        "clCreateContext": (vp, [vp, cl_uint, P(vp), vp, vp, P(cl_int)]),
        "clCreateCommandQueue": (vp, [vp, vp, cl_ulong, P(cl_int)]),
        "clCreateProgramWithSource": (vp, [vp, cl_uint, P(ctypes.c_char_p), P(size_t), P(cl_int)]),
        "clBuildProgram": (cl_int, [vp, cl_uint, P(vp), ctypes.c_char_p, vp, vp]),
        "clGetProgramBuildInfo": (cl_int, [vp, vp, cl_uint, size_t, vp, P(size_t)]),
        "clCreateKernel": (vp, [vp, ctypes.c_char_p, P(cl_int)]),
        "clCreateBuffer": (vp, [vp, cl_ulong, size_t, vp, P(cl_int)]),
        "clSetKernelArg": (cl_int, [vp, cl_uint, size_t, vp]),
        "clEnqueueWriteBuffer": (cl_int, [vp, vp, cl_uint, size_t, size_t, vp, cl_uint, vp, vp]),
        "clEnqueueReadBuffer": (cl_int, [vp, vp, cl_uint, size_t, size_t, vp, cl_uint, vp, vp]),
        "clEnqueueNDRangeKernel": (cl_int, [vp, vp, cl_uint, P(size_t), P(size_t), P(size_t), cl_uint, vp, vp]),
        "clFinish": (cl_int, [vp]),
        "clReleaseMemObject": (cl_int, [vp]),
    }
    for name, (restype, argtypes) in protos.items():
        fn = getattr(lib, name)
        fn.restype = restype
        fn.argtypes = argtypes
    return lib


def check(err, what):
    if err != 0:
        raise CLError("%s başarısız (OpenCL hata %d)" % (what, err))


def devices(lib):
    """Platformlar boyunca düz sıralı aygıt tutamaçları (gpu/opencl.go'daki sıra)."""
    n = cl_uint(0)
    check(lib.clGetPlatformIDs(0, None, ctypes.byref(n)), "clGetPlatformIDs")
    if n.value == 0:
        return []
    plats = (vp * n.value)()
    check(lib.clGetPlatformIDs(n.value, plats, None), "clGetPlatformIDs")
    out = []
    for p in plats:
        nd = cl_uint(0)
        if lib.clGetDeviceIDs(p, CL_DEVICE_TYPE_ALL, 0, None, ctypes.byref(nd)) != 0 or nd.value == 0:
            continue
        devs = (vp * nd.value)()
        if lib.clGetDeviceIDs(p, CL_DEVICE_TYPE_ALL, nd.value, devs, None) != 0:
            continue
        out.extend(vp(d) for d in devs)
    return out


def device_info(lib, dev, param):
    size = size_t(0)
    check(lib.clGetDeviceInfo(dev, param, 0, None, ctypes.byref(size)), "clGetDeviceInfo")
    buf = ctypes.create_string_buffer(size.value)
    check(lib.clGetDeviceInfo(dev, param, size.value, buf, None), "clGetDeviceInfo")
    return buf.raw


def device_name(lib, dev):
    return device_info(lib, dev, CL_DEVICE_NAME).rstrip(b"\0").decode(errors="replace")


class Miner:
    """Bir aygıtta derlenmiş çekirdek ve kurulu tablo. Kaynaklar süreç bitince bırakılır."""

    def __init__(self, lib, dev, source):
        self.lib = lib
        self.name = device_name(lib, dev)
        self.max_alloc = int.from_bytes(device_info(lib, dev, CL_DEVICE_MAX_MEM_ALLOC_SIZE), "little")
        self.mem = int.from_bytes(device_info(lib, dev, CL_DEVICE_GLOBAL_MEM_SIZE), "little")
        err = cl_int(0)
        devs = (vp * 1)(dev)
        self.ctx = lib.clCreateContext(None, 1, devs, None, None, ctypes.byref(err))
        check(err.value, "clCreateContext")
        self.q = lib.clCreateCommandQueue(self.ctx, dev, 0, ctypes.byref(err))
        check(err.value, "clCreateCommandQueue")
        src = source.encode("utf-8")
        strings = (ctypes.c_char_p * 1)(src)
        lengths = (size_t * 1)(len(src))
        prog = lib.clCreateProgramWithSource(self.ctx, 1, strings, lengths, ctypes.byref(err))
        check(err.value, "clCreateProgramWithSource")
        started = time.perf_counter()
        rc = lib.clBuildProgram(prog, 1, devs, b"", None, None)
        self.compile_seconds = time.perf_counter() - started
        if rc != 0:
            size = size_t(0)
            lib.clGetProgramBuildInfo(prog, dev, CL_PROGRAM_BUILD_LOG, 0, None, ctypes.byref(size))
            log = ctypes.create_string_buffer(size.value)
            lib.clGetProgramBuildInfo(prog, dev, CL_PROGRAM_BUILD_LOG, size.value, log, None)
            raise CLError("çekirdek derlenemedi (hata %d):\n%s" % (rc, log.raw.decode(errors="replace")))
        self.k_build = self.kernel(prog, "build")
        self.k_scan = self.kernel(prog, "scan")
        self.k_hits = self.kernel(prog, "hits")
        self.mw = self.buffer(CL_MEM_READ_ONLY, 8192)
        self.job = self.buffer(CL_MEM_READ_ONLY, 8 * 8)
        self.out = self.buffer(CL_MEM_READ_WRITE, OUT_WORDS * 4)
        self.chunks = []
        self.n = 0
        self.shift = 0

    def kernel(self, prog, name):
        err = cl_int(0)
        k = self.lib.clCreateKernel(prog, name.encode(), ctypes.byref(err))
        check(err.value, "clCreateKernel(%s)" % name)
        return k

    def buffer(self, flags, size):
        err = cl_int(0)
        b = self.lib.clCreateBuffer(self.ctx, flags, size, None, ctypes.byref(err))
        check(err.value, "clCreateBuffer(%d bayt)" % size)
        return b

    def write(self, buf, data):
        raw = bytes(data)
        check(self.lib.clEnqueueWriteBuffer(self.q, buf, 1, 0, len(raw), raw, 0, None, None),
              "clEnqueueWriteBuffer")

    def read(self, buf, size, offset=0):
        raw = ctypes.create_string_buffer(size)
        check(self.lib.clEnqueueReadBuffer(self.q, buf, 1, offset, size, raw, 0, None, None),
              "clEnqueueReadBuffer")
        return raw.raw

    def arg_mem(self, kernel, index, buf):
        handle = vp(buf)
        check(self.lib.clSetKernelArg(kernel, index, ctypes.sizeof(vp), ctypes.byref(handle)), "clSetKernelArg")

    def arg_uint(self, kernel, index, value):
        v = cl_uint(value)
        check(self.lib.clSetKernelArg(kernel, index, 4, ctypes.byref(v)), "clSetKernelArg")

    def run(self, kernel, count, offset=0):
        goff = (size_t * 1)(offset)
        gsize = (size_t * 1)(count)
        check(self.lib.clEnqueueNDRangeKernel(self.q, kernel, 1, goff, gsize, None, 0, None, None),
              "clEnqueueNDRangeKernel")

    def finish(self):
        check(self.lib.clFinish(self.q), "clFinish")

    def build_table(self, n, h, m, forced_shift=None, slice_elems=1 << 16):
        """Tabloyu kurar; kurma süresini (sn) döndürür. Kurma dilimlenir: tek çekirdek başlatması
        kısa kalsın (masaüstünde sürücü zaman aşımı)."""
        if len(h) != 4 or len(m) != 8192:
            raise CLError("h 4, M 8192 bayt olmalı")
        for c in self.chunks:
            self.lib.clReleaseMemObject(c)
        self.chunks, self.n = [], 0
        shift, counts = plan(n, self.max_alloc, forced_shift)
        if n * ELEM_BYTES > self.mem:
            raise CLError("tablo %d bayt, aygıt belleği %d bayt" % (n * ELEM_BYTES, self.mem))
        self.write(self.mw, m)
        for count in counts:
            self.chunks.append(self.buffer(CL_MEM_READ_WRITE, count * ELEM_BYTES))
        self.finish()
        started = time.perf_counter()
        for c, count in enumerate(counts):
            self.arg_mem(self.k_build, 0, self.chunks[c])
            self.arg_mem(self.k_build, 1, self.mw)
            self.arg_uint(self.k_build, 2, int.from_bytes(h, "little"))
            self.arg_uint(self.k_build, 3, c << shift)
            for off in range(0, count, slice_elems):
                self.run(self.k_build, min(slice_elems, count - off), off)
                self.finish()
        self.n, self.shift = n, shift
        return time.perf_counter() - started

    def element(self, index):
        """Tablodaki index'inci elemanın 32 baytı (Blake2b256 çıktısı, ilk bayt dahil)."""
        c, within = index >> self.shift, index & ((1 << self.shift) - 1)
        return self.read(self.chunks[c], ELEM_BYTES, within * ELEM_BYTES)

    def bind(self, kernel, msg, target, start):
        if not self.chunks:
            raise CLError("tablo kurulmadı")
        self.write(self.job, job_words(msg, target))
        for i in range(MAX_CHUNKS):
            self.arg_mem(kernel, i, self.chunks[i] if i < len(self.chunks) else self.chunks[0])
        self.arg_mem(kernel, 8, self.job)
        self.arg_uint(kernel, 9, self.n)
        self.arg_uint(kernel, 10, self.shift)
        self.arg_uint(kernel, 11, (start >> 32) & 0xFFFFFFFF)
        self.arg_uint(kernel, 12, start & 0xFFFFFFFF)

    def scan(self, msg, target, start, count):
        """(bulundu, nonce, isabet) döndürür; kural isabet <= hedef."""
        self.bind(self.k_scan, msg, target, start)
        self.write(self.out, bytes(OUT_WORDS * 4))
        self.arg_mem(self.k_scan, 13, self.out)
        self.run(self.k_scan, count)
        raw = self.read(self.out, OUT_WORDS * 4)
        words = [int.from_bytes(raw[4 * i:4 * i + 4], "little") for i in range(OUT_WORDS)]
        if words[0] == 0:
            return False, 0, b""
        return True, (words[1] << 32) | words[2], b"".join(w.to_bytes(4, "big") for w in words[3:])

    def hits(self, msg, start, count):
        """[start, start + count) nonce'larının isabetleri (taşma sarar)."""
        res = self.buffer(CL_MEM_READ_WRITE, count * 32)
        try:
            self.bind(self.k_hits, msg, bytes(32), start)
            self.arg_mem(self.k_hits, 13, res)
            self.run(self.k_hits, count)
            raw = self.read(res, count * 32)
        finally:
            self.lib.clReleaseMemObject(res)
        return [raw[32 * i:32 * i + 32] for i in range(count)]


def load_module(name, path):
    sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
    spec = importlib.util.spec_from_file_location(name, path)
    if spec is None or spec.loader is None:
        raise ImportError("Python betiği değil: %s" % path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def load_reference(path):
    return load_module("autolykos_vektor", path)


def chain_cases(pv, network):
    """Zincirin bir ağı için kurulacak tabloları ve sınanacak vektörleri bağımsız betikten (pv:
    scripts/pow_vektor.py) alır: (N, M, [(tohum, [(ad, msg, nonce, isabet), ...]), ...]). Tohumlar
    vektörlerde ilk görüldükleri sırayladır; ilki 0 yüksekliğinin, yani genesis'in dönemidir."""
    sizes = {name: table_size for name, _, table_size in pv.NETWORKS}
    if network not in sizes:
        raise CLError("bilinmeyen ağ: %r" % (network,))
    groups = {}
    for vector in pv.build()["vectors"]:
        if vector["network"] != network:
            continue
        case = (vector["name"], bytes.fromhex(vector["msg"]), int(vector["nonce"], 16), bytes.fromhex(vector["hit"]))
        groups.setdefault(bytes.fromhex(vector["seed"]), []).append(case)
    if not groups:
        raise CLError("%s için vektör yok" % network)
    return sizes[network], pv.CHAIN_M, list(groups.items())


def verify_chain_vectors(miner, cases):
    """Kurulu tabloda zincirin vektörlerini sınar: çekirdek her vektörün isabetini vermeli, tarama o
    nonce'u hedef = isabet ile bulmalı, hedef = isabet - 1 ile bulmamalıdır. Hata sayısını döndürür."""
    bad = 0
    for name, msg, nonce, want in cases:
        if miner.hits(msg, nonce, 1)[0] != want:
            bad += 1
            print("  ZİNCİR VEKTÖRÜ TUTMUYOR: %s isabet" % name)
        found, got_nonce, hit = miner.scan(msg, want, nonce, 1)
        if not found or got_nonce != nonce or hit != want:
            bad += 1
            print("  ZİNCİR VEKTÖRÜ TUTMUYOR: %s tarama %r %d" % (name, found, got_nonce))
        value = int.from_bytes(want, "big")
        if value > 0 and miner.scan(msg, (value - 1).to_bytes(32, "big"), nonce, 1)[0]:
            bad += 1
            print("  ZİNCİR VEKTÖRÜ: %s isabetin altındaki hedef karşılandı" % name)
    print("  zincir vektörleri: %d vektör denetlendi (%s)" % (len(cases), ", ".join(case[0] for case in cases)))
    return bad


def verify(miner, ref, n, h, m, rng):
    """Tabloyu, isabetleri ve taramayı referansa karşı sınar; hata sayısını döndürür."""
    bad = 0
    per = 1 << miner.shift
    picks = {0, n - 1, min(1, n - 1)}
    for edge in range(per, n, per):
        picks.update((edge - 1, edge))
    picks.update(rng.randrange(n) for _ in range(48))
    for index in sorted(picks):
        if miner.element(index) != ref.blake2b256(index.to_bytes(4, "big") + h + m):
            bad += 1
            print("  ELEMAN TUTMUYOR: indeks %d" % index)
    print("  tablo: %d eleman denetlendi (%d parça)" % (len(picks), len(miner.chunks)))

    msg = bytes(rng.randrange(256) for _ in range(32))
    count = 48
    checked = 0
    for start in (0, (1 << 32) - count // 2, rng.randrange(1 << 63), (1 << 64) - count // 2):
        got = miner.hits(msg, start, count)
        for k in range(count):
            nonce = (start + k) & ((1 << 64) - 1)
            checked += 1
            if got[k] != ref.hit(msg, nonce.to_bytes(8, "big"), h, n, m):
                bad += 1
                print("  İSABET TUTMUYOR: nonce %d" % nonce)
    print("  isabet: %d nonce denetlendi" % checked)

    # Tarama: bir aralığın en küçük isabeti hedef olunca o nonce bulunur; bir eksiğinde bulunmaz.
    start, count = rng.randrange(1 << 62), 1 << 12
    all_hits = miner.hits(msg, start, count)
    best = min(range(count), key=lambda k: all_hits[k])
    target = all_hits[best]
    if ref.hit(msg, (start + best).to_bytes(8, "big"), h, n, m) != target:
        bad += 1
        print("  EN KÜÇÜK İSABET referansla tutmuyor")
    found, nonce, hit = miner.scan(msg, target, start, count)
    if not found or nonce != start + best or hit != target:
        bad += 1
        print("  TARAMA en küçük isabeti bulamadı: %r %d" % (found, nonce))
    if int.from_bytes(target, "big") > 0:
        below = (int.from_bytes(target, "big") - 1).to_bytes(32, "big")
        if miner.scan(msg, below, start, count)[0]:
            bad += 1
            print("  TARAMA hedefin altında isabet bildirdi")
    found, nonce, hit = miner.scan(msg, b"\xff" * 32, start, count)
    if not found or not start <= nonce < start + count or all_hits[nonce - start] != hit:
        bad += 1
        print("  TARAMA en kolay hedefte tutarsız: %r %d" % (found, nonce))
    print("  tarama: sınır hedefi, bir eksiği ve en kolay hedef denetlendi")
    return bad


def verify_ergo_vector(miner, ref):
    """Ergo'nun resmî vektörü (yükseklik 614.400): çekirdek aynı isabeti vermeli, tarama o nonce'u
    Ergo'nun hedefiyle (isabet < b, yani isabet <= b - 1) bulmalıdır. Hata sayısını döndürür."""
    bad = 0
    msg = bytes.fromhex(ref.ERGO_MSG)
    nonce = int(ref.ERGO_NONCE, 16)
    want = bytes.fromhex(ref.ERGO_HIT)
    if miner.hits(msg, nonce, 1)[0] != want:
        bad += 1
        print("  ERGO VEKTÖRÜ TUTMUYOR: isabet")
    found, got_nonce, hit = miner.scan(msg, (ref.ERGO_B - 1).to_bytes(32, "big"), nonce, 1)
    if not found or got_nonce != nonce or hit != want:
        bad += 1
        print("  ERGO VEKTÖRÜ TUTMUYOR: tarama %r %d" % (found, got_nonce))
    if miner.scan(msg, (int.from_bytes(want, "big") - 1).to_bytes(32, "big"), nonce, 1)[0]:
        bad += 1
        print("  ERGO VEKTÖRÜ: isabetin altındaki hedef karşılandı")
    print("  Ergo vektörü: isabet ve tarama denetlendi (nonce %s)" % ref.ERGO_NONCE)
    return bad


def bench(miner, seconds, rng):
    """Tarama hızını ölçer: (tur boyu, nonce/sn). Hedef sıfırdır: aralığın tamamı taranır."""
    msg = bytes(rng.randrange(256) for _ in range(32))
    target = bytes(32)
    batch = 1 << 10
    while True:
        started = time.perf_counter()
        miner.scan(msg, target, 0, batch)
        if time.perf_counter() - started >= 0.1 or batch >= 1 << 26:
            break
        batch *= 2
    total, start = 0, 1 << 40
    began = time.perf_counter()
    while time.perf_counter() - began < seconds:
        miner.scan(msg, target, start, batch)
        start += batch
        total += batch
    return batch, total / (time.perf_counter() - began)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--cekirdek", default=DEFAULT_KERNEL, metavar="DOSYA", help="çekirdek kaynağı")
    parser.add_argument("--referans", default=DEFAULT_REFERENCE, metavar="DOSYA", help="bağımsız Python referansı")
    parser.add_argument("--liste", action="store_true", help="aygıtları listele ve çık")
    parser.add_argument("--aygit", type=int, default=0, metavar="I", help="aygıt indeksi (--liste)")
    parser.add_argument("--n", type=int, metavar="N", help="tablo boyu (eleman; varsayılan %d)" % DEFAULT_N)
    parser.add_argument("--yukseklik", type=int, metavar="H",
                        help="tablo tohumu: 4 baytlık büyük-endian yükseklik (varsayılan %d)" % DEFAULT_HEIGHT)
    parser.add_argument("--parca-us", type=int, metavar="K", help="parça boyunu 2^K elemana zorla")
    parser.add_argument("--dilim", type=int, default=1 << 16, metavar="E", help="kurma dilimi (eleman)")
    parser.add_argument("--tohum", type=int, default=1, help="rastgele sınama girdilerinin tohumu")
    parser.add_argument("--dogrulamasiz", action="store_true", help="referansla karşılaştırmayı atla")
    parser.add_argument("--ergo-vektoru", action="store_true",
                        help="Ergo'nun resmî vektörünü sına (N = 70.464.240, 2,1 GiB tablo)")
    parser.add_argument("--zincir", choices=CHAIN_NETWORKS, metavar="AĞ",
                        help="zincirin sabitleriyle sına (%s): ağın tablo boyu, zincirin M'si, bağımsız betiğin "
                             "tohumları ve vektörleri; --n, --yukseklik ve --ergo-vektoru ile birlikte verilmez"
                             % ", ".join(CHAIN_NETWORKS))
    parser.add_argument("--zincir-betigi", default=DEFAULT_CHAIN, metavar="DOSYA",
                        help="zincirin PoW vektör betiği (--zincir için)")
    parser.add_argument("--olcum", type=float, default=0.0, metavar="SN", help="tarama hızını SN saniye ölç")
    args = parser.parse_args(argv)
    if args.zincir and (args.n is not None or args.yukseklik is not None or args.ergo_vektoru):
        parser.error("--zincir tablo boyunu ve tohumları ağdan alır: --n, --yukseklik ve --ergo-vektoru ile birlikte verilmez")

    try:
        lib = load_library()
        devs = devices(lib)
    except (OSError, CLError) as e:
        print("OpenCL kullanılamıyor: %s" % e, file=sys.stderr)
        return 2
    if args.liste:
        for i, d in enumerate(devs):
            print(i, device_name(lib, d))
        return 0
    if not 0 <= args.aygit < len(devs):
        print("aygıt %d yok (%d aygıt var)" % (args.aygit, len(devs)), file=sys.stderr)
        return 2
    ref = load_reference(args.referans)
    with open(args.cekirdek, encoding="utf-8") as f:
        source = f.read()
    n = DEFAULT_N if args.n is None else args.n
    height = DEFAULT_HEIGHT if args.yukseklik is None else args.yukseklik
    if args.ergo_vektoru:
        n, height = ref.ERGO_N, ref.ERGO_HEIGHT
    # Kurulacak tablolar: (tohum, o tabloda sınanacak zincir vektörleri ya da None).
    m, tables = ref.ergo_m(), [(height.to_bytes(4, "big"), None)]
    if args.zincir:
        try:
            pv = load_module("pow_vektor", args.zincir_betigi)
        except (OSError, ImportError, SyntaxError) as e:
            # Yüklenemeyen betik bir ortam ya da kullanım hatasıdır (2), doğrulama hatası (1) değil.
            print("zincirin vektör betiği yüklenemedi (%s): %s" % (args.zincir_betigi, e), file=sys.stderr)
            return 2
        try:
            n, m, tables = chain_cases(pv, args.zincir)
        except (CLError, pv.VectorError) as e:
            print("zincirin vektörleri alınamadı: %s" % e, file=sys.stderr)
            return 2
        if args.dogrulamasiz:
            tables = tables[:1]  # yalnızca ölçüm: genesis döneminin tablosu yeter
    rng = random.Random(args.tohum)
    try:
        miner = Miner(lib, devs[args.aygit], source)
        print("aygıt %d: %s | bellek %d MiB | tek ayırma sınırı %d MiB | derleme %.1f sn" % (
            args.aygit, miner.name, miner.mem >> 20, miner.max_alloc >> 20, miner.compile_seconds))
        if args.zincir:
            print("zincir: %s, N = %d, zincirin M'si, %d tohum" % (args.zincir, n, len(tables)))
        bad, rate_line = 0, None
        for index, (h, cases) in enumerate(tables):
            took = miner.build_table(n, h, m, args.parca_us, args.dilim)
            print("tablo: tohum %s, N = %d (%.1f MiB), 2^%d elemanlık %d parça, kurma %.2f sn (%.2f M eleman/sn)" % (
                h.hex(), n, n * ELEM_BYTES / 2 ** 20, miner.shift, len(miner.chunks), took, n / took / 1e6))
            if not args.dogrulamasiz:
                if index == 0:
                    bad += verify(miner, ref, n, h, m, rng)
                    if args.ergo_vektoru:
                        bad += verify_ergo_vector(miner, ref)
                if cases is not None:
                    bad += verify_chain_vectors(miner, cases)
            if index == 0 and args.olcum > 0:
                # Ölçüm ilk tabloda yapılır: zincir kipinde bu genesis döneminin tablosudur.
                batch, rate = bench(miner, args.olcum, rng)
                rate_line = "tarama: tur boyu %d, %.2f MH/s" % (batch, rate / 1e6)
        if not args.dogrulamasiz:
            print("doğrulama:", "TAMAM" if bad == 0 else "%d HATA" % bad)
        if rate_line is not None:
            print(rate_line)
    except CLError as e:
        print("hata: %s" % e, file=sys.stderr)
        return 2
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
