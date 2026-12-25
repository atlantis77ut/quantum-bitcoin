"""Düğüm ve cüzdan ikililerini regtest'te birlikte, uçtan uca sınar (docs/CUZDAN.md "Sınama").

Go testleri cüzdanı düğümün gerçek API'si ve zinciriyle, ama tek süreç içinde koşar. Bu betik derlenmiş
iki ikiliyi kullanır: düğüm (qbtc) regtest'te açılır, yalnızca 127.0.0.1'i dinler ve işlemciyle bir
sınama cüzdanının adresine kazar; cüzdan (qbtc-wallet) ona gerçek TCP üzerinden bağlanıp başka bir
sınama cüzdanına öder. Denetlenenler, işletim sisteminin gördüğü çıkış kodları (docs/CUZDAN.md "Çıkış
kodları": betik arayüzü) ve alıcının zincirdeki bakiyesidir:

  - kimlikli ödeme (send -id), sonucu (pending -close) ve aynı kimliğin yeniden gelmesi
  - aynı alıcıya aynı tutarda kimliksiz istek: 7 ve -repeat-of ile son ödemenin kimliği
  - gözden geçirilmemiş kimliksiz ödemenin kimlikli isteği durdurması; review, "incelendi" yanıtı
    terminal olmayan bir girdiden (borudan) gelirse işaretlemez, sahte terminalde (pty) yazılınca işaretler
  - etkileşimli gönderim: "evet", "yinele" ve parola sahte terminalden, istemleri göründükçe yazılır;
    parola, istemi terminalin yankısını kapatmadan yazılmaz ve çıktıda görünmemelidir
  - ödeme bağlantısı (deneysel; docs/CUZDAN.md "Ödeme bağlantısı"): alıcı bağlantıyı address -uri ile yazdırır;
    betik onu beklediği alıcı ve tutarla, standart girdiden öder (send -yes -to -amount -uri -), beklenen
    tutarı tutmayan ya da ardından başka girdi gelen bağlantı 2 ile durur ve hiçbir şey imzalanmaz;
    etkileşimli gönderimde bağlantı sahte terminale yapıştırılır ve onay "evet" ile değil, istemin o an
    gösterdiği kodla verilir (yinelemede "yinele" ve kod); bağlantıyla birlikte ikinci bir satır
    yapıştırılırsa (çok satırlı metin) komut bağlantıyı okunmuş saymaz ve 2 ile durur; onay sorusunda
    basılan Ctrl-C ödemeyi yaptırmaz ve komutu, tuşun olağan sonucuyla, SIGINT ile bitirir

Kapsamadıkları: TLS'li API, testnet, birden çok düğüm, elle yazan bir insan.

Regtest'te hedef sabittir ve düğüm durmadan kazar: saniyede onlarca ya da yüzlerce blok. Damgalar medyan + 1 ile
ilerlediğinden zincirin zamanı saatin önüne geçer ve yaklaşık 1800 bloktan sonra FTL'ye (300 sn) dayanır.
O andan sonra düğüm kendi kazdığı bloğu saat ilerleyene kadar "blok zamanı çok ileride" diye geri çevirir,
bunu günlüğüne GERİDE hatasıyla yazar ve kazım saniyede birkaç bloğa iner (network/miner.go). Senaryo iki
dönemde de çalışır (onay beklemeleri buna göre uzundur); düğüm günlüğündeki hata denetimi yalnızca bu
kaydı saymaz. Hızlı dönemde işlemin varsayılan süresi (1440 blok) birkaç saniyede dolardı; gönderimler
bu yüzden -lifetime ile, yavaşlamanın başladığı yüksekliğin ötesine uzanan bir süreyle yapılır.

Kullanım (ikililer önce derlenir):
    go build -o /tmp/qbtc . && go build -o /tmp/qbtc-wallet ./cmd/qbtc-wallet
    python3 -I scripts/uctan_uca.py /tmp/qbtc /tmp/qbtc-wallet

Çıkış kodu: 0 bütün denetimler tuttu; 1 bir denetim tutmadı ya da süre aşıldı (betik ilk farkta durur);
2 kullanım hatası. Betik geçici bir dizinde çalışır ve çıkarken onu siler; başlattığı düğümü her durumda
durdurur. Sınama cüzdanlarının parolaları her koşuda rastgele üretilir ve çıktıda gizlenir; yedek kodları
hiç okunmaz. Yalnızca Linux (pty) ve Python'un standart kütüphanesi.
"""

import collections
import json
import os
import pty
import re
import secrets
import select
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import termios
import time
import urllib.error
import urllib.parse
import urllib.request

# Cüzdanın çıkış kodları (cmd/qbtc-wallet/main.go, docs/CUZDAN.md "Çıkış kodları").
EXIT_OK = 0
EXIT_ERROR = 1
EXIT_USAGE = 2
EXIT_OPEN = 3
EXIT_CONFIRMED = 4
EXIT_CONFLICT = 7

DECIMALS = 8  # core.AmountDecimals; düğümün /balance yanıtındaki decimals ile karşılaştırılır
SCRIPTED = ("0.001", 100_000)  # send -yes ile gönderilen tutar: komut satırındaki yazımı ve taban birimi
TYPED = ("0.002", 200_000)  # sahte terminalden onaylanarak gönderilen tutar
LINK_SCRIPTED = ("0.004", 400_000)  # ödeme bağlantısıyla, send -yes ile gönderilen tutar
LINK_TYPED = ("0.003", 300_000)  # ödeme bağlantısıyla, sahte terminalden onay koduyla gönderilen tutar
# İşlem süresi, blok (send -lifetime). Yavaşlamanın başladığı yükseklikten (~1800) büyük olmalı ki işlem
# hızlı dönemde eskimesin; ağın en uzun süresinin (10080) epey altında kalmalı ki cüzdanın saatten
# kestirdiği yükseklik sınırı (wallet.ErrTipAhead), genesis'i yeni kazılmış bir regtest'te de aşılmasın.
LIFETIME = "5000"

REGTEST_ADDRESS = re.compile(r"rkuant1[qpzry9x8gf2tvdw0s3jn54khce6mua7l]{59}")
FUTURE_BLOCK = "blok zamanı çok ileride"  # core.ErrTimestampFuture: regtest'te beklenen ret (yukarıda)

TOTAL_TIMEOUT = 300  # bütün koşunun üst sınırı, sn (olağan koşu bir dakikanın altındadır)
COMMAND_TIMEOUT = 120  # tek cüzdan komutu (Argon2id ve düğümün hız sınırındaki beklemeler dahil)
STARTUP_TIMEOUT = 60  # düğümün API'yi açması
FUNDING_TIMEOUT = 120  # ilk kazım ödülünün olgunlaşması
CONFIRM_TIMEOUT = 90  # gönderilen işlemin onaylanması
ECHO_TIMEOUT = 10  # parola isteminden sonra terminal yankısının kapanması
POLL_INTERVAL = 0.5  # düğümün IP başına hız sınırını (10 istek/sn) zorlamayan yoklama aralığı

Wallet = collections.namedtuple("Wallet", "file password_file password address")


class Failure(Exception):
    """Tutmayan denetim ya da senaryonun sürdürülemediği durum. Betik ilk farkta durur."""

    def __init__(self, label, found="", output=""):
        super().__init__(label)
        self.label = label
        self.found = found  # beklenenin yerine görülen, tek satır
        self.output = output  # ilgili komutun çıktısı


def free_ports(count):
    """127.0.0.1'de şu an boş olan count ayrı TCP kapısı döner (düğüm açana kadar başkası alabilir)."""
    socks = [socket.socket() for _ in range(count)]
    try:
        for s in socks:
            s.bind(("127.0.0.1", 0))
        return [s.getsockname()[1] for s in socks]
    finally:
        for s in socks:
            s.close()


def echo_off(fd):
    """Sahte terminalin yankısı kapanana kadar (en çok ECHO_TIMEOUT) bekler; kapandıysa True döner.

    Linux'ta ana uçtan okunan ayarlar bağlı ucun, yani komutun gördüğü terminalin ayarlarıdır.
    """
    deadline = time.monotonic() + ECHO_TIMEOUT
    while True:
        try:
            if not termios.tcgetattr(fd)[3] & termios.ECHO:
                return True
        except termios.error:
            return False
        if time.monotonic() > deadline:
            return False
        time.sleep(0.01)


def tail(text, lines):
    """Metnin son satırlarını, her biri kırpılmış ve girintili olarak döner."""
    return "\n".join("    " + line[:700] for line in text.rstrip().split("\n")[-lines:])


class Scenario:
    def __init__(self, node_bin, wallet_bin, workdir):
        self.node_bin = node_bin
        self.wallet_bin = wallet_bin
        self.dir = workdir
        self.node = None
        self.node_log = os.path.join(workdir, "node.log")
        self.url = ""
        self.passed = 0
        self.passwords = []
        # Ortamdaki vekil (http_proxy) ayarları yerel düğüme giden istekleri saptırmasın.
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def expect(self, label, ok, found="", output=""):
        if not ok:
            raise Failure(label, found, output)
        self.passed += 1
        print("TAMAM  " + label, flush=True)

    def expect_code(self, label, want, rc, output):
        self.expect("%s: çıkış kodu %d" % (label, want), rc == want, "çıkış kodu %d" % rc, output)

    def wallet(self, args, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, piped=None):
        """Cüzdan komutunu terminalsiz koşar; (çıkış kodu, çıktı, hata çıktısı) döner.

        Komutun girdisi kapalıdır; piped verilirse girdi o metni taşıyan bir borudur (terminal değildir).
        Varsayılan olarak hata çıktısı (istemler, uyarılar, hata iletileri) çıktıya karışır.
        """
        feed = {"stdin": subprocess.DEVNULL} if piped is None else {"input": piped.encode()}
        try:
            done = subprocess.run([self.wallet_bin] + args, stdout=stdout, stderr=stderr,
                                  timeout=COMMAND_TIMEOUT, **feed)
        except subprocess.TimeoutExpired:
            raise Failure("cüzdan komutu %d sn'de bitmedi: %s" % (COMMAND_TIMEOUT, " ".join(args))) from None
        return (done.returncode, (done.stdout or b"").decode("utf-8", "replace"),
                (done.stderr or b"").decode("utf-8", "replace"))

    def code(self, label, want, args, piped=None):
        rc, out, _ = self.wallet(args, piped=piped)
        self.expect_code(label, want, rc, out)
        return out

    def wallet_pty(self, args, answers):
        """Cüzdan komutunu sahte terminalde koşar ve istemleri göründükçe yanıtlar.

        answers sırayla (istem parçası, yanıt, gizli) üçlüleridir; yanıt yalnızca istemi görüldükten sonra
        yazılır. İstem parçası derlenmiş bir düzenli ifade (bayt) de olabilir; o zaman yanıt, eşleşmeyle
        çağrılan bir işlevdir (istemin gösterdiği onay kodunu yazmak için). Gizli yanıt (parola) terminalin
        yankısı kapanmadan yazılmaz: cüzdan istemi basar, sonra
        parolayı yankısız okur (term.ReadPassword) ve arada yazılan parola ekrana düşerdi. Yankı kapanmazsa
        parola hiç yazılmaz. (çıkış kodu, çıktı, yanıtlanan istem sayısı) döner.
        """
        pid, fd = pty.fork()
        if pid == 0:
            try:
                os.execv(self.wallet_bin, [self.wallet_bin] + args)
            finally:
                os._exit(127)
        out = b""
        fresh = b""  # son yanıttan beri gelen çıktı; sıradaki istem burada aranır
        answered = 0
        status = None
        deadline = time.monotonic() + COMMAND_TIMEOUT
        try:
            while True:
                if time.monotonic() > deadline:
                    raise Failure("cüzdan komutu sahte terminalde %d sn'de bitmedi: %s"
                                  % (COMMAND_TIMEOUT, " ".join(args)), output=out.decode("utf-8", "replace"))
                if not select.select([fd], [], [], 1.0)[0]:
                    continue
                try:
                    data = os.read(fd, 4096)
                except OSError:  # Linux'ta komut çıkınca sahte terminalin ana ucu EIO verir
                    break
                if not data:
                    break
                out += data
                fresh += data
                if answered == len(answers):
                    continue
                prompt, answer, secret = answers[answered]
                found = prompt.search(fresh) if isinstance(prompt, re.Pattern) else prompt.encode() in fresh
                if found:
                    if callable(answer):
                        answer = answer(found)
                    if secret and not echo_off(fd):
                        raise Failure("%r istemi terminalin yankısını kapatmadı; parola yazılmadı" % prompt,
                                      output=out.decode("utf-8", "replace"))
                    os.write(fd, answer.encode() + b"\n")
                    fresh = b""
                    answered += 1
            _, status = os.waitpid(pid, 0)
        finally:
            if status is None:
                try:
                    os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                os.waitpid(pid, 0)
            os.close(fd)
        return os.waitstatus_to_exitcode(status), out.decode("utf-8", "replace"), answered

    def code_pty(self, label, want, args, answers):
        rc, out, answered = self.wallet_pty(args, answers)
        problems = []
        if answered < len(answers):
            prompt = answers[answered][0]
            problems.append("%r istemi gelmedi" % (prompt.pattern.decode() if isinstance(prompt, re.Pattern) else prompt))
        if any(secret and not callable(answer) and answer in out for _, answer, secret in answers):
            problems.append("parola terminalde göründü")
        if rc != want:
            problems.append("çıkış kodu %d" % rc)
        self.expect("%s: çıkış kodu %d" % (label, want), not problems, "; ".join(problems), out)
        return out

    def get(self, url):
        """JSON okur; düğümün hız sınırına takılırsa (429, Retry-After: 1) bekleyip yineler."""
        for _ in range(30):
            try:
                with self.opener.open(url, timeout=10) as response:
                    return json.load(response)
            except urllib.error.HTTPError as e:
                if e.code != 429:
                    raise
                time.sleep(1)
        raise urllib.error.URLError("düğüm hız sınırından çıkmadı")

    def api(self, path, **params):
        try:
            return self.get(self.url + path + "?" + urllib.parse.urlencode(params))
        except (OSError, ValueError) as e:  # URLError bir OSError'dır
            raise Failure("düğümün API'si yanıt vermedi (%s): %s" % (path, e)) from None

    def new_wallet(self, name):
        """Regtest sınama cüzdanı oluşturur. new'in standart çıktısı yedek kodunu taşır: hiç okunmaz."""
        wallet_file = os.path.join(self.dir, name + ".json")
        password_file = os.path.join(self.dir, name + ".parola")
        password = secrets.token_urlsafe(18)
        self.passwords.append(password)
        with open(password_file, "w", encoding="utf-8") as f:
            f.write(password + "\n")
        rc, _, err = self.wallet(["new", "-wallet", wallet_file, "-network", "regtest", "-password-file",
                                  password_file, "-skip-backup-check"],
                                 stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        self.expect_code("new (%s)" % name, EXIT_OK, rc, err)
        # address adresi standart çıktıya, açıklamasını hata çıktısına yazar.
        rc, out, err = self.wallet(["address", "-wallet", wallet_file], stderr=subprocess.PIPE)
        address = out.strip()
        self.expect("%s cüzdanının adresi regtest adresi (rkuant1...)" % name,
                    rc == EXIT_OK and REGTEST_ADDRESS.fullmatch(address) is not None,
                    "çıkış kodu %d" % rc, out + err)
        return Wallet(wallet_file, password_file, password, address)

    def start_node(self, mine_to):
        """Düğümü regtest'te, eşsiz ve tek iş parçacığıyla mine_to adresine kazarak açar."""
        api_port, p2p_port = free_ports(2)
        self.url = "http://127.0.0.1:%d" % api_port
        with open(self.node_log, "wb") as log:
            self.node = subprocess.Popen(
                [self.node_bin, "-network", "regtest", "-db", os.path.join(self.dir, "db"), "-discover=false",
                 "-mine-threads", "1", "-api", "127.0.0.1:%d" % api_port, "-port", "127.0.0.1:%d" % p2p_port,
                 "-mine", mine_to],
                stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
        deadline = time.monotonic() + STARTUP_TIMEOUT
        while True:
            if self.node.poll() is not None:
                raise Failure("düğüm açılmadı", "çıkış kodu %d" % self.node.returncode)
            try:
                self.get(self.url + "/latestblock")
                break
            except (OSError, ValueError):
                pass
            if time.monotonic() > deadline:
                raise Failure("düğümün API'si %d sn'de açılmadı" % STARTUP_TIMEOUT)
            time.sleep(POLL_INTERVAL)
        self.expect("düğüm regtest'te açıldı ve API'si yanıt veriyor", True)

    def stop_node(self):
        if self.node is None or self.node.poll() is not None:
            return
        self.node.terminate()
        try:
            self.node.wait(15)
        except subprocess.TimeoutExpired:
            self.node.kill()
            self.node.wait()

    def wait_funded(self, address):
        """Kazım ödülü olgunlaşıp adresin onaylı bakiyesine geçene kadar bekler (regtest'te birkaç blok)."""
        deadline = time.monotonic() + FUNDING_TIMEOUT
        while True:
            balance = self.api("/balance", address=address)
            if balance.get("balance", 0) >= 10 ** DECIMALS:
                break
            if self.node.poll() is not None:
                raise Failure("düğüm kazarken kapandı", "çıkış kodu %d" % self.node.returncode)
            if time.monotonic() > deadline:
                raise Failure("kazım ödülü %d sn'de bakiyeye geçmedi" % FUNDING_TIMEOUT, json.dumps(balance))
            time.sleep(POLL_INTERVAL)
        self.expect("düğüm kazıyor ve olgunlaşan ödül ödeyen cüzdanın bakiyesinde", True)

    def wait_confirmed(self, payer, request_id=None):
        """İşlem onaylanana kadar pending -close sorar: kayıt açıkken komut 3, onaylanınca 4 verir."""
        args = ["pending", "-wallet", payer.file, "-node", self.url, "-close"]
        label = "pending -close (kimliksiz ödeme)"
        if request_id:
            args += ["-id", request_id]
            label = "pending -close -id " + request_id
        deadline = time.monotonic() + CONFIRM_TIMEOUT
        while True:
            rc, out, _ = self.wallet(args)
            if rc != EXIT_OPEN or time.monotonic() > deadline:
                break
            time.sleep(POLL_INTERVAL)
        self.expect_code(label, EXIT_CONFIRMED, rc, out)

    def check_node(self):
        """Düğüm senaryonun sonunda ayaktadır ve günlüğüne beklenmeyen bir hata (ERROR) yazmamıştır.

        Beklenen tek hata, düğümün kendi kazdığı bloğu FUTURE_BLOCK nedeniyle geri çevirdiğini söyleyen
        kayıttır (dosyanın başındaki açıklama); sayısı bilgi olarak yazılır.
        """
        self.expect("düğüm hâlâ çalışıyor", self.node.poll() is None, "çıkış kodu %s" % self.node.returncode)
        blocks = warnings = future = 0
        errors = []
        with open(self.node_log, encoding="utf-8", errors="replace") as f:
            for line in f:
                try:
                    record = json.loads(line)
                except ValueError:  # açılış başlığı ve yazılmakta olan son satır JSON değildir
                    continue
                if record.get("level") == "ERROR":
                    if FUTURE_BLOCK in str(record.get("neden", "")):
                        future += 1
                    else:
                        errors.append(line.rstrip())
                elif record.get("level") == "WARN":
                    warnings += 1
                elif record.get("msg") == "blok kazıldı":
                    blocks += 1
        # Günlüğün biçimi değişirse döngü hiçbir kaydı tanımaz: hata denetimi boş yere geçmesin.
        self.expect("düğümün günlüğü okunuyor (kazılan blokların kayıtları var)", blocks > 0)
        self.expect("düğümün günlüğünde beklenmeyen hata satırı yok", not errors, "%d satır" % len(errors),
                    "\n".join(errors))
        print("BİLGİ  düğüm %d blok kazdı; günlüğünde %d uyarı ve %d \"%s\" hatası var"
              % (blocks, warnings, future, FUTURE_BLOCK), flush=True)

    def run(self):
        payer = self.new_wallet("odeyen")
        receiver = self.new_wallet("alici")
        self.start_node(payer.address)
        self.wait_funded(payer.address)
        self.code("info (ödeyen cüzdan)", EXIT_OK, ["info", "-wallet", payer.file, "-node", self.url])

        send = ["send", "-wallet", payer.file, "-node", self.url, "-to", receiver.address, "-lifetime", LIFETIME]
        scripted = send + ["-amount", SCRIPTED[0], "-password-file", payer.password_file, "-yes"]
        review = ["review", "-wallet", payer.file, "-to", receiver.address, "-amount", SCRIPTED[0]]
        typed = send + ["-amount", TYPED[0]]
        password = ("Parola: ", payer.password, True)

        # Kimlikli ödeme, sonucu ve aynı kimliğin yeniden gelmesi.
        self.code("send -id fatura-1", EXIT_OK, scripted + ["-id", "fatura-1"])
        self.wait_confirmed(payer, "fatura-1")
        self.code("send -id fatura-1 yeniden (ödeme yapılmış, yeni işlem imzalanmaz)", EXIT_CONFIRMED,
                  scripted + ["-id", "fatura-1"])

        # Başka kimlik, aynı alıcıya aynı tutarda ayrı bir ödemedir.
        out = self.code("send -id fatura-2 (aynı alıcı, aynı tutar)", EXIT_OK, scripted + ["-id", "fatura-2"])
        last = re.search(r"Kimlik: ([0-9a-f]{64})", out)
        self.wait_confirmed(payer, "fatura-2")

        # Kimliksiz istek, o alıcıya o tutarda ödeme varken yinelemedir: 7 ve -repeat-of.
        out = self.code("kimliksiz send (yineleme, hiçbir şey imzalanmaz)", EXIT_CONFLICT, scripted)
        offered = re.search(r"-repeat-of ([0-9a-f]{64})", out)
        self.expect("kimliksiz send -repeat-of ile son ödemenin (fatura-2) kimliğini veriyor",
                    last is not None and offered is not None and offered.group(1) == last.group(1), output=out)
        self.code("kimliksiz send -repeat-of", EXIT_OK, scripted + ["-repeat-of", offered.group(1)])
        self.wait_confirmed(payer)

        # Gözden geçirilmemiş kimliksiz ödeme kimlikli isteği durdurur; işareti yalnızca terminal koyar.
        fatura_3 = scripted + ["-id", "fatura-3"]
        self.code("send -id fatura-3 (kimliksiz ödeme gözden geçirilmedi)", EXIT_CONFLICT, fatura_3)
        self.code("review terminalsiz, yanıt borudan (işaretlemez)", EXIT_ERROR, review, piped="incelendi\n")
        self.code("send -id fatura-3 (işaret konmadı)", EXIT_CONFLICT, fatura_3)
        self.code_pty("review sahte terminalde, incelendi", EXIT_OK, review,
                      [("incelendi yazın: ", "incelendi", False)])
        self.code("send -id fatura-3 (işaretten sonra)", EXIT_OK, fatura_3)
        self.wait_confirmed(payer, "fatura-3")
        self.code("pending -id (hiç kullanılmamış kimlik)", EXIT_OK,
                  ["pending", "-wallet", payer.file, "-node", self.url, "-id", "kullanilmadi"])

        # Etkileşimli gönderim: -yes ve -password-file yok; onay ve parola sahte terminalden yazılır.
        self.code_pty("etkileşimli send (evet, parola)", EXIT_OK, typed,
                      [("evet yazın: ", "evet", False), password])
        self.wait_confirmed(payer)
        self.code_pty("etkileşimli send, yineleme (yinele, parola)", EXIT_OK, typed,
                      [("yinele yazın: ", "yinele", False), password])
        self.wait_confirmed(payer)
        self.code_pty("etkileşimli send, yineleme (yinele yerine başka yanıt)", EXIT_ERROR, typed,
                      [("yinele yazın: ", "hayir", False)])
        self.code("pending (açık kayıt yok: son komut hiçbir şey imzalamadı)", EXIT_OK,
                  ["pending", "-wallet", payer.file, "-node", self.url])

        # Ödeme bağlantısı (deneysel; docs/CUZDAN.md "Ödeme bağlantısı"). Alıcı bağlantıyı yazdırır: tutarlı
        # yazımı ve QR koduna konacak yazımı (adres büyük harf); ikisi de standart çıktıda tek satırdır.
        link_args = ["address", "-wallet", receiver.file, "-uri", "-amount"]
        rc, out, err = self.wallet(link_args + [LINK_SCRIPTED[0]], stderr=subprocess.PIPE)
        link = out.strip()
        self.expect("address -uri -amount bağlantıyı yazıyor (kuantbtc:<adres>?amount=%s)" % LINK_SCRIPTED[0],
                    rc == EXIT_OK and link == "kuantbtc:%s?amount=%s" % (receiver.address, LINK_SCRIPTED[0]),
                    "çıkış kodu %d" % rc, out + err)
        rc, out, err = self.wallet(link_args + [LINK_TYPED[0], "-qr"], stderr=subprocess.PIPE)
        qr = out.strip()
        self.expect("address -uri -qr adresi büyük harfle yazıyor",
                    rc == EXIT_OK and qr == "kuantbtc:%s?amount=%s" % (receiver.address.upper(), LINK_TYPED[0]),
                    "çıkış kodu %d" % rc, out + err)

        # Betik bağlantıyı beklediği alıcı ve tutarla, standart girdiden öder. Beklenen tutarı tutmayan,
        # ardından başka girdi gelen ya da -yes verilmeden borudan gelen bağlantı hiçbir şey imzalatmaz.
        by_link = ["send", "-wallet", payer.file, "-node", self.url, "-lifetime", LIFETIME, "-uri", "-"]
        expected = by_link + ["-password-file", payer.password_file, "-yes", "-id", "fatura-4", "-to", receiver.address]
        self.code("send -yes -uri - (beklenen tutar bağlantıdaki değil)", EXIT_USAGE,
                  expected + ["-amount", LINK_TYPED[0]], piped=link + "\n")
        self.code("send -yes -uri - (girdide bağlantıdan sonra ikinci satır)", EXIT_USAGE,
                  expected + ["-amount", LINK_SCRIPTED[0]], piped=link + "\nevet\n")
        self.code("send -uri - terminalsiz, -yes yok (onay borudan okunmaz)", EXIT_USAGE, by_link,
                  piped=link + "\nevet\n")
        self.code("pending -id fatura-4 (reddedilen bağlantılar hiçbir şey imzalamadı)", EXIT_OK,
                  ["pending", "-wallet", payer.file, "-node", self.url, "-id", "fatura-4"])
        self.code("send -yes -id fatura-4 -uri - (beklenen alıcı ve tutar bağlantıdakilerle aynı)", EXIT_OK,
                  expected + ["-amount", LINK_SCRIPTED[0]], piped=link + "\n")
        self.wait_confirmed(payer, "fatura-4")

        # Etkileşimli gönderim: bağlantı (QR yazımı) sahte terminale yapıştırılır. Onay "evet" ya da kodsuz
        # "yinele" ile verilemez; istemin o an gösterdiği kod yazılır.
        paste = ("Ödeme bağlantısı: ", qr, False)
        code_prompt = re.compile("onay kodunu yazın \\((\\d{4})\\): ".encode())
        repeat_prompt = re.compile("onay kodunu yazın \\(yinele (\\d{4})\\): ".encode())
        self.code_pty("etkileşimli send -uri - (onay sorusuna evet: ödeme yapılmaz)", EXIT_ERROR, by_link,
                      [paste, ("onay kodunu yazın (", "evet", False)])
        # Bağlantıyla birlikte yapıştırılan ikinci satır onay sorusuna ya da kabuğa kalmaz: terminalden tek
        # satır beklenir, çok satırlı metinde komut hiçbir şey sormadan durur.
        self.code_pty("etkileşimli send -uri - (bağlantıyla birlikte ikinci satır yapıştırıldı)", EXIT_USAGE, by_link,
                      [("Ödeme bağlantısı: ", qr + "\nevet", False)])
        # Onay sorusunda basılan Ctrl-C: susturulmuş terminalde tuş sinyal üretmez; komut "Vazgeçildi" yazar,
        # terminali boşaltır ve SIGINT'i kendisi üretir (çıkış durumu sinyaldir, bir çıkış kodu değil).
        out = self.code_pty("etkileşimli send -uri - (onay sorusunda Ctrl-C: komut SIGINT ile biter)",
                            -signal.SIGINT, by_link, [paste, (code_prompt, lambda m: "\x03", False)])
        self.expect("onay sorusu kesilince komut Vazgeçildi yazıyor", "Vazgeçildi; hiçbir şey imzalanmadı." in out,
                    output=out)
        self.code_pty("etkileşimli send -uri - (bağlantı, onay kodu, parola)", EXIT_OK, by_link,
                      [paste, (code_prompt, lambda m: m.group(1).decode(), False), password])
        self.wait_confirmed(payer)
        self.code_pty("etkileşimli send -uri -, yineleme (kodsuz yinele: ödeme yapılmaz)", EXIT_ERROR, by_link,
                      [paste, ("onay kodunu yazın (yinele ", "yinele", False)])
        self.code("pending (açık kayıt yok: son komut hiçbir şey imzalamadı)", EXIT_OK,
                  ["pending", "-wallet", payer.file, "-node", self.url])
        self.code_pty("etkileşimli send -uri -, yineleme (yinele ve onay kodu, parola)", EXIT_OK, by_link,
                      [paste, (repeat_prompt, lambda m: "yinele " + m.group(1).decode(), False), password])
        self.wait_confirmed(payer)

        # Alıcıya dört betik ödemesi, iki etkileşimli ödeme ve bağlantıyla üç ödeme ulaştı; ücretleri ödeyen
        # karşılar.
        total = 4 * SCRIPTED[1] + 2 * TYPED[1] + LINK_SCRIPTED[1] + 2 * LINK_TYPED[1]
        shown = "%d.%0*d" % (total // 10 ** DECIMALS, DECIMALS, total % 10 ** DECIMALS)
        balance = self.api("/balance", address=receiver.address)
        self.expect("alıcının zincirdeki bakiyesi tam %d birim (4 x %s + 2 x %s + %s + 2 x %s)"
                    % (total, SCRIPTED[0], TYPED[0], LINK_SCRIPTED[0], LINK_TYPED[0]),
                    balance.get("balance") == total and balance.get("decimals") == DECIMALS, json.dumps(balance))
        out = self.code("info (alıcı cüzdan)", EXIT_OK, ["info", "-wallet", receiver.file, "-node", self.url])
        self.expect("alıcı cüzdan bakiyesini %s gösteriyor" % shown, shown in out, output=out)
        self.check_node()

    def masked(self, text):
        """Metindeki sınama parolalarını gizler. Satırlar kırpılmadan önce uygulanır: kırpma parolayı bölmesin."""
        for password in self.passwords:
            text = text.replace(password, "<parola>")
        return text

    def report(self, failure):
        """Tutmayan denetimi, komutun çıktısını (parolalar gizlenerek) ve düğüm günlüğünün sonunu yazar."""
        text = "FARKLI " + failure.label
        if failure.found:
            text += "\n    görülen: " + failure.found
        if failure.output.strip():
            text += "\n" + tail(self.masked(failure.output), 40)
        try:
            with open(self.node_log, encoding="utf-8", errors="replace") as f:
                text += "\nDüğüm günlüğünün sonu:\n" + tail(self.masked(f.read()), 15)
        except OSError:
            pass
        print(text)
        print("SONUÇ  %d denetim tuttu, sonra durdu" % self.passed, flush=True)


def on_alarm(signum, frame):
    raise Failure("toplam süre (%d sn) aşıldı" % TOTAL_TIMEOUT)


def on_term(signum, frame):
    raise SystemExit(1)


def main(argv):
    if len(argv) != 3 or not all(os.path.isfile(p) and os.access(p, os.X_OK) for p in argv[1:]):
        print("Kullanım: python3 -I scripts/uctan_uca.py DÜĞÜM_İKİLİSİ CÜZDAN_İKİLİSİ", file=sys.stderr)
        return 2
    os.umask(0o077)  # parola dosyaları, cüzdanlar ve düğümün veri dizini yalnızca bu kullanıcıya açık
    workdir = tempfile.mkdtemp(prefix="kuantbtc-uctan-uca-")
    scenario = Scenario(os.path.abspath(argv[1]), os.path.abspath(argv[2]), workdir)
    signal.signal(signal.SIGALRM, on_alarm)
    signal.signal(signal.SIGTERM, on_term)
    signal.alarm(TOTAL_TIMEOUT)
    started = time.monotonic()
    try:
        scenario.run()
        print("SONUÇ  %d denetimin hepsi tuttu (%d sn)" % (scenario.passed, time.monotonic() - started))
        return 0
    except Failure as failure:
        scenario.report(failure)
        return 1
    finally:
        signal.alarm(0)
        signal.signal(signal.SIGTERM, signal.SIG_IGN)  # temizlik ikinci bir sinyalle yarıda kalmasın
        scenario.stop_node()
        shutil.rmtree(workdir, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main(sys.argv))
