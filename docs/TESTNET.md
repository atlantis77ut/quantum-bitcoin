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
| Kazım | Sunucular işlemciyle kazar; ağ durursa ekran kartı kısa süre devreye girer | Sürekli GPU; yalnızca işlemci; uzlaşmaya kolay blok kuralı eklemek |
| Hizmetler | Düğümler ve blok gezgini (`explorer.testnet.kuantbtc.com`) | Açılışta havuz |
| Test parası | Kazarak ya da istek üzerine elle | Otomatik dağıtım sayfası |
| Dağıtım | Kaynaktan, tek kurulum betiğiyle ([scripts/kur.sh](../scripts/kur.sh)) | Hazır ikili |
| Duyuru | Önce sessiz açılış; 1–2 hafta izlenir, duyuru marka vekili görüşünden sonra yapılır | Açılışla birlikte duyuru |
| Gezginde İngilizce sayfalar ve bekleyen işlemler | Duyurudan önce yeniden görüşülür | Açılıştan önce |

Alan adı kararı yalnızca testnet içindir. Mainnet'in listesi, en az üç bağımsız işletmeci şartı ve "lansmanda DNS tohumu yok" kararı değişmedi ([ES-KESFI.md](ES-KESFI.md) §7). Adların bedeli: `kuantbtc.com`'un DNS'ini ele geçiren biri `-peer` vermeyen yeni düğümleri kendi düğümüne yönlendirebilir.

## Bugünkü ağ parametreleri neden yeterli

- **Genesis'in eski olması zorluğu bozmaz:** ASERT'in çapası 1. bloktur. Şart, 1. bloğun açılış anında ve saati doğru bir düğümle kazılmasıdır.
- **Zorluk işlemciyle başlar:** başlangıç hedefi yaklaşık 2^16, taban 2^8 denemedir. Bir çekirdek saniyede 2.000–4.000 deneme yapar.
- **Tablo mainnet'inkiyle aynı boydadır** (2^26 eleman, 2 GiB), tohumu saatte bir değişir. GPU ile kazanın kartında en az 4 GB bellek olmalıdır.
- **Zincir kolayca yeniden yazılabilir.** Tek bir ekran kartı bütün sunuculardan hızlıdır; genesis de herkese açık olduğundan biri önceden gizli bir zincir kazmış olabilir. Paranın değeri olmadığı için kabul edildi. Testnet onayına dayanarak hiçbir şey teslim edilmemelidir.

### Ağ neden durabilir

Bir bloğun hedefi yalnızca önceki bloğa bağlıdır; beklerken zorluk düşmez. Güçlü bir kart zorluğu yükseltip giderse kalan kazıcıların bir sonraki bloğu o zorlukta bulması gerekir. Üç sunucuda birer çekirdekle (yaklaşık 9.000 deneme/sn) ve altı saat kazıp giden bir kartla yapılan benzetimde en uzun duraklama ortancası:

| Giden kart | Kendi hâline bırakılırsa | "Duran ağı kurtarmak" ile |
|---|---|---|
| 20 MH/s (GTX 1050 Ti) | yaklaşık 1 gün | yaklaşık 1 gün |
| 200 MH/s | yaklaşık 10 gün | yaklaşık 29 saat |

Bunlar tahmindir, gerçek ağda ölçülmedi.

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
- `-api 127.0.0.1:9001` önemlidir: verilmezse API bütün ağ arayüzlerini dinler.
- Ev bağlantısında kapı açmanız gerekmez; düğüm dışarıya kendisi bağlanır. Başkalarının size bağlanmasını isterseniz 18001/tcp'yi açın.

Cüzdan ve kazım (düğüm çalışırken, başka bir uçbirimde):

```bash
./qbtc-wallet new -wallet ~/testnet-cuzdan.json -network testnet   # yedek kodunu kâğıda yazın
./qbtc-wallet info -wallet ~/testnet-cuzdan.json                   # adres ve bakiye
```

Düğümü `-mine <adres>` ekleyerek yeniden başlatırsanız kazar. Ekran kartı için betiği `--gpu` ile çalıştırıp `-mine-gpu` ekleyin.

### Test parası

- **Kazarak:** ödül 240 blok (yaklaşık 4 saat) sonra harcanabilir. Blok başına ödül ilk 20.000 blokta sıfırdan 5 KUANTBTC'ye çıkar; ilk gün toplam yaklaşık 259 KUANTBTC çıkar.
- **İsteyerek:** ağda ekran kartı varken işlemciyle blok bulmak zordur. GitHub'da başlığı "testnet parası" olan bir istek (issue) açıp `tkuant1...` adresinizi yazın. Adres herkese açık olur. Gönderim elle yapılır; süre sözü verilmez.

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

**Sağlayıcı.** Sözleşme hem blok zinciri düğümüne hem sunucuda kazıma izin vermelidir; bazı sağlayıcılar yasaklar. Örneğin [Hetzner'in bulut sözleşmesi](https://www.hetzner.com/legal/cloud-server/) kripto para kazımını yasaklar; şirket 2022'de düğüm çalıştırmanın da yasak olduğunu [bildirdi](https://www.theblock.co/post/165976/host-of-10-of-ethereum-nodes-prohibits-crypto-usage-discussing-consequences). Almadan önce sözleşmeyi okuyun, belirsizse yazılı sorun. Başlangıç için 2 çekirdek, 4 GB bellek ve 40 GB disk düşünüldü; bellek ve disk gereksinimi ölçülmedi (dolu bloklarla zincir günde yaklaşık 2,6 GB büyüyebilir).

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
- `QBTC_MINE_ADDRESS`: ödül adresi. Cüzdanı kendi bilgisayarınızda oluşturun; sunucuya yalnızca adresi yazın, cüzdan dosyasını koymayın.
- `QBTC_MINE_THREADS`: 1.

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

Ziyaretçi başına saniyede 2 istek (10'a kadar ani) ve 10 bağlantı sınırı vardır; aşan 429 alır. Erişim günlüğü kapalıdır ve sınıra takılan istekler yazılmaz: aranan adresler IP ile birlikte kaydedilmesin. Gezgine ulaşılamadığında hata günlüğü yine istek satırını ve IP'yi taşır.

Bilinen sınır: nginx bir bağlantıyı ancak istek başlığı tamamlanınca sayar. Başlığı bitirmeyen çok sayıda bağlantı açan biri gezgini kapatabilir; düğümler etkilenmez. Görülürse IP başına bağlantı sınırı güvenlik duvarında konur.

### Güncelleme

Sunucuları tek tek güncelleyin; biri yükseklikte ötekilere yetişmeden sonrakine geçmeyin.

```bash
git pull && bash scripts/kur.sh
sudo install -m 0755 qbtc qbtc-explorer /usr/local/bin/
sudo systemctl restart qbtc-testnet
sudo systemctl try-restart qbtc-explorer   # yalnızca gezginin sunucusunda etkilidir
curl -s 127.0.0.1:9001/mininginfo
```

Şema sürümü değiştiyse eski veri dizini açılmaz: servisi durdurup `/var/lib/qbtc-testnet/zincir` klasörünü silin, düğüm yeniden eşitler.

### İzleme

`curl -s 127.0.0.1:9001/mininginfo` her sunucuda:

| Alan | Beklenen |
|---|---|
| `tip_height`, `tip_hash` | üç sunucuda aynı (bir-iki blok fark olağan) |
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

### Duran ağı kurtarmak

Son blok 30 dakikadan eskiyse ve sunucular çalışıyorsa zorluk büyük olasılıkla giden bir karttan kalmıştır. Kartı hemen çalıştırmak ağı yürütür ama zorluğu düşürmez: kart kapanınca ağ yine durur. Zorluk ancak zincir takvimin gerisine düşünce iner (her 2 saatte yarıya).

1. Son bloktan sonra yaklaşık **30 saat** bekleyin (20 MH/s'lik bir kart gittiyse 22 saat yeter). Bu arada sunucular bloğu kendileri bulabilir.
2. 4 GB'lık bir ekran kartı olan bir Linux makinede (kiralık olabilir) `bash scripts/kur.sh --gpu` ile derleyin ve düğümü `-mine <adres> -mine-gpu` ile çalıştırın; önce ağa yetişmesini bekleyin.
3. İlk blok bulununca kartı **hemen** kapatın. Her fazladan dakika zorluğu yeniden yükseltir.

Bu yol yalnızca benzetimle sınandı. İki kez üst üste gerekirse sürekli bir ekran kartı ya da kural değişikliği yeniden görüşülür.

## Açılış günü

1. Üç sunucu kurulur; `QBTC_PEERS` ötekileri gösterir, `QBTC_MINE_ADDRESS` **boştur**.
2. Üçünün de saati eşitli, 18001 dışarıdan erişilebilir ve genesis özeti aynıdır.
3. `testnet-1`'de kazım adresi yazılır ve servis yeniden başlatılır: 1. blok bu anda kazılır. Blok ötekilere ulaşınca onların kazımı da açılır.
4. Listeyi dolduran PR açılır (`network/addr.go`):

   ```go
   "testnet": {"testnet-1.kuantbtc.com:18001", "testnet-2.kuantbtc.com:18001", "testnet-3.kuantbtc.com:18001"},
   ```

   `TestSeedLists` biçimi denetler; `network/` değiştiği için `guvenlik-denetimi` gerekir. Birleşince bu belgenin "Durum" satırı ve README'ler güncellenir.
5. Temiz bir makinede "Katılmak" adımları `-peer` verilmeden denenir.

## Açılış kontrol listesi

Doğrulanan (2026-12-26, geliştirme bilgisayarında; ayrıntı en altta):

- [x] `scripts/kur.sh` boş modül önbelleğiyle, `sudo`'suz önekle çalışır; ikinci çalıştırmada liboqs'u yeniden derlemez; eksik paketleri söyler.
- [x] Servis dosyasındaki komut ve sistem çağrısı kısıtlarıyla iki düğüm açılır, biri kazar, öteki blokları alır; yeniden açılınca zincir sürer.
- [x] nginx yapılandırması geçerlidir; gezgin TLS ile açılır, http yönlendirilir, POST reddedilir, istek sınırı 429 verir.
- [x] Servis dosyaları `systemd-analyze verify` denetiminden geçer.
- [x] Başlangıç listesinin biçim denetimi bozuk girdileri yakalar.

Doğrulanmayan (açılıştan önce ya da açılışta, işletmeci yapar):

- [ ] CI'daki temiz Ubuntu kurulumu (`kurulum` işi) geçti. `/usr/local`'a kurulum yalnızca orada ve root olarak sınanır; `sudo` ile kurulum ilk sunucuda görülür.
- [ ] Üç sağlayıcının sözleşmesi düğüme ve kazıma izin veriyor.
- [ ] DNS kayıtları doğru ve "yalnızca DNS".
- [ ] Servisler gerçek sunucuda, `qbtc` kullanıcısıyla ve bütün dosya sistemi kısıtlarıyla açıldı; yeniden başlatmadan sonra kendiliğinden kalktı.
- [ ] 18001 dışarıdan açık; 9001 ve 8080 dışarıdan kapalı.
- [ ] Sertifika alındı, `certbot renew --dry-run` geçti.
- [ ] Ödül cüzdanı sunucu dışında, yedek kodu kâğıtta.
- [ ] Liste PR'ı birleşti ve temiz makineden `-peer`'siz katılım denendi.
- [ ] Bellek, disk ve bant kullanımı bir hafta izlendi.
- [ ] Duran ağı kurtarma yolu gerçek kartla bir kez denendi.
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

- `python3 -I scripts/testnet_dosyalari_test.py`: servis bayraklarının kodda var olduğu, API'nin yalnızca yerel dinlediği, alarm temizleme bayrağının bulunmadığı, liboqs sürümünün CI ile aynı olduğu, nginx'te ziyaretçi başına sınırların bulunduğu.
- `go test -run TestSeedLists ./network/`: başlangıç listesinin biçimi.
- CI `kurulum` işi: temiz bir Ubuntu'da "Katılmak" komutları, servis dosyaları ve nginx yapılandırması.
- Elle yapılan prova (2026-12-26, WSL): iki düğüm, gezgin ve nginx yalnızca `127.0.0.1`'de. Kullanıcı düzeyinde systemd kullanıldı; `ProtectSystem` gibi dosya sistemi kısıtları, `/usr/local` kurulumu ve gerçek ağ bu provada yoktu.
