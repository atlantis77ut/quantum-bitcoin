"""Düğüm ve blok gezgini ikililerini regtest'te birlikte, uçtan uca sınar (docs/GEZGIN.md "Sınama").

Go testleri gezgini düğümün gerçek API'siyle, ama tek süreç içinde koşar. Bu betik derlenmiş iki ikiliyi
kullanır: düğüm (qbtc) regtest'te yalnızca 127.0.0.1'i dinler ve adres vektörlerindeki bir regtest adresine
kazar; gezgin (qbtc-explorer) ona gerçek TCP üzerinden bağlanır. Denetlenenler: gezginin düğümden önce
açılabilmesi, sayfalar, arama yönlendirmeleri, güvenlik başlıkları, düğüm kapanınca verilen yanıt, başka ağın
düğümünde ve mainnet'te açılmama, SIGTERM ile 0 çıkış kodu.

Düğüm saniyede onlarca blok kazar: sayfa denetimleri ucu değil sabit yükseklikleri kullanır.

Kullanım (ikililer önce derlenir):
    go build -o /tmp/qbtc . && go build -o /tmp/qbtc-explorer ./cmd/qbtc-explorer
    python3 -I scripts/gezgin_uctan_uca.py /tmp/qbtc /tmp/qbtc-explorer

Çıkış kodu: 0 bütün denetimler tuttu; 1 bir denetim tutmadı ya da süre aşıldı; 2 kullanım hatası. Betik geçici
bir dizinde çalışır, onu siler ve başlattığı süreçleri durdurur. Yalnızca Python'un standart kütüphanesi.
"""

import http.client
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time

TOTAL_TIMEOUT = 120
STARTUP_TIMEOUT = 40
COMMAND_TIMEOUT = 20
BLOCKS = 5  # sayfa denetimlerinden önce beklenen en az yükseklik
VECTORS = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "address", "testdata", "vectors.json")


class Failure(Exception):
    pass


def expect(label, ok, found=""):
    if not ok:
        raise Failure("%s; görülen: %s" % (label, str(found)[:2000]))
    print("TAMAM  " + label, flush=True)


def free_ports(count):
    """127.0.0.1'de şu an boş olan count ayrı TCP kapısı döner (açılana kadar başkası alabilir)."""
    socks = [socket.socket() for _ in range(count)]
    try:
        for s in socks:
            s.bind(("127.0.0.1", 0))
        return [s.getsockname()[1] for s in socks]
    finally:
        for s in socks:
            s.close()


def regtest_address():
    with open(VECTORS, encoding="utf-8") as f:
        return next(find_addresses(json.load(f)))


def find_addresses(node):
    """Vektör dosyasındaki hesapların regtest adreslerini bulur."""
    if isinstance(node, dict):
        if str(node.get("regtest", "")).startswith("rkuant1"):
            yield node["regtest"]
        for value in node.values():
            yield from find_addresses(value)
    elif isinstance(node, list):
        for value in node:
            yield from find_addresses(value)


def get(port, path):
    """Yönlendirmeyi izlemeden okur; (durum, başlıklar, gövde) döner."""
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=COMMAND_TIMEOUT)
    try:
        conn.request("GET", path)
        resp = conn.getresponse()
        return resp.status, resp.headers, resp.read().decode("utf-8")
    finally:
        conn.close()


def wait_until(label, check):
    deadline = time.monotonic() + STARTUP_TIMEOUT
    while True:
        try:
            if check():
                break
        except (OSError, ValueError, http.client.HTTPException):
            pass
        if time.monotonic() > deadline:
            raise Failure("%s: %d sn'de olmadı" % (label, STARTUP_TIMEOUT))
        time.sleep(0.2)
    print("TAMAM  " + label, flush=True)


class Scenario:
    def __init__(self, node_bin, explorer_bin, workdir):
        self.node_bin, self.explorer_bin, self.dir = node_bin, explorer_bin, workdir
        self.procs = []

    def start(self, name, args):
        with open(os.path.join(self.dir, name + ".log"), "wb") as log:
            proc = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
        self.procs.append(proc)
        return proc

    def stop_all(self):
        for proc in reversed(self.procs):
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(15)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()

    def refuses(self, label, want, args, text):
        done = subprocess.run([self.explorer_bin] + args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                              stderr=subprocess.STDOUT, timeout=COMMAND_TIMEOUT)
        out = done.stdout.decode("utf-8", "replace")
        expect("%s: çıkış kodu %d" % (label, want), done.returncode == want and text in out,
               "%d %s" % (done.returncode, out))

    def run(self):
        api, p2p, web = free_ports(3)
        node_url, address = "http://127.0.0.1:%d" % api, regtest_address()
        explorer = self.start("gezgin", [self.explorer_bin, "-network", "regtest", "-node", node_url,
                                         "-listen", "127.0.0.1:%d" % web])
        wait_until("gezgin düğüm kapalıyken açılıyor ve 502 veriyor", lambda: get(web, "/")[0] == 502)
        node = self.start("dugum", [self.node_bin, "-network", "regtest", "-db", os.path.join(self.dir, "db"),
                                    "-discover=false", "-mine-threads", "1", "-api", "127.0.0.1:%d" % api,
                                    "-port", "127.0.0.1:%d" % p2p, "-mine", address])
        wait_until("düğüm açılınca ana sayfa geliyor", lambda: get(web, "/")[0] == 200)
        wait_until("zincir %d. bloğu geçti" % BLOCKS, lambda: get(web, "/block/%d" % BLOCKS)[0] == 200)

        status, headers, body = get(web, "/block/3")
        expect("blok sayfası kazım ödülünün adresini gösteriyor", status == 200 and "/address/" + address in body, body)
        expect("içerik kuralı betiğe izin vermiyor", "default-src 'none'" in headers["Content-Security-Policy"]
               and "<script" not in body, headers)
        txid = body.split('href="/tx/', 1)[1][:64]
        status, _, body = get(web, "/tx/" + txid)
        expect("işlem sayfası", status == 200 and address in body and "Kazım ödülü" in body, body)
        status, _, body = get(web, "/address/" + address)
        expect("hesap sayfası", status == 200 and "Onaylı bakiye" in body and "Kazım ödülü" in body, body)
        status, _, body = get(web, "/status")
        expect("ağ durumu sayfası", status == 200 and "Zorluk" in body, body)
        for query, location in (("3", "/block/3"), (txid, "/tx/" + txid), (address.upper(), "/address/" + address)):
            status, headers, _ = get(web, "/search?q=" + query)
            expect("arama %s" % location[:20], status == 303 and headers["Location"] == location, headers)
        expect("olmayan işlem 404", get(web, "/tx/" + "ab" * 32)[0] == 404)

        self.refuses("başka ağın düğümü", 1, ["-network", "testnet", "-node", node_url, "-listen", "127.0.0.1:0"],
                     "gezginin ağında değil")
        self.refuses("mainnet", 2, ["-network", "mainnet"], "henüz başlamadı")

        expect("düğüm çalışıyor", node.poll() is None, node.returncode)
        node.terminate()
        node.wait(15)
        wait_until("düğüm kapanınca sayfa 502 veriyor", lambda: get(web, "/block/4")[0] == 502)
        explorer.terminate()
        expect("gezgin SIGTERM ile 0 döndürüyor", explorer.wait(15) == 0, explorer.returncode)


def on_alarm(signum, frame):
    raise Failure("toplam süre (%d sn) aşıldı" % TOTAL_TIMEOUT)


def main(argv):
    if len(argv) != 3 or not all(os.path.isfile(p) and os.access(p, os.X_OK) for p in argv[1:]):
        print("Kullanım: python3 -I scripts/gezgin_uctan_uca.py DÜĞÜM_İKİLİSİ GEZGİN_İKİLİSİ", file=sys.stderr)
        return 2
    workdir = tempfile.mkdtemp(prefix="kuantbtc-gezgin-")
    scenario = Scenario(os.path.abspath(argv[1]), os.path.abspath(argv[2]), workdir)
    signal.signal(signal.SIGALRM, on_alarm)
    signal.alarm(TOTAL_TIMEOUT)
    try:
        scenario.run()
        print("SONUÇ  bütün denetimler tuttu")
        return 0
    except (Failure, OSError, subprocess.SubprocessError, http.client.HTTPException) as failure:
        print("FARKLI %s" % failure)
        for name in ("gezgin", "dugum"):
            try:
                with open(os.path.join(workdir, name + ".log"), encoding="utf-8", errors="replace") as f:
                    print("%s günlüğünün sonu:\n%s" % (name, "".join(f.readlines()[-10:])))
            except OSError:
                pass
        return 1
    finally:
        signal.alarm(0)
        scenario.stop_all()
        shutil.rmtree(workdir, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main(sys.argv))
