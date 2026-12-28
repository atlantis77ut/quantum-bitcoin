#!/usr/bin/env python3
"""Liste düğümünün (kazmayan, eşten blok alan) disk ve bellek kullanımını ölçer. Yalnızca Linux.

Regtest'te boş ve dolu bloklu zincirler üretir (core/olcumzinciri_test.go), her uzunlukta bir
kaynak düğüm açar, boş bir izleyici düğümü ondan eşitler ve izleyicinin diskini ve belleğini
ölçer. Ağa bağlanmaz, testnet zinciri kazmaz. Depo kökünden:

    python3 scripts/dugum_olcum.py                       # tam ölçüm, yaklaşık 40 dakika
    python3 scripts/dugum_olcum.py --bos 100,300 --dolu 10,30 --bekle 5   # deneme

İzleyici --cekirdek kadar işlemciye bağlanır (kiralanacak sunucuyu temsil eder); kaynak düğüm
kalan işlemcilerde koşar.
"""
import argparse
import json
import os
import platform
import shutil
import signal
import subprocess
import tempfile
import time
import urllib.request

MB = 1024 * 1024


def durum(pid):
    """/proc/<pid>/status'tan (VmRSS, VmHWM), bayt."""
    d = {}
    with open(f"/proc/{pid}/status") as f:
        for satir in f:
            if satir.startswith(("VmRSS:", "VmHWM:")):
                ad, deger = satir.split(":")
                d[ad] = int(deger.split()[0]) * 1024
    return d.get("VmRSS", 0), d.get("VmHWM", 0)


def boyut(klasor):
    """Dosyaların diskte kapladığı bayt (sıkıştırma silerken dosya kaybolabilir)."""
    toplam = 0
    for kok, _, dosyalar in os.walk(klasor):
        for ad in dosyalar:
            try:
                toplam += os.stat(os.path.join(kok, ad)).st_blocks * 512
            except FileNotFoundError:
                pass
    return toplam


def onbellekten_at(klasor):
    os.sync()
    for kok, _, dosyalar in os.walk(klasor):
        for ad in dosyalar:
            fd = os.open(os.path.join(kok, ad), os.O_RDONLY)
            os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
            os.close(fd)


def api(port, yol):
    with urllib.request.urlopen(f"http://127.0.0.1:{port}{yol}", timeout=5) as r:
        return r.read()


ACIK = []  # hata yolunda yetim düğüm kalmasın (sabit portları tutar)


class Dugum:
    def __init__(self, ikili, db, p2p, apip, es, islemciler, gunluk):
        self.apip = apip
        self.gunluk = gunluk
        arg = [ikili, "-network", "regtest", "-db", db, "-port", f"127.0.0.1:{p2p}",
               "-api", f"127.0.0.1:{apip}", "-discover=false"]
        if es:
            arg += ["-peer", es]
        self.basladi = time.monotonic()
        self.p = subprocess.Popen(arg, stdout=open(gunluk, "ab"), stderr=subprocess.STDOUT,
                                  preexec_fn=lambda: os.sched_setaffinity(0, islemciler))
        ACIK.append(self.p)

    def yukseklik(self):
        if self.p.poll() is not None:
            with open(self.gunluk, errors="replace") as f:
                print(f.read()[-4000:])
            raise SystemExit(f"düğüm çıktı: {self.p.returncode}")
        try:
            return json.loads(api(self.apip, "/mininginfo"))["tip_height"]
        except OSError:
            return None

    def bekle_hazir(self, sinir=600):
        while self.yukseklik() is None:
            if time.monotonic() - self.basladi > sinir:
                raise SystemExit("API açılmadı")
            time.sleep(0.02)
        return time.monotonic() - self.basladi

    def durdur(self):
        self.p.send_signal(signal.SIGTERM)
        self.p.wait(timeout=120)


def olc(a, ikili, kok, tur, yukseklik, kaynak_cpu, izleyici_cpu):
    kaynak_db = os.path.join(kok, f"{tur}-{yukseklik}")
    db = os.path.join(kok, "izleyici")
    shutil.rmtree(db, ignore_errors=True)
    kaynak = Dugum(ikili, kaynak_db, 38001, 39001, "", kaynak_cpu, os.path.join(kok, "kaynak.log"))
    kaynak.bekle_hazir()

    d = Dugum(ikili, db, 38002, 39002, "127.0.0.1:38001", izleyici_cpu, os.path.join(kok, "izleyici.log"))
    d.bekle_hazir()
    rss_tepe = disk_tepe = 0
    son = time.monotonic()
    onceki = -1
    while True:
        h = d.yukseklik()
        rss_tepe = max(rss_tepe, durum(d.p.pid)[1])
        disk_tepe = max(disk_tepe, boyut(db))
        if h == yukseklik:
            break
        if h is not None and h != onceki:
            onceki, son = h, time.monotonic()
        elif time.monotonic() - son > 300:
            raise SystemExit(f"eşitleme {onceki} yüksekliğinde takıldı")
        time.sleep(0.5)
    esitleme_sn = time.monotonic() - d.basladi
    time.sleep(a.bekle)
    bos_rss, hwm = durum(d.p.pid)
    rss_tepe = max(rss_tepe, hwm)
    d.durdur()
    kaynak.durdur()
    disk = boyut(db)
    disk_tepe = max(disk_tepe, disk)

    onbellekten_at(db)
    d = Dugum(ikili, db, 38002, 39002, "", izleyici_cpu, os.path.join(kok, "izleyici.log"))
    acilis_sn = d.bekle_hazir()
    _, acilis_hwm = durum(d.p.pid)
    time.sleep(a.bekle)
    yeniden_rss, yeniden_hwm = durum(d.p.pid)
    d.durdur()

    r = {"tur": tur, "yukseklik": yukseklik,
         "disk_mb": disk / MB, "disk_tepe_mb": disk_tepe / MB,
         "esitleme_sn": esitleme_sn, "esitleme_rss_tepe_mb": rss_tepe / MB, "esitleme_sonrasi_rss_mb": bos_rss / MB,
         "acilis_sn": acilis_sn, "acilis_rss_tepe_mb": max(acilis_hwm, yeniden_hwm) / MB,
         "acilis_sonrasi_rss_mb": yeniden_rss / MB}
    print(json.dumps({k: round(v, 2) if isinstance(v, float) else v for k, v in r.items()}), flush=True)
    shutil.rmtree(db)
    shutil.rmtree(kaynak_db)


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--bos", default="5000,20000,50000", help="boş zincir yükseklikleri")
    p.add_argument("--dolu", default="250,500,1000,2000", help="dolu zincir yükseklikleri")
    p.add_argument("--bekle", type=float, default=90, help="eşitleme ve açılıştan sonra boşta bekleme (sn)")
    p.add_argument("--cekirdek", type=int, default=2, help="izleyici düğümün işlemci sayısı")
    a = p.parse_args()

    hepsi = sorted(os.sched_getaffinity(0))
    izleyici = set(hepsi[:a.cekirdek])
    kaynak = set(hepsi[a.cekirdek:]) or izleyici
    kok = tempfile.mkdtemp(prefix="dugum-olcum-")
    try:
        with open("/proc/cpuinfo") as f:
            model = next((s.split(":", 1)[1].strip() for s in f if s.startswith("model name")), platform.machine())
        print(f"işlemci: {model}; izleyici {len(izleyici)} / toplam {len(hepsi)}; çekirdek {platform.release()}; "
              f"boş disk {shutil.disk_usage(kok).free / 1024 ** 3:.0f} GiB", flush=True)
        ikili = os.path.join(kok, "qbtc")
        subprocess.run(["go", "build", "-o", ikili, "."], check=True)
        t = time.monotonic()
        env = dict(os.environ, QBTC_OLCUM_DIR=kok, QBTC_OLCUM_BOS=a.bos, QBTC_OLCUM_DOLU=a.dolu)
        subprocess.run(["go", "test", "-v", "-count=1", "-timeout=0", "-run=^TestOlcumZinciri$", "./core/"],
                       check=True, env=env)
        print(f"zincirler {time.monotonic() - t:.0f} sn'de üretildi", flush=True)
        for tur, liste in (("bos", a.bos), ("dolu", a.dolu)):
            shutil.rmtree(os.path.join(kok, f"{tur}-kaynak"))
            for y in liste.split(","):
                olc(a, ikili, kok, tur, int(y), kaynak, izleyici)
    finally:
        for surec in ACIK:
            if surec.poll() is None:
                surec.kill()
                surec.wait()
        shutil.rmtree(kok, ignore_errors=True)


if __name__ == "__main__":
    main()
