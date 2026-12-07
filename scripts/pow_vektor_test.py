"""scripts/pow_vektor.py sınamaları.

Kullanım (depo kökünden): python3 -I scripts/pow_vektor_test.py

Yalnızca standart kitaplık kullanır. Zincirin M'sinin SHA256 özeti ile ilk ve son elemanı bu dosyada
elle sabitlenmiştir; betikten ayrı olarak bash ve OpenSSL ile de hesaplanmıştır. Başlık düzeni ve blok
kimliği zincirin gerçek genesis bloklarına bağlanır: core/testdata/<ağ>_vector.json dosyalarındaki
alanlardan kurulan başlığın kimliği dosyadaki özetle aynı olmalıdır (o dosyaları Go testi Go kodunun
hesabıyla, scripts/genesis_vektor.py kendi hesabıyla karşılaştırır).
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
SCRIPT = HERE / "pow_vektor.py"
VECTORS = ROOT / "core" / "testdata" / "autolykos" / "pow_vectors.json"

sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
_spec = importlib.util.spec_from_file_location("pow_vektor", str(SCRIPT))
pv = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(pv)
av = pv.av

CHAIN_M_SHA256 = "c32e512202a4d22d4fa5ec32eb869dc63d9e188471481956dc168e3caa714704"
CHAIN_M_BLAKE2B256 = "a1b5bdd40f5343bef0d10e8eab04db1cfa976d8ccbdb50c42c70831ff382b4d8"
CHAIN_M_FIRST = "9b7a5b959a1fc5e23d86567c117c0f848a5ab3ffcd8dba40303c7168120ee6ad"
CHAIN_M_LAST = "1fed1f1960b98af6ac709dfc7b97d987f827d223edfe9aaf38770c43fbaf4a32"

# Sayılar sabit durur: listelerden biri sessizce kısalırsa sınama kırmızıya döner.
EXPECTED_VECTORS = 21
EXPECTED_SEEDS = 33
EXPECTED_BOUNDARY = 9

# Genesis vektörleri (scripts/genesis_vektor.py üretir): başlık düzenini zincirin gerçek kimliğine
# bağlar. Dosyadan okunur: genesis'ler yeniden kazıldığında (madde 7, A2b) sınama onları izler.
GENESIS_DIR = ROOT / "core" / "testdata"
GENESIS_NETWORKS = ("regtest", "testnet")  # mainnet'in genesis'i lansmana kadar yoktur

# field(etiket) baytları, elle yazılmış: uzunluk (4 bayt büyük-endian) ‖ etiketin ASCII baytları.
MSG_PREFIX = "0000000f" "514254432d504f572d4d53472d7631"
M_PREFIX = "0000000d" "514254432d504f572d4d2d7631"

FIELDS = {"nonce": 0x0102030405060708, "version": 1, "height": 0x1112131415161718,
          "timestamp": 0x2122232425262728, "bits": 0x31323334,
          "prev_hash": bytes(range(0x40, 0x60)), "merkle_root": bytes(range(0x60, 0x80))}
HEADER = pv.header_bytes(**FIELDS)


def vector_text():
    return VECTORS.read_text(encoding="utf-8").replace("\r\n", "\n")


def flipped(data, position):
    out = bytearray(data)
    out[position] ^= 0x01
    return bytes(out)


def sample_header(height, nonce=7):
    fields = dict(FIELDS)
    fields.update(height=height, nonce=nonce)
    return pv.header_bytes(**fields)


class ChainMTest(unittest.TestCase):
    def test_m(self):
        m = pv.chain_m()
        self.assertEqual(m, pv.CHAIN_M)
        self.assertEqual(len(m), 8192)
        self.assertEqual(hashlib.sha256(m).hexdigest(), CHAIN_M_SHA256)
        self.assertEqual(av.blake2b256(m).hex(), CHAIN_M_BLAKE2B256)
        self.assertEqual((m[:32].hex(), m[-32:].hex()), (CHAIN_M_FIRST, CHAIN_M_LAST))
        # Tanım elle: eleman i = SHA256(00 00 00 0d ‖ "QBTC-POW-M-v1" ‖ i (4 bayt büyük-endian)).
        for i, counter in ((0, b"\x00\x00\x00\x00"), (1, b"\x00\x00\x00\x01"), (255, b"\x00\x00\x00\xff")):
            want = hashlib.sha256(b"\x00\x00\x00\x0dQBTC-POW-M-v1" + counter).digest()
            self.assertEqual(m[32 * i:32 * i + 32], want, i)
        self.assertEqual(len({m[32 * i:32 * i + 32] for i in range(256)}), 256)

    def test_differs_from_ergo(self):
        ergo = av.ergo_m()
        self.assertEqual(len(ergo), len(pv.CHAIN_M))
        self.assertNotEqual(pv.CHAIN_M, ergo)
        self.assertNotEqual(av.blake2b256(pv.CHAIN_M), av.blake2b256(ergo))
        # Aynı msg, nonce, tohum ve N ile Ergo'nun M'si başka isabet verir: Ergo sabitleriyle
        # bulunan çözüm bu zincirde geçmez.
        msg, h = pv.pow_message(HEADER), b"\x00\x00\x00\x01"
        self.assertNotEqual(av.hit(msg, HEADER[:8], h, 1024, pv.CHAIN_M), av.hit(msg, HEADER[:8], h, 1024, ergo))

    def test_tags(self):
        self.assertEqual((pv.MSG_TAG, pv.M_TAG), (b"QBTC-POW-MSG-v1", b"QBTC-POW-M-v1"))
        self.assertEqual(pv.field(b""), b"\x00\x00\x00\x00")
        self.assertEqual(pv.field(b"abc"), b"\x00\x00\x00\x03abc")
        self.assertEqual(pv.field(pv.M_TAG).hex(), M_PREFIX)
        self.assertEqual(pv.field(pv.MSG_TAG).hex(), MSG_PREFIX)
        self.assertEqual(bytes.fromhex(M_PREFIX)[4:].decode("ascii"), "QBTC-POW-M-v1")
        self.assertEqual(bytes.fromhex(MSG_PREFIX)[4:].decode("ascii"), "QBTC-POW-MSG-v1")
        # Bayt düzeyinde örnek (betiğin belge dizgisindeki): M'nin ilk elemanı ve bir msg.
        self.assertEqual(hashlib.sha256(bytes.fromhex(M_PREFIX + "00000000")).hexdigest(), CHAIN_M_FIRST)
        self.assertEqual(hashlib.sha256(bytes.fromhex(M_PREFIX + "000000ff")).hexdigest(), CHAIN_M_LAST)
        self.assertEqual(hashlib.sha256(bytes.fromhex(MSG_PREFIX) + HEADER[8:]).digest(), pv.pow_message(HEADER))
        for bad in ("abc", bytearray(b"abc"), None, 3):
            with self.assertRaises(pv.VectorError):
                pv.field(bad)


class HeaderTest(unittest.TestCase):
    def test_layout(self):
        self.assertEqual(len(HEADER), 96)
        self.assertEqual(HEADER.hex(), "0102030405060708" "00000001" "1112131415161718" "2122232425262728"
                         "31323334" + bytes(range(0x40, 0x80)).hex())
        self.assertEqual(HEADER[pv.HEIGHT_FIELD].hex(), "1112131415161718")
        self.assertEqual(pv.NONCE_SIZE, 8)

    def test_block_id_matches_genesis(self):
        for network in GENESIS_NETWORKS:
            genesis = json.loads((GENESIS_DIR / ("%s_vector.json" % network)).read_text(encoding="utf-8"))
            self.assertEqual(genesis["network"], network)
            # Genesis: sürüm 1, yükseklik 0, önceki özet 32 sıfır bayt.
            header = pv.header_bytes(nonce=genesis["nonce"], version=1, height=0,
                                     timestamp=genesis["timestamp"], bits=int(genesis["bits"], 16),
                                     prev_hash=bytes(32), merkle_root=bytes.fromhex(genesis["merkle_root"]))
            self.assertEqual(pv.block_id(header).hex(), genesis["hash"], network)
            self.assertEqual(pv.block_id(header), hashlib.sha256(hashlib.sha256(header).digest()).digest())
            self.assertEqual(len(genesis["hash"]), 64)

    def test_rejects_bad_fields(self):
        bad_values = {
            "nonce": (-1, 2 ** 64, 1.0, "1", None, True),
            "version": (-1, 2 ** 32, 1.0, None, True),
            "height": (-1, 2 ** 63, 1.0, "0", None, False),
            "timestamp": (-1, 2 ** 63, 1.0, None),
            "bits": (-1, 2 ** 32, "1d00ffff", None),
            "prev_hash": (bytes(31), bytes(33), b"", "00" * 32, bytearray(32), None),
            "merkle_root": (bytes(31), bytes(33), b"", "00" * 32, bytearray(32), None),
        }
        for key, values in bad_values.items():
            for value in values:
                fields = dict(FIELDS)
                fields[key] = value
                with self.assertRaises(pv.VectorError, msg="%s=%r" % (key, value)):
                    pv.header_bytes(**fields)
        limits = dict(FIELDS)
        limits.update(nonce=2 ** 64 - 1, version=2 ** 32 - 1, height=2 ** 63 - 1, timestamp=2 ** 63 - 1,
                      bits=2 ** 32 - 1)
        self.assertEqual(pv.header_bytes(**limits)[:32].hex(), "ff" * 12 + "7f" + "ff" * 7 + "7f" + "ff" * 11)
        for function in (pv.block_id, pv.pow_message):
            for bad in (HEADER[:-1], HEADER + b"\x00", b"", bytearray(HEADER), HEADER.hex(), None):
                with self.assertRaises(pv.VectorError):
                    function(bad)


class MessageTest(unittest.TestCase):
    def test_definition(self):
        want = hashlib.sha256(b"\x00\x00\x00\x0fQBTC-POW-MSG-v1" + HEADER[8:]).digest()
        self.assertEqual(pv.pow_message(HEADER), want)
        self.assertEqual(len(HEADER[8:]), 88)

    def test_nonce_is_not_committed(self):
        base_msg, base_id = pv.pow_message(HEADER), pv.block_id(HEADER)
        for position in range(8):
            other = flipped(HEADER, position)
            self.assertEqual(pv.pow_message(other), base_msg, position)
            self.assertNotEqual(pv.block_id(other), base_id, position)

    def test_every_other_byte_is_committed(self):
        seen = {pv.pow_message(HEADER)}
        ids = {pv.block_id(HEADER)}
        for position in range(8, 96):
            other = flipped(HEADER, position)
            seen.add(pv.pow_message(other))
            ids.add(pv.block_id(other))
        self.assertEqual((len(seen), len(ids)), (89, 89))


class SeedTest(unittest.TestCase):
    def test_networks(self):
        self.assertEqual(pv.NETWORKS, (("mainnet", 1440, 2 ** 26), ("testnet", 60, 2 ** 26), ("regtest", 4, 1024)))
        self.assertEqual((pv.MAINNET_EPOCH_SECONDS, pv.TESTNET_EPOCH_SECONDS, pv.TARGET_SPACING), (86400, 3600, 60))
        for _, epoch_blocks, table_size in pv.NETWORKS:
            self.assertGreaterEqual(epoch_blocks, 2)  # E - 1 ile 0 ayrı yükseklik olsun
            self.assertTrue(1 <= table_size <= av.MAX_N)

    def test_boundaries(self):
        for name, e, _ in pv.NETWORKS:
            last = 2 ** 32 * e - 1
            for height, want in ((0, "00000000"), (e - 1, "00000000"), (e, "00000001"), (e + 1, "00000001"),
                                 (2 * e - 1, "00000001"), (2 * e, "00000002"), (last - e, "fffffffe"),
                                 (last - e + 1, "ffffffff"), (last, "ffffffff")):
                self.assertEqual(pv.seed(height, e).hex(), want, (name, height))
            for height in (last + 1, 2 ** 63 - 1, -1, -e, -2 ** 63):
                with self.assertRaises(pv.VectorError, msg=(name, height)):
                    pv.seed(height, e)
            self.assertEqual(pv.boundary_heights(e), (0, e - 1, e, e + 1, last))
            self.assertEqual(pv.seed_heights(e)[-4:], (last + 1, 2 ** 63 - 1, -1, -2 ** 63))

    def test_rejects_bad_arguments(self):
        for height in (1.0, "1", None, True, b"\x00"):
            with self.assertRaises(pv.VectorError, msg=repr(height)):
                pv.seed(height, 4)
        for epoch_blocks in (0, -1, 1.0, "4", None, True):
            with self.assertRaises(pv.VectorError, msg=repr(epoch_blocks)):
                pv.seed(0, epoch_blocks)
        self.assertEqual(pv.seed(2 ** 32 - 1, 1).hex(), "ffffffff")  # E = 1: her blok ayrı dönem
        with self.assertRaises(pv.VectorError):
            pv.seed(2 ** 32, 1)


class HitTest(unittest.TestCase):
    def test_composition(self):
        for height, e, n in ((0, 4, 1024), (3, 4, 1024), (4, 4, 1024), (1441, 1440, 2 ** 26)):
            header = sample_header(height)
            want = av.hit(pv.pow_message(header), header[:8], pv.seed(height, e), n, pv.CHAIN_M)
            self.assertEqual(pv.pow_hit(header, height, e, n), want)
            self.assertEqual(len(want), 32)

    def test_nonce_changes_hit_only(self):
        a, b = sample_header(4, nonce=0), sample_header(4, nonce=2 ** 64 - 1)
        self.assertEqual(pv.pow_message(a), pv.pow_message(b))
        self.assertNotEqual(pv.pow_hit(a, 4, 4, 1024), pv.pow_hit(b, 4, 4, 1024))

    def test_parameters_change_hit(self):
        header = sample_header(4)
        base = pv.pow_hit(header, 4, 4, 1024)
        self.assertNotEqual(pv.pow_hit(header, 4, 4, 1023), base)  # N
        self.assertNotEqual(pv.pow_hit(header, 4, 5, 1024), base)  # E: aynı yükseklik başka dönemde
        self.assertEqual(pv.pow_hit(header, 4, 3, 1024), base)  # 4 // 3 = 4 // 4: aynı dönem, aynı isabet

    def test_height_must_match_header(self):
        e = 4
        for declared, height in ((5, 4), (5, 6), (e, e + 1), (e - 1, e), (e, e - 1), (0, 1), (1, 0)):
            with self.assertRaisesRegex(pv.VectorError, "başlıktaki yükseklik", msg=(declared, height)):
                pv.pow_hit(sample_header(declared), height, e, 1024)
        with self.assertRaisesRegex(pv.VectorError, "negatif"):
            pv.pow_hit(sample_header(0), -1, e, 1024)
        with self.assertRaisesRegex(pv.VectorError, "sığmıyor"):
            pv.pow_hit(sample_header(2 ** 32 * e), 2 ** 32 * e, e, 1024)
        for n in (0, av.MAX_N + 1):
            with self.assertRaises(pv.VectorError):
                pv.pow_hit(sample_header(0), 0, e, n)


class VectorFileTest(unittest.TestCase):
    def test_committed_file(self):
        expected = av.serialize(pv.build())
        av.check(VECTORS.read_bytes().decode("utf-8"), expected)
        av.check(vector_text().replace("\n", "\r\n"), expected)  # Windows'ta çekilmiş kopya

    def test_document(self):
        doc = pv.build()
        self.assertEqual(av.serialize(doc), vector_text())
        self.assertEqual(list(doc), ["generator", "msg_tag", "m_tag", "msg_prefix", "m_prefix", "m_first", "m_last",
                                     "m_sha256", "m_blake2b256", "networks", "vectors", "seeds", "target_boundary"])
        self.assertEqual((doc["generator"], doc["msg_tag"], doc["m_tag"]),
                         ("scripts/pow_vektor.py", "QBTC-POW-MSG-v1", "QBTC-POW-M-v1"))
        self.assertEqual((doc["msg_prefix"], doc["m_prefix"]), (MSG_PREFIX, M_PREFIX))
        self.assertEqual((doc["m_first"], doc["m_last"]), (CHAIN_M_FIRST, CHAIN_M_LAST))
        self.assertEqual((doc["m_sha256"], doc["m_blake2b256"]), (CHAIN_M_SHA256, CHAIN_M_BLAKE2B256))
        self.assertEqual(doc["networks"], {"mainnet": {"epoch_blocks": 1440, "table_size": 2 ** 26},
                                           "testnet": {"epoch_blocks": 60, "table_size": 2 ** 26},
                                           "regtest": {"epoch_blocks": 4, "table_size": 1024}})

        vectors = doc["vectors"]
        self.assertEqual(len(vectors), EXPECTED_VECTORS)
        self.assertEqual(len({vector["name"] for vector in vectors}), len(vectors))
        self.assertEqual(len({vector["hit"] for vector in vectors}), len(vectors))
        self.assertEqual(len({vector["id"] for vector in vectors}), len(vectors))
        for vector in vectors:
            self.assertEqual(list(vector), ["name", "network", "height", "version", "timestamp", "bits",
                                            "prev_hash", "merkle_root", "nonce", "header", "id", "msg", "seed",
                                            "hit"])
            self.assertEqual([len(vector[key]) for key in ("bits", "prev_hash", "merkle_root", "nonce", "header",
                                                           "id", "msg", "seed", "hit")],
                             [8, 64, 64, 16, 192, 64, 64, 8, 64])
            e, n = doc["networks"][vector["network"]]["epoch_blocks"], doc["networks"][vector["network"]]["table_size"]
            header = bytes.fromhex(vector["header"])
            # Dosyadaki alanlardan yeniden kurulan başlık ve ondan hesaplanan her değer.
            self.assertEqual(header, pv.header_bytes(
                nonce=int(vector["nonce"], 16), version=vector["version"], height=vector["height"],
                timestamp=vector["timestamp"], bits=int(vector["bits"], 16),
                prev_hash=bytes.fromhex(vector["prev_hash"]), merkle_root=bytes.fromhex(vector["merkle_root"])))
            self.assertEqual(vector["id"], hashlib.sha256(hashlib.sha256(header).digest()).hexdigest())
            self.assertEqual(vector["msg"], hashlib.sha256(b"\x00\x00\x00\x0fQBTC-POW-MSG-v1" + header[8:]).hexdigest())
            self.assertEqual(vector["seed"], (vector["height"] // e).to_bytes(4, "big").hex())
            self.assertEqual(vector["hit"], av.hit(bytes.fromhex(vector["msg"]), header[:8],
                                                   bytes.fromhex(vector["seed"]), n, pv.CHAIN_M).hex())
            self.assertEqual(vector["version"], 1)

        for name, e, _ in pv.NETWORKS:
            mine = [vector for vector in vectors if vector["network"] == name]
            self.assertEqual([vector["height"] for vector in mine], [0, e - 1, e, e + 1, 2 ** 32 * e - 1, e, e])
            self.assertEqual([vector["seed"] for vector in mine],
                             ["00000000", "00000000", "00000001", "00000001", "ffffffff", "00000001", "00000001"])
            # E yüksekliğindeki üç vektör aynı başlığın üç nonce'udur: msg aynı, nonce ve isabet farklı.
            same = [mine[2], mine[5], mine[6]]
            self.assertEqual(len({vector["msg"] for vector in same}), 1)
            self.assertEqual([vector["nonce"] for vector in same[1:]], ["0" * 16, "f" * 16])
            self.assertEqual(len({vector["header"][16:] for vector in same}), 1)
            self.assertEqual(len({vector["msg"] for vector in mine}), 5)

    def test_seeds(self):
        doc = pv.build()
        seeds = doc["seeds"]
        self.assertEqual(len(seeds), EXPECTED_SEEDS)
        for name, e, _ in pv.NETWORKS:
            mine = [(entry["height"], entry["seed"]) for entry in seeds if entry["network"] == name]
            self.assertEqual(mine, [(0, "00000000"), (e - 1, "00000000"), (e, "00000001"), (e + 1, "00000001"),
                                    (2 ** 32 * e - 1, "ffffffff"), (2 * e - 1, "00000001"), (2 * e, "00000002"),
                                    (2 ** 32 * e, None), (2 ** 63 - 1, None), (-1, None), (-2 ** 63, None)])
        for entry in seeds:
            self.assertEqual(list(entry), ["network", "height", "seed"])

    def test_target_boundary(self):
        doc = pv.build()
        hits = {vector["name"]: int(vector["hit"], 16) for vector in doc["vectors"]}
        boundary = doc["target_boundary"]
        self.assertEqual(len(boundary), EXPECTED_BOUNDARY)
        for index, (name, e, _) in enumerate(pv.NETWORKS):
            vector = "%s-h%d" % (name, e)
            hit = hits[vector]
            # Kural isabet <= hedef: eşitlik kabul, bir eksiği ret, bir fazlası kabul.
            self.assertEqual(boundary[3 * index:3 * index + 3], [
                {"vector": vector, "target": "%064x" % hit, "meets": True},
                {"vector": vector, "target": "%064x" % (hit - 1), "meets": False},
                {"vector": vector, "target": "%064x" % (hit + 1), "meets": True}])

    def test_check_reports_difference(self):
        text = vector_text()
        expected = av.serialize(pv.build())
        first_hit = pv.build()["vectors"][0]["hit"]
        with self.assertRaisesRegex(pv.VectorError, "farklı"):
            av.check(text.replace(first_hit, first_hit[:-1] + ("0" if first_hit[-1] != "0" else "1")), expected)
        with self.assertRaisesRegex(pv.VectorError, "farklı"):
            av.check(text.replace('"meets": false', '"meets": true', 1), expected)
        with self.assertRaisesRegex(pv.VectorError, "farklı"):
            av.check(text.replace('"seed": null', '"seed": "00000000"', 1), expected)
        with self.assertRaisesRegex(pv.VectorError, "satır"):
            av.check(text + "\n", expected)
        with self.assertRaises(pv.VectorError):
            av.check(json.dumps(json.loads(text)), expected)  # aynı içerik, farklı biçim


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
        self.assertIn(CHAIN_M_SHA256, out)
        with tempfile.TemporaryDirectory() as tmp:
            bad = pathlib.Path(tmp) / "bad.json"
            bad.write_bytes(vector_text().replace('"seed": "ffffffff"', '"seed": "fffffffe"', 1).encode("ascii"))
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
            changed = vector_text().replace(CHAIN_M_SHA256, "00" * 32).encode("ascii")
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
