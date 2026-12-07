"""Zincirin PoW bağlamasını (M, msg, tablo tohumu, isabet) Go kodunu çağırmadan hesaplar; ortak vektör
dosyasını üretir ve denetler.

Kullanım (depo kökünden):
  python3 -I scripts/pow_vektor.py denetle core/testdata/autolykos/pow_vectors.json
  python3 -I scripts/pow_vektor.py uret [-o DOSYA]

Tanımlar docs/MAINNET-ONCESI.md madde 7'deki bağlama tasarımındandır ve core/pow.go'dan ayrı
yazılmıştır:
  field(x)  = x'in uzunluğu (4 bayt büyük-endian) ‖ x
  başlık    = nonce (8) ‖ sürüm (4) ‖ yükseklik (8) ‖ zaman (8) ‖ bits (4) ‖ önceki özet (32) ‖
              Merkle kökü (32): 96 bayt, tamsayılar büyük-endian
  kimlik    = SHA256(SHA256(başlık))
  msg       = SHA256(field("QBTC-POW-MSG-v1") ‖ başlık[8:96])
  M         = i = 0..255 için SHA256(field("QBTC-POW-M-v1") ‖ i (4 bayt büyük-endian)) özetlerinin
              birleşimi: 8192 bayt, bütün ağlarda aynı
  tohum (h) = (yükseklik // E)'nin 4 baytlık büyük-endian kodlaması; yükseklik < 0 ya da
              yükseklik // E > 2^32 - 1 reddedilir
  isabet    = Autolykos v2 (msg, nonce = başlık[0:8], h, N, M)
  kural     = isabet <= hedef (Ergo'da isabet < b)
E (tohumun değiştiği dönemin blok sayısı) ve N (tablo boyu) ağ parametresidir: mainnet 86400 sn'lik
dönem ve 2^26, testnet 3600 sn'lik dönem ve 2^26, regtest 4 blok ve 1024. Kimlik ile msg aynı 96
bayttan üretilir; msg nonce'u kapsamaz. Başlıktaki yükseklik alanı isabetin hesaplandığı yükseklikle
aynı olmalıdır.

Autolykos v2 fonksiyonunun kendisi yanındaki autolykos_vektor.py'dedir (Ergo'nun Scala kaynağının
çevirisi); bu betik onu yükler ve vektör üretmeden önce Ergo'nun resmî vektörünü yeniden hesaplar.

Bayt düzeyinde örnek (elle doğrulanabilir): M'nin ilk elemanı
SHA256(0000000d ‖ 514254432d504f572d4d2d7631 ‖ 00000000) özetidir; ilk dört bayt etiketin uzunluğu
(13), ortadaki "QBTC-POW-M-v1" metninin ASCII baytları, son dört bayt sayaçtır (i = 0). msg'nin ön
görüntüsü 0000000f ‖ 514254432d504f572d4d53472d7631 ("QBTC-POW-MSG-v1", 15 bayt) ‖ başlığın son 88
baytıdır.

Vektör dosyası bir JSON nesnesidir:
  generator        bu betiğin yolu
  msg_tag, m_tag   alan ayırıcı etiketler
  msg_prefix, m_prefix   field(etiket) baytları (hex): msg = SHA256(msg_prefix ‖ başlık[8:96]),
                   M'nin i. elemanı = SHA256(m_prefix ‖ i (4 bayt büyük-endian))
  m_first, m_last  M'nin ilk ve son elemanı (i = 0 ve i = 255)
  m_sha256, m_blake2b256   zincirin M'sinin (8192 bayt) özetleri
  networks         ağ adı -> epoch_blocks (E), table_size (N)
  vectors          örnek başlıklar: name, network, height, version, timestamp (tamsayı), bits,
                   prev_hash, merkle_root, nonce (hex), header (96 bayt), id, msg, seed, hit (hex).
                   Her ağ için 0, E - 1, E, E + 1 ve 2^32 · E - 1 yükseklikleri; E yüksekliğinde ayrıca
                   nonce 0 ve 2^64 - 1 (aynı başlık: msg aynı, kimlik ve isabet farklı)
  seeds            dönem sınırları: network, height, seed (hex; reddedilen yükseklikte null)
  target_boundary  kuralın sınırı: vector (adı), target (256 bit, hex), meets. Hedef = isabet kabul,
                   isabet - 1 ret, isabet + 1 kabul
Başlık alanları (önceki özet, Merkle kökü, zaman, nonce) etiketten SHA256 ile türetilmiştir, elle
seçilmemiştir; bits örnek değerdir ve ağ parametrelerini izlemez. Hiçbir vektör bir ağın geçerli
bloğu değildir: isabetler hedefi karşılamak üzere aranmamıştır.

denetle  Dosya betiğin üreteceği baytlarla aynı olmalıdır (satır sonu CRLF olabilir).
uret     Vektör dosyasını üretir. -o verilmezse standart çıktıya yazar. Verilirse dosya yoksa
         yazılır, varsa içeriği aynı olmalıdır: var olan dosyanın üzerine yazılmaz.

Çıkış kodu: 0 tamam; 1 fark ya da geçersiz girdi; 2 kullanım hatası.

Yalnızca standart kitaplık kullanır (Python 3.8 ya da sonrası).
"""

import argparse
import hashlib
import importlib.util
import pathlib
import sys

HERE = pathlib.Path(__file__).resolve().parent


def load_autolykos():
    """Autolykos v2 referansını bu dosyanın yanından yükler."""
    sys.dont_write_bytecode = True  # depoda scripts/__pycache__ kalmasın
    spec = importlib.util.spec_from_file_location("autolykos_vektor", str(HERE / "autolykos_vektor.py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


av = load_autolykos()
VectorError = av.VectorError

MSG_TAG = b"QBTC-POW-MSG-v1"
M_TAG = b"QBTC-POW-M-v1"

HEADER_SIZE = 96
NONCE_SIZE = 8  # başlık[0:8]; msg geri kalan 88 baytı kapsar
HEIGHT_FIELD = slice(12, 20)
M_SIZE = 8192
MAX_EPOCH = 2 ** 32 - 1  # tohum 4 bayttır
INT64_MIN, INT64_MAX = -2 ** 63, 2 ** 63 - 1  # Go'da yükseklik int64'tür

GENERATOR = "scripts/pow_vektor.py"

# Ağ parametreleri: (ad, E, N). Dönem süreleri saniyedir ve blok aralığına bölünür; core/params.go'daki
# değerlerden ayrı yazılmıştır, Go testi ikisini dosya üzerinden karşılaştırır.
TARGET_SPACING = 60
MAINNET_EPOCH_SECONDS = 86400
TESTNET_EPOCH_SECONDS = 3600
NETWORKS = (
    ("mainnet", MAINNET_EPOCH_SECONDS // TARGET_SPACING, 2 ** 26),
    ("testnet", TESTNET_EPOCH_SECONDS // TARGET_SPACING, 2 ** 26),
    ("regtest", 4, 1024),
)

# Örnek başlık alanları. Bits yalnızca başlığın bir alanıdır: isabet hesabına msg üzerinden girer,
# hedef olarak yorumlanmaz ve ağ parametrelerini izlemez.
SAMPLE_BITS = {"mainnet": 0x1D00FFFF, "testnet": 0x1F00FFFF, "regtest": 0x200FFFFF}
SAMPLE_TIME = 1794096000  # 2026-11-08T00:00:00Z
SAMPLE_VERSION = 1


def field(data):
    """Uzunluk önekli alan: 4 baytlık büyük-endian uzunluk ‖ içerik."""
    if type(data) is not bytes:
        raise VectorError("alan bayt dizisi olmalı")
    return len(data).to_bytes(4, "big") + data


def chain_m():
    """Zincirin M sabiti: 256 SHA256 özetinin birleşimi (8192 bayt)."""
    prefix = field(M_TAG)
    return b"".join(hashlib.sha256(prefix + i.to_bytes(4, "big")).digest() for i in range(M_SIZE // 32))


CHAIN_M = chain_m()


def header_bytes(nonce, version, height, timestamp, bits, prev_hash, merkle_root):
    """96 baytlık başlık. Yükseklik ve zaman Go'da int64'tür; burada yalnızca negatif olmayanlar
    kodlanır."""
    for label, value, limit in (("nonce", nonce, 2 ** 64), ("sürüm", version, 2 ** 32),
                                ("yükseklik", height, 2 ** 63), ("zaman", timestamp, 2 ** 63),
                                ("bits", bits, 2 ** 32)):
        if type(value) is not int or not 0 <= value < limit:
            raise VectorError("%s 0 ile %d arasında bir tamsayı olmalı: %r" % (label, limit - 1, value))
    for label, value in (("önceki özet", prev_hash), ("Merkle kökü", merkle_root)):
        if type(value) is not bytes or len(value) != 32:
            raise VectorError("%s 32 bayt olmalı" % label)
    return (nonce.to_bytes(8, "big") + version.to_bytes(4, "big") + height.to_bytes(8, "big")
            + timestamp.to_bytes(8, "big") + bits.to_bytes(4, "big") + prev_hash + merkle_root)


def check_header(header):
    if type(header) is not bytes or len(header) != HEADER_SIZE:
        raise VectorError("başlık %d bayt olmalı" % HEADER_SIZE)
    return header


def block_id(header):
    """Blok kimliği: SHA256(SHA256(başlık))."""
    return hashlib.sha256(hashlib.sha256(check_header(header)).digest()).digest()


def pow_message(header):
    """PoW girdisi (msg): başlığın nonce dışındaki 88 baytının etiketli özeti."""
    return hashlib.sha256(field(MSG_TAG) + check_header(header)[NONCE_SIZE:]).digest()


def seed(height, epoch_blocks):
    """Tablo tohumu (Autolykos h): dönem numarasının 4 baytlık büyük-endian kodlaması."""
    if type(epoch_blocks) is not int or epoch_blocks < 1:
        raise VectorError("dönem en az 1 blok olmalı: %r" % (epoch_blocks,))
    if type(height) is not int:
        raise VectorError("yükseklik tamsayı olmalı: %r" % (height,))
    if height < 0:
        raise VectorError("yükseklik negatif: %d" % height)
    epoch = height // epoch_blocks
    if epoch > MAX_EPOCH:
        raise VectorError("yükseklik %d: dönem %d 4 bayta sığmıyor" % (height, epoch))
    return epoch.to_bytes(4, "big")


def pow_hit(header, height, epoch_blocks, table_size):
    """Başlığın height yüksekliğindeki isabeti. Başlıktaki yükseklik alanı height ile aynı olmalıdır."""
    check_header(header)
    h = seed(height, epoch_blocks)
    declared = int.from_bytes(header[HEIGHT_FIELD], "big")
    if declared != height:
        raise VectorError("başlıktaki yükseklik %d, isabetin hesaplanacağı yükseklik %d" % (declared, height))
    return av.hit(pow_message(header), header[:NONCE_SIZE], h, table_size, CHAIN_M)


def sample_fields(network, height, nonce=None):
    """Etiketten türetilmiş örnek başlık alanları. nonce verilirse yalnızca nonce değişir."""
    tag = hashlib.sha256(("pow-vectors/%s/%d" % (network, height)).encode("ascii")).digest()
    if nonce is None:
        nonce = int.from_bytes(hashlib.sha256(tag + b"nonce").digest()[:8], "big")
    return {"nonce": nonce, "version": SAMPLE_VERSION, "height": height,
            "timestamp": SAMPLE_TIME + int.from_bytes(hashlib.sha256(tag + b"time").digest()[:4], "big"),
            "bits": SAMPLE_BITS[network],
            "prev_hash": hashlib.sha256(tag + b"prev").digest(),
            "merkle_root": hashlib.sha256(tag + b"merkle").digest()}


def boundary_heights(epoch_blocks):
    """Dönem sınırları: ilk dönemin başı ve sonu, ikinci dönemin ilk iki bloğu, son geçerli yükseklik."""
    return (0, epoch_blocks - 1, epoch_blocks, epoch_blocks + 1, (MAX_EPOCH + 1) * epoch_blocks - 1)


def cases():
    """Vektörlerin girdileri, dosyadaki sırayla: (ad, ağ, başlık alanları)."""
    out = []
    for network, epoch_blocks, _ in NETWORKS:
        for height in boundary_heights(epoch_blocks):
            out.append(("%s-h%d" % (network, height), network, sample_fields(network, height)))
        for label, nonce in (("zero", 0), ("max", 2 ** 64 - 1)):
            out.append(("%s-h%d-nonce-%s" % (network, epoch_blocks, label), network,
                        sample_fields(network, epoch_blocks, nonce)))
    return out


def seed_heights(epoch_blocks):
    """seeds listesindeki yükseklikler: kabul edilenler, sonra reddedilenler."""
    first_rejected = (MAX_EPOCH + 1) * epoch_blocks
    return (boundary_heights(epoch_blocks) + (2 * epoch_blocks - 1, 2 * epoch_blocks)
            + (first_rejected, INT64_MAX, -1, INT64_MIN))


def build():
    """Vektör dosyasının içeriğini hesaplar. Ergo'nun resmî vektörü tutmuyorsa durur."""
    official = av.hit(bytes.fromhex(av.ERGO_MSG), bytes.fromhex(av.ERGO_NONCE),
                      av.ERGO_HEIGHT.to_bytes(4, "big"), av.ERGO_N, av.ergo_m())
    if official.hex() != av.ERGO_HIT:
        raise VectorError("Ergo'nun resmî vektörü tutmuyor: hesaplanan %s, beklenen %s"
                          % (official.hex(), av.ERGO_HIT))
    if MAINNET_EPOCH_SECONDS % TARGET_SPACING or TESTNET_EPOCH_SECONDS % TARGET_SPACING:
        raise VectorError("dönem süresi blok aralığına (%d sn) tam bölünmüyor" % TARGET_SPACING)
    if len(CHAIN_M) != M_SIZE or CHAIN_M == av.ergo_m():
        raise VectorError("zincirin M'si %d bayt olmalı ve Ergo'nunkinden farklı olmalı" % M_SIZE)

    params = {name: (epoch_blocks, table_size) for name, epoch_blocks, table_size in NETWORKS}
    vectors = []
    for name, network, fields in cases():
        epoch_blocks, table_size = params[network]
        header = header_bytes(**fields)
        vectors.append({
            "name": name, "network": network, "height": fields["height"], "version": fields["version"],
            "timestamp": fields["timestamp"], "bits": "%08x" % fields["bits"],
            "prev_hash": fields["prev_hash"].hex(), "merkle_root": fields["merkle_root"].hex(),
            "nonce": "%016x" % fields["nonce"], "header": header.hex(), "id": block_id(header).hex(),
            "msg": pow_message(header).hex(), "seed": seed(fields["height"], epoch_blocks).hex(),
            "hit": pow_hit(header, fields["height"], epoch_blocks, table_size).hex()})
    names = [vector["name"] for vector in vectors]
    if len(set(names)) != len(names):
        raise VectorError("vektör adları benzersiz değil")

    seeds = []
    for network, epoch_blocks, _ in NETWORKS:
        for height in seed_heights(epoch_blocks):
            try:
                value = seed(height, epoch_blocks).hex()
            except VectorError:
                value = None
            seeds.append({"network": network, "height": height, "seed": value})

    hits = {vector["name"]: int(vector["hit"], 16) for vector in vectors}
    boundary = []
    for network, epoch_blocks, _ in NETWORKS:
        name = "%s-h%d" % (network, epoch_blocks)
        hit = hits[name]
        if not 0 < hit < 2 ** 256 - 1:
            raise VectorError("%s: isabetin bir eksiği ve bir fazlası 256 bite sığmıyor" % name)
        for target in (hit, hit - 1, hit + 1):
            boundary.append({"vector": name, "target": "%064x" % target, "meets": hit <= target})

    return {"generator": GENERATOR, "msg_tag": MSG_TAG.decode("ascii"), "m_tag": M_TAG.decode("ascii"),
            "msg_prefix": field(MSG_TAG).hex(), "m_prefix": field(M_TAG).hex(),
            "m_first": CHAIN_M[:32].hex(), "m_last": CHAIN_M[-32:].hex(),
            "m_sha256": hashlib.sha256(CHAIN_M).hexdigest(), "m_blake2b256": av.blake2b256(CHAIN_M).hex(),
            "networks": {name: {"epoch_blocks": epoch_blocks, "table_size": table_size}
                         for name, epoch_blocks, table_size in NETWORKS},
            "vectors": vectors, "seeds": seeds, "target_boundary": boundary}


def main(argv=None):
    for stream in (sys.stdout, sys.stderr):
        # newline: standart çıktıya yazılan dosya her platformda aynı baytlar olsun.
        stream.reconfigure(encoding="utf-8", errors="replace", newline="\n")
    parser = argparse.ArgumentParser(
        description="Zincirin PoW bağlamasını Go kodunu çağırmadan hesaplar; vektör dosyasını üretir ve denetler.")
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
    text = av.serialize(doc)
    summary = "%d vektör, %d tohum sınırı; zincirin M'si SHA256 %s" % (
        len(doc["vectors"]), len(doc["seeds"]), doc["m_sha256"])

    if args.command == "denetle":
        failed = False
        for path in args.files:
            try:
                av.check(av.read_text(path), text)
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
        av.write_once(args.output, text)
    except (VectorError, OSError) as e:
        print("HATA: %s" % e, file=sys.stderr)
        return 1
    print("tamam: %s (%s)" % (args.output, summary))
    return 0


if __name__ == "__main__":
    sys.exit(main())
