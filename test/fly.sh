#!/bin/bash
# Kontener świadka: dołączenie, aktualizacja z panelu, restart i wycofanie wadliwej wersji.
#   fly.sh KATALOG dobra|wadliwa     (po: test/update.sh build KATALOG; obie można naraz)
set -euo pipefail
cd "$(dirname "$0")/.."; D=$(realpath "$1"); a=$(dpkg --print-architecture); t=jdbfly$$; W=$(mktemp -d); chmod 755 "$W"; cp -r "$D/www/download" "$W/"
docker build -q -t $t-k --target kontener -f deploy/fly/Dockerfile . >/dev/null
printf 'FROM %s-k\nRUN apk add --no-cache busybox-extras\nCOPY junk-db-linux-%s /usr/local/bin/junk-db\n' $t "$a" |
  docker build -q -t $t -f - "$D/0.90.1" >/dev/null
trap 'docker rm -fv $t-a $t-b $t-c >/dev/null 2>&1; docker volume rm $t-a $t-b $t-c >/dev/null 2>&1; docker rmi $t $t-k >/dev/null 2>&1; rm -rf "$W"' EXIT
die() { echo "BŁĄD: $*"; for n in a b c; do echo "== $n"; docker logs --tail 25 $t-$n 2>&1; done; exit 1; }
j() { docker exec $t-$1 su-exec junkdb junk-db /var/lib/junk-db "${@:2}"; }
wait_for() { for _ in $(seq "$2"); do [ "$(eval "$3" 2>/dev/null)" = "$4" ] && { echo "ok: $1"; return; }; sleep 1; done; die "$1"; }
publish() { mkdir -p "$W/latest/download"; cp "$W/download/v$1"/{VERSION,SHA256SUMS,SHA256SUMS.sig} "$W/latest/download/"; }
# Każdy kontener ma własny serwer wydań pod 127.0.0.1:8900.
up() { docker run -d --name $t-$1 --memory 200m -v $t-$1:/data -v "$W:/www:ro" "${@:2}" $t sh -c 'busybox-extras httpd -p 127.0.0.1:8900 -h /www; exec /start.sh' >/dev/null; }
docker run --rm -v $t-a:/data $t sh -c 'mkdir -p /data/db; chown junkdb /data/db; su-exec junkdb junk-db /var/lib/junk-db init -name a -listen 0.0.0.0:7781 -addr http://$(hostname -i):7781' >/dev/null
up a; ip=$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' $t-a)
# Adres nadaje dopiero docker, więc poprawiam go w ustawieniach przed pierwszym zaproszeniem.
docker exec $t-a sed -i "s|http://[0-9.]*:7781|http://$ip:7781|g" /data/db/config.json; docker restart -t 20 $t-a >/dev/null
wait_for "pierwszy serwer działa" 40 'j a invite witness | cut -c1-5' jdb1.
for n in b c; do up $n -e JDB_NAME=$n -e JDB_INVITE="$(j a invite witness)"; done
voters() { j a status -json | python3 -c 'import json,sys; s=json.load(sys.stdin); print(sorted(x["ver"] for x in s["seen"].values()))'; }
wait_for "świadkowie dołączyli" 60 voters "['0.90.1', '0.90.1', '0.90.1']"
e=$(docker exec $t-b su-exec junkdb sh -c 'tr "\0" "\n" < /proc/$(cat /run/junk-db.pid)/environ')
[[ $e == *JDB_NAME=b* && $e != *JDB_INVITE* ]] || die "zaproszenie widoczne w programie"
sleep 20 # tyle program czeka po starcie
if [ "$2" = dobra ]; then
  publish 0.90.2; j a update >/dev/null || die "polecenie update"
  wait_for "wszyscy na 0.90.2" 300 voters "['0.90.2', '0.90.2', '0.90.2']"
  wait_for "nowa wersja zapisana na dysku" 30 "docker exec $t-b /data/bin/junk-db version" 0.90.2
  docker rm -f $t-b >/dev/null; up b
  wait_for "po odtworzeniu kontenera nadal 0.90.2, bez zaproszenia" 60 "docker exec $t-b junk-db version" 0.90.2
  wait_for "znów w sieci" 40 voters "['0.90.2', '0.90.2', '0.90.2']"
  docker stop -t 5 $t-c >/dev/null; wait_for "działa bez jednego głosu" 30 'j a invite witness | cut -c1-5' jdb1.
  docker start $t-c >/dev/null; wait_for "wszyscy wrócili" 60 voters "['0.90.2', '0.90.2', '0.90.2']"
else
  publish 0.90.3; j a update >/dev/null || die "polecenie update"
  wait_for "wadliwe wydanie zatrzymane" 200 'j a status | grep -c "0.90.3 stanęła"' 1
  wait_for "wszyscy zostali na 0.90.1" 60 voters "['0.90.1', '0.90.1', '0.90.1']"
fi
echo GOTOWE
