#!/bin/sh
# Pobiera wydanie junk-db, sprawdza podpis i uruchamia instalator:
#   curl -fsSL https://github.com/krzysztofchojka/junk-db/releases/latest/download/get.sh | sudo sh -s POLECENIE…
# POLECENIE jak w install.sh: init, join, update albo engine. JDB_VERSION=v0.2.0 wybiera wydanie.
set -eu
die() { echo "Błąd: $*" >&2; exit 1; }
main() {
  repo=${JDB_REPO:-krzysztofchojka/junk-db}; ver=${JDB_VERSION:-}
  [ $# -gt 0 ] || die "podaj polecenie: init, join, update albo engine"
  [ "$(id -u)" = 0 ] || die "uruchom przez sudo"
  command -v openssl >/dev/null || die "brak openssl (apt install openssl), bez niego nie sprawdzę podpisu"
  arch=$(dpkg --print-architecture 2>/dev/null) || die "obsługiwane są Ubuntu i Debian"
  u=https://github.com/$repo/releases/latest/download
  [ -z "$ver" ] || u=https://github.com/$repo/releases/download/$ver
  f=junk-db-linux-$arch.tar.gz; t=$(mktemp -d); trap 'rm -rf "$t"' EXIT; cd "$t"
  echo "Pobieram junk-db…"
  for x in "$f" SHA256SUMS SHA256SUMS.sig; do curl -fsSL --retry 3 -o "$x" "$u/$x" || die "nie udało się pobrać $x"; done
  cat > pub <<'K'
-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEAxGClzhysQThdaeB6NpTlIC0u89AE+PfG9shx+HCZmJA=
-----END PUBLIC KEY-----
K
  openssl pkeyutl -verify -rawin -pubin -inkey pub -in SHA256SUMS -sigfile SHA256SUMS.sig >/dev/null 2>&1 || die "podpis wydania się nie zgadza, nic nie zainstalowano"
  grep -E "  $f\$" SHA256SUMS | sha256sum -c --quiet - || die "suma kontrolna się nie zgadza, nic nie zainstalowano"
  mkdir x; tar -xzof "$f" -C x
  x/install.sh "$@" < /dev/null
}
main "$@"
