# Komut satırı cüzdanı (qbtc-wallet)

`qbtc-wallet` anahtarı kullanıcının bilgisayarında tutar, işlemleri orada imzalar ve bir düğümün HTTP API'si üzerinden gönderir. Kod: `cmd/qbtc-wallet/` (komutlar) ve `wallet/` (kitaplık).

> **Durum: yalnızca test ağları.** Bu sürüm yalnızca testnet ve regtest cüzdanı açar; mainnet cüzdanı açmayı reddeder (kullanıcı kararı 2026-12-24). Adres biçimi kararı kapandı (kullanıcı kararları 2026-12-24; aşağıda, "Adres"): adresler ağ öneki ve yazım denetimi taşır; yazımı bozuk ya da başka ağa ait bir adrese cüzdan da düğüm de işlem göndermez. O değişiklikle test ağları sıfırlandı ve cüzdan dosyasının sürümü değişti: önceki sürümün dosyaları açılmaz, cüzdan yedek kodundan yeni bir dosyaya geri getirilir (aşağıda, "Cüzdan dosyası"). Cüzdan bağımsız bir güvenlik incelemesinden geçmedi; değeri olan hiçbir şey için kullanılmamalıdır. Yedek kodu, anahtar türetme ve dosya biçimi lansmana kadar değişebilir; değişirse test cüzdanları yeniden oluşturulur.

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
./qbtc-wallet info -wallet ~/cuzdan.json                     # bakiye ve açık işlem
./qbtc-wallet send -wallet ~/cuzdan.json -to <adres> -amount 12.5
./qbtc-wallet pending -wallet ~/cuzdan.json                  # son işlemin sonucu (kaydı kapatmaz; yeniden sorulabilir)
./qbtc-wallet pending -wallet ~/cuzdan.json -close           # sonucu gösterir ve sonuçlanan işlemin kaydını kapatır
```

Cüzdan dosyasını deponun dışında tutun (örneklerde ev dizini): depo dizinindeki bir cüzdan dosyası yanlışlıkla commit edilebilir.

| Komut | Ne yapar | Seçenekler |
|---|---|---|
| `new` | Ana sır üretir, şifreli cüzdan dosyasını yazar, yedek kodunu gösterir ve kâğıttan yeniden yazılmasını ister | `-wallet`, `-network` (testnet, regtest), `-password-file`, `-skip-backup-check` |
| `restore` | Yedek kodunu standart girdiden okur, türeyen adresi gösterir ve yeni bir cüzdan dosyası yazar | `-wallet`, `-password-file` |
| `backup` | Yedek kodunu yeniden gösterir; `-verify` ile kodu göstermez, kâğıttakini okuyup karşılaştırır | `-wallet`, `-password-file`, `-verify` |
| `address` | Adresi standart çıktıya yazar (dosyadan okur, parola istemez); `-verify` ile parolayı alır ve adresi ana sırdan türetir | `-wallet`, `-verify`, `-password-file` (yalnızca `-verify` ile) |
| `info` | Düğümün bildirdiği bakiyeyi ve varsa açık işlemin durumunu gösterir; hiçbir şeyi değiştirmez | `-wallet`, `-node`, `-allow-insecure-http` |
| `send` | Alıcı adresini denetler (`-to`: cüzdanın ağının adresi). Önceki işlemin kaydı duruyorsa durumunu gösterir ve durur; kayıt yoksa özeti gösterir, onay ve parola alır, imzalar ve gönderir | `-wallet`, `-to`, `-amount`, `-fee`, `-lifetime`, `-yes`, `-password-file`, `-node`, `-allow-insecure-http` |
| `pending` | Son işlemin sonucunu düğüme sorar ve gösterir; açıksa aynı işlemi yeniden gönderir. Kaydı kapatmaz, sonuç yeniden sorulabilir. `-close` ile, işlem onaylandıysa ya da süresi dolduysa sonucu yazdıktan sonra kaydı kapatır (kaydı kapatmanın tek yolu) | `-wallet`, `-close`, `-node`, `-allow-insecure-http` |

Tutarlar KUANT olarak, noktayla yazılır (`12.5`, `0.00001`); en çok 8 ondalık hane, virgül ve üstel yazım kabul edilmez. `-node` verilmezse `http://127.0.0.1:9001` (bu bilgisayardaki düğüm) kullanılır.

Parola terminalden yankısız okunur; betiklerde `-password-file` ile tek satırlık bir dosyadan. Parola ve yedek kodu komut satırı seçeneğiyle ya da ortam değişkeniyle alınmaz (süreç listesinde ve kabuk geçmişinde görünürdü). Yedek kodu standart girdiden okunur.

### Çıkış kodları

| Kod | Anlamı |
|---|---|
| 0 | Başarılı. `send`: işlem imzalandı ve düğüm onu havuzuna aldı; **henüz onaylanmadı**, sonucu `pending` söyler. `pending`: cüzdanın kaydı yok (açık işlem yok). `info` kayıt dursa da 0 verir (yalnızca bakar, hiçbir şeyi değiştirmez) |
| 1 | Hata. `send`'de bu çağrıda hiçbir işlem gönderilmedi (özette "evet" yazılmadıysa da 1). Okunamayan bir kayıt ve nonce'u harcanmış bir işlemin kaydı (aşağıda) da 1 verir ve elle çözülene kadar cüzdanı kilitli tutar; hata iletisi ne yapılacağını söyler |
| 2 | Kullanım hatası (eksik ya da yazımı bozuk seçenek) |
| 3 | `send`: **bu çağrıda işlem imzalanmadı**, çünkü önceki işlemin kaydı duruyor (işlem açık ya da sonuçlanmış ama kaydı henüz `pending -close` ile kapatılmamış) ya da düğümün havuzunda bu adresten, bu dosyada kaydı olmayan bir işlem bekliyor. `pending`: işlem açık (ya da havuzda kaydı olmayan bir işlem bekliyor) |
| 4 | `pending`: işlem **onaylanmış** (ödeme yapıldı). Kayıt durdukça her çağrıda yeniden verilir; `-close` ile kayıt da kapatılır |
| 5 | `pending`: işlemin **süresi dolmuş** (ödeme yapılmadı). Kayıt durdukça her çağrıda yeniden verilir; `-close` ile kayıt da kapatılır ve ödeme için `send` yeniden verilir |
| 6 | `send`: **bu çağrıda işlem imzalandı ve kaydedildi**, ama düğüm onu kabul etmedi ya da yanıtı alınamadı. İşlem son kullanma yüksekliğine kadar geçerlidir ve ağa ulaşmış olabilir: aynı ödemeyi yeniden göndermeyin, `pending` ile izleyin (aynı işlemi yeniden gönderir) |

`send`'in 3'ü ile 6'sı farklı şeyler söyler: 6'da bu çağrı bir işlem imzaladı; 3'te bu çağrı hiçbir şey imzalamadı. Ama 3'te **duran kayıt istediğiniz ödemenin kendisi olabilir**: yanıtını göremediğiniz ya da yarıda kesilen önceki bir çağrı onu imzalamıştır. Kayıttaki işlem açık ya da onaylanmışsa ve alıcısı ile tutarı istenenle aynıysa `send` bunu ayrıca yazar (`DİKKAT: ...`). Kaydı kapatıp aynı komutu yinelemeden önce `pending`'in gösterdiği işlem kimliğini, alıcıyı ve tutarı kendi isteğinizle karşılaştırın. Betikler `send`'in yazdığı işlem kimliğini saklamalı ve yeniden başladıklarında duran kaydı kendi son istekleriyle karşılaştırmalıdır: çıkış kodu tek başına bu ayrımı vermez.

4 ve 5'i yalnızca `pending` verir. Kayıt durdukça sonuç her çağrıda yeniden sorulabilir: `-close` verilmeyen `pending` hiçbir şeyi silmez, zamanlanmış görevde de çalıştırılabilir. Kaydı yalnızca `pending -close` kapatır; o andan sonra hiçbir komut sonucu yeniden söyleyemez (cüzdan işlem geçmişi tutmaz). `pending -close` önce sonucu yazar, sonra kaydı kapatır: yazım hata verirse kaydı kapatmaz ve 1 verir; çıktı bir dosyaya yönlendirilmişse kapatmadan önce onu diske indirir. Çıktı bir boruya gidiyorsa cüzdan yalnızca boruya yazabildiğini bilir, borunun öteki ucundaki programın sonucu saklayıp saklamadığını bilemez (ör. `tee` dolu diske yazamasa da kayıt kapanır); okuyucusu kapanmış bir boruya yazan komut ise sinyalle sonlandırılır (kabukta 141) ve kayıt durur. Geçerli sonuç, kaydı kapatan `pending -close` çağrısının kendi çıktısı ve çıkış kodudur: daha önce `pending` ile görülen sonuç, o arada başka bir komut kaydı kapatıp yeni bir işlem gönderdiyse başka bir işleme ait olabilir. `-close`'u sonucu gören kişi ya da sonucu kaydeden betik vermelidir: çıktısı ve çıkış kodu atılan bir `pending -close`'dan sonra ödemenin yapılıp yapılmadığı cüzdandan öğrenilemez. Bir `send`'in ardından `pending` 0 veriyorsa (kayıt yok) kaydı başka bir komut kapatmış ya da biri silmiştir: sonuç bu cüzdandan öğrenilemez, ödemeyi yinelemeden önce bakiyeleri denetleyin.

`send` kaydı hiçbir zaman kapatmaz ve kayıt dururken imzalamaz: yanıtını göremediği komutu yeniden veren kullanıcı, komutu kaç kez verirse versin ikinci bir ödeme değil, öncekinin durumunu görür. Yeni ödeme için önce `pending -close` ile sonuç görülüp kayıt kapatılır. Kalan pencere: kayıt kapatıldıktan sonra cüzdan o işlemi hatırlamaz ve aynı ödemeyi sonradan yeniden veren komut uyarı almaz. Sonucundan emin olmadığınız bir ödemeyi yinelemeden önce kendi bakiyenizi `info` ile, alıcının bakiyesini düğümün API'siyle (`/balance?address=<adres>`) denetleyin.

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
- Dosya önce aynı dizinde `.tmp-` ekli geçici bir adla yazılıp diske indirilir, asıl adını sabit bağla (hard link) alır: yarıda kesilen bir yazım asıl adda yarım dosya bırakmaz (geriye `.tmp-` ekli bir dosya kalabilir; silinebilir). Bu yüzden cüzdan dosyası sabit bağ destekleyen bir dosya sisteminde durmalıdır (FAT/exFAT olmaz). Bekleyen işlem kaydı da aynı yolla yazılır.
- Açarken kabul edilen sınırlar: dosya en çok 16 KiB; Argon2id için 1–16 geçiş, 1–16 iş parçacığı, en çok 1 GiB bellek (hazırlanmış bir dosya açılırken aşırı bellek ya da süre harcatamasın).
- `address` ve `info` adresi dosyadan okur, parolayla doğrulamaz: dosyayı değiştirebilen biri adresi de değiştirebilir. Parola isteyen her komut (`backup`, `send`, `address -verify`) adresi ana sırdan türetip dosyadakiyle karşılaştırır. Adresinizi başkasına vermeden önce `address -verify` ile doğrulayın (yedek kodunu ekrana getirmez).
- Parola kuralı (yalnızca yeni parolaya): en az 12 karakter, yalnızca yazdırılabilir ASCII (İngilizce harf, rakam, noktalama, boşluk). Türkçe harfler klavye düzenine ve terminal kodlamasına göre farklı baytlara dönüşebildiği için kabul edilmez. Dosyayı ele geçiren biri parolayı çevrimdışı ve sınırsız deneyebilir; Argon2id yalnızca her denemeyi pahalılaştırır. Parola gücü ölçülmez.
- Parola değiştirme komutu yoktur: `restore` ile yeni bir dosyaya yeni parolayla geri getirilir (eski dosya eski parolayla açılmaya devam eder; silinmelidir). **Önce eski dosyada `pending` ile açık işlem kalmadığını görün:** bekleyen işlem kaydı eski dosyanın yanında kalır, yeni dosyaya gelmez (aşağıda, "Kayıt dosyaya bağlıdır").

## Gönderim

`send` önce alıcı adresini (`-to`) cüzdanın ağının adresi olarak çözer: yazımı bozuk (sağlaması tutmayan), başka ağa ait ya da adres olmayan bir alıcıyla (hesap kimliğinin kendisi ve eski biçimli adres dahil) düğüme bağlanmadan durur (çıkış kodu 1) ve nedenini söyler. Bundan sonra alıcı, adresin gösterdiği hesaptır; imzadan önce hazırlanan işlemin alıcısı yeniden adrese çevrilir ve verilen adresle karşılaştırılır. Ardından sırasıyla:

1. Cüzdanın önceki işleminin kaydı duruyorsa durumunu düğüme sorar, gösterir ve durur (çıkış kodu 3): işlem açıksa aynı işlemi yeniden gönderir; sonuçlanmışsa (onaylanmış ya da süresi dolmuş) kaydı kapatmaz, `pending -close` ile kapatılmasını ister. Kayıttaki işlem istenenle aynı alıcıya ve aynı tutardaysa (ve süresi dolmamışsa) bunu ayrıca yazar: istenen ödeme büyük olasılıkla o işlemin kendisidir.
2. Düğümden sıradaki nonce'u, işlem politikasını ve bakiyeyi alır. Düğümün havuzunda bu adresten giden bir işlem bekliyorsa durur (çıkış kodu 3; aşağıda, "Kayıt dosyaya bağlıdır"). İsteği denetler ve özeti gösterir (alıcı adresi ayrıca önekten sonra beşer karakterlik gruplarla, gözle karşılaştırmak için).
3. "evet" yanıtını (`-yes` verilmediyse) ve parolayı alır. Özet, onay sorusuyla aynı yere (standart hata) yazılır: standart çıktısı bir dosyaya yönlendirilmiş komutta da kullanıcı neyi onayladığını görür. `-yes` ile özet standart çıktıya yazılır.
4. İşlemi `crypto/mldsa` ile imzalar ve imzayı düğümün kullandığı yolla (liboqs, `VerifyStateless`) doğrular. İki gerçekleme anlaşamazsa hiçbir şey gönderilmez.
5. Bekleyen işlem kaydını diske yazar (`<cüzdan dosyası>.pending.json`), **ardından** işlemi düğüme gönderir. Düğüm işlemi havuzuna aldıysa çıkış kodu 0'dır (onay değildir); kabul etmediyse ya da yanıtı alınamadıysa 6: kayıt durur, `pending` aynı işlemi yeniden gönderir.

Kurallar:

- **Ücret:** `-fee` verilmezse düğümün bildirdiği en az ücret ödenir. Cüzdan yerleşik en az ücretin (0.00001 KUANT) altında imzalamaz, düğüm daha azını bildirse de: öyle bir işlemi öteki düğümler havuzuna almaz. Düğüm yerleşik en az ücretin 100 katından fazlasını isterse cüzdan onu kendiliğinden ödemez; `-fee` ile açıkça verilmesi gerekir. Kullanıcının verdiği ücret bu sınırın üstündeyse özet uyarır.
- **Süre:** her işlemin zorunlu bir son kullanma yüksekliği vardır: düğümün ucu + `-lifetime` blok. Varsayılan yaklaşık 1 gün (60 saniyelik blokla 1440 blok), en az 120 blok, en çok yaklaşık 7 gün (10080 blok).
- **Saat sınırı:** son kullanma yüksekliği düğümün bildirdiği uçtan sayılır. Yalan söyleyen bir düğüm cüzdana çok ileri bir yükseklik imzalatıp işlemi elinde tutabilirdi; bu yüzden yükseklik bu bilgisayarın saatiyle sınırlanır (genesis zamanından bugüne geçen süreden kestirilen yükseklik + en uzun işlem süresi). Aşılırsa işlem imzalanmaz; düğüm ve bilgisayarın saati denetlenmelidir. Sınır, zincirin ilk bloğu genesis damgasından ne kadar sonra kazıldıysa o kadar gevşektir. Bugünkü testnet'in genesis damgası 2026-12-24 00:00 UTC'dir ve genesis aynı gün kazıldı (adres biçimi değişikliğiyle gelen sıfırlama): sınırın payı, zincirin ilk bloğunun bu damgadan ne kadar sonra kazıldığıdır. Yalan söyleyen bir düğüm orada son kullanma yüksekliği gerçek uçtan en uzun işlem süresi (yaklaşık 7 gün) artı bu pay kadar ileride olan bir işlem imzalatabilir. Dürüst düğümler öyle bir işlemi "son kullanma yüksekliği çok ileride" diye havuzuna almaz; cüzdan o yüksekliğe kadar kilitli kalır ve işlem o süre boyunca geçerlidir: bir madenci onu dilediği an bloğa alabilir (kullanıcının onayladığı ödemedir, başka bir ödemeye dönüşmez). Mainnet'te genesis lansman anında üretildiği için sınır sıkıdır.

### Bekleyen işlem kaydı ve tek açık işlem kuralı

Kayıt, cüzdanın imzaladığı ve kaydı henüz kapatılmamış son işlemidir. Ağa hiçbir şey gönderilmeden önce yazılır; işlem sonuçlanıp (onay ya da süre dolumu) kaydı `pending -close` ile kapatılana kadar durur. **Kayıt dururken cüzdan yeni işlem imzalamaz.** Gerekçe: düğümün yanıtı kaybolan bir gönderim "olmadı" sanılıp aynı ödeme yeniden imzalanırsa, ikisi de geçerli iki işlem doğar ve alıcıya iki kez ödenir. Bu kuralla yeniden verilen komut aynı işlemi (aynı imzalı baytları) yeniden gönderir; ikinci bir ödeme doğmaz.

**Kayıt dosyaya bağlıdır.** Kayıt cüzdan dosyasının yanındaki dosyadır (`<cüzdan dosyası>.pending.json`); cüzdana değil, o dosyanın yoluna bağlıdır. Kaydın adı, cüzdan dosyasının komuta verilen yolundan türetilir: cüzdan dosyasını taşır ya da yeniden adlandırırsanız kaydı da aynı dizine ve yeni adla (`<yeni ad>.pending.json`) taşıyın; cüzdana sembolik bağ üzerinden erişmek de başka bir dosya kullanmak gibidir (kayıt bağın yanında aranır). Aynı cüzdanın başka bir dosyası (yedek kodundan `restore` ile açılan ya da kopyalanan dosya) kaydı görmez. Bu yüzden `send`, kaydı olmayan dosyada düğümün havuzuna da bakar: bu adresten giden bir işlem bekliyorsa yeni işlem imzalamaz (çıkış kodu 3); `info` ve `pending` aynı durumu gösterir. Bu denetimin sınırı vardır: düğümün sözüdür ve yalnızca havuzda *bekleyen* işlemi görür. Başka bir kopyadan gönderilip çoktan onaylanmış bir ödemeyi ya da bağlanılan düğümün havuzunda olmayan bir işlemi (ağa hiç ulaşmamış ya da yalnızca başka düğümlerde bekleyen) göstermez. Havuzdaki işlem sonuçlandığında kayıtsız dosya yalnızca "açık işlem yok" der; o işlemin onaylandığını da süresinin dolduğunu da bilmez. Kayıtsız dosyadan verilen `send` 3'le durduysa ve havuzdaki işlem o ödemenin kendisiyse, havuz boşaldıktan sonra aynı komutu yinelemek **ikinci bir ödemedir**. Yanıtını göremediğiniz bir ödemeyi başka bir dosyadan yeniden göndermeyin: gönderdiğiniz dosyada `pending` ile sonucu izleyin; o dosya elinizde değilse önce `info` ile bakiyeyi denetleyin ve ödemenin alıcıya ulaşıp ulaşmadığını öğrenin.

Aynı cüzdan dosyasıyla aynı anda birden çok komut çalıştırmayın (ör. zamanlanmış bir `pending -close` ile elle verilen `send`; onay sorusunda bekleyen bir `send` de çalışan bir komuttur). `pending -close`, sonucunu gösterdiği kaydın yerinde bu arada başka bir işlemin kaydını bulursa ona dokunmaz ve hata verir (gösterdiği sonuç önceki işleme aittir; komutu yeniden verin); kaydı bu arada başka bir komut kapattıysa sonucu yine bildirir. Süreçler arası kilit yoktur.

`pending` (ve `send`'in ilk adımı) düğüme önce ucunu, sonra işlemi sorar:

| Durum | Koşul | Ne olur |
|---|---|---|
| ONAYLANDI | İşlem düğümün ana zincirinde (en az 1 onay) | `pending`, `send` ve `info` bildirir; `pending -close` sonucu yazar ve kaydı kapatır |
| AÇIK | Zincirde değil ve uç, son kullanma yüksekliğini 6 bloktan fazla geçmemiş | Kayıt durur; uç son kullanma yüksekliğinin altındaysa aynı işlem yeniden gönderilir |
| SÜRESİ DOLDU | Zincirde değil ve uç, son kullanma yüksekliğini 6 bloktan fazla geçmiş | Bu ödeme yapılmadı. `pending`, `send` ve `info` bildirir; `pending -close` sonucu yazar ve kaydı kapatır |

- Altı blokluk pay (`wallet.ExpiryDepth`): uç son kullanma yüksekliğine vardığında işlem o zincire giremez, ama sığ bir reorg onu son anda içeren bir dalı öne geçirebilir. Cüzdan "ödeme yapılmadı" deyip ikincisini imzaladıktan sonra ilki de onaylanmasın diye süre dolumu, uç son kullanma yüksekliğini altı bloktan fazla geçince (yedinci blokta) ilan edilir.
- **Nonce'u harcanmış işlem.** Süresi dolan ve onaylanmayan işlemin nonce'u harcanmamış olmalıdır. İşlem zincirde görünmüyor ama düğümün bildirdiği sıradaki nonce onu geçmişse cüzdan "ödeme yapılmadı" demez: hata verir (çıkış kodu 1), kaydı yerinde bırakır ve yeni işlem imzalamaz. İki olasılık vardır. (a) İşlem aslında onaylanmıştır ve işlem sorgusunu düğüm değil, araya giren bir sunucu yanıtlıyordur: başka bir düğümle (`-node`) yeniden deneyin. (b) Aynı nonce'la başka bir işlem gönderilmiştir: cüzdanın başka bir kopyası göndermiştir ya da bu işlem eski bir nonce'la imzalanmıştır (ör. önceki ödemenizin bloğunu henüz almamış, zincirin gerisinde kalmış bir düğümle verilen `send`; ya da onay sorusunda bekletilirken aynı cüzdandan başka bir ödeme gönderilen `send`). O zaman her düğüm aynı yanıtı verir, işlem hiçbir zaman onaylanmaz ve **kayıt kendiliğinden kapanmaz**. Düğümün sıradaki nonce'u havuzunda bekleyen işlemleri de sayar: öteki işlem henüz onaylanmamış, havuzda bekliyor olabilir (`info`: "Havuzda bekleyen: giden" sıfırdan büyüktür). Öyleyse kaydı silmeden önce o işlemin sonuçlanmasını bekleyin. Hata iletisi işlemi (kimlik, alıcı, tutar) ve kayıt dosyasının yolunu yazar: havuz boşaldıktan sonra alıcının bakiyesine bakarak ödemenin (ör. öteki kopyadan) yapılıp yapılmadığını kendiniz doğrulayın ve kayıt dosyasını elle silin. Bu duruma düşmemek için senkronizasyonu süren bir düğümle `send` vermeyin ve onay sorusunda bekleyen bir `send` varken aynı cüzdandan başka ödeme göndermeyin.
- **Takılan işlem için değiştirme ya da iptal komutu yoktur.** Düğümün reddettiği (ör. ilk gönderimde 400; `send` 6 verir) ya da hiç onaylanmayan bir işlem, süresi dolup altı bloktan fazla geçene kadar cüzdanı kilitli tutar: varsayılan sürede yaklaşık bir gün. Özet bu süreyi gösterir; `-lifetime` ile kısaltılır (en az 120 blok, yaklaşık iki saat). Aynı nonce ile değiştirme/iptal sonraki işlerdendir.
- Son kullanma yüksekliğine 100 bloktan az kala, işlemi elinde tutmayan düğümler yeniden gönderimi reddeder (havuzun kabul marjı); işlemi zaten tutan düğüm "zaten biliyor" yanıtını verir. İkisi de kaydı değiştirmez.
- Kayıt dosyası elle silinirse kilit kalkar; işlem hâlâ geçerliyse ikinci bir ödeme imzalanabilir. Yalnızca işlemin onaylanmayacağından emin olunduğunda ve riski bilerek yapılmalıdır. Bozulan bir kaydı hiçbir komut silmez ve cüzdan o durumda imzalamaz; hata iletisi kaydın yerini ve ne yapılacağını söyler. Test ağı sıfırlanırsa (yeni genesis) eski zincirde imzalanmış işlemin kaydı "geçersiz" görünür, çünkü imza genesis'e bağlıdır: o işlem yeni zincirde geçemez, kayıt silinebilir. Adres biçimi değişmeden önceki sürümün yazdığı kayıt (sürüm 1, göndereni eski biçimli adres) hiç okunmaz: hata nedeni ve dosyanın yolunu söyler; test ağları o değişiklikle sıfırlandığı için o işlem yeni zincirde geçemez ve dosya elle silinebilir.
- Kayıt (sürüm 2) işlemin tamamını (imzasıyla) taşır, gizli veri içermez; her okunuşta biçimi, ağı, imzası, göndereni ve kimliği yeniden doğrulanır. İşlem kayıtta zincirdeki biçimiyle durur: gönderen ve alıcı adres metni değil hesap kimliğidir (imza o gövdenin üzerindedir); komutlar alıcıyı adres olarak gösterir.
- Kayıt asıl adında ya hiç yoktur ya da tamdır (geçici adla yazılıp sabit bağla yerine konur): yarıda kesilen bir gönderim okunamayan yarım kayıt bırakıp cüzdanı kilitlemez. Kaydın dizin girdisi diske indirilemezse kayıt geri alınır ve işlem gönderilmez (geri de alınamazsa hata iletisi kaydın yerinde kalmış olabileceğini söyler; `pending` ile bakın).

## Düğüme güven

Cüzdan başlık zincirini kendisi doğrulamaz: bakiye, sıradaki nonce, ucun yüksekliği, bir işlemin zincirde olup olmadığı ve süresinin dolduğu **düğümün sözüdür**. Kendi düğümünüzü kullanın.

Bağlanılan düğüm (ya da şifresiz bağlantıda aradaki biri) şunları yapabilir:

- Bakiyeyi yanlış gösterebilir; gönderilen işlemi yaymayıp elinde tutabilir ve son kullanma yüksekliğine kadar dilediği an yayabilir.
- Onaylanmamış bir işlem için "onaylandı" diyebilir: kullanıcı ödemenin yapıldığını sanar ve kaydı kapatır.
- Onaylanabilecek bir işlem için ucu ileride göstererek "süresi doldu" dedirtebilir: kullanıcı kaydı kapatıp ödemeyi yeniden imzalarsa ve ilk işlem de sonradan onaylanırsa alıcıya iki kez ödenir.
- Onaylanamayacak bir işlem imzalatıp cüzdanı kilitleyebilir: ileri ya da çoktan harcanmış bir nonce ya da (saat sınırı içinde) ileri bir uç bildirerek. İleri nonce'lu ya da ileri uçlu işlem süresi dolana kadar yeni işlem imzalanmasını engeller: varsayılan sürede yaklaşık bir gün, ileri uçla en uzun işlem süresi (yaklaşık 7 gün) artı saat sınırının payı kadar (yukarıda, saat sınırı). Harcanmış nonce'la imzalanan işlemin kaydı süre dolunca da kendiliğinden kapanmaz, elle silinir (yukarıda, nonce'u harcanmış işlem); zincirin gerisinde kalmış dürüst bir düğüm de aynı sonucu doğurur. Para kaybı olmaz.
- Havuzunda bekleyen işlemi gizleyerek, kaydı olmayan bir kopyanın ikinci bir ödeme imzalamasına yol açabilir (yukarıda, "Kayıt dosyaya bağlıdır").

Şunları yapamaz: anahtarı ya da ana sırrı öğrenemez (ikisi de bilgisayardan çıkmaz), imzalı bir işlemin alıcısını, tutarını ya da ücretini değiştiremez, cüzdanın imzalamadığı bir işlemi geçerli kılamaz.

Cüzdanın kendi denetimleri:

- Düğüm adresi yalnızca şema ve sunucudur. Şifresiz `http` yalnızca bu bilgisayardaki düğüme (localhost ya da geri döngü adresi) açılır; başka sunucuya `https` gerekir (`-allow-insecure-http` riski bilerek kaldırır). Yönlendirmeler izlenmez, ortamdaki vekil sunucu (`HTTP_PROXY`) kullanılmaz.
- Düğüme bağlanan her komut (`info`, `send`, `pending`) düğümün genesis'ini cüzdanın ağınınkiyle karşılaştırır. Bu yanlış ağa bağlanma hatasını yakalar, kötü niyetli düğüme karşı koruma değildir (imzalar zaten ağa ve genesis'e bağlıdır, başka ağda geçmez).
- Düğüme işlemin adresli görünümü gönderilir (gönderen ve alıcı adres metni); düğüm onları hesap kimliğine çevirir ve imzayı o kimlikleri taşıyan gövdeye karşı doğrular. Düğümün döndürdüğü işlem kimliği cüzdanın imzaladığı işleminkiyle karşılaştırılır.
- Yanıtlar tutarlılık için denetlenir (sorulan adres, negatif olmayan tutarlar, politika aralıkları, gönderilen işlemin kimliği); en çok 1 MiB okunur, istek başına 20 saniye beklenir. Düğüm "çok fazla istek" (429) derse en çok üç kez yeniden denenir.
- Süresi dolan bir işlem için "ödeme yapılmadı" denmeden önce düğümün bildirdiği sıradaki nonce işleminkiyle karşılaştırılır (yukarıda); işlem sorgusunu düğüm yerine yanıtlayan bir ara sunucunun "bulunamadı" yanıtı tek başına ödemeyi yapılmamış saydırmaz.
- Düğümden gelen metin ekrana yazılmadan önce terminali etkileyebilecek karakterlerden arındırılır.

## Sınırlar

- Cüzdanın tek adresi vardır; işlem geçmişi tutulmaz: kayıt `pending -close` ile kapatıldıktan sonra o işlemin sonucu cüzdandan yeniden öğrenilemez ve aynı ödemeyi yineleyen komut uyarı almaz.
- Aynı cüzdanın birden çok dosyası (kopya, `restore`) birbirinin açık işlemini bilmez; koruma düğümün havuzuna bakmakla sınırlıdır ("Kayıt dosyaya bağlıdır"). Aynı dosyayı aynı anda kullanan komutlar arasında kilit yoktur.
- Adresin yazım denetimi yanlış yazılan adresi yakalar; doğru yazılmış ama başkasına ait adresi yakalamaz (yukarıda, "Adres"). Adres ve işlem not ya da ödeme etiketi taşımaz (kullanıcı kararı 2026-12-24): bir borsa yatırımları yalnızca müşteri başına adresle ayırabilir.
- Bir onay kesinlik değildir: reorg onaylanmış işlemi zincirden düşürebilir; kayıt ilk onaydan sonra kapatılabildiği ve kapanan kayıt saklanmadığı için cüzdan bunu izlemez. Altı bloktan derin bir reorg "süresi doldu" denen bir işlemi de zincire sokabilir.
- Yalnızca Linux; cgo ve liboqs gerekir. Çevrimdışı imzalama (anahtarın ağa bağlı olmayan bilgisayarda durması) yoktur.
- Bellekteki sırların silinmesi en iyi çabadır: Go çalışma zamanının ve `crypto/mldsa` anahtarının tuttuğu kopyalar silinemez; bellek takas alanına yazılabilir, çekirdek dökümüne girebilir.
- Parola sorulurken Ctrl-C ile çıkılırsa terminal yankısız kalabilir: `stty echo` ya da `reset`.
- İzinleri uygulamayan dosya sistemlerinde (ör. WSL'de Windows sürücüleri) 0600 korunmaz; dosyayı oluşturan ve parolayla açan komutlar uyarır. Sabit bağ desteklemeyen dosya sistemlerinde (FAT/exFAT) cüzdan dosyası ve bekleyen işlem kaydı yazılamaz.
- Düğümün API'si hataları metin olarak verir; cüzdan durum kodlarına (ör. 409) dayanır.

## Sınama

```bash
go test -race -count=1 ./wallet/ ./cmd/qbtc-wallet/ ./address/ ./apitx/
python3 -I scripts/cuzdan_vektor.py
python3 -I scripts/adres_vektor.py denetle address/testdata/vectors.json
```

Testler düğümün gerçek API'si, havuzu ve regtest zinciriyle koşar: yanıtı kaybolan gönderim, ulaşılamayan düğüm, süresi dolan işlem, kaydı olmayan kopyadan gönderim, nonce'u başka bir kopyanın harcadığı işlem, kaydı bu arada değiştiren başka süreç, sonucu yazılamayan `pending -close`, yalan söyleyen düğüm (sahte uç, nonce, bakiye, ücret), yazımı bozuk, başka ağa ait ya da eski biçimli alıcı adresi, önceki sürümün cüzdan dosyası ve bekleyen işlem kaydı ve bozulmuş dosyalar dahil. CI ayrıca cüzdan ikilisini gerçek Argon2id parametreleriyle düğümsüz uçtan uca çalıştırır (ürettiği adresi bağımsız betikle de çözer) ve cüzdanın imzasını, derlemenin sabitlendiği liboqs 0.15.0'a ek olarak 0.12.0, 0.13.0 ve 0.14.0 ile de doğrular.

## Mainnet'ten önce

1. **Adres biçimi kapandı (kullanıcı kararları 2026-12-24; yukarıda, "Adres").** Kalanlar: `kuant` önekinin başka bir zincirin önekiyle çakışmadığının ortak kayıtta (SLIP-0173) denetlenmesi ve kaydedilmesi; "KUANT" adı için marka araştırması; ödeme bağlantısı ve QR biçimi tanımlanmadı. Not (memo) ya da ödeme etiketi eklenmeyecek (kullanıcı kararı 2026-12-24).
2. **Mainnet kilidinin kalkması:** `wallet.CheckNetwork`'e mainnet eklendiği an yedek kodu (sürüm 1), türetme etiketi ve dosya biçimi donar. O zamana kadar bulunan biçim hataları serbestçe düzeltilir. Başlatıcının ilk blokların ödül adresini ne zaman ve hangi sürümle üreteceği lansman hazırlığında kararlaştırılır.
3. Saat sınırının lansmandaki blok hızıyla (ASERT başlangıcı) uyumu lansman provasında denetlenir. Testnet adres biçimi değişikliğiyle sıfırlandı ve genesis damgası kazıldığı güne (2026-12-24) alındı; saat sınırının payı artık zincirin ilk bloğunun damgadan ne kadar sonra kazıldığıdır.
4. **Kapatılan son kaydın saklanması** (çift ödemeye karşı kalan pencereler). Cüzdan kapattığı son işlemi ve sonucunu saklamaz; bu yüzden (a) kayıt kapatıldıktan sonra ödemenin yapılıp yapılmadığı cüzdandan öğrenilemez ve aynı ödemeyi yineleyen komut uyarı almaz, (b) zincirin gerisinde kalmış bir düğümün bildirdiği eski nonce'la imza atılabilir ve o kayıt elle silinir, (c) "süresi doldu" denen bir işlemin derin bir reorgla sonradan onaylanması fark edilmez. Son kaydı ve sonucunu saklayan, yeni imzadan önce onu yeniden doğrulayan, aynı alıcıya aynı tutarı yineleyen ödemede uyaran ve betikler için yinelenen isteği tanıyan bir istek kimliği (ör. `send -id`) sunan tasarım mainnet'ten önce kararlaştırılır (kullanıcı kararı).
5. Sonraki işler: aynı nonce ile değiştirme/iptal, aynı cüzdan dosyası için süreçler arası kilit, imzadan hemen önce nonce'un düğüme yeniden sorulması (onay sorusunda bekleyen `send`), kayıtsız kopyanın havuzdaki işlemin sonucunu izlemesi, bekleyen işlem kaydının genesis'i taşıması, çevrimdışı imzalama, birden çok adres, başlık zincirini doğrulayan hafif istemci, API'de makinece okunur hata kodları, Linux dışı ve cgo'suz cüzdan, bağımsız güvenlik incelemesi.
