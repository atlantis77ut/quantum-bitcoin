#!/usr/bin/env bash
# docs/TESTNET.md "Liste düğümü kurmak", "Gezgini açmak", "Güncelleme" ve "İzleme" adımlarını sistem
# düzeyinde systemd ile, deploy/testnet/ birimlerini değiştirmeden uygular ve servislerin kısıtları
# altında çalıştığını denetler.
#
# Kullanım: sudo env "PATH=$PATH" bash scripts/testnet_prova.sh --sistem
#
# Atılacak bir sanal makine içindir (CI "testnet-prova" işi). Sisteme yazar: liboqs (/usr/local),
# nginx paketi, qbtc kullanıcısı, /usr/local/bin, /etc/qbtc, /etc/systemd/system, nginx yapılandırması,
# kendinden imzalı sertifika, /etc/hosts. Kurulumdan herhangi biri zaten varsa hiçbir şeye dokunmadan
# çıkar. Çıkışta kendi oluşturduklarını siler; kurduğu paketler ve liboqs kalır.
#
# Belgeden farkları: certbot yerine kendinden imzalı sertifika kullanılır (DNS yoktur); liste adları
# /etc/hosts ile bu makineye yönlendirilir (liste yazılıma girdikten sonra da gerçek testnete
# bağlanılmaz); öteki liste düğümünün yerine aynı makinede, kısıtsız bir ikinci düğüm koşar.
# Belgedeki komutlar aşağıda aynen durur (scripts/testnet_dosyalari_test.py denetler).
# nginx'in kurulan kopyasında "listen 443 ssl" yalnızca 127.0.0.1'e bağlanır: bazı CI makinelerinde
# 127.0.0.2:443'ü dinleyen bir süreç vardır ve joker adrese bağlanılamaz. deploy/testnet/ dosyası
# değişmez; onun bütün adreslerde 443'e bağlanması bu provada sınanmaz.
#
# Sınanmayanlar: gerçek ağ ve DNS, gerçek sertifika, güvenlik duvarı, ekran kartı ve gpu.conf.
# Çıkış kodları: 0 geçti, 1 bir denetim başarısız, 2 çalıştırılmadı.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
NODE=qbtc-testnet.service
EXPLORER=qbtc-explorer.service
UNITS=/etc/systemd/system
ENVFILE=/etc/qbtc/testnet.env
STATE=/var/lib/qbtc-testnet
NGINX_CONF=/etc/nginx/conf.d/qbtc-gezgin.conf
DOMAIN=explorer.testnet.kuantbtc.com
CERTDIR=/etc/letsencrypt/live/$DOMAIN
PEER_HOST=testnet-2.kuantbtc.com
PEER_IP=127.0.0.2
PEER_PORT=18011
# /etc/hosts'ta olmayan bir ad: çözümlemek için süreç yerel çözümleyiciye sormak zorundadır. Bu adreste
# dinleyen yoktur.
DNS_PEER=dns-prova.localhost:$PEER_PORT

refuse() { echo "testnet_prova: $1; prova çalıştırılmadı" >&2; exit 2; }

# listeners_443 catisan|baska: "ss -H -ltn" satırlarını süzer. nginx 443'te yalnızca 127.0.0.1'e bağlanır;
# onunla çakışmayan tek dinleyici başka bir belirli IPv4 adresindekidir. Tanınmayan her biçim çakışır sayılır.
listeners_443() {
  awk -v want="$1" '{
    a = $4; sub(/:[0-9]+$/, "", a); sub(/%.*/, "", a)
    other = a ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/ && a != "0.0.0.0" && a != "127.0.0.1"
    if (other == (want == "baska")) print
  }'
}

# --- güvenlik kapısı: bundan önce hiçbir şey yazılmaz ---
[ "${1:-}" = --sistem ] || refuse "sisteme kurulum yapar, yalnızca --sistem ile çalışır"
[ "$(id -u)" = 0 ] || refuse "root olarak çalışmalı"
[ "$(cat /proc/1/comm)" = systemd ] || refuse "çalışan systemd yok"
! getent passwd qbtc >/dev/null || refuse "qbtc kullanıcısı zaten var"
! getent group qbtc >/dev/null || refuse "qbtc grubu zaten var"
for p in /etc/qbtc "$STATE" /usr/local/bin/qbtc /usr/local/bin/qbtc-explorer "$NGINX_CONF" "$CERTDIR" \
  /var/cache/nginx-gezgin; do
  [ ! -e "$p" ] || refuse "$p zaten var"
done
for u in $NODE $EXPLORER; do
  [ "$(systemctl show "$u" --property=LoadState --value)" = not-found ] || refuse "$u zaten kurulu"
  for d in "$UNITS/$u.d" "/run/systemd/system/$u.d"; do
    [ ! -e "$d" ] || refuse "$d zaten var"
  done
done
! systemctl is-active --quiet nginx || refuse "nginx çalışıyor"
busy=$(ss -H -ltnp "( sport = :80 or sport = :8080 or sport = :9001 or sport = :9011 or sport = :18001 or sport = :$PEER_PORT )")
[ -z "$busy" ] || refuse "gereken kapılardan biri dolu: $busy"
https_listeners=$(ss -H -ltnp "sport = :443")
busy=$(listeners_443 catisan <<<"$https_listeners")
[ -z "$busy" ] || refuse "gereken kapılardan biri dolu: $busy"
other=$(listeners_443 baska <<<"$https_listeners")
[ -z "$other" ] || echo "443'te başka adreste dinleyen var, prova 127.0.0.1'i kullanır: $other"
! grep -q 'kuantbtc\.com' /etc/hosts || refuse "/etc/hosts içinde kuantbtc.com kaydı var"

T=$(mktemp -d)
chmod 755 "$T"
install -d -o nobody -g "$(id -gn nobody)" "$T/peer"
had_letsencrypt=0
[ ! -e /etc/letsencrypt ] || had_letsencrypt=1
cp -p /etc/hosts "$T/hosts.orig"
peer_pid=""
started=$(date +%s)

cleanup() {
  local rc=$?
  set +e
  [ $rc = 0 ] || show_context >&2
  [ -z "$peer_pid" ] || kill "$peer_pid" 2>/dev/null
  systemctl disable --now $EXPLORER $NODE >/dev/null 2>&1
  rm -rf "/run/systemd/system/$NODE.d"
  rm -f "$UNITS/$NODE" "$UNITS/$EXPLORER"
  systemctl daemon-reload
  systemctl reset-failed $NODE $EXPLORER >/dev/null 2>&1
  if [ -e "$NGINX_CONF" ] || [ -e "$CERTDIR" ]; then
    systemctl stop nginx
    rm -f "$NGINX_CONF"
    rm -rf /var/cache/nginx-gezgin "$CERTDIR"
    # Yalnızca boş kalan üst dizinler: paketin koyduğu dosyalar silinmez.
    [ $had_letsencrypt = 1 ] || rmdir /etc/letsencrypt/live /etc/letsencrypt 2>/dev/null
  fi
  rm -f /usr/local/bin/qbtc /usr/local/bin/qbtc-explorer
  rm -rf /etc/qbtc "$STATE"
  if getent passwd qbtc >/dev/null; then userdel qbtc; fi
  cat "$T/hosts.orig" >/etc/hosts
  rm -rf -- "$T"
}
trap cleanup EXIT

# --- yardımcılar ---
step() { printf '\n== %s (%s. sn)\n' "$1" $(($(date +%s) - started)); }
ok() { echo "ok: $1"; }

# journal BİRİM: provanın başından beri sürecin kendi çıktısı (systemd'nin satırları hariç).
journal() {
  journalctl --sync >/dev/null 2>&1
  journalctl -q --no-pager -o cat "_SYSTEMD_UNIT=$1" --since "@$started"
}

# show_context: başarısızlıkta günlüklerin son satırları.
show_context() {
  local u
  journalctl --sync >/dev/null 2>&1
  for u in $NODE $EXPLORER; do
    echo "--- $u (son 30 satır)"
    journalctl -q --no-pager -u "$u" --since "@$started" -n 30
  done
  if [ -f "$T/peer.log" ]; then
    echo "--- ikinci düğüm (son 15 satır)"
    tail -n 15 "$T/peer.log"
  fi
}

# fail BEKLENEN GÖRÜLEN: her denetim "|| return 1" ile yazılır; set -e, "if" ve "||" altında çağrılan
# işlevlerde kapalıdır.
fail() {
  printf 'BAŞARISIZ\n  beklenen: %s\n  görülen : %s\n' "$1" "$2"
  return 1
}

die() { echo "testnet_prova: $1" >&2; exit 1; }
must() { "$@" || die "denetim başarısız: $*"; }

# wait_until SANİYE KOMUT...: komut başarılı olana kadar yarım saniyede bir yeniden dener.
wait_until() {
  local end=$(($(date +%s) + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    [ "$(date +%s)" -lt $end ] || return 1
    sleep 0.5
  done
}

prop() { systemctl show "$1" --property="$2" --value; }
# info PORT ALAN: düğümün /mininginfo yanıtındaki alan.
info() {
  curl -sf --max-time 5 "http://127.0.0.1:$1/mininginfo" |
    python3 -I -c 'import json, sys; print(json.load(sys.stdin)[sys.argv[1]])' "$2"
}
height_at_least() { [ "$(info "$1" tip_height)" -ge "$2" ]; }
tip_is() { [ "$(info 9001 tip_hash)" = "$1" ]; }

# --- denetimler ---
# check_stable BİRİM SANİYE: en az SANİYE boyunca aynı çalışma, yeniden başlatmasız.
check_stable() {
  local u=$1 first now age
  first="$(prop "$u" InvocationID) $(prop "$u" MainPID)"
  age=$((($(cut -d. -f1 /proc/uptime) * 1000000 - $(prop "$u" ActiveEnterTimestampMonotonic)) / 1000000))
  [ $age -ge "$2" ] || sleep $(($2 - age))
  [ "$(prop "$u" ActiveState)" = active ] ||
    { fail "$u $2 sn sonra active" "$(prop "$u" ActiveState)/$(prop "$u" SubState)"; return 1; }
  [ "$(prop "$u" NRestarts)" = 0 ] || { fail "$u için 0 yeniden başlatma" "$(prop "$u" NRestarts)"; return 1; }
  now="$(prop "$u" InvocationID) $(prop "$u" MainPID)"
  [ "$now" = "$first" ] || { fail "$u aynı çalışmada ($first)" "$now"; return 1; }
  ok "$u en az $2 sn'dir active, yeniden başlatma 0"
}

# no_restarts BİRİM...: açılıştan (ya da elle yeniden başlatmadan) beri kendiliğinden yeniden başlamadı.
# Elle durdurma ve başlatmadan önce çağrılır: sessizce ölüp Restart= ile dönen süreç burada görünür.
no_restarts() {
  local u
  for u in "$@"; do
    [ "$(prop "$u" NRestarts)" = 0 ] || { fail "$u için 0 yeniden başlatma" "$(prop "$u" NRestarts)"; return 1; }
  done
}

status_of() { awk -v k="$2:" '$1 == k { $1 = ""; sub(/^ /, ""); print }' "/proc/$1/status"; }

# check_process BİRİM EN_AZ_UID EN_ÇOK_UID EN_AZ_GID EN_ÇOK_GID: kullanıcı, yetenekler, NoNewPrivs ve seccomp süzgeci.
check_process() {
  local pid uid gid k v
  pid=$(prop "$1" MainPID)
  read -r -a uid <<<"$(status_of "$pid" Uid)"
  for v in "${uid[@]}"; do
    [ "$v" -ge "$2" ] && [ "$v" -le "$3" ] || { fail "$1 uid $2..$3" "${uid[*]}"; return 1; }
  done
  read -r -a gid <<<"$(status_of "$pid" Gid)"
  [ "${gid[0]}" -ge "$4" ] && [ "${gid[0]}" -le "$5" ] || { fail "$1 gid $4..$5" "${gid[*]}"; return 1; }
  for k in CapInh CapPrm CapEff CapBnd CapAmb; do
    v=$(status_of "$pid" $k)
    [ "$v" = 0000000000000000 ] || { fail "$1 $k boş" "$v"; return 1; }
  done
  v=$(status_of "$pid" NoNewPrivs)
  [ "$v" = 1 ] || { fail "$1 NoNewPrivs=1" "$v"; return 1; }
  v=$(status_of "$pid" Seccomp)
  [ "$v" = 2 ] || { fail "$1 Seccomp=2 (süzgeç)" "$v"; return 1; }
  ok "$1 uid ${uid[0]}, yeteneksiz, NoNewPrivs, seccomp süzgeçli"
}

# check_filesystem BİRİM: sürecin bağlama ad alanında root bile yazamamalı (dosya izinleri değil,
# birimin kısıtı sınanır).
check_filesystem() {
  local pid p out
  pid=$(prop "$1" MainPID)
  inside() { LC_ALL=C nsenter --target "$pid" --mount -- "$@"; }
  for p in /usr /etc /var/lib; do
    if out=$(inside touch "$p/qbtc-prova" 2>&1); then
      inside rm -f "$p/qbtc-prova"
      fail "$1 için $p salt okunur (ProtectSystem=strict)" "yazılabildi"
      return 1
    fi
    case $out in *"Read-only file system"*) ;; *) fail "$p için 'Read-only file system'" "$out"; return 1 ;; esac
  done
  # "test -w" kullanılmaz: Ubuntu 26.04'ün (uutils) test'i yalnızca kip bitlerine bakar, salt okunur
  # bağlamayı görmez. touch yalnızca zaman damgasına dokunur, çekirdek ayarının değerini değiştirmez.
  # kernel/hostname ve domainname yoklanmaz: onları ProtectHostname de tek başına salt okunur bağlar.
  if out=$(inside touch /proc/sys/vm/swappiness 2>&1); then
    fail "$1 için /proc/sys salt okunur (ProtectKernelTunables)" "yazılabildi"
    return 1
  fi
  case $out in *"Read-only file system"*) ;; *) fail "/proc/sys için 'Read-only file system'" "$out"; return 1 ;; esac
  out=$(inside ls -A /home 2>&1) || true
  [ -z "$out" ] || { fail "$1 için /home görünmez (ProtectHome)" "$out"; return 1; }
  : >"/tmp/qbtc-prova-$$"
  if inside test -e "/tmp/qbtc-prova-$$"; then
    rm -f "/tmp/qbtc-prova-$$"
    fail "$1 için ayrı /tmp (PrivateTmp)" "ana sistemin /tmp dosyası görünüyor"
    return 1
  fi
  rm -f "/tmp/qbtc-prova-$$"
  ! inside test -e /dev/kmsg || { fail "$1 için özel /dev (PrivateDevices)" "/dev/kmsg görünüyor"; return 1; }
  ok "$1 dosya sistemi kısıtları süreçte etkin"
}

# check_listen BİRİM ADRES...: sürecin dinlediği TCP adresleri tam olarak bunlar.
check_listen() {
  local u=$1 pid got want
  shift
  pid=$(prop "$u" MainPID)
  got=$(ss -H -ltnp | grep "pid=$pid," | awk '{ print $4 }' | sort | tr '\n' ' ') || true
  want=$(printf '%s\n' "$@" | sort | tr '\n' ' ')
  [ "$got" = "$want" ] || { fail "$u yalnızca şunları dinler: $want" "${got:-hiçbiri}"; return 1; }
  ok "$u dinlenen adresler: $want"
}

connects() { timeout 3 bash -c "</dev/tcp/$1/$2" 2>/dev/null; }

# check_external PORT...: kapalı olması gereken kapılara bu makinenin ağ adresinden ulaşılamaz.
check_external() {
  local p
  for p in "$@"; do
    ! connects "$EXT_IP" "$p" || { fail "$EXT_IP:$p dışarıya kapalı" "bağlanıldı"; return 1; }
  done
  ok "geri döngü dışından $* kapalı"
}

# check_egress BİRİM GERİDÖNGÜ_KAPISI DIŞ_KAPI: birimin cgroup'undaki bir süreç geri döngüye bağlanır, bu
# makinenin ağ adresine bağlanamaz (IPAddressDeny). Aynı bağlantı cgroup'un dışından kurulabilmelidir; yoksa
# ret birimin kısıtını kanıtlamaz.
check_egress() {
  local procs
  procs=/sys/fs/cgroup$(prop "$1" ControlGroup)/cgroup.procs
  within() { timeout 5 bash -c 'echo $$ >"$1" && exec 3<>"/dev/tcp/$2/$3"' _ "$procs" "$1" "$2" 2>/dev/null; }
  within 127.0.0.1 "$2" || { fail "$1 içinden 127.0.0.1:$2" "bağlanılamadı"; return 1; }
  connects "$EXT_IP" "$3" || { fail "$1 dışından $EXT_IP:$3" "bağlanılamadı"; return 1; }
  ! within "$EXT_IP" "$3" || { fail "$1 içinden $EXT_IP:$3 kapalı" "bağlanıldı"; return 1; }
  ok "$1 yalnızca geri döngüye bağlanabiliyor"
}

# check_log BİRİM: sürecin her satırı JSON'dur ve hiçbiri ERROR değildir. Beklenen ERROR satırı yoktur.
# Beklenen tek JSON olmayan satır düğümün açılış başlığıdır (main.go). WARN satırları beklenir: ikinci
# düğüm kapalıyken "eşle senkronizasyon başarısız".
check_log() {
  local out bad
  out=$(journal "$1")
  [ -n "$out" ] || { fail "$1 günlüğünde satır" "boş"; return 1; }
  bad=$(python3 -I -c '
import json, sys
for line in sys.stdin:
    line = line.strip()
    if line == "=== KUANTBTC PRODUCTION NODE ===":
        continue
    try:
        if line and json.loads(line)["level"] != "ERROR":
            continue
    except (ValueError, KeyError, TypeError):
        pass
    if line:
        print(line)
' <<<"$out")
  [ -z "$bad" ] || { fail "$1 günlüğünde ERROR ya da JSON olmayan satır yok" "$bad"; return 1; }
  ok "$1 günlüğünde hata satırı yok"
}

# check_state: veri dizininin sahibi ve kipi.
check_state() {
  local p want got
  for p in "$STATE:750" "$STATE/zincir:700" "$STATE/zincir_peers:700"; do
    want="qbtc:qbtc ${p##*:}"
    got=$(stat -c '%U:%G %a' "${p%:*}" 2>&1) || true
    [ "$got" = "$want" ] || { fail "${p%:*} $want" "$got"; return 1; }
  done
  got=$(find "$STATE" ! -user qbtc -o ! -group qbtc)
  [ -z "$got" ] || { fail "$STATE altında her dosya qbtc:qbtc" "$got"; return 1; }
  ok "veri dizini qbtc:qbtc, 0750/0700"
}

# --- ikinci düğüm: öteki liste düğümünün yerine, korumasız ---
start_peer() { # [kazım bayrakları]
  setpriv --reuid="$(id -u nobody)" --regid="$(id -g nobody)" --clear-groups \
    /usr/local/bin/qbtc -network testnet -db "$T/peer/zincir" -api 127.0.0.1:9011 \
    -port "$PEER_IP:$PEER_PORT" -peer "$PEER_IP:9" -discover=false "$@" >>"$T/peer.log" 2>&1 &
  peer_pid=$!
  wait_until 20 info 9011 tip_height || die "ikinci düğüm açılmadı"
}
stop_peer() {
  kill "$peer_pid"
  wait "$peer_pid" || true
  peer_pid=""
}

# ---------------------------------------------------------------------------------------------------
cd "$ROOT"
GENESIS=$(sed -n '/TestnetParams = /,/})/s/.*GenesisHash: *"\([0-9a-f]*\)".*/\1/p' core/params.go)
MINE_TO=$(python3 -I -c 'import json; print(json.load(open("address/testdata/vectors.json"))["accounts"][0]["addresses"]["testnet"])')
EXT_IP=$(ip -4 -o addr show scope global | awk '{ sub(/\/.*/, "", $4); print $4; exit }')
[ ${#GENESIS} = 64 ] && [ -n "$MINE_TO" ] && [ -n "$EXT_IP" ] || die "genesis özeti, adres ya da ağ adresi okunamadı"
printf '%s testnet-1.kuantbtc.com testnet-2.kuantbtc.com testnet-3.kuantbtc.com\n' "$PEER_IP" >>/etc/hosts

# Derleme belgedeki gibi sıradan kullanıcıyla yapılır; sudo'yu yalnızca betiğin liboqs adımı ister.
build() {
  if [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != root ]; then
    sudo -u "$SUDO_USER" -H env "PATH=$PATH" bash scripts/kur.sh
  else
    bash scripts/kur.sh
  fi
}

step "Kurulum: derleme (Katılmak)"
build

step "Liste düğümü kurmak"
sudo useradd --system --home-dir /var/lib/qbtc-testnet --shell /usr/sbin/nologin qbtc
sudo install -m 0755 qbtc qbtc-explorer /usr/local/bin/
sudo install -D -m 0644 deploy/testnet/testnet.env.ornek /etc/qbtc/testnet.env
sudo install -m 0644 deploy/testnet/qbtc-testnet.service /etc/systemd/system/
# sudoedit yerine
sed -i "s/^QBTC_PEERS=.*/QBTC_PEERS=$PEER_HOST:$PEER_PORT,$DNS_PEER/" "$ENVFILE"
grep -q "^QBTC_PEERS=$PEER_HOST:$PEER_PORT,$DNS_PEER\$" "$ENVFILE"
sudo systemctl daemon-reload && sudo systemctl enable --now qbtc-testnet

step "Düğüm: açılış, kısıtlar, API"
wait_until 30 info 9001 tip_height || die "düğümün API'si yanıt vermedi"
[ "$(info 9001 tip_height)" = 0 ] && tip_is "$GENESIS" ||
  die "beklenen yükseklik 0 ve testnet genesis'i; görülen $(info 9001 tip_height) $(info 9001 tip_hash)"
ok "mininginfo: yükseklik 0, uç testnet genesis'i"
uid=$(id -u qbtc) gid=$(id -g qbtc)
must check_process $NODE "$uid" "$uid" "$gid" "$gid"
must check_filesystem $NODE
nsenter --target "$(prop $NODE MainPID)" --mount -- sh -c "touch $STATE/.prova && rm $STATE/.prova" ||
  die "veri dizini süreçte yazılabilir değil"
must check_listen $NODE 127.0.0.1:9001 '*:18001'
must check_external 9001
connects "$EXT_IP" 18001 || die "18001 $EXT_IP üzerinden erişilemiyor"
ok "18001 bütün arayüzlerde"

step "Adla verilen eş ve el sıkışma"
# Testnet'in ilk bloğu işlemciyle saniyeler içinde kazılır (yaklaşık 2^16 deneme). İkinci düğümün
# çalışan bir eşi yoktur, bloğu kendisi gönderemez: servis onu yalnızca eşin adını çözüp bağlanarak alır.
start_peer -mine "$MINE_TO" -mine-threads "$(nproc)"
wait_until 180 height_at_least 9001 1 || die "servis ikinci düğümün bloğunu almadı"
stop_peer
start_peer
TIP=$(info 9011 tip_hash)
wait_until 70 tip_is "$TIP" || die "servis ikinci düğümün ucuna gelmedi ($TIP)"
# Blok iki yoldan gelebilir (hangisi önce yetişirse): senkronizasyon turu ya da uç beklemesi.
grep -Eq "\"msg\":\"(eşle senkronize olundu|uç beklemesiyle blok alındı)\".*\"peer\":\"$PEER_HOST:$PEER_PORT\"" \
  <<<"$(journal $NODE)" || die "günlükte $PEER_HOST:$PEER_PORT'den blok alındığını söyleyen satır yok"
ok "eş adı çözüldü, servis $(info 9001 tip_height). yüksekliğe eşitledi"
# Çözümlenen ad bağlantı hatasında adresiyle görünür; çözümlenemeyen "lookup" hatası verir.
line=$(grep -m1 "\"peer\":\"$DNS_PEER\".*\"err\":" <<<"$(journal $NODE)") || die "$DNS_PEER için günlükte satır yok"
grep -Eq 'dial tcp (127\.0\.0\.1|\[::1\]):' <<<"$line" || die "$DNS_PEER kısıtlar altında çözümlenemedi: $line"
ok "yerel çözümleyiciye sorulan ad çözüldü"
stop_peer

step "Kararlılık, veri dizini, günlük"
must check_stable $NODE 60
must check_state
must check_log $NODE

step "Yeniden başlatma"
before=$(prop $NODE InvocationID)
systemctl restart $NODE
wait_until 30 tip_is "$TIP" || die "yeniden başlayan düğüm aynı ucu bildirmiyor"
[ "$(prop $NODE InvocationID)" != "$before" ] || die "servis yeniden başlamadı"
ok "yeniden başlatma sonrası aynı uç"

step "Gezgini açmak"
sudo apt-get install -y nginx certbot >"$T/apt.log" 2>&1 || { cat "$T/apt.log"; die "nginx kurulamadı"; }
# certbot yerine: aynı yollarda kendinden imzalı sertifika ve certbot'un iki kancası.
systemctl stop nginx
mkdir -p "$CERTDIR"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=$DOMAIN" -addext "subjectAltName=DNS:$DOMAIN" \
  -keyout "$CERTDIR/privkey.pem" -out "$CERTDIR/fullchain.pem" 2>/dev/null
systemctl start nginx
sudo install -m 0644 deploy/testnet/nginx-gezgin.conf /etc/nginx/conf.d/qbtc-gezgin.conf
# Belgeden farkı (betiğin başı): yalnızca bu satır değişir.
sed -i 's/^    listen 443 ssl;$/    listen 127.0.0.1:443 ssl;/' "$NGINX_CONF"
changed=$(diff deploy/testnet/nginx-gezgin.conf "$NGINX_CONF" | grep '^[<>]') || true
[ "$changed" = $'<     listen 443 ssl;\n>     listen 127.0.0.1:443 ssl;' ] ||
  die "nginx kopyasında yalnızca 443 dinleme satırı değişmeliydi: ${changed:-hiçbir satır}"
sudo install -m 0644 deploy/testnet/qbtc-explorer.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now qbtc-explorer
sudo nginx -t && sudo systemctl reload nginx

wait_until 30 curl -sf http://127.0.0.1:8080/ || die "gezgin 127.0.0.1:8080 üzerinde yanıt vermedi"
must check_process $EXPLORER 61184 65519 61184 65519
must check_filesystem $EXPLORER
must check_listen $EXPLORER 127.0.0.1:8080
must check_external 8080 9001

visit() { curl -s --max-time 10 --cacert "$CERTDIR/fullchain.pem" --resolve "$DOMAIN:443:127.0.0.1" "$@"; }
code() { visit -o /dev/null -w '%{http_code}' "https://$DOMAIN$1"; }
home_ok() { [ "$(code /)" = 200 ]; }
wait_until 15 home_ok || die "nginx ana sayfayı döndürmedi: $(code /)"
# "nginx -t" ve "reload" başarısı bağlanıldığının kanıtı sayılmaz: dinleyenin nginx olduğu ayrıca denetlenir.
https_listeners=$(ss -H -ltnp "sport = :443")
grep -Eq ' 127\.0\.0\.1:443 .*"nginx"' <<<"$https_listeners" ||
  die "nginx 127.0.0.1:443'ü dinlemiyor: ${https_listeners:-dinleyen yok}"
ok "443'te dinleyenler: $https_listeners"
[ "$(code /status)" = 200 ] || die "durum sayfası: $(code /status)"
grep -q "$GENESIS" <<<"$(visit "https://$DOMAIN/status")" || die "durum sayfasında testnet genesis'i yok"
redirect=$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' --resolve "$DOMAIN:80:127.0.0.1" "http://$DOMAIN/status")
[ "$redirect" = "301 https://$DOMAIN/status" ] || die "http yönlendirmesi: $redirect"
ok "nginx: ana sayfa, durum sayfası ve http yönlendirmesi"
must check_egress $EXPLORER 9001 80
# Aranan adres IP ile birlikte kayda geçmez, http ile istense de. Kontrol isteği öteki siteye gider ve
# kaydın açık olduğunu gösterir.
curl -s -o /dev/null --resolve "$DOMAIN:80:127.0.0.1" "http://$DOMAIN/address/prova-aranan"
code /address/prova-aranan >/dev/null
curl -s -o /dev/null http://127.0.0.1/prova-kontrol
wait_until 5 grep -q prova-kontrol /var/log/nginx/access.log || die "nginx erişim günlüğünde kontrol isteği yok"
! grep -rq prova-aranan /var/log/nginx || die "aranan adres nginx günlüğünde"
ok "nginx: aranan adres günlükte yok"
sleep 12 # iki ziyaretçi sınırı da dolsun (saniyede 2 ve yarım istek)
codes=$(for _ in $(seq 9); do code /block/0; echo; done | sort | uniq -c | tr '\n' ' ')
grep -q ' 200 ' <<<"$codes" && grep -q ' 429 ' <<<"$codes" || die "art arda 9 blok sayfasında 200 ve 429 beklenirdi: $codes"
[ "$(code /)" = 200 ] || die "blok sayfalarının sınırı ana sayfayı da kapattı: $(code /)"
ok "blok sayfalarının ayrı sınırı: $codes"
sleep 6 # ziyaretçi bütçesi (10 ani istek, saniyede 2) dolsun
codes=$(for _ in $(seq 30); do code / ; echo; done | sort | uniq -c | tr '\n' ' ')
grep -q ' 200 ' <<<"$codes" && grep -q ' 429 ' <<<"$codes" || die "art arda 30 istekte 200 ve 429 beklenirdi: $codes"
ok "ziyaretçi sınırı: $codes"
must check_stable $EXPLORER 20
must check_log $EXPLORER

step "Güncelleme"
must no_restarts $NODE $EXPLORER
build
before=$(prop $NODE InvocationID)
sudo install -m 0755 qbtc qbtc-explorer /usr/local/bin/
sudo systemctl restart qbtc-testnet
sudo systemctl try-restart qbtc-explorer
out=$(curl -s --retry 30 --retry-delay 1 --retry-connrefused 127.0.0.1:9001/mininginfo) ||
  die "güncellemeden sonra mininginfo yanıt vermedi"
grep -q "$TIP" <<<"$out" || die "güncellemeden sonra uç değişti: $out"
[ "$(prop $NODE InvocationID)" != "$before" ] || die "servis yeniden başlamadı"
wait_until 30 curl -sf http://127.0.0.1:8080/status || die "güncellemeden sonra gezgin yanıt vermiyor"
ok "güncelleme sırası: aynı uç, gezgin açık"

step "Şema değişti: veri dizinini silmek"
must no_restarts $NODE $EXPLORER
sudo systemctl stop qbtc-testnet
sudo rm -rf /var/lib/qbtc-testnet/zincir
sudo systemctl start qbtc-testnet
wait_until 30 info 9001 tip_height || die "veri dizini silinince düğüm açılmadı"
[ "$(info 9001 tip_height)" = 0 ] && tip_is "$GENESIS" || die "silinen zincir genesis'ten başlamadı"
start_peer
wait_until 70 tip_is "$TIP" || die "düğüm silinen zinciri eşinden yeniden eşitlemedi"
stop_peer
must check_state
ok "zincir yeniden oluştu ve eşitlendi"

step "İzleme: alarmı elle temizlemek"
# Yalnızca "temizlenecek alarm yok" yolu sınanır: derin reorg burada üretilmez.
must no_restarts $NODE
sudo systemctl stop qbtc-testnet
out=$(sudo -u qbtc /usr/local/bin/qbtc -network testnet -db /var/lib/qbtc-testnet/zincir -clear-reorg-alarm 2>&1) ||
  die "-clear-reorg-alarm başarısız: $out"
grep -q "temizlenecek derin reorg alarmı yok" <<<"$out" || die "beklenmeyen çıktı: $out"
must check_state
sudo systemctl start qbtc-testnet
wait_until 30 tip_is "$TIP" || die "alarm komutundan sonra düğüm aynı ucu bildirmiyor"
ok "alarm komutu: çıkış 0, sahiplik aynı, servis açıldı"
must check_log $NODE
must check_log $EXPLORER

step "Durdurma"
limit=$(prop $NODE TimeoutStopUSec)
[ "$limit" = 1min ] || die "TimeoutStopSec beklenen 60 sn değil: $limit"
must no_restarts $NODE $EXPLORER
from=$(date +%s)
systemctl stop $NODE
took=$(($(date +%s) - from))
[ $took -lt 60 ] || die "durdurma $took sn sürdü"
[ "$(prop $NODE Result) $(prop $NODE ExecMainStatus) $(prop $NODE ActiveState)" = "success 0 inactive" ] ||
  die "temiz durmadı: $(prop $NODE Result) $(prop $NODE ExecMainStatus) $(prop $NODE ActiveState)"
sleep 33 # RestartSec=30'dan uzun
[ "$(prop $NODE ActiveState)" = inactive ] || die "durdurulan servis yeniden başladı"
ok "$took sn'de temiz durdu, kendiliğinden başlamadı"

# --- denetimler bozuk birimi reddediyor mu? Birim dosyası değişmez; geçici ekle bozulur. ---
# rejects AD BEKLENEN_METİN EK DENETİM...
rejects() {
  local name=$1 want=$2 override=$3 out
  shift 3
  mkdir -p "/run/systemd/system/$NODE.d"
  printf '[Service]\n%b\n' "$override" >"/run/systemd/system/$NODE.d/prova.conf"
  systemctl daemon-reload
  systemctl start $NODE || true
  wait_until 8 info 9001 tip_height || true
  if out=$("$@" 2>&1); then die "bozuk birim kabul edildi ($name): $out"; fi
  grep -qF -- "$want" <<<"$out" || die "bozuk birim ($name) başka nedenle reddedildi: $out"
  ok "reddedildi: $name"
  grep -m1 'görülen' <<<"$out" || true
  systemctl stop $NODE
  rm -rf "/run/systemd/system/$NODE.d"
  systemctl daemon-reload
  systemctl reset-failed $NODE 2>/dev/null || true
}

step "Bozuk birim denemeleri"
unit_cmd=$(sed -n 's/^ExecStart=//p' deploy/testnet/qbtc-testnet.service)
rejects "API bütün arayüzlerde" "yalnızca şunları dinler" \
  "ExecStart=\nExecStart=${unit_cmd/-api 127.0.0.1:9001/-api :9001}" \
  check_listen $NODE 127.0.0.1:9001 '*:18001'
rejects "API bütün arayüzlerde (dışarıdan)" "dışarıya kapalı" \
  "ExecStart=\nExecStart=${unit_cmd/-api 127.0.0.1:9001/-api :9001}" \
  check_external 9001
rejects "yalnızca AF_UNIX (ağ yok)" "sn sonra active" \
  "RestrictAddressFamilies=\nRestrictAddressFamilies=AF_UNIX" \
  check_stable $NODE 10
# Açık sınır kümesinde hangi kümenin dolu görüneceği ana makineye bağlıdır (runner CapInh de taşır).
rejects "yetenek kümesi açık" "$NODE Cap" "CapabilityBoundingSet=~" \
  check_process $NODE "$uid" "$uid" "$gid" "$gid"
rejects "ProtectSystem kapalı" "salt okunur" "ProtectSystem=no" check_filesystem $NODE

printf '\nTamam: testnet provası geçti (%s sn)\n' $(($(date +%s) - started))
