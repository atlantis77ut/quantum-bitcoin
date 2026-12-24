"""Hesap kimliğini ve adres metnini Go kodunu çağırmadan hesaplar; ortak vektör dosyasını üretir ve
denetler.

Kullanım (depo kökünden):
  python3 -I scripts/adres_vektor.py denetle address/testdata/vectors.json
  python3 -I scripts/adres_vektor.py uret [-o DOSYA]

Kurallar (kullanıcı kararı 2026-12-24; docs/MAINNET-ONCESI.md, adres biçimi) crypto/account.go,
address/address.go ve address/bech32m.go'dan ayrı yazılmıştır:
  field(x)       = x'in uzunluğu (4 bayt büyük-endian) ‖ x
  özet           = SHA256(field("QBTC-ADDR-v1") ‖ açık anahtar)
  hesap kimliği  = 0x01 ‖ özet (33 bayt); zincirde 66 küçük harf hex yazılır. 0x01 hesabın türüdür
                   (ML-DSA-65 açık anahtarının özeti); başka tür yoktur
  adres          = Bech32m(ağ öneki, hesap kimliğinin 33 baytı): BIP-350'nin sağlaması ve alfabesi,
                   veri 8 bitten 5 bite sıfır dolguyla çevrilir (53 karakter) ve 6 karakterlik
                   sağlama eklenir. Bitcoin'in segwit adres düzeni DEĞİLDİR: sürüm hanesi yoktur
  ağ önekleri    = mainnet "kuant", testnet "tkuant", regtest "rkuant"
Hesap kimliği uzlaşma verisidir (işlem gövdesi, imza, defter). Adres yalnızca metindir: cüzdan,
düğüm API'si ve -mine onu gösterir ve kabul eder; zincire yazılmaz. Çözücü tümü küçük ya da tümü
büyük harfli metni kabul eder (karışık harf reddedilir), yazarken hep küçük harf kullanılır; önek
beklenen ağınki, veri tam 33 bayt, tür 0x01 ve dolgu biti sıfır olmalıdır.

Bayt düzeyinde örnek (elle doğrulanabilir): özetin ön görüntüsü 0000000c ‖ 514254432d414444522d7631
("QBTC-ADDR-v1", 12 bayt) ‖ açık anahtardır.

Vektör dosyası bir JSON nesnesidir:
  generator      bu betiğin yolu
  account_id_tag, account_id_prefix   etiket ve field(etiket) baytları (hex)
  account_type   tür baytı (hex)
  hrp            ağ adı -> önek
  bech32m        BIP-350'nin kodlama vektörleri: valid ve invalid dizgeler (genel Bech32m; adres değil)
  accounts       açık anahtardan kimliğe ve adrese: name, public_key (hex) ya da public_key_rule,
                 public_key_sha256, account_id, addresses (ağ adı -> adres)
  decode_valid   çözücünün kabul ettiği metinler: network, text, account_id, canonical
  decode_invalid çözücünün reddettiği metinler: network, text, why
  invalid_ids    hesap kimliği sayılmayan dizgeler: text, why
  chain          metin -> kimlik -> gövde -> işlem kimliği -> imzalanan ileti zinciri (aşağıda)
"kural" (public_key_rule) alanındaki açık anahtar 61 bloktan oluşur: i = 0..60 için
SHA256(ad (UTF-8) ‖ i (4 bayt büyük-endian)); toplam 1952 bayt (ML-DSA-65 açık anahtar boyu). Bu
baytlar geçerli bir ML-DSA-65 anahtarı değildir: kimlik kuralı anahtarın içeriğine bakmaz.

chain bir örnek işlemdir (imzası sahte, hiçbir ağda geçerli değil): API'deki adres metinlerinden
hesap kimliklerine, oradan kanonik gövdeye (core/transaction.go'daki düzen), işlem kimliğine ve
imzalanan iletiye. Alanlar: network, sender_address, receiver_address, sender, receiver, amount,
fee, expiry_height, nonce, signature (hex), sig_domain, body (hex), body_sha256, witness_sha256,
txid, signing_sha256.
  gövde     = field(sender) ‖ field(receiver) ‖ field(u64 amount) ‖ field(u64 fee) ‖
              field(u64 expiry_height) ‖ field(u64 nonce) ‖ field(0x00) ‖ field(boş)
  tanık     = field(açık anahtar) ‖ field(imza)
  kimlik    = SHA256(field("QBTC-TXID-v3") ‖ SHA256(gövde) ‖ SHA256(tanık))
  imzalanan = field(sig_domain) ‖ gövde
sender ve receiver gövdeye hesap kimliğinin 66 karakterlik ASCII yazımıyla girer.

denetle  Dosya betiğin üreteceği baytlarla aynı olmalıdır (satır sonu CRLF olabilir).
uret     Vektör dosyasını üretir. -o verilmezse standart çıktıya yazar. Verilirse dosya yoksa
         yazılır, varsa içeriği aynı olmalıdır: var olan dosyanın üzerine yazılmaz.

Çıkış kodu: 0 tamam; 1 fark ya da geçersiz girdi; 2 kullanım hatası.

Yalnızca standart kitaplık kullanır (Python 3.8 ya da sonrası).
"""
import argparse
import hashlib
import json
import struct
import sys

GENERATOR = "scripts/adres_vektor.py"
ACCOUNT_ID_TAG = b"QBTC-ADDR-v1"
ACCOUNT_TYPE = 0x01
DIGEST_SIZE = 32
ACCOUNT_SIZE = 1 + DIGEST_SIZE
HRP = {"mainnet": "kuant", "testnet": "tkuant", "regtest": "rkuant"}
PUBLIC_KEY_SIZE = 1952
TXID_TAG = b"QBTC-TXID-v3"
MAX_FILE_SIZE = 1 << 20

# BIP-350.
ALPHABET = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
BECH32M_CONST = 0x2BC830A3
BECH32_CONST = 1
GENERATORS = (0x3B6A57B2, 0x26508E6D, 0x1EA119FA, 0x3D4233DD, 0x2A1462B3)
MAX_LENGTH = 90
CHECKSUM_LENGTH = 6


class VectorError(Exception):
    pass


def field(data):
    return struct.pack(">I", len(data)) + data


def u64(value):
    return struct.pack(">Q", value)


def sha256(data):
    return hashlib.sha256(data).digest()


# --- Bech32m (BIP-350) ---

def polymod(values):
    chk = 1
    for value in values:
        top = chk >> 25
        chk = ((chk & 0x1FFFFFF) << 5) ^ value
        for bit, generator in enumerate(GENERATORS):
            if (top >> bit) & 1:
                chk ^= generator
    return chk


def hrp_expand(hrp):
    return [ord(c) >> 5 for c in hrp] + [0] + [ord(c) & 31 for c in hrp]


def bech32m_encode(hrp, data, const=BECH32M_CONST):
    """data 5 bitlik değerlerin listesidir; sağlama eklenmiş dizgeyi döndürür."""
    mod = polymod(hrp_expand(hrp) + list(data) + [0] * CHECKSUM_LENGTH) ^ const
    checksum = [(mod >> (5 * (CHECKSUM_LENGTH - 1 - i))) & 31 for i in range(CHECKSUM_LENGTH)]
    return hrp + "1" + "".join(ALPHABET[v] for v in list(data) + checksum)


def bech32m_decode(text, const=BECH32M_CONST):
    """Genel Bech32m çözücü: (önek, 5 bitlik veri) döndürür; geçersizse VectorError."""
    if len(text) > MAX_LENGTH:
        raise VectorError("dizge %d karakterden uzun" % MAX_LENGTH)
    if any(ord(c) < 33 or ord(c) > 126 for c in text):
        raise VectorError("yazdırılabilir ASCII dışında karakter")
    if text != text.lower() and text != text.upper():
        raise VectorError("büyük ve küçük harf karışık")
    text = text.lower()
    pos = text.rfind("1")
    if pos < 1:
        raise VectorError("önek yok ya da ayırıcı yok")
    if pos + 1 + CHECKSUM_LENGTH > len(text):
        raise VectorError("sağlama için yer yok")
    hrp, rest = text[:pos], text[pos + 1:]
    values = []
    for c in rest:
        index = ALPHABET.find(c)
        if index < 0:
            raise VectorError("alfabede olmayan karakter %r" % c)
        values.append(index)
    if polymod(hrp_expand(hrp) + values) != const:
        raise VectorError("sağlama tutmuyor")
    return hrp, values[:-CHECKSUM_LENGTH]


def to_base32(data):
    """8 bitlik baytları 5 bitlik değerlere çevirir (sıfır dolguyla)."""
    acc = bits = 0
    out = []
    for byte in data:
        acc = (acc << 8) | byte
        bits += 8
        while bits >= 5:
            bits -= 5
            out.append((acc >> bits) & 31)
    if bits:
        out.append((acc << (5 - bits)) & 31)
    return out


def from_base32(values):
    """5 bitlik değerleri baytlara çevirir; dolgu 5 bitten kısa ve sıfır olmalıdır."""
    acc = bits = 0
    out = bytearray()
    for value in values:
        acc = (acc << 5) | value
        bits += 5
        if bits >= 8:
            bits -= 8
            out.append((acc >> bits) & 0xFF)
    if bits >= 5:
        raise VectorError("fazladan veri karakteri")
    if acc & ((1 << bits) - 1):
        raise VectorError("dolgu bitleri sıfır değil")
    return bytes(out)


# --- hesap kimliği ve adres ---

def account_bytes(public_key):
    return bytes([ACCOUNT_TYPE]) + sha256(field(ACCOUNT_ID_TAG) + public_key)


def account_id(public_key):
    return account_bytes(public_key).hex()


def is_account_id(text):
    if len(text) != 2 * ACCOUNT_SIZE or text[:2] != "%02x" % ACCOUNT_TYPE:
        return False
    return all(c in "0123456789abcdef" for c in text)


def encode_address(network, identifier):
    if network not in HRP:
        raise VectorError("bilinmeyen ağ %r" % network)
    if not is_account_id(identifier):
        raise VectorError("geçersiz hesap kimliği %r" % identifier)
    return bech32m_encode(HRP[network], to_base32(bytes.fromhex(identifier)))


def decode_address(network, text):
    """Adres metnini hesap kimliğine çözer; geçersizse VectorError."""
    if network not in HRP:
        raise VectorError("bilinmeyen ağ %r" % network)
    hrp, values = bech32m_decode(text)
    if hrp != HRP[network]:
        raise VectorError("önek %r, beklenen %r" % (hrp, HRP[network]))
    raw = from_base32(values)
    if len(raw) != ACCOUNT_SIZE:
        raise VectorError("veri %d bayt, beklenen %d" % (len(raw), ACCOUNT_SIZE))
    if raw[0] != ACCOUNT_TYPE:
        raise VectorError("bilinmeyen hesap türü %02x" % raw[0])
    identifier = raw.hex()
    if encode_address(network, identifier) != text.lower():
        raise VectorError("yeniden kodlanan adres girdiyle aynı değil")
    return identifier


def rule_key(name):
    """Kural anahtarı: 61 blok SHA256(ad ‖ i), 1952 bayt (geçerli bir ML-DSA-65 anahtarı değildir)."""
    blocks = PUBLIC_KEY_SIZE // DIGEST_SIZE
    key = b"".join(sha256(name.encode("utf-8") + struct.pack(">I", i)) for i in range(blocks))
    if len(key) != PUBLIC_KEY_SIZE:
        raise VectorError("kural anahtarı %d bayt" % len(key))
    return key


# --- BIP-350 kodlama vektörleri ---

BIP350_VALID = (
    "A1LQFN3A",
    "a1lqfn3a",
    "an83characterlonghumanreadablepartthatcontainsthetheexcludedcharactersbioandnumber11sg7hg6",
    "abcdef1l7aum6echk45nj3s0wdvt2fg8x9yrzpqzd3ryx",
    "11llllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllllludsr8",
    "split1checkupstagehandshakeupstreamerranterredcaperredlc445v",
    "?1v759aa",
)
BIP350_INVALID = (
    "\x201xj0phk",
    "\x7f1g6xzxy",
    "\x801vctc34",
    "an84characterslonghumanreadablepartthatcontainsthetheexcludedcharactersbioandnumber11d6pts4",
    "qyrz8wqd2c9m",
    "1qyrz8wqd2c9m",
    "y1b0jsk6g",
    "lt1igcx5c0",
    "in1muywd",
    "mm1crxm3i",
    "au1s5cgom",
    "M1VUXWEZ",
    "16plkw9",
    "1p2gdwpf",
)


def check_bip350():
    for text in BIP350_VALID:
        try:
            hrp, values = bech32m_decode(text)
        except VectorError as e:
            raise VectorError("BIP-350'nin geçerli vektörü reddedildi: %r (%s)" % (text, e))
        if bech32m_encode(hrp, values) != text.lower():
            raise VectorError("BIP-350 vektörü yeniden kodlanınca değişti: %r" % text)
    for text in BIP350_INVALID:
        try:
            bech32m_decode(text)
        except VectorError:
            continue
        raise VectorError("BIP-350'nin geçersiz vektörü kabul edildi: %r" % text)


# --- vektörler ---

def replace_char(text, index):
    """index konumundaki veri karakterini alfabedeki bir sonrakiyle değiştirir."""
    c = text[index]
    return text[:index] + ALPHABET[(ALPHABET.index(c) + 1) % 32] + text[index + 1:]


def account_cases():
    cases = []
    for name in ("adres vektörü A", "adres vektörü B", "adres vektörü C"):
        cases.append({"name": name, "public_key_rule": name, "key": rule_key(name)})
    for name, key in (("boş anahtar", b""), ("tek bayt", b"\x00"), ("32 sıfır", bytes(32))):
        cases.append({"name": name, "public_key": key.hex(), "key": key})
    out = []
    for case in cases:
        key = case.pop("key")
        identifier = account_id(key)
        case["public_key_sha256"] = sha256(key).hex()
        case["account_id"] = identifier
        case["addresses"] = {network: encode_address(network, identifier) for network in HRP}
        out.append(case)
    return out


def decode_cases(accounts):
    identifier = accounts[0]["account_id"]
    raw = bytes.fromhex(identifier)
    digest = raw[1:]
    main, test, reg = (accounts[0]["addresses"][n] for n in ("mainnet", "testnet", "regtest"))
    valid = []
    for network, text in (("mainnet", main), ("testnet", test), ("regtest", reg)):
        valid.append({"network": network, "text": text, "account_id": identifier, "canonical": text})
        valid.append({"network": network, "text": text.upper(), "account_id": identifier, "canonical": text})

    def with_hrp(hrp, payload, const=BECH32M_CONST):
        return bech32m_encode(hrp, to_base32(payload), const)

    padded = to_base32(raw)
    padded[-1] |= 1  # 33 bayt 264 bit: son 5 bitlik değerin son biti dolgudur
    old = "QBTC" + digest[:20].hex()
    data_start = len("kuant1")
    invalid = [
        ("mainnet", test, "testnet adresi mainnet'te"),
        ("mainnet", reg, "regtest adresi mainnet'te"),
        ("testnet", main, "mainnet adresi testnet'te"),
        ("testnet", reg, "regtest adresi testnet'te"),
        ("regtest", main, "mainnet adresi regtest'te"),
        ("regtest", test, "testnet adresi regtest'te"),
        ("mainnet", with_hrp("bc", raw), "başka bir zincirin öneki"),
        ("mainnet", with_hrp("kuan", raw), "önek bir harf eksik"),
        ("mainnet", with_hrp("kuantt", raw), "önek bir harf fazla"),
        ("mainnet", replace_char(main, data_start), "ilk veri karakteri değişmiş"),
        ("mainnet", replace_char(main, data_start + 26), "ortadaki bir karakter değişmiş"),
        ("mainnet", replace_char(main, len(main) - 1), "son sağlama karakteri değişmiş"),
        ("mainnet", main[:data_start + 10] + main[data_start + 11:data_start + 12] + main[data_start + 10] +
         main[data_start + 12:], "iki komşu karakter yer değiştirmiş"),
        ("mainnet", "t" + main, "mainnet adresinin başına t eklenmiş"),
        ("testnet", "t" + main, "mainnet adresinin başına t eklenip testnet'te denenmiş"),
        ("regtest", "r" + main, "mainnet adresinin başına r eklenip regtest'te denenmiş"),
        ("testnet", test[1:], "testnet adresinin ilk harfi silinmiş"),
        ("mainnet", test[1:], "testnet adresinin ilk harfi silinip mainnet'te denenmiş"),
        ("regtest", "r" + test[1:], "testnet adresinin ilk harfi r yapılıp regtest'te denenmiş"),
        ("mainnet", main[:-1], "son karakter eksik"),
        ("mainnet", main + "q", "sona bir karakter eklenmiş"),
        ("mainnet", main[:data_start] + "q" + main[data_start:], "veriye bir karakter eklenmiş"),
        ("mainnet", main[:20] + main[20:].upper(), "büyük ve küçük harf karışık"),
        ("mainnet", "KUANT" + main[5:], "önek büyük, veri küçük harf"),
        ("mainnet", with_hrp("kuant", raw, BECH32_CONST), "Bech32 sağlaması (Bech32m değil)"),
        ("mainnet", with_hrp("kuant", digest), "tür baytı yok (32 bayt)"),
        ("mainnet", with_hrp("kuant", raw + b"\x00"), "bir bayt fazla (34 bayt)"),
        ("mainnet", with_hrp("kuant", raw[:21]), "160 bitlik özet (21 bayt)"),
        ("mainnet", with_hrp("kuant", b"\x00" + digest), "tür baytı 00"),
        ("mainnet", with_hrp("kuant", b"\x02" + digest), "tür baytı 02"),
        ("mainnet", with_hrp("kuant", b""), "veri yok"),
        ("mainnet", bech32m_encode("kuant", padded), "dolgu biti sıfır değil"),
        ("mainnet", bech32m_encode("kuant", [1] + to_base32(digest)), "segwit düzeni (sürüm hanesi 1 + 32 bayt)"),
        ("mainnet", bech32m_encode("kuant", [0] + to_base32(digest)), "segwit düzeni (sürüm hanesi 0 + 32 bayt)"),
        ("mainnet", old, "eski biçim (QBTC + 40 hex)"),
        ("mainnet", identifier, "hesap kimliği (hex) adres değildir"),
        ("mainnet", digest.hex(), "64 hanelik özet"),
        ("mainnet", "", "boş dizge"),
        ("mainnet", "kuant1", "yalnızca önek"),
        ("mainnet", "kuant", "ayırıcı yok"),
        ("mainnet", main[len("kuant"):], "önek yok"),
        ("mainnet", " " + main, "başta boşluk"),
        ("mainnet", main + " ", "sonda boşluk"),
        ("mainnet", main + "\n", "sonda satır sonu"),
        ("mainnet", main[:data_start + 4] + "b" + main[data_start + 5:], "alfabede olmayan karakter (b)"),
        ("mainnet", main[:data_start + 4] + "ı" + main[data_start + 5:], "ASCII olmayan karakter"),
        ("mainnet", "SYSTEM_REWARD", "coinbase göndereni adres değildir"),
    ]
    out = []
    for network, text, why in invalid:
        try:
            decode_address(network, text)
        except VectorError:
            out.append({"network": network, "text": text, "why": why})
            continue
        raise VectorError("geçersiz olması gereken metin kabul edildi: %s" % why)
    for case in valid:
        if decode_address(case["network"], case["text"]) != case["account_id"]:
            raise VectorError("geçerli metin başka kimliğe çözüldü: %r" % case["text"])
    return valid, out


def invalid_id_cases(accounts):
    identifier = accounts[0]["account_id"]
    digest = identifier[2:]
    cases = [
        (identifier.upper(), "büyük harf"),
        (identifier[:-1], "bir hane eksik"),
        (identifier + "0", "bir hane fazla"),
        (digest, "tür baytı yok (64 hane: işlem ya da blok özeti gibi)"),
        ("00" + digest, "tür 00"),
        ("02" + digest, "tür 02"),
        ("0x" + digest, "0x öneki"),
        (identifier[:-1] + "g", "hex olmayan karakter"),
        ("QBTC" + digest[:40], "eski biçim (QBTC + 40 hex)"),
        ("QBTC" + digest[:62], "eski önek, 66 karakter"),
        (accounts[0]["addresses"]["mainnet"], "adres metni kimlik değildir"),
        ("SYSTEM_REWARD", "coinbase göndereni"),
        (" " + identifier[1:], "başta boşluk"),
        ("", "boş dizge"),
    ]
    out = []
    for text, why in cases:
        if is_account_id(text):
            raise VectorError("geçersiz olması gereken kimlik kabul edildi: %s" % why)
        out.append({"text": text, "why": why})
    return out


def tx_body(sender, receiver, amount, fee, expiry_height, nonce):
    return b"".join(field(part) for part in (
        sender.encode("ascii"), receiver.encode("ascii"), u64(amount), u64(fee), u64(expiry_height), u64(nonce),
        b"\x00", b""))


def chain_case():
    network = "regtest"
    sender_key, receiver_key = rule_key("zincir vektörü gönderen"), rule_key("zincir vektörü alıcı")
    sender, receiver = account_id(sender_key), account_id(receiver_key)
    sender_address, receiver_address = encode_address(network, sender), encode_address(network, receiver)
    if decode_address(network, sender_address) != sender or decode_address(network, receiver_address) != receiver:
        raise VectorError("zincir vektörünün adresleri kimliğe geri çözülmedi")
    amount, fee, expiry_height, nonce = 1234567890, 100000, 4321, 7
    signature = b"\xab" * 16
    sig_domain = "QBTC-SIG-v5|regtest|" + "ab" * 32
    body = tx_body(sender, receiver, amount, fee, expiry_height, nonce)
    body_hash = sha256(body)
    witness_hash = sha256(field(sender_key) + field(signature))
    return {
        "network": network,
        "sender_public_key_rule": "zincir vektörü gönderen",
        "receiver_public_key_rule": "zincir vektörü alıcı",
        "sender_address": sender_address,
        "receiver_address": receiver_address,
        "sender": sender,
        "receiver": receiver,
        "amount": amount,
        "fee": fee,
        "expiry_height": expiry_height,
        "nonce": nonce,
        "signature": signature.hex(),
        "sig_domain": sig_domain,
        "body": body.hex(),
        "body_sha256": body_hash.hex(),
        "witness_sha256": witness_hash.hex(),
        "txid": sha256(field(TXID_TAG) + body_hash + witness_hash).hex(),
        "signing_sha256": sha256(field(sig_domain.encode("utf-8")) + body).hex(),
    }


def build():
    check_bip350()
    accounts = account_cases()
    valid, invalid = decode_cases(accounts)
    return {
        "generator": GENERATOR,
        "account_id_tag": ACCOUNT_ID_TAG.decode("ascii"),
        "account_id_prefix": field(ACCOUNT_ID_TAG).hex(),
        "account_type": "%02x" % ACCOUNT_TYPE,
        "hrp": dict(HRP),
        "bech32m": {"valid": list(BIP350_VALID), "invalid": list(BIP350_INVALID)},
        "accounts": accounts,
        "decode_valid": valid,
        "decode_invalid": invalid,
        "invalid_ids": invalid_id_cases(accounts),
        "chain": chain_case(),
    }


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
        description="Hesap kimliğini ve adres metnini Go kodunu çağırmadan hesaplar; vektör dosyasını üretir ve denetler.")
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
    summary = "%d hesap, %d geçerli ve %d geçersiz metin, %d geçersiz kimlik" % (
        len(doc["accounts"]), len(doc["decode_valid"]), len(doc["decode_invalid"]), len(doc["invalid_ids"]))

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
