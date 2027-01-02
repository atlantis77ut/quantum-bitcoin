"""Testnet kurulum dosyalarının (scripts/kur.sh, deploy/testnet/) depoyla tutarlılığını denetler.

Kullanım: python3 -I scripts/testnet_dosyalari_test.py
Bayrakların kodda var olduğuna, tehlikeli ayarların bulunmadığına ve iki yerde yazılan değerlerin aynı
olduğuna bakar. Yalnızca ekran kartı izleyicisinin betiğini, sahte systemctl ve journalctl ile çalıştırır
(Windows'ta atlanır); gerçek systemd ile sınama scripts/gpu_izle_test.sh'dadır.
"""
import json
import os
import pathlib
import re
import subprocess
import tempfile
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
        for satir in ("IPAddressDeny=any", "IPAddressAllow=localhost"):
            self.assertRegex(gezgin, rf"(?m)^{satir}$")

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


class GpuIzleyici(unittest.TestCase):
    BETIK = "deploy/testnet/qbtc-gpu-izle.sh"
    BIRIM = "deploy/testnet/qbtc-gpu-izle.service"

    def test_gunluk_metni_kodla_ayni(self):
        """Düğümün günlük metni değişirse izleyici sessizce körleşir."""
        bas, secenekler = re.search(r'"msg":"([^"(]+)\(([^)]+)\);\'$', oku(self.BETIK), re.M).groups()
        kapali, asili = (f"{bas}{s};" for s in secenekler.split("|"))
        self.assertIn(f'bc.log.Error("{kapali}', oku("core/mining.go"))
        self.assertIn(f'slog.Error("{asili}', oku("gpu/miner.go"))
        self.assertIn("slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))", oku("main.go"))

    def test_yetki_siniri(self):
        """root olarak yalnızca sabit yeniden başlatma komutu koşar; denetim yetkisizdir."""
        birim = ayarsiz(oku(self.BIRIM))
        self.assertEqual(re.findall(r"^Exec\w+=.*$", birim, re.M), [
            "ExecCondition=/usr/local/libexec/qbtc-gpu-izle",
            "ExecStart=+/usr/bin/systemctl --no-block try-restart qbtc-testnet.service"])
        for satir in ("User=qbtc-izle", "NoNewPrivileges=yes", "CapabilityBoundingSet="):
            self.assertRegex(birim, rf"(?m)^{satir}$")
        self.assertNotIn("DynamicUser", birim)  # dbus-daemon geçici kullanıcıyı reddeder
        self.assertRegex(oku("docs/TESTNET.md"), r"(?m)^\s*sudo useradd --system .* qbtc-izle$")

    @unittest.skipIf(os.name == "nt", "sh ister")
    def test_kararlar(self):
        satir = {"time": "2026-01-01T00:00:00Z", "level": "ERROR",
                 "msg": "kazım arka ucu devre dışı bırakıldı; CPU ile devam ediliyor"}
        hata = json.dumps(satir, ensure_ascii=False, separators=(",", ":"))
        gomulu = json.dumps({"time": "t", "level": "ERROR", "msg": "eş", "ad": hata},
                            ensure_ascii=False, separators=(",", ":"))
        # Düğümün ve denetimin başlangıcı, mikrosaniye: düğüm tam 600 sn çalışmış.
        iyi = {"ActiveState": "active", "InvocationID": "ab12", "ActiveEnterTimestampMonotonic": "1000000",
               "InactiveExitTimestampMonotonic": "601000000"}
        asili = hata.replace("devre dışı bırakıldı; CPU ile devam ediliyor", "yanıt vermiyor; ekran kartı asılmış olabilir")
        durumlar = [
            ("asılı kart", iyi, "x\n" + asili, 0, 0),
            ("asılı kart, düğüm yeni başladı", {**iyi, "InactiveExitTimestampMonotonic": "600999999"}, asili, 0, 1),
            ("kart hatası", iyi, "x\n" + hata, 0, 0),
            ("düğüm yeni başladı", {**iyi, "InactiveExitTimestampMonotonic": "600999999"}, hata, 0, 1),
            ("sağlam", iyi, "x", 0, 1),
            ("başka alana gömülü metin", iyi, gomulu, 0, 1),
            ("durmuş düğüm", {**iyi, "ActiveState": "inactive"}, hata, 0, 1),
            ("yeniden başlayan düğüm", {**iyi, "ActiveState": "activating"}, hata, 0, 1),
            ("günlük okunamadı", iyi, hata, 1, 255),
            ("kimlik boş", {**iyi, "InvocationID": ""}, hata, 0, 255),
            ("başlama zamanı boş", {**iyi, "ActiveEnterTimestampMonotonic": ""}, hata, 0, 255),
            ("denetim zamanı boş", {**iyi, "InactiveExitTimestampMonotonic": ""}, hata, 0, 255),
        ]
        betik = oku(self.BETIK)
        for ad, ozellikler, gunluk, gunluk_kodu, beklenen in durumlar:
            with self.subTest(ad), tempfile.TemporaryDirectory() as gecici:
                d = pathlib.Path(gecici)
                (d / "gunluk").write_text(gunluk + "\n", encoding="utf-8")
                for o, deger in ozellikler.items():
                    (d / o).write_text(deger + "\n", encoding="utf-8")
                sahte = {
                    "systemctl": f'for a; do case "$a" in --property=*) cat "{d}/${{a#*=}}";; esac; done',
                    "journalctl": f'case "$*" in *"_SYSTEMD_INVOCATION_ID=ab12"*) cat "{d}/gunluk";; esac\n'
                                  f"exit {gunluk_kodu}",
                }
                for program, govde in sahte.items():
                    (d / program).write_text("#!/bin/sh\n" + govde + "\n", encoding="utf-8")
                    (d / program).chmod(0o755)
                sonuc = subprocess.run(["sh", "-c", betik], env={"PATH": f"{d}:/usr/bin:/bin"},
                                       capture_output=True, text=True, encoding="utf-8", timeout=30)
                self.assertEqual(sonuc.returncode, beklenen, sonuc.stdout + sonuc.stderr)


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

    def test_erisim_gunlugu_her_sunucuda_kapali(self):
        sunucular = re.split(r"(?m)^server \{$", self.metin)[1:]
        self.assertEqual(len(sunucular), 2)
        for sunucu in sunucular:
            self.assertRegex(sunucu, r"(?m)^    access_log off;")

    def test_yalnizca_ipv4(self):
        self.assertNotIn("[::]", self.metin)


class Prova(unittest.TestCase):
    """scripts/testnet_prova.sh belgedeki işletmeci komutlarını koşar; ikisi ayrışmamalıdır."""

    BOLUMLER = ("## Liste düğümü kurmak (işletmeci)", "### Gezgini açmak", "### Güncelleme", "### İzleme")
    # Provada karşılığı olmayanlar: etkileşimli düzenleme, günlüğü izleme, DNS isteyen certbot, git.
    ATLANAN = ("sudoedit ", "journalctl -u qbtc-testnet -f", "sudo certbot ", "--pre-hook ", "git pull")

    def komutlar(self, baslik):
        belge = oku("docs/TESTNET.md")
        self.assertIn(f"\n{baslik}\n", belge)
        bolum = re.split(r"\n##+ ", belge.split(f"\n{baslik}\n", 1)[1])[0]
        for blok in re.findall(r"```bash\n(.*?)```", bolum, re.S):
            for satir in blok.splitlines():
                satir = satir.split("  #")[0].strip()
                if satir.startswith("git pull && "):
                    satir = satir.removeprefix("git pull && ")
                if satir and not satir.startswith(self.ATLANAN):
                    yield satir

    def test_belgedeki_komutlar_provada(self):
        prova = ayarsiz(oku("scripts/testnet_prova.sh"))
        for baslik in self.BOLUMLER:
            komutlar = list(self.komutlar(baslik))
            self.assertTrue(komutlar, baslik)
            for komut in komutlar:
                # Güncellemedeki mininginfo sorgusu yanıtı değişkene alır.
                self.assertIn(komut, prova, f"{baslik}: {komut}")


if __name__ == "__main__":
    unittest.main()
