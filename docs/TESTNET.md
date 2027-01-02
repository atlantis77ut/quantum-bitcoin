# Herkese açık testnet

**Durum: henüz açılmadı.** Bu belge verilen kararları, katılım ve işletme adımlarını ve açılış kontrol listesini taşır. Açılışa kadar gömülü başlangıç listesi boştur ve herkese açık düğüm yoktur.

Testnet değeri olmayan bir deneme ağıdır. Test parası hiçbir şeye karşılık gelmez, zincir sıfırlanabilir, yazılım bağımsız bir güvenlik denetiminden geçmedi.

## Kararlar (kullanıcı, 2026-12-26)

| Konu | Karar | Seçilmeyen |
|---|---|---|
| İlk düğümler | Üç VPS, ayrı sağlayıcılarda, proje sahibinin işletmesinde | Bir ya da iki sunucu |
| Başlangıç listesi | Alan adları: `testnet-1.kuantbtc.com`, `testnet-2.kuantbtc.com`, `testnet-3.kuantbtc.com`, port 18001 | Sabit IP; ikisi birlikte |
| Listenin yazılıma girişi | Açılış günü, sunucular sınandıktan sonra ayrı bir PR ile | Şimdi |
| Zincir | Bugünkü testnet genesis'i (2026-12-24) sürer; uzlaşma parametresi değişmez | Açılışta yeni genesis |
| Sıfırlama | Aşağıda, "Sıfırlama politikası" | Duyurusuz sıfırlama |
| Kazım | Proje sahibinin bir ekran kartı sürekli kazar; sunucular kazmaz | İşlemciyle kazım ve gerekince GPU (önce seçildi, duraklama hesabı görülünce aynı gün değiştirildi); uzlaşmaya kolay blok kuralı eklemek |
| Hizmetler | Düğümler ve blok gezgini (`explorer.testnet.kuantbtc.com`) | Açılışta havuz |
| Test parası | Kazarak ya da istek üzerine elle | Otomatik dağıtım sayfası |
| Dağıtım | Kaynaktan, tek kurulum betiğiyle ([scripts/kur.sh](../scripts/kur.sh)) | Hazır ikili |
| Duyuru | Önce sessiz açılış; 1–2 hafta izlenir, duyuru marka vekili görüşünden sonra yapılır | Açılışla birlikte duyuru |
| Gezginde İngilizce sayfalar ve bekleyen işlemler | Duyurudan önce yeniden görüşülür | Açılıştan önce |

Alan adı kararı yalnızca testnet içindir. Mainnet'in listesi, en az üç bağımsız işletmeci şartı ve "lansmanda DNS tohumu yok" kararı değişmedi ([ES-KESFI.md](ES-KESFI.md) §7). Adların bedeli: `kuantbtc.com`'un DNS'ini ele geçiren biri `-peer` vermeyen yeni düğümleri kendi düğümüne yönlendirebilir.

## Bugünkü ağ parametreleri neden yeterli

- **Genesis'in eski olması zorluğu bozmaz:** ASERT'in çapası 1. bloktur. Şart, 1. bloğun açılış anında ve saati doğru bir düğümle kazılmasıdır.
- **Başlangıç zorluğu düşüktür:** hedef yaklaşık 2^16, taban 2^8 denemedir. Kart açılınca bloklar art arda gelir: 20 MH/s'lik kartta zorluğun kartın hızına oturması benzetimde yaklaşık 2.000 blok ve altı saat sürüyor; blokların çoğu ilk saatte gelir. Bu sürede sunucuların yetişip yetişmediği izlenir.
- **Tablo mainnet'inkiyle aynı boydadır** (2^26 eleman, 2 GiB), tohumu saatte bir değişir. GPU ile kazanın kartında en az 4 GB bellek olmalıdır.
- **Zincir kolayca yeniden yazılabilir.** Tek bir ekran kartı bütün sunuculardan hızlıdır; genesis de herkese açık olduğundan biri önceden gizli bir zincir kazmış olabilir. Paranın değeri olmadığı için kabul edildi. Testnet onayına dayanarak hiçbir şey teslim edilmemelidir.

### Zinciri tek bir kart yürütür

Bir bloğun hedefi yalnızca önceki bloğa bağlıdır; beklerken zorluk düşmez. Bu yüzden ağ, sürekli kazan karta bağlıdır:

- **Başka bir kart gelip giderse** ağ durmaz, yavaşlar. 20 MH/s'lik sürekli kartla (GTX 1050 Ti ölçeği) ve altı saat kazıp giden bir ziyaretçiyle yapılan benzetimin ortancaları (gerçek ağda ölçülmedi):

  | Giden kart | En uzun blok aralığı | Olağan hıza dönüş |
  |---|---|---|
  | 20 MH/s | yaklaşık 10 dakika | yaklaşık 2 saat |
  | 200 MH/s | yaklaşık 25 dakika | yaklaşık 9 saat |
  | 1 GH/s | 1 saatten çok | yaklaşık 14 saat |

- **Sürekli kart kapanırsa** ve başka kazan yoksa ağ durur; kart açılınca kaldığı yerden sürer. Kalıcı olarak kapatılacaksa "Kart kalıcı olarak kapanırsa" bölümüne bakın.
- **İşlemciyle katılan neredeyse hiç blok bulamaz.** Test parası onlara elle verilir.

## Katılmak

Gerekenler: Linux (Windows'ta WSL 2), doğru saat (sapma 300 saniyeyi aşarsa bloklar reddedilir) ve kaynaktan derleme.

```bash
sudo apt-get update
sudo apt-get install -y git golang-go gcc libc6-dev cmake ninja-build pkg-config libssl-dev
git clone https://github.com/atlantis77ut/quantum-bitcoin && cd quantum-bitcoin
bash scripts/kur.sh
```

Betik sabitlenmiş liboqs'u `/usr/local` altına kurar (yalnızca bu adım `sudo` ister), ikilileri derler ve düğümü dener. `sudo` kullanmak istemeyen `-p ~/kuantbtc-kitaplik` verir. Go 1.21 ya da sonrası yeter; gereken sürümü Go indirir. Dağıtımınızın paketi daha eskiyse Go'yu [go.dev/dl](https://go.dev/dl/) adresinden kurun.

Düğümü başlatın:

```bash
./qbtc -network testnet -api 127.0.0.1:9001
```

- **Açılışa kadar** liste boştur; bir düğüm biliyorsanız `-peer <sunucu>:18001` verin.
- API varsayılan olarak yalnızca bu bilgisayarı dinler; `-api 127.0.0.1:9001` bunu açıkça yazar. Eski sürümler bayraksız bütün arayüzleri dinliyordu: API'ye başka bir makineden bağlanıyorsanız güncellerken `-api` adresini açıkça verin.
- Ev bağlantısında kapı açmanız gerekmez; düğüm dışarıya kendisi bağlanır. Başkalarının size bağlanmasını isterseniz 18001/tcp'yi açın.

Cüzdan ve kazım (düğüm çalışırken, başka bir uçbirimde):

```bash
./qbtc-wallet new -wallet ~/testnet-cuzdan.json -network testnet   # yedek kodunu kâğıda yazın
./qbtc-wallet info -wallet ~/testnet-cuzdan.json                   # adres ve bakiye
```

Düğümü `-mine <adres>` ekleyerek yeniden başlatırsanız kazar. Ekran kartı için betiği `--gpu` ile çalıştırıp `-mine-gpu` ekleyin.

### Test parası

- **Kazarak:** pratikte ekran kartı ister; bir çekirdek saniyede 2.000–4.000, sürekli kart 20 milyon deneme yapar. Ödül 240 blok (olağan hızda yaklaşık 4 saat) sonra harcanabilir. Blok başına ödül ilk 20.000 blokta sıfırdan 5 KUANTBTC'ye çıkar; ilk gün, açılıştaki hızlı bloklarla birlikte, benzetimde toplam yaklaşık 1.200 KUANTBTC çıkıyor.
- **İsteyerek:** kartı olmayanların yolu budur. GitHub'da başlığı "testnet parası" olan bir istek (issue) açıp `tkuant1...` adresinizi yazın. Adres herkese açık olur. Gönderim elle yapılır; süre sözü verilmez.

### Sorun bildirmek

Hataları GitHub'da issue olarak yazın. Güvenlik açığı bulursanız [README](../README.md) "Güvenlik" bölümünü izleyin, ayrıntıyı herkese açık yazmayın.

## Sıfırlama politikası

1. Testnet yalnızca şu durumlarda sıfırlanır: uzlaşma kuralı ya da veri biçimi değişince, ya da ağ kurtarılamaz duruma gelince.
2. Sıfırlama en az **7 gün önce** README'de ve bu belgede duyurulur.
3. İstisna: acil bir güvenlik hatasında önceden duyuru yapılmayabilir; neden sonradan yazılır.
4. Sıfırlama yeni bir genesis ve yeni bir sürümdür. Eski düğümler yeni ağa bağlanamaz, eski test parası ve veri dizini geçersiz olur; cüzdan anahtarları kalır.

Yeni genesis bir uzlaşma değişikliğidir: ayrı PR, `devils-advocate`, vektörler ve denetim ister.

## Liste düğümü kurmak (işletmeci)

Dosyalar: [deploy/testnet/](../deploy/testnet/). Aşağıdakiler Debian/Ubuntu içindir ve her sunucuda yapılır.

**Sağlayıcı.** Sözleşme blok zinciri düğümü çalıştırmaya izin vermelidir (sunucular kazmaz); bazı sağlayıcılar yasaklar. Örneğin [Hetzner'in bulut sözleşmesi](https://www.hetzner.com/legal/cloud-server/) kripto para kazımını yasaklar; şirket 2022'de düğüm çalıştırmanın da yasak olduğunu [bildirdi](https://www.theblock.co/post/165976/host-of-10-of-ethereum-nodes-prohibits-crypto-usage-discussing-consequences). Almadan önce sözleşmeyi okuyun, belirsizse yazılı sorun. **Öneri: 2 çekirdek, 4 GB bellek, 80 GB disk.** 40 GB, bloklar boş ya da boşa yakınken yeter; sürekli dolu bloklarda yaklaşık 10 günde dolar.

Ölçüm (2026-12-28, commit `e75d98e`; AMD Ryzen 9 7900, Linux 7.0, izleyici düğüm 2 çekirdeğe bağlı; iki düğüm birlikte 5 GB sınırlı bir konteynerde, sayfa önbelleği bu sınıra dahil): regtest'te üretilen zinciri boş bir düğüm, kazmadan, başka bir düğümden eşitledi. "Dolu" blok 250 işlemlidir; her işlemin göndericisi ayrı (250 anahtar), alıcısı yeni bir hesaptır. Bellek süreç belleğidir (RSS), sayfa önbelleği dahil değildir. Boyutlar MiB.

| Zincir | Disk | Eşitlemede tepe disk | Eşitlemede tepe bellek | Yeniden açılışta tepe bellek | Yeniden açılış |
|---|---|---|---|---|---|
| Boş, 5.000 blok | 8 | 8 | 32 | 24 | ≤0,2 sn |
| Boş, 20.000 blok | 26 | 33 | 59 | 37 | ≤0,2 sn |
| Boş, 50.000 blok | 62 | 95 | 83 | 58 | ≤0,2 sn |
| Dolu, 250 blok | 488 | 593 | 113 | 20 | ≤0,2 sn |
| Dolu, 500 blok | 986 | 1016 | 123 | 25 | ≤0,2 sn |
| Dolu, 1.000 blok | 1983 | 2001 | 134 | 22 | ≤0,2 sn |
| Dolu, 2.000 blok | 3974 | 4127 | 160 | 59 | ≤0,2 sn |
| Dolu, 4.000 blok | 7952 | 8042 | 208 | 27 | ≤0,2 sn |

Disk iki durumda da doğrusal büyüdü: boş blok yaklaşık 1,3 kB, dolu blok yaklaşık 2,1 MB (bloğun kendi JSON'u 1,8 MB; kalanı indeksler ve geri alma kayıtları). Ölçümden hesaplanan (60 sn blok):

| | Günde | 30 günde | 40 GB disk | 80 GB disk | 160 GB disk |
|---|---|---|---|---|---|
| Boş bloklar | 1,8 MB | 55 MB | yıllarca | yıllarca | yıllarca |
| Dolu bloklar | 3,0 GB | 90 GB | ~10 gün | ~23 gün | ~50 gün |

Gün sayıları işletim sistemi, derleme araçları, günlükler ve LevelDB sıkıştırması için 10 GB ayrıldığını varsayar (tahmin). Arada kalan yükte disk, blok başına işlem sayısıyla yaklaşık orantılıdır: işlem başına ~8,4 kB.

**Tahmin (ölçülmedi):**

- Boş bloklarda yeniden açılış belleği blok başına ~0,8 KiB artıyor; aynı hızla bir yıllık zincirde (525.600 blok) ek ~0,4 GB eder.
- Dolu bloklarda **eşitleme** tepe belleği 500 ile 4.000 blok arasında blok başına ~25 KiB arttı ve 4.000 blokta düzleşmemişti. Aynı hızla sürerse 80 GB diskin aldığı ~33.000 dolu blokta ~0,9 GB, 160 GB diskin aldığı ~72.000 blokta ~1,9 GB eder.
- Dolu işlem havuzu (en çok 32 MiB işlem), çok sayıda eş ve gezgin bu ölçümde yoktu; 4 GB bunlara ve sunucuda derlemeye pay bırakmak içindir.
- Aylarca yaşında bir zincir ve daha yavaş bir sunucu işlemcisi sınanmadı.

Dolu zincirde eşitleme süresini diskin sürekli yazma hızı belirledi: LevelDB aynı veriyi yeniden yazdığından ~2 MB'lık dolu blok başına diske ~30 MB yazılır. 2.000 blok ~4 dakika, 4.000 blok ilk koşuda ~24, yinelemede ~12 dakika sürdü. Yinelemede ölçüm diskinin (SATA SSD, Samsung 870 QVO) yazma hızı uzun süren yoğun yazmadan sonra eşitleme ortasında ~225 MB/sn'den ~70 MB/sn'ye düştü; ilk koşunun süresi de bu düşük hızla uyumludur. Disk yavaşlamadığında, ağsız ve kaynak düğümsüz blok kabulü 4.000 bloğa kadar yalnızca ~0,10'dan ~0,13 sn/blok'a çıktı.

**Tahmin (ölçülmedi):** 2 çekirdek, 4 GB bellekli bir sunucuda ilk ~4.000 dolu blok için blok başına 0,3–0,7 sn, yani ~20–45 dakika. Daha uzun zincirde blok başına yazma artabilir; dolu bir 80 GB diskin (~33.000 blok) eşitlenmesi bu hızla orantılı hesaplanandan uzun sürebilir.

Ölçümü yinelemek için (Linux, "Katılmak"taki derleme ortamı; geçici dizinde en az 20 GB boş yer; yaklaşık 40 dakika): `python3 scripts/dugum_olcum.py`. 4.000 satırı ayrı bir koşudandır: `python3 scripts/dugum_olcum.py --bos 100 --dolu 4000`. O koşuda istenen 8.000 noktası iki saatlik süre sınırında bitmedi.

**DNS.** `testnet-1` … `testnet-3` için A kaydı (varsa AAAA). Cloudflare'de kayıt "yalnızca DNS" olmalıdır: P2P trafiği HTTP vekilinden geçmez.

**Güvenlik duvarı.** Dışarıya yalnızca SSH ve 18001/tcp açılır; gezginin sunucusunda ayrıca 80 ve 443. 9001 (API) ve 8080 (gezgin) kapalı kalır; servisler zaten yalnızca `127.0.0.1`'i dinler.

**Saat.** `timedatectl` "System clock synchronized: yes" göstermelidir.

**Kurulum.** Depoyu klonlayıp derleyin ("Katılmak"), sonra depo klasöründe:

```bash
sudo useradd --system --home-dir /var/lib/qbtc-testnet --shell /usr/sbin/nologin qbtc
sudo install -m 0755 qbtc qbtc-explorer /usr/local/bin/
sudo install -D -m 0644 deploy/testnet/testnet.env.ornek /etc/qbtc/testnet.env
sudo install -m 0644 deploy/testnet/qbtc-testnet.service /etc/systemd/system/
sudoedit /etc/qbtc/testnet.env
sudo systemctl daemon-reload && sudo systemctl enable --now qbtc-testnet
journalctl -u qbtc-testnet -f
```

`/etc/qbtc/testnet.env` içinde:

- `QBTC_PEERS`: **öteki iki düğüm.** `testnet-1`'de `testnet-2.kuantbtc.com:18001,testnet-3.kuantbtc.com:18001`. Boş bırakılırsa düğüm gömülü listeyi kullanır ve kendisini de eş sayar.
- `QBTC_MINE_ADDRESS`: sunucularda **boş** (kazım yok). Yalnızca kazan makinede doldurulur; cüzdan dosyası hiçbir düğüme konmaz, yalnızca adres yazılır.

Eşin adı değişen bir IP'ye çözülürse bağlantılar yeni adrese kendiliğinden gider, ama eşin korunan adres grubu yalnızca açılışta çözülür: IP değişince öteki düğümleri de yeniden başlatın.

### Gezgini açmak

Yalnızca bir sunucuda (ör. `testnet-1`), önünde nginx ile. `explorer.testnet.kuantbtc.com` o sunucuyu "yalnızca DNS" A kaydıyla göstermelidir: araya bir CDN girerse ziyaretçi başına sınır bütün ziyaretçileri tek kişi sayar. AAAA kaydı eklemeyin: nginx yalnızca IPv4 dinler, çünkü geniş bir IPv6 bloğu olan biri adres başına sınırı aşabilir.

```bash
sudo apt-get install -y nginx certbot
sudo certbot certonly --standalone -d explorer.testnet.kuantbtc.com \
  --pre-hook "systemctl stop nginx" --post-hook "systemctl start nginx"
sudo install -m 0644 deploy/testnet/nginx-gezgin.conf /etc/nginx/conf.d/qbtc-gezgin.conf
sudo install -m 0644 deploy/testnet/qbtc-explorer.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now qbtc-explorer
sudo nginx -t && sudo systemctl reload nginx
```

Ziyaretçi başına saniyede 2 istek (10'a kadar ani), blok, blok listesi, işlem, hesap ve arama sayfalarında dakikada 30 istek (5'e kadar ani) ve 10 bağlantı sınırı vardır; aşan 429 alır. Erişim günlüğü kapalıdır ve sınıra takılan istekler yazılmaz: aranan adresler IP ile birlikte kaydedilmesin. Gezgine ulaşılamadığında hata günlüğü yine istek satırını ve IP'yi taşır.

Bilinen sınır: nginx bir bağlantıyı ancak istek başlığı tamamlanınca sayar. Başlığı bitirmeyen çok sayıda bağlantı açan biri gezgini kapatabilir; düğümler etkilenmez. Görülürse IP başına bağlantı sınırı güvenlik duvarında konur.

### Güncelleme

Sunucuları tek tek güncelleyin; biri yükseklikte ötekilere yetişmeden sonrakine geçmeyin. **Kazan makinede betiği `--gpu` ile çalıştırın**; yoksa düğüm kartı açamaz ve ağ durur.

```bash
git pull && bash scripts/kur.sh   # kazan makinede: bash scripts/kur.sh --gpu
sudo install -m 0755 qbtc qbtc-explorer /usr/local/bin/
sudo systemctl restart qbtc-testnet
sudo systemctl try-restart qbtc-explorer   # yalnızca gezginin sunucusunda etkilidir
curl -s --retry 30 --retry-delay 1 --retry-connrefused 127.0.0.1:9001/mininginfo
```

`deploy/testnet/` değiştiyse o makinedeki dosyaları da kurulum adımlarındaki `install` komutlarıyla yenileyin.

Şema sürümü değiştiyse eski veri dizini açılmaz: servisi durdurup `/var/lib/qbtc-testnet/zincir` klasörünü silin, düğüm yeniden eşitler.

### İzleme

`curl -s 127.0.0.1:9001/mininginfo` her sunucuda:

| Alan | Beklenen |
|---|---|
| `tip_height`, `tip_hash` | üç sunucuda aynı (bir-iki blok fark olağan); yarım saattir ilerlemiyorsa kazan makineye bakın |
| `behind_blocks` | 0 |
| `mining_paused` | `false` |
| `missing_data_alarm` | `false`; `true` ise diski ve belleği inceleyin |
| `deep_reorg_alarm` | testnette `true` olabilir (aşağıda) |

**Derin reorg alarmı** 120 bloktan derin bir yeniden yazımda kalıcı olarak açılır. Testnette bir ekran kartı bunu tek başına yapabilir. Olayı (yükseklik, saat) not edin, sonra servisi durdurup bir kez elle temizleyin; bayrağı servis dosyasına yazmayın:

```bash
sudo systemctl stop qbtc-testnet
sudo -u qbtc /usr/local/bin/qbtc -network testnet -db /var/lib/qbtc-testnet/zincir -clear-reorg-alarm
sudo systemctl start qbtc-testnet
```

### Kazan makine

Sürekli kazan ekran kartı ayrı bir makinededir, listede yer almaz ve dışarıya kapı açmaz: bulduğu bloğu üç sunucuya kendisi gönderir. Ev bağlantısı yeterlidir; IP'si yalnızca bağlandığı düğümlere görünür.

Gerekenler: **doğrudan Linux kurulu bir makine**, en az 4 GB bellekli bir kart ve kartın OpenCL sürücüsü. Windows'ta WSL 2 işe yaramayabilir: geliştirme bilgisayarında (GTX 1050 Ti) WSL'de NVIDIA'nın OpenCL kitaplığı bulunmadı.

"Kurulum" adımlarını şu farklarla izleyin:

- Derleme: `bash scripts/kur.sh --gpu`.
- `/etc/qbtc/testnet.env`: `QBTC_PEERS` üç sunucunun üçü. `QBTC_MINE_ADDRESS` açılış gününe kadar **boş** kalır: erken yazılırsa 1. blok ve zorluğun çapası açılıştan önceye düşer.
- `enable --now` komutundan önce ekran kartı ekini koyun:

  ```bash
  sudo install -D -m 0644 deploy/testnet/gpu.conf /etc/systemd/system/qbtc-testnet.service.d/gpu.conf
  ```

- Ekran kartı izleyicisini kurun (**yalnızca bu makineye**, sunuculara değil):

  ```bash
  sudo useradd --system --no-create-home --home-dir / --shell /usr/sbin/nologin qbtc-izle
  sudo install -D -m 0755 deploy/testnet/qbtc-gpu-izle.sh /usr/local/libexec/qbtc-gpu-izle
  sudo install -m 0644 deploy/testnet/qbtc-gpu-izle.service deploy/testnet/qbtc-gpu-izle.timer /etc/systemd/system/
  sudo systemctl daemon-reload && sudo systemctl enable --now qbtc-gpu-izle.timer
  ```

Adres boşken düğüm kartı hiç açmaz. Bu yüzden kartı açılıştan önce, blok kazmadan ve servisin başlıca kısıtlarıyla ölçün:

```bash
sudo systemd-run --pipe --wait --uid=qbtc -p SupplementaryGroups="video render" \
  -p NoNewPrivileges=yes -p CapabilityBoundingSet= -p ProtectSystem=strict -p ProtectHome=yes \
  -p PrivateTmp=yes -p ProtectClock=yes -p RestrictAddressFamilies="AF_INET AF_INET6 AF_UNIX" \
  -p SystemCallFilter=@system-service \
  /usr/local/bin/qbtc -network testnet -mine-gpu -bench-hashrate 30s
```

NVIDIA kartı bulunamazsa `/dev/nvidia-uvm` oluşmamış olabilir; servis bu dosyayı kendisi oluşturamaz, sürücü açılışta oluşturmalıdır.

Makinenin uykuya geçmesi kapatılmalıdır. Kart sorununun üç biçimi vardır:

- **Açılışta** kart açılamazsa düğüm durur ve servis 30 saniyede bir yeniden dener.
- **Çalışırken** kart bir kez hata verirse düğüm kartı bırakır ve **işlemciyle sürer**: servis sağlıklı görünür, ama ağ fiilen durur. Bu, taramadaki hatada da saatlik tablo kurulumundaki hatada da olur; tablo günde yaklaşık 24 kez yeniden kurulur. İzleyici iki dakikada bir bakar ve düğümü yeniden başlatır; düğüm açılırken kartı yeniden açmayı dener.
- **Kart yanıt vermeyi keserse** (hata dönmeden asılı kalırsa) düğüm o çağrıda bekler. Açma, tablo kurma ya da tarama çağrısı 5 dakikada dönmezse günlüğe "kazım arka ucu yanıt vermiyor" yazar ve izleyici aynı yoldan yeniden başlatır. Süre her çağrı için ayrı sayılır: olağan bir tarama saniyenin altında, tablo kurulumu saniyeler sürer. Adres boşken, kazım beklerken ya da blok uzun süre bulunamazken satır yazılmaz. Kapanamayan düğümü systemd 60 saniye sonra öldürür (`TimeoutStopSec`). Çağrı 5 dakikadan sonra yine de dönerse satır günlükte kalır ve düğüm bir kez boşuna yeniden başlatılır.

İzleyicinin **göremediği** iki durum var. Sürücü süreci çekirdekte kilitlerse (`ps` durum sütununda `D`) öldürme de işlemez: yeni düğüm açılamaz ya da servis durmuş kalır, makineyi yeniden başlatın. Kart hata vermeden dönüp hiç blok bulmuyorsa satır yazılmaz; belirtisi `tip_height`'ın ilerlememesidir.

İzleyici düğümü en erken 10 dakika çalıştıktan sonra yeniden başlatır: açılıp sonra yine hata veren kart en çok 10 dakikada bir yeniden denenir, deneme sayısı sınırsızdır. Kart hiç açılamıyorsa birinci durum geçerlidir (30 saniyede bir). Yalnızca düğümün o anki çalışmasının günlüğüne bakar; durdurduğunuz düğümü başlatmaz. Gerçek kartın hatasıyla ya da asılmasıyla denenmedi: izleyici sahte bir düğümle, düğümün süre sınırı sahte bir arka uçla sınandı. Ne yaptığı:

```bash
sudo journalctl -u qbtc-gpu-izle --since today
systemctl status qbtc-testnet
```

Art arda "yeniden başlatılıyor" görünüyorsa kart çalışırken bozuluyor ya da asılıyordur. Tek bir "yeniden başlatılıyor"dan sonra düğüm "activating" durumunda kalıyorsa kart hiç açılamıyordur; nedeni `sudo journalctl -u qbtc-testnet` içindedir.

Yedek olarak elle denetim: düğümün yalnızca şimdiki çalışmasına bakar. Satır dönerse `sudo systemctl restart qbtc-testnet`:

```bash
sudo journalctl "_SYSTEMD_INVOCATION_ID=$(systemctl show qbtc-testnet -p InvocationID --value)" | grep -E "kazım arka ucu (devre dışı|yanıt vermiyor)"
```

### Kart kalıcı olarak kapanırsa

Önce yerine başka bir kart koyun; ağ böylece durmaz. Yerine kart konamıyorsa işlemciler o zorlukta blok bulamaz. Zorluk ancak zincir takvimin gerisine düşünce iner (her 2 saatte yarıya):

1. Son bloktan sonra yaklaşık **30 saat** bekleyin (20 MH/s'lik ağda 22 saat yeter).
2. Bir kartla (kiralık olabilir) tek blok kazın ve kartı **hemen** kapatın. Her fazladan dakika zorluğu yeniden yükseltir.
3. En az üç çekirdekle işlemci kazımını açın. Bunu evdeki bir bilgisayarda ya da sözleşmesi kazıma izin veren bir sunucuda yapın; liste sunucuları yalnızca düğüm iznine göre seçildi.

Bu yol yalnızca benzetimle sınandı.

## Açılış günü

1. Üç sunucu ve kazan makine kurulur; `QBTC_MINE_ADDRESS` hepsinde **boştur**.
2. Hepsinin saati eşitli, 18001 dışarıdan erişilebilir ve genesis özeti aynıdır.
3. Kazan makinede ödül adresi yazılır ve servis yeniden başlatılır: 1. blok bu anda kazılır. Blokların üç sunucuya ulaştığı denetlenir.
4. Listeyi dolduran PR açılır (`network/addr.go`):

   ```go
   "testnet": {"testnet-1.kuantbtc.com:18001", "testnet-2.kuantbtc.com:18001", "testnet-3.kuantbtc.com:18001"},
   ```

   `TestSeedLists` biçimi denetler; `network/` değiştiği için `guvenlik-denetimi` gerekir. Birleşince bu belgenin "Durum" satırı ve README'ler güncellenir.
5. Temiz bir makinede "Katılmak" adımları `-peer` verilmeden denenir.

## Açılış kontrol listesi

Doğrulanan (2026-12-26, aksi yazılmadıkça geliştirme bilgisayarında; ayrıntı en altta):

- [x] `scripts/kur.sh` boş modül önbelleğiyle, `sudo`'suz önekle çalışır; ikinci çalıştırmada liboqs'u yeniden derlemez; eksik paketleri söyler.
- [x] Servis dosyasındaki komut ve sistem çağrısı kısıtlarıyla iki düğüm açılır, biri kazar, öteki blokları alır; yeniden açılınca zincir sürer.
- [x] nginx yapılandırması geçerlidir; gezgin TLS ile açılır, http yönlendirilir, POST reddedilir, istek sınırı 429 verir.
- [x] Servis dosyaları `systemd-analyze verify` denetiminden geçer.
- [x] Başlangıç listesinin biçim denetimi bozuk girdileri yakalar.
- [x] CI'daki temiz Ubuntu kurulumu (`kurulum` işi) geçti (2026-12-26). `/usr/local`'a kurulum yalnızca orada ve root olarak sınanır.
- [x] Ekran kartı izleyicisi, sahte düğümle ve kullanıcı düzeyinde systemd ile: kart hatası satırından sonra düğümü bir kez yeniden başlatır, eski satırı saymaz, durdurulan düğümü başlatmaz.

Doğrulanmayan (açılıştan önce ya da açılışta, işletmeci yapar):

- [ ] `sudo` ile kurulum ilk sunucuda denendi.
- [ ] Üç sağlayıcının sözleşmesi düğüme izin veriyor.
- [ ] Kazan makine (Linux, OpenCL sürücüsü, en az 4 GB kart) hazır; "Kazan makine"deki ölçüm komutu servis kısıtlarıyla kartı açtı.
- [ ] İlk altı saatteki hızlı bloklarda sunucular kazan makineye yetişti.
- [ ] DNS kayıtları doğru ve "yalnızca DNS".
- [ ] Servisler gerçek sunucuda, `qbtc` kullanıcısıyla ve bütün dosya sistemi kısıtlarıyla açıldı; yeniden başlatmadan sonra kendiliğinden kalktı.
- [ ] 18001 dışarıdan açık; 9001 ve 8080 dışarıdan kapalı.
- [ ] Sertifika alındı, `certbot renew --dry-run` geçti.
- [ ] Ödül cüzdanı düğümlerin dışında, yedek kodu kâğıtta.
- [ ] Liste PR'ı birleşti ve temiz makineden `-peer`'siz katılım denendi.
- [ ] Bellek, disk ve bant kullanımı bir hafta izlendi.
- [ ] Ekran kartı izleyicisi kazan makinede kurulu (`systemctl list-timers qbtc-gpu-izle.timer`). Gerçek kartın hatasıyla ve gerçek kazan makinede **denenmedi**; yetki ayrımını (`qbtc-izle` kullanıcısı, root komutu) yalnızca CI sınar.
- [ ] Kazan makine açılıştan sonra bir gün kesintisiz kazdı (24 tablo yenilemesi, günlükte kart hatası yok).
- [ ] Kazan makine bir kez kapatılıp açıldı; ağ sürdü ve sunucular yetişti.
- [ ] GitHub "Private vulnerability reporting" açıldı ve README "Güvenlik" bölümüne yazıldı.
- [ ] Duyurudan önce: marka vekili görüşü alındı; gezginde İngilizce ve bekleyen işlemler yeniden görüşüldü.

## Testnette ölçülecekler

- Yedek eş eşikleri ([MAINNET-ONCESI.md](MAINNET-ONCESI.md) madde 2): bir liste düğümü kapatılıp ötekilerin davranışı izlenir.
- Çok makineli blok yayılımı ([YAYILIM-OLCUM.md](YAYILIM-OLCUM.md)).
- Yan blok oranı (`stale_rate`) ve reorg sıklığı.

## Duyuru metni (taslak, yayımlanmadı)

> **KuantBTC testnet'i denemeye açıldı.** KuantBTC, kuantuma dayanıklı imza (ML-DSA-65) kullanan, iş ispatı tabanlı açık kaynak bir Layer-1 prototipidir. Testnet bir deneme ağıdır: test parasının hiçbir değeri yoktur, satılmaz ve ileride başka bir paraya çevrilmez. Ağ 7 gün önceden duyurularak, acil bir güvenlik hatasında duyurusuz sıfırlanabilir. Yazılım bağımsız bir güvenlik denetiminden geçmedi. Mainnet başlamadı ve tarihi belli değil. Katılım: docs/TESTNET.md

Söylenmeyecekler: [GUVENLIK-VARSAYIMLARI.md](GUVENLIK-VARSAYIMLARI.md) "Kısa özet" listesi; ayrıca "arz tavanı", fiyat ya da kazanç beklentisi ve mainnet tarihi.

## Sınama

- `python3 -I scripts/testnet_dosyalari_test.py`: servis bayraklarının kodda var olduğu, ekran kartı ekinin servis komutundan yalnızca `-mine-gpu` ile ayrıldığı, API'nin yalnızca yerel dinlediği, alarm temizleme bayrağının bulunmadığı, liboqs sürümünün CI ile aynı olduğu, nginx'te ziyaretçi başına sınırların bulunduğu.
- `scripts/gpu_izle_test.sh`: ekran kartı izleyicisi gerçek systemd ile, kart hatası satırını yazan sahte bir düğümle. Sıradan kullanıcıyla yalnızca karar mantığını, CI'da `--sistem` ile yetki ayrımını da sınar.
- `go test -run TestSeedLists ./network/`: başlangıç listesinin biçimi.
- Fuzz hedefleri (`core/`, `network/`, `explorer/`, `pool/` içindeki `fuzz_test.go`): dışarıdan gelen girdiyi işleyen kod keyfi ve bozulmuş girdiyle çökmemeli, durumu yalnızca geçerli girdi değiştirmeli. Tohumlar `go test ./...` içinde sıradan test olarak koşar. Uzun koşu elle yapılır, çağrı başına tek hedef: `go test -run='^$' -fuzz='^FuzzHandleConnection$' -fuzztime=30m -fuzzminimizetime=5x ./network`. `-fuzzminimizetime` verilmezse Go her ilginç girdiyi 60 saniyeye kadar küçültmeye çalışır ve zinciri yeniden kuran hedeflerde koşunun çoğu bununla geçer. Bulunan girdi `testdata/fuzz/<hedef>/` altına yazılır ve düzeltmeyle birlikte depoya girer. Hedeflerin listesi ve kapsamadıkları: [MAINNET-ONCESI.md](MAINNET-ONCESI.md) "Fuzz testleri".
- CI `kurulum` işi: temiz bir Ubuntu'da "Katılmak" komutları, servis dosyaları ve nginx yapılandırması.
- CI `testnet-prova` işi ([scripts/testnet_prova.sh](../scripts/testnet_prova.sh)): "Liste düğümü kurmak", "Gezgini açmak", "Güncelleme" ve "İzleme" adımları gerçek systemd ile, birim dosyaları değiştirilmeden. Sınananlar: kullanıcı, yetenekler, seccomp ve dosya sistemi kısıtları süreçte etkin; API ve gezgin yalnızca geri döngüde; adla verilen eş (`/etc/hosts`'tan ve yerel çözümleyiciden) çözülür ve ondan blok alınır; yeniden başlatma, veri dizinini silme, `-clear-reorg-alarm` (yalnızca alarm yokken) ve durdurma; nginx'te TLS, durum sayfası ve ziyaretçi sınırı. Denetimlerin reddettiği de her koşuda dört bozulmayla sınanır: API'nin bütün arayüzlere açılması, ağ ailelerinin kapatılması, yetenek kümesinin açılması ve `ProtectSystem`'in kapatılması. Öteki liste düğümünün yerine aynı makinede kısıtsız bir ikinci düğüm koşar, liste adları `/etc/hosts` ile bu makineye yönlendirilir, sertifika kendinden imzalıdır ve nginx'in kurulan kopyası 443'ü yalnızca `127.0.0.1`'de dinler (bazı CI makinelerinde `127.0.0.2:443` doludur; CI bu durumu her koşuda kurar). **Sınamadıkları:** gerçek ağ ve DNS, gerçek sertifika ve `certbot renew`, nginx'in dağıtılan yapılandırmadaki gibi 443'ü bütün adreslerde açması, güvenlik duvarı, makinenin yeniden başlaması, gerçek ekran kartı, `gpu.conf` ile çalışan servis ve izleyicinin gerçek düğümle davranışı (kartsız makinede düğüm "kart devre dışı" satırını yazamaz: açılışta kart bulamayınca durur), uzun süreli bellek ve disk kullanımı.
- Elle yapılan prova (2026-12-26, WSL): iki düğüm, gezgin ve nginx yalnızca `127.0.0.1`'de. Kullanıcı düzeyinde systemd kullanıldı; `ProtectSystem` gibi dosya sistemi kısıtları, `/usr/local` kurulumu ve gerçek ağ bu provada yoktu.
