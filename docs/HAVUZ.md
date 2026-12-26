# Madencilik havuzu (qbtc-pool, qbtc-miner)

Havuz üç ayrı programdan oluşur:

- **Düğüm** (`qbtc -mining-api ...`): kazılacak işi kurar, bulunan bloğu doğrular ve ağa yayar. Arayüz varsayılan olarak kapalıdır.
- **Havuz sunucusu** (`qbtc-pool`): düğümden iş alır, kazıcılara böler, paylarını doğrular ve sayar, bulunan bloğu düğüme gönderir.
- **Kazıcı** (`qbtc-miner`): havuza bağlanır, zinciri indirmeden GPU ya da işlemciyle kazar.

Hiçbiri uzlaşma kuralı içermez ya da değiştirmez. Mainnet kapalıdır: iki yeni program da genesis'i olmayan ağı reddeder, düğüm mainnet'te zaten açılmaz.

## Kararlar (kullanıcı, 2026-12-26)

| Konu | Karar | Seçilmeyen |
|---|---|---|
| Kapsam | Düğümde iş alma/blok gönderme arayüzü ve ayrı havuz sunucusu | Yalnızca düğüm arayüzü; yalnızca belge |
| Erişim | Varsayılan yalnızca bu bilgisayar; erişim anahtarı her zaman zorunlu; başka bilgisayardan erişim yalnızca TLS ile | Yerelde anahtarsız; dışarıya şifresiz |
| Kazıcı | Var olan GPU ve işlemci kazıcısını kullanan ayrı program | Düğümün içinde havuz kipi; yalnızca protokol belgesi |
| Ödeme | Kapsam dışı: havuz kimin ne kadar iş yaptığını kaydeder ve raporlar, para göndermez, özel anahtar tutmaz | Otomatik ödeme |

Coinbase'i birden çok alıcıya bölmek (ödülü zincirin dağıtması) uzlaşma kuralı değişikliği isterdi; seçenek olarak alınmadı.

## Havuzdan önce durum ve havuzun gerektirdikleri

- **Dışarıdaki bir kazıcı iş alıp blok gönderebiliyor muydu?** Hayır. HTTP API'de iş veren ya da blok alan bir uç yoktu. Dış bir yazılım ancak zinciri kendisi izleyip bloğu baştan kurarak P2P'den gönderebilirdi.
- **Pay doğrulaması hangi verileri ister?** 96 baytlık başlık, nonce, bloğun yüksekliği (Autolykos tablosunun tohumu yüksekliğin dönemine bağlıdır), ağın tablo boyu ve PoW sabiti, bir de pay hedefi. Havuz tablo kurmaz: bir payın isabeti işlemcide yaklaşık 0,3 ms'dir.
- **Ödülün tek alıcısı ve 240 blokluk erteleme ne getirir?** Ödül tek adrese, havuzun adresine gider ve 240 blok sonra harcanabilir. Kazıcı ödemeleri bu yüzden havuz adresinden giden olağan işlemlerdir: en erken 240 blok sonra yapılır, her biri ücret öder ve bir gönderenin düğüm havuzunda aynı anda en çok 25 işlemi olabilir. Zincirden düşen (yetim) blok ödül getirmez; ödemeden önce bloğun ana zincirde olduğu denetlenmelidir.

Ergo için yazılmış hazır kazıcılar ve havuz yazılımları çalışmaz: KuantBTC, Autolykos v2'yi kendi sabitleriyle kullanır. Bu bir güvenlik önlemi değildir.

## Kurulum

Derleme düğümle aynı gereksinimleri ister (liboqs; [README](../README.md), "Derleme"). GPU için kazıcı `-tags opencl` ile derlenir.

```bash
go build -o qbtc .
go build -o qbtc-pool ./cmd/qbtc-pool
go build -tags opencl -o qbtc-miner ./cmd/qbtc-miner   # GPU'suz: -tags opencl olmadan
```

Erişim anahtarı bir dosyada durur (32–256 görünür ASCII karakter). Linux ve macOS'ta başkalarının okuyabildiği dosya reddedilir.

```bash
(umask 077 && openssl rand -hex 32 > ~/kazim-anahtari)
```

Düğüm, havuz ve kazıcı aynı bilgisayarda:

```bash
./qbtc -network testnet -mining-api 127.0.0.1:9101 -mining-address <havuz adresi> -mining-token-file ~/kazim-anahtari
./qbtc-pool -network testnet -token-file ~/kazim-anahtari
./qbtc-miner -network testnet -address <kazıcının adresi> -worker salon -gpu
```

`-mining-address` ödülün gideceği adrestir ve yalnızca düğümde ayarlanır: erişim anahtarını ele geçiren biri ödülü kendine yönlendiremez. `-mine` ayrı bir seçenektir; düğümün kendi kazımıyla birlikte de kullanılabilir.

Bir düğümün arayüzüne tek havuz bağlayın. İki havuz aynı işi alır ve kazıcılarına aynı nonce alanlarını verebilir; yapılan işin bir bölümü boşa gider.

Çıkış kodları (iki program için de): 0 olağan kapanış, 1 çalışma hatası, 2 yanlış kullanım ya da ayar.

### Dışarıya açma

Kazıcılar başka bilgisayarlardaysa havuzu TLS ile açın:

```bash
./qbtc-pool -network testnet -token-file ~/kazim-anahtari -listen 0.0.0.0:3334 -tls-cert havuz.crt -tls-key havuz.key
./qbtc-miner -network testnet -pool tls://havuz.example:3334 -address <adres> -gpu
```

Kendinden imzalı sertifikada kazıcıya `-pool-ca havuz.crt` verilir. Şifresiz bağlantıda araya giren biri kazıcının adresini kendi adresiyle değiştirip hashrate'i çalabilir. Bu yüzden kazıcı başka bilgisayara `tcp://` ile bağlanmayı reddeder (`-allow-insecure` ile, yalnızca güvendiğiniz iç ağda, açılır); havuz ise şifresiz dışarıya açılınca uyarır.

Düğüm ile havuz ayrı bilgisayarlardaysa düğüm `-mining-tls-cert` ve `-mining-tls-key` ister (yoksa açılmaz), havuza da `-node https://...` ve gerekirse `-node-ca` verilir. Arayüzü internete açmayın; güvenlik duvarında yalnızca havuzun adresine izin verin.

## Durum ve rapor

Yalnızca bu bilgisayardan okunur (varsayılan `127.0.0.1:3380`, `-status ""` kapatır):

- `GET /status`: düğüm bağlantısı, kazılan yükseklik, bağlı kazıcılar, hashrate'leri ve pay sayıları.
- `GET /report?from=<yükseklik>&to=<yükseklik>`: aralıkta her adresin pay sayısı, toplam işi ve yüzdesi; bulunan bloklar ve ödülleri (taban birim). Aralık verilmezse son 1440 yükseklik (~1 gün), en çok 100.000.

Bir payın değeri ulaştığı isabet değil, verilen hedefin beklenen deneme sayısıdır. Ödemeyi elle yaparken rapordaki `work` değerlerini oranlayın; `shares` (pay sayısı) farklı zorluktaki payları eşit sayar. Rapordaki blok bulunduğu anda düğümün kabul ettiği bloktur, sonradan zincirden düşmüş olabilir: ödemeden önce düğümde `GET /block?hash=<özet>` ile denetleyin (ana zincirde değilse 404).

Pay kaydı `-db` klasöründedir (varsayılan `qbtc_pool_<ağ>_db`) ve yalnızca kendi ağıyla açılır. Paylar her yazımda diske zorlanmaz: havuz programı çökerse kayıp olmaz, bilgisayar aniden kapanırsa son saniyelerin payları kaybolabilir.

## Düğüm arayüzü

Her istek `Authorization: Bearer <anahtar>` ister. Yanıtlar JSON'dur; hata `{"error": "..."}` biçimindedir.

- `GET /work[?known=<iş kimliği>]`: kazılacak iş: `id`, `network`, `genesis_hash`, `address`, `height`, `header` (nonce alanı sıfır, 192 hex), `tx_count`, `reward`. `known` güncel işin kimliğiyse yanıt yeni iş çıkana kadar en çok 25 sn bekletilir. İş, uç değişince ve aynı uçta 30 sn'de bir yenilenir.
- `POST /submit` `{"id": "...", "nonce": "<16 hex>"}`: 200 blok zincire girdi (aynı gönderimin yinelenmesi de 200 verir); 400 bozuk istek; 404 bilinmeyen iş; 409 bayat iş; 422 nonce blok hedefini karşılamıyor; 503 düğüm şu an kazım yapmıyor; 500 düğüm hatası.

Dışarıdan blok gövdesi kabul edilmez: gövde düğümde kalır, istemci yalnızca iş kimliği ve nonce gönderir. Blok, düğümün kendi kazımıyla aynı yoldan (`core.SubmitBlock`) baştan doğrulanarak girer.

Düğümün kendi kazıcısının beklediği durumlarda iş verilmez (503): düğüm en az zincir işinin altındayken, kazım duraklatılmışken, son blokların zamanı yerel saatin çok ilerisindeyken. **Kazım duraklatılmışken bulunan blok da alınmaz.** Daha önce "kendi bloğunu reddetme" seçeneği, dış kazıcı olmadığı ve yarış bir kazım turuyla sınırlı kaldığı için reddedilmişti ([MAINNET-ONCESI.md](MAINNET-ONCESI.md), "Teknik borç"); dış kazıcı bu gerekçeyi ortadan kaldırdığından denetim bu arayüze kondu, `core.SubmitBlock` değişmedi. `-mine-while-behind` burada da geçerlidir.

## Protokol

Havuz ile kazıcı arasında TCP ya da TLS üzerinde satır başına bir JSON nesnesi, sürüm 1. İstek 1 KiB'ı, sunucu satırı 4 KiB'ı aşamaz. Her isteğin 1 ya da daha büyük bir `id`'si vardır, yanıt aynı `id`'yi taşır: `{"id":1,"ok":true}` ya da `{"id":1,"error":"<kod>"}`.

```
→ {"id":1,"method":"login","v":1,"network":"testnet","address":"tkuant1...","worker":"salon","agent":"...","hashrate":4.2e7}
← {"id":1,"ok":true,"prefix":"a3f0"}
← {"method":"job","job":{"id":"...","height":812,"header":"<192 hex>","target":"<64 hex>"}}
→ {"id":2,"method":"submit","job":"...","nonce":"a3f0000000012345"}
← {"id":2,"ok":true}
← {"method":"pause"}
```

- `prefix` nonce'un ilk iki baytıdır; kazıcı yalnızca bu alanı tarar. İsabet (Autolykos v2, zincirin sabitleriyle) `target`'tan küçük ya da ona eşitse paydır.
- Yeni `job` öncekinin yerine geçer. Aynı uçtaki eski işlerin payları bir süre daha kabul edilir. `pause` gelince yeni `job`'a kadar kazılmaz.
- `ping` bağlantıyı açık tutar (dakikada bir yeter).
- `hashrate` pay zorluğu için ipucudur, isteğe bağlıdır ve girişten sonraki ilk yeni blokta etkili olur; o ana kadar pay zorluğu sabittir (2^24 deneme, blok zorluğu daha düşükse o).

Ret kodları: `bad-request`, `bad-version`, `wrong-network`, `bad-address`, `not-logged-in`, `already-logged-in`, `unknown-job`, `stale`, `bad-nonce` (biçim ya da başka bağlantının alanı), `duplicate`, `low-hash`, `busy` (boş nonce alanı yok, sonra yeniden denenir), `internal`. Var olan kodların anlamı değişmez.

### Payın adil sayılması

Kazıcı bir payın değerini nonce'u bulduktan sonra seçebilirse yaptığından çok iş yazdırır. Kurallar:

1. Bir bağlantıda zorluk yalnızca zincirin ucu değişince değişir; aynı uçtaki bütün işlerin hedefi aynıdır. Aynı uçta yenilenen işin başlığı tahmin edilebilir (yalnızca damga ve işlemler değişir); yeni ucun başlığı önceki blok bulunmadan bilinemez.
2. Girişteki uçta hedef sabittir, `hashrate` ipucu ona uygulanmaz. Başlık bütün kazıcılara aynıdır: ipucu uygulansaydı kazıcı girmeden önce kazıp bulduğu nonce'un tam değerinde bir ipucuyla girebilirdi.
3. Nonce alanı (`prefix`) girişte ve rastgele verilir; bir işte kullanılmış alan, o iş bitene kadar başka bağlantıya verilmez.

Aynı nonce bir işte bir kez sayılır; duraklama ve yeniden bağlanma bunu değiştirmez.

## Sınırlar

| Sınır | Değer |
|---|---|
| Bağlantı | 1000; IP başına 256 (IPv6'da /64); IP başına saniyede 2 yeni bağlantı, 256'ya kadar birikir |
| Havuz doluyken yeni kazıcı | En kalabalık ağın (IPv4 /24, IPv6 /48) en az iş yapan bağlantısı çıkarılır; yeni gelen zaten o ağdansa reddedilir |
| Giriş süresi | 10 sn |
| İleti hızı | Bağlantı başına saniyede 50; aşan yavaşlatılır |
| Geçersiz pay | 10 ve geçerlilerden çoksa bağlantı kapanır, IP 1 dakika alınmaz |
| Pay göndermeyen bağlantı | İş varken 10 dakikada kapanır |
| Pay sıklığı | Zorluk ~10 sn'de bir paya ayarlanır; en kolay pay 65.536 deneme |
| Düğüme ulaşılamazsa | Kazıcılar eldeki işi 2 dakika sürdürür, sonra durur |
| Düğüm arayüzü | IP başına saniyede 100 istek (anahtarı doğru ve yanlış istekler ayrı sayılır); en çok 16 bekleyen istek, 16 saklanan iş, 1 KiB gönderim |

## Havuza güven

- **Kazıcı havuza güvenir.** Havuzun pay kaydını, bulunan blokları ve ödemeyi doğru yaptığını kanıtlayan bir şey yoktur. Kazıcı ödülün hangi adrese gittiğini de başlıktan göremez.
- **Havuz düğüme güvenir.** İşin biçimini, ağını ve hedefini denetler, ama işlemleri ve zinciri kendisi doğrulamaz. Kendi düğümünüzü kullanın.
- **Blok saklama payla yakalanamaz.** Kötü niyetli bir kazıcı paylarını gönderip blok olan payı saklayabilir: payını alır, havuz ödülü kaybeder. Bu, pay esaslı bütün havuzların bilinen sınırıdır; uzun süre çok pay gönderip hiç blok bulmayan adreslere bakılabilir.
- **Havuz merkezileşmedir.** Hashrate'in büyük bölümünü toplayan havuz işlem seçer ve zinciri yeniden yazma gücüne yaklaşır ([GUVENLIK-VARSAYIMLARI.md](GUVENLIK-VARSAYIMLARI.md)).

## Kalanlar

- Kazıcılara ödeme dağıtımı (ayrı karar: ödeme yöntemi, havuz kesintisi, anahtarın nerede duracağı).
- Bulunan bloğun zincirden düştüğünü havuz izlemez; ödemeden önce elle denetlenir.
- Düğüm bloğu aldıktan sonra kayıt yazılmadan havuz çökerse blok rapora girmez. Blok zincirdedir ve düğümün günlüğünde görünür.
- Pay kaydının eski yükseklikleri silinmez. Kayıt yükseklik ve adres başına bir satırdır.
- 1000 ayrı ağdan (IPv4 /24 ya da IPv6 /48; IPv6'da tek bir /32 yeter) birer bağlantı açan saldırgan yuvaları yine doldurabilir. Bir uç sürerken on binlerce kez girip çıkan biri de boş nonce alanlarını tüketip yeni girişleri uç değişene kadar `busy` ile bekletebilir; bağlı kazıcılar etkilenmez. Kazıcı kimliği ya da kaydı yoktur.
- Aynı turda bulunan ikinci nonce GPU'da kaybolur; bu bir pay da olabilir, blok da. Pay sıklığı tur süresinden (~0,1 sn) çok seyrek olduğundan kayıp olağan durumda küçüktür; girişteki uçta (sabit zorluk, ortalama bir blok süresi) çok hızlı kartta belirginleşir: 40 MH/s'de yaklaşık onda bir, 1 GH/s'de çoğu.
- Yeni ucu havuzdan önce öğrenen kazıcı (düğüm geride kaldıysa ya da kendi bulduğu bloğu bekletiyorsa) hedefini pay sayısıyla sınırlı ölçüde (en çok dört kat yukarı ya da aşağı) o uca göre ayarlayabilir; girişi yineleyen biri hedefi ipucuyla daha geniş ayarlayabilir, ama rastgele nonce alanı tutana kadar çok sayıda IP'den binlerce giriş ister. Pencere kısadır ve bloğu bekletmek ödülü riske atar.
- Gerçek ekran kartında havuzla uzun süreli kazım ölçülmedi.

## Sınama

`go test ./core ./network ./workapi ./pool ./cmd/...` arayüzü, protokolü, sınırları ve iki düğümle tam zinciri süreç içinde koşar. `scripts/havuz_uctan_uca.py` derlenmiş üç ikiliyi regtest'te gerçek TCP üzerinden birlikte sınar; CI onu bir kez işlemciyle, bir kez de pocl üzerinde `-gpu` ile çalıştırır.
