"""Testnet kurulum dosyalarının (scripts/kur.sh, deploy/testnet/) depoyla tutarlılığını denetler.

Kullanım: python3 -I scripts/testnet_dosyalari_test.py
Dosyaları çalıştırmaz: bayrakların kodda var olduğuna, tehlikeli ayarların bulunmadığına ve iki yerde
yazılan değerlerin aynı olduğuna bakar.
"""
import pathlib
import re
import unittest

KOK = pathlib.Path(__file__).resolve().parent.parent


def oku(yol):
    return (KOK / yol).read_text(encoding="utf-8")


def ayarsiz(metin):
    """Yorum satırları olmadan."""
    return "\n".join(s for s in metin.splitlines() if not s.lstrip().startswith("#"))


def bayraklar(kaynak):
    return set(re.findall(r'\.(?:String|Bool|Int|Uint64|Float64|Duration)\("([a-z-]+)"', kaynak))


class KurBetigi(unittest.TestCase):
    def test_liboqs_ci_ile_ayni(self):
        for ad in ("LIBOQS_VERSION", "LIBOQS_COMMIT"):
            ci = re.search(rf'{ad}: "([^"]+)"', oku(".github/workflows/ci.yml")).group(1)
            kur = re.search(rf'^{ad}="([^"]+)"', oku("scripts/kur.sh"), re.M).group(1)
            self.assertEqual(ci, kur, ad)

    def test_readme_liboqs_surumu(self):
        surum = re.search(r'^LIBOQS_VERSION="([^"]+)"', oku("scripts/kur.sh"), re.M).group(1)
        for ad in ("README.md", "README.en.md"):
            self.assertIn(f"--branch {surum} ", oku(ad), ad)


class Servisler(unittest.TestCase):
    BIRIMLER = {
        "deploy/testnet/qbtc-testnet.service": "main.go",
        "deploy/testnet/qbtc-explorer.service": "cmd/qbtc-explorer/main.go",
    }

    def test_bayraklar_kodda_var(self):
        for birim, kaynak in self.BIRIMLER.items():
            komut = re.search(r"^ExecStart=(.*)$", oku(birim), re.M).group(1)
            kullanilan = set(re.findall(r" -([a-z-]+)", komut))
            self.assertTrue(kullanilan, birim)
            self.assertLessEqual(kullanilan, bayraklar(oku(kaynak)), birim)

    def test_guvenli_ayarlar(self):
        for birim in self.BIRIMLER:
            metin = ayarsiz(oku(birim))
            self.assertNotIn("-clear-", metin, birim)
            self.assertNotIn("0.0.0.0", metin, birim)
            self.assertIn("-network testnet", metin, birim)
            # Go'nun çökme kodu da 2'dir: dışlanırsa çöken düğüm yeniden başlamaz.
            self.assertNotIn("RestartPreventExitStatus", metin, birim)
            for satir in ("Restart=always", "StartLimitIntervalSec=0", "NoNewPrivileges=yes"):
                self.assertRegex(metin, rf"(?m)^{satir}$", birim)

    def test_api_yalnizca_yerel(self):
        dugum = ayarsiz(oku("deploy/testnet/qbtc-testnet.service"))
        gezgin = ayarsiz(oku("deploy/testnet/qbtc-explorer.service"))
        api = re.search(r" -api (\S+)", dugum).group(1)
        self.assertEqual(api, "127.0.0.1:9001")
        self.assertIn(f"-node http://{api} ", gezgin)

    def test_gpu_eki(self):
        """Ek, birimin komutuna yalnızca -mine-gpu katar; birim değişince ek de değişmelidir."""
        def komut(yol):
            return re.findall(r"^ExecStart=(.+)$", oku(yol), re.M)
        ek = "deploy/testnet/gpu.conf"
        self.assertEqual(komut(ek), [komut("deploy/testnet/qbtc-testnet.service")[0] + " -mine-gpu"])
        self.assertIn("mine-gpu", bayraklar(oku("main.go")))
        self.assertRegex(oku(ek), r"(?m)^ExecStart=\n")  # boş satır birimin komutunu siler
        self.assertRegex(oku(ek), r"(?m)^PrivateDevices=no$")

    def test_ortam_degiskenleri(self):
        birim = ayarsiz(oku("deploy/testnet/qbtc-testnet.service"))
        kullanilan = set(re.findall(r"\$\{(QBTC_[A-Z_]+)\}", birim))
        varsayilan = set(re.findall(r"(QBTC_[A-Z_]+)=", re.search(r"^Environment=.*$", birim, re.M).group(0)))
        ornek = set(re.findall(r"^(QBTC_[A-Z_]+)=", oku("deploy/testnet/testnet.env.ornek"), re.M))
        self.assertEqual(kullanilan, varsayilan)
        self.assertEqual(kullanilan, ornek)


class Nginx(unittest.TestCase):
    def setUp(self):
        self.metin = ayarsiz(oku("deploy/testnet/nginx-gezgin.conf"))

    def test_sinirlar_ve_hedef(self):
        dinle = re.search(r"-listen (\S+)", oku("deploy/testnet/qbtc-explorer.service")).group(1)
        self.assertIn(f"proxy_pass http://{dinle};", self.metin)
        for yonerge in ("limit_req ", "limit_conn "):
            self.assertRegex(self.metin, rf"(?m)^\s*{yonerge}", yonerge)
        self.assertRegex(self.metin, r"limit_req_zone\s+\$binary_remote_addr ")
        self.assertRegex(self.metin, r"limit_conn_zone\s+\$binary_remote_addr ")

    def test_yalnizca_ipv4(self):
        self.assertNotIn("[::]", self.metin)


if __name__ == "__main__":
    unittest.main()
