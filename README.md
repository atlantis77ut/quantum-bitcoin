[English](README.en.md)

# KuantBTC

Kuantuma dayanıklı imzalı, iş ispatı (PoW) tabanlı bir Layer-1 prototipi. Go ile yazılmıştır.

> **Durum: prototip, mainnet başlamadı.** Mainnet genesis'i henüz üretilmedi; düğüm mainnet'te çalışmayı reddeder. Testnet ve regtest geliştirme içindir. Bu yazılımla değeri olan hiçbir şey saklanmamalıdır. Lansman hazırlığının durumu: [docs/LANSMAN.md](docs/LANSMAN.md).

## Özellikler

- **İmza:** ML-DSA-65 (FIPS 204), [liboqs](https://github.com/open-quantum-safe/liboqs) üzerinden (cgo). Düğüm açılışta kütüphanenin ML-DSA-65'i doğru uyguladığını sabit bir bilinen-yanıt vektörüyle denetler; geçemezse çalışmaz.
- **İş ispatı:** Autolykos v2 (Ergo'nun fonksiyonu) zincire özgü sabitlerle; tablo 2^26 eleman (2 GiB), tablo tohumu günde bir değişir. Blok kimliği 96 baytlık başlığın SHA256d özetidir; iş ispatı ondan ayrı denetlenir (isabet ≤ hedef). Zincire özgü sabitler hazır kazıcıları ve kiralama pazarını dışarıda bırakır; bu bir güvenlik önlemi değildir ([docs/GUVENLIK-VARSAYIMLARI.md](docs/GUVENLIK-VARSAYIMLARI.md)).
- **Blok süresi:** 60 saniye. Zorluk her blokta ASERT ile ayarlanır (yarı ömür 2 saat).
- **Emisyon:** premine yok. İlk 20.000 blokta doğrusal artan ödül, sonra blok başına 5 KUANTBTC; 2.100.000 blokta bir yarılanma; blok başına 0,1 KUANTBTC kuyruk ödülü. Kazım ödülü 240 blok sonra harcanabilir.
- **Adresler:** Bech32m; ağ öneki (`kuant1…`, testnet `tkuant1…`, regtest `rkuant1…`) ve yazım denetimi taşır ([docs/CUZDAN.md](docs/CUZDAN.md), "Adres"). Zincire adres değil, gösterdiği hesap kimliği yazılır. Ödeme bağlantısı (`kuantbtc:<adres>?amount=12.5`) deneyseldir ve yalnızca test ağlarında çalışır ([docs/CUZDAN.md](docs/CUZDAN.md), "Ödeme bağlantısı").
- **İşlemler:** her işlemin zorunlu bir son kullanma yüksekliği vardır.
- **Zincir seçimi:** en çok birikmiş iş.
- **Depolama:** LevelDB; durum güncellemeleri atomik batch'lerle yazılır.
- **Kazım:** çok çekirdekli CPU kazıcısı ve açık kaynak OpenCL GPU kazıcısı (`-tags opencl`).

Uzlaşma kararları ve gerekçeleri: [CLAUDE.md](CLAUDE.md) ("Dondurulmuş uzlaşma kararları") ve [docs/MAINNET-ONCESI.md](docs/MAINNET-ONCESI.md). Güvenlik varsayımları: [docs/GUVENLIK-VARSAYIMLARI.md](docs/GUVENLIK-VARSAYIMLARI.md).

## Derleme

Gerekenler: Linux, Go 1.27.5 ya da sonrası (1.21 ve üstü bir Go gereken sürümü kendisi indirir), C derleyicisi (cgo), CMake, Ninja, pkg-config ve OpenSSL geliştirme paketi (`libssl-dev`). liboqs 0.15.0 `/usr/local` altına kurulmalıdır.

Hepsini tek adımda yapan betik: `bash scripts/kur.sh` (eksik paketleri söyler, sabitlenmiş liboqs'u kurar, ikilileri derler; [docs/TESTNET.md](docs/TESTNET.md)). Elle:

```bash
git clone --branch 0.15.0 --depth 1 https://github.com/open-quantum-safe/liboqs /tmp/liboqs
cmake -S /tmp/liboqs -B /tmp/liboqs/build -GNinja \
  -DBUILD_SHARED_LIBS=ON -DOQS_BUILD_ONLY_LIB=ON -DOQS_USE_OPENSSL=OFF \
  -DOQS_MINIMAL_BUILD="SIG_ml_dsa_65" -DCMAKE_INSTALL_PREFIX=/usr/local
sudo ninja -C /tmp/liboqs/build install && sudo ldconfig

go mod download   # go list aşağıda modülün yolunu ancak indirildikten sonra verir
export PKG_CONFIG_PATH="$(go list -m -f '{{.Dir}}' github.com/open-quantum-safe/liboqs-go)/.config:/usr/local/lib/pkgconfig"
go build -o qbtc .
```

GPU kazıcısı için OpenCL geliştirme paketleri (ör. `ocl-icd-opencl-dev`, `opencl-headers`) ve bir OpenCL sürücüsü gerekir: `go build -tags opencl -o qbtc .`

## Çalıştırma

```bash
./qbtc -network regtest                  # yerel deneme ağı
./qbtc -network testnet -api 127.0.0.1:9001 # testnet, gömülü listedeki düğümlere bağlanarak
./qbtc -network regtest -mine <adres>    # kazım; ödül <adres>'e (o ağın adresi, regtest'te rkuant1...)
./qbtc -gpu-list                         # OpenCL aygıtları (-tags opencl)
./qbtc -bench-hashrate 30s               # KuantBTC başlığında hashrate ölçümü
```

Herkese açık testnet deneme amaçlıdır, parasının değeri yoktur ve sıfırlanabilir; katılım, kararlar ve işletme: [docs/TESTNET.md](docs/TESTNET.md).

Varsayılan ağ testnet'tir. Bütün bayraklar: `./qbtc -h`. Veri dizini varsayılan olarak `qbtc_<ağ>_db`'dir. Şema sürümü değiştiğinde eski veri dizinleri açılmaz; silinip yeniden başlatılmalıdır.

HTTP API varsayılan olarak yalnızca bu bilgisayarı dinler (`-api 127.0.0.1:9001`). Eski sürümler bayraksız bütün ağ arayüzlerini dinliyordu: API'ye başka bir makineden bağlanıyorsanız güncellerken adresi açıkça verin (ör. `-api :9001`); API'de kimlik doğrulaması olmadığından erişimi güvenlik duvarıyla sınırlayın ve `-tls-cert`/`-tls-key` kullanın.

## Cüzdan

Komut satırı cüzdanı ayrı bir ikilidir; anahtarı bu bilgisayarda tutar ve işlemleri bir düğümün API'si üzerinden gönderir. **Bu sürüm yalnızca test ağlarında cüzdan açar** ve bağımsız bir güvenlik incelemesinden geçmedi.

```bash
go build -o qbtc-wallet ./cmd/qbtc-wallet
./qbtc-wallet new -wallet ~/cuzdan.json -network testnet   # yedek kodunu gösterir; kâğıda yazın
./qbtc-wallet info -wallet ~/cuzdan.json                   # bakiye (varsayılan düğüm http://127.0.0.1:9001)
./qbtc-wallet send -wallet ~/cuzdan.json -to <adres> -amount 12.5
./qbtc-wallet address -wallet ~/cuzdan.json -uri -amount 12.5   # ödeme bağlantısı (deneysel)
./qbtc-wallet pending -wallet ~/cuzdan.json -close         # ödemenin sonucu; sonraki ödemeden önce kaydı kapatır
```

Cüzdan dosyasını deponun dışında tutun (örnekte ev dizini). Cüzdan kapattığı ödemeleri yanındaki geçmiş dosyasında saklar ve aynı ödemeyi kendiliğinden ikinci kez imzalamaz; betikler her ödemeye bir kimlik verir (`send -id`). Komutlar, çıkış kodları, yedek kodu, dosya biçimleri, çift ödemeye karşı koruma, düğüme güven ve sınırlar: [docs/CUZDAN.md](docs/CUZDAN.md).

## Blok gezgini

Salt-okunur blok gezgini de ayrı bir ikilidir: bir düğümün API'sini okur ve blokları, işlemleri, hesapları ve ağ durumunu tarayıcıda gösterir. Bağlı olduğu düğüme güvenir, zinciri kendisi doğrulamaz.

```bash
go build -o qbtc-explorer ./cmd/qbtc-explorer
./qbtc-explorer -network testnet   # http://127.0.0.1:8080 (varsayılan düğüm http://127.0.0.1:9001)
```

Kararlar, sınırlar ve dışarıya açma: [docs/GEZGIN.md](docs/GEZGIN.md).

## Madencilik havuzu

Havuz sunucusu ve ona bağlanan kazıcı ayrı ikililerdir. Havuz işi düğümün kazım arayüzünden (`-mining-api`, varsayılan kapalı, erişim anahtarı zorunlu) alır, kazıcıların paylarını doğrular ve sayar. Para göndermez: ödül düğümde ayarlanan adrese gider, dağıtımı işletmeci yapar.

```bash
go build -o qbtc-pool ./cmd/qbtc-pool && go build -o qbtc-miner ./cmd/qbtc-miner
(umask 077 && openssl rand -hex 32 > ~/kazim-anahtari)
./qbtc -network testnet -mining-api 127.0.0.1:9101 -mining-address <havuz adresi> -mining-token-file ~/kazim-anahtari
./qbtc-pool -network testnet -token-file ~/kazim-anahtari
./qbtc-miner -network testnet -address <kazıcının adresi>   # GPU: -tags opencl ile derleyip -gpu
```

Kararlar, protokol, sınırlar, dışarıya açma ve havuza güven: [docs/HAVUZ.md](docs/HAVUZ.md).

## Testler

```bash
go vet ./... && go test -race -count=1 ./...
python3 -I scripts/genesis_vektor_test.py
python3 -I scripts/lansman_commit_denetle_test.py
python3 -I scripts/lansman_test.py
python3 -I scripts/cuzdan_vektor.py
python3 -I scripts/adres_vektor_test.py
python3 -I scripts/odeme_baglantisi_vektor_test.py
python3 -I scripts/testnet_dosyalari_test.py
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) bunlara ek olarak biçim denetimi, açılış denetiminin uçtan uca sınaması, düğüm ve cüzdan ikililerinin regtest'te birlikte uçtan uca sınaması (`scripts/uctan_uca.py`, [docs/CUZDAN.md](docs/CUZDAN.md)), düğüm ve blok gezgini ikililerinin aynı biçimde sınaması (`scripts/gezgin_uctan_uca.py`), düğüm, havuz ve kazıcı ikililerinin birlikte sınaması (`scripts/havuz_uctan_uca.py`), GPU çekirdeğinin pocl üzerinde doğruluğu ve genesis vektörlerinin Go kodundan bağımsız Python hesabını çalıştırır.

## Depo düzeni

| Dizin | İçerik |
|---|---|
| `core/` | Blok, zincir, bakiye defteri, zorluk, emisyon, mempool, lansman dosyası |
| `crypto/` | ML-DSA-65 anahtarları ve açılış denetimi |
| `wallet/`, `cmd/qbtc-wallet/` | Komut satırı cüzdanı: kitaplık ve ikili |
| `address/` | Adres metni: Bech32m, ağ öneki, yazım denetimi |
| `explorer/`, `cmd/qbtc-explorer/` | Salt-okunur blok gezgini: kitaplık ve ikili |
| `pool/`, `cmd/qbtc-pool/`, `cmd/qbtc-miner/` | Madencilik havuzu: sunucu, pay kaydı, protokol ve havuza bağlanan kazıcı |
| `workapi/` | Düğümün kazım arayüzünün istek ve yanıt biçimi |
| `payuri/` | Ödeme bağlantısı: ayrıştırıcı ve üretici (deneysel, uzlaşma dışı) |
| `apitx/` | İşlemin HTTP API'sindeki görünümü (adresli) |
| `network/` | HTTP API ve P2P |
| `gpu/` | OpenCL kazıcısı ve çekirdek üreteci |
| `scripts/` | Bağımsız vektör betikleri, ölçüm betikleri, lansman betiği, kurulum betiği |
| `deploy/` | Testnet düğümü ve gezgini için systemd ve nginx dosyaları |
| `docs/` | Tasarım notları ve kılavuzlar (Türkçe) |

Doküman ve yorumlar Türkçedir; kod, tanımlayıcılar ve commit mesajları İngilizcedir.

## Güvenlik

Bu yazılım bağımsız bir güvenlik denetiminden geçmedi. Özel bir güvenlik bildirim kanalı lansmandan önce duyurulacaktır. O zamana kadar bir açık bulursanız ayrıntısını ve istismar yolunu herkese açık yazmadan, yalnızca "güvenlik bildirimi var" diyen bir issue açın.

## Lisans

[MIT](LICENSE). Bağımlılıklar kendi lisanslarıyla gelir: liboqs ve liboqs-go MIT (liboqs içindeki bazı üçüncü taraf parçalar kendi alt dizinlerindeki lisanslarla), goleveldb BSD-2-Clause, snappy BSD-3-Clause. liboqs depoya dahil değildir; ayrıca kurulur.
