#!/bin/sh
# Kazan makinede ekran kartı çalışırken devre dışı kaldı ya da asılı mı? (docs/TESTNET.md, "Kazan makine")
# Düğüm kart hatasından sonra durmaz, işlemciyle sürer; kart yanıt vermezse o çağrıda bekler. İkisini de
# yalnızca günlüğüne yazar.
#
# qbtc-gpu-izle.service bunu ExecCondition olarak, yetkisiz bir kullanıcıyla çalıştırır. Yalnızca çıkış
# kodu kullanılır, günlükten okunan metin hiçbir yere aktarılmaz:
#   0    kart devre dışı ya da asılı ve düğüm en az bekleme süresi kadar çalışmış: servis yeniden başlatılır
#   1    yapılacak iş yok
#   255  denetlenemedi: izleyici "failed" görünür, düğüme dokunulmaz
set -u

BIRIM=qbtc-testnet.service
KENDI=qbtc-gpu-izle.service
EN_AZ_SN=600 # düğüm bu kadar çalışmadan yeniden başlatılmaz: bozuk kart sıkı döngü yaratmasın
# Satırın başından eşleşir: düğüm JSON yazar, bu yüzden başka bir alana giren metin (ör. eşten gelen)
# bu kalıba uyamaz. Metinler core/mining.go ve gpu/miner.go'dadır; scripts/testnet_dosyalari_test.py aynı kaldığını denetler.
KALIP='^[{]"time":"[^"]*","level":"ERROR","msg":"kazım arka ucu (devre dışı bırakıldı|yanıt vermiyor);'

denetlenemedi() { echo "$1"; exit 255; }
ozellik() { systemctl show "$1" --property="$2" --value; }

durum=$(ozellik "$BIRIM" ActiveState) || denetlenemedi "düğümün durumu okunamadı"
[ "$durum" = active ] || exit 1 # durmuş ya da systemd'nin zaten yeniden başlattığı düğüme karışılmaz
kimlik=$(ozellik "$BIRIM" InvocationID)
case "$kimlik" in '' | *[!0-9a-f]*) denetlenemedi "düğümün çalışma kimliği okunamadı" ;; esac
# İki zaman da systemd'nin aynı saatindendir (mikrosaniye, uykuyu saymaz): düğümün ve bu denetimin başlangıcı.
basladi=$(ozellik "$BIRIM" ActiveEnterTimestampMonotonic)
simdi=$(ozellik "$KENDI" InactiveExitTimestampMonotonic)
case "$basladi" in '' | *[!0-9]*) denetlenemedi "düğümün başlama zamanı okunamadı" ;; esac
case "$simdi" in '' | *[!0-9]*) denetlenemedi "denetimin başlama zamanı okunamadı" ;; esac

# Yalnızca bu çalışmanın satırları: önceki çalışmanın hatası yeniden başlatma tetiklemez. Önce sayılır,
# sonra karar verilir: journalctl'in hatası "satır yok" sanılmasın.
sayi=$({ journalctl --quiet --no-pager --output=cat "_SYSTEMD_INVOCATION_ID=$kimlik" || echo HATA; } |
  LC_ALL=C awk -v kalip="$KALIP" '$0 == "HATA" { hata = 1 } $0 ~ kalip { n++ } END { print hata ? "HATA" : n + 0 }')
case "$sayi" in
  0) exit 1 ;;
  '' | *[!0-9]*) denetlenemedi "düğümün günlüğü okunamadı" ;;
esac

gecen=$(((simdi - basladi) / 1000000))
if [ "$gecen" -lt "$EN_AZ_SN" ]; then
  echo "ekran kartı devre dışı ya da asılı; düğüm $gecen sn önce başladı, yeniden başlatmak için $EN_AZ_SN sn bekleniyor"
  exit 1
fi
echo "ekran kartı devre dışı ya da asılı; $BIRIM yeniden başlatılıyor (düğüm $gecen sn çalıştı)"
exit 0
