# Komut satırı cüzdanı (qbtc-wallet)

`qbtc-wallet` anahtarı kullanıcının bilgisayarında tutar, işlemleri orada imzalar ve bir düğümün HTTP API'si üzerinden gönderir. Kod: `cmd/qbtc-wallet/` (komutlar) ve `wallet/` (kitaplık).

> **Durum: yalnızca test ağları.** Bu sürüm yalnızca testnet ve regtest cüzdanı açar; mainnet cüzdanı açmayı reddeder (kullanıcı kararı 2026-12-24). Adres biçimi kararı kapandı (kullanıcı kararları 2026-12-24; aşağıda, "Adres"): adresler ağ öneki ve yazım denetimi taşır; yazımı bozuk ya da başka ağa ait bir adrese cüzdan da düğüm de işlem göndermez. O değişiklikle test ağları sıfırlandı ve cüzdan dosyasının sürümü değişti: önceki sürümün dosyaları açılmaz, cüzdan yedek kodundan yeni bir dosyaya geri getirilir (aşağıda, "Cüzdan dosyası"). Cüzdan bağımsız bir güvenlik incelemesinden geçmedi; değeri olan hiçbir şey için kullanılmamalıdır. Yedek kodu, anahtar türetme ve dosya biçimi lansmana kadar değişebilir; değişirse test cüzdanları yeniden oluşturulur. Çift ödemeye karşı geçmiş dosyası, cüzdanın kendi nonce sayacı, istek kimliği ve uzlaştırma eklendi (kullanıcı kararları 2026-12-24; aşağıda, "Çift ödemeye karşı koruma"): önceki sürümle ödeme yapmış bir cüzdan dosyası, bu sürümle ilk gönderimden önce bir kez uzlaştırılır (`pending -reconcile`).

## Derleme

Düğümle aynı gereksinimler (Linux, Go 1.27.5 ya da sonrası, cgo, liboqs 0.15.0; bkz. [README](../README.md)):

```bash
export PKG_CONFIG_PATH="$(go list -m -f '{{.Dir}}' github.com/open-quantum-safe/liboqs-go)/.config:/usr/local/lib/pkgconfig"
go build -o qbtc-wallet ./cmd/qbtc-wallet
```

Cüzdan Go 1.27'nin `crypto/mldsa` paketiyle imzalar; liboqs'u, attığı her imzayı düğümün kullandığı gerçeklemeyle doğrulamak için kullanır.

## Komutlar

```bash
./qbtc-wallet new -wallet ~/cuzdan.json -network testnet     # yeni cüzdan; yedek kodunu gösterir ve yeniden yazdırır
./qbtc-wallet address -wallet ~/cuzdan.json                  # adres (dosyadan okur, parola istemez)
./qbtc-wallet address -wallet ~/cuzdan.json -verify          # adres, parolayla açılan ana sırdan türetilerek
./qbtc-wallet backup -wallet ~/cuzdan.json                   # yedek kodunu yeniden gösterir
./qbtc-wallet backup -wallet ~/cuzdan.json -verify           # kâğıttaki kodu yazdırıp cüzdanınkiyle karşılaştırır
./qbtc-wallet restore -wallet ~/yeni.json                    # yedek kodundan geri getirir (yeni dosya, yeni parola)
./qbtc-wallet info -wallet ~/cuzdan.json                     # bakiye, açık işlem, cüzdanın sayacı ve kapattığı son işlem
./qbtc-wallet send -wallet ~/cuzdan.json -to <adres> -amount 12.5
./qbtc-wallet send -wallet ~/cuzdan.json -to <adres> -amount 12.5 -id fatura-17   # betikler: aynı kimlikle ikinci ödeme imzalanmaz
./qbtc-wallet pending -wallet ~/cuzdan.json                  # son işlemin sonucu (kaydı kapatmaz; yeniden sorulabilir)
./qbtc-wallet pending -wallet ~/cuzdan.json -close           # sonucu gösterir, geçmişe yazar ve sonuçlanan işlemin kaydını kapatır
./qbtc-wallet pending -wallet ~/cuzdan.json -id fatura-17    # bir isteğin sonucu (kaydı kapandıktan sonra da)
./qbtc-wallet pending -wallet ~/cuzdan.json -reconcile       # cüzdanın geçmişini düğümün zinciriyle uzlaştırır (onay ister)
```

Cüzdan dosyasını deponun dışında tutun (örneklerde ev dizini): depo dizinindeki bir cüzdan dosyası yanlışlıkla commit edilebilir.

| Komut | Ne yapar | Seçenekler |
|---|---|---|
| `new` | Ana sır üretir, şifreli cüzdan dosyasını yazar, yedek kodunu gösterir ve kâğıttan yeniden yazılmasını ister | `-wallet`, `-network` (testnet, regtest), `-password-file`, `-skip-backup-check` |
| `restore` | Yedek kodunu standart girdiden okur, türeyen adresi gösterir ve yeni bir cüzdan dosyası yazar | `-wallet`, `-password-file` |
| `backup` | Yedek kodunu yeniden gösterir; `-verify` ile kodu göstermez, kâğıttakini okuyup karşılaştırır | `-wallet`, `-password-file`, `-verify` |
| `address` | Adresi standart çıktıya yazar (dosyadan okur, parola istemez); `-verify` ile parolayı alır ve adresi ana sırdan türetir | `-wallet`, `-verify`, `-password-file` (yalnızca `-verify` ile) |
| `info` | Düğümün bildirdiği bakiyeyi, varsa açık işlemin durumunu, cüzdanın sayacını ve kapattığı son işlemi gösterir; sayaç düğümün bildirdiği sıradaki nonce'u tutmuyorsa ya da geçmiş düğümün zincirindeki son işlemleri açıklamıyorsa söyler. Hiçbir şeyi değiştirmez | `-wallet`, `-node`, `-allow-insecure-http` |
| `send` | Alıcı adresini denetler (`-to`: cüzdanın ağının adresi). İstek kimliği başka bir ödeme için kullanılmışsa durur. Önceki işlemin kaydı duruyorsa durumunu gösterir ve durur. Kayıt yoksa isteği geçmişiyle (aynı istek kimliği, aynı alıcıya aynı tutar), sayacını düğümün sıradaki nonce'uyla ve kapattığı son işlemleri düğümün zinciriyle karşılaştırır; engel yoksa özeti gösterir, onay ve parola alır, imzalar ve gönderir. `-id` isteğe kimlik verir; `-repeat-of` daha önce yapılmış bir ödemenin bilerek yinelendiğini söyler | `-wallet`, `-to`, `-amount`, `-fee`, `-lifetime`, `-id`, `-repeat-of`, `-yes`, `-password-file`, `-node`, `-allow-insecure-http` |
| `pending` | Son işlemin sonucunu düğüme sorar ve gösterir; açıksa aynı işlemi yeniden gönderir. Kaydı kapatmaz, sonuç yeniden sorulabilir. `-close` ile, işlem onaylandıysa ya da süresi dolduysa sonucu yazdıktan sonra geçmişe kaydeder ve kaydı kapatır. `-id` ile yalnızca o istek kimliğinin sonucunu söyler (kaydı kapandıktan sonra da). `-reconcile` ile cüzdanın geçmişini düğümün zinciriyle karşılaştırır, farkı gösterir ve onayla geçmişe yazar (`-close` ile birlikte verilmez) | `-wallet`, `-close`, `-id`, `-reconcile`, `-node`, `-allow-insecure-http` |

Tutarlar KUANTBTC olarak, noktayla yazılır (`12.5`, `0.00001`); en çok 8 ondalık hane, virgül ve üstel yazım kabul edilmez. `-node` verilmezse `http://127.0.0.1:9001` (bu bilgisayardaki düğüm) kullanılır.

Parola terminalden yankısız okunur; betiklerde `-password-file` ile tek satırlık bir dosyadan. Parola ve yedek kodu komut satırı seçeneğiyle ya da ortam değişkeniyle alınmaz (süreç listesinde ve kabuk geçmişinde görünürdü). Yedek kodu standart girdiden okunur.

### Çıkış kodları

| Kod | Anlamı |
|---|---|
| 0 | Başarılı. `send`: işlem imzalandı ve düğüm onu havuzuna aldı; **henüz onaylanmadı**, sonucu `pending` söyler. `pending`: cüzdanın kaydı yok (açık işlem yok). `pending -id X`: bu cüzdan dosyası X kimliğiyle işlem imzalamadı. `pending -reconcile`: cüzdanın geçmişi düğümün zinciriyle uyumlu (ya da onayla uyumlu hâle getirildi). `info` kayıt dursa da 0 verir (yalnızca bakar, hiçbir şeyi değiştirmez) |
| 1 | Hata. `send`'de bu çağrıda hiçbir işlem gönderilmedi (özette "evet" ya da "yinele" yazılmadıysa da 1). Şu durumlar da 1 verir ve çözülene kadar cüzdanı imzadan alıkoyar; hata iletisi ne yapılacağını söyler: cüzdanın sayacı düğümün bildirdiği sıradaki nonce'u tutmuyor, geçmiş düğümün zincirindeki son işlemleri açıklamıyor ya da düğüm cüzdanın gerisinde (aşağıda, "Geçmiş dosyası ve cüzdanın sayacı" ve "Son kayıtların izlenmesi"), kayıt ya da geçmiş dosyası okunamıyor, geçmiş dolu, kaydın nonce'u başka bir işlemce harcanmış. Cüzdan dosyasının kilidi başka bir komuttaysa da 1 verir. `pending -id X`: X için "ödendi" de "ödenmedi" de denemiyor: sonuç belirsiz ya da X'in denemeleri sonuçsuz kaldığı hâlde cüzdanın durumu aynı kimlikle yeni bir denemeye engel (aşağıda, "İstek kimliği"). `pending -reconcile`: onay verilmedi ya da cüzdan düğümle hâlâ aynı yerde değil |
| 2 | Kullanım hatası (eksik ya da yazımı bozuk seçenek; yazımı bozuk istek kimliği ve `-repeat-of` dahil) |
| 3 | `send`: **bu çağrıda işlem imzalanmadı**, çünkü önceki işlemin kaydı duruyor (işlem açık ya da sonuçlanmış ama kaydı henüz `pending -close` ile kapatılmamış; düğümle çeliştiği için yeniden açılan kapatılmış kayıt dahil) ya da düğümün havuzunda bu adresten, bu dosyada kaydı olmayan bir işlem bekliyor. `pending`: işlem açık (ya da havuzda kaydı olmayan bir işlem bekliyor; `pending -id X`, X'in denemeleri sonuçsuz kalmış olsa da o durumda 3 verir) |
| 4 | `pending`: işlem **onaylanmış** (ödeme yapıldı). Kayıt durdukça her çağrıda yeniden verilir; `-close` ile kayıt da kapatılır. `pending -id X`: X kimliğinin ödemesi yapılmış (kaydı kapandıktan sonra da). `send -id X`: **X kimliğiyle ödeme zaten yapılmış; bu çağrıda işlem imzalanmadı** |
| 5 | `pending`: işlemin **süresi dolmuş** (ödeme yapılmadı). Kayıt durdukça her çağrıda yeniden verilir; `-close` ile kayıt da kapatılır ve ödeme için `send` yeniden verilir. `pending -id X`: X kimliğinin bütün denemeleri sonuçsuz kalmış (ödeme yapılmadı) **ve** cüzdanın durumu aynı kimlikle yeni bir denemeye engel değil (X'in süresi dolmuş kendi kaydı duruyorsa: o kayıt `-close` ile kapatıldıktan sonra); engel varsa 5 verilmez (1 ya da 3; aşağıda, "İstek kimliği") |
| 6 | `send`: **bu çağrıda işlem imzalandı ve kaydedildi**, ama düğüm onu kabul etmedi ya da yanıtı alınamadı. İşlem son kullanma yüksekliğine kadar geçerlidir ve ağa ulaşmış olabilir: aynı ödemeyi yeniden göndermeyin, `pending` ile izleyin (aynı işlemi yeniden gönderir) |
| 7 | `send`: **istek cüzdanın geçmişiyle çelişiyor; bu çağrıda işlem imzalanmadı** ve aynı komutu yinelemek sonucu değiştirmez. Ya aynı alıcıya aynı tutarda bir ödeme daha önce yapılmış ve yineleme açıkça istenmemiş (`-yes` ile `-repeat-of` verilmemiş ya da gösterdiği işlem o alıcıya o tutarda yapılmış son ödeme değil), ya da istek kimliği daha önce başka bir alıcı ya da tutarla kullanılmış (aşağıda, "Yinelenen ödeme" ve "İstek kimliği") |

`send`'in 3'ü ile 6'sı farklı şeyler söyler: 6'da bu çağrı bir işlem imzaladı; 3'te bu çağrı hiçbir şey imzalamadı. Ama 3'te **duran kayıt istediğiniz ödemenin kendisi olabilir**: yanıtını göremediğiniz ya da yarıda kesilen önceki bir çağrı onu imzalamıştır. Kayıttaki işlem açık ya da onaylanmışsa ve alıcısı ile tutarı istenenle aynıysa `send` bunu ayrıca yazar (`DİKKAT: ...`). Kaydı kapatıp aynı komutu yinelemeden önce `pending`'in gösterdiği işlem kimliğini, alıcıyı ve tutarı kendi isteğinizle karşılaştırın. Betikler her isteğe bir kimlik vermelidir (`send -id`; aşağıda, "İstek kimliği" ve "Betikler için kalıp"): duran kayıt aynı kimlikle imzalandıysa `send` bunu yazar, kimliğin sonucu `pending -id` ile her zaman sorulur ve ödenmiş bir kimlik yeniden gelirse `send` 4 ile biter. Kimlik vermeyen betik için çıkış kodu tek başına bu ayrımı vermez.

5'i yalnızca `pending` verir; 4'ü `pending` ve, istek kimliği verilmişse, `send` verir (kimliksiz `send` hiçbir zaman 4 vermez). Kayıt durdukça sonuç her çağrıda yeniden sorulabilir: `-close` verilmeyen `pending` hiçbir şeyi silmez, zamanlanmış görevde de çalıştırılabilir. Kaydı `pending -close` kapatır (tek ayrıcalık, nonce'u başka bir işlemce harcanmış kaydı kapatan uzlaştırmadır); kapatılan kaydın sonucu geçmiş dosyasında durur: `info` ve `pending` kapatılan son işlemi gösterir, istek kimliği verilmiş bir ödemenin sonucu `pending -id` ile sonradan da sorulur. `pending -close` önce sonucu yazar, sonra sonucu geçmişe kaydeder ve kaydı kapatır: yazım hata verirse ya da geçmiş yazılamazsa kaydı kapatmaz ve 1 verir; çıktı bir dosyaya yönlendirilmişse kapatmadan önce onu diske indirir. Çıktı bir boruya gidiyorsa cüzdan yalnızca boruya yazabildiğini bilir, borunun öteki ucundaki programın sonucu saklayıp saklamadığını bilemez (ör. `tee` dolu diske yazamasa da kayıt kapanır); okuyucusu kapanmış bir boruya yazan komut ise sinyalle sonlandırılır (kabukta 141) ve kayıt durur. Geçerli sonuç, kaydı kapatan `pending -close` çağrısının kendi çıktısı ve çıkış kodudur: daha önce `pending` ile görülen sonuç, o arada başka bir komut kaydı kapatıp yeni bir işlem gönderdiyse başka bir işleme ait olabilir. `-close`'u sonucu gören kişi ya da sonucu kaydeden betik vermelidir. Çıktısı ve çıkış kodu atılan bir `pending -close`'dan sonra sonuç yine öğrenilebilir: kapatılan son işlem `info` ve `pending` çıktısında, istek kimliği verilmiş ödeme `pending -id` ile. Bir `send`'in ardından `pending` 0 veriyorsa (kayıt yok) kaydı başka bir komut kapatmıştır (sonuç "Son kapatılan işlem" satırındadır) ya da biri kayıt dosyasını silmiştir; ikincisinde cüzdan o işlemi bilmez ve işlem onaylanırsa sayacı düğümü tutmaz (uzlaştırma ister).

`send` kaydı hiçbir zaman kapatmaz ve kayıt dururken imzalamaz: yanıtını göremediği komutu yeniden veren kullanıcı, komutu kaç kez verirse versin ikinci bir ödeme değil, öncekinin durumunu görür. Yeni ödeme için önce `pending -close` ile sonuç görülüp kayıt kapatılır. Kayıt kapatıldıktan sonra da cüzdan o ödemeyi hatırlar: onaylanmış bir ödemenin aynısı (aynı alıcı, aynı tutar) yeniden istenirse kendiliğinden imzalamaz (aşağıda, "Yinelenen ödeme").

### Betikler için kalıp

Betik her ödeme isteğine kendi kimliğini verir ve yeniden başladığında aynı kimlikle sürdürür; kimliği her çalıştırmada yeniden üreten betik korunmaz. Aynı cüzdan dosyasını kullanan betikler sırayla çalışmalıdır (aşağıda, "Kilit").

| Komut | Çıkış kodu | Betik ne yapar |
|---|---|---|
| `send -yes -id X ...` | 0 ya da 6 | İşlem imzalandı: `pending -id X -close` ile sonucu izler |
| | 4 | X kimliğiyle ödeme yapılmış: yeniden göndermez |
| | 3 | Bir kayıt duruyor ya da havuzda kayıtsız bir işlem bekliyor. Çıktıda "Kayıttaki işlem bu istek kimliğiyle (X) imzalandı." varsa kayıt bu isteğindir: `pending -id X -close` ile izler. Yoksa kayıt başka bir isteğindir: o isteğin sahibi `pending -close` ile sonuçlandırır (o sonuç X'in değildir), ardından `send -id X` yinelenir |
| | 7 | Durur; insan bakar (aynı komut aynı sonucu verir) |
| | 1 | İşlem gönderilmedi. Geçici nedenlerde (düğüme ulaşılamıyor, kilit başka komutta) sonra yeniden dener; sayaç farkı, okunamayan dosya ve dolu geçmişte insan bakar |
| `pending -id X -close` | 3 | İşlem açık (ya da düğümün havuzunda bu adresten, bu dosyada kaydı olmayan bir işlem bekliyor): bekler, yeniden sorar |
| | 4 | Ödeme yapıldı |
| | 5 | Ödeme yapılmadı (bütün denemeler sonuçsuz) ve cüzdan yeni denemeyi imzalamaya hazır: `send -id X` yeniden verilir |
| | 0 | Bu dosya X kimliğiyle işlem imzalamadı (`send` hiç imzalamamış) |
| | 1 | "Ödendi" de "ödenmedi" de denemiyor: sonuç şimdi söylenemiyor (düğüme ulaşılamıyor, düğüm geride, sonuç belirsiz), ödeme başka bir işlemle yapılmış görünüyor ya da denemeler sonuçsuz kaldığı hâlde cüzdanın durumu yeni denemeye engel (sayaç ya da geçmiş düğümle uyumsuz, geçmiş dolu, başka bir isteğin kaydı duruyor). Betik "ödenmedi" diye kaydetmez; sonra yeniden sorar, yinelenirse insan bakar (ileti ne yapılacağını söyler). Duran kayıt X'in süresi dolmuş işlemiyse `-close` onu bu durumda da kapatmıştır |

Çıktı insan için yazılır; betikler çıkış koduna ve üç sabit satıra dayanır: `İşlem imzalandı. Kimlik: <64 hex>`, `-repeat-of <64 hex>` ve `Kayıttaki işlem bu istek kimliğiyle (X) imzalandı.`. Makinece okunur çıktı (`-json`) yoktur (aşağıda, "Mainnet'ten önce"). Sonucundan emin olmadığınız bir ödemeyi yine de kendiniz doğrulamak isterseniz kendi bakiyenizi `info` ile, alıcının bakiyesini düğümün API'siyle (`/balance?address=<adres>`) denetleyin.

## Yedek kodu (sürüm 1)

Yedek kodu cüzdanın tek gizli değerini, 32 baytlık **ana sırrı** taşır. Kodu bilen parayı harcar; cüzdan dosyası ya da parolası kaybolursa parayı yalnızca bu kod geri getirir. Kod bugünkü tek adresi ve aynı cüzdanın ileride açılacak adreslerini geri getirir (türetme formülü aşağıda sabittir).

```
kuantbtc-yedek-v1 testnet
b687 00a2 8166 f0ab 89d4 7df8
e45b 692e 7820 61f7 0f55 dcb1
8026 aff6 43b2 99f3 7d71 95c1
```

(Bu örnek depodaki herkesçe bilinen sınama vektörüdür; adresi `tkuant1q86u6cl47wzr54ks854elc87jcc50ks7unsh6fge3r3u0wmmy64hj5gvkqf`. Gerçek cüzdan için kullanılmaz.)

- İlk satır etiket ve ağ adıdır ve kodun parçasıdır. Ardından dörder haneli 18 onaltılık grup gelir: ilk 16 grup ana sır, son 2 grup sağlamadır.
- Sağlama: SHA-256(`"QBTC-WALLET-RECOVERY-v1"` ‖ 0x00 ‖ ağ adı ‖ 0x00 ‖ ana sır) özetinin ilk 4 baytı. Ağ adı sağlamanın içindedir: testnet kodu regtest'te (ya da ileride mainnet'te) sağlamayı tutturmaz.
- Okurken büyük-küçük harf önemsizdir. Etiket, ağ adı ve gruplar birbirinden boşlukla ayrılır; aradaki boşluğun türü (boşluk, sekme, satır sonu) ve sayısı önemsizdir, ama gruplar bitişik yazılamaz (hata iletisi bozuk grubu sırasıyla söyleyebilsin diye). Komutlar kodu, tamamlanana ya da koddan sonraki ilk boş satıra kadar okur (baştaki boş satırlar atlanır): kodun satırları arasına boş satır koymayın. Hata iletileri kodu geri basmaz, yalnızca yanlış grupların sırasını söyler; tek istisna `restore`'un düzeltme önerisidir (aşağıda).
- `new`, kodu gösterdikten sonra kâğıttan yeniden yazılmasını ister (üç deneme). Tutmazsa hangi grupların yanlış olduğunu söyler; üç denemede de tutmazsa hata verir ve o adrese para gönderilmemesini söyler (dosya oluşmuştur; kod `backup` ile yeniden görülür, kâğıt `backup -verify` ile denetlenir).
- `restore`, sağlaması tutmayan kod için bir hanesi (bulunamazsa iki hanesi) değiştirilince sağlaması tutan kodları önerir. Öneri kanıt değildir: 32 bitlik sağlama iki haneli aramada yaklaşık on binde bir olasılıkla yanlış bir kodu da geçirir. Kâğıtla karşılaştırılmalı ve `restore`'un gösterdiği adres denetlenmelidir. Öneri, değişen her dört haneli grubun yazılanını ve önerilenini standart hataya yazar (grup başına kodun 16 biti): `restore`'un standart hatasını bir dosyaya yönlendirmeyin.
- Kod kelime listesi (BIP39) değildir; başka cüzdan yazılımlarıyla uyumlu değildir.
- Kod ekranda gösterilir: terminalin geri kaydırma belleğinde ve ekran kaydında kalabilir. Kâğıda yazdıktan sonra terminali kapatın.

## Anahtar türetme (sürüm 1)

```
tohum(sıra) = HMAC-SHA256(anahtar: ana sır, ileti: "QBTC-WALLET-KEY-v1" ‖ 0x00 ‖ ağ adı ‖ 0x00 ‖ sıra)
```

`sıra` 4 baytlık büyük-endian sayıdır. Tohum, ML-DSA-65 anahtar üretiminin 32 baytlık girdisidir (FIPS 204, ξ); hesap kimliği düğümdeki kuralla açık anahtardan türetilir ve adres o kimliğin ağ önekiyle yazımıdır (aşağıda, "Adres"). Bu sürüm yalnızca 0. sırayı kullanır: cüzdanın tek adresi vardır. Formül, ileride açılacak adresler aynı koddan kurtarılsın diye şimdiden sabittir. Ağ adı iletidedir: aynı ana sır her ağda başka bir adres verir.

Bağımsız doğrulama: [scripts/cuzdan_vektor.py](../scripts/cuzdan_vektor.py) Go kodunu çağırmadan (Python standart kitaplığı ve OpenSSL 3.5+ ile) tohumu, yedek kodunu, açık anahtarı, hesap kimliğini ve adresi yeniden hesaplar ve [wallet/testdata/vectors.json](../wallet/testdata/vectors.json) ile karşılaştırır; aynı dosyayı Go testi (`wallet/vectors_test.go`) cüzdanın türettikleriyle karşılaştırır. Var olan bir vektörün değişmesi, eski yedek kodlarının başka adres vermesi demektir. Adres biçimi değişikliğinde (2026-12-24) vektörlerin adresi değişti ve hesap kimliği eklendi; tohum, yedek kodu ve açık anahtar aynı kaldı.

Cüzdan her komuttan önce iki ML-DSA-65 gerçeklemesini de bilinen-yanıt vektörüyle denetler: liboqs'u (düğümün doğrulayıcısı, `crypto.SelfTest`) ve `crypto/mldsa`'yı (cüzdanın imzalayıcısı, `wallet.SelfTest`: tohumdan türeyen açık anahtar ve belirlenimci imza vektörle bayt bayt aynı olmalı, atılan imza liboqs'ta doğrulanmalı). Biri tutmazsa cüzdan çalışmaz.

## Adres

Adres, bir hesabın insanlara gösterilen yazımıdır (kullanıcı kararları 2026-12-24, `devils-advocate` sonrası; kod `address/` ve `crypto/account.go`, karar kaydı [MAINNET-ONCESI.md](MAINNET-ONCESI.md)):

```
hesap kimliği = 0x01 ‖ SHA-256(field("QBTC-ADDR-v1") ‖ açık anahtar)     33 bayt; field(x) = 4 baytlık büyük-endian uzunluk ‖ x
adres         = Bech32m(ağ öneki, hesap kimliği)
```

| Ağ | Önek | Adres | Uzunluk |
|---|---|---|---|
| mainnet | `kuant` | `kuant1q…` | 65 karakter |
| testnet | `tkuant` | `tkuant1q…` | 66 karakter |
| regtest | `rkuant` | `rkuant1q…` | 66 karakter |

- Adres üç parçadır: ağ öneki, ayırıcı `1` ve 59 karakterlik veri; verinin son 6 karakteri sağlamadır. Veri `qpzry9x8gf2tvdw0s3jn54khce6mua7l` alfabesiyle yazılır: karıştırılan `1`, `b`, `i` ve `o` yoktur.
- **Yazım denetimi.** Sağlama (Bech32m, BIP-350) dört karaktere kadar her yanlış yazılmış karakteri yakalar; daha çok hatayı gözden kaçırma olasılığı milyarda birin altındadır. Uzunluk sabittir: eksik ya da fazla karakter ayrıca reddedilir. Hata iletisi nedeni söyler (uzunluk, alfabede olmayan karakter, tutmayan sağlama, başka ağ), ama hangi karakterin yanlış olduğunu söylemez ve düzeltme önermez: yanlış bir öneri parayı başka bir hesaba gönderirdi.
- **Ağ öneki** sağlamanın içindedir: bir ağın adresi başka bir ağda çözülmez. Cüzdan ve düğüm başka ağın adresini, hangi ağa ait olduğunu söyleyerek reddeder.
- **Harf.** Adres küçük harfle yazılır ve gösterilir. Tümü büyük harfle yazılmış adres aynı adrestir ve kabul edilir; büyük ve küçük harfi karıştıran yazım reddedilir.
- **Denetimin yakalamadığı:** doğru yazılmış ama başkasına ait adres (yanlış kopyalanan adres, panodaki adresi değiştiren zararlı yazılım). `send` özeti alıcıyı önekten sonra beşer karakterlik gruplarla da yazar; kaynağıyla karşılaştırın. Gruplu yazım yalnızca gösterim içindir, adres olarak kabul edilmez.
- **Hesap kimliği** hesabın zincirdeki adıdır: işlem gövdesine, imzalanan iletiye ve deftere adres değil bu 33 bayt (66 onaltılık karakter) girer; içinde ağ adı ve sağlama yoktur. Cüzdan onu göstermez ve alıcı olarak kabul etmez; düğümün API'si adres alır ve adres verir (tek istisna hafif istemcinin okuduğu `/merkleproof` gövdesidir; cüzdanın bekleyen işlem kaydı da işlemi zincirdeki biçimiyle saklar). Aynı hesabın her ağdaki adresi başka yazılır, ama cüzdan zaten her ağda başka bir anahtar türetir.
- **Tür baytı.** Kimliğin ilk baytı hesabın nasıl harcandığını söyler; bugün tek tür vardır (`01`: ML-DSA-65 açık anahtarının özeti). Başka bir imza şeması ya da çoklu imza yeni bir tür baytıyla gelir (uzlaşma değişikliği); bu sürüm başka tür baytı taşıyan adresi reddeder.
- Adres not (memo) ya da ödeme etiketi taşımaz; işlemde de böyle bir alan yoktur (kullanıcı kararı 2026-12-24, [MAINNET-ONCESI.md](MAINNET-ONCESI.md)).
- Eski biçim (`QBTC` ve 40 onaltılık hane) hiçbir yerde kabul edilmez.

Bağımsız doğrulama: [scripts/adres_vektor.py](../scripts/adres_vektor.py) Go kodunu çağırmadan (yalnızca Python standart kitaplığıyla) hesap kimliğini ve adresi hesaplar, [address/testdata/vectors.json](../address/testdata/vectors.json) dosyasını üretir ve denetler; Go testleri (`address/`, `crypto/`) aynı dosyayı okur. Dosya geçerli adreslerin yanında reddedilmesi gereken yazımları da taşır (bozuk sağlama, başka ağ, eski biçim, yanlış uzunluk, karışık harf).

## Cüzdan dosyası (sürüm 2)

Tek bir JSON nesnesi; ikili alanlar base64:

| Alan | İçerik |
|---|---|
| `format`, `version` | `"qbtc-wallet"`, `2` |
| `network`, `address` | Ağ adı ve adres metni (o ağın adresi, küçük harfle); açık durur (bakiye sorgusu parola istemez) |
| `kdf`, `kdf_params` | `"argon2id"`; `time`, `memory_kib`, `threads`. Yeni dosyalarda 3 geçiş, 256 MiB, 4 iş parçacığı |
| `salt` | 16 bayt rastgele |
| `cipher`, `nonce` | `"xchacha20-poly1305"`, 24 bayt rastgele |
| `ciphertext` | Şifreli ana sır (32 bayt) + 16 baytlık kimlik doğrulama etiketi |

- Şifreleme anahtarı Argon2id(parola, tuz, parametreler) çıktısının 32 baytıdır. Şifreli metin dışındaki alanlar (`"QBTC-WALLET-FILE-v2"` etiketiyle birlikte ağ, adres, KDF adı ve parametreleri, tuz, şifre adı) şifreli ana sırra ek veri olarak bağlanır: biri değiştirilirse dosya açılmaz.
- Anahtar dosyada saklanmaz; her açılışta ana sırdan türetilir ve dosyadaki adresle karşılaştırılır.
- Dosya her okunuşta, parola sorulmadan önce denetlenir: adres alanı dosyanın ağının adresi olmalı (yazım denetimi, ağ öneki) ve küçük harfle yazılmış olmalıdır. Bu, bozulmuş dosyayı yakalar; dosyayı bilerek değiştiren birine karşı koruma değildir (aşağıda).
- **Sürüm 1 dosyalar açılmaz.** Sürüm 1, adres biçimi değişmeden önceki sürümün dosyasıdır (adres alanında eski biçim). Komutlar böyle bir dosyayı parola sormadan, nedenini ve çıkış yolunu söyleyerek reddeder; dosyaya dokunmaz. Anahtar türetme ve yedek kodu değişmedi: cüzdan yedek kodundan `restore` ile yeni bir dosyaya geri getirilir ve aynı anahtarın yeni biçimli adresini alır (test ağları sıfırlandığı için eski bakiyeler yoktur). Yedek kodu elde yoksa onu yalnızca dosyayı yazan eski sürümün `backup` komutu gösterebilir.
- Dosya 0600 izinle ve yalnızca yoksa oluşturulur; var olan bir dosyanın üzerine hiçbir komut yazmaz. Yazıldıktan sonra diskten yeniden okunur ve aynı parolayla açıldığı denetlenir; yedek kodu ancak ondan sonra gösterilir. Dosyayı oluşturan (`new`, `restore`) ve parolayla açan (`backup`, `send`, `address -verify`) komutlar başka kullanıcılara açık izin görürse uyarır; `address`, `info` ve `pending` izinlere bakmaz.
- Dosya önce aynı dizinde `.tmp-` ekli geçici bir adla yazılıp diske indirilir, asıl adını sabit bağla (hard link) alır: yarıda kesilen bir yazım asıl adda yarım dosya bırakmaz (geriye `.tmp-` ekli bir dosya kalabilir; silinebilir). Bu yüzden cüzdan dosyası sabit bağ destekleyen bir dosya sisteminde durmalıdır (FAT/exFAT olmaz). Bekleyen işlem kaydı ve ilk kez yazılan geçmiş dosyası da aynı yolla yazılır; geçmişin sonraki yazımlarında yeni içerik geçici adla yazılıp diske indirilir ve adını değiştirerek eskisinin yerine konur.
- Açarken kabul edilen sınırlar: dosya en çok 16 KiB; Argon2id için 1–16 geçiş, 1–16 iş parçacığı, en çok 1 GiB bellek (hazırlanmış bir dosya açılırken aşırı bellek ya da süre harcatamasın).
- `address` ve `info` adresi dosyadan okur, parolayla doğrulamaz: dosyayı değiştirebilen biri adresi de değiştirebilir. Parola isteyen her komut (`backup`, `send`, `address -verify`) adresi ana sırdan türetip dosyadakiyle karşılaştırır. Adresinizi başkasına vermeden önce `address -verify` ile doğrulayın (yedek kodunu ekrana getirmez).
- Parola kuralı (yalnızca yeni parolaya): en az 12 karakter, yalnızca yazdırılabilir ASCII (İngilizce harf, rakam, noktalama, boşluk). Türkçe harfler klavye düzenine ve terminal kodlamasına göre farklı baytlara dönüşebildiği için kabul edilmez. Dosyayı ele geçiren biri parolayı çevrimdışı ve sınırsız deneyebilir; Argon2id yalnızca her denemeyi pahalılaştırır. Parola gücü ölçülmez.
- Parola değiştirme komutu yoktur: `restore` ile yeni bir dosyaya yeni parolayla geri getirilir (eski dosya eski parolayla açılmaya devam eder; silinmelidir). **Önce eski dosyada `pending` ile açık işlem kalmadığını görün:** bekleyen işlem kaydı ve geçmiş eski dosyanın yanında kalır, yeni dosyaya gelmez (aşağıda, "Kayıt dosyaya bağlıdır"). Yeni dosya, o adresten zincire girmiş ödemeleri uzlaştırmayla öğrenene kadar imzalamaz; istek kimlikleri yeni dosyaya geçmez.

## Gönderim

`send` önce alıcı adresini (`-to`) cüzdanın ağının adresi olarak çözer: yazımı bozuk (sağlaması tutmayan), başka ağa ait ya da adres olmayan bir alıcıyla (hesap kimliğinin kendisi ve eski biçimli adres dahil) düğüme bağlanmadan durur (çıkış kodu 1) ve nedenini söyler. Bundan sonra alıcı, adresin gösterdiği hesaptır; imzadan önce hazırlanan işlemin alıcısı yeniden adrese çevrilir ve verilen adresle karşılaştırılır. Ardından sırasıyla:

1. Cüzdan dosyasının kilidini alır (aşağıda, "Kilit") ve kayıtları okur. İstek kimliği (`-id`) daha önce başka bir alıcı ya da tutarla kullanıldıysa durur (7): kimliği taşıyan işlem kapatılmış da olsa, cüzdanın duran kaydındaki işlem de olsa (kayıt dururken de 3 değil 7 verilir: 3'ü "kayıt bu isteğin" diye okuyan betik, başka tutardaki ödemeyi kendi isteğinin ödemesi sayardı). Cüzdanın önceki işleminin kaydı duruyorsa durumunu düğüme sorar, gösterir ve durur (çıkış kodu 3): işlem açıksa aynı işlemi yeniden gönderir; sonuçlanmışsa (onaylanmış ya da süresi dolmuş) kaydı kapatmaz, `pending -close` ile kapatılmasını ister. Kayıttaki işlem istenenle aynı alıcıya ve aynı tutardaysa (ve süresi dolmamışsa) bunu ayrıca yazar: istenen ödeme büyük olasılıkla o işlemin kendisidir. Kayıt yoksa kapatılmış son kayıtları düğüme yeniden sorar; biri düğümün söylediğiyle çelişiyorsa ve işlemi yeniden izlenebiliyorsa kaydını yeniden açar ve durur (çıkış kodu 3; aşağıda, "Son kayıtların izlenmesi").
2. İsteği geçmişle karşılaştırır. İstek kimliğiyle (`-id`) ödeme yapıldıysa durur (4). Aynı alıcıya aynı tutarda bir ödeme daha önce yapıldıysa yinelemenin açıkça istenmesini bekler: `-yes` ile `-repeat-of` verilmediyse durur (7). Geçmiş doluysa durur (1).
3. Düğümden bakiyeyi, sıradaki nonce'u ve işlem politikasını alır. Düğümün havuzunda bu adresten giden bir işlem bekliyorsa durur (çıkış kodu 3; aşağıda, "Kayıt dosyaya bağlıdır"). Düğümün bildirdiği sıradaki nonce cüzdanın sayacına eşit değilse durur (çıkış kodu 1; aşağıda, "Geçmiş dosyası ve cüzdanın sayacı"). İsteği denetler. Kesinleşme sınırının üstündeki kayıtlarını düğüme sorar; birinin karşılığı düğümün zincirinde yoksa durur (çıkış kodu 1; aşağıda, "Son kayıtların izlenmesi"). Özeti gösterir (alıcı adresi ayrıca önekten sonra beşer karakterlik gruplarla, gözle karşılaştırmak için).
4. "evet" yanıtını (`-yes` verilmediyse; yinelenen ödemede "evet" yerine "yinele") ve parolayı alır; yanıt beklenirken kilidi tutmaz. Özet, onay sorusuyla aynı yere (standart hata) yazılır: standart çıktısı bir dosyaya yönlendirilmiş komutta da kullanıcı neyi onayladığını görür. `-yes` ile özet standart çıktıya yazılır.
5. Kilidi yeniden alır; kayıtlar özet gösterildikten sonra değiştiyse (başka bir komut işlem imzalamış ya da kayıt kapatmış) durur (1). Düğüme yeniden sorar: havuz hâlâ boş, sıradaki nonce hâlâ özetteki nonce, kesinleşme sınırının üstündeki kayıtlar hâlâ düğümün zincirinde, son kullanma yüksekliği, ücret ve bakiye hâlâ kabul aralığında olmalıdır. Biri tutmuyorsa hiçbir şey imzalanmaz: cüzdan gösterdiği özetten başka bir işlem imzalamaz.
6. İşlemi `crypto/mldsa` ile imzalar ve imzayı düğümün kullandığı yolla (liboqs, `VerifyStateless`) doğrular. İki gerçekleme anlaşamazsa hiçbir şey gönderilmez.
7. Bekleyen işlem kaydını diske yazar (`<cüzdan dosyası>.pending.json`), **ardından** işlemi düğüme gönderir. Kayıt yazılamazsa işlem gönderilmez (1). Düğüm işlemi havuzuna aldıysa çıkış kodu 0'dır (onay değildir); kabul etmediyse ya da yanıtı alınamadıysa 6: kayıt durur, `pending` aynı işlemi yeniden gönderir.

Kurallar:

- **Ücret:** `-fee` verilmezse düğümün bildirdiği en az ücret ödenir. Cüzdan yerleşik en az ücretin (0.00001 KUANTBTC) altında imzalamaz, düğüm daha azını bildirse de: öyle bir işlemi öteki düğümler havuzuna almaz. Düğüm yerleşik en az ücretin 100 katından fazlasını isterse cüzdan onu kendiliğinden ödemez; `-fee` ile açıkça verilmesi gerekir. Kullanıcının verdiği ücret bu sınırın üstündeyse özet uyarır.
- **Süre:** her işlemin zorunlu bir son kullanma yüksekliği vardır: düğümün ucu + `-lifetime` blok. Varsayılan yaklaşık 1 gün (60 saniyelik blokla 1440 blok), en az 120 blok, en çok yaklaşık 7 gün (10080 blok).
- **Saat sınırı:** son kullanma yüksekliği düğümün bildirdiği uçtan sayılır. Yalan söyleyen bir düğüm cüzdana çok ileri bir yükseklik imzalatıp işlemi elinde tutabilirdi; bu yüzden yükseklik bu bilgisayarın saatiyle sınırlanır (genesis zamanından bugüne geçen süreden kestirilen yükseklik + en uzun işlem süresi). Aşılırsa işlem imzalanmaz; düğüm ve bilgisayarın saati denetlenmelidir. Sınır, zincirin ilk bloğu genesis damgasından ne kadar sonra kazıldıysa o kadar gevşektir. Bugünkü testnet'in genesis damgası 2026-12-24 00:00 UTC'dir ve genesis aynı gün kazıldı (adres biçimi değişikliğiyle gelen sıfırlama): sınırın payı, zincirin ilk bloğunun bu damgadan ne kadar sonra kazıldığıdır. Yalan söyleyen bir düğüm orada son kullanma yüksekliği gerçek uçtan en uzun işlem süresi (yaklaşık 7 gün) artı bu pay kadar ileride olan bir işlem imzalatabilir. Dürüst düğümler öyle bir işlemi "son kullanma yüksekliği çok ileride" diye havuzuna almaz; cüzdan o yüksekliğe kadar kilitli kalır ve işlem o süre boyunca geçerlidir: bir madenci onu dilediği an bloğa alabilir (kullanıcının onayladığı ödemedir, başka bir ödemeye dönüşmez). Mainnet'te genesis lansman anında üretildiği için sınır sıkıdır.

### Bekleyen işlem kaydı ve tek açık işlem kuralı

Kayıt, cüzdanın imzaladığı ve kaydı henüz kapatılmamış son işlemidir. Ağa hiçbir şey gönderilmeden önce yazılır; işlem sonuçlanıp (onay ya da süre dolumu) kaydı `pending -close` ile kapatılana kadar durur. **Kayıt dururken cüzdan yeni işlem imzalamaz.** Gerekçe: düğümün yanıtı kaybolan bir gönderim "olmadı" sanılıp aynı ödeme yeniden imzalanırsa, ikisi de geçerli iki işlem doğar ve alıcıya iki kez ödenir. Bu kuralla yeniden verilen komut aynı işlemi (aynı imzalı baytları) yeniden gönderir; ikinci bir ödeme doğmaz. Kapatılan kaydın sonucu geçmiş dosyasına yazılır (aşağıda, "Çift ödemeye karşı koruma").

**Kayıt dosyaya bağlıdır.** Kayıt cüzdan dosyasının yanındaki dosyadır (`<cüzdan dosyası>.pending.json`); cüzdana değil, o dosyanın yoluna bağlıdır. Kaydın adı, cüzdan dosyasının komuta verilen yolundan türetilir: cüzdan dosyasını taşır ya da yeniden adlandırırsanız kaydı da aynı dizine ve yeni adla (`<yeni ad>.pending.json`) taşıyın; cüzdana sembolik bağ üzerinden erişmek de başka bir dosya kullanmak gibidir (kayıt bağın yanında aranır). Geçmiş dosyası da böyledir (`<cüzdan dosyası>.history.json`). Aynı cüzdanın başka bir dosyası (yedek kodundan `restore` ile açılan ya da kopyalanan dosya) kaydı ve geçmişi görmez. Öteki dosyanın ödemelerine karşı üç denetim vardır:

- **Havuz.** `send`, kaydı olmayan dosyada düğümün havuzuna bakar: bu adresten giden bir işlem bekliyorsa yeni işlem imzalamaz (çıkış kodu 3); `info` ve `pending` aynı durumu gösterir. Düğümün sözüdür ve yalnızca bağlanılan düğümün havuzunda *bekleyen* işlemi görür.
- **Sayaç.** Öteki dosyanın zincire eklenen ödemesi düğümün sıradaki nonce'unu ilerletir; bu dosyanın sayacı onu tutmaz ve cüzdan imzalamaz (çıkış kodu 1). Uzlaştırma (`pending -reconcile`) o ödemeleri düğümden okur, imzalarını doğrular ve onayla geçmişe aktarır; ardından aynı alıcıya aynı tutarı isteyen komut yinelenen ödeme sayılır ve sorulur.
- **Son kayıtlar.** Sığ bir reorg, öteki dosyanın ödemesini bu dosyanın kapattığı bir işlemin yerine koyabilir: nonce sayısı tutar, içerik tutmaz ve sayaç farkı görülmez. `send` bu yüzden imzadan önce sayacın altındaki kesinleşmemiş kayıtlarını düğüme sorar; birinin karşılığı zincirde yoksa imzalamaz (çıkış kodu 1) ve uzlaştırma ister (aşağıda, "Son kayıtların izlenmesi").

Geriye şu kalır: öteki dosyanın işlemi henüz onaylanmamışsa ve bağlanılan düğümün havuzunda da değilse (ağa hiç ulaşmamış ya da yalnızca başka düğümlerde bekliyor) bu dosya onu göremez ve aynı nonce ile bir işlem imzalayabilir. İki işlem aynı nonce'u taşıdığı için yalnızca biri onaylanır: aynı ödemeyse alıcıya bir kez ödenir, farklı ödemelerse biri yapılmaz ve onu imzalayan dosyada "nonce'u harcanmış işlem" olarak görünür (aşağıda). Yanıtını göremediğiniz bir ödemeyi yine de gönderdiğiniz dosyadan izleyin (`pending`): yalnızca o dosya o işlemi yeniden gönderebilir ve istek kimliğini bilir.

Aynı cüzdan dosyasını kullanan `send` ve `pending` komutları birbirini bekler: kayıtlar cüzdan dosyasının kilidi altında okunur ve değiştirilir (aşağıda, "Kilit"). Kilide uymayan bir programa ya da elle değiştirilen dosyaya karşı ikinci savunma: `pending -close`, sonucunu gösterdiği kaydın yerinde başka bir işlemin kaydını bulursa ona dokunmaz ve hata verir.

`pending` (ve `send`'in ilk adımı) düğüme önce ucunu, sonra işlemi sorar:

| Durum | Koşul | Ne olur |
|---|---|---|
| ONAYLANDI | İşlem düğümün ana zincirinde (en az 1 onay) | `pending`, `send` ve `info` bildirir; `pending -close` sonucu yazar, geçmişe kaydeder ve kaydı kapatır |
| AÇIK | Zincirde değil ve uç, son kullanma yüksekliğini 6 bloktan fazla geçmemiş | Kayıt durur; uç son kullanma yüksekliğinin altındaysa aynı işlem yeniden gönderilir |
| SÜRESİ DOLDU | Zincirde değil ve uç, son kullanma yüksekliğini 6 bloktan fazla geçmiş | Bu ödeme yapılmadı. `pending`, `send` ve `info` bildirir; `pending -close` sonucu yazar, geçmişe kaydeder ve kaydı kapatır |

- Altı blokluk pay (`wallet.ExpiryDepth`): uç son kullanma yüksekliğine vardığında işlem o zincire giremez, ama sığ bir reorg onu son anda içeren bir dalı öne geçirebilir. Cüzdan "ödeme yapılmadı" deyip ikincisini imzaladıktan sonra ilki de onaylanmasın diye süre dolumu, uç son kullanma yüksekliğini altı bloktan fazla geçince (yedinci blokta) ilan edilir.
- **Nonce'u harcanmış işlem.** Süresi dolan ve onaylanmayan işlemin nonce'u harcanmamış olmalıdır. İşlem zincirde görünmüyor ama düğümün bildirdiği sıradaki nonce onu geçmişse cüzdan "ödeme yapılmadı" demez: hata verir (çıkış kodu 1), kaydı yerinde bırakır ve yeni işlem imzalamaz. İki olasılık vardır. (a) İşlem aslında onaylanmıştır ve işlem sorgusunu düğüm değil, araya giren bir sunucu yanıtlıyordur: başka bir düğümle (`-node`) yeniden deneyin. (b) Aynı nonce'la başka bir işlem gönderilmiştir: cüzdanın başka bir kopyası göndermiştir ya da bu işlem, geçmişi eksik bir dosyadan (kopya, `restore`), zincirin gerisinde kalmış bir düğümün bildirdiği eski nonce'la imzalanmıştır. O zaman her düğüm aynı yanıtı verir, işlem hiçbir zaman onaylanmaz ve **kayıt kendiliğinden kapanmaz**: onu uzlaştırma kapatır. `pending -reconcile` nonce'u harcayan işlemi düğümden okur, imzasını doğrular, gösterir ve onayınızla kaydı "çakıştı" sonucuyla kapatır (aşağıda, "Uzlaştırma"); nonce'u harcayan işlem de geçmişe girer, yani aynı ödemeyi öteki kopya yaptıysa yinelenen ödeme denetimi onu görür. Düğümün sıradaki nonce'u havuzunda bekleyen işlemleri de sayar: öteki işlem henüz onaylanmamış, havuzda bekliyor olabilir (`info`: "Havuzda bekleyen: giden" sıfırdan büyüktür); uzlaştırma o işlem sonuçlanana kadar yapılmaz. Kayıt dosyasını elle silmeyin: cüzdan o ödemeyi unutur.
- **Takılan işlem için değiştirme ya da iptal komutu yoktur.** Düğümün reddettiği (ör. ilk gönderimde 400; `send` 6 verir) ya da hiç onaylanmayan bir işlem, süresi dolup altı bloktan fazla geçene kadar cüzdanı kilitli tutar: varsayılan sürede yaklaşık bir gün. Özet bu süreyi gösterir; `-lifetime` ile kısaltılır (en az 120 blok, yaklaşık iki saat). Aynı nonce ile değiştirme/iptal sonraki işlerdendir.
- Son kullanma yüksekliğine 100 bloktan az kala, işlemi elinde tutmayan düğümler yeniden gönderimi reddeder (havuzun kabul marjı); işlemi zaten tutan düğüm "zaten biliyor" yanıtını verir. İkisi de kaydı değiştirmez.
- Kayıt dosyası elle silinirse kilit kalkar ve cüzdan o işlemi unutur: imzalı işlem ve istek kimliği gider, sonuç geçmişe yazılmaz. İşlem hâlâ geçerliyse cüzdan aynı nonce ile yeni bir işlem imzalayabilir (ikisinden yalnızca biri onaylanır). Silinen işlem onaylanırsa cüzdanın sayacı düğümü tutmaz ve ödeme ancak uzlaştırmayla, istek kimliği olmadan geri öğrenilir. Yalnızca işlemin onaylanmayacağından emin olunduğunda ve riski bilerek yapılmalıdır. Bozulan bir kaydı hiçbir komut silmez ve cüzdan o durumda imzalamaz; hata iletisi kaydın yerini ve ne yapılacağını söyler. Test ağı sıfırlanırsa (yeni genesis) eski zincirde imzalanmış işlemin kaydı okunmaz: kayıt genesis'i taşır ve hata, kaydın başka bir zincirde imzalandığını söyler (genesis taşımayan sürüm 2 kaydında imza doğrulanamaz, çünkü imza da genesis'e bağlıdır). O işlem yeni zincirde geçemez, kayıt silinebilir; eski zincirin geçmiş dosyası da okunmaz ve başka bir ada taşınır (aşağıda, "Geçmiş dosyası ve cüzdanın sayacı"). Adres biçimi değişmeden önceki sürümün yazdığı kayıt (sürüm 1, göndereni eski biçimli adres) hiç okunmaz: hata nedeni ve dosyanın yolunu söyler; test ağları o değişiklikle sıfırlandığı için o işlem yeni zincirde geçemez ve dosya elle silinebilir.
- Kayıt (sürüm 3) işlemin tamamını (imzasıyla), ağın genesis özetini ve verildiyse istek kimliğini taşır, gizli veri içermez; her okunuşta biçimi, ağı, genesis'i, imzası, göndereni ve kimliği yeniden doğrulanır. Önceki sürümün kaydı (sürüm 2: genesis ve istek kimliği yok) okunmaya devam eder. İşlem kayıtta zincirdeki biçimiyle durur: gönderen ve alıcı adres metni değil hesap kimliğidir (imza o gövdenin üzerindedir); komutlar alıcıyı adres olarak gösterir.
- Kayıt asıl adında ya hiç yoktur ya da tamdır (geçici adla yazılıp sabit bağla yerine konur): yarıda kesilen bir gönderim okunamayan yarım kayıt bırakıp cüzdanı kilitlemez. Kaydın dizin girdisi diske indirilemezse kayıt geri alınır ve işlem gönderilmez (geri de alınamazsa hata iletisi kaydın yerinde kalmış olabileceğini söyler; `pending` ile bakın).

## Çift ödemeye karşı koruma

Tek açık işlem kuralı, sonucu belli olmayan bir işlem dururken ikincisinin imzalanmasını engeller. Kayıt kapandıktan sonrasını bu bölümdeki parçalar kapatır (kullanıcı kararları 2026-12-24): kapatılan her ödemeyi saklayan geçmiş dosyası, cüzdanın kendi nonce sayacı, kapatılmış son kayıtların düğüme yeniden sorulması, betikler için istek kimliği, yinelenen ödeme denetimi ve cüzdanın bildiği ile düğümün zinciri ayrıştığında uzlaştırma.

**Ne sağlanır.** Bağlanılan düğüm dürüstse (zincirin gerisinde kalmış ya da son blokları, altı bloktan derin olmamak üzere, yeniden düzenlenmiş olsa da) cüzdan aynı ödeme için ikinci bir işlemi yalnızca iki durumda imzalar: (a) önceki işlem zincirde değildir ve uç, son kullanma yüksekliğini altı bloktan fazla geçmiştir (o işlem artık ancak altı bloktan derin bir reorg ile zincire girebilir); (b) insan açıkça istemiştir ("yinele" yanıtı ya da `-repeat-of`). "Aynı ödeme" şudur: aynı istek kimliğini taşıyan istek; iki istekten en az biri kimliksizse aynı alıcıya aynı tutar. Kimlikleri farklı iki istek, alıcı ve tutar aynı olsa da iki ayrı ödemedir. Bir sınır: alıcı ve tutar karşılaştırması yalnızca o alıcıya o tutarda yapılmış en yeni ödemeyledir; en yeni ödeme kimlikliyse (ör. bilerek yinelenmiş bir ödeme) ondan eski kimliksiz bir ödeme, kimlikli yeni bir isteğe sorulmaz (aşağıda, "Yinelenen ödeme").

**Ne sağlanmaz.**

- Yalan söyleyen düğüme karşı koruma değildir (aşağıda, "Düğüme güven").
- Altı bloktan derin bir reorg "süresi doldu" denen işlemi zincire sokabilir. Yerine imzalanan işlem aynı nonce'u taşıyorsa (sayaç ilerlememiştir) ikisinden yalnızca biri onaylanır; araya başka bir ödeme girip o nonce'u harcadıysa ve reorg onu da geri aldıysa, eski işlem ile yerine imzalanan işlemin ikisi de onaylanabilir. Aynı derinlikte bir reorg, kesinleşmiş sayılan (altı bloktan fazla onayla görülmüş) bir kaydın yerine cüzdanın başka bir kopyasının ödemesini de koyabilir; cüzdan o kaydı imzadan önce yeniden sormaz (aşağıda, "Son kayıtların izlenmesi").
- Cüzdanın başka bir dosyasının (kopya, `restore`) henüz onaylanmamış ve bağlanılan düğümün havuzunda da olmayan işlemi görülmez (yukarıda, "Kayıt dosyaya bağlıdır"); istek kimlikleri dosyalar arasında taşınmaz. Bu dosya aynı ödemeyi aynı nonce ile imzalarsa ikisinden yalnızca biri onaylanır; araya bu dosyanın başka bir ödemesi girip o nonce'u harcadıysa, aynı ödeme sonraki nonce ile imzalandıysa ve zincirin son blokları değişip öteki dosyanın işlemini o nonce'a koyduysa ikisi de onaylanabilir. Aynı cüzdanın iki dosyası aynı anda kullanılmamalıdır.
- Elle silinen ya da değiştirilen kayıt ve geçmiş dosyalarına, kimliği her çalıştırmada yeniden üreten betiğe ve aynı ödemeye iki ayrı kimlik veren kullanıma karşı koruma yoktur.

### Geçmiş dosyası ve cüzdanın sayacı

Geçmiş, cüzdan dosyasının yanındaki ikinci kayıt dosyasıdır: `<cüzdan dosyası>.history.json` (biçim `qbtc-wallet-history`, sürüm 1). İlk kayıt kapatılırken ya da ilk uzlaştırmada oluşur; dosya yoksa geçmiş boştur ve sayaç 1'dir. Taşıdıkları: ağ, genesis özeti, hesap kimliği, sayaç (`next_nonce`), kesinleşme sınırı (`settled_nonce`; aşağıda, "Son kayıtların izlenmesi"), kapatılan her işlemin kaydı (`records`) ve cüzdanın kapattığı son 8 işlemin imzalı hâli (`recent`; yeniden göndermek ve kaydı yeniden açmak için). Her kayıt işlemin kimliğini, verildiyse istek kimliğini, alıcıyı (hesap kimliği), tutarı, ücreti, nonce'u, son kullanma yüksekliğini, imza zamanını, sonucu, sonucun yazıldığı andaki ucu ve zamanı ve kaydın kaynağını taşır.

| Sonuç | Anlamı |
|---|---|
| `confirmed` (ONAYLANDI) | İşlem düğümün ana zincirindeydi: ödeme yapıldı. Bloğunun yüksekliği kayıttadır |
| `expired` (SÜRESİ DOLDU) | İşlem zincire girmedi ve süresi doldu: ödeme yapılmadı |
| `conflicted` (ÇAKIŞTI) | İşlemin nonce'unu zincirde başka bir işlem harcadı: ödeme bu işlemle yapılmadı. Harcayan işlemin kimliği kayıttadır |

Kaynak `close` (cüzdanın kendi kaydı `pending -close` ile kapandı), `import` (bu dosyanın imzalamadığı işlem uzlaştırmayla düğümden aktarıldı) ya da `reconcile`'dır (sonuç uzlaştırmayla yazıldı).

- **Yalnızca eklenir.** Kayıtlar değiştirilmez ve sessizce atılmaz: bir işlemin sonucu değişirse aynı işlem kimliğiyle yeni bir kayıt eklenir ve o işlem için en yeni kayıt geçerlidir. Dosya her yazımda bütün olarak yazılır (geçici adla yazılıp diske indirildikten sonra yerine konur); yazmadan önce diskteki içeriğin okunanla aynı olduğu denetlenir.
- **Sınır.** Geçmiş en çok 10.000 kayıt tutar. 9.000 kayıttan sonra `send` uyarır; sınıra varınca yeni işlem imzalamaz (çıkış kodu 1). Kayıt kapatma, sonuç sorma ve uzlaştırma bu sınıra takılmaz. Dolan geçmişi arşivleyip yenisine geçiren bir komut henüz yoktur (aşağıda, "Mainnet'ten önce"): bu sürümde dolan test cüzdanının yerine yenisi açılır.
- **Gizlilik ve bütünlük.** Anahtar ya da parola içermez; ama alıcıları, tutarları ve istek kimliklerini şifresiz taşır: cüzdan dosyası gibi koruyun. Parolayla doğrulanmaz: dosyaya yazabilen biri cüzdanın hatırladığını değiştirebilir (cüzdan dosyasının yanına yazabilen biri kayıt dosyasını da silebilir). Sıkı okunur: bilinmeyen alan, başka ağ, genesis ya da hesap, kendi içinde tutarsız kayıt, altında onaylı kaydı olmayan bir nonce bırakan kesinleşme sınırı ve `recent` içinde imzası tutmayan işlem dosyayı geçersiz kılar.
- **Okunamayan geçmiş.** Cüzdan geçmişini okuyamadığı sürece imzalamaz ve kayıt kapatmaz; dosyayı hiçbir komut silmez. Dosya başka bir cüzdana ya da sıfırlanmış bir test ağının eski zincirine aitse başka bir ada taşınır (silinmez), ardından `pending -reconcile` zincirdeki ödemeleri geri getirir. İstek kimlikleri ve sonuçsuz kalmış denemeler geri gelmez: taşınan dosyadaki bir isteği yinelemeden önce sonucunu kendiniz denetleyin.
- **Dosyaya bağlıdır.** Bekleyen işlem kaydı gibi cüzdan dosyasının yoluna bağlıdır: cüzdan dosyasını taşırken yanındaki iki dosyayı da (`.pending.json`, `.history.json`) yeni adla birlikte taşıyın. `new` ve `restore`, yazacakları dosyanın yanında önceki bir cüzdandan kalmış kayıt ya da geçmiş dosyası duruyorsa uyarır.

**Sayaç.** Sayaç, cüzdanın bir sonraki işlemi imzalayacağı nonce'tur: altındaki her nonce'u hangi işlemin harcadığını cüzdan geçmişinden bilir. 1'den başlar ve kendiliğinden yalnızca iki durumda, bir oynar: cüzdanın kendi işlemi "onaylandı" diye kapatılırken nonce'u tam sayaçtaysa bir artar; daha önce "onaylandı" diye kapatılmış kendi işlemi (zincirden düşüp kaydı yeniden açıldıktan sonra) "süresi doldu" diye kapatılırken sayaç tam bir üstündeyse o nonce'a geri döner. Başka her fark uzlaştırmayla, onayla giderilir.

`send` yalnızca sayaçla imzalar ve yalnızca düğümün bildirdiği sıradaki nonce sayaca eşitse; eşitlik özet hazırlanırken ve imzadan hemen önce denetlenir. Düğümün bildirdiği nonce'la imzalamak, zincirin gerisinde kalmış bir düğümün eski nonce'unu ya da cüzdanın başka bir kopyasının bu dosyanın bilmediği ödemelerini sessizce kabul etmek olurdu. Eşit değilse hiçbir şey imzalanmaz (çıkış kodu 1):

| Durum | Anlamı | Ne yapılır |
|---|---|---|
| Düğüm ileride (düğümün nonce'u sayaçtan büyük) | Bu adresten, bu dosyanın bilmediği işlemler onaylanmış: cüzdanın başka bir kopyası ödeme yapmış, kayıt dosyası elle silinmiş ya da dosyanın geçmişi yok (önceki sürümle ödeme yapmış cüzdan, `restore` ile açılan dosya) | `pending -reconcile` |
| Düğüm geride (düğümün nonce'u sayaçtan küçük) | Cüzdanın onaylandığını bildiği işlemler düğümün zincirinde yok: düğüm zincirin gerisinde ya da işlemler bir reorg ile zincirden düşmüş | Düğümün ucu o işlemlerin bloğunun altındaysa düğüm geridedir: hiçbir şey gönderilmez; yakalamasını bekleyin ya da başka bir düğüm kullanın (`-node`). Değilse işlemler zincirden düşmüştür: `send` ve `pending`, imzalı hâli saklanan en son işlemin kaydını yeniden açar (çıkış kodu 3) ve onu, önündeki düşmüş işlemlerle birlikte düğüme yeniden gönderir (aynı işlemler: yeni bir ödeme doğmaz); işlem yeniden onaylanıp kaydı kapatılınca fark kapanır. Yeniden gönderilemiyorsa (imzalı hâli saklanmayan işlem) `pending -reconcile` |

Eşitlik tek başına yetmez: nonce sayısı tutarken içerik tutmayabilir (aşağıda, "Son kayıtların izlenmesi").

`info` sayacı, geçmişteki kayıt sayısını ve kapatılan son işlemi gösterir; sayaç düğümün bildirdiği nonce'u tutmuyorsa ya da son kayıtlardan birinin karşılığı düğümün zincirinde yoksa söyler.

### Son kayıtların izlenmesi

Bir onay kesinlik değildir; süre dolumu da düğümün sözüdür. Bu yüzden cüzdan, kaydı kapattıktan sonra da son işlemlerini düğüme yeniden sorar. İki denetim vardır.

**Kaydın yeniden açılması.** `send` ve `pending`, açık kayıt yokken şu iki çelişkiye bakar:

- **Geçmişte "süresi doldu" ya da "çakıştı" yazıyor, düğüm işlemi zincirinde gösteriyor** (kapatılan son işlem için sorulur). İşlem sonradan onaylanmıştır (altı bloktan derin bir reorg ya da süre dolumunu erken bildiren bir düğüm). Kayıt yeniden açılır ve `pending -close` ile "onaylandı" diye kapatılır.
- **Geçmişte "onaylandı" yazıyor, düğüm işlemi zincirinde göstermiyor** (imzalı hâli saklanan onaylı işlemlerin en büyük nonce'lusu için sorulur: o zincirdeyse öncekilerin nonce'ları da harcanmıştır). Zincirin son blokları değişmiştir. İşlem yeniden gönderilebiliyorsa kayıt aynı imzalı işlemle yeniden açılır: `pending` onu ve önündeki düşmüş işlemleri yeniden gönderir; işlem yeniden sonuçlanıp kaydı kapatılana kadar cüzdan imzalamaz (`send` 3 verir). İki durumda kayıt açılmaz. Düğümün ucu işlemin bloğunun altındaysa düğüm zincirin gerisindedir: komut hata verir (1) ve hiçbir şey gönderilmez. İşlemin nonce'unu düğümün zincirinde başka bir işlem tutuyorsa işlem artık gönderilemez ve açık bir kayıt cüzdanı süresi dolana kadar boşuna kilitlerdi: o durumu aşağıdaki denetim yakalar. Düğüm nonce'u dolu sayarken kayıt yalnızca nonce'u havuzdaki bir işlem tutuyorsa açılır (işlemin kendisi havuza dönmüş olabilir): düğümün sıradaki nonce'u kaydın nonce'unun tam bir fazlasıdır ve havuzda bu adresten işlem bekler. Sıradaki nonce daha ötedeyse nonce'u zincirde cüzdanın bilmediği bir işlem tutuyor olabilir (cüzdanın başka bir kopyasının ödemesi; ardından gönderdiği havuzda): kayıt açılmaz, havuz boşalana kadar `send` imzalamaz (3) ve sonrasını sayaç farkı ya da aşağıdaki denetim görür; o arada kaydın kendi istek kimliği sorulursa (`send -id`, `pending -id`) sonuç belirsizdir (1).

Yeniden açmak geçmişi değiştirmez; yeni sonuç, kayıt yeniden kapatılırken yeni bir kayıt olarak eklenir.

**İmzadan önce son kayıtlar.** Sayacın düğümün sıradaki nonce'una eşit olması yalnızca sayıyı karşılaştırır. Sığ bir reorg, kapatılmış bir işlemin yerine aynı nonce'la başka bir işlemi (cüzdanın başka bir kopyasının ödemesini) koyabilir: sayı tutar, içerik tutmaz ve o ödeme yinelenen ödeme denetimine girmemiştir. Bu yüzden `send`, özeti göstermeden önce ve imzadan hemen önce, kesinleşme sınırı ile sayaç arasındaki her nonce'un "onaylandı" yazan kaydını düğüme sorar. Birinin karşılığı zincirde yoksa hiçbir şey imzalamaz (çıkış kodu 1, "geçmiş düğümün zincirindeki son işlemleri açıklamıyor") ve `pending -reconcile` ister: uzlaştırma o nonce'u tutan işlemi düğümden okur, doğrular ve onayla geçmişe aktarır; ardından aynı alıcıya aynı tutarı isteyen komut yinelenen ödeme sayılır. `info` ve `pending` aynı durumu `DİKKAT` satırıyla gösterir; `pending -id` o durumda "ödenmedi" demez.

**Kesinleşme sınırı** (`settled_nonce`) bu denetimin nereden başladığını söyler: altındaki her nonce'un onaylı kaydı, düğümün zincirinde altı bloktan fazla onayla (`wallet.ExpiryDepth`) ve baştan kesintisiz olarak görülmüştür; yeniden sorulmaz. Sınır yalnızca gözlemle ilerler: `pending -close` kaydı kapatmadan önce düğüme sorar ve gördüğünü sonuçla aynı yazımda geçmişe işler; uzlaştırma sınırı okuduğu zincire göre yazar. Bir kaydın sonucu ya da bloğu değişirse sınır o nonce'a iner. Her `pending -close`, önceki kayıtlardan altı bloktan fazla onay almış olanları sınırın altına alır; olağan kullanımda sınırın üstünde yalnızca son birkaç kayıt kalır ve imzadan önce yalnızca onlar sorulur.

Sınırın altındaki kayıtlar şu yollarla yeniden doğrulanır: aynı alıcıya aynı tutarda "yapılmadı" diye kapatılmış kayıtlar yinelenen ödeme denetiminde, bir istek kimliğinin bütün denemeleri `-id` verildiğinde düğüme yeniden sorulur; zincirden düşüp geri dönmeyen eski bir işlem düğümün sıradaki nonce'unu sayacın gerisinde bırakır ve fark `send`'de görülür. Bunların dışında yeniden doğrulanmazlar (aşağıda, "Sınırlar").

### İstek kimliği

`send -id X` isteğe bir kimlik verir: 1–64 karakter; İngilizce harf, rakam ve `_ . : -`; harf ya da rakamla başlar; büyük ve küçük harf ayrıdır. Kimlik zincire yazılmaz (işlemde not alanı yoktur): yalnızca bu cüzdan dosyasının kaydında ve geçmişinde durur. Aynı kimlik aynı ödeme demektir:

| Kimliğin durumu | `send -id X` |
|---|---|
| Hiç kullanılmamış | Yeni işlem imzalar (0 ya da 6) |
| Açık ya da kaydı henüz kapatılmamış işlemin kimliği | İmzalamaz (3) ve kayıttaki işlemin bu kimlikle imzalandığını yazar |
| Denemelerinden biri zincirde | İmzalamaz (4): ödeme yapılmış. Geçmişte o deneme için "süresi doldu" yazsa da böyledir (sonradan onaylanmış) |
| Bütün denemeleri sonuçsuz (süresi dolmuş ya da çakışmış) ve hiçbiri zincirde değil | Yeni bir deneme imzalar; aynı kimlik altında kaydedilir |
| Başka bir alıcı ya da tutarla kullanılmış (o deneme sonuçsuz kalmış olsa da) | İmzalamaz (7): başka bir ödeme için başka bir kimlik verilir |
| Geçmişte "onaylandı" yazıyor, düğüm işlemi zincirde göstermiyor | İmzalamaz (1): düğüm geride olabilir ya da işlem zincirden düşmüştür, "ödenmedi" denmez. Zincirden düşen işlem yeniden gönderilebiliyorsa bir kayıt yeniden açılır (3) ve işlem düğüme yeniden gönderilir (yukarıda, "Son kayıtların izlenmesi") |
| Hiçbir denemesi zincirde değil, ama bir denemesinin nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem harcamış: çakışan denemede nonce'u harcayan işlem, süresi dolan denemede o nonce'u sonradan harcayan kimliksiz işlem | Uyarır: ödeme büyük olasılıkla o işlemle yapılmıştır (kimlik verilmeden ya da cüzdanın başka bir kopyasından). Yeni deneme ancak açık istekle imzalanır ("yinele" ya da `-repeat-of`); `-yes` ile imzalamaz (7). Araya aynı alıcıya aynı tutarda, kimlik taşıyan başka bir ödeme girmiş olsa da böyledir |

`pending -id X` yalnızca X'i yanıtlar: ödendiyse 4, işlemi açıksa 3, bu dosya X ile hiç işlem imzalamadıysa 0. **5 ("ödenmedi") betiğe "aynı kimlikle yeniden gönder" demektir; bu yüzden yalnızca X'in bütün denemeleri sonuçsuzsa ve cüzdanın durumu aynı kimlikle yeni bir denemeye engel değilse verilir.** Engel varsa komut nedenini yazar ve 1 verir: cüzdanda başka bir isteğin kaydı duruyor; o alıcıya o tutarda yapılmış en yeni ödeme kimliksiz (istenen ödeme kimlik verilmeden ya da cüzdanın başka bir kopyasından yapılmış olabilir; en yeni ödeme kimlikliyse ondan eski kimliksiz bir ödeme engel sayılmaz, aşağıda "Yinelenen ödeme"); sayaç düğümün sıradaki nonce'unu tutmuyor ya da geçmiş düğümün zincirindeki son işlemleri açıklamıyor; geçmiş dolu. Düğümün havuzunda bu adresten, bu dosyada kaydı olmayan bir işlem bekliyorsa 3 verir. İsteğin kendi denetimleri (bakiye, ücret, süre) `send`'de yapılır: 5'ten sonra verilen `send -id X` onlara takılabilir (1). Tablonun son iki satırındaki durumlarda da "ödendi" de "ödenmedi" de demez ve 1 verir: ilkinde düğümün yakalaması beklenir ya da `pending -reconcile -id X` verilir, ikincisinde ödeme alıcıyla doğrulanır. Duran kayıt başka bir isteğinse ona dokunmaz (`-close` verilse de kapatmaz) ve X'in kapatılmış denemelerini yanıtlar; o kaydın durumu öğrenilemiyorsa (düğüme ulaşılamıyor, kaydın nonce'u harcanmış) komut onu bildirir ve 1 verir. Duran kayıt X'in süresi dolmuş işlemiyse 5, kaydın kapatılmasından sonrası içindir: kayıt durdukça `send -id X` 3 verir. `-close` o kaydı her durumda kapatır (işlemin kendi sonucu bellidir); komutun çıkış kodu isteğin sonucudur (5, 1 ya da 3; X'in önceki bir denemesi zincirdeyse 4) ve 1 ya da 3 ile biten komut da kaydı kapatmış olabilir (kapatılamadıysa ayrıca "kayıt kapatılmadı" hatası yazılır). Bir ayrıksı durum: zincirden düşüp kaydı yeniden açılan işlemin süresi dolduysa geçmişte hâlâ "onaylandı" yazar; `pending -id X -close` ilk çağrıda 1 verir, kaydı kapatır ve yeniden sorulunca X'in sonucunu söyler.

Kimlik bu dosyaya bağlıdır: cüzdanın başka bir dosyası (kopya, `restore`) onu bilmez, uzlaştırmayla aktarılan işlemler kimliksizdir ve kayıt ya da geçmiş dosyası silinirse kimlik unutulur. O durumda koruma yinelenen ödeme denetimine (aynı alıcı, aynı tutar) kalır.

### Yinelenen ödeme

Cüzdan imzalamadan önce geçmişinde aynı alıcıya aynı tutarda yapılmış bir ödeme arar: "onaylandı" yazan en yeni kayıt (uzlaştırmayla aktarılanlar dahil) ya da "yapılmadı" diye kapatıldığı hâlde düğümün zincirinde gösterdiği kayıt (böyle kayıtların en yeni 8'i düğüme sorulur). Ücret ve süre karşılaştırılmaz, zaman sınırı yoktur. Öyle bir ödeme varsa ve iki ödemeden en az biri kimliksizse aynısı ancak açık istekle imzalanır:

- **Etkileşimli kullanımda** özet önceki ödemeyi gösterir ve "evet" yerine `yinele` yazılmasını ister.
- **`-yes` ile (betik)** komut imzalamaz (7) ve önceki ödemenin işlem kimliğini `-repeat-of <kimlik>` olarak yazar; bilerek yinelemek isteyen o değeri komuta ekler. `-repeat-of`, o alıcıya o tutarda yapılmış **son** ödemenin işlem kimliği olmalıdır: değilse (araya başka bir yineleme girmişse ya da öyle bir ödeme yoksa) komut yine 7 verir. Aynı `-repeat-of` satırı ikinci kez çalıştırılırsa ve ilk yineleme onaylanmışsa ikincisi bu yüzden imzalanmaz.
- **İki ödeme de kimlikliyse** (kimlikler farklı) ayrı ödemelerdir ve sorulmaz. Önceki ödeme yaklaşık son bir gün içinde yapıldıysa (ağın varsayılan işlem süresi kadar blok) özet bunu not olarak yazar: yanlışlıkla yeni kimlik verilmiş bir yineleme olabilir.

Karşılaştırma o alıcıya o tutarda yapılmış **en yeni** ödemeyledir: kimliksiz eski bir ödeme, ardından bilerek yinelenen kimlikli bir ödemenin arkasında kalır ve sonraki kimlikli istekler sorulmaz. "En yeni", bu dosyanın en son öğrendiği ödemedir, nonce'u en büyük olan değil: uzlaştırmayla sonradan aktarılan ya da "yapılmadı" diye kapatılıp sonradan onaylandığı öğrenilen bir ödeme, ondan önce imzalanmış ödemelerden yenidir (cüzdanın başka bir kopyasının kimliksiz ödemesi, daha büyük nonce'lu kimlikli bir ödemenin arkasında kalmaz); aynı uzlaştırmada öğrenilenlerden en yenisi aktarılan ödemedir. Tek ayrıcalık yukarıdaki tablonun son satırıdır (isteğin kendi denemesinin nonce'unu aynı ödeme harcamışsa her zaman sorulur). Aynı alıcıya aynı tutarı düzenli ödeyen kimliksiz kullanımda her ödeme sorulur; düzenli ödeme yapan betik her ödemeye kendi kimliğini vermelidir. "Onaylandı" yazan kayıt bu denetimde düğüme yeniden sorulmaz: bayatlamış bir "onaylandı" yalnızca gereksiz bir soruya yol açar.

### Uzlaştırma

`pending -reconcile` cüzdanın geçmişini düğümün zinciriyle karşılaştırır, farkı satır satır gösterir ve "evet" yanıtıyla geçmişe yazar. Soruyu atlayan bir seçenek yoktur: uzlaştırma insanın adımıdır. Onaylanacak liste, sorunun yazıldığı yere (standart hata) yazılır: standart çıktısı bir dosyaya yönlendirilmiş komutta da görünür. Onay beklenirken kilit tutulmaz; kayıtlar bu arada değiştiyse hiçbir şey yazılmaz. **Onaylamadan önce listeyi okuyun:** listedeki her işlem cüzdanın anahtarıyla imzalanmıştır; tanımadığınız bir ödeme, anahtarın ya da yedek kodunun başka birinin elinde olduğunu gösterir.

- **İçe aktarma.** Bu adresten zincire girmiş, bu dosyanın bilmediği işlemler düğümden okunur (adres geçmişi, ardından her işlemin kendisi). Her işlemin kimliği, imzası, göndereni ve nonce sırası doğrulanır: düğüm, cüzdanın anahtarıyla imzalanmamış bir işlemi aktartamaz. İşlemin zincirde olduğu düğümün sözüdür. Aktarılan işlem "onaylandı" diye, `import` kaynağıyla kaydedilir ve yinelenen ödeme denetimine girer; istek kimliği taşımaz.
- **Sonradan onaylanan işlem.** Geçmişte "süresi doldu" ya da "çakıştı" yazan işlem zincirdeyse sonucu "onaylandı" olur.
- **Yeri alınan işlem.** Geçmişte "onaylandı" yazan bir işlemin nonce'unu zincirde başka bir işlem tutuyorsa kayıt, ancak işlem artık zincire giremeyecekken (uç, son kullanma yüksekliğini altı bloktan fazla geçmişken) "çakıştı" olur. O zamana kadar değiştirilmez ve "bekletilen kayıt" diye gösterilir: sığ bir çatal geri dönerse işlem yeniden zincire girer.
- **Nonce'u harcanmış açık kayıt** "çakıştı" sonucuyla kapatılır (yukarıda, "Nonce'u harcanmış işlem").
- **Düğüm sayacın gerisindeyse** sayaç ancak düğümün zincirinin sonundan ötedeki bütün kayıtlar artık zincire giremeyecekken geri alınır ve "onaylandı" yazanları "süresi doldu" olur. Sonucu ne yazarsa yazsın biri bile hâlâ geçerliyse düğüm zincirin gerisinde olabilir: o kayıtlara dokunulmaz, sayaç geri alınmaz ve komut 1 verir (düğümün zincirinde okunan, bu dosyanın bilmediği işlemler yine onayla aktarılır).

Koşullar ve sınırlar:

- Cüzdanın açık ya da kaydı kapatılmamış işlemi varken uzlaştırma yapılmaz (nonce'u harcanmış kayıt dışında): önce `pending` ile izlenir ve `pending -close` ile kapatılır. Düğümün havuzunda bu adresten işlem bekliyorsa da yapılmaz: sıradaki nonce havuzdaki işlemleri de sayar.
- Taranan aralık kesinleşme sınırından düğümün sıradaki nonce'una kadardır (sayaç düğümün nonce'una eşitken de son kayıtlar okunur); nonce'u harcanmış açık kaydın ve `-id` ile verilen isteğin kayıtlarının nonce'ları da taranır (`pending -reconcile -id X`: geçmişte "onaylandı" yazıp düğümün göstermediği eski bir isteği çözmek için). Zincirden düşmüş ya da yeri değişmiş bir kayıt görülürse tarama, o kaydın bloğunun altı blok altına kadar olan daha eski nonce'lara da iner. Daha eski kayıtlar yeniden doğrulanmaz.
- Bir çalıştırmada en çok 500 işlem aktarılır; fazlası için komut yeniden verilir (sayaç okunan yere kadar ilerler, komut kalan sayıyı yazar ve 1 verir). Tarama sırasında zincir ya da havuz değişirse tarama en çok üç kez yinelenir.
- Değiştirilecek bir şey yoksa soru sorulmaz; uzlaştırma o durumda yalnızca kesinleşme sınırını, okuduğu zincire göre günceller ("değiştirilecek bir şey yok" iletisi kayıtlar ve sayaç içindir).
- Çıkış kodu 0: cüzdan düğümle aynı yerde (değiştirilecek bir şey yoktu ya da değişiklik onayla yazıldı). 1: onay verilmedi, yazılamadı ya da cüzdan hâlâ düğümle aynı yerde değil (okunmamış işlem, düğümün zincirinin ötesinde hâlâ geçerli kayıt, geçmişin açıklamadığı nonce boşluğu); ileti nedenini söyler.

### Kilit

`send` ve `pending`, kayıtları okurken ve değiştirirken cüzdan dosyasının kendisini kilitler (`flock`): ayrı bir kilit dosyası yoktur ve kilidi tutan süreç ölürse çekirdek kilidi kendiliğinden bırakır. Kilit başka bir komuttaysa 20 saniye beklenir; alınamazsa komut hata verir (çıkış kodu 1, hiçbir şey imzalanmamıştır). Onay ve parola beklenirken kilit tutulmaz: yanıt bekleyen bir `send` öteki komutları engellemez; yanıt gelince kilit yeniden alınır ve kayıtlar özet gösterildiğinden beri değiştiyse hiçbir şey imzalanmaz. `info` kilit almaz ve hiçbir şeyi değiştirmez.

Kilit dosyanın kendisine bağlıdır: aynı dosyaya başka bir yoldan (sembolik bağ, sabit bağ) erişen komut da aynı kilidi görür; cüzdanın başka bir dosyası (kopya, `restore`) görmez. Yalnızca `qbtc-wallet` komutları kilide uyar. `flock` desteklemeyen dosya sistemlerinde `send` ve `pending` çalışmaz; ağ dosya sistemlerinde (NFS, SMB) kilidin davranışı sunucuya bağlıdır: cüzdan dosyasını yerel diskte tutun.

## Düğüme güven

Cüzdan başlık zincirini kendisi doğrulamaz: bakiye, sıradaki nonce, ucun yüksekliği, bir işlemin zincirde olup olmadığı ve süresinin dolduğu **düğümün sözüdür**. Kendi düğümünüzü kullanın.

Bağlanılan düğüm (ya da şifresiz bağlantıda aradaki biri) şunları yapabilir:

- Bakiyeyi yanlış gösterebilir; gönderilen işlemi yaymayıp elinde tutabilir ve son kullanma yüksekliğine kadar dilediği an yayabilir.
- Onaylanmamış bir işlem için "onaylandı" diyebilir: kullanıcı ödemenin yapıldığını sanar ve kaydı kapatır; cüzdanın sayacı da ilerler. Dürüst bir düğüme dönüldüğünde fark görülür (kapatılan kayıt yeniden açılır, düğüm zincirin gerisinde sayılır, sayaç düğümün nonce'unu tutmaz ya da geçmiş zincirdeki son işlemleri açıklamaz) ve cüzdan fark kapanana kadar imzalamaz.
- Az onaylı bir işlemi çok onaylı gösterebilir: kesinleşme sınırı erken ilerler ve o kayıt imzadan önce yeniden sorulmaz. Kaydın yeniden açılması ve sayaç denetimi sınıra bağlı değildir.
- Onaylanabilecek bir işlem için ucu ileride göstererek "süresi doldu" dedirtebilir. Yerine imzalanan işlem aynı nonce'u taşır (sayaç ilerlememiştir), bu yüzden ikisinden yalnızca biri onaylanır. Ama düğüm, araya giren başka bir ödeme için de "onaylandı" diyerek sayacı ilerletirse aynı ödeme iki ayrı nonce ile imzalanmış olur ve ikisi de onaylanabilir: alıcıya iki kez ödenir.
- Cüzdanı imzadan alıkoyabilir ya da kilitleyebilir. Nonce'u düğüm seçemez: cüzdan kendi sayacıyla imzalar ve düğümün bildirdiği sıradaki nonce sayaca eşit değilse imzalamaz; yanlış nonce bildiren düğüm yalnızca imzayı engeller. Geçmişi eksik bir dosyada (kopya, `restore`, geçmişi silinmiş dosya) sayaç da eksiktir: düğüm orada eski bir nonce bildirerek harcanmış nonce'la işlem imzalatabilir; o işlem onaylanamaz ve kaydı uzlaştırmayla kapatılır (yukarıda, "Nonce'u harcanmış işlem"). Zincirin gerisinde kalmış dürüst bir düğüm de geçmişi eksik dosyada aynı sonucu doğurur. Düğüm ileri bir uç bildirerek (saat sınırı içinde) süresi geç dolan bir işlem de imzalatabilir: işlem süresi dolana kadar yeni işlem imzalanmasını engeller, varsayılan sürede yaklaşık bir gün, ileri uçla en uzun işlem süresi (yaklaşık 7 gün) artı saat sınırının payı kadar (yukarıda, saat sınırı). Para kaybı olmaz.
- Havuzunda bekleyen işlemi gizleyerek, kaydı olmayan bir kopyanın aynı nonce ile bir işlem daha imzalamasına yol açabilir; ikisinden yalnızca biri onaylanır (yukarıda, "Kayıt dosyaya bağlıdır").
- Uzlaştırmada zincirde olmayan bir işlemi zincirde gösterebilir ya da zincirdeki bir işlemi gizleyebilir. Cüzdanın anahtarıyla imzalanmamış bir işlemi aktartamaz (imzalar doğrulanır); ama cüzdanın başka bir kopyasının imzaladığı, onaylanmamış bir işlemi "onaylandı" diye aktartabilir. Sonuç yanlış bir "ödendi" kaydı ve ilerlemiş bir sayaçtır: dürüst bir düğümle fark yeniden görülür ve o işlemin süresi dolduktan sonra uzlaştırmayla geri alınır.
- "Yapılmadı" diye kapatılmış bir işlemin sonradan zincire girdiğini gizleyebilir: yinelenen ödeme ve istek kimliği denetimleri o işlemi düğüme sorar.

Şunları yapamaz: anahtarı ya da ana sırrı öğrenemez (ikisi de bilgisayardan çıkmaz), imzalı bir işlemin alıcısını, tutarını ya da ücretini değiştiremez, cüzdanın imzalamadığı bir işlemi geçerli kılamaz, cüzdanın anahtarıyla imzalanmamış bir işlemi geçmişine yazdıramaz.

Cüzdanın kendi denetimleri:

- Düğüm adresi yalnızca şema ve sunucudur. Şifresiz `http` yalnızca bu bilgisayardaki düğüme (localhost ya da geri döngü adresi) açılır; başka sunucuya `https` gerekir (`-allow-insecure-http` riski bilerek kaldırır). Yönlendirmeler izlenmez, ortamdaki vekil sunucu (`HTTP_PROXY`) kullanılmaz.
- Düğüme bağlanan her komut (`info`, `send`, `pending`) düğümün genesis'ini cüzdanın ağınınkiyle karşılaştırır. Bu yanlış ağa bağlanma hatasını yakalar, kötü niyetli düğüme karşı koruma değildir (imzalar zaten ağa ve genesis'e bağlıdır, başka ağda geçmez).
- Düğüme işlemin adresli görünümü gönderilir (gönderen ve alıcı adres metni); düğüm onları hesap kimliğine çevirir ve imzayı o kimlikleri taşıyan gövdeye karşı doğrular. Düğümün döndürdüğü işlem kimliği cüzdanın imzaladığı işleminkiyle karşılaştırılır.
- Yanıtlar tutarlılık için denetlenir (sorulan adres, negatif olmayan tutarlar, politika aralıkları, gönderilen işlemin kimliği); en çok 1 MiB okunur, istek başına 20 saniye beklenir. Düğüm "çok fazla istek" (429) derse en çok üç kez yeniden denenir.
- Süresi dolan bir işlem için "ödeme yapılmadı" denmeden önce düğümün bildirdiği sıradaki nonce işleminkiyle karşılaştırılır (yukarıda); işlem sorgusunu düğüm yerine yanıtlayan bir ara sunucunun "bulunamadı" yanıtı tek başına ödemeyi yapılmamış saydırmaz.
- Cüzdan düğümün bildirdiği nonce'la değil kendi sayacıyla imzalar; ikisi eşit değilse imzalamaz ve farkı yalnızca kullanıcının onayladığı uzlaştırma kapatır (yukarıda, "Geçmiş dosyası ve cüzdanın sayacı").
- Kapatılan son kayıtlar her `send` ve `pending`'de düğüme yeniden sorulur; `send` imzadan önce kesinleşme sınırının üstündeki her kaydı sorar (yukarıda, "Son kayıtların izlenmesi"). "Onaylandı" yazan işlemi göstermeyen düğümün ucu o işlemin bloğunun altındaysa düğüm zincirin gerisinde sayılır: kayıt değiştirilmez ve hiçbir şey imzalanmaz.
- Uzlaştırmada düğümden okunan her işlemin kimliği, imzası, göndereni ve nonce sırası doğrulanır; yanıtlar tek bir uç özetine bağlı okunur ve tarama sırasında zincir ya da havuz değişirse tarama yinelenir.
- Düğümden gelen metin ekrana yazılmadan önce terminali etkileyebilecek karakterlerden arındırılır.

## Sınırlar

- Cüzdanın tek adresi vardır. Geçmiş yalnızca bu cüzdan dosyasının kapattığı ve uzlaştırmayla aktardığı giden işlemleri tutar: gelen ödemeler ve kazım ödülleri geçmişte yoktur. Geçmişi listeleyen bir komut yoktur (dosya okunabilir JSON'dur): kimliksiz bir ödemenin sonucu, kapatılan son işlem olmaktan çıktıktan sonra yalnızca dosyadan okunur.
- Geçmiş dosyası şifrelenmez ve parolayla doğrulanmaz; 10.000 kayıtta dolar ve dolan geçmişi arşivleyen bir komut yoktur ("Geçmiş dosyası ve cüzdanın sayacı").
- Aynı cüzdanın birden çok dosyası (kopya, `restore`) birbirinin kaydını, geçmişini ve istek kimliklerini bilmez. Öteki dosyanın onaylanmış ödemeleri uzlaştırmayla öğrenilir; onaylanmamış işlemi yalnızca bağlanılan düğümün havuzundaysa görülür ("Kayıt dosyaya bağlıdır"). İki dosyayı dönüşümlü kullanmak her geçişte uzlaştırma ister. Kilit yalnızca aynı dosyayı kullanan komutlar arasındadır ve ağ dosya sistemlerinde güvenilir olmayabilir ("Kilit").
- Yinelenen ödeme denetimi yalnızca alıcıya ve tutara bakar ve yalnızca o alıcıya o tutardaki en yeni ödemeyle karşılaştırır ("Yinelenen ödeme"). Tutarı ya da alıcısı farklı yazılmış aynı ödemeyi tanımaz.
- Süre dolumu, "çakıştı" ve uzlaştırma kararları düğümün bildirdiği uca dayanır; bu kararlarda bilgisayarın saati kullanılmaz (saat sınırı yalnızca imzalanan son kullanma yüksekliğini sınırlar).
- Çıktı insan için yazılır; makinece okunur çıktı (`-json`) yoktur. Betikler çıkış kodlarına ve "Betikler için kalıp"taki üç sabit satıra dayanır.
- Adresin yazım denetimi yanlış yazılan adresi yakalar; doğru yazılmış ama başkasına ait adresi yakalamaz (yukarıda, "Adres"). Adres ve işlem not ya da ödeme etiketi taşımaz (kullanıcı kararı 2026-12-24): bir borsa yatırımları yalnızca müşteri başına adresle ayırabilir.
- Bir onay kesinlik değildir: reorg onaylanmış işlemi zincirden düşürebilir. Kayıt ilk onaydan sonra kapatılabilir; cüzdan imzadan önce kesinleşme sınırının üstündeki kayıtları yeniden sorar ("Son kayıtların izlenmesi"). Sınırın altındaki (altı bloktan fazla onayla görülmüş) kayıtlar yalnızca sayaç farkıyla, yinelenen ödeme denetimiyle ya da `-id` sorgusuyla yeniden doğrulanır: altı bloktan derin bir reorg'un zincirde yerine aynı nonce'la başka bir işlem koyduğu eski bir "onaylandı" kaydı fark edilmeyebilir. Aynı derinlikte bir reorg "süresi doldu" denen bir işlemi de zincire sokabilir ("Ne sağlanmaz").
- Son kayıtların denetimi ile imza arasında kısa bir pencere kalır: denetimden sonra, işlem düğüme ulaşmadan zincir değişirse cüzdan bunu göremez. Kesinleşme sınırının üstündeki her kayıt imzadan önce düğüme bir sorgudur. Kaydı yeniden açılan bir işlemin nonce'unu cüzdanın başka bir kopyasının havuzdaki işlemi tutuyorsa (düğüme havuzdaki işlemin hangisi olduğu sorulamaz) kayıt, işlemin süresi dolana kadar açık kalır ve cüzdanı kilitler; ardından uzlaştırma onu kapatır. Cüzdan düğümün sıradaki nonce'unu ve havuzunu ayrı sorgularla okur: nonce'u zincirde başka bir işlem tutarken iki sorgu arasında havuza bu adresten işlem girerse de kayıt aynı biçimde açılabilir.
- Yalnızca Linux; cgo ve liboqs gerekir. Çevrimdışı imzalama (anahtarın ağa bağlı olmayan bilgisayarda durması) yoktur.
- Bellekteki sırların silinmesi en iyi çabadır: Go çalışma zamanının ve `crypto/mldsa` anahtarının tuttuğu kopyalar silinemez; bellek takas alanına yazılabilir, çekirdek dökümüne girebilir.
- Parola sorulurken Ctrl-C ile çıkılırsa terminal yankısız kalabilir: `stty echo` ya da `reset`.
- İzinleri uygulamayan dosya sistemlerinde (ör. WSL'de Windows sürücüleri) 0600 korunmaz; dosyayı oluşturan ve parolayla açan komutlar uyarır. Sabit bağ desteklemeyen dosya sistemlerinde (FAT/exFAT) cüzdan dosyası, bekleyen işlem kaydı ve geçmiş dosyası yazılamaz.
- Düğümün API'si hataları metin olarak verir; cüzdan durum kodlarına (ör. 409) dayanır.

## Sınama

```bash
go test -race -count=1 ./wallet/ ./cmd/qbtc-wallet/ ./address/ ./apitx/
python3 -I scripts/cuzdan_vektor.py
python3 -I scripts/adres_vektor.py denetle address/testdata/vectors.json
```

Testler düğümün gerçek API'si, havuzu ve regtest zinciriyle koşar: yanıtı kaybolan gönderim, ulaşılamayan düğüm, süresi dolan işlem, kaydı olmayan kopyadan gönderim, nonce'u başka bir kopyanın harcadığı işlem, kaydı bu arada değiştiren başka süreç, sonucu yazılamayan `pending -close`, yalan söyleyen düğüm (sahte uç, nonce, bakiye, ücret), yazımı bozuk, başka ağa ait ya da eski biçimli alıcı adresi, önceki sürümün cüzdan dosyası ve bekleyen işlem kaydı ve bozulmuş dosyalar dahil.

Çift ödemeye karşı korumanın sınamaları: kaydı kapatılmış ödemenin yinelenmesi (`-yes`, "yinele", `-repeat-of`), aynı istek kimliğinin yeniden gelmesi, kimliğin başka alıcı ya da tutarla gelmesi, denemesinin yerini aynı ödemenin aldığı istek, zincirin gerisinde kalmış düğümün eski nonce'u, "süresi doldu" denen işlemin sonradan onaylanması (ağın iki kolunda kalan iki gerçek düğümle), onaylanmış işlemin zincirden düşmesi ve sığ bir reorg'un kapatılmış bir ödemenin yerine cüzdanın başka bir kopyasının ödemesini koyması (iki düğüm arasında gerçek bir reorg ile; onay sorusunda beklenirken de), kesinleşme sınırının ilerlemesi ve geri inmesi, denemeleri sonuçsuz kaldığı hâlde "ödenmedi" denmeyen istek, dolan geçmiş, onay beklenirken araya giren başka komut, bozuk kayıt ve geçmiş dosyaları, yazılamayan kayıt ve geçmiş, kilitli cüzdan dosyası, başka kopyanın ödemelerinin uzlaştırılması ve düğümün uzlaştırmada aktartmaya çalıştığı sahte işlemler. Bir model sınaması (`TestNoDoublePaymentModel`) biri zincirin gerisinde kalan iki düğüm ve tek cüzdanla rastgele gönderim, izleme, kapatma, blok ve süre dolumu dizileri koşar; cüzdan her komutta iki düğümden birine bağlanır ve hiçbir insan adımı atılmaz. Her adımda hiçbir ödemenin iki kez yapılmadığı ve bir ödeme için aynı anda birden çok geçerli imzalı işlem bulunmadığı denetlenir.

CI ayrıca cüzdan ikilisini gerçek Argon2id parametreleriyle düğümsüz uçtan uca çalıştırır (ürettiği adresi bağımsız betikle de çözer) ve cüzdanın imzasını, derlemenin sabitlendiği liboqs 0.15.0'a ek olarak 0.12.0, 0.13.0 ve 0.14.0 ile de doğrular.

## Mainnet'ten önce

1. **Adres biçimi kapandı (kullanıcı kararları 2026-12-24; yukarıda, "Adres").** Kalanlar: `kuant` önekinin başka bir zincirin önekiyle ortak kayda (SLIP-0173) kaydedilmesi (2026-12-24 taramasında SLIP-0173 ve Cosmos zincir kaydında çakışma görülmedi); "KuantBTC"/"KUANTBTC" için marka vekili görüşü (ön tarama 2026-12-24; hukuki görüş değil); ödeme bağlantısı ve QR biçimi tanımlanmadı. Not (memo) ya da ödeme etiketi eklenmeyecek (kullanıcı kararı 2026-12-24).
2. **Mainnet kilidinin kalkması:** `wallet.CheckNetwork`'e mainnet eklendiği an yedek kodu (sürüm 1), türetme etiketi ve dosya biçimi donar. O zamana kadar bulunan biçim hataları serbestçe düzeltilir. Başlatıcının ilk blokların ödül adresini ne zaman ve hangi sürümle üreteceği lansman hazırlığında kararlaştırılır.
3. Saat sınırının lansmandaki blok hızıyla (ASERT başlangıcı) uyumu lansman provasında denetlenir. Testnet adres biçimi değişikliğiyle sıfırlandı ve genesis damgası kazıldığı güne (2026-12-24) alındı; saat sınırının payı artık zincirin ilk bloğunun damgadan ne kadar sonra kazıldığıdır.
4. **Çift ödemeye karşı kalan pencereler kapandı (kullanıcı kararları 2026-12-24; yukarıda, "Çift ödemeye karşı koruma").** Geçmiş dosyası, cüzdanın kendi sayacı, son kayıtların izlenmesi (kesinleşme sınırı), istek kimliği, yinelenen ödeme denetimi, uzlaştırma ve süreçler arası kilit eklendi. Geçmiş dosyası (sürüm 1) ve bekleyen işlem kaydı (sürüm 3) mainnet kilidi kalkana kadar düzeltilebilir, o an cüzdan dosyasıyla birlikte donar. Çıkış kodları betik arayüzüdür: var olanların anlamı değişmedi, 7 eklendi ve `send -id` 4 verebilir. Kalanlar: dolan geçmişi (10.000 kayıt) arşivleyip yenisine geçiren komut; makinece okunur çıktı (`-json`) ve geçmişi listeleyen komut; kesinleşme sınırının altındaki "onaylandı" kayıtlarının dönemsel yeniden doğrulanması ve kayıtların blok özetine bağlanması; yinelenen ödeme denetiminin en yeni ödemenin ötesine bakması; süre dolumu kararında saat denetimi ve düğümün senkronizasyon ile derin reorg alarmının okunması; ağ dosya sistemlerinde kilit.
5. Sonraki işler: aynı nonce ile değiştirme/iptal, kayıtsız kopyanın havuzdaki işlemin sonucunu izlemesi (onaylananı uzlaştırma gösterir, süresi dolanı göstermez), çevrimdışı imzalama, birden çok adres, başlık zincirini doğrulayan hafif istemci, API'de makinece okunur hata kodları ve adres geçmişinde yön süzgeci, Linux dışı ve cgo'suz cüzdan, bağımsız güvenlik incelemesi.
