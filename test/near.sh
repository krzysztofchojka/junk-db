#!/bin/bash
# near.sh postgres|mariadb PROGRAM: trzy serwery w osobnych sieciach, c jest o 110 ms dalej.
# Zapisy ma potwierdzać bliska kopia, po jej awarii daleka, a po powrocie znów bliska.
# Jako root; potrzebne silniki z /opt/junk-db oraz ip i tc.
set -euo pipefail
eng=$1; bin=$(realpath "$2"); R=/opt/junk-db; L=$(uname -m)-linux-gnu; P=jn${eng:0:1}$$
D=$(mktemp -d /tmp/$P.XXXX); cp "$bin" "$D/j"; chmod 755 "$D" "$D/j"; J=$D/j
declare -A pid
# Procesy silników przeżywają program, ale nie wyjdą ze swojej sieci.
stop() { local p; p=$(ip netns pids $P$1) && [ -z "$p" ] || kill -9 $p 2>/dev/null || true; }
end() { rc=$?; [ $rc = 0 ] || tail -n 25 "$D"/*.log; for x in a b c; do stop $x; ip netns del $P$x 2>/dev/null || true; done; ip netns del ${P}h 2>/dev/null || true; rm -rf "$D"; exit $rc; }
trap end EXIT
ns() { local x=$1; shift; ip netns exec $P$x setpriv --reuid nobody --regid nogroup --clear-groups env HOME="$D" "$@"; }
ip netns add ${P}h; ip -n ${P}h link add name br0 type bridge; ip -n ${P}h link set br0 up
i=0; for x in a b c; do i=$((i+1)); ip netns add $P$x
  ip -n ${P}h link add name v$x type veth peer name e netns $P$x; ip -n ${P}h link set v$x master br0 up
  ip -n $P$x addr add 10.99.0.$i/24 dev e; ip -n $P$x link set e up; ip -n $P$x link set lo up
  install -d -o nobody -g nogroup "$D/$x"; done
ip netns exec ${P}c tc qdisc add dev e root netem delay 55ms
ip netns exec ${P}h tc qdisc add dev vc root netem delay 55ms
run() { (ns $1 "$J" "$D/$1" run >> "$D/$1.log" 2>&1 &) ; }
st() { ns ${2:-a} "$J" "$D/${2:-a}" status -json 2>/dev/null | python3 -c "import json,sys
s=json.load(sys.stdin); st=s.get('State') or s.get('state'); d=(st.get('dbs') or st.get('DBs') or {}).get('app',{}); n=st.get('nodes') or st.get('Nodes')
print($1)" 2>/dev/null || true; }
until_() { local at=$SECONDS; while [ "$(st "$2")" != "$3" ]; do [ $((SECONDS-at)) -lt $4 ] || { echo "nie doczekałem się: $1 (jest: $(st "$2"))"; exit 1; }; sleep .5; done; echo "$1: po $((SECONDS-at)) s"; }
sync="n.get(d.get('sync',''),{}).get('name','-')"
opt=(-listen 0.0.0.0:7781 -pg-bin $R/pg18/usr/lib/postgresql/18/bin -pg-lib $R/pg18/usr/lib/$L -maria $R/maria)
ns a "$J" "$D/a" init -name a -addr http://10.99.0.1:7781 "${opt[@]}" >/dev/null; run a
i=1; for x in b c; do i=$((i+1)); inv=; ok=
  for _ in $(seq 30); do [ -n "$inv" ] || inv=$(ns a "$J" "$D/a" invite data 2>/dev/null) || true
    [ -n "$inv" ] && ns $x "$J" "$D/$x" join -name $x -addr http://10.99.0.$i:7781 "${opt[@]}" "$inv" >/dev/null 2>"$D/join" && ok=1 && break; sleep 1; done
  [ -n "$ok" ] || { cat "$D/join"; exit 1; }; run $x; done
for _ in $(seq 20); do ns a "$J" "$D/a" create -engine $eng -port 15000 app a,c,b >/dev/null 2>&1 && break; sleep 1; done
for _ in $(seq 120); do [ "$(st "$sync")" != - ] && break; sleep .5; done; echo "pierwsza pełna kopia: $(st "$sync")"
[ "$(st "$sync")" = b ] || until_ "bliska kopia przejmuje od dalekiej" "$sync" b 110
u=$(ns a "$J" "$D/a" url app | head -1)
sql() { if [ $eng = postgres ]; then LD_LIBRARY_PATH=$R/pg18/usr/lib/$L ip netns exec ${P}a timeout 20 $R/pg18/usr/lib/postgresql/18/bin/psql "$u" -qAtc "$1"
  else ip netns exec ${P}a timeout 20 python3 -c "import sys,urllib.parse as p,os
u=p.urlparse(sys.argv[1]); os.execv('$R/maria/usr/bin/mariadb',['mariadb','-N','-h127.0.0.1','-P%d'%u.port,'-u'+u.username,'-p'+p.unquote(u.password),'--skip-ssl',u.path[1:],'-e',sys.argv[2]])" "$u" "$1"; fi; }
sql "create table t(i int primary key)"
speed() { python3 - "$(for _ in $(seq 12); do n=$((n+1)); a=$(date +%s%N); sql "insert into t values($1$n)" >/dev/null; echo $((($(date +%s%N)-a)/1000000)); done | tr '\n' ' ')" <<'Y'
import sys; l=sorted(map(int,sys.argv[1].split())); print(l[len(l)//2])
Y
}
n=0; near=$(speed 1)
( k=0; while [ ! -e "$D/dość" ]; do k=$((k+1)); sql "insert into t values(9$k)" >/dev/null 2>&1 && echo 9$k >> "$D/ok"; done ) & w=$!
stop b; until_ "bez bliskiej potwierdza daleka" "$sync" c 60; far=$(speed 2)
run b; until_ "bliska wróciła i potwierdza" "$sync" b 150; back=$(speed 3)
touch "$D/dość"; wait $w
sql "select i from t" | sort > "$D/baza"; lost=$(sort "$D/ok" | comm -23 - "$D/baza" | wc -l)
echo "$eng: zapis z bliską $near ms, z daleką $far ms, po powrocie $back ms; potwierdzone $(wc -l < "$D/ok"), utracone $lost"
[ "$lost" = 0 ] && [ $((far-near)) -gt 60 ] && [ $((back-near)) -lt 60 ]
[ "$(grep -c 'jest bliżej' "$D/a.log")" -le 2 ]
# Kopia zapasowa: b oddaje potwierdzanie dalekiej, nie da się na nią przełączyć i nie przejmie bazy po awarii a.
main="n.get(d.get('primary',''),{}).get('name','-')"
ns a "$J" "$D/a" spare app b; until_ "b jest zapasowa, potwierdza daleka" "$sync" c 60
if ns a "$J" "$D/a" switch app b 2>/dev/null; then echo "przełączyła na zapasową"; exit 1; fi
sql "insert into t values(777)"; sleep 1; stop a
at=$SECONDS; while [ "$(st "$main" c)" != c ]; do [ "$(st "$main" c)" != b ] && [ $((SECONDS-at)) -lt 60 ] || { echo "po awarii główny: $(st "$main" c)"; exit 1; }; sleep .5; done; echo "po awarii a przejęła c, a nie zapasowa b: po $((SECONDS-at)) s"
sleep 12; [ "$(st "$main" c) $(st "$sync" c)" = "c -" ] || { echo "zapasowa potwierdza zapisy"; exit 1; }
ns c "$J" "$D/c" spare app -; for _ in $(seq 120); do [ "$(st "$sync" c)" = b ] && break; sleep .5; done; echo "bez ustawienia znów potwierdza: $(st "$sync" c)"; [ "$(st "$sync" c)" = b ]
echo OK
