"""Ödeme bağlantısını (kuantbtc:...) Go kodunu çağırmadan ayrıştırır ve üretir; ortak vektör dosyasını
üretir ve denetler.

Kullanım (depo kökünden):
  python3 -I scripts/odeme_baglantisi_vektor.py denetle payuri/testdata/vectors.json
  python3 -I scripts/odeme_baglantisi_vektor.py uret [-o DOSYA]
  python3 -I scripts/odeme_baglantisi_vektor.py coz AĞ BAĞLANTI
  python3 -I scripts/odeme_baglantisi_vektor.py coz AĞ - < DOSYA

Kurallar (kullanıcı kararı 2026-12-25; docs/CUZDAN.md, ödeme bağlantısı) payuri/payuri.go'dan ayrı
yazılmıştır. Biçim deneyseldir ve mainnet kilidi kalkana kadar değişebilir; mainnet'te kabul edilmesi
ve üretilmesi ayrı bir karardır (payuri.CheckNetwork). Bu betik üç ağın yazımını da hesaplar.

  bağlantı  = şema ":" adres [ "?" parametre *( "&" parametre ) ]
  şema      = "kuantbtc"                 harf büyüklüğüne bakılmaz; bütün ağlarda aynıdır
  adres     = ağın adresi                scripts/adres_vektor.py; tümü küçük ya da tümü büyük harf
  parametre = "amount" "=" tutar         en çok bir kez
            | "opt-" ad "=" değer        yok sayılır; aynı ad en çok bir kez
  tutar     = RAKAM+ [ "." RAKAM{1,8} ]  KUANTBTC; baştaki fazladan sıfır yok;
                                         0 < tutar <= 92233720368.54775807 (int64 taban birim)
  ad        = [a-z0-9] [a-z0-9-]{0,31}
  değer     = ( [A-Za-z0-9._~-] | "%" HEX HEX )*

Ayrıştırma sırası (ilk hata döner):
  1. metin boş değildir ve en çok 2048 bayttır
  2. her bayt yazdırılabilir ASCII'dir (0x21-0x7E): boşluk, denetim karakteri, ASCII dışı karakter yok
  3. ilk ":" öncesi şemadır
  4. ":" sonrasında ilk "?" öncesi adres metnidir: boş olamaz, yalnızca ASCII harf ve rakam taşır
  5. adres metni ağın adresi olarak çözülür
  6. "?" varsa sonrası "&" ile parçalara bölünür; her parça ilk "=" ile ada ve değere bölünür ve ad
     ASCII küçük harfe çevrilir. Boş parça (boş sorgu, baştaki ya da sondaki "&", "&&"), "=" taşımayan
     parça, tanınmayan ad ve yinelenen ad geçersizdir; parçalar soldan sağa denetlenir
5. adımın reddi "adres" sınıfıdır (yazımı bozuk ya da başka ağa ait adres); öteki her ret "yazım"
sınıfıdır. Cüzdan ilkinde 1, ikincisinde 2 çıkış koduyla biter.

Parametre adlarının harf büyüklüğüne bakılmaz; tutar ve değer olduğu gibi denetlenir. Yüzde kaçışı
yalnızca opt- değerlerinde geçer ve çözülmez: şema, adres, "amount" adı ve tutar kaçışla yazılamaz.
Tanınmayan her parametre (memo, label, message, id, req-...) bağlantıyı geçersiz kılar: işlemler not ya
da ödeme etiketi taşımaz (karar 2026-12-24), cüzdan böyle bir bağlantıyı parametreyi atarak ödemez.
"opt-" ile başlayan parametreler ileride eklenecek isteğe bağlı alanlara ayrılmıştır; bugün hiçbiri
tanımlı değildir, hepsi yok sayılır.

Üretim: şema ve adres küçük harf; tutar en kısa yazımıyla (ondalık kısmın sonundaki sıfırlar, ondalık
kısım kalmadıysa nokta da atılır). QR yazımı: şema küçük, adres büyük harf, sorgu küçük harf. Şema
küçük kalır, çünkü Android'in amaç süzgeci şemayı harf büyüklüğüne bakarak eşler ve tarayıcılar
yalnızca şemayı küçültür; adres büyük yazılır, çünkü QR'ın alfasayısal kipi yalnızca büyük harf taşır.

Vektör dosyası bir JSON nesnesidir:
  generator       bu betiğin yolu
  scheme, max_length, amount_parameter, optional_prefix, optional_name_max, amount_decimals, max_amount
                  biçimin sabitleri (max_amount taban birim, ondalık dizge)
  hrp             ağ adı -> adres öneki
  accounts        vektörlerin hesapları: name, account_id, addresses (ağ adı -> adres). Hesaplar
                  scripts/adres_vektor.py'nin kural anahtarından türer
  format          üretim: name, network, address, amount, link, qr
  parse_valid     kabul edilen metinler: name, network, text, address, account_id, amount, ignored
  parse_invalid   reddedilen metinler: name, network, text, class ("adres" ya da "yazım"), why
  amounts         tutar yazımı: valid (text, value) ve invalid (text, why, zero). zero doğruysa yazım
                  geçerlidir ama değeri sıfırdır: bağlantıda reddedilir, cüzdanın -amount yazımı
                  (core.ParseAmount) onu sıfır olarak okur
Tutarlar taban birimdir ve ondalık dizge olarak yazılır (int64'ün üst sınırı JSON sayılarının güvenle
taşıdığı 2^53'ü aşar); "0" bağlantının tutar taşımadığını gösterir.

denetle  Dosya betiğin üreteceği baytlarla aynı olmalıdır (satır sonu CRLF olabilir).
uret     Vektör dosyasını üretir. -o verilmezse standart çıktıya yazar. Verilirse dosya yoksa
         yazılır, varsa içeriği aynı olmalıdır: var olan dosyanın üzerine yazılmaz.
coz      Bağlantıyı AĞ'ın bağlantısı olarak ayrıştırır ve "adres tutar yok-sayılan" yazar (tutar taban
         birim; 0: bağlantı tutar taşımıyor). BAĞLANTI yerine - verilirse bağlantı standart girdiden
         okunur: tek satır, çevresindeki boşluk atılır, ardından boşluktan başka bir şey gelemez.
         Başkasından gelen metin komut satırına yazılmaz (kabuk onu yorumlar; içindeki tek tırnak
         tırnağı kapatır): bir dosyaya kaydedilir ve buradan okunur.

Çıkış kodu: 0 tamam; 1 fark ya da geçersiz girdi; 2 kullanım hatası.

Yalnızca standart kitaplık kullanır (Python 3.8 ya da sonrası).
"""
import argparse
import importlib.util
import pathlib
import sys

HERE = pathlib.Path(__file__).resolve().parent

sys.dont_write_bytecode = True  # betiği yüklemek depoda scripts/__pycache__ bırakmasın
_spec = importlib.util.spec_from_file_location("adres_vektor", str(HERE / "adres_vektor.py"))
av = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(av)

GENERATOR = "scripts/odeme_baglantisi_vektor.py"
SCHEME = "kuantbtc"
MAX_LENGTH = 2048
AMOUNT_PARAMETER = "amount"
OPTIONAL_PREFIX = "opt-"
OPTIONAL_NAME_MAX = 32
AMOUNT_DECIMALS = 8
COIN = 10 ** AMOUNT_DECIMALS
MAX_AMOUNT = 2 ** 63 - 1

DIGITS = "0123456789"
LOWER = "abcdefghijklmnopqrstuvwxyz"
UPPER = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
ALNUM = DIGITS + LOWER + UPPER
HEX = DIGITS + "abcdefABCDEF"
NAME_FIRST = LOWER + DIGITS
NAME_REST = NAME_FIRST + "-"
VALUE_PLAIN = ALNUM + "-._~"

ADDRESS_CLASS = "adres"
SYNTAX_CLASS = "yazım"


class LinkError(Exception):
    """Reddedilen bağlantı; kind ret sınıfıdır ("adres" ya da "yazım")."""

    def __init__(self, message, kind=SYNTAX_CLASS):
        super().__init__(message)
        self.kind = kind


def lower_ascii(text):
    """Yalnızca A-Z harflerini küçültür. str.lower() kullanılmaz: U+212A (Kelvin işareti) "k" olurdu."""
    return "".join(LOWER[UPPER.index(c)] if c in UPPER else c for c in text)


def upper_ascii(text):
    return "".join(UPPER[LOWER.index(c)] if c in LOWER else c for c in text)


def is_digits(text):
    """Boş olmayan ve yalnızca 0-9 taşıyan dizge. str.isdigit() kullanılmaz: ASCII dışı rakamları da sayar."""
    return text != "" and all(c in DIGITS for c in text)


def parse_amount(text):
    """Tutar yazımını taban birime çevirir (sıfır dahil); yazım geçersizse ya da değer sığmıyorsa LinkError.

    int() yalnızca rakamları denetlenmiş dizgeyle çağrılır: "1_0", "+1" ve " 1" yazımlarını int() kendisi
    kabul ederdi.
    """
    whole, dot, frac = text.partition(".")
    if not is_digits(whole) or (len(whole) > 1 and whole[0] == "0"):
        raise LinkError("tutarın tamsayı kısmı geçersiz")
    if dot and (not is_digits(frac) or len(frac) > AMOUNT_DECIMALS):
        raise LinkError("tutarın ondalık kısmı geçersiz")
    if len(whole) > len(str(MAX_AMOUNT // COIN)):
        raise LinkError("tutar çok büyük")
    value = int(whole) * COIN + int(frac.ljust(AMOUNT_DECIMALS, "0"))
    if value > MAX_AMOUNT:
        raise LinkError("tutar çok büyük")
    return value


def short_amount(value):
    """Taban birimdeki tutarın en kısa yazımı: 1250000000 -> "12.5", 1000000000 -> "10"."""
    if not 0 < value <= MAX_AMOUNT:
        raise LinkError("tutar aralık dışında")
    whole, frac = divmod(value, COIN)
    digits = ("%0*d" % (AMOUNT_DECIMALS, frac)).rstrip("0")
    return "%d.%s" % (whole, digits) if digits else "%d" % whole


def is_optional_name(name):
    """Küçük harfe çevrilmiş ad "opt-" ile başlıyor ve ardından kurala uyan 1-32 karakter geliyor mu."""
    if not name.startswith(OPTIONAL_PREFIX):
        return False
    rest = name[len(OPTIONAL_PREFIX):]
    if not 1 <= len(rest) <= OPTIONAL_NAME_MAX:
        return False
    return rest[0] in NAME_FIRST and all(c in NAME_REST for c in rest)


def is_optional_value(value):
    i = 0
    while i < len(value):
        if value[i] in VALUE_PLAIN:
            i += 1
        elif value[i] == "%" and i + 2 < len(value) and value[i + 1] in HEX and value[i + 2] in HEX:
            i += 3
        else:
            return False
    return True


def parse_link(network, text):
    """Bağlantıyı ayrıştırır: adres (kanonik), hesap kimliği, tutar (0: yok), yok sayılan parametre sayısı."""
    if network not in av.HRP:
        raise ValueError("bilinmeyen ağ %r" % network)
    if text == "":
        raise LinkError("metin boş")
    if len(text.encode("utf-8", "surrogatepass")) > MAX_LENGTH:
        raise LinkError("metin %d bayttan uzun" % MAX_LENGTH)
    if any(not 0x21 <= ord(c) <= 0x7E for c in text):
        raise LinkError("yazdırılabilir ASCII dışında karakter ya da boşluk")
    scheme, colon, rest = text.partition(":")
    if not colon or lower_ascii(scheme) != SCHEME:
        raise LinkError("şema %s değil" % SCHEME)
    address_text, question, query = rest.partition("?")
    if address_text == "" or any(c not in ALNUM for c in address_text):
        raise LinkError("şemadan sonra adres gelmiyor")
    try:
        account_id = av.decode_address(network, address_text)
    except av.VectorError as e:
        raise LinkError("adres çözülemedi: %s" % e, ADDRESS_CLASS)
    amount, ignored, seen = 0, 0, set()
    if question:
        for part in query.split("&"):
            if part == "":
                raise LinkError("boş parametre")
            name, equals, value = part.partition("=")
            if not equals:
                raise LinkError("parametre ad=değer biçiminde değil")
            name = lower_ascii(name)
            if name == AMOUNT_PARAMETER:
                if name in seen:
                    raise LinkError("yinelenen amount")
                amount = parse_amount(value)
                if amount == 0:
                    raise LinkError("tutar sıfır")
            elif is_optional_name(name):
                if name in seen:
                    raise LinkError("yinelenen opt- parametresi")
                if not is_optional_value(value):
                    raise LinkError("opt- değeri geçersiz")
                ignored += 1
            else:
                raise LinkError("tanınmayan parametre")
            seen.add(name)
    return {
        "address": av.encode_address(network, account_id),
        "account_id": account_id,
        "amount": amount,
        "ignored": ignored,
    }


def format_link(network, address, amount, qr=False):
    """Kanonik bağlantıyı (qr doğruysa QR yazımını) üretir; amount 0 ise tutar yazılmaz."""
    account_id = av.decode_address(network, address)
    text = av.encode_address(network, account_id)
    if qr:
        text = upper_ascii(text)
    link = SCHEME + ":" + text
    if amount != 0:
        link += "?" + AMOUNT_PARAMETER + "=" + short_amount(amount)
    back = parse_link(network, link)
    if back["account_id"] != account_id or back["amount"] != amount or back["ignored"] != 0:
        raise av.VectorError("üretilen bağlantı ayrıştırılınca değişti: %r" % link)
    return link


# --- vektörler ---

ACCOUNT_NAMES = ("ödeme bağlantısı vektörü A", "ödeme bağlantısı vektörü B")
NETWORKS = ("mainnet", "testnet", "regtest")
FORMAT_AMOUNTS = (
    0, 1, 10, 1000, 10 ** 7, COIN, 10 * COIN, 100 * COIN, 1250000000, 123456700000089,
    21 * 10 ** 6 * COIN, MAX_AMOUNT,
)
# BIP-173'ün örnek adresi: başka bir zincirin geçerli Bech32 metni.
FOREIGN_BECH32 = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"

VALID_AMOUNTS = (
    ("0.00000001", 1),
    ("0.0000001", 10),
    ("0.1", 10 ** 7),
    ("0.5", 5 * 10 ** 7),
    ("0.50", 5 * 10 ** 7),
    ("1", COIN),
    ("1.0", COIN),
    ("1.00000000", COIN),
    ("7", 7 * COIN),
    ("10", 10 * COIN),
    ("100", 100 * COIN),
    ("12.5", 1250000000),
    ("12.50000000", 1250000000),
    ("1234567.00000089", 123456700000089),
    ("21000000", 21 * 10 ** 6 * COIN),
    ("92233720368", 92233720368 * COIN),
    ("92233720368.54775807", MAX_AMOUNT),
)
# (yazım, neden, sıfır mı). Bağlantıya gömülebilmeleri için "&", "=", "?" ve "#" taşımazlar.
INVALID_AMOUNTS = (
    ("0", "sıfır", True),
    ("0.0", "sıfır", True),
    ("0.00000000", "sıfır", True),
    ("", "boş", False),
    (".", "yalnızca nokta", False),
    (".5", "tamsayı kısmı yok", False),
    ("5.", "ondalık kısmı boş", False),
    ("01", "baştaki fazladan sıfır", False),
    ("00.5", "baştaki fazladan sıfır", False),
    ("00", "baştaki fazladan sıfır", False),
    ("-1", "eksi işareti", False),
    ("+1", "artı işareti (Python int() kabul ederdi)", False),
    ("1e3", "üs", False),
    ("1E3", "üs", False),
    ("0x10", "onaltılık", False),
    ("1,5", "virgül", False),
    ("1.5.0", "iki nokta", False),
    ("1..5", "iki nokta", False),
    ("1.123456789", "dokuz ondalık basamak", False),
    ("1_0", "alt çizgi (Python int() kabul ederdi)", False),
    ("1%2E5", "yüzde kaçışlı nokta", False),
    ("%2B1", "yüzde kaçışlı artı", False),
    ("%31", "yüzde kaçışlı rakam", False),
    ("1 ", "sonda boşluk", False),
    (" 1", "başta boşluk", False),
    ("1\t", "sekme", False),
    ("\u0661\u0662", "Arap-Hint rakamları", False),
    ("\uff11", "tam genişlikli rakam", False),
    ("1\u00a0", "bölünemez boşluk", False),
    ("NaN", "sayı değil", False),
    ("inf", "sayı değil", False),
    ("92233720368.54775808", "int64'ün üst sınırının bir fazlası", False),
    ("92233720369", "tamsayı kısmı sığmıyor", False),
    ("184467440737.09551616", "2^64 taban birim (sarmalanırsa sıfır olurdu)", False),
    ("184467440737.09551617", "2^64 + 1 taban birim (sarmalanırsa 1 olurdu)", False),
    ("1" + "0" * 29, "otuz haneli", False),
)


def replace_last(text):
    """Adresin son karakterini alfabedeki bir sonrakiyle değiştirir: sağlama tutmaz."""
    return av.replace_char(text, len(text) - 1)


def padded(link, length):
    """link'i, yok sayılan bir opt- parametresinin değerini uzatarak tam length bayta getirir."""
    link += ("&" if "?" in link else "?") + OPTIONAL_PREFIX + "dolgu="
    if len(link) > length:
        raise av.VectorError("dolgu için yer yok")
    return link + "x" * (length - len(link))


def account_cases():
    out = []
    for name in ACCOUNT_NAMES:
        identifier = av.account_id(av.rule_key(name))
        out.append({
            "name": name,
            "account_id": identifier,
            "addresses": {network: av.encode_address(network, identifier) for network in NETWORKS},
        })
    return out


def format_cases(accounts):
    out = []
    for network in NETWORKS:
        address = accounts[0]["addresses"][network]
        for amount in FORMAT_AMOUNTS:
            name = "%s, tutarsız" % network if amount == 0 else "%s, %s KUANTBTC" % (network, short_amount(amount))
            out.append({
                "name": name,
                "network": network,
                "address": address,
                "amount": str(amount),
                "link": format_link(network, address, amount),
                "qr": format_link(network, address, amount, qr=True),
            })
    return out


def valid_cases(accounts):
    first, second = accounts[0], accounts[1]
    t, r, m = (first["addresses"][n] for n in ("testnet", "regtest", "mainnet"))
    big = upper_ascii(t)
    head = SCHEME + ":" + t
    rows = [
        ("kanonik, tutarsız", "testnet", head, t, 0, 0),
        ("kanonik, tutarlı", "testnet", head + "?amount=12.5", t, 1250000000, 0),
        ("regtest, kanonik", "regtest", SCHEME + ":" + r + "?amount=12.5", r, 1250000000, 0),
        ("mainnet, kanonik", "mainnet", SCHEME + ":" + m + "?amount=12.5", m, 1250000000, 0),
        ("ikinci hesap", "testnet", SCHEME + ":" + second["addresses"]["testnet"] + "?amount=1",
         second["addresses"]["testnet"], COIN, 0),
        ("QR yazımı: adres büyük harf", "testnet", SCHEME + ":" + big + "?amount=12.5", t, 1250000000, 0),
        ("QR yazımı, tutarsız", "testnet", SCHEME + ":" + big, t, 0, 0),
        ("tümü büyük harf", "testnet", "KUANTBTC:" + big + "?AMOUNT=12.5", t, 1250000000, 0),
        ("şema büyük, adres küçük harf", "testnet", "KUANTBTC:" + t, t, 0, 0),
        ("şema karışık harf", "testnet", "KuantBtc:" + t, t, 0, 0),
        ("parametre adı karışık harf", "testnet", head + "?AmOuNt=1", t, COIN, 0),
        ("uzun tutar yazımı", "testnet", head + "?amount=12.50000000", t, 1250000000, 0),
        ("tamsayı tutar", "testnet", head + "?amount=7", t, 7 * COIN, 0),
        ("en küçük tutar", "testnet", head + "?amount=0.00000001", t, 1, 0),
        ("en büyük tutar", "testnet", head + "?amount=92233720368.54775807", t, MAX_AMOUNT, 0),
        ("opt- parametresi tutardan önce", "testnet", head + "?opt-etiket=kahve&amount=3", t, 3 * COIN, 1),
        ("opt- parametresi tutardan sonra", "testnet", head + "?amount=3&opt-etiket=kahve", t, 3 * COIN, 1),
        ("yalnızca opt- parametresi", "testnet", head + "?opt-a=1", t, 0, 1),
        ("opt- değeri boş", "testnet", head + "?opt-a=", t, 0, 1),
        ("opt- değerinde yüzde kaçışı (küçük harf hex)", "testnet", head + "?opt-not=kahve%20ve%20%c3%a7ay&amount=1", t, COIN, 1),
        ("opt- değerinde yüzde kaçışı (büyük harf hex)", "testnet", head + "?opt-not=%C3%A7ay", t, 0, 1),
        ("opt- değerinde kaçışlı ayırıcılar", "testnet", head + "?opt-a=%26amount%3D9&amount=1", t, COIN, 1),
        ("opt- değerinde ayrılmamış karakterler", "testnet", head + "?opt-a=Az09-._~", t, 0, 1),
        ("opt- adı büyük harf", "testnet", head + "?OPT-ETIKET=x", t, 0, 1),
        ("opt-amount tutar değildir", "testnet", head + "?opt-amount=5", t, 0, 1),
        ("opt-amount ile amount", "testnet", head + "?opt-amount=5&amount=7", t, 7 * COIN, 1),
        ("opt- adı 32 karakter", "testnet", head + "?opt-" + "a" * OPTIONAL_NAME_MAX + "=1", t, 0, 1),
        ("opt- adı rakamla başlar ve tire taşır", "testnet", head + "?opt-2-b-=x", t, 0, 1),
        ("üç opt- parametresi", "testnet", head + "?opt-a=1&opt-b=2&amount=4&opt-c=3", t, 4 * COIN, 3),
        ("tam 2048 bayt", "testnet", padded(head + "?amount=1", MAX_LENGTH), t, COIN, 1),
    ]
    out = []
    for name, network, text, address, amount, ignored in rows:
        got = parse_link(network, text)
        want = {"address": address, "account_id": av.decode_address(network, address), "amount": amount, "ignored": ignored}
        if got != want:
            raise av.VectorError("geçerli vektör %r beklenmeyen sonuç verdi: %r" % (name, got))
        out.append({
            "name": name,
            "network": network,
            "text": text,
            "address": address,
            "account_id": want["account_id"],
            "amount": str(amount),
            "ignored": ignored,
        })
    return out


def invalid_cases(accounts):
    first = accounts[0]
    t, r, m = (first["addresses"][n] for n in ("testnet", "regtest", "mainnet"))
    head = SCHEME + ":" + t
    bad = replace_last(t)
    syntax = [
        ("boş metin", ""),
        ("2049 bayt", padded(head + "?amount=1", MAX_LENGTH + 1)),
        ("2049 bayt ve adresi bozuk (uzunluk önce denetlenir)", padded(SCHEME + ":" + bad + "?amount=1", MAX_LENGTH + 1)),
        ("başta boşluk", " " + head),
        ("sonda boşluk", head + " "),
        ("sonda satır sonu", head + "\n"),
        ("sonda CR LF", head + "\r\n"),
        ("şemadan sonra sekme", SCHEME + ":\t" + t),
        ("NUL baytı", head + "\x00"),
        ("DEL baytı", head + "?opt-a=\x7f"),
        ("şemada Kelvin işareti (U+212A; str.lower() onu k yapar)", "\u212auantbtc:" + t),
        ("tam genişlikli iki nokta (U+FF1A)", SCHEME + "\uff1a" + t),
        ("adresin sonunda sıfır genişlikli boşluk (U+200B)", head + "\u200b"),
        ("sorguda ASCII dışı karakter ve bozuk adres (karakter önce denetlenir)", SCHEME + ":" + bad + "?opt-a=\u00e7"),
        ("iki nokta yok: çıplak adres", t),
        ("şema boş", ":" + t),
        ("başka şema (bitcoin)", "bitcoin:" + t),
        ("başka şema ve bozuk adres (şema önce denetlenir)", "bitcoin:" + bad),
        ("şemanın öneki (kuant)", "kuant:" + t),
        ("şemadan uzun (kuantbtcx)", "kuantbtcx:" + t),
        ("ağ önekli şema (tkuantbtc)", "tkuantbtc:" + t),
        ("web+ önekli şema", "web+kuantbtc:" + t),
        ("şemadan sonra //", SCHEME + "://" + t),
        ("şemadan sonra /", SCHEME + ":/" + t),
        ("adres yok", SCHEME + ":"),
        ("adres yok, sorgu var", SCHEME + ":?amount=1"),
        ("adresten sonra parça (#)", head + "#x"),
        ("adresten sonra /", head + "/"),
        ("adresten sonra ;", head + ";amount=1"),
        ("şema iki kez", SCHEME + ":" + head),
        ("adreste yüzde kaçışı", SCHEME + ":" + t[:-1] + "%%%02X" % ord(t[-1])),
        ("adres metni harf-rakam değil ve sorgu bozuk", SCHEME + ":" + t + "-?memo=x"),
        ("boş sorgu", head + "?"),
        ("sorgu & ile başlar", head + "?&amount=1"),
        ("sorgu & ile biter", head + "?amount=1&"),
        ("ardışık &&", head + "?amount=1&&opt-a=1"),
        ("yalnızca &", head + "?&"),
        ("= taşımayan parametre", head + "?amount"),
        ("= taşımayan opt- parametresi", head + "?opt-a"),
        ("adı boş parametre", head + "?=5"),
        ("yinelenen amount (aynı değer)", head + "?amount=1&amount=1"),
        ("yinelenen amount (farklı değer)", head + "?amount=1&amount=2"),
        ("yinelenen amount (farklı harf büyüklüğü)", head + "?amount=1&AMOUNT=1"),
        ("yinelenen amount, ikincisi geçersiz", head + "?amount=1&amount=abc"),
        ("ikinci ? tutarın içinde kalır", head + "?amount=1?amount=2"),
        ("tanınmayan parametre: memo", head + "?memo=fatura42"),
        ("tanınmayan parametre tutardan sonra: memo", head + "?amount=5&memo=fatura42"),
        ("tanınmayan parametre: label", head + "?label=Kahveci"),
        ("tanınmayan parametre: message", head + "?message=siparis%2042"),
        ("tanınmayan parametre: id", head + "?amount=5&id=fatura-1"),
        ("tanınmayan parametre: tag", head + "?tag=12345"),
        ("tanınmayan parametre: dt", head + "?dt=12345"),
        ("zorunlu parametre: req-foo", head + "?req-foo=1"),
        ("zorunlu parametre: req-amount", head + "?req-amount=1"),
        ("kaçışla yazılmış amount adı", head + "?%61mount=1"),
        ("adın içinde kaçışlı =", head + "?amount%3D1"),
        ("tiresiz opt", head + "?opt=1"),
        ("adsız opt-", head + "?opt-=1"),
        ("opt- adı tire ile başlar", head + "?opt--a=1"),
        ("opt- adında alt çizgi", head + "?opt-a_b=1"),
        ("opt- adında nokta", head + "?opt-a.b=1"),
        ("opt- adında kaçış", head + "?opt-%61=1"),
        ("opt- adı 33 karakter", head + "?opt-" + "a" * (OPTIONAL_NAME_MAX + 1) + "=1"),
        ("yinelenen opt- (aynı ad)", head + "?opt-a=1&opt-a=2"),
        ("yinelenen opt- (farklı harf büyüklüğü)", head + "?opt-a=1&OPT-A=1"),
        ("opt- değerinde =", head + "?opt-a=b=c"),
        ("opt- değerinde tek %", head + "?opt-a=%"),
        ("opt- değerinde yarım kaçış", head + "?opt-a=%4"),
        ("opt- değerinde hex olmayan kaçış", head + "?opt-a=%zz"),
        ("opt- değerinin sonunda yarım kaçış", head + "?opt-a=abc%4"),
        ("opt- değerinde +", head + "?opt-a=b+c"),
        ("opt- değerinde /", head + "?opt-a=b/c"),
        ("opt- değerinde :", head + "?opt-a=b:c"),
        ("opt- değerinde ?", head + "?opt-a=b?c"),
        ("opt- değerinde #", head + "?opt-a=b#c"),
        ("opt- değerinde tırnak", head + "?opt-a=\"b\""),
    ]
    for text, why, _ in INVALID_AMOUNTS:
        syntax.append(("tutar: %s" % why, head + "?amount=" + text))
    address = [
        ("sağlaması tutmayan adres", "testnet", SCHEME + ":" + bad),
        ("sağlaması tutmayan adres, tutarlı", "testnet", SCHEME + ":" + bad + "?amount=1"),
        ("adres ve sorgu birlikte bozuk (adres önce denetlenir)", "testnet", SCHEME + ":" + bad + "?memo=x"),
        ("karışık harfli adres", "testnet", SCHEME + ":" + upper_ascii(t[0]) + t[1:]),
        ("yalnızca öneki büyük harfli adres", "testnet", SCHEME + ":" + upper_ascii(t[:7]) + t[7:]),
        ("kırpılmış adres", "testnet", SCHEME + ":" + t[:-1]),
        ("uzatılmış adres", "testnet", head + "q"),
        ("regtest adresi testnet'te", "testnet", SCHEME + ":" + r + "?amount=1"),
        ("mainnet adresi testnet'te", "testnet", SCHEME + ":" + m),
        ("testnet adresi regtest'te", "regtest", head),
        ("testnet adresi mainnet'te", "mainnet", head),
        ("mainnet adresi regtest'te", "regtest", SCHEME + ":" + m),
        ("büyük harfli regtest adresi testnet'te", "testnet", SCHEME + ":" + upper_ascii(r)),
        ("hesap kimliği (hex)", "testnet", SCHEME + ":" + first["account_id"]),
        ("başka zincirin Bech32 adresi", "testnet", SCHEME + ":" + FOREIGN_BECH32),
        ("adres olmayan harf-rakam", "testnet", SCHEME + ":abc"),
        ("çok uzun harf-rakam", "testnet", SCHEME + ":" + "q" * 200),
        ("yalnızca önek ve ayırıcı", "testnet", SCHEME + ":tkuant1"),
    ]
    rows = [(name, "testnet", text, SYNTAX_CLASS) for name, text in syntax]
    rows += [(name, network, text, ADDRESS_CLASS) for name, network, text in address]
    out = []
    for name, network, text, kind in rows:
        try:
            got = parse_link(network, text)
        except LinkError as e:
            if e.kind != kind:
                raise av.VectorError("geçersiz vektör %r %r sınıfıyla reddedildi, beklenen %r" % (name, e.kind, kind))
            out.append({"name": name, "network": network, "text": text, "class": kind, "why": str(e)})
            continue
        raise av.VectorError("geçersiz vektör %r kabul edildi: %r" % (name, got))
    return out


def amount_cases():
    valid = []
    for text, value in VALID_AMOUNTS:
        if parse_amount(text) != value:
            raise av.VectorError("tutar %r beklenen değeri vermedi" % text)
        if parse_amount(short_amount(value)) != value:
            raise av.VectorError("tutar %r en kısa yazımından geri okunamadı" % text)
        valid.append({"text": text, "value": str(value)})
    invalid = []
    for text, why, zero in INVALID_AMOUNTS:
        try:
            value = parse_amount(text)
        except LinkError:
            if zero:
                raise av.VectorError("sıfır tutar %r yazım hatası sayıldı" % text)
        else:
            if not zero or value != 0:
                raise av.VectorError("geçersiz tutar %r kabul edildi" % text)
        invalid.append({"text": text, "why": why, "zero": zero})
    return {"valid": valid, "invalid": invalid}


def build():
    if set(av.HRP) != set(NETWORKS):
        raise av.VectorError("ağ listesi adres betiğininkiyle aynı değil")
    accounts = account_cases()
    return {
        "generator": GENERATOR,
        "scheme": SCHEME,
        "max_length": MAX_LENGTH,
        "amount_parameter": AMOUNT_PARAMETER,
        "optional_prefix": OPTIONAL_PREFIX,
        "optional_name_max": OPTIONAL_NAME_MAX,
        "amount_decimals": AMOUNT_DECIMALS,
        "max_amount": str(MAX_AMOUNT),
        "hrp": {network: av.HRP[network] for network in NETWORKS},
        "accounts": accounts,
        "format": format_cases(accounts),
        "parse_valid": valid_cases(accounts),
        "parse_invalid": invalid_cases(accounts),
        "amounts": amount_cases(),
    }


def read_link(stream):
    """Bağlantıyı bir bayt akışından okur (coz AĞ -): ilk satır, çevresindeki boşluk atılarak. Satırdan
    sonra boşluktan başka bir şey gelemez: fazladan satır, satırlara bölünmüş bir bağlantıyı gösterir
    (kırpılan tutar geçerli bir başka tutardır)."""
    blank = b" \t\r\n"
    data = stream.read(2 * MAX_LENGTH + 1)
    line, _, rest = data.partition(b"\n")
    if len(data) > 2 * MAX_LENGTH or rest.strip(blank):
        raise LinkError("girdide bağlantıdan başka bir şey var ya da girdi çok uzun: bağlantı tek satırdır")
    return line.strip(blank).decode("utf-8", "replace")


def main(argv=None):
    for stream in (sys.stdout, sys.stderr):
        # newline: standart çıktıya yazılan dosya her platformda aynı baytlar olsun.
        stream.reconfigure(encoding="utf-8", errors="replace", newline="\n")
    parser = argparse.ArgumentParser(
        description="Ödeme bağlantısını Go kodunu çağırmadan ayrıştırır ve üretir; vektör dosyasını üretir ve denetler.")
    commands = parser.add_subparsers(dest="command", required=True)
    check_parser = commands.add_parser("denetle", help="vektör dosyasını baştan hesaplayıp karşılaştırır")
    check_parser.add_argument("files", nargs="+", metavar="VEKTOR")
    produce_parser = commands.add_parser("uret", help="vektör dosyasını üretir")
    produce_parser.add_argument("-o", dest="output", metavar="VEKTOR",
                                help="yazılacak dosya; varsa içeriği aynı olmalıdır")
    decode_parser = commands.add_parser("coz", help="bir bağlantıyı ayrıştırır: adres, tutar (taban birim), yok sayılan parametre sayısı")
    decode_parser.add_argument("network", metavar="AĞ", choices=NETWORKS)
    decode_parser.add_argument("link", metavar="BAĞLANTI", help="- ise standart girdiden okunur (tek satır)")
    args = parser.parse_args(argv)

    if args.command == "coz":
        try:
            got = parse_link(args.network, read_link(sys.stdin.buffer) if args.link == "-" else args.link)
        except LinkError as e:
            print("HATA: geçersiz bağlantı (%s): %s" % (e.kind, e), file=sys.stderr)
            return 1
        print("%s %d %d" % (got["address"], got["amount"], got["ignored"]))
        return 0

    try:
        doc = build()
    except (av.VectorError, LinkError) as e:
        print("HATA: %s" % e, file=sys.stderr)
        return 1
    text = av.serialize(doc)
    summary = "%d üretim, %d geçerli ve %d geçersiz metin, %d geçerli ve %d geçersiz tutar" % (
        len(doc["format"]), len(doc["parse_valid"]), len(doc["parse_invalid"]),
        len(doc["amounts"]["valid"]), len(doc["amounts"]["invalid"]))

    if args.command == "denetle":
        failed = False
        for path in args.files:
            try:
                av.check(av.read_text(path), text)
            except (av.VectorError, OSError) as e:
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
    except (av.VectorError, OSError) as e:
        print("HATA: %s" % e, file=sys.stderr)
        return 1
    print("tamam: %s (%s)" % (args.output, summary))
    return 0


if __name__ == "__main__":
    sys.exit(main())
