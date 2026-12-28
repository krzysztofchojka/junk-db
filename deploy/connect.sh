#!/bin/sh
# Stały dostęp do bazy junk-db z serwera spoza sieci (Linux z systemd):
#   curl -fsSL https://github.com/krzysztofchojka/junk-db/releases/latest/download/connect.sh | sudo JDB_KEY=jdbc1.… sh -s NAZWA [PORT]
# Aplikacja łączy się potem z 127.0.0.1:PORT. Usunięcie: sudo systemctl disable --now junk-db-connect@NAZWA
set -eu
die() { echo "Błąd: $*" >&2; exit 1; }
main() {
  n=${1:-}; port=${2:-0}; repo=${JDB_REPO:-krzysztofchojka/junk-db}; ver=${JDB_VERSION:-}
  echo "$n" | grep -Eqx '[a-z0-9][a-z0-9_-]{0,30}' || die "podaj nazwę: małe litery, cyfry, _ i -"
  echo "$port" | grep -Eqx '[0-9]{1,5}' || die "zły port"
  case "${JDB_KEY:-}" in jdbc1.*) ;; *) die "podaj klucz w JDB_KEY";; esac
  [ "$(id -u)" = 0 ] || die "uruchom przez sudo"
  command -v systemctl >/dev/null || die "potrzebny jest systemd"
  command -v openssl >/dev/null || die "brak openssl, bez niego nie sprawdzę podpisu"
  case "$(uname -m)" in x86_64) a=amd64;; aarch64) a=arm64;; *) die "nieobsługiwany procesor: $(uname -m)";; esac
  u=https://github.com/$repo/releases/latest/download
  [ -z "$ver" ] || u=https://github.com/$repo/releases/download/$ver
  f=junk-db-connect-linux-$a; t=$(mktemp -d); trap 'rm -rf "$t"' EXIT; cd "$t"
  for x in "$f" SHA256SUMS SHA256SUMS.sig; do curl -fsSL --retry 3 -o "$x" "$u/$x" || die "nie udało się pobrać $x"; done
  cat > pub <<'K'
-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEAxGClzhysQThdaeB6NpTlIC0u89AE+PfG9shx+HCZmJA=
-----END PUBLIC KEY-----
K
  openssl pkeyutl -verify -rawin -pubin -inkey pub -in SHA256SUMS -sigfile SHA256SUMS.sig >/dev/null 2>&1 || die "podpis się nie zgadza, nic nie zainstalowano"
  grep -E "  $f\$" SHA256SUMS | sha256sum -c --quiet - || die "suma kontrolna się nie zgadza, nic nie zainstalowano"
  install -m 755 "$f" /usr/local/bin/junk-db-connect.new && mv /usr/local/bin/junk-db-connect.new /usr/local/bin/junk-db-connect
  install -d -m 700 /etc/junk-db-connect
  (umask 077; printf 'JDB_KEY=%s\nPORT=%s\n' "$JDB_KEY" "$port" > "/etc/junk-db-connect/$n.env")
  cat > /etc/systemd/system/junk-db-connect@.service <<'S'
[Unit]
Description=Dostęp do bazy junk-db: %i
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
EnvironmentFile=/etc/junk-db-connect/%i.env
ExecStart=/usr/local/bin/junk-db-connect -port ${PORT}
Restart=always
RestartSec=3
DynamicUser=true
ProtectHome=true
ProtectSystem=strict
CapabilityBoundingSet=

[Install]
WantedBy=multi-user.target
S
  systemctl daemon-reload; systemctl enable -q "junk-db-connect@$n"; systemctl restart "junk-db-connect@$n"
  sleep 4; journalctl -u "junk-db-connect@$n" -n 4 --no-pager -o cat
}
main "$@"
