"""Düğüm, havuz ve kazıcı ikililerini regtest'te birlikte, uçtan uca sınar (docs/HAVUZ.md "Sınama").

Go testleri aynı zinciri tek süreç içinde kurar. Bu betik derlenmiş üç ikiliyi kullanır: düğüm (qbtc) kendisi
kazmaz, yalnızca kazım arayüzünü açar; havuz (qbtc-pool) ondan iş alır; iki kazıcı (qbtc-miner) havuza bağlanır.
Hepsi yalnızca 127.0.0.1'i dinler. Denetlenenler: anahtarsız ve yanlış anahtarlı çağrının reddi, zincirin havuzun
bloklarıyla uzaması ve ödülün havuz adresine gitmesi, payların kazıcının adresine yazılması, geçersiz pay ve bozuk
satırın sayılmaması, düğüm kapanınca havuzun işi durdurup açılınca sürdürmesi, kaydın havuz yeniden açılınca korunması, yanlış
ayarların ve mainnet'in reddi, iki bağlantının TLS ile kurulması ve tanınmayan sertifikanın reddi, SIGTERM ile 0
çıkış kodu.

Düğüm kapanırken havuz işi iki zamanda keser (docs/HAVUZ.md): bekleyen iş isteğine "kapanıyor" yanıtı aldıysa
hemen, iki istek arasında yakalanıp düğüme ulaşamadıysa 2 dakika sonra. Hangisinin olduğu havuz günlüğünden okunur
ve her biri kendi süresiyle denetlenir. Düğümün bekleyen isteğe bu yanıtı verdiği ayrıca, havuz kapalıyken
betiğin kendi isteğiyle denetlenir.

Kullanım (ikililer önce derlenir):
    go build -o /tmp/qbtc . && go build -o /tmp/qbtc-pool ./cmd/qbtc-pool && go build -o /tmp/qbtc-miner ./cmd/qbtc-miner
    python3 -I scripts/havuz_uctan_uca.py /tmp/qbtc /tmp/qbtc-pool /tmp/qbtc-miner [KAZICI_SEÇENEĞİ ...]

Sondaki seçenekler birinci kazıcıya eklenir (ör. -gpu). Çıkış kodu: 0 bütün denetimler tuttu; 1 bir denetim tutmadı
ya da süre aşıldı; 2 kullanım hatası. Betik geçici bir dizinde çalışır, onu siler ve başlattığı süreçleri durdurur.
Erişim anahtarı ve sertifika her koşuda yeniden üretilir, çıktıya yazılmaz. Python'un standart kütüphanesi ve
`openssl` komutu yeter.
"""

import http.client
import json
import os
import secrets
import select
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time

TOTAL_TIMEOUT = 420  # düğüme ulaşılamama dalı NODE_LOST_AFTER kadar bekler
STEP_TIMEOUT = 60
NODE_LOST_AFTER = 120  # pool/server.go nodeLostAfter
COMMAND_TIMEOUT = 20
BLOCKS = 10  # PoW dönemi regtest'te 4 blok: tablo tohumu en az iki kez değişir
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


def regtest_addresses(count):
    with open(VECTORS, encoding="utf-8") as f:
        found = list(dict.fromkeys(find_addresses(json.load(f))))
    if len(found) < count:
        raise Failure("adres vektörlerinde %d ayrı regtest adresi yok" % count)
    return found[:count]


def request(port, method, path, body=None, token=None):
    """(durum, çözülmüş JSON ya da ham metin) döner."""
    headers = {"Authorization": "Bearer " + token} if token else {}
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=COMMAND_TIMEOUT)
    try:
        conn.request(method, path, body=body, headers=headers)
        resp = conn.getresponse()
        text = resp.read().decode("utf-8", "replace")
        try:
            return resp.status, json.loads(text)
        except ValueError:
            return resp.status, text
    finally:
        conn.close()


def wait_until(label, check, timeout=STEP_TIMEOUT):
    deadline = time.monotonic() + timeout
    while True:
        try:
            if check():
                break
        except (OSError, ValueError, KeyError, TypeError, http.client.HTTPException):
            pass
        if time.monotonic() > deadline:
            raise Failure("%s: %d sn'de olmadı" % (label, timeout))
        time.sleep(0.2)
    print("TAMAM  " + label, flush=True)


class PoolClient:
    """Havuzun satır başına JSON protokolünü elle konuşur (docs/HAVUZ.md "Protokol")."""

    def __init__(self, port):
        self.sock = socket.create_connection(("127.0.0.1", port), timeout=COMMAND_TIMEOUT)
        self.file = self.sock.makefile("rb")
        self.job = None
        self.next_id = 0

    def close(self):
        self.file.close()
        self.sock.close()

    def raw(self, data):
        self.sock.sendall(data)

    def read(self):
        """Bir satır okur; bağlantı kapandıysa None. Gelen iş saklanır."""
        try:
            line = self.file.readline()
        except ConnectionResetError:
            return None
        if not line:
            return None
        msg = json.loads(line)
        if msg.get("method") == "job":
            self.job = msg["job"]
        return msg

    def call(self, method, **fields):
        self.next_id += 1
        self.raw(json.dumps(dict(fields, id=self.next_id, method=method)).encode() + b"\n")
        while True:
            msg = self.read()
            if msg is None or msg.get("id") == self.next_id:
                return msg


class Scenario:
    def __init__(self, node_bin, pool_bin, miner_bin, miner_args, workdir):
        self.node_bin, self.pool_bin, self.miner_bin = node_bin, pool_bin, miner_bin
        self.miner_args, self.dir = miner_args, workdir
        self.procs = []
        self.api, self.p2p, self.work, self.listen, self.status = free_ports(5)
        self.token = secrets.token_hex(32)
        self.token_file = self.write_token("anahtar", self.token)

    def write_token(self, name, token):
        path = os.path.join(self.dir, name)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as f:
            f.write(token + "\n")
        return path

    def start(self, name, args):
        with open(os.path.join(self.dir, name + ".log"), "ab") as log:
            proc = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
        self.procs.append(proc)
        return proc

    def stop(self, label, proc):
        expect(label + " hâlâ çalışıyor", proc.poll() is None, proc.returncode)
        proc.terminate()
        code = proc.wait(COMMAND_TIMEOUT)
        expect(label + " SIGTERM ile 0 döndürüyor", code == 0, code)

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
        done = subprocess.run(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                              stderr=subprocess.STDOUT, timeout=COMMAND_TIMEOUT, cwd=self.dir)
        out = done.stdout.decode("utf-8", "replace")
        expect("%s: çıkış kodu %d" % (label, want), done.returncode == want and text in out,
               "%d %s" % (done.returncode, out))

    def node_args(self, db, mining, address):
        return [self.node_bin, "-network", "regtest", "-db", os.path.join(self.dir, db), "-discover=false",
                "-api", "127.0.0.1:%d" % self.api, "-port", "127.0.0.1:%d" % self.p2p,
                "-mining-api", mining, "-mining-address", address, "-mining-token-file", self.token_file]

    def pool_args(self, token_file, listen, status):
        return [self.pool_bin, "-network", "regtest", "-node", "http://127.0.0.1:%d" % self.work,
                "-token-file", token_file, "-db", os.path.join(self.dir, "havuz-db"),
                "-listen", "127.0.0.1:%d" % listen, "-status", "127.0.0.1:%d" % status]

    def miner(self, address, worker, extra, url=None):
        url = url or "tcp://127.0.0.1:%d" % self.listen
        return self.start(worker, [self.miner_bin, "-network", "regtest", "-pool", url,
                                   "-address", address, "-worker", worker, "-threads", "1"] + extra)

    def node_get(self, path):
        """Düğümün API'sini okur; istek sınırına takılırsa (429, eski blok okumaları pahalıdır) bekleyip yineler."""
        for _ in range(20):
            status, body = request(self.api, "GET", path)
            if status != 429:
                break
            time.sleep(0.5)
        if status != 200:
            raise Failure("düğüm %s: %d %s" % (path, status, body))
        return body

    def tip(self):
        return self.node_get("/header")["index"]  # indeksten okunur, ucuzdur

    def report(self):
        status, rep = request(self.status, "GET", "/report?from=0&to=99999")
        if status != 200:
            raise Failure("rapor okunamadı: %s %s" % (status, rep))
        return rep

    def shares(self):
        return {row["address"]: row["shares"] for row in self.report()["shares"]}

    def stop_node_under_pool(self, node):
        """Havuz çalışırken düğümü kapatır ve havuzun işi belgelenen sürede kestiğini denetler."""
        path = os.path.join(self.dir, "havuz.log")
        offset = os.path.getsize(path)

        def failures():
            with open(path, "rb") as f:
                f.seek(offset)
                lines = f.read().decode("utf-8", "replace").splitlines()
            return [line for line in lines if "düğümden iş alınamadı" in line]

        def stopped():
            return not request(self.status, "GET", "/status")[1]["mining"]

        self.stop("düğüm", node)
        wait_until("havuz düğümün kapandığını fark etti", failures)
        # "Kapanıyor" yanıtı ancak bekleyen isteğe gelir ve ilk hata odur; yoksa havuz iki istek arasındaydı.
        if any("düğüm kapanıyor" in line for line in failures()):
            wait_until("düğüm \"kapanıyor\" deyince havuz işi hemen durduruyor", stopped)
        else:
            wait_until("düğüme ulaşılamayınca havuz işi %d sn sonunda durduruyor" % NODE_LOST_AFTER,
                       stopped, NODE_LOST_AFTER + STEP_TIMEOUT // 2)

    def stop_node_holding_request(self, node):
        """Bekleyen bir iş isteği varken düğümü kapatır; o istek 503 "düğüm kapanıyor" almalıdır."""
        conn = http.client.HTTPConnection("127.0.0.1", self.work, timeout=COMMAND_TIMEOUT)
        headers = {"Authorization": "Bearer " + self.token}
        try:
            conn.request("GET", "/work", headers=headers)
            work = json.loads(conn.getresponse().read())
            # Düğüm aynı uçta işi arada yeniler; yanıt o ana denk gelirse yeni kimlikle yinelenir.
            for _ in range(3):
                conn.request("GET", "/work?known=" + work["id"], headers=headers)
                if not select.select([conn.sock], [], [], 1)[0]:
                    break
                work = json.loads(conn.getresponse().read())
            else:
                raise Failure("düğüm iş isteğini bekletmiyor")
            self.stop("düğüm", node)
            try:
                resp = conn.getresponse()
                status, text = resp.status, resp.read().decode("utf-8", "replace")
            except (OSError, http.client.HTTPException) as err:
                status, text = None, repr(err)
            expect("düğüm kapanırken bekleyen iş isteğine \"kapanıyor\" yanıtı veriyor",
                   status == 503 and "düğüm kapanıyor" in text, (status, text))
        finally:
            conn.close()

    def run(self):
        reward, first, second = regtest_addresses(3)
        work_addr = "127.0.0.1:%d" % self.work

        self.refuses("düğüm şifresiz arayüzü yerel olmayan adreste açmıyor", 2,
                     self.node_args("db-ret", "0.0.0.0:%d" % self.work, reward), "TLS")
        node = self.start("dugum", self.node_args("db", work_addr, reward))
        wait_until("düğümün kazım arayüzü iş veriyor",
                   lambda: request(self.work, "GET", "/work", token=self.token)[0] == 200)
        expect("anahtarsız iş isteği 401", request(self.work, "GET", "/work")[0] == 401)
        expect("yanlış anahtar 401", request(self.work, "GET", "/work", token="0" * 64)[0] == 401)
        expect("anahtarsız blok gönderimi 401", request(self.work, "POST", "/submit", "{}")[0] == 401)
        work = request(self.work, "GET", "/work", token=self.token)[1]
        expect("iş ağın adını ve ödül adresini taşıyor", work["network"] == "regtest" and work["address"] == reward, work)
        status, reply = request(self.work, "POST", "/submit", json.dumps({"id": "yok", "nonce": "0" * 16}), self.token)
        expect("bilinmeyen iş reddediliyor", status in (400, 404), reply)
        status, reply = request(self.work, "POST", "/submit", "x" * 4096, self.token)
        expect("çok büyük istek reddediliyor", status in (400, 413), reply)
        expect("düğüm kendisi kazmıyor", self.tip() == 0, self.tip())

        wrong = self.write_token("yanlis-anahtar", "0" * 64)
        self.refuses("havuz yanlış anahtarla açılmıyor", 1, self.pool_args(wrong, 0, 0), "")
        pool = self.start("havuz", self.pool_args(self.token_file, self.listen, self.status))
        wait_until("havuz iş dağıtıyor", lambda: request(self.status, "GET", "/status")[1]["mining"])

        client = PoolClient(self.listen)
        reply = client.call("login", v=1, network="regtest", address=second, worker="elle")
        expect("elle giriş kabul ediliyor", reply and reply.get("ok") and len(reply["prefix"]) == 4, reply)
        while client.job is None:
            expect("bağlantı açık", client.read() is not None)
        # Önek dışındaki nonce: iş çalmayı engelleyen denetim. Pay sayılmaz.
        other = "0000" if reply["prefix"] != "0000" else "0001"
        bad = client.call("submit", job=client.job["id"], nonce=other + "0" * 12)
        expect("başka kazıcının nonce alanı reddediliyor", bad and bad.get("error") and not bad.get("ok"), bad)
        client.raw(b"{bozuk\n")
        while client.read() is not None:
            pass
        client.close()
        big = PoolClient(self.listen)
        try:
            big.raw(b"x" * (1 << 20))
            while big.read() is not None:
                pass
        except (BrokenPipeError, ConnectionResetError):
            pass
        big.close()
        expect("bozuk ve dev satır bağlantıyı kapattı, pay yazılmadı", self.shares() == {}, self.shares())

        # Birinci kazıcı yalnız başlar: yavaş bir aygıtta (CI'da pocl) ikincisi ucu sürekli ilerletip onun
        # bütün paylarını bayatlatabilir.
        miners = [self.miner(first, "bir", self.miner_args)]
        wait_until("birinci kazıcının payı yazıldı", lambda: first in self.shares())
        miners.append(self.miner(second, "iki", []))
        wait_until("zincir %d. bloğu geçti" % BLOCKS, lambda: self.tip() >= BLOCKS)
        wait_until("iki kazıcının payları kendi adreslerine yazıldı", lambda: set(self.shares()) == {first, second})
        block = self.node_get("/latestblock")
        expect("ödül havuz adresine gidiyor", '"%s"' % reward in json.dumps(block), block)
        # Blok düğümde görününce raporda henüz olmayabilir: havuz onu düğümün yanıtından sonra yazar.
        wait_until("raporda bulunan bloklar var", lambda: len(self.report()["blocks"]) >= BLOCKS)
        blocks = self.report()["blocks"]
        expect("blokları bulan kazıcılar bilinen adresler", {b["address"] for b in blocks} <= {first, second}, blocks[:3])

        self.stop_node_under_pool(node)
        node = self.start("dugum", self.node_args("db", work_addr, reward))
        wait_until("düğüm açılınca havuz sürüyor", lambda: request(self.status, "GET", "/status")[1]["mining"])
        height = self.tip()
        wait_until("zincir yeniden uzuyor", lambda: self.tip() > height)

        for name, proc in zip(("birinci kazıcı", "ikinci kazıcı"), miners):
            self.stop(name, proc)
        # Kapanan bağlantının yoldaki payları da işlenir; kayıt ancak ondan sonra durulur.
        wait_until("havuz kapanan bağlantıları bıraktı",
                   lambda: request(self.status, "GET", "/status")[1]["connections"] == 0)
        before = self.report()
        self.stop("havuz", pool)
        pool = self.start("havuz", self.pool_args(self.token_file, self.listen, self.status))
        wait_until("havuz yeniden açıldı", lambda: request(self.status, "GET", "/status")[0] == 200)
        expect("pay ve blok kaydı korunuyor", self.report() == before, self.report())

        self.refuses("havuz mainnet'i reddediyor", 2, [self.pool_bin, "-network", "mainnet"], "henüz başlamadı")
        self.refuses("kazıcı mainnet'i reddediyor", 2, [self.miner_bin, "-network", "mainnet"], "henüz başlamadı")
        self.refuses("kazıcı uzaktaki havuza şifresiz bağlanmıyor", 2,
                     [self.miner_bin, "-network", "regtest", "-pool", "tcp://192.0.2.1:3333", "-address", first], "")
        self.refuses("kazıcı başka ağın adresini reddediyor", 2,
                     [self.miner_bin, "-network", "testnet", "-address", first], "")

        self.stop("havuz", pool)
        self.stop_node_holding_request(node)
        self.run_tls(reward, first, work_addr)
        for name in ("dugum", "havuz", "bir", "iki"):
            with open(os.path.join(self.dir, name + ".log"), encoding="utf-8", errors="replace") as f:
                expect("%s günlüğünde erişim anahtarı yok" % name, self.token not in f.read())


    def run_tls(self, reward, first, work_addr):
        """Aynı zincirle düğüm-havuz ve havuz-kazıcı bağlantılarını kendinden imzalı sertifikayla kurar."""
        cert, key = os.path.join(self.dir, "sinama.crt"), os.path.join(self.dir, "sinama.key")
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes",
                        "-days", "1", "-subj", "/CN=sinama", "-addext", "subjectAltName=IP:127.0.0.1",
                        "-keyout", key, "-out", cert],
                       check=True, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                       timeout=COMMAND_TIMEOUT)
        node = self.start("dugum", self.node_args("db", work_addr, reward)
                          + ["-mining-tls-cert", cert, "-mining-tls-key", key])
        args = self.pool_args(self.token_file, self.listen, self.status) + ["-tls-cert", cert, "-tls-key", key]
        args[args.index("-node") + 1] = "https://" + work_addr
        pool = self.start("havuz", args + ["-node-ca", cert])
        wait_until("TLS: havuz https düğümden iş alıyor", lambda: request(self.status, "GET", "/status")[1]["mining"])
        expect("TLS: şifresiz istek iş almıyor", request(self.work, "GET", "/work", token=self.token)[0] != 200)

        before = self.shares().get(first, 0)
        url = "tls://127.0.0.1:%d" % self.listen
        stranger = self.miner(first, "guvensiz", [], url)
        log = os.path.join(self.dir, "guvensiz.log")
        wait_until("TLS: tanınmayan sertifika reddediliyor", lambda: "x509" in open(log, encoding="utf-8").read())
        self.stop("TLS: sertifikayı tanımayan kazıcı", stranger)
        expect("TLS: reddeden kazıcı pay göndermedi", self.shares().get(first, 0) == before, self.shares())
        miner = self.miner(first, "bir", ["-pool-ca", cert], url)
        wait_until("TLS: kazıcının payı yazıldı", lambda: self.shares().get(first, 0) > before)
        self.stop("TLS: kazıcı", miner)
        self.stop("TLS: havuz", pool)
        self.stop("TLS: düğüm", node)


def on_alarm(signum, frame):
    raise Failure("toplam süre (%d sn) aşıldı" % TOTAL_TIMEOUT)


def main(argv):
    if len(argv) < 4 or not all(os.path.isfile(p) and os.access(p, os.X_OK) for p in argv[1:4]):
        print("Kullanım: python3 -I scripts/havuz_uctan_uca.py DÜĞÜM_İKİLİSİ HAVUZ_İKİLİSİ KAZICI_İKİLİSİ "
              "[KAZICI_SEÇENEĞİ ...]", file=sys.stderr)
        return 2
    workdir = tempfile.mkdtemp(prefix="kuantbtc-havuz-")
    scenario = None
    signal.signal(signal.SIGALRM, on_alarm)
    signal.alarm(TOTAL_TIMEOUT)
    try:
        scenario = Scenario(*(os.path.abspath(p) for p in argv[1:4]), argv[4:], workdir)
        scenario.run()
        print("SONUÇ  bütün denetimler tuttu")
        return 0
    except (Failure, OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError,
            http.client.HTTPException) as failure:
        print("FARKLI %s: %s" % (type(failure).__name__, failure))
        for name in ("dugum", "havuz", "bir", "iki"):
            try:
                with open(os.path.join(workdir, name + ".log"), encoding="utf-8", errors="replace") as f:
                    print("%s günlüğünün sonu:\n%s" % (name, "".join(f.readlines()[-10:])))
            except OSError:
                pass
        return 1
    finally:
        signal.alarm(0)
        if scenario is not None:
            scenario.stop_all()
        shutil.rmtree(workdir, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main(sys.argv))
