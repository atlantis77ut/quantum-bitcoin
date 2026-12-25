"""scripts/odeme_baglantisi_vektor.py sınamaları.

Kullanım (depo kökünden): python3 -I scripts/odeme_baglantisi_vektor_test.py

Yalnızca standart kitaplık kullanır. Betiğin ürettiği dosyayı (payuri/testdata/vectors.json) Go
tarafında payuri paketinin sınamaları okur; burada betiğin kendisi sınanır: dosyayı bayt bayt yeniden
üretmesi, değişmiş dosyayı reddetmesi, ayrıştırıcının yazım hatalarını, başka ağın adresini, tanınmayan
parametreyi ve geçersiz tutarı geri çevirmesi, tutar yazımının ayrı bir hesapla (decimal) tutması.
"""

import decimal
import hashlib
import importlib.util
import itertools
import json
import pathlib
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent
SCRIPT = HERE / "odeme_baglantisi_vektor.py"
VECTORS = ROOT / "payuri" / "testdata" / "vectors.json"

sys.dont_write_bytecode = True  # betikleri yüklemek depoda scripts/__pycache__ bırakmasın


def load(name):
    spec = importlib.util.spec_from_file_location(name, str(HERE / (name + ".py")))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


ov = load("odeme_baglantisi_vektor")
av = ov.av  # betiğin yüklediği adres betiği: hata sınıfı aynı nesnedir

NETWORKS = ("mainnet", "testnet", "regtest")
MAX = 2 ** 63 - 1
COIN = 10 ** 8


def vector_text():
    return VECTORS.read_text(encoding="utf-8").replace("\r\n", "\n")


def sample_id(label):
    return av.account_id(av.rule_key(label))


def sample_address(network, label="ödeme bağlantısı sınaması"):
    return av.encode_address(network, sample_id(label))


def numbers(label, count, limit):
    """Etiketten türeyen, yinelenebilir sayılar (0 <= n < limit)."""
    out = []
    for i in range(count):
        digest = hashlib.sha256(("%s/%d" % (label, i)).encode("utf-8")).digest()
        out.append(int.from_bytes(digest[:16], "big") % limit)
    return out


class AmountTest(unittest.TestCase):
    def rejected(self, text):
        with self.assertRaises(ov.LinkError, msg=repr(text)):
            ov.parse_amount(text)

    def test_constants(self):
        self.assertEqual((ov.SCHEME, ov.MAX_LENGTH, ov.AMOUNT_PARAMETER, ov.OPTIONAL_PREFIX, ov.OPTIONAL_NAME_MAX),
                         ("kuantbtc", 2048, "amount", "opt-", 32))
        self.assertEqual((ov.AMOUNT_DECIMALS, ov.COIN, ov.MAX_AMOUNT), (8, COIN, MAX))
        self.assertEqual((ov.ADDRESS_CLASS, ov.SYNTAX_CLASS), ("adres", "yazım"))

    def test_values_by_hand(self):
        for text, value in (("0", 0), ("0.0", 0), ("0.00000000", 0), ("1", COIN), ("1.0", COIN), ("0.00000001", 1),
                            ("0.1", COIN // 10), ("12.5", 1250000000), ("12.50", 1250000000), ("21000000", 21000000 * COIN),
                            ("92233720368", 92233720368 * COIN), ("92233720368.54775807", MAX)):
            self.assertEqual(ov.parse_amount(text), value, text)

    def test_against_decimal(self):
        # Aynı değer, betiğin tamsayı hesabından ayrı olarak ondalık sayıyla.
        for n in numbers("tutar", 400, MAX) + [1, 9, 10, 99999999, COIN - 1, COIN, COIN + 1, MAX - 1, MAX]:
            if n == 0:
                continue
            text = ov.short_amount(n)
            self.assertEqual(decimal.Decimal(text) * COIN, n, text)
            self.assertEqual(ov.parse_amount(text), n, text)
            # En kısa yazım: sondaki sıfır ve yalnız kalan nokta yoktur, baştaki sıfır yalnızca "0." içindedir.
            self.assertFalse(text.endswith(".") or ("." in text and text.endswith("0")), text)
            self.assertFalse(len(text) > 1 and text[0] == "0" and text[1] != ".", text)
            # Sondaki sıfırlarla yazılan aynı tutardır.
            if "." not in text:
                self.assertEqual(ov.parse_amount(text + ".00000000"), n)
            else:
                padded = text + "0" * (8 - len(text.split(".")[1]))
                self.assertEqual(ov.parse_amount(padded), n)

    def test_python_number_spellings_are_rejected(self):
        # int(), float() ve Decimal() bunların çoğunu sayı sayar; bağlantıda hiçbiri tutar değildir.
        for text in ("", " ", ".", ".5", "5.", "1.", "01", "00", "00.1", "-1", "-0", "+1", "1e3", "1E3", "0x10", "1_0", "1_000",
                     "1,5", "1.2.3", "1..2", "1.123456789", "1.000000000", " 1", "1 ", "1\n", "\t1", "١٢", "１２", "²", "1²",
                     "Infinity", "inf", "NaN", "nan", "1/2", "1%2E5", "%31", "0b1", "0o7", "1.5e-3", "--1", "1-", "٫5", "1٫5"):
            self.rejected(text)
        self.assertFalse(ov.is_digits(""))
        for text in ("١٢", "１２", "²", "1_0", "+1", " 1", "1 ", "-1", "1.0"):
            self.assertFalse(ov.is_digits(text), text)
        self.assertTrue(ov.is_digits("0123456789"))

    def test_bounds(self):
        self.assertEqual(ov.parse_amount("92233720368.54775807"), MAX)
        for text in ("92233720368.54775808", "92233720368.6", "92233720369", "92233720369.0", "100000000000", "184467440737.09551616",
                     "184467440737.09551617", "9" * 12, "9" * 30, "1" + "0" * 400):
            self.rejected(text)
        for value in (0, -1, MAX + 1, 2 ** 64):
            with self.assertRaises(ov.LinkError, msg=value):
                ov.short_amount(value)


class ParseTest(unittest.TestCase):
    def setUp(self):
        self.address = sample_address("testnet")
        self.account = sample_id("ödeme bağlantısı sınaması")

    def rejected(self, text, kind="yazım", network="testnet"):
        with self.assertRaises(ov.LinkError, msg=repr(text)) as raised:
            ov.parse_link(network, text)
        self.assertEqual(raised.exception.kind, kind, repr(text))

    def accepted(self, text, amount=0, ignored=0, network="testnet", address=None, account=None):
        got = ov.parse_link(network, text)
        self.assertEqual(got, {"address": address or self.address, "account_id": account or self.account, "amount": amount,
                               "ignored": ignored}, text)

    def test_shape(self):
        for network in NETWORKS:
            identifier = sample_id("biçim/" + network)
            address = av.encode_address(network, identifier)
            for text, amount in (("kuantbtc:" + address, 0), ("kuantbtc:" + address + "?amount=12.5", 1250000000),
                                 ("kuantbtc:" + address.upper() + "?amount=0.00000001", 1),
                                 ("KUANTBTC:" + address.upper() + "?AMOUNT=92233720368.54775807", MAX)):
                self.accepted(text, amount, network=network, address=address, account=identifier)
            for other in NETWORKS:
                if other != network:
                    self.rejected("kuantbtc:" + address, "adres", other)
                    self.rejected("kuantbtc:" + address + "?amount=1", "adres", other)
        with self.assertRaises(ValueError):
            ov.parse_link("devnet", "kuantbtc:" + self.address)

    def test_scheme_is_ascii_case_insensitive(self):
        seen = set()
        for mask in itertools.product((False, True), repeat=len(ov.SCHEME)):
            scheme = "".join(c.upper() if up else c for c, up in zip(ov.SCHEME, mask))
            seen.add(scheme)
            self.accepted(scheme + ":" + self.address + "?amount=1", COIN)
        self.assertEqual(len(seen), 256)
        # str.lower() ve casefold() bunları "kuantbtc" yapar ya da ona benzetir; hiçbiri şema değildir.
        kelvin = "\u212auantbtc"
        self.assertEqual(kelvin.lower(), "kuantbtc")
        for scheme in (kelvin, "\uff4buantbtc", "kuantbt\u0441", "kuantbtc\u200b", "KUANTBTC\u0307", "kuant", "kuantbtcx", "tkuantbtc",
                       "bitcoin", "web+kuantbtc", "", " kuantbtc", "kuantbtc ", "kuant-btc", "kuant.btc"):
            self.rejected(scheme + ":" + self.address)
        self.assertEqual(ov.lower_ascii("KUANTBTC\u212a\u0130I"), "kuantbtc\u212a\u0130i")
        self.assertEqual(ov.upper_ascii("kuantbtc\u0131\u00df"), "KUANTBTC\u0131\u00df")

    def test_address_case(self):
        upper = self.address.upper()
        self.accepted("kuantbtc:" + upper)
        self.accepted("kuantbtc:" + upper + "?amount=3", 3 * COIN)
        for mixed in (self.address[:9] + upper[9:], upper[:1] + self.address[1:], self.address[:-1] + upper[-1:],
                      upper[:7] + self.address[7:]):
            self.assertNotIn(mixed, (self.address, upper))
            self.rejected("kuantbtc:" + mixed, "adres")

    def test_every_single_character_change(self):
        link = "kuantbtc:" + self.address + "?amount=12.5"
        colon, question = link.index(":"), link.index("?")
        alphabet = "".join(chr(c) for c in range(0x20, 0x7F)) + "\n\t\u00e7\u212a"
        accepted = 0
        for i, old in enumerate(link):
            for new in alphabet:
                if new == old:
                    continue
                changed = link[:i] + new + link[i + 1:]
                try:
                    got = ov.parse_link("testnet", changed)
                except ov.LinkError:
                    continue
                accepted += 1
                # Alıcı hiçbir tek karakterlik değişiklikle değişmez: adresin sağlaması vardır.
                self.assertEqual(got["account_id"], self.account, changed)
                if i < colon:
                    self.assertEqual(new, old.upper(), changed)  # şemada yalnızca harf büyüklüğü
                    self.assertEqual(got["amount"], 1250000000)
                elif i <= question:
                    self.fail("adres bölgesindeki değişiklik kabul edildi: %r" % changed)
                elif link[i:].startswith(("amount=", "mount=", "ount=", "unt=", "nt=", "t=")) and old != "=":
                    self.assertEqual(new, old.upper(), changed)  # parametre adında yalnızca harf büyüklüğü
                    self.assertEqual(got["amount"], 1250000000)
                else:
                    # Tutarın sağlaması yoktur: değişen hane başka bir geçerli tutardır.
                    self.assertNotEqual(got["amount"], 1250000000, changed)
                    self.assertGreater(got["amount"], 0)
        self.assertGreater(accepted, 20)
        # Kırpılan bağlantı: adres bölgesindeki her kesim reddedilir; tutarın içindeki kesim başka bir
        # tutar ya da tutarsız bağlantı verir.
        kept = {}
        for size in range(len(link)):
            try:
                kept[size] = ov.parse_link("testnet", link[:size])["amount"]
            except ov.LinkError:
                pass
        self.assertEqual(kept, {question: 0, len(link) - 3: COIN, len(link) - 2: 12 * COIN})

    def test_unknown_parameters_invalidate_the_link(self):
        base = "kuantbtc:" + self.address
        for name in ("memo", "label", "message", "id", "tag", "dt", "req-foo", "req-amount", "r", "lightning", "note", "comment", "desc",
                     "payment_id", "paymentid", "invoice", "amount2", "amounts", "xamount", "opt", "opt_", "option", "opt-", "opt--a",
                     "opt-a_b", "opt-a.b", "opt-a%2d", "%61mount", "a%6dount", "amount%20", "", "=", "opt-" + "a" * 33):
            for query in ("?%s=1" % name, "?amount=1&%s=1" % name, "?%s=1&amount=1" % name, "?opt-a=1&%s=x" % name):
                self.rejected(base + query)
        self.accepted(base + "?opt-amount=5&opt-memo=x&opt-req-x=1", 0, 3)

    def test_optional_parameters(self):
        base = "kuantbtc:" + self.address
        for size in range(1, 33):
            self.accepted(base + "?opt-" + "a" * size + "=1", 0, 1)
            self.accepted(base + "?OPT-" + "9" * size + "=", 0, 1)
        self.accepted(base + "?opt-a=1&opt-b=2&amount=3&opt-c=", 3 * COIN, 3)
        self.accepted(base + "?opt-a-b-c=%41%2f%2F%00~._-zZ09", 0, 1)
        self.accepted(base + "?opt-a=" + "x" * (2048 - len(base) - len("?opt-a=")), 0, 1)
        self.rejected(base + "?opt-a=" + "x" * (2049 - len(base) - len("?opt-a=")))
        for bad in ("opt-a=1&opt-a=1", "opt-a=1&OPT-A=2", "opt-a=1&amount=1&Opt-A=", "amount=1&amount=1", "amount=1&AMOUNT=1",
                    "amount=1&amount=2", "amount=1&Amount=x", "opt-a", "opt-a&amount=1", "amount", "amount&opt-a=1", "opt-a==",
                    "opt-a=1=2", "opt-a=%", "opt-a=%4", "opt-a=%zz", "opt-a=a%4", "opt-a=a+b", "opt-a=a/b", "opt-a=a:b", "opt-a=a?b",
                    "opt-a=a#b", "opt-a=\"", "opt-a='", "opt-a=a;b", "opt-a=a,b", "opt-a=a@b", "opt-a=a!b", "opt-a=a*b", "opt-a=(a)",
                    "opt-a=[a]", "opt-a=a$b", "opt-a=a\\b", "opt-a=a|b", "opt-a=a^b", "opt-a=a`b", "opt-a={a}", "opt-a=<a>",
                    "", "&", "&&", "&amount=1", "amount=1&", "amount=1&&opt-a=1", "?amount=1"):
            self.rejected(base + "?" + bad)
        self.assertTrue(ov.is_optional_value(""))
        self.assertTrue(ov.is_optional_value("%41%ff%FF"))
        self.assertFalse(ov.is_optional_value("%4"))
        self.assertFalse(ov.is_optional_value("abc%"))

    def test_amount_in_a_link(self):
        base = "kuantbtc:" + self.address + "?amount="
        self.accepted(base + "12.50", 1250000000)
        self.accepted(base + "92233720368.54775807", MAX)
        for bad in ("", "0", "0.0", "0.00000000", "-1", "+1", "%2B1", "1%2E5", "1e3", "1,5", "1.123456789", "01", ".5", "5.", "1_0",
                    "92233720368.54775808", "184467440737.09551616", "184467440737.09551617", "9" * 30, "1?amount=2", "1#x", "1;2",
                    "1 ", " 1", "1\u00a0", "\u0661"):
            self.rejected(base + bad)

    def test_surroundings_and_other_uri_parts(self):
        link = "kuantbtc:" + self.address + "?amount=1"
        for bad in ("", " " + link, link + " ", link + "\n", link + "\r\n", "\t" + link, link + "\x00", link + "\x7f", "\ufeff" + link,
                    "<" + link + ">", '"' + link + '"', "kuantbtc://" + self.address, "kuantbtc:/" + self.address,
                    "kuantbtc:" + self.address + "/", "kuantbtc:" + self.address + "#amount=1", "kuantbtc:" + self.address + ";amount=1",
                    "kuantbtc:?amount=1", "kuantbtc:", "kuantbtc", self.address, self.address + "?amount=1", "kuantbtc:kuantbtc:" + self.address,
                    "kuantbtc:" + self.address[:20] + "%" + self.address[20:], "kuantbtc:" + self.address + "\u200b",
                    "kuantbtc\uff1a" + self.address, "kuantbtc:" + self.address + "?amount=1\u0661"):
            self.rejected(bad)
        # En çok 2048 bayt; uzunluk UTF-8 baytıyla ölçülür ve her şeyden önce denetlenir.
        fill = 2048 - len(link) - len("&opt-a=")
        self.accepted(link + "&opt-a=" + "x" * fill, COIN, 1)
        self.rejected(link + "&opt-a=" + "x" * (fill + 1))
        self.rejected("kuantbtc:" + self.address[:-1] + "?opt-a=" + "x" * 2048)  # adresi de bozuk: sınıf "yazım"

    def test_order_decides_the_class(self):
        broken = self.address[:-1] + ("q" if self.address[-1] != "q" else "p")
        self.rejected("kuantbtc:" + broken, "adres")
        self.rejected("kuantbtc:" + broken + "?memo=1", "adres")       # adres parametrelerden önce
        self.rejected("kuantbtc:" + broken + "?amount=0", "adres")
        self.rejected("kuantbtc:" + broken + "?amount=1\u00e7", "yazım")  # karakter kümesi adresten önce
        self.rejected("bitcoin:" + broken, "yazım")                     # şema adresten önce
        self.rejected("kuantbtc:" + broken + "/", "yazım")              # adres metninin biçimi çözmeden önce
        self.rejected("kuantbtc:" + self.address + "?memo=1&amount=0", "yazım")


class FormatTest(unittest.TestCase):
    def test_canonical_and_qr(self):
        for network in NETWORKS:
            address = sample_address(network, "üretim/" + network)
            self.assertEqual(ov.format_link(network, address, 0), "kuantbtc:" + address)
            self.assertEqual(ov.format_link(network, address.upper(), 0), "kuantbtc:" + address)
            self.assertEqual(ov.format_link(network, address, 1250000000), "kuantbtc:" + address + "?amount=12.5")
            self.assertEqual(ov.format_link(network, address, 10 * COIN), "kuantbtc:" + address + "?amount=10")
            self.assertEqual(ov.format_link(network, address, 100 * COIN), "kuantbtc:" + address + "?amount=100")
            self.assertEqual(ov.format_link(network, address, MAX), "kuantbtc:" + address + "?amount=92233720368.54775807")
            qr = ov.format_link(network, address, 1250000000, qr=True)
            # QR yazımı: şema ve sorgu küçük, adres büyük harf; adres bölümü QR'ın harf-rakam kümesindedir.
            self.assertEqual(qr, "kuantbtc:" + address.upper() + "?amount=12.5")
            self.assertTrue(all(c in "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ" for c in address.upper()))
            self.assertEqual(ov.parse_link(network, qr), ov.parse_link(network, ov.format_link(network, address, 1250000000)))
            for other in NETWORKS:
                if other != network:
                    with self.assertRaises(av.VectorError):
                        ov.format_link(other, address, 1)
            for amount in (-1, MAX + 1, 2 ** 64):
                with self.assertRaises(ov.LinkError, msg=amount):
                    ov.format_link(network, address, amount)
            with self.assertRaises(av.VectorError):
                ov.format_link(network, address[:-1], 1)
            with self.assertRaises(av.VectorError):
                ov.format_link(network, sample_id("üretim/" + network), 1)  # hesap kimliği adres değildir

    def test_round_trip(self):
        for i, amount in enumerate(numbers("gidiş dönüş", 300, MAX)):
            network = NETWORKS[i % 3]
            identifier = sample_id("gidiş dönüş/%d" % (i % 7))
            address = av.encode_address(network, identifier)
            for qr in (False, True):
                link = ov.format_link(network, address, amount, qr=qr)
                self.assertEqual(ov.parse_link(network, link),
                                 {"address": address, "account_id": identifier, "amount": amount, "ignored": 0})
                self.assertLessEqual(len(link), 110)


class FileTest(unittest.TestCase):
    def test_repository_file_is_reproduced(self):
        text = vector_text()
        expected = av.serialize(ov.build())
        self.assertEqual(expected, text)
        av.check(text, expected)
        av.check(text.replace("\n", "\r\n"), expected)
        doc = json.loads(text)
        self.assertEqual(doc["generator"], "scripts/odeme_baglantisi_vektor.py")
        self.assertEqual((doc["scheme"], doc["max_length"], doc["amount_parameter"], doc["optional_prefix"], doc["optional_name_max"],
                          doc["amount_decimals"], doc["max_amount"]), ("kuantbtc", 2048, "amount", "opt-", 32, 8, str(MAX)))
        self.assertEqual(doc["hrp"], {"mainnet": "kuant", "testnet": "tkuant", "regtest": "rkuant"})
        self.assertGreaterEqual(len(doc["format"]), 30)
        self.assertGreaterEqual(len(doc["parse_valid"]), 25)
        self.assertGreaterEqual(len(doc["parse_invalid"]), 120)
        self.assertGreaterEqual(len(doc["amounts"]["valid"]), 15)
        self.assertGreaterEqual(len(doc["amounts"]["invalid"]), 30)

    def test_changed_file_is_rejected(self):
        text = vector_text()
        expected = av.serialize(ov.build())
        doc = json.loads(text)
        address = doc["accounts"][0]["addresses"]["testnet"]
        flipped = address[:-1] + ("q" if address[-1] != "q" else "p")
        self.assertGreaterEqual(text.count(address), 2)
        for name, changed in (
            ("değişmiş adres", text.replace(address, flipped)),
            ("değişmiş tutar", text.replace('"amount": "1250000000"', '"amount": "1250000001"', 1)),
            ("değişmiş sınıf", text.replace('"class": "adres"', '"class": "yazım"', 1)),
            ("değişmiş şema", text.replace('"scheme": "kuantbtc"', '"scheme": "kuant"')),
            ("satır sonu yok", text[:-1]),
            ("fazladan satır", text + "\n"),
            ("sıkıştırılmış", json.dumps(doc) + "\n"),
            ("alan sırası", json.dumps(dict(reversed(list(doc.items()))), indent=2) + "\n"),
            ("fazladan alan", av.serialize(dict(doc, extra=1))),
            ("eksik bölüm", av.serialize({k: v for k, v in doc.items() if k != "amounts"})),
            ("eksik vektör", av.serialize(dict(doc, parse_invalid=doc["parse_invalid"][1:]))),
            ("boş", ""),
        ):
            self.assertNotEqual(changed, text, name)
            with self.assertRaises(av.VectorError, msg=name):
                av.check(changed, expected)

    def test_file_contents_hold_by_the_parser(self):
        doc = json.loads(vector_text())
        for account in doc["accounts"]:
            self.assertTrue(av.is_account_id(account["account_id"]))
            for network, text in account["addresses"].items():
                self.assertEqual(av.decode_address(network, text), account["account_id"])
        for case in doc["format"]:
            amount = int(case["amount"])
            self.assertEqual(ov.format_link(case["network"], case["address"], amount), case["link"], case["name"])
            self.assertEqual(ov.format_link(case["network"], case["address"], amount, qr=True), case["qr"], case["name"])
            for link in (case["link"], case["qr"]):
                got = ov.parse_link(case["network"], link)
                self.assertEqual((got["address"], got["amount"], got["ignored"]), (case["address"], amount, 0), case["name"])
        for case in doc["parse_valid"]:
            self.assertEqual(ov.parse_link(case["network"], case["text"]),
                             {"address": case["address"], "account_id": case["account_id"], "amount": int(case["amount"]),
                              "ignored": case["ignored"]}, case["name"])
        classes = set()
        for case in doc["parse_invalid"]:
            with self.assertRaises(ov.LinkError, msg=case["name"]) as raised:
                ov.parse_link(case["network"], case["text"])
            self.assertEqual(raised.exception.kind, case["class"], case["name"])
            self.assertEqual(str(raised.exception), case["why"], case["name"])
            classes.add(case["class"])
        self.assertEqual(classes, {"adres", "yazım"})
        for case in doc["amounts"]["valid"]:
            self.assertEqual(ov.parse_amount(case["text"]), int(case["value"]), case["text"])
            self.assertEqual(decimal.Decimal(case["text"]) * COIN, int(case["value"]), case["text"])
        for case in doc["amounts"]["invalid"]:
            if case["zero"]:
                self.assertEqual(ov.parse_amount(case["text"]), 0, case["text"])
            else:
                with self.assertRaises(ov.LinkError, msg=case["text"]):
                    ov.parse_amount(case["text"])
        # Reddedilenler arasında görevde sayılan sınıflar vardır: bozuk yazım, başka ağın adresi, sıfır,
        # negatif, taşan ve fazla haneli tutar, yinelenen parametre, tanınmayan zorunlu parametre.
        names = " | ".join(case["name"] for case in doc["parse_invalid"])
        for needle in ("sağlaması tutmayan adres", "regtest adresi testnet'te", "mainnet adresi testnet'te", "tutar: sıfır",
                       "tutar: eksi işareti", "int64'ün üst sınırının bir fazlası", "tutar: dokuz ondalık basamak", "yinelenen amount",
                       "yinelenen opt-", "zorunlu parametre: req-foo", "tanınmayan parametre: memo", "Kelvin", "2049 bayt"):
            self.assertIn(needle, names)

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
            changed = path.read_bytes().replace(b"amount=12.5", b"amount=12.6", 1)
            self.assertNotEqual(changed, path.read_bytes())
            path.write_bytes(changed)
            self.assertEqual(run("denetle", str(path)).returncode, 1)
            self.assertEqual(run("uret", "-o", str(path)).returncode, 1)  # var olan dosyanın üzerine yazılmaz
            self.assertEqual(path.read_bytes(), changed)
            self.assertEqual(run("denetle", str(pathlib.Path(tmp) / "yok.json")).returncode, 1)
        # coz: CI'da cüzdanın yazdığı bağlantıyı Go kodunu çağırmadan çözer.
        address = sample_address("testnet", "komut satırı")
        solved = run("coz", "testnet", "kuantbtc:" + address.upper() + "?amount=12.5&opt-a=1")
        self.assertEqual(solved.returncode, 0, solved.stderr.decode("utf-8", "replace"))
        self.assertEqual(solved.stdout.decode("utf-8"), "%s 1250000000 1\n" % address)
        bare = run("coz", "testnet", "kuantbtc:" + address)
        self.assertEqual((bare.returncode, bare.stdout.decode("utf-8")), (0, "%s 0 0\n" % address))
        for link, kind in (("kuantbtc:" + address + "?memo=1", "yazım"), ("kuantbtc:" + address[:-1], "adres"),
                           ("kuantbtc:" + sample_address("regtest", "komut satırı"), "adres"), (address, "yazım")):
            failed = run("coz", "testnet", link)
            self.assertEqual((failed.returncode, failed.stdout), (1, b""), link)
            self.assertIn("geçersiz bağlantı (%s)" % kind, failed.stderr.decode("utf-8", "replace"))
        self.assertEqual(run("coz", "devnet", "kuantbtc:" + address).returncode, 2)

        # coz AĞ -: bağlantı standart girdiden okunur. Tek satırdır: çevresindeki boşluk atılır, ardından
        # boşluktan başka bir şey gelemez.
        def piped(data):
            return subprocess.run([sys.executable, "-I", str(SCRIPT), "coz", "testnet", "-"], input=data,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE)

        link = b"kuantbtc:" + address.encode("ascii") + b"?amount=12.5"
        for data in (link, link + b"\n", b" \t" + link + b" \r\n\r\n \t\n", link + b"\n" * (2 * 2048 - len(link))):
            got = piped(data)
            self.assertEqual((got.returncode, got.stdout.decode("utf-8")), (0, "%s 1250000000 0\n" % address), data[:80])
        for data, why in ((b"", "metin boş"), (b"\n" + link + b"\n", "tek satırdır"), (link + b"\nevet\n", "tek satırdır"),
                          (link[:-2] + b"\n.5\n", "tek satırdır"), (link + b"\n" * (2 * 2048 - len(link) + 1), "tek satırdır"),
                          (link + b"\xff\n", "ASCII dışında"), (b"x" * 5000, "tek satırdır"), (link + b" x\n", "ASCII dışında")):
            got = piped(data)
            self.assertEqual((got.returncode, got.stdout), (1, b""), data[:80])
            self.assertIn(why, got.stderr.decode("utf-8", "replace"), data[:80])


class CrossScriptTest(unittest.TestCase):
    """Bağlantıdaki adres, adres betiğinin ve cüzdan vektörlerinin adresidir."""

    def test_accounts_follow_the_address_script(self):
        for name, account in zip(ov.ACCOUNT_NAMES, ov.account_cases()):
            self.assertEqual(account["account_id"], av.account_id(av.rule_key(name)))
            for network in NETWORKS:
                self.assertEqual(account["addresses"][network], av.encode_address(network, account["account_id"]))
        self.assertEqual(tuple(ov.NETWORKS), NETWORKS)
        self.assertEqual(set(av.HRP), set(NETWORKS))

    def test_address_vectors(self):
        doc = json.loads((ROOT / "address" / "testdata" / "vectors.json").read_text(encoding="utf-8"))
        for account in doc["accounts"]:
            for network, address in account["addresses"].items():
                link = ov.format_link(network, address, 1)
                self.assertEqual(link, "kuantbtc:" + address + "?amount=0.00000001")
                self.assertEqual(ov.parse_link(network, link)["account_id"], account["account_id"])
        # Adres betiğinin reddettiği her metin, bağlantının adresi olarak da reddedilir.
        rejected = 0
        for case in doc["decode_invalid"]:
            with self.assertRaises(ov.LinkError, msg=case["why"]):
                ov.parse_link(case["network"], "kuantbtc:" + case["text"])
            rejected += 1
        self.assertGreaterEqual(rejected, 40)

    def test_wallet_vectors(self):
        doc = json.loads((ROOT / "wallet" / "testdata" / "vectors.json").read_text(encoding="utf-8"))
        self.assertGreaterEqual(len(doc["vectors"]), 8)
        for vector in doc["vectors"]:
            link = ov.format_link(vector["network"], vector["address"], 1250000000)
            self.assertEqual(link, "kuantbtc:" + vector["address"] + "?amount=12.5")
            got = ov.parse_link(vector["network"], ov.format_link(vector["network"], vector["address"], 0, qr=True))
            self.assertEqual((got["address"], got["account_id"], got["amount"]), (vector["address"], vector["account_id"], 0))


if __name__ == "__main__":
    unittest.main()
