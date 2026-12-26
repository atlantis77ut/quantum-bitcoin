#!/usr/bin/env bash
# KuantBTC'yi kaynaktan derler: sabitlenmiş liboqs'u kurar, beş ikiliyi derler ve sonucu dener
# (docs/TESTNET.md). Paket kurmaz, sistem ayarı değiştirmez, hiçbir şeyi başlatmaz.
#
# Kullanım: scripts/kur.sh [-o KLASÖR] [-p ÖNEK] [--gpu]
#   -o KLASÖR  ikililerin yazılacağı klasör (varsayılan: depo kökü)
#   -p ÖNEK    liboqs'un kurulacağı önek (varsayılan: /usr/local, sudo ister). Yazılabilen bir
#              klasör (ör. ~/kuantbtc-kitaplik) verilirse sudo gerekmez; ikililer kitaplığı orada arar.
#   --gpu      düğümü ve havuz kazıcısını OpenCL desteğiyle derler (-tags opencl)
# Çıkış kodları: 0 kuruldu ve denendi, 1 bir adım başarısız, 2 yanlış kullanım ya da eksik gereksinim.
set -euo pipefail

# .github/workflows/ci.yml ile aynı olmalıdır (scripts/testnet_dosyalari_test.py denetler).
LIBOQS_VERSION="0.15.0"
LIBOQS_COMMIT="97f6b86b1b6d109cfd43cf276ae39c2e776aed80"

hata() { echo "kur.sh: $1" >&2; exit "${2:-1}"; }

kok=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cikti=$kok
onek=/usr/local
etiket=()
while [ $# -gt 0 ]; do
  case "$1" in
    -o) [ $# -ge 2 ] && [ -n "$2" ] || hata "-o bir klasör ister" 2; cikti=$2; shift 2 ;;
    -p) [ $# -ge 2 ] && [ -n "$2" ] || hata "-p bir klasör ister" 2; onek=$2; shift 2 ;;
    --gpu) etiket=(-tags opencl); shift ;;
    -h|--help) sed -n '2,11p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) hata "bilinmeyen seçenek: $1 (-h yardım)" 2 ;;
  esac
done
[ "$(uname -s)" = Linux ] || hata "yalnızca Linux desteklenir (Windows'ta WSL 2 içinde çalıştırın)" 2

# 1. Gereksinimler: hepsi birden bildirilir.
eksik=()
for k in git go cc cmake ninja pkg-config; do
  command -v "$k" >/dev/null || eksik+=("$k")
done
# baglanir BAŞLIK KİTAPLIK: derleyici başlığı ve kitaplığın geliştirme dosyasını buluyor mu?
baglanir() {
  printf '#include <%s>\nint main(void) { return 0; }\n' "$1" |
    cc ${CGO_CFLAGS:-} -x c - ${CGO_LDFLAGS:-} "-l$2" -o /dev/null 2>/dev/null
}
if command -v cc >/dev/null; then
  baglanir stddef.h crypto || eksik+=("OpenSSL geliştirme paketi")
  if [ ${#etiket[@]} -gt 0 ]; then baglanir CL/cl.h OpenCL || eksik+=("OpenCL geliştirme paketi"); fi
fi
# Go 1.21'den eskisi gereken sürümü indiremez; liboqs kurulmadan önce söylenir.
if command -v go >/dev/null; then
  surum=$(cd / && GOTOOLCHAIN=local go version | sed -n 's/^go version go1\.\([0-9]*\).*/\1/p')
  [ "${surum:-0}" -ge 21 ] || eksik+=("Go 1.21 ya da sonrası (kurulu: $(cd / && go version); https://go.dev/dl)")
fi
if [ ${#eksik[@]} -gt 0 ]; then
  printf 'kur.sh: eksik: %s\n' "${eksik[@]}" >&2
  echo "Debian/Ubuntu: sudo apt-get install -y git golang-go gcc libc6-dev cmake ninja-build pkg-config libssl-dev" >&2
  echo "GPU için ayrıca: sudo apt-get install -y ocl-icd-opencl-dev opencl-headers (ve kartın OpenCL sürücüsü)" >&2
  echo "Go 1.21 ya da sonrası yeter: deponun istediği sürümü Go kendisi indirir." >&2
  exit 2
fi

mkdir -p "$cikti" "$onek"
cikti=$(cd "$cikti" && pwd)
onek=$(cd "$onek" && pwd)

# 2. liboqs: doğru sürüm ML-DSA-65 ile kuruluysa dokunulmaz; başka bir kurulumun üzerine yazılmaz.
ayar=$onek/include/oqs/oqsconfig.h
if [ -e "$ayar" ]; then
  if grep -q "OQS_VERSION_TEXT \"$LIBOQS_VERSION\"" "$ayar" && grep -q "define OQS_ENABLE_SIG_ml_dsa_65 1" "$ayar"; then
    echo "liboqs $LIBOQS_VERSION zaten kurulu: $onek"
  else
    hata "$onek altında başka bir liboqs var; üzerine yazılmadı. Onu kaldırın ya da -p ile başka bir önek verin"
  fi
else
  gecici=$(mktemp -d)
  trap 'rm -rf "$gecici"' EXIT
  echo "liboqs $LIBOQS_VERSION indiriliyor ve derleniyor"
  git -c advice.detachedHead=false clone -q --branch "$LIBOQS_VERSION" --depth 1 \
    https://github.com/open-quantum-safe/liboqs "$gecici/liboqs"
  [ "$(git -C "$gecici/liboqs" rev-parse HEAD)" = "$LIBOQS_COMMIT" ] ||
    hata "liboqs $LIBOQS_VERSION etiketi beklenen commit'i ($LIBOQS_COMMIT) göstermiyor; kurulmadı"
  cmake -Wno-dev -S "$gecici/liboqs" -B "$gecici/derleme" -GNinja \
    -DBUILD_SHARED_LIBS=ON -DOQS_BUILD_ONLY_LIB=ON -DOQS_USE_OPENSSL=OFF \
    -DOQS_MINIMAL_BUILD="SIG_ml_dsa_65" -DCMAKE_INSTALL_LIBDIR=lib -DCMAKE_INSTALL_PREFIX="$onek" >/dev/null
  ninja -C "$gecici/derleme" >/dev/null
  if [ -w "$onek" ]; then
    ninja -C "$gecici/derleme" install >/dev/null
  else
    echo "liboqs $onek altına kuruluyor (sudo)"
    sudo ninja -C "$gecici/derleme" install >/dev/null
  fi
fi
if [ "$onek" = /usr/local ]; then
  if [ "$(id -u)" = 0 ]; then ldconfig; else sudo ldconfig; fi
else
  # Önek yolu ikiliye yazılır (rpath): sistem kitaplık ayarına dokunulmaz.
  export CGO_CFLAGS="${CGO_CFLAGS:--g -O2} -I$onek/include"
  export CGO_LDFLAGS="${CGO_LDFLAGS:--g -O2} -L$onek/lib -Wl,-rpath,$onek/lib"
fi

# 3. İkililer. go list, modül indirilmeden önce boş döner: önce indirilir.
# Gereken Go sürümünü indirme dağıtımın paketinde kapatılmış olabilir (GOTOOLCHAIN=local): açılır.
export GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"
cd "$kok"
go mod download
go mod verify >/dev/null
modul=$(go list -m -f '{{.Dir}}' github.com/open-quantum-safe/liboqs-go)
[ -n "$modul" ] || hata "liboqs-go modülü bulunamadı"
export PKG_CONFIG_PATH="$modul/.config:$onek/lib/pkgconfig"
echo "ikililer derleniyor: $cikti"
go build "${etiket[@]}" -o "$cikti/qbtc" .
go build "${etiket[@]}" -o "$cikti/qbtc-miner" ./cmd/qbtc-miner
for p in qbtc-wallet qbtc-explorer qbtc-pool; do
  go build -o "$cikti/$p" "./cmd/$p"
done

# 4. Deneme: düğüm ölçümden önce imza kitaplığını sabit vektörle denetler; geçemezse çıkar.
echo "düğüm deneniyor (açılış denetimi ve 2 sn işlemci ölçümü)"
"$cikti/qbtc" -network testnet -bench-hashrate 2s | tail -n 1
echo "Tamam: $cikti içinde qbtc, qbtc-wallet, qbtc-explorer, qbtc-pool, qbtc-miner"
