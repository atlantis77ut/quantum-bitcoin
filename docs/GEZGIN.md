# Blok gezgini (qbtc-explorer)

Salt-okunur blok gezgini: bir düğümün HTTP API'sini okur ve zinciri HTML sayfaları olarak sunar. Anahtar tutmaz, işlem göndermez, düğümün durumunu değiştirmez. Uzlaşma dışıdır; `core/` bu paketi kullanmaz.

## Kararlar (kullanıcı, 2026-12-26)

| Konu | Karar | Bırakılan seçenekler ve nedeni |
|---|---|---|
| Biçim | Düğümden ayrı ikili: `cmd/qbtc-explorer`, kitaplığı `explorer/` | Düğümün içinde bayrak: dışarıya açık HTML yüzeyi düğüm sürecine girerdi. Statik ön yüz: düğüm API'si herkese açılmak ve CORS eklenmek zorunda kalırdı, ortak önbellek olmazdı |
| Sayfalar | Son bloklar, blok, işlem, hesap ve geçmişi, arama, ağ durumu | Hesapsız ya da yalnızca çekirdek sayfalar |
| Düğüm API'si | Yeni uç eklenmez | Tek işlem sorgusu ya da havuz listesi: bekleyen işlem görünürdü, ama `network/api.go` değişirdi |
| Dil | Türkçe | İki dil ya da yalnızca İngilizce; İngilizce sonradan eklenebilir |

Yeni bağımlılık yoktur: yalnızca Go standart kütüphanesi ve deponun kendi paketleri (`core`, `address`, `apitx`).

## Çalıştırma

Derleme düğümle aynı gereksinimleri ister (liboqs; [README](../README.md), "Derleme").

```bash
go build -o qbtc-explorer ./cmd/qbtc-explorer
./qbtc-explorer -network testnet
```

| Seçenek | Varsayılan | Anlamı |
|---|---|---|
| `-network` | `testnet` | `testnet` ya da `regtest`; mainnet genesis'i olmadığı için reddedilir |
| `-node` | `http://127.0.0.1:9001` | Okunacak düğümün API'si |
| `-listen` | `127.0.0.1:8080` | Gezginin dinlediği adres |
| `-allow-insecure-http` | kapalı | Başka bilgisayardaki düğüme şifresiz http ile bağlanır |

Çıkış kodları: 0 durduruldu (SIGINT, SIGTERM); 1 düğüm başka bir ağda ya da adres dinlenemedi; 2 kullanım hatası. Düğüm kapalıysa gezgin yine açılır ve düğüm gelene kadar 502 verir.

## Sayfalar

| Yol | İçerik | Okuduğu uçlar |
|---|---|---|
| `/` | Özet ve son 10 blok | `/mininginfo`, `/headers` |
| `/blocks[?before=<yükseklik>]` | Blok listesi, sayfada 25 | `/headers` |
| `/block/<yükseklik ya da özet>[?offset=]` | Başlık ve işlemler, sayfada 25; genesis'te mesaj (ağ parametrelerinden) | `/block` |
| `/tx/<kimlik>` | Ana zincirdeki işlem | `/transaction` |
| `/address/<adres>[?before=]` | Bakiye, bekleyen toplamlar, geçmiş | `/balance`, `/history` |
| `/status` | Yükseklik, zorluk, hedefler, tahmini hashrate, blok süresi | `/mininginfo` |
| `/search?q=` | Türüne göre sayfasına yönlendirir | `/header`, `/transaction` |

- **Bekleyen işlemler görünmez.** Yeni gönderilen işlem bir bloğa girene kadar bulunamaz; sayfa bunu söyler. Hesap sayfası yalnızca bekleyen toplamları gösterir.
- Blok listesinde işlem sayısı yoktur: `/headers` onu vermez ve her satır için bloğu okumak düğümün istek sınırını tüketirdi.
- Düğümün alarmları (derin reorg, eksik veri, senkronize değil, daha çok işli zincirin gerisinde) her sayfada uyarı olarak görünür. Alarm durumu okunamazsa sayfa bunu da söyler.

## Düğüme güven

Gezgin zinciri doğrulamaz: bir bloğun ana zincirde olup olmadığı, bakiyeler, onay sayıları ve ağ durumu bağlı olduğu düğümün sözüdür. Her sayfanın altında bu yazar. Yalan söyleyen bir düğüme karşı koruma yoktur; gezgin kendi işlettiğiniz düğüme bağlanmalıdır.

Yaptığı denetimler bozuk ya da yanlış yanıtı sayfaya koymamak içindir:

- Düğümün genesis'i gezginin ağınınki olmalıdır; dakikada bir yeniden bakılır. Başka ağın düğümünden hiçbir şey gösterilmez.
- Başlığın özeti ve işlemin kimliği içerikten yeniden hesaplanır; yanıt sorulan bloğa, işleme ya da adrese ait olmalıdır. İş ispatı, imza ve Merkle kökü denetlenmez.
- Adresler gezginin ağının adresi olmalıdır; başka ağın adresi ve hesap kimliği kabul edilmez.
- Eksi tutar, sırasız kayıt, eksik alan (alarm, bakiye, tutar, yükseklik) ve çok büyük yanıt (blokta 512 KiB, ötekilerde 64 KiB üstü) reddedilir (502).

Düğümden gelen her metin `html/template` ile kaçışlanır. Düğümün hata metni ziyaretçiye gösterilmez, günlüğe yazılır. Gezgin ziyaretçinin aradığı adresi ya da kimliği günlüğe kendisi yazmaz; düğümün hata metni ise (temizlenmiş, en çok 200 karakter) girer. Günlüğe okuma başına en çok bir satır yazılır; bütçe dolduğu için reddedilen istekler yazılmaz.

## Sınırlar ve düğümün istek bütçesi

Düğüm istemci IP'si başına saniyede 10 jeton, en çok 20 ani jeton verir ve önbelleğinde olmayan bir bloğu okutan istekten 6 jeton alır. Bütün ziyaretçiler düğüme gezginin IP'sinden gider. Bu yüzden gezginin kendi bütçesi vardır:

| Bütçe | Hız | Ani | Kullanan |
|---|---|---|---|
| Uç | 2/sn | 4 | genesis denetimi, ağ durumu, son bloklar |
| Sayfa | 6/sn | 14 | blok ve işlem (6 jeton), başlık, bakiye, geçmiş (1 jeton) |

Toplam 8/sn ve 18 ani jetondur; kalan pay aynı bilgisayardaki cüzdan gibi istemcilerindir. Sırası 3 saniyeden geç gelecek istek beklemeden 503 alır. Uç bütçesi ayrıdır ve ana sayfa ile durum sayfası eşzamanlı istek sınırının dışındadır: öteki sayfalara gelen istek seli onları kapatmaz. Bağlantı sayısını tüketen bir sele karşı bu koruma yetmez (aşağıda, "Dışarıya açma").

Önbellek en çok 512 kayıttır; uç 5, sayfalar 10 saniye saklanır ve aynı anda gelen aynı istekler tek okumayı paylaşır. Blok özetiyle okunsa da süresiz saklanmaz: onay sayısı ve bloğun ana zincirde olup olmadığı değişir. Onay sayısı bu yüzden birkaç saniye eski olabilir.

HTTP tarafında: yalnızca GET ve HEAD, istek başlığı 8 KiB, sorgu 512 bayt, ana sayfa ve durum dışındaki sayfalarda aynı anda 256 istek, sayfa başına toplam 15 saniye. Sayfalarda betik ve çerez yoktur; içerik kuralı (CSP) betiği ve başka siteye gömülmeyi yasaklar.

## Dışarıya açma

Gezgin varsayılan olarak yalnızca bu bilgisayarı dinler. İnternete açmak için önüne TLS sonlandıran bir ters vekil sunucu konmalıdır:

- **Ziyaretçi başına istek sınırı vekilin işidir.** Gezgin bütçeyi ziyaretçiler arasında paylaştırmaz ve `X-Forwarded-For` başlığına bakmaz: sınır konmazsa tek bir ziyaretçi ana sayfa ve ağ durumu dışındaki sayfaları ötekiler için 503'e düşürebilir. Bağlantı sayısı sınırı da vekilde konur (nginx başlığı tamamlanmamış bağlantıyı saymaz; [TESTNET.md](TESTNET.md)).
- Düğümün API kapısı dışarıya kapalı kalabilir; düğümün varsayılanı yalnızca bu bilgisayarı dinler (`-api 127.0.0.1:9001`).
- Başarılı sayfalar `Cache-Control: public, max-age=5` taşır; vekil bunları önbelleğe alabilir.
- Bu önlemleri taşıyan hazır nginx yapılandırması: [deploy/testnet/nginx-gezgin.conf](../deploy/testnet/nginx-gezgin.conf) ([TESTNET.md](TESTNET.md), "Gezgini açmak"). Sayfa bütçesini kullanan sayfaların (blok, işlem, hesap, arama, blok listesi) ayrı ve daha sıkı bir sınırı vardır: tek ziyaretçi sürekli istekle bütçenin en çok üçte ikisini harcayabilir. Bütçe ya da sınır değişirse `TestVisitorLimitFitsBudget` ikisini karşılaştırır.

## Sınama

- `go test ./explorer/ ./cmd/qbtc-explorer/`: sayfalar düğümün gerçek API'si ve regtest zinciriyle; düğüm yanıtlarının her alanı tek tek bozularak (betik metni, eksi sayı, int64'ü aşan sayı, null); tutarsız, yarım, çok büyük ve gecikmiş yanıtlar; alarmlar; istek selinde düğümün gerçek sınırına takılmama.
- `scripts/gezgin_uctan_uca.py`: derlenmiş düğüm ve gezgin ikilileri regtest'te, gerçek TCP üzerinden. CI'da da koşar.

## Açık kalanlar

- Bekleyen işlemlerin görünmesi (düğüme yeni bir uç ister) ve İngilizce sayfalar: testnet açılışından sonraya bırakıldı, duyurudan önce yeniden görüşülür (kullanıcı kararı 2026-12-26, [TESTNET.md](TESTNET.md)).
- Gezgini insan bir güvenlik uzmanı incelemedi. Yapay zeka incelemesi 2027-01-02'de yapıldı: kodu yazan oturumdan ayrı bir Claude oturumu, kaynak okuyarak ve geçici sınamalarla.
  - **Kapsam:** `explorer/`, `cmd/qbtc-explorer/`, nginx yapılandırması ve servis dosyası; internetten gelen ziyaretçiye ve bozuk ya da kötü niyetli düğüm yanıtına karşı. HTML ve başlık enjeksiyonu, yönlendirme, yol ve sorgu, istek bütçesi, süreler, yanıt boyu ve bellek, günlükler, önbellek, servis yetkileri.
  - **Kapsam dışı:** düğümün kendisi (`core/`, `network/`), işletim sistemi ve nginx'in kendi açıkları, gerçek sunucuda ve gerçek ağda sızma denemesi.
  - **Düzeltilenler:** vekildeki sınır tek ziyaretçinin blok ve işlem sayfalarını herkese kapatmasına yetiyordu; http ile istenen adres nginx günlüğüne IP ile yazılıyordu; kötü niyetli bir düğüm günlüğe yüzlerce KiB'lık satır yazdırabiliyor ve gezgine 1 GiB'tan çok bellek harcatabiliyordu; gezgin süreci gerekmediği halde dışarıya bağlanabiliyordu.
