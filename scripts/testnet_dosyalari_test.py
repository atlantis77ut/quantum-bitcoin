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
        self.assertRegex(self.metin, r"limit_req_zone\s+\$gezgin_ziyaretci ")
        self.assertRegex(self.metin, r"limit_conn_zone\s+\$gezgin_ziyaretci ")

    def anahtar(self, ip):
        """nginx map'i: düzenli ifadeler dosyadaki sırayla denenir."""
        for desen, ad in re.findall(r'"~(\^[^"]+)"\s+\$(\w+);', self.metin):
            m = re.search(desen.replace("(?<", "(?P<"), ip)
            if m:
                return m.group(ad)
        return ip

    def test_ipv6_ayni_ag_tek_ziyaretci(self):
        self.assertEqual(self.anahtar("203.0.113.7"), "203.0.113.7")
        ayni_ag = [
            ["2a01:4f8:1:2:3:4:5:6", "2a01:4f8:1:2::9", "2a01:4f8:1:2:ffff::"],
            ["2a01:4f8:0:1::5", "2a01:4f8:0:1:a:b:c:d"],
        ]
        for ag in ayni_ag:
            self.assertEqual(len({self.anahtar(ip) for ip in ag}), 1, ag)
        # "::" ilk dört gruptaysa anahtar daha geniş ağdır, tek adres değil.
        for ip, beklenen in (("2a01:4f8::1", "2a01:4f8"), ("2a01:4f8::1:2:3:4", "2a01:4f8"),
                             ("2a01:4f8:7::1", "2a01:4f8:7"), ("2a01::1", "2a01")):
            self.assertEqual(self.anahtar(ip), beklenen, ip)


if __name__ == "__main__":
    unittest.main()
