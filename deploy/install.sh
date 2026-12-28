#!/bin/sh
# Instaluje junk-db i własne kopie PostgreSQL, MariaDB i MongoDB w /opt/junk-db. Nie rusza baz ani
# pakietów, które już są w systemie.
#   install.sh init -name N -listen A:P [-addr URL]
#   install.sh join -name N -listen A:P [-addr URL] ZAPROSZENIE
#   install.sh update          nowa wersja programu
#   install.sh engine          same silniki, bez usługi
# Limity dla serwera, na którym działa coś jeszcze: JDB_MEM=3G JDB_CPU=150%.
# JDB_NO_APT=1: niczego nie doinstalowuj z apt, w razie braków przerwij.
# JDB_MONGO=0: bez MongoDB (licencja SSPL, ok. 350 MB na dysku).
# Świadek: JDB_WITNESS=1 pomija silniki.
set -eu
die() { echo "Błąd: $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die "uruchom przez sudo"
command -v systemctl >/dev/null || die "potrzebny jest systemd"
here=$(cd "$(dirname "$0")" && pwd); PG=18
. /etc/os-release
arch=$(dpkg --print-architecture)
case "$arch" in amd64|arm64) ;; *) die "nieobsługiwany procesor: $arch";; esac
[ $# -gt 0 ] || die "podaj init, join albo update"
case "$1" in init|join|update|engine) ;; *) die "nieznane polecenie: $1";; esac
[ "$1" = update ] || [ "$1" = engine ] || [ ! -e /var/lib/junk-db/config.json ] || die "ten serwer jest już w sieci junk-db"

need=
command -v curl >/dev/null || need="$need curl"
[ -e /etc/ssl/certs/ca-certificates.crt ] || need="$need ca-certificates"
[ -z "$need" ] || { apt-get update -qq; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $need >/dev/null; }

root=/opt/junk-db/pg$PG; maria=/opt/junk-db/maria; mongo=/opt/junk-db/mongo
# unpack KATALOG ADRES_REPO SEKCJA PROGRAMY PACZKI…: własna kopia obok systemu, bez instalowania pakietów
unpack() {
  to=$1 u=$2 sec=$3 progs=$4; shift 4
  t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
  curl -fsSL "$u/dists/$sec/main/binary-$arch/Packages.gz" | gunzip > "$t/P" || die "brak paczek dla $sec"
  mkdir "$t/root"
  for p in "$@"; do
    # Kilka wersji w spisie: wygrywa najwyższa.
    set -- $(awk -v p="$p" 'BEGIN{RS="";FS="\n"} { n=v=f=h=""; for(i=1;i<=NF;i++){ if($i ~ /^Package: /)n=substr($i,10); if($i ~ /^Version: /)v=substr($i,10); if($i ~ /^Filename: /)f=substr($i,11); if($i ~ /^SHA256: /)h=substr($i,9)} if(n==p)print v,f,h }' "$t/P" | sort -V | tail -1)
    [ $# = 3 ] || die "nie znalazłem paczki $p"
    curl -fsSL -o "$t/d" "$u/$2"
    echo "$3  $t/d" | sha256sum -c --quiet - || die "zła suma kontrolna $p"
    dpkg-deb -x "$t/d" "$t/root"
  done
  export LD_LIBRARY_PATH="$t/root/usr/lib/$(uname -m)-linux-gnu"
  miss() { for f in $progs; do ldd "$t/root/$f" 2>/dev/null; done | awk '/not found/{print $1}' | sort -u; }
  if [ -n "$(miss)" ]; then
    pk=$(for l in $(miss); do case $l in
      liburing.so.2) echo liburing2;; libnuma.so.1) echo libnuma1;; libxml2.so.2) echo libxml2;; libxslt.so.1) echo libxslt1.1;;
      libaio.so.1*) echo libaio1t64;; libncurses*|libtinfo*) echo libncurses6;; libfmt.so.*) echo "libfmt${l##*.}";; libpcre2-8*) echo libpcre2-8-0;; libsnappy*) echo libsnappy1v5;;
      libldap*) apt-cache search --names-only '^libldap-?2' | awk 'NR==1{print $1}';; libicu*) echo "libicu${l##*.}";;
      liblz4*) echo liblz4-1;; libgssapi*) echo libgssapi-krb5-2;; libpam*) echo libpam0g;; *) die "brak biblioteki $l";; esac; done | sort -u)
    [ -z "${JDB_NO_APT:-}" ] || die "brakuje paczek: $pk (JDB_NO_APT zabrania ich instalacji)"
    apt-get update -qq; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $pk >/dev/null
    [ -z "$(miss)" ] || die "nadal brakuje: $(miss)"
  fi
  unset LD_LIBRARY_PATH
  mkdir -p /opt/junk-db; rm -rf "$to.new"; cp -a "$t/root" "$to.new"; chown -R root:root "$to.new"; chmod 755 "$to.new"
  rm -rf "$to"; mv "$to.new" "$to"; echo "gotowe: $to"
}
# MongoDB: oficjalne archiwum o znanej z góry sumie. Wymaga nowszego procesora i nie ma
# wydania dla każdego systemu, więc jej brak nie przerywa instalacji.
mongodb() {
  V=8.0.40; T=100.20.1
  grep -qwE 'avx|atomics' /proc/cpuinfo || { echo "MongoDB pominięta: za stary procesor"; return 0; }
  case "$ID$VERSION_ID-$arch" in
    ubuntu22.04-amd64) o=x86_64-ubuntu2204 a=c2ae5e16cecb334833ba4bd476fbad3e1b12c5bf2015fe0ce1328aed3364910d u=ubuntu2204-x86_64 b=2d56bb351383f7a42ffb866666631da8b7bcd82503b273e0c16d3be201ad12c1;;
    ubuntu22.04-arm64) o=aarch64-ubuntu2204 a=b43b73c90f589bc3a736c321508855ece83b291037e5edf6a22dc62dc32a5ae1 u=ubuntu2204-arm64 b=02e492384155af7d0623148668bc9eaf228529c32555e33d450b3ec18c8dcdd0;;
    ubuntu24.04-amd64) o=x86_64-ubuntu2404 a=edaa3ca6b02ee9f48b980fbd435b463701dc24a881bd071739241d4aadafa9fa u=ubuntu2404-x86_64 b=20f43dcaa37f5a4841ac5a91da685a488a5ebbd81113c018e25a6b544cc350ea;;
    ubuntu24.04-arm64) o=aarch64-ubuntu2404 a=70718d353769c6525c6569069ffffa9512ad21cdb1f48fd8dfdee338f06b54da u=ubuntu2404-arm64 b=7644e12e351bceea542921e60769e3ed658fc770dc09eed07bc5cc2a1ca2ca41;;
    debian12-amd64) o=x86_64-debian12 a=ef0b888cf863835418f76fc11f167963ef238c7fa28594e3322b406b7d4b8bd1 u=debian12-x86_64 b=8f25dcd1d769560fae1b5e724dc0c5eba54f2410dd293a9bab62be055507e521;;
    debian13-amd64) o=x86_64-debian12 a=ef0b888cf863835418f76fc11f167963ef238c7fa28594e3322b406b7d4b8bd1 u=debian13-x86_64 b=5a74b5bebfe1421f338a25ecd80f8e6173f6d47241ea243564b0a1c9f2278b3b;;
    *) echo "MongoDB pominięta: brak wydania dla $ID $VERSION_ID $arch"; return 0;;
  esac
  t=$(mktemp -d /opt/junk-db/tmp.XXXXXX) || return 1
  if curl -fsSL -o "$t/a" "https://fastdl.mongodb.org/linux/mongodb-linux-$o-$V.tgz" && curl -fsSL -o "$t/b" "https://fastdl.mongodb.org/tools/db/mongodb-database-tools-$u-$T.tgz" &&
    printf '%s  %s\n' "$a" "$t/a" "$b" "$t/b" | sha256sum -c --quiet - && mkdir "$t/m" &&
    tar -xzf "$t/a" -C "$t/m" --strip-components=1 --no-same-owner --wildcards '*/bin/mongod' '*/LICENSE*' &&
    tar -xzf "$t/b" -C "$t/m" --strip-components=1 --no-same-owner --wildcards '*/bin/mongodump' '*/bin/mongorestore' &&
    "$t/m/bin/mongod" --version >/dev/null && chmod 755 "$t/m" && mv "$t/m" "$mongo"; then rm -rf "$t"; echo "gotowe: $mongo"
  else rm -rf "$t"; echo "MongoDB pominięta: nie udało się jej pobrać albo uruchomić. Ponów: install.sh engine" >&2; fi
}
engines() {
  B=usr/lib/postgresql/$PG/bin
  [ -d "$root" ] || ( unpack "$root" https://apt.postgresql.org/pub/repos/apt "$VERSION_CODENAME-pgdg" "$B/postgres $B/initdb $B/pg_basebackup $B/pg_rewind $B/pg_ctl" postgresql-$PG postgresql-client-$PG libpq5 )
  # Konkretne wydanie z oficjalnego archiwum, nie z przypadkowego serwera lustrzanego.
  [ -d "$maria" ] || ( unpack "$maria" "https://archive.mariadb.org/mariadb-11.8.10/repo/$ID" "$VERSION_CODENAME" "usr/sbin/mariadbd usr/bin/mariadb-backup usr/bin/mbstream" mariadb-server-core mariadb-server mariadb-client mariadb-client-core mariadb-backup mariadb-common libmariadb3 )
  [ -d "$mongo" ] || [ "${JDB_MONGO:-1}" = 0 ] || mongodb
}

if [ "$1" = engine ]; then engines; exit; fi
bin=$here/junk-db-linux-$arch
[ -f "$bin" ] || die "brak pliku $bin"
[ -n "${JDB_WITNESS:-}" ] || engines
id junkdb >/dev/null 2>&1 || useradd --system --home-dir /var/lib/junk-db --shell /usr/sbin/nologin junkdb
install -d -o junkdb -g junkdb -m 700 /var/lib/junk-db
install -m 755 "$bin" /usr/local/bin/junk-db.new && mv /usr/local/bin/junk-db.new /usr/local/bin/junk-db
install -m 644 "$here/junk-db.service" "$here/junk-db-update.service" "$here/junk-db-update.path" /etc/systemd/system/
if [ "$1" != update ]; then
  c=$1; shift
  set -- "$c" -pg-bin "$root/usr/lib/postgresql/$PG/bin" -pg-lib "$root/usr/lib/$(uname -m)-linux-gnu" "$@"
  # setpriv nie zostawia haseł ani środowiska roota
  setpriv --reuid junkdb --regid junkdb --init-groups /usr/local/bin/junk-db /var/lib/junk-db "$@"
fi
if [ -n "${JDB_MEM:-}${JDB_CPU:-}" ]; then
  mkdir -p /etc/systemd/system/junk-db.service.d
  { echo "[Service]"; [ -z "${JDB_MEM:-}" ] || printf 'MemoryMax=%s\nMemorySwapMax=0\n' "$JDB_MEM"; [ -z "${JDB_CPU:-}" ] || echo "CPUQuota=$JDB_CPU"; } > /etc/systemd/system/junk-db.service.d/limity.conf
fi
systemctl daemon-reload
systemctl enable -q junk-db junk-db-update.path
systemctl restart junk-db junk-db-update.path
sleep 1; systemctl is-active junk-db
