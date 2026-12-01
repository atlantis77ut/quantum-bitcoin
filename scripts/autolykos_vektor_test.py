"""scripts/autolykos_vektor.py sınamaları.

Kullanım (depo kökünden): python3 -I scripts/autolykos_vektor_test.py

Yalnızca standart kitaplık kullanır. Ergo'nun resmî vektörü ve calcN vektörleri
ergoplatform/ergo deposundaki AutolykosPowSchemeSpec.scala dosyasından alınmıştır.
"""

import hashlib
import importlib.util
import json
import pathlib
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent
SCRIPT = HERE / "autolykos_vektor.py"
VECTORS = ROOT / "core" / "testdata" / "autolykos" / "v2_vectors.json"

sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
_spec = importlib.util.spec_from_file_location("autolykos_vektor", str(SCRIPT))
av = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(av)

# secp256k1'in grup mertebesi: Ergo'da hedef b = q / zorluk.
SECP256K1_ORDER = 0xFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141

# Ergo'nun M sabitinin özetleri (bu dosyada elle sabitlenmiştir; iki ayrı özet fonksiyonuyla).
ERGO_M_BLAKE2B256 = "7ceb9f68dcbf0c5a6c4dc7737810d73766f1c9ec87e72dedd70638def097a930"
ERGO_M_SHA256 = "2726b4528192693660143c265d1fa90e4c62ab5e5c7d996f2db929b628e9a452"

# Vektör sayısı sabit durur: liste sessizce kısalırsa sınama kırmızıya döner.
EXPECTED_VECTORS = 45

MSG = bytes.fromhex(av.ERGO_MSG)
NONCE = bytes.fromhex(av.ERGO_NONCE)
H = av.ERGO_HEIGHT.to_bytes(4, "big")
M = av.ergo_m()


def vector_text():
    return VECTORS.read_text(encoding="utf-8").replace("\r\n", "\n")


class ErgoConstantsTest(unittest.TestCase):
    def test_m(self):
        self.assertEqual(len(M), 8192)
        for i in range(1024):
            self.assertEqual(int.from_bytes(M[8 * i:8 * i + 8], "big"), i)
        self.assertEqual(M[:16].hex(), "00000000000000000000000000000001")
        self.assertEqual(M[-8:].hex(), "00000000000003ff")
        self.assertEqual(av.blake2b256(M).hex(), ERGO_M_BLAKE2B256)
        self.assertEqual(hashlib.sha256(M).hexdigest(), ERGO_M_SHA256)

    def test_m_patterns(self):
        self.assertEqual(av.m_pattern("ergo"), M)
        first, last = av.m_pattern("ergo-first-byte-flipped"), av.m_pattern("ergo-last-byte-flipped")
        self.assertEqual((first[0], first[1:]), (0xFF, M[1:]))
        self.assertEqual((last[-1], last[:-1]), (0x00, M[:-1]))
        with self.assertRaises(av.VectorError):
            av.m_pattern("kuantbtc")

    def test_calc_n_vectors(self):
        # AutolykosPowSchemeSpec.scala, "calcN test vectors" (başlık sürümü 2).
        for height, n in ((500000, 67108864), (600000, 67108864), (600 * 1024, 70464240),
                          (650 * 1024, 73987410), (700000, 73987410), (788400, 81571035),
                          (1051200, 104107290), (4198400, 2143944600), (41984000, 2143944600)):
            self.assertEqual(av.ergo_calc_n(height), n, height)
        self.assertEqual(av.ergo_calc_n(0), 2 ** 26)
        self.assertEqual(av.ergo_calc_n(614399), 2 ** 26)
        self.assertEqual(av.ergo_calc_n(614400 + 51200 - 1), 70464240)
        self.assertEqual(av.ergo_calc_n(av.ERGO_HEIGHT), av.ERGO_N)
        self.assertLessEqual(av.ergo_calc_n(2 ** 31 - 1), av.MAX_N)
        for bad in (-1, 1.0, "614400", None, True):
            with self.assertRaises(av.VectorError):
                av.ergo_calc_n(bad)


class HitTest(unittest.TestCase):
    def test_official_vector(self):
        hit = av.hit(MSG, NONCE, H, av.ERGO_N, M)
        self.assertEqual(hit.hex(), av.ERGO_HIT)
        # Ergo'nun kuralı isabet < b; b o başlığın zorluğundan (16384) türetilir.
        self.assertEqual(SECP256K1_ORDER // 16384, av.ERGO_B)
        self.assertLess(int.from_bytes(hit, "big"), av.ERGO_B)

    def test_table_path(self):
        # Kazıcının yolu: tablo bir kez kurulur, isabet tablodan okunan elemanlarla hesaplanır.
        # Doğrulayıcının tablosuz hesabıyla aynı sonucu vermelidir.
        for n in (1, 2, 33, 257):
            table = [av.element(index, H, M) for index in range(n)]
            for nonce in (NONCE, bytes(8), b"\xff" * 8):
                indexes = av.indexes(MSG, nonce, H, n, M)
                self.assertEqual(len(indexes), 32)
                self.assertTrue(all(0 <= index < n for index in indexes))
                total = sum(table[index] for index in indexes)
                self.assertEqual(av.blake2b256(total.to_bytes(32, "big")), av.hit(MSG, nonce, H, n, M))

    def test_n_one(self):
        self.assertEqual(av.indexes(MSG, NONCE, H, 1, M), [0] * 32)
        total = 32 * av.element(0, H, M)
        self.assertEqual(av.hit(MSG, NONCE, H, 1, M), av.blake2b256(total.to_bytes(32, "big")))

    def test_element(self):
        digest = hashlib.blake2b(bytes.fromhex("00000007") + H + M, digest_size=32).digest()
        self.assertEqual(av.element(7, H, M), int.from_bytes(digest[1:], "big"))
        self.assertLess(av.element(7, H, M), 2 ** 248)
        # En büyük toplam 32 bayta sığar.
        self.assertEqual((av.K * (2 ** 248 - 1)).bit_length(), 253)

    def test_every_input_changes_hit(self):
        base = av.hit(MSG, NONCE, H, av.ERGO_N, M)
        seen = {base}

        def flipped(data, position):
            out = bytearray(data)
            out[position] ^= 0x01
            return bytes(out)

        variants = [(flipped(MSG, p), NONCE, H, av.ERGO_N, M) for p in (0, 15, 31)]
        variants += [(MSG, flipped(NONCE, p), H, av.ERGO_N, M) for p in (0, 7)]
        variants += [(MSG, NONCE, flipped(H, p), av.ERGO_N, M) for p in (0, 3)]
        variants += [(MSG, NONCE, H, n, M) for n in (av.ERGO_N - 1, av.ERGO_N + 1)]
        variants += [(MSG, NONCE, H, av.ERGO_N, flipped(M, p)) for p in (0, 4096, 8191)]
        for variant in variants:
            hit = av.hit(*variant)
            self.assertNotIn(hit, seen)
            seen.add(hit)
        self.assertEqual(av.hit(MSG, NONCE, H, av.ERGO_N, M), base)  # aynı girdi, aynı isabet

    def test_rejects_bad_inputs(self):
        good = {"msg": MSG, "nonce": NONCE, "h": H, "n": av.ERGO_N, "m": M}
        bad_values = {
            "msg": (MSG[:-1], MSG + b"\x00", b"", bytearray(MSG), av.ERGO_MSG, None),
            "nonce": (NONCE[:-1], NONCE + b"\x00", b"", 0x3105, None),
            "h": (H[:-1], H + b"\x00", b"", av.ERGO_HEIGHT, None),
            "n": (0, -1, av.MAX_N + 1, 2 ** 32, 2 ** 64, 1.0, "1", None, True),
            "m": (M[:-1], M + b"\x00", b"", bytearray(M), None),
        }
        for key, values in bad_values.items():
            for value in values:
                args = dict(good)
                args[key] = value
                for function in (av.hit, av.indexes):
                    with self.assertRaises(av.VectorError, msg="%s=%r" % (key, value)):
                        function(args["msg"], args["nonce"], args["h"], args["n"], args["m"])
        av.hit(MSG, NONCE, H, av.MAX_N, M)  # sınırın kendisi geçerlidir
        av.hit(MSG, NONCE, H, 1, M)


class VectorFileTest(unittest.TestCase):
    def test_committed_file(self):
        av.check(VECTORS.read_bytes().decode("utf-8"))
        av.check(vector_text().replace("\n", "\r\n"))  # Windows'ta çekilmiş kopya

    def test_document(self):
        doc = av.build()
        self.assertEqual(av.serialize(doc), vector_text())
        self.assertEqual(list(doc), ["generator", "m_blake2b256", "vectors"])
        self.assertEqual(doc["m_blake2b256"]["ergo"], ERGO_M_BLAKE2B256)
        self.assertEqual(sorted(doc["m_blake2b256"]), sorted(av.M_PATTERNS))
        self.assertEqual(len(set(doc["m_blake2b256"].values())), len(av.M_PATTERNS))
        vectors = doc["vectors"]
        self.assertEqual(len(vectors), EXPECTED_VECTORS)
        self.assertEqual(len({vector["name"] for vector in vectors}), len(vectors))
        self.assertEqual(len({vector["hit"] for vector in vectors}), len(vectors))
        self.assertEqual(vectors[0], {"name": "ergo-614400", "msg": av.ERGO_MSG, "nonce": av.ERGO_NONCE,
                                      "h": "00096000", "n": av.ERGO_N, "m": "ergo", "hit": av.ERGO_HIT})
        self.assertEqual({vector["m"] for vector in vectors}, set(av.M_PATTERNS))
        self.assertTrue({1, 2 ** 26, 2143944600, av.MAX_N} <= {vector["n"] for vector in vectors})
        self.assertTrue({"00000000", "ffffffff"} <= {vector["h"] for vector in vectors})
        for vector in vectors:
            self.assertEqual(list(vector), ["name", "msg", "nonce", "h", "n", "m", "hit"])
            self.assertEqual([len(vector[key]) for key in ("msg", "nonce", "h", "hit")], [64, 16, 8, 64])
            hit = av.hit(bytes.fromhex(vector["msg"]), bytes.fromhex(vector["nonce"]),
                         bytes.fromhex(vector["h"]), vector["n"], av.m_pattern(vector["m"]))
            self.assertEqual(hit.hex(), vector["hit"])

    def test_check_reports_difference(self):
        text = vector_text()
        with self.assertRaisesRegex(av.VectorError, "satır 11 farklı"):  # ilk vektörün msg satırı
            av.check(text.replace(av.ERGO_MSG, "00" * 32, 1))
        with self.assertRaisesRegex(av.VectorError, "farklı"):
            av.check(text.replace(av.ERGO_HIT, av.ERGO_HIT[:-1] + "b"))
        with self.assertRaisesRegex(av.VectorError, "satır"):
            av.check(text + "\n")
        with self.assertRaisesRegex(av.VectorError, "satır"):
            av.check(text[:len(text) // 2])
        with self.assertRaises(av.VectorError):
            av.check("")
        with self.assertRaises(av.VectorError):
            av.check(json.dumps(json.loads(text)))  # aynı içerik, farklı biçim


class CommandLineTest(unittest.TestCase):
    def run_script(self, *args):
        r = subprocess.run([sys.executable, "-I", str(SCRIPT)] + [str(a) for a in args],
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        return r.returncode, r.stdout.decode("utf-8"), r.stderr.decode("utf-8")

    def test_check(self):
        code, out, err = self.run_script("denetle", VECTORS)
        self.assertEqual((code, err), (0, ""))
        self.assertIn("tamam: ", out)
        self.assertIn("%d vektör" % EXPECTED_VECTORS, out)
        self.assertIn(av.ERGO_HIT, out)
        with tempfile.TemporaryDirectory() as tmp:
            bad = pathlib.Path(tmp) / "bad.json"
            bad.write_bytes(vector_text().replace("0000000000003104", "0000000000003107").encode("ascii"))
            code, out, err = self.run_script("denetle", bad, VECTORS, pathlib.Path(tmp) / "yok.json")
            self.assertEqual(code, 1)
            self.assertIn("tamam: ", out)  # geçerli dosya yine de denetlenir
            self.assertEqual(err.count("HATA: "), 2)
            self.assertIn("farklı", err)

    def test_produce(self):
        code, out, err = self.run_script("uret")
        self.assertEqual((code, out), (0, vector_text()))
        self.assertIn("%d vektör" % EXPECTED_VECTORS, err)
        with tempfile.TemporaryDirectory() as tmp:
            target = pathlib.Path(tmp) / "vektor.json"
            for _ in range(2):  # ikinci çağrı var olan dosyayı aynı bulur
                code, out, err = self.run_script("uret", "-o", target)
                self.assertEqual((code, err), (0, ""))
                self.assertEqual(target.read_bytes(), vector_text().encode("ascii"))
            changed = vector_text().replace(av.ERGO_HIT, "00" * 32).encode("ascii")
            target.write_bytes(changed)
            code, out, err = self.run_script("uret", "-o", target)
            self.assertEqual(code, 1)
            self.assertIn("üzerine yazılmadı", err)
            self.assertEqual(target.read_bytes(), changed)

    def test_usage(self):
        self.assertEqual(self.run_script()[0], 2)
        self.assertEqual(self.run_script("denetle")[0], 2)
        self.assertEqual(self.run_script("uret", "fazla")[0], 2)
        self.assertEqual(self.run_script("kaz")[0], 2)


if __name__ == "__main__":
    unittest.main()
