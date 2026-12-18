"""scripts/olcum_birlestir.py sınamaları.

Kullanım (depo kökünden): python3 -I scripts/olcum_birlestir_test.py

Yalnızca standart kitaplık kullanır. Beklenen süre sayıları Go tarafındaki sınamadakilerle aynıdır
(genesismine_test.go TestLaunchSearchSeconds): 0x1d00ffff hedefinde beklenen deneme sayısı
2^48 / 65535 ≈ 4,295 milyardır; 60 sn için ~71,6 MH/s gerekir, 17,4 MH/s'lik kartta ~247 sn sürer.
"""

import contextlib
import importlib.util
import io
import json
import pathlib
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
SCRIPT = HERE / "olcum_birlestir.py"

sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
_spec = importlib.util.spec_from_file_location("olcum_birlestir", str(SCRIPT))
ob = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(ob)

COMMIT = "0123456789abcdef0123456789abcdef01234567"
CAP = "0x1d00ffff"  # mainnet tavanı (core/params.go mainnetMaxPowLimitBits)
CAP_TRIES = 4295032833.0000153  # 2^256 / (tavan hedefi + 1) = 2^48 / 65535
SLOW = 17.4e6  # tavana kırpılan kart (GTX 1050 Ti ölçümü)
FAST = 3e9  # kırpılmayan kart; LaunchTargets başlangıç hedefini 0x1c061bbf seçer
FAST_BITS = "0x1c061bbf"
CLAMP_WARNING = "UYARI: başlangıç hedefi mainnet tavanında"


def bench(backend, median, start, floor, **changes):
    """qbtc -bench-hashrate'in yazdığı parçanın (benchreport.go benchReport) geçerli bir örneği."""
    r = {
        "schema": 2,
        "time_utc": "2026-12-18T10:00:00Z",
        "commit": COMMIT,
        "modified": False,
        "go_version": "go1.22.3",
        "os": "linux",
        "arch": "amd64",
        "network": "testnet",
        "pow_table_size": 1 << 26,
        "backend": backend,
        "non_gpu_allowed": False,
        "run_seconds": 60,
        "warmup_runs": 1,
        "runs_hash_per_sec": [0.99 * median, median, 1.01 * median],
        "median_hash_per_sec": median,
        "min_hash_per_sec": 0.99 * median,
        "max_hash_per_sec": 1.01 * median,
        "spread_pct": 2.0,
        "mainnet_start_bits": start,
        "mainnet_floor_bits": floor,
        "reproduce": "go build -tags opencl -o qbtc . && ./qbtc -network testnet -bench-hashrate 1m0s -bench-runs 3",
    }
    if backend == "gpu":
        r["kernel_sha256"] = "ab" * 32
        r["round_size"] = 1 << 20
        r["device"] = {"index": 0, "name": "kart", "type": "GPU", "platform": "platform", "driver": "1.0"}
    else:
        r["threads"] = 8
    r.update(changes)
    return r


class CompactTest(unittest.TestCase):
    def test_targets(self):
        cases = [
            (CAP, 0xFFFF << 208),
            (FAST_BITS, 0x061BBF << 200),
            ("0x200fffff", 0x0FFFFF << 232),
            ("0x03123456", 0x123456),
            ("0x02123456", 0x1234),
            ("0x01120000", 0x12),
        ]
        for bits, want in cases:
            with self.subTest(bits=bits):
                self.assertEqual(ob.compact_target(bits), want)

    def test_undecodable(self):
        # İşaret biti kurulu, mantisi sıfır ya da değeri sıfıra inen hedef.
        for bits in ("0x1d800000", "0x1dffffff", "0x1d000000", "0x00000000", "0x01000001", "0x00123456"):
            with self.subTest(bits=bits):
                self.assertIsNone(ob.compact_target(bits))
                self.assertIsNone(ob.expected_seconds(bits, SLOW))


class ExpectedSecondsTest(unittest.TestCase):
    def test_fixed_values(self):
        cases = [
            (CAP, SLOW, 246.840967),
            (CAP, CAP_TRIES / 60, 60.0),
            ("0x1c00ffff", 256 * SLOW, 246.840967),
            ("0x200fffff", 16, 1.000001),
            (FAST_BITS, FAST, 60.000145),
        ]
        for bits, rate, want in cases:
            with self.subTest(bits=bits, rate=rate):
                self.assertAlmostEqual(ob.expected_seconds(bits, rate), want, delta=1e-6 * want)

    def test_cap_needs_about_71_6_megahash(self):
        # Tavan hedefinde bugünkü blok aralığını (60 sn) tutturan hashrate: bundan yavaş her kartta hedef
        # tavandır. 60 burada yalnızca hesabın örneğidir; betik blok aralığını taşımaz.
        spacing = 60
        self.assertAlmostEqual(CAP_TRIES / spacing / 1e6, 71.58388, places=5)
        self.assertGreater(ob.expected_seconds(CAP, 71.5e6), spacing)
        self.assertLess(ob.expected_seconds(CAP, 71.7e6), spacing)

    def test_target_out_of_range(self):
        # 256 bite sığmayan hedef (büyük üs): süre hesaplanmaz. 0x2100ffff 256 bite sığan en büyük üstür.
        self.assertIsNone(ob.expected_seconds("0x2200ffff", SLOW))
        self.assertIsNone(ob.expected_seconds("0xff00ffff", SLOW))
        self.assertAlmostEqual(ob.expected_seconds("0x2100ffff", 1.0), 65536 / 65535, places=9)


class MergeTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.dir = pathlib.Path(self._tmp.name)

    def write(self, name, doc):
        path = self.dir / name
        path.write_text(json.dumps(doc), encoding="utf-8")
        return str(path)

    def args(self, gpu, cpu):
        return [str(self.dir / "rapor.json"), self.write("gpu.json", gpu), self.write("cpu.json", cpu), "Linux 6.1", "0.10.0"]

    def run_main(self, gpu, cpu):
        """Betiği süreç içinde koşturur; (çıkış kodu, stdout, stderr) döndürür."""
        out, err = io.StringIO(), io.StringIO()
        argv, code = sys.argv, 0
        sys.argv = [str(SCRIPT)] + self.args(gpu, cpu)
        try:
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                ob.main()
        except SystemExit as e:
            code = e.code
        finally:
            sys.argv = argv
        return code, out.getvalue(), err.getvalue()

    def report(self):
        return json.loads((self.dir / "rapor.json").read_text(encoding="utf-8"))

    def test_clamped_card(self):
        gpu, cpu = bench("gpu", SLOW, CAP, CAP), bench("cpu", 2000.0, CAP, CAP)
        code, out, err = self.run_main(gpu, cpu)
        self.assertEqual((code, err), (0, ""))
        self.assertIn("Mainnet önerisi: başlangıç 0x1d00ffff, taban 0x1d00ffff", out)
        self.assertIn("beklenen süresi: 247 sn\n", out)
        self.assertIn(CLAMP_WARNING, out)
        # Uyarı rapora girmez: rapor parçaları olduğu gibi taşır, alanları değişmedi.
        report = self.report()
        self.assertEqual(sorted(report), ["cpu", "gpu", "gpu_hashrate_mi", "kernel", "liboqs", "not", "schema", "temiz_agac"])
        self.assertEqual((report["schema"], report["gpu"], report["cpu"]), (2, gpu, cpu))
        self.assertEqual((report["gpu_hashrate_mi"], report["temiz_agac"], report["kernel"], report["liboqs"]),
                         (True, True, "Linux 6.1", "0.10.0"))

    def test_unclamped_card(self):
        code, out, err = self.run_main(bench("gpu", FAST, FAST_BITS, CAP), bench("cpu", 2000.0, CAP, CAP))
        self.assertEqual((code, err), (0, ""))
        self.assertIn("beklenen süresi: 60 sn\n", out)
        # İşlemci parçasının hedefi tavandadır (tablosuz, yavaş); uyarı yalnızca GPU ölçümüne bakar.
        self.assertNotIn(CLAMP_WARNING, out)
        self.assertNotIn("UYARI", out)
        # Betik blok aralığını yazmaz: tek kaynağı core/params.go'dur (lansman aracı günlüğüne yazar), burada
        # elle tutulan bir kopyası aralık değişirse sessizce yanlış kalırdı.
        self.assertNotIn("blok aralığı", out)

    def test_undecodable_start_bits(self):
        code, out, err = self.run_main(bench("gpu", SLOW, "0x1d800000", CAP), bench("cpu", 2000.0, CAP, CAP))
        self.assertEqual((code, err), (0, ""))
        self.assertIn("UYARI: başlangıç hedefi (0x1d800000) çözülemedi", out)
        self.assertNotIn("beklenen süresi:", out)
        self.assertTrue((self.dir / "rapor.json").exists())

    def test_other_warnings_unchanged(self):
        gpu = bench("gpu", FAST, FAST_BITS, CAP, modified=True, network="regtest", pow_table_size=1024, spread_pct=12.5)
        cpu = bench("cpu", 2000.0, CAP, CAP, network="regtest", pow_table_size=1024)
        code, out, _ = self.run_main(gpu, cpu)
        self.assertEqual(code, 0)
        for text in ("commit edilmemiş değişiklik", "mainnet'in tablo boyuyla (67108864) yapılmadı", "yayılım %12.5"):
            self.assertIn("UYARI", out)
            self.assertIn(text, out)
        self.assertFalse(self.report()["temiz_agac"])

    def test_invalid_part_writes_no_report(self):
        cases = [
            ("bits", bench("gpu", SLOW, "1d00ffff", CAP), bench("cpu", 2000.0, CAP, CAP), "0x ile 8 hex hane değil"),
            ("ortanca", bench("gpu", SLOW, CAP, CAP, median_hash_per_sec=0), bench("cpu", 2000.0, CAP, CAP), "pozitif sonlu"),
            ("şema", bench("gpu", SLOW, CAP, CAP, schema=1), bench("cpu", 2000.0, CAP, CAP), "bilinmeyen şema"),
            ("aygıt", bench("gpu", SLOW, CAP, CAP, device={"type": "CPU"}), bench("cpu", 2000.0, CAP, CAP), "GPU değil"),
            ("commit", bench("gpu", SLOW, CAP, CAP), bench("cpu", 2000.0, CAP, CAP, commit="f" * 40), "farklı commit"),
            ("ağ", bench("gpu", SLOW, CAP, CAP), bench("cpu", 2000.0, CAP, CAP, pow_table_size=1024), "farklı ağlarda"),
        ]
        for name, gpu, cpu, text in cases:
            with self.subTest(name=name):
                code, out, err = self.run_main(gpu, cpu)
                self.assertEqual((code, out), (1, ""))
                self.assertIn("HATA: ", err)
                self.assertIn(text, err)
                self.assertFalse((self.dir / "rapor.json").exists())

    def test_command_line(self):
        # scripts/gpu-olcum.sh betiği ayrı süreç olarak, yalıtılmış kipte çağırır.
        args = self.args(bench("gpu", SLOW, CAP, CAP), bench("cpu", 2000.0, CAP, CAP))
        done = subprocess.run([sys.executable, "-I", str(SCRIPT)] + args, capture_output=True, text=True, timeout=60)
        self.assertEqual((done.returncode, done.stderr), (0, ""))
        self.assertIn("247 sn", done.stdout)
        self.assertIn("UYARI", done.stdout)
        self.assertEqual(self.report()["gpu"]["mainnet_start_bits"], CAP)
        done = subprocess.run([sys.executable, "-I", str(SCRIPT)] + args[:3], capture_output=True, text=True, timeout=60)
        self.assertEqual((done.returncode, done.stdout), (1, ""))


if __name__ == "__main__":
    unittest.main()
