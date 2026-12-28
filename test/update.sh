#!/bin/bash
# Aktualizacja z panelu na prawdziwym systemd: dobre wydanie wchodzi, wadliwe samo
# się wycofuje, a paczki bez podpisu i starsze są odrzucane.
#   update.sh build KATALOG       wydania 0.90.1–0.90.3 z kluczem tylko do testu
#   sudo update.sh run KATALOG    instaluje junk-db: tylko na jednorazowej maszynie
set -euo pipefail
cd "$(dirname "$0")/.."; D=$(realpath -m "$2"); a=$(dpkg --print-architecture); f=junk-db-linux-$a
if [ "$1" = build ]; then
  mkdir -p "$D/www/latest/download" "$D/stub"; openssl genpkey -algorithm ed25519 -out "$D/k"; openssl pkey -in "$D/k" -pubout -out "$D/pub"
  printf 'package main\nimport "os"\nfunc main() { if len(os.Args) == 2 { os.Stdout.WriteString("0.90.3\\n"); return }; os.Exit(1) }\n' > "$D/stub/main.go"
  for v in 0.90.1 0.90.2 0.90.3; do
    r=$D/www/download/v$v; mkdir -p "$r" "$D/$v"
    if [ $v = 0.90.3 ]; then CGO_ENABLED=0 go build -o "$D/$v/$f" "$D/stub/main.go"
    else CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$v -X junkdb/internal/update.pub=$(base64 -w0 "$D/pub") -X junkdb/internal/update.base=http://127.0.0.1:8900" -o "$D/$v/$f" .; fi
    cp deploy/install.sh deploy/junk-db*.service deploy/junk-db*.path "$D/$v/"; tar -czf "$r/$f.tar.gz" -C "$D/$v" .
    (cd "$r"; echo $v > VERSION; sha256sum VERSION ./*.tar.gz | sed 's,\./,,' > SHA256SUMS; openssl pkeyutl -sign -rawin -inkey "$D/k" -in SHA256SUMS -out SHA256SUMS.sig)
  done; exit
fi
[ ! -e /usr/local/bin/junk-db ] || { echo "Tu jest już junk-db, nie ruszam."; exit 1; }
u=/var/lib/junk-db/updates; as() { setpriv --reuid=junkdb --regid=junkdb --init-groups "$@"; }; j() { as junk-db /var/lib/junk-db "$@"; }
why() { journalctl -u junk-db -u junk-db-update --no-pager -o cat | grep -v raft: | tail -40; cat "$D/j" 2>/dev/null; }
die() { echo "BŁĄD: $*"; why; [ -z "${CI:-}${SUDO_USER:-}" ] || echo "::error::$* $(why | tail -c 3500 | sed ':a;N;$!ba;s/\n/%0A/g')"; exit 1; }
wait_for() { for _ in $(seq "$2"); do [ "$(eval "$3" 2>/dev/null)" = "$4" ] && { echo "ok: $1"; return; }; sleep 1; done; die "$1"; }
publish() { cp "$D/www/download/v$1"/{VERSION,SHA256SUMS,SHA256SUMS.sig} "$D/www/latest/download/"; }
trap 'die "linia $LINENO"' ERR
(cd "$D/www" && exec python3 -m http.server 8900 --bind 127.0.0.1) >/dev/null 2>&1 & trap "kill $!" EXIT
"$D/0.90.1/install.sh" init -name t -listen 127.0.0.1:7781
q() { psql -qAtX "$(j url proba | head -1)" -c "$1"; }
wait_for "baza utworzona" 30 'j create proba t; echo $?' 0
wait_for "baza działa na 0.90.1" 30 'q "create table if not exists x(i int); select 1"' 1
publish 0.90.2; j update 2>"$D/j" || die "polecenie update"
wait_for "zaktualizowana do 0.90.2" 90 'junk-db version' 0.90.2
wait_for "sieć uznała aktualizację za skończoną" 60 'j status -json | python3 -c "import json,sys; print(json.load(sys.stdin)[\"state\"].get(\"update\"))"' None
wait_for "baza działa po aktualizacji" 30 'q "insert into x values(1); select 1"' 1
wait_for "instalator skończył" 20 'systemctl show -p ActiveState --value junk-db-update' inactive
[ "$(systemctl show -p Result --value junk-db-update)" = success ] || die "jednostka aktualizacji"

# Przejęte konto usługi próbuje oszukać instalatora działającego jako root.
sum=$(sha256sum /usr/local/bin/junk-db)
echo '{"sums":"e30=","sig":"AAAA","version":"MA=="}' | as tee $u/apply >/dev/null; sleep 2
as rm -f $u/apply; as ln -s /etc/shadow $u/apply; sleep 2
as rm -f $u/apply; as mkfifo $u/apply; sleep 2; as rm -f $u/apply; sleep 2
python3 - "$D/www/download/v0.90.1" "$f" <<'Y' | as tee $u/apply >/dev/null; sleep 3; as rm -f $u/apply
import json,base64,sys
r=lambda n: open(sys.argv[1]+'/'+n,'rb').read(); e=lambda n: base64.b64encode(r(n)).decode()
sys.stdout.buffer.write(json.dumps({'sums':e('SHA256SUMS'),'sig':e('SHA256SUMS.sig'),'version':e('VERSION')}).encode()+b'\n'+r(sys.argv[2]+'.tar.gz'))
Y
[ "$sum" = "$(sha256sum /usr/local/bin/junk-db)" ] || die "podmieniony program"
log=$(journalctl -u junk-db-update --no-pager)
[[ $log == *"podpis wydania się nie zgadza"* && $log == *"nie jest nowsza"* ]] || die "instalator nie sprawdził paczek"
echo "ok: bez podpisu, starsza wersja, dowiązanie i potok odrzucone"

publish 0.90.3; j update 2>"$D/j" || die "drugie polecenie update"
wait_for "wadliwe wydanie zatrzymane, powód widoczny" 120 'j status | grep -c "0.90.3 stanęła"' 1
j status | grep stanęła
wait_for "została wersja 0.90.2" 5 'junk-db version' 0.90.2
wait_for "baza działa po powrocie" 40 'q "insert into x values(2); select count(*)>1 from x"' t
echo GOTOWE
