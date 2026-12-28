#!/bin/sh
# Instaluje junk-db i własną kopię PostgreSQL w /opt/junk-db. Nie rusza baz ani
# pakietów PostgreSQL, które już są w systemie.
#   install.sh init -name N -listen A:P [-addr URL]
#   install.sh join -name N -listen A:P [-addr URL] ZAPROSZENIE
#   install.sh update          nowa wersja programu
#   install.sh engine          sam PostgreSQL, bez usługi
# Limity dla serwera, na którym działa coś jeszcze: JDB_MEM=3G JDB_CPU=150%.
# Świadek: JDB_WITNESS=1 pomija PostgreSQL.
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

root=/opt/junk-db/pg$PG
postgres() {
  t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
  u=https://apt.postgresql.org/pub/repos/apt
  curl -fsSL "$u/dists/$VERSION_CODENAME-pgdg/main/binary-$arch/Packages.gz" | gunzip > "$t/P" ||
    die "brak paczek PostgreSQL dla $VERSION_CODENAME"
  mkdir "$t/root"
  for p in postgresql-$PG postgresql-client-$PG libpq5; do
    # Kilka wersji w spisie: wygrywa najwyższa.
    set -- $(awk -v p="$p" 'BEGIN{RS="";FS="\n"} { n=v=f=h=""; for(i=1;i<=NF;i++){ if($i ~ /^Package: /)n=substr($i,10); if($i ~ /^Version: /)v=substr($i,10); if($i ~ /^Filename: /)f=substr($i,11); if($i ~ /^SHA256: /)h=substr($i,9)} if(n==p)print v,f,h }' "$t/P" | sort -V | tail -1)
    [ $# = 3 ] || die "nie znalazłem paczki $p"
    curl -fsSL -o "$t/d" "$u/$2"
    echo "$3  $t/d" | sha256sum -c --quiet - || die "zła suma kontrolna $p"
    dpkg-deb -x "$t/d" "$t/root"
  done
  export LD_LIBRARY_PATH="$t/root/usr/lib/$(uname -m)-linux-gnu"
  miss() { ldd "$t/root/usr/lib/postgresql/$PG/bin/"* 2>/dev/null | awk '/not found/{print $1}' | sort -u; }
  if [ -n "$(miss)" ]; then
    pk=$(for l in $(miss); do case $l in
      liburing.so.2) echo liburing2;; libnuma.so.1) echo libnuma1;; libxml2.so.2) echo libxml2;; libxslt.so.1) echo libxslt1.1;;
      libldap*) echo "$(apt-cache search --names-only '^libldap-?2' | awk 'NR==1{print $1}')";; libicu*) echo "libicu$(echo "$l" | sed 's/.*\.so\.//')";;
      liblz4*) echo liblz4-1;; libgssapi*) echo libgssapi-krb5-2;; libpam*) echo libpam0g;; *) die "brak biblioteki $l";; esac; done | sort -u)
    apt-get update -qq; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $pk >/dev/null
    [ -z "$(miss)" ] || die "nadal brakuje: $(miss)"
  fi
  unset LD_LIBRARY_PATH
  mkdir -p /opt/junk-db; rm -rf "$root.new"; cp -a "$t/root" "$root.new"; chown -R root:root "$root.new"; chmod 755 "$root.new"
  rm -rf "$root"; mv "$root.new" "$root"
  "$root/usr/lib/postgresql/$PG/bin/postgres" --version
}

if [ "$1" = engine ]; then ( postgres ); exit; fi
bin=$here/junk-db-linux-$arch
[ -f "$bin" ] || die "brak pliku $bin"
[ -n "${JDB_WITNESS:-}" ] || [ "$1" = update ] || ( postgres )
id junkdb >/dev/null 2>&1 || useradd --system --home-dir /var/lib/junk-db --shell /usr/sbin/nologin junkdb
install -d -o junkdb -g junkdb -m 700 /var/lib/junk-db
install -m 755 "$bin" /usr/local/bin/junk-db.new && mv /usr/local/bin/junk-db.new /usr/local/bin/junk-db
install -m 644 "$here/junk-db.service" /etc/systemd/system/junk-db.service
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
systemctl enable -q junk-db
systemctl restart junk-db
sleep 1; systemctl is-active junk-db
