"""Cüzdanın anahtar türetme ve yedek kodu vektörlerini (wallet/testdata/vectors.json) Go kodundan
bağımsız olarak yeniden hesaplar ve depodakiyle karşılaştırır.

Kullanım: python3 -I scripts/cuzdan_vektor.py [--yaz] [OPENSSL]   (depo kökünden; OPENSSL varsayılan "openssl")

Her vektör için hesaplananlar:
  - tohum: HMAC-SHA256(anahtar: ana sır, ileti: "QBTC-WALLET-KEY-v1" ‖ 0x00 ‖ ağ adı ‖ 0x00 ‖ sıra),
    sıra 4 baytlık büyük-endian sayı                                              (standart kitaplık)
  - yedek kodu: "kuantbtc-yedek-v1", ağ adı ve dörder haneli 18 grup; gruplar ana sır ile
    SHA-256("QBTC-WALLET-RECOVERY-v1" ‖ 0x00 ‖ ağ adı ‖ 0x00 ‖ ana sır) özetinin ilk 4 baytıdır
                                                                                  (standart kitaplık)
  - açık anahtar: ML-DSA-65 KeyGen(tohum)                                        (OpenSSL 3.5+)
  - hesap kimliği (account_id): 0x01 ‖ SHA-256(field("QBTC-ADDR-v1") ‖ açık anahtar), 66 hex;
    adres (address): Bech32m(ağ öneki, hesap kimliğinin 33 baytı). İkisinin kuralı bağımsız adres
    betiğinden (scripts/adres_vektor.py) alınır; o betik kendi vektör dosyasıyla ve BIP-350'nin
    vektörleriyle ayrıca denetlenir                                               (standart kitaplık)

Go tarafında aynı dosyayı wallet/vectors_test.go okur: cüzdanın crypto/mldsa ile türettiği anahtar,
hesap kimliği ve adres burada OpenSSL ile hesaplanana eşit olmalıdır.

Çıkış kodu:
  0  hesaplananların hepsi depodakiyle aynı
  1  fark ya da beklenmeyen sonuç
  3  standart kitaplıkla yapılan denetimler geçti (tohum, yedek kodu, depodaki adresin depodaki
     hesap kimliğinin yazımı olduğu); bu OpenSSL ML-DSA-65'i desteklemediği için (3.5 öncesi) açık
     anahtar ve ondan türeyen hesap kimliği denetlenemedi

--yaz dosyayı aşağıdaki girdilerden yeniden üretir (OpenSSL 3.5+ gerekir). Yalnızca vektör eklerken
kullanılır: var olan bir vektörün değişmesi, eski yedek kodlarının başka adres vermesi demektir.

Yalnızca standart kitaplık kullanır. Buradaki ana sırlar herkesçe bilinen sınama değerleridir;
gerçek cüzdan için kullanılmaz.
"""

import hashlib
import hmac
import importlib.util
import json
import pathlib
import subprocess
import sys
import tempfile

KEY_TAG = b"QBTC-WALLET-KEY-v1"
RECOVERY_TAG = b"QBTC-WALLET-RECOVERY-v1"
RECOVERY_LABEL = "kuantbtc-yedek-v1"
PK_SIZE = 1952
# ML-DSA-65 SubjectPublicKeyInfo öneki (RFC 9881): ardından 1952 baytlık ham açık anahtar gelir.
SPKI_PREFIX = bytes.fromhex("308207b2300b0609608648016503040312038207a100")

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent
VECTORS = ROOT / "wallet" / "testdata" / "vectors.json"

sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
_spec = importlib.util.spec_from_file_location("adres_vektor", str(HERE / "adres_vektor.py"))
av = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(av)

# Vektörlerin girdileri: (ağ adı, ana sır, sıra). Ana sırlar bir metnin SHA-256 özetidir ya da
# sabit bir bayt desenidir. Cüzdanın bu sürümü yalnızca 0. sırayı kullanır; diğer sıralar türetme
# formülünün sıra alanını (4 bayt, büyük-endian) şimdiden sabitler.
def _text(n):
    return hashlib.sha256(("KuantBTC wallet test master %d" % n).encode("ascii")).digest()


INPUTS = [
    ("testnet", _text(1), 0),
    ("regtest", _text(1), 0),
    ("testnet", _text(2), 0),
    ("regtest", _text(3), 0),
    ("testnet", _text(1), 1),
    ("testnet", _text(1), 0x01020304),
    ("regtest", bytes(32), 0),
    ("testnet", bytes([0xFF]) * 32, 0),
]


# Depodaki her vektörün alanları, dosyadaki sırayla.
FIELDS = ("network", "index", "master", "seed", "public_key_sha256", "account_id", "address", "recovery_code")


def stop(code, msg):
    print(("ATLANDI: " if code == 3 else "HATA: ") + msg, file=sys.stderr)
    sys.exit(code)


def seed_for(master, network, index):
    msg = KEY_TAG + b"\x00" + network.encode("ascii") + b"\x00" + index.to_bytes(4, "big")
    return hmac.new(master, msg, hashlib.sha256).digest()


def recovery_code(master, network):
    check = hashlib.sha256(RECOVERY_TAG + b"\x00" + network.encode("ascii") + b"\x00" + master).digest()[:4]
    body = (master + check).hex()
    groups = [body[i:i + 4] for i in range(0, len(body), 4)]
    lines = [RECOVERY_LABEL + " " + network]
    lines += [" ".join(groups[i:i + 6]) for i in range(0, len(groups), 6)]
    return "\n".join(lines)


def openssl_supports(openssl):
    """OpenSSL sürümünü döndürür; ML-DSA-65 yoksa ya da OpenSSL çalışmıyorsa None."""
    try:
        version = subprocess.run([openssl, "version"], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        algs = subprocess.run([openssl, "list", "-signature-algorithms"], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    except OSError:
        return None
    if "ML-DSA-65" not in algs.stdout.decode("utf-8", "replace"):
        return None
    return version.stdout.decode("utf-8", "replace").strip()


def public_key(openssl, tmp, seed):
    """Tohumdan ML-DSA-65 açık anahtarını OpenSSL ile türetir (1952 bayt)."""
    key = str(pathlib.Path(tmp) / "sk.der")
    r = subprocess.run([openssl, "genpkey", "-algorithm", "ML-DSA-65", "-pkeyopt", "hexseed:" + seed.hex(),
                        "-outform", "DER", "-out", key], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if r.returncode != 0:
        stop(1, "anahtar üretimi başarısız: %s" % r.stderr.decode("utf-8", "replace").strip())
    r = subprocess.run([openssl, "pkey", "-inform", "DER", "-in", key, "-pubout", "-outform", "DER"],
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if r.returncode != 0:
        stop(1, "açık anahtar çıkarılamadı: %s" % r.stderr.decode("utf-8", "replace").strip())
    spki = r.stdout
    if len(spki) != len(SPKI_PREFIX) + PK_SIZE or not spki.startswith(SPKI_PREFIX):
        stop(1, "OpenSSL'in açık anahtar kodlaması beklenmedik (%d bayt)" % len(spki))
    return spki[len(SPKI_PREFIX):]


def compute(openssl):
    """Girdilerden vektörleri hesaplar. openssl None ise açık anahtar, hesap kimliği ve adres
    alanları yoktur."""
    out = []
    with tempfile.TemporaryDirectory() as tmp:
        for network, master, index in INPUTS:
            seed = seed_for(master, network, index)
            v = {"network": network, "index": index, "master": master.hex(), "seed": seed.hex()}
            if openssl is not None:
                key = public_key(openssl, tmp, seed)
                v["public_key_sha256"] = hashlib.sha256(key).hexdigest()
                v["account_id"] = av.account_id(key)
                v["address"] = av.encode_address(network, v["account_id"])
            v["recovery_code"] = recovery_code(master, network)
            out.append(v)
    return out


def main():
    for stream in (sys.stdout, sys.stderr):
        stream.reconfigure(encoding="utf-8", errors="replace")
    args = sys.argv[1:]
    write = "--yaz" in args
    args = [a for a in args if a != "--yaz"]
    openssl = args[0] if args else "openssl"
    version = openssl_supports(openssl)

    if write:
        if version is None:
            stop(1, "--yaz için ML-DSA-65 destekli OpenSSL (3.5 ya da sonrası) gerekir")
        doc = {
            "comment": "scripts/cuzdan_vektor.py --yaz ile üretildi (%s). Ana sırlar herkesçe bilinen sınama "
                       "değerleridir; gerçek cüzdan için kullanılmaz." % version,
            "vectors": compute(openssl),
        }
        VECTORS.parent.mkdir(parents=True, exist_ok=True)
        with open(VECTORS, "w", encoding="utf-8", newline="\n") as f:
            json.dump(doc, f, ensure_ascii=False, indent=2)
            f.write("\n")
        print("%s yazıldı: %d vektör (%s)" % (VECTORS.relative_to(ROOT).as_posix(), len(doc["vectors"]), version))
        return

    try:
        stored = json.loads(VECTORS.read_text(encoding="utf-8"))["vectors"]
    except (OSError, ValueError, KeyError) as e:
        stop(1, "%s okunamadı: %s" % (VECTORS, e))
    computed = compute(openssl if version is not None else None)
    if len(stored) != len(computed):
        stop(1, "depoda %d vektör var, betikte %d girdi" % (len(stored), len(computed)))
    for i, (s, c) in enumerate(zip(stored, computed)):
        for field in FIELDS:
            if field not in s:
                stop(1, "vektör %d: %s alanı depoda yok" % (i, field))
            if field in c and s[field] != c[field]:
                stop(1, "vektör %d (%s, sıra %d): %s farklı: depoda %r, hesaplanan %r"
                     % (i, c["network"], c["index"], field, s[field], c[field]))
        if sorted(s) != sorted(FIELDS):
            stop(1, "vektör %d: alanlar %s, beklenen %s" % (i, sorted(s), sorted(FIELDS)))
        # OpenSSL olmadan da denetlenir: depodaki adres depodaki hesap kimliğinin yazımıdır ve geri
        # çözülür; kimlik ile adres birbirinden kopamaz.
        try:
            if av.encode_address(s["network"], s["account_id"]) != s["address"] or \
                    av.decode_address(s["network"], s["address"]) != s["account_id"]:
                stop(1, "vektör %d: adres %r hesap kimliğinin (%r) yazımı değil" % (i, s["address"], s["account_id"]))
        except av.VectorError as e:
            stop(1, "vektör %d: hesap kimliği ya da adres geçersiz: %s" % (i, e))
    if version is None:
        stop(3, "tohum, yedek kodu ve adresin hesap kimliğiyle tutarlılığı %d vektörde aynı; bu OpenSSL "
                "ML-DSA-65'i desteklemediği için açık anahtar ve ondan türeyen hesap kimliği denetlenemedi "
                "(OpenSSL 3.5 ya da sonrası gerekir)" % len(stored))
    print("%s: %d vektörün tohumu, yedek kodu, açık anahtarı, hesap kimliği ve adresi depodakiyle aynı"
          % (version, len(stored)))


if __name__ == "__main__":
    main()
