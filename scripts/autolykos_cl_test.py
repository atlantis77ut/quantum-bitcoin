"""scripts/autolykos_cl.py sınamaları (OpenCL gerektirmeyen kısımlar).

Kullanım (depo kökünden): python3 -I scripts/autolykos_cl_test.py

Yalnızca standart kitaplık kullanır. Tablo planı ve job arabelleği gpu/autolykos.go'daki
karşılıklarıyla (autolykosPlan, autolykosJob) aynı değerleri vermelidir: beklenen değerler
gpu/autolykos_test.go'dakilerle aynıdır. Çekirdeğin kendisi CI'da bu betikle pocl üzerinde
(ayrı adım) ve Go testleriyle sınanır.
"""

import importlib.util
import pathlib
import sys
import unittest

HERE = pathlib.Path(__file__).resolve().parent
SCRIPT = HERE / "autolykos_cl.py"

sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
_spec = importlib.util.spec_from_file_location("autolykos_cl", str(SCRIPT))
acl = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(acl)

GTX1050 = 1023 << 20  # 4 GB'lık bir kartın bildirdiği tek ayırma sınırı


class PlanTest(unittest.TestCase):
    def test_valid_plans(self):
        cases = [
            (65536, 1 << 30, 25, [65536]),
            (1, 32, 0, [1]),
            (1 << 26, GTX1050, 24, [1 << 24] * 4),
            (70464240, GTX1050, 24, [1 << 24] * 4 + [3355376]),
            (5000, 32 << 10, 10, [1024] * 4 + [904]),
            (8192, 32 << 10, 10, [1024] * 8),
            (acl.MAX_N, 1 << 63, 31, [acl.MAX_N]),
        ]
        for n, max_alloc, shift, counts in cases:
            with self.subTest(n=n, max_alloc=max_alloc):
                self.assertEqual(acl.plan(n, max_alloc), (shift, counts))
                self.assertEqual(sum(counts), n)

    def test_forced_shift(self):
        self.assertEqual(acl.plan(5000, GTX1050, 10), (10, [1024] * 4 + [904]))
        self.assertEqual(acl.plan(65536, 32, 13), (13, [8192] * 8))

    def test_rejected(self):
        cases = [
            (0, 1 << 30, None),
            (acl.MAX_N + 1, 1 << 40, None),
            (16, 31, None),
            (8193, 32 << 10, None),
            (2143944600, GTX1050, None),
            (65537, 1 << 30, 13),
            (5000, 1 << 30, 32),
            (5000, 1 << 30, -1),
            (5000.0, 1 << 30, None),
        ]
        for n, max_alloc, forced in cases:
            with self.subTest(n=n, max_alloc=max_alloc, forced=forced):
                with self.assertRaises(acl.CLError):
                    acl.plan(n, max_alloc, forced)


class JobTest(unittest.TestCase):
    def test_words(self):
        msg = bytes(range(32))
        target = bytes(range(0x80, 0xA0))
        want = [
            0x0706050403020100, 0x0F0E0D0C0B0A0908, 0x1716151413121110, 0x1F1E1D1C1B1A1918,
            0x8081828384858687, 0x88898A8B8C8D8E8F, 0x9091929394959697, 0x98999A9B9C9D9E9F,
        ]
        self.assertEqual(acl.job_words(msg, target), b"".join(w.to_bytes(8, "little") for w in want))

    def test_sizes(self):
        for msg, target in ((bytes(31), bytes(32)), (bytes(32), bytes(33))):
            with self.assertRaises(acl.CLError):
                acl.job_words(msg, target)


class ConstantsTest(unittest.TestCase):
    def test_kernel_defaults_exist(self):
        self.assertTrue(pathlib.Path(acl.DEFAULT_KERNEL).is_file())
        self.assertTrue(pathlib.Path(acl.DEFAULT_REFERENCE).is_file())

    def test_layout_matches_kernel(self):
        """Çekirdeğin argüman düzeni betikteki sabitlerle tutmalı: sekiz tablo parçası ve 11
        sözcüklük çıktı."""
        source = pathlib.Path(acl.DEFAULT_KERNEL).read_text(encoding="utf-8")
        for i in range(acl.MAX_CHUNKS):
            self.assertIn("__global const ulong *t%d" % i, source)
        self.assertNotIn("*t%d" % acl.MAX_CHUNKS, source)
        self.assertIn("out[%d] = (uint)x3;" % (acl.OUT_WORDS - 1), source)
        for name in ("build", "scan", "hits"):
            self.assertIn("__kernel void %s(" % name, source)


if __name__ == "__main__":
    unittest.main()
