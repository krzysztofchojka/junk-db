#!/bin/sh
# Zastępuje systemd w kontenerze: dołącza do sieci, pilnuje programu i instaluje
# aktualizacje z panelu. /data to trwały dysk; reszta znika przy każdym starcie.
set -u
exe=/usr/local/bin/junk-db dir=/var/lib/junk-db pid=/run/junk-db.pid saved=/data/bin/junk-db
invite=${JDB_INVITE:-}; unset JDB_INVITE
mkdir -p /data/db /data/bin /run/junk-db-update
chown junkdb /data/db; chmod 700 /data/db; chmod 755 /run/junk-db-update; rm -f "$pid"

# Program z dysku wygrywa z tym z obrazu tylko wtedy, gdy jest nowszy.
if [ -x "$saved" ] && v=$("$saved" version) && w=$("$exe" version) && [ "$v" != "$w" ] &&
  [ "$(printf '%s\n%s\n' "$v" "$w" | sort -V | tail -n 1)" = "$v" ]; then
  cp "$saved" "$exe.new" && mv "$exe.new" "$exe"
fi

if [ ! -e "$dir/config.json" ]; then
  [ -n "$invite" ] || { echo "Brak zaproszenia: ustaw JDB_INVITE"; sleep 30; exit 1; }
  # Sieć bywa chwilowo niegotowa, a nieudana próba nie zużywa zaproszenia.
  i=0
  until su-exec junkdb "$exe" "$dir" join -name "${JDB_NAME:-swiadek}" "$invite"; do
    i=$((i + 1)); [ $i -lt 20 ] || exit 1
    sleep 5
  done
fi

stamp() { stat -c '%i %Y %s' "$dir/updates/apply" 2>/dev/null; }
updates() {
  last=$(stamp)
  while sleep 2; do
    now=$(stamp); [ "$now" != "$last" ] || continue
    last=$now; [ -n "$now" ] || continue
    # Na dysk trafia dopiero wersja, która wstała i zobaczyła sieć.
    "$exe" "$dir" apply-update && cp "$exe" "$saved.new" && sync && mv "$saved.new" "$saved"
  done
}
updates & u=$!

stop=
trap 'stop=1; kill "$u" $(cat "$pid" 2>/dev/null) 2>/dev/null' TERM INT
while [ -z "$stop" ]; do
  su-exec junkdb "$exe" "$dir" run & p=$!
  echo "$p" > "$pid"
  while kill -0 "$p" 2>/dev/null; do wait "$p"; done
  rm -f "$pid"
  [ -n "$stop" ] || sleep 2
done
