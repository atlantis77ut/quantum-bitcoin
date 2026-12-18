"""scripts/autolykos_cl.py sınamaları (OpenCL gerektirmeyen kısımlar).

Kullanım (depo kökünden): python3 -I scripts/autolykos_cl_test.py

Yalnızca standart kitaplık kullanır. Tablo planı ve job arabelleği gpu/autolykos.go'daki
karşılıklarıyla (autolykosPlan, autolykosJob) aynı değerleri vermelidir: beklenen değerler
gpu/autolykos_test.go'dakilerle aynıdır. Çekirdeğin kendisi CI'da bu betikle pocl üzerinde
(ayrı adım) ve Go testleriyle sınanır.

Zincir kipinin (--zincir) akışı burada sahte bir çekirdekle sınanır: sahte, isabetleri bağımsız
referansla (autolykos_vektor.py) kurulu tablonun kimliğinden hesaplar. Gerçek çekirdekle aynı akış
CI'da pocl üzerinde regtest ile, gerçek kartta elle mainnet ile koşar.
"""

import contextlib
import importlib.util
import io
import json
import pathlib
import sys
import unittest
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
SCRIPT = HERE / "autolykos_cl.py"
VECTORS = HERE.parent / "core" / "testdata" / "autolykos" / "pow_vectors.json"

sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
_spec = importlib.util.spec_from_file_location("autolykos_cl", str(SCRIPT))
acl = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(acl)
REF = acl.load_reference(acl.DEFAULT_REFERENCE)
PV = acl.load_module("pow_vektor", acl.DEFAULT_CHAIN)

GTX1050 = 1023 << 20  # 4 GB'lık bir kartın bildirdiği tek ayırma sınırı
MASK64 = (1 << 64) - 1
SEEDS = ("00000000", "00000001", "ffffffff")  # vektörlerin tohumları: ilk dönem, ikinci dönem, son dönem


class FakeMiner:
    """Çekirdeğin sahtesi (autolykos_cl.Miner'ın main ve doğrulamaların kullandığı yüzü): tablo
    elemanlarını ve isabetleri bağımsız referansla, kurulu tablonun kimliğinden (N, tohum, M) hesaplar.
    built kurulan tabloların sırasıdır."""

    built = []

    def __init__(self, lib=None, device=None, source=None):
        self.name, self.mem, self.max_alloc, self.compile_seconds = "sahte çekirdek", 4 << 30, 1 << 30, 0.0
        self.chunks, self.shift, self.n, self.h, self.m, self.cache = [], 0, 0, b"", b"", {}

    def identity(self, n, h, m):
        """Sahtenin kurduğu tablonun kimliği; bozuk çekirdek sahteleri bunu değiştirir."""
        return n, h, m

    def build_table(self, n, h, m, forced_shift=None, slice_elems=1 << 16):
        self.shift, counts = acl.plan(n, self.max_alloc, forced_shift)
        self.chunks = list(counts)
        self.n, self.h, self.m = self.identity(n, h, m)
        self.cache = {}
        type(self).built.append((n, h, m))
        return 0.5

    def element(self, index):
        return REF.blake2b256(index.to_bytes(4, "big") + self.h + self.m)

    def hit(self, msg, nonce):
        key = (msg, nonce)
        if key not in self.cache:
            self.cache[key] = REF.hit(msg, nonce.to_bytes(8, "big"), self.h, self.n, self.m)
        return self.cache[key]

    def hits(self, msg, start, count):
        return [self.hit(msg, (start + k) & MASK64) for k in range(count)]

    def scan(self, msg, target, start, count):
        for k in range(count):
            nonce = (start + k) & MASK64
            if self.hit(msg, nonce) <= target:
                return True, nonce, self.hit(msg, nonce)
        return False, 0, b""


def table(n, h, m):
    """Kimliği verilen tabloyu kurmuş sahte çekirdek."""
    miner = FakeMiner()
    miner.build_table(n, h, m)
    return miner


class StaleTableMiner(FakeMiner):
    """Dönem değişince tabloyu yeniden kurmayan bozuk çekirdek: ilk kurulan tohumda kalır."""

    def identity(self, n, h, m):
        return (n, h, m) if not self.h else (n, self.h, m)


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

    def test_chain_script_exists(self):
        self.assertTrue(pathlib.Path(acl.DEFAULT_CHAIN).is_file())
        self.assertEqual(acl.CHAIN_NETWORKS, tuple(name for name, _, _ in PV.NETWORKS))


def quiet(function, *args):
    """function'ı çıktısını yutarak çağırır; (sonuç, çıktı) döndürür."""
    out = io.StringIO()
    with contextlib.redirect_stdout(out):
        result = function(*args)
    return result, out.getvalue()


class ChainCasesTest(unittest.TestCase):
    """Zincir kipinin girdileri bağımsız betikten gelir: ağın tablo boyu, zincirin M'si, tohumlar ve vektörler."""

    def test_networks(self):
        for network, size in (("mainnet", 1 << 26), ("testnet", 1 << 26), ("regtest", 1024)):
            with self.subTest(network=network):
                n, m, tables = acl.chain_cases(PV, network)
                self.assertEqual(n, size)
                self.assertEqual(m, PV.CHAIN_M)
                self.assertEqual(len(m), 8192)
                self.assertNotEqual(m, REF.ergo_m())
                # İlk tablo 0 yüksekliğinin dönemidir: genesis ile 1. ve 2. blok onunla kazılır.
                self.assertEqual([seed.hex() for seed, _ in tables], list(SEEDS))
                self.assertEqual([len(cases) for _, cases in tables], [2, 4, 1])
                self.assertEqual(tables[0][1][0][0], "%s-h0" % network)

    def test_cases_are_the_committed_vectors(self):
        doc = json.loads(VECTORS.read_text(encoding="ascii"))
        for network in acl.CHAIN_NETWORKS:
            with self.subTest(network=network):
                _, _, tables = acl.chain_cases(PV, network)
                got = {name: (seed.hex(), msg.hex(), "%016x" % nonce, hit.hex())
                       for seed, cases in tables for name, msg, nonce, hit in cases}
                want = {v["name"]: (v["seed"], v["msg"], v["nonce"], v["hit"]) for v in doc["vectors"] if v["network"] == network}
                self.assertEqual(got, want)
                self.assertEqual(len(want), 7)

    def test_unknown_network(self):
        with self.assertRaises(acl.CLError):
            acl.chain_cases(PV, "anaag")


class ChainVectorsTest(unittest.TestCase):
    def test_right_table_passes(self):
        for network in ("mainnet", "regtest"):
            n, m, tables = acl.chain_cases(PV, network)
            for seed, cases in tables:
                with self.subTest(network=network, seed=seed.hex()):
                    bad, out = quiet(acl.verify_chain_vectors, table(n, seed, m), cases)
                    self.assertEqual(bad, 0)
                    self.assertIn("zincir vektörleri: %d vektör denetlendi (%s" % (len(cases), cases[0][0]), out)
                    self.assertNotIn("TUTMUYOR", out)

    def test_wrong_table_fails_every_vector(self):
        # Zincirin sabitlerinden herhangi biri tutmayan tablo: Ergo'nun M'si, başka ağın tablo boyu, başka dönem.
        n, m, tables = acl.chain_cases(PV, "mainnet")
        seed, cases = tables[0]
        wrong = {
            "Ergo'nun M'si": table(n, seed, REF.ergo_m()),
            "regtest'in tablo boyu": table(1024, seed, m),
            "ikinci dönemin tohumu": table(n, tables[1][0], m),
        }
        for name, miner in wrong.items():
            with self.subTest(name=name):
                bad, out = quiet(acl.verify_chain_vectors, miner, cases)
                self.assertGreaterEqual(bad, len(cases))
                for case in cases:
                    self.assertIn("ZİNCİR VEKTÖRÜ TUTMUYOR: %s isabet" % case[0], out)

    def test_target_below_the_hit_must_not_match(self):
        # Hedefi yok sayıp her nonce'u "buldum" diyen çekirdek: isabet doğru, tarama yanlış.
        class Liar(FakeMiner):
            def scan(self, msg, target, start, count):
                return True, start, self.hit(msg, start)

        n, m, tables = acl.chain_cases(PV, "regtest")
        seed, cases = tables[0]
        liar = Liar()
        liar.build_table(n, seed, m)
        bad, out = quiet(acl.verify_chain_vectors, liar, cases)
        self.assertEqual(bad, len(cases))
        self.assertEqual(out.count("isabetin altındaki hedef karşılandı"), len(cases))


class ChainMainTest(unittest.TestCase):
    """main akışı sahte çekirdekle: OpenCL gerekmez."""

    def run_main(self, argv, miner_class=FakeMiner):
        miner_class.built = []
        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(acl, "load_library", lambda: None), mock.patch.object(acl, "devices", lambda lib: ["sahte aygıt"]), \
                mock.patch.object(acl, "Miner", miner_class), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                code = acl.main(argv)
            except SystemExit as e:
                code = e.code
        return code, out.getvalue(), err.getvalue(), miner_class.built

    def test_mainnet_builds_a_table_per_seed(self):
        code, out, err, built = self.run_main(["--zincir", "mainnet"])
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(built, [(1 << 26, bytes.fromhex(seed), PV.CHAIN_M) for seed in SEEDS])
        self.assertIn("zincir: mainnet, N = 67108864, zincirin M'si, 3 tohum", out)
        self.assertIn("tablo: tohum 00000000, N = 67108864 (2048.0 MiB)", out)
        self.assertEqual(out.count("zincir vektörleri:"), 3)
        self.assertEqual(out.count("tablo: tohum "), 3)
        self.assertIn("doğrulama: TAMAM", out)
        # Rastgele girdili genel doğrulama (tablo, isabet, tarama) yalnızca ilk tabloda koşar.
        self.assertEqual(out.count("  tarama: sınır hedefi"), 1)

    def test_stale_table_is_caught_by_the_vectors(self):
        # Genel doğrulama yalnızca ilk tabloya bakar; dönem değişince yeniden kurulmayan tabloyu ikinci ve
        # üçüncü tohumun vektörleri yakalar.
        code, out, _, built = self.run_main(["--zincir", "regtest"], StaleTableMiner)
        self.assertEqual(code, 1)
        self.assertEqual([h.hex() for _, h, _ in built], list(SEEDS))
        self.assertIn("ZİNCİR VEKTÖRÜ TUTMUYOR: regtest-h4 isabet", out)
        self.assertNotIn("ZİNCİR VEKTÖRÜ TUTMUYOR: regtest-h0", out)
        self.assertRegex(out, "doğrulama: [0-9]+ HATA")

    def test_measurement_only_uses_the_genesis_table(self):
        code, out, err, built = self.run_main(["--zincir", "mainnet", "--dogrulamasiz", "--olcum", "0.01"])
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(built, [(1 << 26, bytes(4), PV.CHAIN_M)])
        self.assertIn("tarama: tur boyu ", out)
        self.assertNotIn("doğrulama:", out)

    def test_default_mode_is_unchanged(self):
        # --zincir verilmezse tablo Ergo'nun M'siyle ve verilen (ya da varsayılan) boy ve yükseklikle kurulur.
        code, _, err, built = self.run_main(["--dogrulamasiz"])
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(built, [(5000, (614400).to_bytes(4, "big"), REF.ergo_m())])
        code, _, _, built = self.run_main(["--dogrulamasiz", "--n", "4099", "--yukseklik", "7"])
        self.assertEqual((code, built), (0, [(4099, (7).to_bytes(4, "big"), REF.ergo_m())]))

    def test_table_that_does_not_fit_is_an_environment_error(self):
        # Mainnet tablosu (2 GiB) karta sığmazsa bu bir doğrulama hatası (1) değil ortam hatasıdır (2).
        class Small(FakeMiner):
            def build_table(self, n, h, m, forced_shift=None, slice_elems=1 << 16):
                raise acl.CLError("tablo %d bayt, aygıt belleği %d bayt" % (n * acl.ELEM_BYTES, 1 << 30))

        code, out, err, built = self.run_main(["--zincir", "mainnet"], Small)
        self.assertEqual((code, built), (2, []))
        self.assertIn("hata: tablo 2147483648 bayt, aygıt belleği 1073741824 bayt", err)
        self.assertNotIn("doğrulama", out)

    def test_chain_mode_takes_the_table_from_the_network(self):
        for extra in (["--n", "5000"], ["--yukseklik", "0"], ["--ergo-vektoru"]):
            with self.subTest(extra=extra):
                code, out, err, built = self.run_main(["--zincir", "mainnet"] + extra)
                self.assertEqual((code, out, built), (2, "", []))
                self.assertIn("birlikte verilmez", err)
        code, _, err, built = self.run_main(["--zincir", "anaag"])
        self.assertEqual((code, built), (2, []))

    def test_chain_script_that_cannot_be_loaded_is_an_environment_error(self):
        # Bulunamayan ya da Python olmayan vektör betiği yığın iziyle (çıkış 1 = "doğrulama tutmadı") değil,
        # ortam hatasıyla (2) biter ve hiçbir tablo kurulmaz.
        missing = str(SCRIPT.parent / "yok" / "pow_vektor.py")
        for path in (missing, str(SCRIPT.parent.parent / "core" / "testdata" / "autolykos" / "pow_vectors.json")):
            with self.subTest(path=path):
                code, out, err, built = self.run_main(["--zincir", "regtest", "--zincir-betigi", path])
                self.assertEqual((code, out, built), (2, "", []))
                self.assertIn("zincirin vektör betiği yüklenemedi", err)
                self.assertNotIn("Traceback", err)


if __name__ == "__main__":
    unittest.main()
