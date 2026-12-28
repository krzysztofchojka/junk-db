#!/bin/sh
# Instaluje junk-db i własne kopie PostgreSQL i MariaDB w /opt/junk-db. Nie rusza baz ani
# pakietów, które już są w systemie.
#   install.sh init -name N -listen A:P [-addr URL]
#   install.sh join -name N -listen A:P [-addr URL] ZAPROSZENIE
#   install.sh update          nowa wersja programu
#   install.sh engine          same silniki, bez usługi
# Limity dla serwera, na którym działa coś jeszcze: JDB_MEM=3G JDB_CPU=150%.
# JDB_NO_APT=1: niczego nie doinstalowuj z apt, w razie braków przerwij.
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

root=/opt/junk-db/pg$PG; maria=/opt/junk-db/maria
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
engines() {
  B=usr/lib/postgresql/$PG/bin
  [ -d "$root" ] || ( unpack "$root" https://apt.postgresql.org/pub/repos/apt "$VERSION_CODENAME-pgdg" "$B/postgres $B/initdb $B/pg_basebackup $B/pg_rewind $B/pg_ctl" postgresql-$PG postgresql-client-$PG libpq5 )
  # Konkretne wydanie z oficjalnego archiwum, nie z przypadkowego serwera lustrzanego.
  [ -d "$maria" ] || ( unpack "$maria" "https://archive.mariadb.org/mariadb-11.8.10/repo/$ID" "$VERSION_CODENAME" "usr/sbin/mariadbd usr/bin/mariadb-backup usr/bin/mbstream" mariadb-server-core mariadb-server mariadb-client mariadb-client-core mariadb-backup mariadb-common libmariadb3 )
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
