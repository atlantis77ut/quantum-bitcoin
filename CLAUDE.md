# KuantBTC (eski adıyla Quantum Bitcoin, Q-BTC)

Go ile yazılmış, ML-DSA-65 (liboqs, cgo) imzalı, PoW tabanlı Layer-1 prototipi. Depolama LevelDB.

- `core/` blok, zincir ve bakiye defteri · `crypto/` kuantuma dayanıklı anahtarlar, hesap kimliği · `address/` adres metni · `payuri/` ödeme bağlantısı · `apitx/` işlemin API görünümü · `network/` HTTP API ve P2P · `main.go` düğüm girişi · `wallet/` ve `cmd/qbtc-wallet/` komut satırı cüzdanı ([docs/CUZDAN.md](docs/CUZDAN.md)) · `explorer/` ve `cmd/qbtc-explorer/` salt-okunur blok gezgini ([docs/GEZGIN.md](docs/GEZGIN.md)) · `pool/`, `cmd/qbtc-pool/`, `cmd/qbtc-miner/` ve `workapi/` madencilik havuzu, kazıcısı ve düğümün kazım arayüzünün biçimi ([docs/HAVUZ.md](docs/HAVUZ.md))
- Derleme `liboqs`'un `/usr/local` altında kurulu olmasını gerektirir (cgo).
- Doküman ve yorumlar Türkçe; kod, tanımlayıcılar ve commit mesajları İngilizce. İstisna (kullanıcı kararı 2026-12-26): `README.en.md`, `README.md`'nin İngilizce karşılığıdır; Türkçe sürüm esastır ve `README.md` değişince o da güncellenir.
- Proje "KuantBTC" olarak yeniden adlandırılacak (kullanıcı kararları 2026-11-22 ve 2026-12-04): görünen yazım KuantBTC, ticker ve tutar birimi KUANTBTC (kullanıcı kararı 2026-12-25; önceki KUANT, başka bir kripto projesi ve Çin'de sınıf 36 tescilli bir marka kullandığı için bırakıldı; adres önekleri `kuant`/`tkuant`/`rkuant` değişmedi), uzlaşma alan ayırıcı dizeleri `QBTC-` önekiyle kalır. Görünen ad ve birim adı değişti (claude/kuantbtc-rename); genesis mesajları, API alan adları (`*_qbtc`), ikili `qbtc`, modül, ortam değişkenleri ve dosya adları bilerek aynı kaldı. Lansman tarihi sabit değil: proje tamamlanınca.

## Proje kuralları

- Uzlaşma (consensus) kodu kritiktir: `core/` veya `network/p2p.go`'da blok/işlem doğrulama, bakiye, ödül, zorluk ve imza mantığına dokunan her değişiklik test ile gelir ve commit'ten önce `guvenlik-denetimi` ajanından geçer.
- Para miktarları `int64` birimdir; negatif/sıfır tutar, taşma ve aynı blokta çift harcama her zaman test edilir.
- Diske yazılan durum güncellemeleri LevelDB batch ile atomik yapılır.
- Ağdan gelen hiçbir bloğa veya işleme doğrulamadan güvenilmez.

## Mainnet öncesi kararlar ve açık kalanlar

Ayrıntılar, gerekçeler, kapatılan PR'lar ve her maddenin "Kalanlar"ı: [docs/MAINNET-ONCESI.md](docs/MAINNET-ONCESI.md). `core/`, `network/`, uzlaşma, arz, zorluk, zaman, mempool ya da P2P'ye dokunmadan önce o dosyayı oku. Yeni kapatılan işler ve kalanlar oraya yazılır, buraya değil; buraya yalnızca yeni dondurulmuş kararın tek satırı eklenir.

Dondurulmuş uzlaşma kararları (kullanıcı, `devils-advocate` sonrası; değiştirmek kullanıcı kararı ister):
- Premine yok; genesis sıfır değerli coinbase + mesaj. Mainnet genesis'i şimdi sabitlenmez (`MainnetParams` genesis'i boş, düğüm mainnet'i reddeder); lansmanda öngörülemez mesajla üretilir.
- Emisyon (core/emission.go): 5 KUANTBTC ilk ödül, 2.100.000 blokta yarılanma, 0,1 KUANTBTC/blok kuyruk, ilk 20.000 blok doğrusal rampa; iletişimde "tavan"/"21M max supply" denmez. Değerler `TargetSpacing`'den türetilir.
- Blok süresi 60 sn (ölçüm ≤1–2 sn ise lansmandan önce 30 sn), zincir ortasında değişmez.
- PoW: Autolykos v2 (Ergo'nun fonksiyonu), zincire özgü sabitlerle (karar 2026-11-29): hazır kazıcılar ve NiceHash pazarı çalışmaz, bu bir güvenlik önlemi diye sunulmaz. Tablo boyu N sabit 2^26'dır (2 GiB; büyüme yok, ASIC/FPGA'ya karşı önlem diye sunulmaz, "hard fork ile artırılır" vaadi verilmez) ve tablo tohumu günde bir değişir: yükseklik / (86400 / `TargetSpacing`), test ağlarında kısa dönem (kararlar 2026-12-04). Bağlama (karar 2026-12-04): blok kimliği SHA256d(başlık) kalır, PoW ayrı denetlenir (isabet <= hedef); PoW girdisi ve zincirin M'si `QBTC-POW-MSG-v1` ve `QBTC-POW-M-v1` etiketli SHA256'dan türetilir; denetim sırası kimlik → bits → yükseklik → zaman → PoW; PoW'dan önce dönen hiçbir ret durum değiştirmez (ret önbelleği, senkronizasyon tetikleme). Düğüm Autolykos v2 ile doğrular; işlemciyle (tablosuz) ve GPU ile (`-mine-gpu`, tablo dönem değişince yeniden kurulur) kazar (madde 7, A2b ve B); başlık 96 bayttır.
- Zaman: FTL 300 sn mutlak, MTP penceresi 11, yalnızca yerel saat.
- Zincir seçimi: saf en çok birikmiş iş, reorg derinliğine uzlaşma sınırı yok, eşit işte ilk görülen kalır; derin reorg alarmı ~2 saat (`TargetSpacing`'den), kalıcı, yalnızca `-clear-reorg-alarm` temizler.
- Coinbase olgunluğu 240 blok, ertelenmiş ödeme.
- Adres (karar 2026-12-24): zincirde sağlamasız hesap kimliği (`01` ‖ SHA-256(field("QBTC-ADDR-v1") ‖ açık anahtar), 66 küçük harf hex; ilk bayt tür), insanlara Bech32m metni (`kuant`/`tkuant`/`rkuant`); sağlama ve ağ öneki uzlaşmada değildir, API, cüzdan ve `-mine` yalnızca kendi ağının adresini kabul eder, `core/` `address` paketini kullanmaz.
- Ödeme etiketi (karar 2026-12-24): işlemlerde not (memo) ya da ödeme etiketi yoktur, yatırımlar müşteri başına hesapla ayrılır; lansmana kadar bir entegratör isterse yalnızca "etiket zorunlu hesap türü" biçimiyle yeniden görüşülür.
- Ödeme bağlantısı (kararlar 2026-12-25): `kuantbtc:<adres>[?amount=<tutar>]`, bütün ağlarda tek şema, ağ adresin önekinden; not, etiket ve istek kimliği parametresi yoktur, tanınmayan parametre bağlantıyı geçersiz kılar, yalnızca `opt-` önekliler yok sayılır; betik (`send -yes`) bağlantıyı ancak beklediği `-to` ve `-amount` ile öder; uzlaşmada değildir (`payuri/`, `core/` kullanamaz). Biçim deneyseldir ve mainnet'te kapalıdır: marka vekili görüşü ve telefonda (Android, iOS) sınama olmadan açılmaz, açıldığı an donar.
- İşlem süresi: `ExpiryHeight` zorunlu (>= 1), kapsayıcı, coinbase'de 0; uzlaşmada azami ufuk yok (politika mempool/cüzdanda).
- Zorluk: her blokta ASERT (aserti3-2d), yarı ömür 2 saat, çapa 1. blok, hedef yalnızca ebeveyne bağlı; ağ başına `PowLimitBits` tabanı, mainnet başlangıç hedefi ve tabanı lansmanda, hedef cinsinden taban = min(başlangıç · 2^16, 0x1d00ffff ≈ 2^224); referans donanım ölçülmüş açık kaynak GPU kazıcısı (ASIC değil). Tavan SHA256d işine göre seçildi ve Autolykos için şimdi dondurulmaz (karar 2026-12-04): çekirdek hızlandırılıp 4 GB'tan büyük bir kartta da ölçüldükten sonra, en hızlı kartta taban bloğu ağ yayılımından belirgin uzun sürecek ve lansman kartıyla başlangıç/taban oranı en az 2^4 olacak biçimde seçilir; ölçütler çelişirse kullanıcı karar verir (madde 7).
- Düğüm politikaları (uzlaşma kuralı değil): `MinChainWork`, mempool kuralları, yan blok saklama sınırları, eş kotaları.

Sırayla kalan önkoşullar ve açıklar (her biri ayrı PR, test + `guvenlik-denetimi` ile; yukarıda kararı verilmemiş bir uzlaşma seçimi çıkarsa uygulamadan önce `devils-advocate` ile sına ve kullanıcıya sor). Madde 1–5 kapandı, kalanları docs dosyasında:
1. Zorluk tabanı, en az zincir işi, başlık ön-senkronizasyonu, iş/zaman onay göstergesi.
2. Senkronizasyon (eş keşfi yok).
3. Zorluk ayarlaması (yapılandırılmış eş erteleme başına bir tam başlık doğrulaması harcatabilir; selfish mining/%51 iletişim notu: [docs/GUVENLIK-VARSAYIMLARI.md](docs/GUVENLIK-VARSAYIMLARI.md)).
4. Kilitsiz kazım.
5. Eş başına kotalar ve korunan gruplara ayrılmış yuvalar (eş kimliği/puanlama yok).
6. Mainnet genesis'i lansmanda üretilip `MainnetParams`'a ve bağımsız test vektörüne eklenecek. Lansman kontrol listesi: (a) lansmandan önce açık kaynak, KuantBTC başlığında ölçülmüş GPU ve çok çekirdekli CPU kazıcısı yayımlanır; başlatıcı genesis'i ve 1.–2. bloğu yalnızca GPU kazıcısıyla ve aynı donanımla kazar, yeniden üretilebilir hashrate'ini kamuya açıklar; başlangıç hedefi `BitsForHashrate` ile bu hashrate'ten, taban hedef cinsinden min(başlangıç · 2^16, 0x1d00ffff ≈ 2^224) seçilir; (b) T_g ≥ genesis mesajındaki Bitcoin bloğunun zamanı (t_b), T_g − t_b ≤ 3600 sn (bayat blok ön-taahhüdü; yükleyici, betik ve kazım aracı) ve yayın anı − T_g ≤ birkaç dakika (1. blok T_g+1'e damgalanabilir; boşluk 3. bloktan itibaren 2^(boşluk/2 sa) kat kolaylaşma ve ~boşluk/60 hızlı blok verir), bağımsız test vektörü bu şartları da sabitler.
7. PoW geçişi (Autolykos v2, kendi sabitleri). Kapananlar: PoW fonksiyonu ve vektörler, GPU çekirdeği, N ve tohum kararları, bağlama tasarımı, A1 (parametreler, PoW girdisi, tohum, M, vektörler; uzlaşmaya bağlı değil), A2a (SHA256d davranışını koruyan yeniden düzenleme: denetim sırası, tek PoW giriş noktası `checkPoW`, ret önbelleği ve yetim kuralları, saldırı testleri; yükseklik alanı kuralı etkin, uç beklemesinde ebeveyni bilinmeyen başlık yalnızca iş taşıyorsa senkronizasyon tetikler), A2b (algoritma değişimi: `checkPoW` isabeti Autolykos v2'den alır, tablosuz işlemci kazımı, yeniden kazılmış testnet/regtest genesis'leri ve vektörler, şema 14; GPU'ya bağlı kipler bağlanana kadar reddedilir), B (GPU bağlama: `gpu.Open` tabloyu kurar ve dönem değişince yeniden kurar, eski SHA256d çekirdeği kaldırıldı, ölçüm raporu tablo boyunu taşır ve lansman aracı mainnet'in tablo boyuyla yapılmamış ölçümü reddeder), C (lansman araçları ve bağımsız vektör betiği: araç tabloyu kurmadan önce boyunu, aramanın hedeften hesaplanan beklenen süresini söyler ve tavana kırpılmış başlangıç hedefini uyarır; koruma ve lansman betiği isabeti blok kimliğinden ayrı gösterir; kazıcı yüzü üç ağın parametreleriyle bağımsız betiğin vektörlerine karşı sınanır; gerçek çekirdek için `scripts/autolykos_cl.py --zincir` eklendi, CI'da regtest'le koşar, mainnet tablo boyunda yalnızca bir kez elle koştu; yeni lansman şartı yok), D (dokümanlar Autolykos v2'ye göre güncellendi). Geçiş tamamlandı. Geçişi beklemeyenler: 4 GB'tan büyük bir kartta ve ticari kazıcıya karşı ölçüm, ardından taban tavanı kararı. Şartlar docs dosyasında.
8. Komut satırı cüzdanı (kullanıcı kararları 2026-12-24; ayrıntı [docs/CUZDAN.md](docs/CUZDAN.md)): yalnızca testnet/regtest cüzdanı açar; mainnet kilidi (`wallet.CheckNetwork`) lansman sürümünde kalkar ve o an yedek kodu, anahtar türetme (`QBTC-WALLET-KEY-v1`, bağımsız vektörler) ve dosya biçimi donar, o zamana kadar düzeltilebilir. Adres biçimi kapandı (karar 2026-12-24, yukarıda; cüzdan dosyası sürüm 2). Not ve ödeme etiketi kapandı (karar 2026-12-24, yukarıda: eklenmez). Ödeme bağlantısı kapandı (kararlar 2026-12-25, yukarıda; deneysel: `payuri.CheckNetwork` mainnet'i reddeder ve cüzdanın mainnet kilidinden ayrı açılır). Çift ödemeye karşı koruma kapandı (kararlar 2026-12-24): geçmiş dosyası kapatılan her ödemeyi saklar, cüzdan yalnızca kendi nonce sayacıyla imzalar (düğümle fark yalnızca `pending -reconcile` ile, onayla kapanır), aynı alıcıya aynı tutar açık istek ister, betikler `send -id` kullanır; çıkış kodları betik arayüzüdür, var olanların anlamı değişmez (7 eklendi). Kimliksiz ödeme, o alıcıya o tutardaki kimlikli istekleri yalnızca etkileşimli `review` ile "gözden geçirildi" diye işaretlenene kadar durdurur (`-yes` ile 7, etkileşimli kullanımda "yinele" sorusu); işaret insanın beyanıdır, kimlik bağlama yoktur (karar 2026-12-25). Açık: `kuant` önekinin SLIP-0173 kaydı, "KuantBTC"/"KUANTBTC" için marka vekili görüşü, ödeme bağlantısının telefonda sınanması (son ikisi bağlantının mainnet'e açılma şartıdır).

Teknik borç (ayrıntı docs dosyasında): ceza ve hız sınırı adres grubuna bağlı.

Not: şema sürümü değiştiğinde (şu an "15") eski veri dizinleri açılmaz; silinip yeniden başlatılmalı.

<!-- model-routing:start -->
## Çalışma düzeni: model ve alt ajan yönlendirmesi

Ana oturumun modeli ve effort'u göreve göre aşağıdaki tablodan seçilir; Opus danışmandır (`advisorModel`). Ana bağlamı sade tut: ham arama sonuçları, uzun test çıktıları ve büyük dosyalar ana bağlama girmez.

**Model ve effort seçimi (her yeni işin başında, ilk araç çağrısından önce):**

| Kademe | İş türü | Model / effort |
|---|---|---|
| K3 | Uzlaşma kuralı tasarımı/değişikliği, kriptografi/imza, para/bakiye/ödül, genesis/lansman kararı, `devils-advocate` gerektiren karar, iki denemede çözülemeyen hata | Fable 5.2 / max |
| K2 | `core/` veya `network/` içinde özellik ya da hata düzeltmesi (test + `guvenlik-denetimi` gerektiren), çok dosyalı tasarım | Opus 5.5 / high |
| K1 | Uzlaşma dışı kod: API, CLI, CI, refactor, test ekleme | Sonnet 5.5 / medium |
| K0 | Soru-cevap, doküman, commit/PR, tek dosyalık küçük düzenleme, arama | Sonnet 5.5 / low |

1. İşin kademesini belirle (şüphede üst kademe). Oturumun modelini ve effort'unu `get_session` ("self") ile oku.
2. Oturum kendi modelini/effort'unu değiştiremez; geçişi kullanıcı model menüsünden yapar. Bu yüzden:
   - Oturum gerekenin **altındaysa** (K3/K2 işinde daha zayıf model ya da daha düşük effort): işe başlama, tek satırla "Bu iş K<n>: <model> / <effort> seç" yaz ve dur.
   - **Üstündeyse**: işe devam et, ilk mesajda tek satırla daha ucuz ayarı öner.
   - Eşitse bir şey yazma.
3. Model/effort geçişini iş ortasında isteme: geçiş prompt önbelleğini (araç, system ve mesaj öneki) geçersiz kılar. Yalnızca iş başında ya da iki iş arasında.
4. Alt ajanlar ve başlatılan oturumlar için bu tablo açık talimattır: `Agent` çağrısında `model`/`effort`, `start_session`'da model ve effort tablodaki kademeye göre verilir. Ajan dosyasında sabit model varsa (`kod-arama`, `test-kosucu` Haiku; `guvenlik-denetimi` Opus) o kalır, effort'u tablo belirler.

**Opus'a danış (advisor):**
- Çok adımlı bir işe başlamadan önce planı danış ve plan onaylanmadan uygulamaya geçme. Planı doğru kurmak en değerli danışmadır; yanlış plan sonraki her adımı boşa çıkarır.
- Aynı hata iki denemede çözülmediyse veya hatanın nedeni belirsizse.
- İşi bitti ilan etmeden önce son kontrol için.

**Alt ajanlara devret:**
- `kod-arama` (Haiku): "X nerede tanımlı / nereden çağrılıyor / hangi dosyalar Y'yi kullanıyor" türü her arama. Ana oturumda geniş Grep/Glob taraması yapma; tek bir bilinen dosyayı okumak serbest.
- `test-kosucu` (Haiku): kod değişikliğinden sonra derleme, test ve lint. Başarısız test olursa teşhisi ana oturum yapar, gerekirse Opus'a danışır.
- `guvenlik-denetimi` (Opus, salt-okunur): para/bakiye, kimlik doğrulama, kriptografi, ağdan gelen veri veya uzlaşma mantığına dokunan her değişiklikten sonra ve her commit/PR'dan önce. Kodu yazan oturum kendi kodunu denetlemiş sayılmaz. ENGELLEYİCİ karar varsa commit etme.
- `devils-advocate` (Opus, salt-okunur): uzlaşma kuralı, arz/ödül, genesis, mainnet tarihi gibi geri dönüşü zor kararlardan önce kararın aleyhine en güçlü argümanı kurar.

**Alt ajan çıktısı:** Alt ajanlar yalnızca `dosya:satır — tek cümle` biçiminde yapılandırılmış sonuç döndürür; kod bloğu döndürmez. Ana oturum bu sonuçları özetleyip yeniden yapıştırmaz, gereken satırı kendisi okur.

**Bağımsız işler:** Birbirinden bağımsız aramaları veya denetimleri paralel başlat.
## Talimat dosyası ile kod çeliştiğinde

Talimat dosyaları (CLAUDE.md, AGENTS.md) ile mevcut kod bir kodlama geleneğinde (isimlendirme, loglama, kütüphane seçimi, dosya yapısı, hata yönetimi, test stili) çelişirse mevcut kodu esas al, çelişkiyi bana tek satırla bildir ve talimat dosyasını güncellemeyi öner.
İstisna: Bir kural mevcut kodun yanlış olduğunu ve düzeltilmesi gerektiğini açıkça söylüyorsa (güvenlik, para/bakiye mantığı, uzlaşma, DORA kuralları), o kural geçerlidir; kodu ona göre düzelt.
<!-- model-routing:end -->
