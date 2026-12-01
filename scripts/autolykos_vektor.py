"""Autolykos v2 isabetini Go kodunu çağırmadan hesaplar; ortak vektör dosyasını üretir ve denetler.

Kullanım (depo kökünden):
  python3 -I scripts/autolykos_vektor.py denetle core/testdata/autolykos/v2_vectors.json
  python3 -I scripts/autolykos_vektor.py uret [-o DOSYA]

Fonksiyon Ergo'nun Autolykos v2'sidir. Normatif kaynak ergoplatform/ergo deposundaki
AutolykosPowScheme.scala dosyasıdır (hitForVersion2ForMessage, genIndexes, genElement); buradaki
hesap onun satır satır çevirisidir ve core/autolykos.go'dan ayrı yazılmıştır:
  prei8  = Blake2b256(msg ‖ nonce)'un son 8 baytı (işaretsiz, büyük-endian)
  i      = prei8 mod N, 4 bayt büyük-endian
  f      = Blake2b256(i ‖ h ‖ M)'nin son 31 baytı
  d      = Blake2b256(f ‖ msg ‖ nonce); ext = d ‖ d[0:3]
  idx_j  = (ext[j:j+4] büyük-endian) mod N, j = 0..31
  eleman = Blake2b256(idx_j (4 bayt büyük-endian) ‖ h ‖ M)'nin son 31 baytı (işaretsiz tamsayı)
  isabet = Blake2b256(32 elemanın toplamı, 32 bayt büyük-endian)
Girdiler: msg 32 bayt, nonce 8 bayt, h 4 bayt (Ergo'da yüksekliğin büyük-endian kodlaması), M 8192
bayt, N 1 ile 2^31 - 1 arasında (Ergo N'yi işaretli 32 bit tutar; ötesi burada tanımsızdır).

Buradaki Ergo sabitleri (M, N takvimi, resmî vektör) yalnızca değişmeyen kısmı Ergo'nun vektörüne
karşı doğrulamak içindir. Zincirin kendi M'si, tablo tohumu ve N takvimi kararlaştırılmadı
(docs/MAINNET-ONCESI.md madde 7); bu betik onlar için sabit önermez. M desenlerinden
"ergo-first-byte-flipped" ve "ergo-last-byte-flipped" yalnızca M'nin parametre olduğunu ve bütün
8192 baytının özete girdiğini sınayan desenlerdir, zincir sabiti değildir.

Vektör dosyası bir JSON nesnesidir:
  generator     bu betiğin yolu
  m_blake2b256  M deseninin adı -> o 8192 baytın Blake2b256 özeti (hex)
  vectors       sırayla vektörler: name, msg, nonce, h (hex), n (tamsayı), m (desen adı), hit (hex)
İlk vektör Ergo'nun resmî vektörüdür (AutolykosPowSchemeSpec.scala, 614.400 yüksekliği); betik onun
isabetini Ergo'nun yayımladığı değerle karşılaştırmadan dosya üretmez.

denetle  Dosya betiğin üreteceği baytlarla aynı olmalıdır (satır sonu CRLF olabilir).
uret     Vektör dosyasını üretir. -o verilmezse standart çıktıya yazar. Verilirse dosya yoksa
         yazılır, varsa içeriği aynı olmalıdır: var olan dosyanın üzerine yazılmaz.

Çıkış kodu: 0 tamam; 1 fark ya da geçersiz girdi; 2 kullanım hatası.

Yalnızca standart kitaplık kullanır (Python 3.8 ya da sonrası; Blake2b için hashlib.blake2b).
"""

import argparse
import hashlib
import json
import sys

K = 32  # bir çözümdeki tablo elemanı sayısı
MSG_SIZE = 32
NONCE_SIZE = 8
HEIGHT_SIZE = 4
M_SIZE = 8192
MAX_N = 2 ** 31 - 1  # Ergo N'yi işaretli 32 bit (Int) tutar

MAX_FILE_SIZE = 1 << 20
GENERATOR = "scripts/autolykos_vektor.py"

# Ergo'nun resmî vektörü (AutolykosPowSchemeSpec.scala, "test vectors for first increase in N
# value (height 614,400)"). ERGO_B o başlığın hedefidir: b = q / zorluk, q secp256k1'in grup
# mertebesi, zorluk 16384. Ergo'da geçerlilik isabet < b'dir.
ERGO_MSG = "548c3e602a8f36f8f2738f5f643b02425038044d98543a51cabaa9785e7e864f"
ERGO_NONCE = "0000000000003105"
ERGO_HEIGHT = 614400
ERGO_N = 70464240
ERGO_HIT = "0002fcb113fe65e5754959872dfdbffea0489bf830beb4961ddc0e9e66a1412a"
ERGO_B = 7067388259113537318333190002971674063283542741642755394446115914399301849

# Ergo'nun N takvimi (AutolykosPowScheme.calcN, başlık sürümü 2). Kendi takvimimiz bundan
# kopyalanmaz; burada yalnızca Ergo'nun calcN vektörlerini ve resmî vektörün N'sini doğrular.
ERGO_N_BASE = 2 ** 26
ERGO_INCREASE_START = 600 * 1024
ERGO_INCREASE_PERIOD = 50 * 1024
ERGO_INCREASE_HEIGHT_MAX = 4198400

M_PATTERNS = ("ergo", "ergo-first-byte-flipped", "ergo-last-byte-flipped")


class VectorError(Exception):
    """Geçersiz girdi ya da tutmayan vektör."""


def blake2b256(data):
    return hashlib.blake2b(data, digest_size=32).digest()


def check_inputs(msg, nonce, h, n, m):
    for label, value, size in (("msg", msg, MSG_SIZE), ("nonce", nonce, NONCE_SIZE),
                               ("h", h, HEIGHT_SIZE), ("M", m, M_SIZE)):
        if type(value) is not bytes:
            raise VectorError("%s bayt dizisi olmalı" % label)
        if len(value) != size:
            raise VectorError("%s %d bayt, %d olmalı" % (label, len(value), size))
    if type(n) is not int or not 1 <= n <= MAX_N:
        raise VectorError("N 1 ile %d arasında bir tamsayı olmalı: %r" % (MAX_N, n))


def element(index, h, m):
    """Tablonun index'inci elemanı (genElement, sürüm 2): Blake2b256(index ‖ h ‖ M)'nin son 31
    baytı, işaretsiz tamsayı olarak."""
    return int.from_bytes(blake2b256(index.to_bytes(4, "big") + h + m)[1:], "big")


def indexes(msg, nonce, h, n, m):
    """Toplanacak K elemanın tablo indeksleri (hitForVersion2ForMessage'ın ilk yarısı ile
    genIndexes)."""
    check_inputs(msg, nonce, h, n, m)
    prei8 = int.from_bytes(blake2b256(msg + nonce)[-8:], "big")
    i = (prei8 % n).to_bytes(4, "big")
    f = blake2b256(i + h + m)[1:]
    digest = blake2b256(f + msg + nonce)
    extended = digest + digest[:3]
    return [int.from_bytes(extended[j:j + 4], "big") % n for j in range(K)]


def hit(msg, nonce, h, n, m):
    """Autolykos v2 isabeti: 32 bayt, büyük-endian işaretsiz tamsayı olarak okunur."""
    total = sum(element(index, h, m) for index in indexes(msg, nonce, h, n, m))
    return blake2b256(total.to_bytes(32, "big"))  # 32 · 2^248 < 2^256: toplam 32 bayta sığar


def ergo_m():
    """Ergo'nun M sabiti: 0..1023 sayılarının 8 baytlık büyük-endian kodlamalarının birleşimi."""
    return b"".join(i.to_bytes(8, "big") for i in range(M_SIZE // 8))


def ergo_calc_n(height):
    """Ergo'nun tablo boyu takvimi (calcN, sürüm 2): 614.400'e kadar 2^26, sonra her 51.200 blokta
    bir "100'e böl, 105 ile çarp" adımı (tamsayı bölmesi), 4.198.400'den sonra sabit."""
    if type(height) is not int or height < 0:
        raise VectorError("yükseklik negatif olmayan bir tamsayı olmalı: %r" % (height,))
    height = min(ERGO_INCREASE_HEIGHT_MAX, height)
    if height < ERGO_INCREASE_START:
        return ERGO_N_BASE
    n = ERGO_N_BASE
    for _ in range((height - ERGO_INCREASE_START) // ERGO_INCREASE_PERIOD + 1):
        n = n // 100 * 105
    return n


def m_pattern(name):
    """Adı verilen M deseninin 8192 baytı. "ergo" dışındakiler yalnızca sınama desenidir."""
    m = bytearray(ergo_m())
    if name == "ergo-first-byte-flipped":
        m[0] ^= 0xFF
    elif name == "ergo-last-byte-flipped":
        m[-1] ^= 0xFF
    elif name != "ergo":
        raise VectorError("bilinmeyen M deseni: %s" % name)
    return bytes(m)


def cases():
    """Vektörlerin girdileri, dosyadaki sırayla: (ad, msg, nonce, h, N, M deseni)."""
    msg, nonce = bytes.fromhex(ERGO_MSG), bytes.fromhex(ERGO_NONCE)
    h = ERGO_HEIGHT.to_bytes(4, "big")
    out = [("ergo-614400", msg, nonce, h, ERGO_N, "ergo")]
    for label, value in (("3104", 0x3104), ("3106", 0x3106), ("zero", 0), ("max", 2 ** 64 - 1)):
        out.append(("nonce-" + label, msg, value.to_bytes(8, "big"), h, ERGO_N, "ergo"))
    for label, value in (("zero", 0), ("one", 1), ("614401", 614401), ("max", 2 ** 32 - 1)):
        out.append(("h-" + label, msg, nonce, value.to_bytes(4, "big"), ERGO_N, "ergo"))
    for height in (1, 614399, 665600, 1051200, 4198400):
        out.append(("ergo-n-at-%d" % height, msg, nonce, height.to_bytes(4, "big"),
                    ergo_calc_n(height), "ergo"))
    for n in (1, 2, 3, 31, 32, 33, 256, 65537, 2 ** 26, MAX_N):
        out.append(("n-%d" % n, msg, nonce, h, n, "ergo"))
    for label, value in (("zero", bytes(32)), ("ff", b"\xff" * 32), ("counting", bytes(range(32)))):
        out.append(("msg-" + label, value, nonce, h, ERGO_N, "ergo"))
    for pattern in M_PATTERNS[1:]:
        out.append(("m-" + pattern, msg, nonce, h, ERGO_N, pattern))
    # Etiket ve sayaçtan türetilmiş girdiler: elle seçilmemiş msg, nonce, h ve N değerleri.
    for counter in range(16):
        seed = blake2b256(b"autolykos-v2-vectors/derived/" + bytes([counter]))
        out.append(("derived-%02d" % counter,
                    blake2b256(seed + b"msg"),
                    blake2b256(seed + b"nonce")[:NONCE_SIZE],
                    blake2b256(seed + b"h")[:HEIGHT_SIZE],
                    1 + int.from_bytes(blake2b256(seed + b"n")[:4], "big") % MAX_N,
                    "ergo"))
    return out


def build():
    """Vektör dosyasının içeriğini hesaplar. Resmî Ergo vektörü tutmuyorsa durur."""
    digests = {name: blake2b256(m_pattern(name)).hex() for name in M_PATTERNS}
    vectors = []
    for name, msg, nonce, h, n, pattern in cases():
        vectors.append({"name": name, "msg": msg.hex(), "nonce": nonce.hex(), "h": h.hex(), "n": n,
                        "m": pattern, "hit": hit(msg, nonce, h, n, m_pattern(pattern)).hex()})
    names = [vector["name"] for vector in vectors]
    if len(set(names)) != len(names):
        raise VectorError("vektör adları benzersiz değil")
    official = vectors[0]
    if (official["name"], official["msg"], official["nonce"], official["n"], official["m"]) != (
            "ergo-614400", ERGO_MSG, ERGO_NONCE, ERGO_N, "ergo"):
        raise VectorError("ilk vektör Ergo'nun resmî vektörü olmalı")
    if official["hit"] != ERGO_HIT:
        raise VectorError("Ergo'nun resmî vektörü tutmuyor: hesaplanan %s, beklenen %s"
                          % (official["hit"], ERGO_HIT))
    if not int(official["hit"], 16) < ERGO_B:
        raise VectorError("Ergo'nun resmî vektörü hedefini karşılamıyor")
    return {"generator": GENERATOR, "m_blake2b256": digests, "vectors": vectors}


def serialize(doc):
    return json.dumps(doc, indent=2, ensure_ascii=True) + "\n"


def read_text(path):
    with open(path, "rb") as f:
        raw = f.read(MAX_FILE_SIZE + 1)
    if len(raw) > MAX_FILE_SIZE:
        raise VectorError("dosya %d bayttan büyük" % MAX_FILE_SIZE)
    try:
        return raw.decode("utf-8")
    except UnicodeDecodeError as e:
        raise VectorError("dosya UTF-8 değil: %s" % e)


def check(text, expected=None):
    """denetle: metin betiğin üreteceği baytlarla aynı olmalıdır (satır sonu CRLF olabilir)."""
    if expected is None:
        expected = serialize(build())
    got = text.replace("\r\n", "\n")
    if got == expected:
        return
    got_lines, expected_lines = got.split("\n"), expected.split("\n")
    for number, (a, b) in enumerate(zip(got_lines, expected_lines), 1):
        if a != b:
            raise VectorError("satır %d farklı: dosyada %s, betiğin ürettiği %s"
                              % (number, json.dumps(a), json.dumps(b)))
    raise VectorError("dosya %d satır, betiğin ürettiği %d satır" % (len(got_lines), len(expected_lines)))


def write_once(path, text):
    """Dosya yoksa yazar; varsa içeriği aynı olmalıdır. Var olan dosyanın üzerine yazılmaz."""
    try:
        with open(path, "x", encoding="ascii", newline="\n") as f:  # "x": dosya varsa açılmaz
            f.write(text)
    except FileExistsError:
        if read_text(path).replace("\r\n", "\n") != text:
            raise VectorError("%s var ve içeriği üretilen vektörlerden farklı; üzerine yazılmadı" % path)


def main(argv=None):
    for stream in (sys.stdout, sys.stderr):
        # newline: standart çıktıya yazılan dosya her platformda aynı baytlar olsun.
        stream.reconfigure(encoding="utf-8", errors="replace", newline="\n")
    parser = argparse.ArgumentParser(
        description="Autolykos v2 isabetini Go kodunu çağırmadan hesaplar; vektör dosyasını üretir ve denetler.")
    commands = parser.add_subparsers(dest="command", required=True)
    check_parser = commands.add_parser("denetle", help="vektör dosyasını baştan hesaplayıp karşılaştırır")
    check_parser.add_argument("files", nargs="+", metavar="VEKTOR")
    produce_parser = commands.add_parser("uret", help="vektör dosyasını üretir")
    produce_parser.add_argument("-o", dest="output", metavar="VEKTOR",
                                help="yazılacak dosya; varsa içeriği aynı olmalıdır")
    args = parser.parse_args(argv)

    try:
        doc = build()
    except VectorError as e:
        print("HATA: %s" % e, file=sys.stderr)
        return 1
    text = serialize(doc)
    summary = "%d vektör, ilki Ergo'nun resmî vektörü (isabet %s)" % (len(doc["vectors"]), ERGO_HIT)

    if args.command == "denetle":
        failed = False
        for path in args.files:
            try:
                check(read_text(path), text)
            except (VectorError, OSError) as e:
                print("HATA: %s: %s" % (path, e), file=sys.stderr)
                failed = True
                continue
            print("tamam: %s (%s)" % (path, summary))
        return 1 if failed else 0

    if args.output is None:
        sys.stdout.write(text)
        print(summary, file=sys.stderr)
        return 0
    try:
        write_once(args.output, text)
    except (VectorError, OSError) as e:
        print("HATA: %s" % e, file=sys.stderr)
        return 1
    print("tamam: %s (%s)" % (args.output, summary))
    return 0


if __name__ == "__main__":
    sys.exit(main())
