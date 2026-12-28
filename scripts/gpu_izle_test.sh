#!/usr/bin/env bash
# deploy/testnet/qbtc-gpu-izle.* izleyicisini gerçek systemd ile, sahte bir düğümle uçtan uca sınar.
#
#   scripts/gpu_izle_test.sh             kullanıcı düzeyi: ayrıcalık gerekmez; ayrı kullanıcı ve "+"
#                                        çıkarılır, yani yetki ayrımı sınanmaz
#   sudo scripts/gpu_izle_test.sh --sistem   servis birimi değiştirilmeden, sistem düzeyinde (CI). Geçici
#                                        olarak /run/systemd/system ve /usr/local/libexec'e yazar,
#                                        qbtc-izle kullanıcısını açar; bunlardan biri zaten varsa çalışmaz
# Gerçek ekran kartı sınanmaz: düğümün yerine kart hatası satırını yazan bir betik çalışır.
set -euo pipefail

KOK=$(cd "$(dirname "$0")/.." && pwd)
KAYNAK=$KOK/deploy/testnet
DUGUM=qbtc-testnet.service
IZLE=qbtc-gpu-izle.service
SAAT=qbtc-gpu-izle.timer
BEKLE=6 # sn; betikteki EN_AZ_SN'nin yerine geçer

sistem=0
[ "${1:-}" = --sistem ] && sistem=1
T=$(mktemp -d)
chmod 755 "$T"
if [ $sistem = 1 ]; then
  BIRIMLER=/run/systemd/system
  PROGRAM=/usr/local/libexec/qbtc-gpu-izle
  sc() { systemctl "$@"; }
  gunluk() { journalctl -q --no-pager -o cat -u "$1" --since "$basla"; }
else
  BIRIMLER=${XDG_RUNTIME_DIR:?kullanıcı oturumu yok}/systemd/user
  PROGRAM=$T/qbtc-gpu-izle
  sc() { systemctl --user "$@"; }
  gunluk() { journalctl -q --no-pager -o cat --user-unit "$1" --since "$basla"; }
fi
for ad in $DUGUM $IZLE $SAAT; do
  if [ "$(sc show "$ad" --property=LoadState --value)" != not-found ]; then
    echo "$ad zaten kurulu; sınama çalıştırılmadı" >&2
    rmdir "$T"
    exit 2
  fi
done
if [ $sistem = 1 ] && { [ -e "$PROGRAM" ] || getent passwd qbtc-izle >/dev/null; }; then
  echo "$PROGRAM ya da qbtc-izle kullanıcısı zaten var; sınama çalıştırılmadı" >&2
  rmdir "$T"
  exit 2
fi

temizle() {
  sc stop $SAAT $IZLE $DUGUM 2>/dev/null || true
  rm -f "$BIRIMLER/$DUGUM" "$BIRIMLER/$IZLE" "$BIRIMLER/$SAAT" "$PROGRAM"
  sc daemon-reload || true
  sc reset-failed $IZLE $DUGUM 2>/dev/null || true
  if [ $sistem = 1 ]; then userdel qbtc-izle || true; fi
  rm -rf -- "$T"
}
trap temizle EXIT
basla=$(date '+%Y-%m-%d %H:%M:%S')
mkdir -p "$BIRIMLER" "$(dirname "$PROGRAM")"

# Sahte düğüm: açılınca $T/satir'ı bir kez yazıp siler; sonraki açılışı "sağlam"dır. $T/sagir varsa o
# çalışmada SIGTERM'i yok sayar (asılı kartta kapanamayan düğüm).
cat > "$T/dugum" <<'S'
#!/bin/sh
echo '{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"açıldı"}'
if [ -f "$1/satir" ]; then cat "$1/satir"; rm "$1/satir"; fi
if [ -f "$1/sagir" ]; then rm "$1/sagir"; trap '' TERM; fi
exec sleep 600
S
chmod 755 "$T/dugum"
printf '[Service]\nExecStart=%s/dugum %s\nTimeoutStopSec=3\n' "$T" "$T" > "$BIRIMLER/$DUGUM"

sed "s/^EN_AZ_SN=600 /EN_AZ_SN=$BEKLE /" "$KAYNAK/qbtc-gpu-izle.sh" > "$T/izle"
grep -q "^EN_AZ_SN=$BEKLE " "$T/izle"
if [ $sistem = 1 ]; then
  useradd --system --no-create-home --home-dir / --shell /usr/sbin/nologin qbtc-izle # docs/TESTNET.md
  install -m 0755 "$T/izle" "$PROGRAM"
  cp "$KAYNAK/$IZLE" "$BIRIMLER/$IZLE"
else
  sed 's/systemctl show/systemctl --user show/' "$T/izle" > "$PROGRAM"
  chmod 755 "$PROGRAM"
  sed -E -e "s#/usr/local/libexec/qbtc-gpu-izle#$PROGRAM#" -e 's#^ExecStart=\+(.*systemctl)#ExecStart=\1 --user#' \
    -e '/^(User|Group|SupplementaryGroups|CapabilityBoundingSet|ProtectHome|PrivateTmp)=/d' \
    "$KAYNAK/$IZLE" > "$BIRIMLER/$IZLE"
fi
sed 's#^OnCalendar=.*#OnCalendar=*:*:0/2#; s#^AccuracySec=.*#AccuracySec=100ms#' "$KAYNAK/$SAAT" > "$BIRIMLER/$SAAT"
sc daemon-reload

HATA='{"time":"2026-01-01T00:00:01Z","level":"ERROR","msg":"kazım arka ucu devre dışı bırakıldı; CPU ile devam ediliyor","arka_uc":"x","err":"y"}'
ASILI='{"time":"2026-01-01T00:00:01Z","level":"ERROR","msg":"kazım arka ucu yanıt vermiyor; ekran kartı asılmış olabilir","arka_uc":"asili","islem":"tarama"}'
SAHTE='{"time":"2026-01-01T00:00:01Z","level":"INFO","msg":"eş","ad":"{\"time\":\"a\",\"level\":\"ERROR\",\"msg\":\"kazım arka ucu devre dışı bırakıldı;"}'
kimlik() { sc show $DUGUM --property=InvocationID --value; }
bekle_gunluk() { # günlüğe yazma eşzamansızdır
  for _ in $(seq 50); do gunluk "$1" | grep -qF -- "$2" && return 0; sleep 0.1; done
  return 1
}
son() { gunluk $IZLE; gunluk $DUGUM; echo "BAŞARISIZ: $1" >&2; exit 1; }
tamam() { echo "ok: $1"; }

# 1. Sağlam düğüm ve başka alana gömülü kart hatası metni
printf '%s\n' "$SAHTE" > "$T/satir"
sc start $DUGUM
bekle_gunluk $DUGUM '"ad":' || son "sahte düğümün günlüğü okunamadı"
ilk=$(kimlik)
sleep "$BEKLE"
sc start $IZLE || son "izleyici hata verdi"
sleep 1
[ "$(kimlik)" = "$ilk" ] || son "sağlam düğüm yeniden başlatıldı"
tamam "sağlam düğüme ve gömülü metne dokunulmuyor"

# 2. Kart hatası, düğüm yeni başlamışken
printf '%s\n' "$HATA" > "$T/satir"
sc restart $DUGUM
bekle_gunluk $DUGUM '"arka_uc"' || son "hata satırı günlükte yok"
ilk=$(kimlik)
sc start $IZLE || son "izleyici hata verdi"
bekle_gunluk $IZLE "bekleniyor" || son "bekleme günlüğe yazılmadı"
[ "$(kimlik)" = "$ilk" ] || son "bekleme süresi dolmadan yeniden başlatıldı"
tamam "bekleme süresi dolmadan yeniden başlatılmıyor"

# 3. Süre dolunca zamanlayıcı kendiliğinden, bir kez yeniden başlatır
sc start $SAAT
for _ in $(seq 200); do [ "$(kimlik)" != "$ilk" ] && [ -n "$(kimlik)" ] && break; sleep 0.1; done
yeni=$(kimlik)
[ "$yeni" != "$ilk" ] || son "kart hatasından sonra yeniden başlatılmadı"
bekle_gunluk $IZLE "yeniden başlatılıyor" || son "yeniden başlatma günlüğe yazılmadı"
sleep $((BEKLE + 5))
[ "$(kimlik)" = "$yeni" ] || son "önceki çalışmanın satırı yeniden başlatma tetikledi"
tamam "zamanlayıcı bir kez yeniden başlatıyor, eski satır sayılmıyor"

# 4. Asılı kart: düğüm SIGTERM'le kapanmasa da süre sonunda öldürülür ve yenisi başlar
printf '%s\n' "$ASILI" > "$T/satir"
: > "$T/sagir"
sc restart $DUGUM
bekle_gunluk $DUGUM '"arka_uc":"asili"' || son "asılı kart satırı günlükte yok"
ilk=$(kimlik)
for _ in $(seq 300); do
  [ "$(kimlik)" != "$ilk" ] && [ "$(sc show $DUGUM --property=ActiveState --value)" = active ] && break
  sleep 0.1
done
[ "$(kimlik)" != "$ilk" ] || son "asılı kartta yeniden başlatılmadı"
[ "$(sc show $DUGUM --property=ActiveState --value)" = active ] || son "öldürülen düğümün yerine yenisi başlamadı"
bekle_gunluk $DUGUM "timed out" || son "SIGTERM'i yok sayan düğüm süre aşımıyla öldürülmedi"
tamam "asılı kart yakalanıyor; kapanmayan düğüm öldürülüp yeniden başlatılıyor"

# 5. İşletmecinin durdurduğu düğüm
sc stop $DUGUM
sleep 5
[ "$(sc show $DUGUM --property=ActiveState --value)" = inactive ] || son "durdurulan düğüm başlatıldı"
[ "$(sc show $IZLE --property=ActiveState --value)" != failed ] || son "izleyici hatalı durumda"
tamam "durdurulan düğüm başlatılmıyor"
