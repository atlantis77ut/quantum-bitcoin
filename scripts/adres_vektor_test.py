"""scripts/adres_vektor.py sınamaları.

Kullanım (depo kökünden): python3 -I scripts/adres_vektor_test.py

Yalnızca standart kitaplık kullanır. Betiğin ürettiği dosyayı (address/testdata/vectors.json) Go
tarafında address paketinin sınamaları okur; burada betiğin kendisi sınanır: dosyayı bayt bayt
yeniden üretmesi, değişmiş dosyayı reddetmesi, çözücünün yazım hatalarını ve başka ağın adresini
geri çevirmesi, kuralların öteki bağımsız betiklerle (genesis, cüzdan) tutması.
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
SCRIPT = HERE / "adres_vektor.py"
VECTORS = ROOT / "address" / "testdata" / "vectors.json"

sys.dont_write_bytecode = True  # betikleri yüklemek depoda scripts/__pycache__ bırakmasın


def load(name):
    spec = importlib.util.spec_from_file_location(name, str(HERE / (name + ".py")))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


av = load("adres_vektor")
gv = load("genesis_vektor")

NETWORKS = ("mainnet", "testnet", "regtest")


def vector_text():
    return VECTORS.read_text(encoding="utf-8").replace("\r\n", "\n")


def sample_id(label):
    return av.account_id(av.rule_key(label))


class RuleTest(unittest.TestCase):
    def test_account_id_by_hand(self):
        # Kural betiğin işlevleri kullanılmadan, belgedeki bayt düzeninden: 0000000c ‖ "QBTC-ADDR-v1" ‖
        # açık anahtar.
        for key in (b"", b"\x00", bytes(32), av.rule_key("elle hesap")):
            digest = hashlib.sha256(bytes.fromhex("0000000c") + b"QBTC-ADDR-v1" + key).hexdigest()
            self.assertEqual(av.account_id(key), "01" + digest)
            self.assertTrue(av.is_account_id(av.account_id(key)))
        # Etiketsiz özet (eski biçimin kuralı) değildir.
        self.assertNotEqual(av.account_id(b"")[2:], hashlib.sha256(b"").hexdigest())
        self.assertEqual((av.ACCOUNT_SIZE, av.ACCOUNT_TYPE, av.PUBLIC_KEY_SIZE), (33, 1, 1952))
        self.assertEqual(len(av.rule_key("boy")), 1952)

    def test_address_shape(self):
        identifier = sample_id("biçim")
        self.assertEqual(av.HRP, {"mainnet": "kuant", "testnet": "tkuant", "regtest": "rkuant"})
        for network in NETWORKS:
            text = av.encode_address(network, identifier)
            # Önek + ayırıcı + 53 veri + 6 sağlama karakteri; ilk veri karakteri tür baytının üst 5 bitidir.
            self.assertEqual(len(text), len(av.HRP[network]) + 1 + 53 + 6)
            self.assertTrue(text.startswith(av.HRP[network] + "1q"))
            self.assertEqual(text, text.lower())
            self.assertEqual(av.decode_address(network, text), identifier)
            self.assertEqual(av.decode_address(network, text.upper()), identifier)
            self.assertFalse(av.is_account_id(text))
        # Testnet ve regtest adresleri hesap kimliğiyle aynı uzunluktadır (66): ayrımı uzunluk yapmaz.
        self.assertEqual(len(av.encode_address("testnet", identifier)), len(identifier))

    def test_account_id_forms(self):
        good = sample_id("kimlik")
        self.assertTrue(av.is_account_id(good))
        for bad in (good.upper(), good[2:], good[:-1], good + "0", "00" + good[2:], "02" + good[2:],
                    "QBTC" + good[4:], "QBTC" + "a" * 40, " " + good[1:], good[:-1] + "g", "", "SYSTEM_REWARD"):
            self.assertFalse(av.is_account_id(bad), bad)
            for network in NETWORKS:
                with self.assertRaises(av.VectorError, msg=bad):
                    av.encode_address(network, bad)
        with self.assertRaises(av.VectorError):
            av.encode_address("devnet", good)
        with self.assertRaises(av.VectorError):
            av.decode_address("devnet", av.encode_address("mainnet", good))


class DecodeTest(unittest.TestCase):
    def rejected(self, network, text, msg=None):
        with self.assertRaises(av.VectorError, msg=msg or text):
            av.decode_address(network, text)

    def test_every_single_substitution_is_rejected(self):
        identifier = sample_id("tek karakter")
        for network in NETWORKS:
            text = av.encode_address(network, identifier)
            start = text.rindex("1") + 1
            tried = 0
            for i in range(start, len(text)):
                for c in av.ALPHABET:
                    if c != text[i]:
                        self.rejected(network, text[:i] + c + text[i + 1:])
                        tried += 1
            self.assertEqual(tried, 59 * 31)
            # Önekteki tek harf değişikliği, komşu iki karakterin yer değiştirmesi, tek karakter
            # ekleme ve silme.
            for i in range(start - 1):
                for c in "abcdefghijklmnopqrstuvwxyz":
                    if c != text[i]:
                        for on in NETWORKS:
                            self.rejected(on, text[:i] + c + text[i + 1:])
            for i in range(len(text) - 1):
                if text[i] != text[i + 1]:
                    self.rejected(network, text[:i] + text[i + 1] + text[i] + text[i + 2:])
            for i in range(len(text)):
                self.rejected(network, text[:i] + text[i + 1:])
                self.rejected(network, text[:i] + "q" + text[i:])

    def test_wrong_network(self):
        identifier = sample_id("yanlış ağ")
        for source in NETWORKS:
            text = av.encode_address(source, identifier)
            for target in NETWORKS:
                if source == target:
                    self.assertEqual(av.decode_address(target, text), identifier)
                else:
                    self.rejected(target, text)
            # Önek sağlamaya dahildir: öneki başka ağınkiyle değiştirmek ya da başına harf eklemek yetmez.
            data = text[text.rindex("1"):]
            for target in NETWORKS:
                if source != target:
                    self.rejected(target, av.HRP[target] + data)

    def test_case_and_surroundings(self):
        text = av.encode_address("testnet", sample_id("harf"))
        mixed = text[:8] + text[8:].upper()
        self.assertNotIn(mixed, (text, text.upper()))
        for bad in (mixed, " " + text, text + " ", text + "\n", "\t" + text, text + text, "kuantbtc:" + text,
                    text + "\x00", chr(0xFEFF) + text):
            self.rejected("testnet", bad)

    def test_type_length_and_padding(self):
        raw = bytes.fromhex(sample_id("tür ve uzunluk"))
        for network in NETWORKS:
            hrp = av.HRP[network]
            for kind in range(256):
                text = av.bech32m_encode(hrp, av.to_base32(bytes([kind]) + raw[1:]))
                if kind == av.ACCOUNT_TYPE:
                    self.assertEqual(av.decode_address(network, text), raw.hex())
                else:
                    self.rejected(network, text, "tür %02x" % kind)
            for size in range(0, 49):
                payload = (raw * 2)[:size]
                text = av.bech32m_encode(hrp, av.to_base32(payload))
                if size == av.ACCOUNT_SIZE:
                    self.assertEqual(av.decode_address(network, text), raw.hex())
                else:
                    self.rejected(network, text, "%d bayt" % size)
            values = av.to_base32(raw)
            self.assertEqual(len(values), 53)
            self.rejected(network, av.bech32m_encode(hrp, values[:-1] + [values[-1] | 1]), "dolgu biti")
            self.rejected(network, av.bech32m_encode(hrp, values + [0]), "fazladan değer")
            # Bech32 sağlaması (BIP-173, sabit 1) taşıyan aynı veri Bech32m adresi değildir.
            self.rejected(network, av.bech32m_encode(hrp, values, const=1), "Bech32 sağlaması")

    def test_bip350(self):
        av.check_bip350()
        # BIP-173'ün (Bech32) geçerli dizgeleri Bech32m değildir.
        for text in ("A12UEL5L", "a12uel5l", "abcdef1qpzry9x8gf2tvdw0s3jn54khce6mua7lmqqqxw", "?1ezyfcl"):
            with self.assertRaises(av.VectorError, msg=text):
                av.bech32m_decode(text)
            av.bech32m_decode(text, const=1)  # aynı dizge Bech32 sabitiyle geçerlidir


class FileTest(unittest.TestCase):
    def test_repository_file_is_reproduced(self):
        text = vector_text()
        av.check(text)
        av.check(text.replace("\n", "\r\n"))
        self.assertEqual(av.serialize(av.build()), text)
        doc = json.loads(text)
        self.assertEqual(doc["generator"], "scripts/adres_vektor.py")
        self.assertGreaterEqual(len(doc["decode_invalid"]), 40)

    def test_changed_file_is_rejected(self):
        text = vector_text()
        doc = json.loads(text)
        address = doc["accounts"][0]["addresses"]["mainnet"]
        self.assertEqual(text.count('"' + address + '"') >= 1, True)
        flipped = address[:-1] + ("q" if address[-1] != "q" else "p")
        for name, changed in (
            ("değişmiş adres", text.replace(address, flipped)),
            ("değişmiş kimlik", text.replace(doc["accounts"][0]["account_id"], "01" + "0" * 64)),
            ("satır sonu yok", text[:-1]),
            ("fazladan satır", text + "\n"),
            ("sıkıştırılmış", json.dumps(doc) + "\n"),
            ("alan sırası", json.dumps(dict(reversed(list(doc.items()))), indent=2) + "\n"),
            ("fazladan alan", av.serialize(dict(doc, extra=1))),
            ("eksik bölüm", av.serialize({k: v for k, v in doc.items() if k != "chain"})),
            ("boş", ""),
        ):
            with self.assertRaises(av.VectorError, msg=name):
                av.check(changed)

    def test_file_contents_hold_by_the_decoder(self):
        doc = json.loads(vector_text())
        for account in doc["accounts"]:
            for network, text in account["addresses"].items():
                self.assertEqual(av.decode_address(network, text), account["account_id"])
        for case in doc["decode_valid"]:
            self.assertEqual(av.decode_address(case["network"], case["text"]), case["account_id"])
            self.assertEqual(av.encode_address(case["network"], case["account_id"]), case["canonical"])
        for case in doc["decode_invalid"]:
            with self.assertRaises(av.VectorError, msg=case["why"]):
                av.decode_address(case["network"], case["text"])
        for case in doc["invalid_ids"]:
            self.assertFalse(av.is_account_id(case["text"]), case["why"])
        # Reddedilenler arasında görevde sayılan sınıflar vardır: yanlış ağ, eski biçim, bozuk sağlama.
        whys = " | ".join(case["why"] for case in doc["decode_invalid"])
        for needle in ("ağ", "eski", "sağlama", "karışık"):
            self.assertIn(needle, whys)

    def test_command_line(self):
        def run(*args):
            return subprocess.run([sys.executable, "-I", str(SCRIPT)] + list(args), stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE)

        ok = run("denetle", str(VECTORS))
        self.assertEqual(ok.returncode, 0, ok.stderr.decode("utf-8", "replace"))
        self.assertIn("tamam", ok.stdout.decode("utf-8", "replace"))
        printed = run("uret")
        self.assertEqual(printed.returncode, 0)
        self.assertEqual(printed.stdout.decode("utf-8"), vector_text())
        with tempfile.TemporaryDirectory() as tmp:
            path = pathlib.Path(tmp) / "vectors.json"
            self.assertEqual(run("uret", "-o", str(path)).returncode, 0)
            self.assertEqual(path.read_bytes().decode("utf-8"), vector_text())
            self.assertEqual(run("uret", "-o", str(path)).returncode, 0)  # aynı içerik: dokunulmaz
            changed = path.read_bytes().replace(b"kuant1", b"kuant2", 1)
            path.write_bytes(changed)
            self.assertEqual(run("denetle", str(path)).returncode, 1)
            self.assertEqual(run("uret", "-o", str(path)).returncode, 1)  # var olan dosyanın üzerine yazılmaz
            self.assertEqual(path.read_bytes(), changed)
            self.assertEqual(run("denetle", str(pathlib.Path(tmp) / "yok.json")).returncode, 1)


class CrossScriptTest(unittest.TestCase):
    """Hesap kimliği üç bağımsız betikte geçer; aynı kuralı söylemelidirler."""

    def test_genesis_script(self):
        self.assertEqual(gv.ACCOUNT_TYPE, "%02x" % av.ACCOUNT_TYPE)
        self.assertEqual(gv.TXID_TAG, av.TXID_TAG)
        for network in ("regtest", "testnet"):
            doc = json.loads((ROOT / "core" / "testdata" / (network + "_vector.json")).read_text(encoding="utf-8"))
            receiver = doc["receiver"]
            # Genesis alıcısı bir açık anahtardan türemez: tür baytı ‖ SHA-256(mesaj).
            self.assertEqual(receiver, "01" + hashlib.sha256(doc["message"].encode("ascii")).hexdigest())
            self.assertTrue(av.is_account_id(receiver))
            self.assertEqual(av.decode_address(network, av.encode_address(network, receiver)), receiver)
        self.assertTrue(av.is_account_id(gv.KAT_SENDER) and av.is_account_id(gv.KAT_RECEIVER))

    def test_chain_vector_with_the_genesis_script_layout(self):
        chain = json.loads(vector_text())["chain"]
        key = av.rule_key(chain["sender_public_key_rule"])
        self.assertEqual(av.account_id(key), chain["sender"])
        self.assertEqual(av.account_id(av.rule_key(chain["receiver_public_key_rule"])), chain["receiver"])
        self.assertEqual(av.decode_address(chain["network"], chain["sender_address"]), chain["sender"])
        self.assertEqual(av.decode_address(chain["network"], chain["receiver_address"]), chain["receiver"])
        # Gövde ve işlem kimliği genesis betiğinin ayrı yazılmış işlevleriyle de aynıdır.
        body = gv.tx_body(chain["sender"], chain["receiver"], chain["amount"], chain["fee"], chain["expiry_height"],
                          chain["nonce"], False, b"")
        self.assertEqual(body.hex(), chain["body"])
        self.assertEqual(len(body), 197)
        self.assertEqual(gv.tx_id(body, key, bytes.fromhex(chain["signature"])).hex(), chain["txid"])
        self.assertEqual(hashlib.sha256(gv.field(chain["sig_domain"].encode("ascii")) + body).hexdigest(),
                         chain["signing_sha256"])

    def test_wallet_vectors(self):
        doc = json.loads((ROOT / "wallet" / "testdata" / "vectors.json").read_text(encoding="utf-8"))
        self.assertGreaterEqual(len(doc["vectors"]), 8)
        for vector in doc["vectors"]:
            self.assertTrue(av.is_account_id(vector["account_id"]))
            self.assertEqual(av.encode_address(vector["network"], vector["account_id"]), vector["address"])
            self.assertEqual(av.decode_address(vector["network"], vector["address"]), vector["account_id"])


if __name__ == "__main__":
    unittest.main()
