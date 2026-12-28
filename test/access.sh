#!/bin/bash
# access.sh KATALOG: dostęp przez HTTPS na próbnej sieci z trzech serwerów (tu po
# http://127.0.0.1): tunel, API SQL, klasa PHP, awaria serwera i usunięcie klucza.
# W katalogu: junk-db-linux-ARCH, junk-db-connect-linux-ARCH, junkdb.php. Potrzebne silniki w /opt/junk-db.
set -uo pipefail
S=$(realpath "$1"); R=/opt/junk-db; A=$(dpkg --print-architecture); L=$(uname -m)-linux-gnu; P=${JDB_TEST_PORT:-28000}
D=$(mktemp -d /tmp/jdbacc.XXXXXX); B=$S/junk-db-linux-$A; C=$S/junk-db-connect-linux-$A; pids=()
stop() { pkill -KILL -f "$D/$1"; } # serwer razem z silnikami
trap 'stop ""; kill "${pids[@]}" 2>/dev/null; wait 2>/dev/null; rm -rf "$D"' EXIT
die() { echo "BŁĄD: $*"; tail -n 25 "$D"/*.log; exit 1; }
ok() { echo "ok: $*"; }
bg() { local l=$1; shift; setsid "$@" >"$D/$l.log" 2>&1 </dev/null & pids+=($!); }
try() { local n=$1; shift; for _ in $(seq "$n"); do "$@" >"$D/try" 2>&1 && return 0; sleep 1; done; cat "$D/try"; return 1; }
E=(-pg-bin $R/pg18/usr/lib/postgresql/18/bin -pg-lib $R/pg18/usr/lib/$L -maria $R/maria)
"$B" "$D/a" init -name a -listen 127.0.0.1:$((P+1)) -addr http://127.0.0.1:$((P+1)) "${E[@]}"; bg a "$B" "$D/a" run
for x in "b 2 data 100" "c 3 witness 0"; do set -- $x
  I=; for _ in $(seq 20); do I=$("$B" "$D/a" invite $3 2>/dev/null) && break; sleep 1; done
  "$B" "$D/$1" join -name $1 -listen 127.0.0.1:$((P+$2)) -addr http://127.0.0.1:$((P+$2)) "${E[@]}" -port-shift $4 "$I" || die "join $1"
  bg $1 "$B" "$D/$1" run
done
try 20 "$B" "$D/a" create -port $((P+500)) pga a,b || die create
try 20 "$B" "$D/a" create -engine mariadb -port $((P+520)) maria a,b || die create
full() { "$B" "$D/a" status -json | python3 -c 'import json,sys; d=json.load(sys.stdin)["state"]["dbs"]; sys.exit(not(len(d)==2 and all(x.get("sync") for x in d.values())))'; }
try 60 full || die "brak pełnych kopii"
kp=$("$B" "$D/a" access pga test) && km=$("$B" "$D/a" access maria test) || die "klucze: $kp"
JDB_KEY=$kp bg cp "$C" -port $((P+700)); JDB_KEY=$km bg cm "$C" -port $((P+800))
up=$("$B" "$D/a" url pga | head -1 | sed "s/:$((P+500))/:$((P+700))/"); um=$("$B" "$D/a" url maria | head -1)
psql_() { LD_LIBRARY_PATH=$R/pg18/usr/lib/$L $R/pg18/usr/lib/postgresql/18/bin/psql -qAtX "$up" -c "$1"; }
my=$(python3 - "$um" <<'Y'
import sys,urllib.parse as u; x=u.urlparse(sys.argv[1]); print(x.username,u.unquote(x.password or ''),x.path.strip('/'))
Y
); set -- $my
my_() { LD_LIBRARY_PATH=$R/maria/usr/lib/$L MYSQL_PWD=$mp $R/maria/usr/bin/mariadb --no-defaults -h127.0.0.1 -P$((P+800)) -u"$mu" "$md" -N -e "$1"; }; mu=$1 mp=$2 md=$3
try 20 psql_ 'create table t(id int primary key, s text); insert into t values (1, $$zażółć$$)' || die "tunel PostgreSQL"
try 20 my_ 'create table t(id int auto_increment primary key, s text, b blob); insert into t(s) values ("a")' || die "tunel MariaDB"
[ "$(psql_ 'select s from t')" = zażółć ] || die odczyt; ok "oba silniki przez tunel"
sec() { python3 -c 'import sys,json,base64; k=sys.argv[1][6:]; k=json.loads(base64.urlsafe_b64decode(k+"="*(-len(k)%4))); print(k["i"]+"."+k["s"])' "$1"; }
sp=$(sec "$kp")
api() { curl -s -m 30 -H "Authorization: Bearer $1" -d "$2" http://127.0.0.1:$((P+${3:-1}))/-/v1/sql; }
has() { [[ $2 == *"$3"* ]] || die "$1: $2"; ok "$1"; }
has "API: parametry i typy" "$(api $sp '{"queries":[{"sql":"select id, s, null::int, 1.5::float8, true from t where id=$1 and s=$2","params":[1,"zażółć"]}]}')" '"rows":[[1,"zażółć",null,1.5,true]]'
has "API: transakcja z błędem" "$(api $sp '{"queries":[{"sql":"insert into t values(50)"},{"sql":"insert into t values(50)"}]}')" 'zapytanie 2'
[ "$(psql_ 'select count(*) from t where id=50')" = 0 ] || die "transakcja nie została cofnięta"; ok "cofnięta w całości"
has "API: SET odrzucony" "$(api $sp '{"queries":[{"sql":"/* x */ set role none"}]}')" 'tego polecenia nie ma'
has "API: za duży wynik" "$(api $sp '{"queries":[{"sql":"select generate_series(1,20000)"}]}')" 'za duży'
has "API: zły sekret" "$(api ${sp}0 '{"queries":[{"sql":"select 1"}]}')" 'Nieprawidłowy'
has "klucz jednej bazy nie otwiera drugiej" "$(api $sp '{"queries":[{"sql":"select version()"}]}')" 'PostgreSQL'
[ "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: s1.example.com' -H "Authorization: Bearer $sp" -d '{}' http://127.0.0.1:$((P+1))/-/v1/sql)" = 403 ] || die "klucz przyjęty bez HTTPS"; ok "bez HTTPS odrzucony"
php=; if command -v php >/dev/null && php -m | grep -qx curl; then php=1
cat > "$D/t.php" <<'H'
<?php require $argv[1]; $m = new JunkDB(getenv('KM')); $p = new JunkDB(getenv('KP'));
function eq($a, $b, $w) { if ($a !== $b) { echo "BŁĄD: $w "; var_dump($a); exit(1); } }
$bin = random_bytes(300);
$r = $m->exec('insert into t(s,b) values (?,?)', ['żółw', $bin]); eq($r['affected'], 1, 'affected'); if ($r['insert_id'] < 2) { echo 'insert_id'; exit(1); }
eq($m->query('select id,s,b from t where id=?', [$r['insert_id']]), [['id' => $r['insert_id'], 's' => 'żółw', 'b' => $bin]], 'wiersz');
eq($m->query('select id from t where id=1')[0]['id'], 1, 'liczba bez parametrów');
$p->transaction([['insert into t values ($1,$2)', [60, 'x']], ['update t set s=$1 where id=60', ['y']]]); eq($p->query('select s from t where id=60'), [['s' => 'y']], 'transakcja');
try { $p->query('select nic'); echo 'brak wyjątku'; exit(1); } catch (JunkDBException $e) {}
H
KM=$km KP=$kp php "$D/t.php" "$S/junkdb.php" || die PHP; ok "klasa PHP"; else echo "pominięte: PHP z curl nie ma na tym komputerze"; fi
# Wyrwana wtyczka serwera, przez który idzie tunel.
stop a; t=$(date +%s)
try 60 psql_ 'insert into t values (2)' || die "PostgreSQL po awarii"; ok "PostgreSQL znów zapisuje po $(( $(date +%s)-t )) s"
try 60 my_ 'insert into t(s) values ("b")' || die "MariaDB po awarii"; ok "MariaDB znów zapisuje po $(( $(date +%s)-t )) s"
[ "$(psql_ 'select count(*) from t where id in (1,2)')" = 2 ] || die "zginął zapis"
[ -z "$php" ] || { KP=$kp php -r 'require $argv[1]; $p=new JunkDB(getenv("KP")); $p->exec("insert into t values (3)"); exit(count($p->query("select 1 from t where id in (1,2,3)"))===3?0:1);' "$S/junkdb.php" || die "PHP po awarii"; ok "PHP samo przeszło na drugi serwer"; }
# Usunięcie bazy odbiera klucze, także trwającym połączeniom.
echo pga | "$B" "$D/b" delete pga 2>/dev/null || die delete; sleep 5
has "po usunięciu bazy klucz nie działa" "$(api $sp '{"queries":[{"sql":"select 1"}]}' 2)" 'Nieprawidłowy'
grep -q 'odrzucił klucz' "$D/cp.log" || die "tunel nie został zerwany"; ok "tunel zerwany"
echo GOTOWE
