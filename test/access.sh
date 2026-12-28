#!/bin/bash
# access.sh KATALOG: dostęp przez HTTPS na próbnej sieci z trzech serwerów (tu po
# http://127.0.0.1): tunel, API SQL, klasa PHP, awaria serwera i usunięcie klucza.
# W katalogu: junk-db-linux-ARCH, junk-db-connect-linux-ARCH, junkdb.php. Potrzebne silniki w /opt/junk-db.
set -uo pipefail
S=$(realpath "$1"); R=/opt/junk-db; A=$(dpkg --print-architecture); L=$(uname -m)-linux-gnu; P=${JDB_TEST_PORT:-28000}
D=$(mktemp -d /tmp/jdbacc.XXXXXX); B=$S/junk-db-linux-$A; C=$S/junk-db-connect-linux-$A; pids=()
stop() { pkill -KILL -f "$D/$1"; } # serwer razem z silnikami
trap 'stop ""; kill "${pids[@]}" 2>/dev/null; wait 2>/dev/null; rm -rf "$D"' EXIT
why() { tail -n 25 "$D"/*.log | grep -v raft:; }
die() { echo "BŁĄD: $*"; why; [ -z "${CI:-}" ] || echo "::error::$* $(why | tail -c 3500 | sed ':a;N;$!ba;s/\n/%0A/g')"; exit 1; }
ok() { echo "ok: $*"; }
has() { [[ $2 == *"$3"* ]] || die "$1: $2"; ok "$1"; }
bg() { local l=$1; shift; setsid "$@" >"$D/$l.log" 2>&1 </dev/null & pids+=($!); }
try() { local n=$1; shift; for _ in $(seq "$n"); do "$@" >"$D/try" 2>&1 && return 0; sleep 1; done; cat "$D/try"; return 1; }
E=(-pg-bin $R/pg18/usr/lib/postgresql/18/bin -pg-lib $R/pg18/usr/lib/$L -maria $R/maria -mongo ${JDB_MONGO:-$R/mongo})
"$B" "$D/a" init -name a -listen 127.0.0.1:$((P+1)) -addr http://127.0.0.1:$((P+1)) "${E[@]}"; bg a "$B" "$D/a" run
for x in "b 2 data 100" "c 3 witness 0"; do set -- $x
  I=; for _ in $(seq 20); do I=$("$B" "$D/a" invite $3 2>/dev/null) && break; sleep 1; done
  try 20 "$B" "$D/$1" join -name $1 -listen 127.0.0.1:$((P+$2)) -addr http://127.0.0.1:$((P+$2)) "${E[@]}" -port-shift $4 "$I" || die "join $1"
  bg $1 "$B" "$D/$1" run
done
try 20 "$B" "$D/a" create -port $((P+500)) pga a,b || die create
try 20 "$B" "$D/a" create -engine mariadb -port $((P+520)) maria a,b || die create
try 20 "$B" "$D/a" create -engine mongodb -port $((P+540)) mon a,b || die create
full() { "$B" "$D/a" status -json | python3 -c 'import json,sys; d=json.load(sys.stdin)["state"]["dbs"]; sys.exit(not(len(d)==3 and all(x.get("sync") for x in d.values())))'; }
try 60 full || die "brak pełnych kopii"
kp=$("$B" "$D/a" access pga test) && km=$("$B" "$D/a" access maria test) && kg=$("$B" "$D/a" access mon test) || die "klucze: $kp"
JDB_KEY=$kp bg cp "$C" -port $((P+700)); JDB_KEY=$km bg cm "$C" -port $((P+800)); JDB_KEY=$kg bg cg "$C" -port $((P+750))
ug=$("$B" "$D/a" url mon | head -1); ut=${ug/:$((P+540))/:$((P+750))}; mon_() { "$S/mongoclient" "$@"; }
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
try 20 mon_ "$ut" zażółć || die "tunel MongoDB"; has "MongoDB przez tunel, w transakcji" "$(mon_ "$ut")" zażółć
has "MongoDB: odczyt z kopii" "$(mon_ "$("$B" "$D/b" url mon | tail -1)")" zażółć
has "MongoDB: złe hasło" "$(mon_ "$(sed "s#//mon:[^@]*@#//mon:zle@#" <<<"$ut")")" "BŁĄD"
has "MongoDB: bez hasła" "$(mon_ "$(sed "s#//mon:[^@]*@#//#" <<<"$ut")")" "BŁĄD"
sec() { python3 -c 'import sys,json,base64; k=sys.argv[1][6:]; k=json.loads(base64.urlsafe_b64decode(k+"="*(-len(k)%4))); print(k["i"]+"."+k["s"])' "$1"; }
sp=$(sec "$kp")
api() { curl -s -m 30 -H "Authorization: Bearer $1" -d "$2" http://127.0.0.1:$((P+${3:-1}))/-/v1/sql; }
has "API: parametry i typy" "$(api $sp '{"queries":[{"sql":"select id, s, null::int, 1.5::float8, true from t where id=$1 and s=$2","params":[1,"zażółć"]}]}')" '"rows":[[1,"zażółć",null,1.5,true]]'
has "API: transakcja z błędem" "$(api $sp '{"queries":[{"sql":"insert into t values(50)"},{"sql":"insert into t values(50)"}]}')" 'zapytanie 2'
[ "$(psql_ 'select count(*) from t where id=50')" = 0 ] || die "transakcja nie została cofnięta"; ok "cofnięta w całości"
has "API: SET odrzucony" "$(api $sp '{"queries":[{"sql":"/* x */ set role none"}]}')" 'tego polecenia nie ma'
has "API: za duży wynik" "$(api $sp '{"queries":[{"sql":"select generate_series(1,20000)"}]}')" 'za duży'
has "API: zły sekret" "$(api ${sp}0 '{"queries":[{"sql":"select 1"}]}')" 'Nieprawidłowy'
has "API: MongoDB nie rozumie SQL" "$(api "$(sec "$kg")" '{"queries":[{"sql":"select 1"}]}')" 'tylko SQL'
has "klucz prowadzi do swojej bazy" "$(api $sp '{"queries":[{"sql":"select version()"}]}')" 'PostgreSQL'
[ "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: s1.example.com' -H "Authorization: Bearer $sp" -d '{}' http://127.0.0.1:$((P+1))/-/v1/sql)" = 403 ] || die "klucz przyjęty bez HTTPS"; ok "bez HTTPS odrzucony"
for u in root junkdb_repl mysql mariadb.sys "$(id -un)"; do [[ $(mu=$u mp= md= my_ 'select current_user()') == *"Access denied"* || $(mu=$u mp= md=mysql my_ 'select 1' 2>&1) == *ERROR* ]] || die "$u wchodzi przez tunel bez hasła"; done; ok "żadne konto MariaDB nie wchodzi tunelem bez hasła"
# Publiczny port: tylko z TLS, tylko użytkownik aplikacji, tylko z dozwolonych adresów.
j() { "$B" "$D/a" "$@"; }; ps=$(echo "$up" | sed 's,.*://[^:]*:\([^@]*\)@.*,\1,'); j ca > "$D/ca.pem"
for x in "pga a 1" "pga b 2" "maria a 3" "maria b 4" "mon a 5" "mon b 6"; do set -- $x; try 10 j public $1 $2 $((P+900+$3)) 127.0.0.1 127.0.0.0/8 || die "public $x"; done
pub() { LD_LIBRARY_PATH=$R/pg18/usr/lib/$L PGCONNECT_TIMEOUT=25 $R/pg18/usr/lib/postgresql/18/bin/psql -qAtX "postgresql://${2:-pga}:${3:-$ps}@127.0.0.1:$((P+901)),127.0.0.1:$((P+902))/pga?${4:-sslmode=verify-full&sslrootcert=$D/ca.pem}" -c "$1" 2>&1; }
mpub() { local p=$1 u=$2; shift 2; LD_LIBRARY_PATH=$R/maria/usr/lib/$L MYSQL_PWD=$mp $R/maria/usr/bin/mariadb --no-defaults -h127.0.0.1 -P$((P+900+p)) -u"$u" "$md" -N "$@" 2>&1; }
ssl=(--ssl-ca="$D/ca.pem" --ssl-verify-server-cert)
try 15 pub 'select 1' || die "publiczny port PostgreSQL"; try 15 mpub 3 "$mu" "${ssl[@]}" -e 'select 1' || die "publiczny port MariaDB"
try 15 mpub 4 "$mu" "${ssl[@]}" -e 'select 1' || die "publiczny port MariaDB na kopii"
has "publiczny PostgreSQL z pełnym sprawdzeniem certyfikatu" "$(pub 'select s from t where id=1')" zażółć
has "publiczna MariaDB z pełnym sprawdzeniem certyfikatu" "$(mpub 3 "$mu" "${ssl[@]}" -e "select concat('w',count(*)>0) from t")" w1
gu() { echo "${ug/:$((P+540))/:$((P+900+$1))}&${2:-tls=true&tlsCAFile=$D/ca.pem}"; }
try 15 mon_ "$(gu 5)" tls || die "publiczny port MongoDB"; has "publiczna MongoDB z pełnym sprawdzeniem certyfikatu" "$(mon_ "$(gu 6)")" tls
has "MongoDB bez TLS odrzucona" "$(mon_ "$(gu 5 tls=false)")" 'BŁĄD'
has "MongoDB: obcy certyfikat odrzucony" "$(mon_ "$(gu 5 tls=true)")" 'BŁĄD'
has "PostgreSQL bez TLS odrzucony" "$(pub 'select 1' pga "$ps" sslmode=disable)" 'wymagane szyfrowanie'
has "MariaDB bez TLS odrzucona" "$(mpub 3 "$mu" --skip-ssl -e 'select 1')" 'Wymagane szyfrowanie'
has "złe hasło PostgreSQL" "$(pub 'select 1' pga zle)" 'password authentication failed'
has "superużytkownik PostgreSQL odrzucony" "$(pub 'select 1' postgres)" 'tylko użytkownik pga'
has "root MariaDB odrzucony" "$(mpub 3 root "${ssl[@]}" -e 'select 1')" 'tylko uzytkownik'
has "złe hasło MariaDB" "$(mp=zle; mpub 3 "$mu" "${ssl[@]}" -e 'select 1')" 'Access denied'
j public pga b $((P+902)) 127.0.0.1 10.99.0.0/16,192.0.2.7; sleep 2
[[ $(LD_LIBRARY_PATH=$R/pg18/usr/lib/$L $R/pg18/usr/lib/postgresql/18/bin/psql "postgresql://pga:$ps@127.0.0.1:$((P+902))/pga?sslmode=require" -c 'select 1' 2>&1) == *closed* ]] || die "wpuszczony obcy adres"; ok "obcy adres odrzucony"
j public pga b $((P+902)) 127.0.0.1 127.0.0.0/8
php=; if command -v php >/dev/null && [[ $(php -m) == *curl* ]]; then php=1
if [[ $(php -m) == *pdo_mysql* ]]; then
  MP=$mp MU=$mu MD=$md CA=$D/ca.pem PT=$((P+903)) php -d error_reporting='E_ALL&~E_DEPRECATED' -r '$p=new PDO("mysql:host=127.0.0.1;port=".getenv("PT").";dbname=".getenv("MD"),getenv("MU"),getenv("MP"),[PDO::MYSQL_ATTR_SSL_CA=>getenv("CA")]); $s=$p->prepare("select ?+1"); $s->execute([41]); exit($s->fetchColumn()==42?0:1);' || die "PDO MariaDB"; ok "PHP PDO przez publiczny port"; else echo "pominięte: brak pdo_mysql"; fi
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
try 60 mon_ "$ut" po_awarii || die "MongoDB po awarii"; ok "MongoDB znów zapisuje po $(( $(date +%s)-t )) s"
has "MongoDB: nic nie zginęło" "$(mon_ "$ut")" "zażółć tls po_awarii"
[ "$(psql_ 'select count(*) from t where id in (1,2)')" = 2 ] || die "zginął zapis"
[ -z "$php" ] || { KP=$kp php -r 'require $argv[1]; $p=new JunkDB(getenv("KP")); $p->exec("insert into t values (3)"); exit(count($p->query("select 1 from t where id in (1,2,3)"))===3?0:1);' "$S/junkdb.php" || die "PHP po awarii"; ok "PHP samo przeszło na drugi serwer"; }
has "publiczny port po awarii (drugi host z listy)" "$(pub 'select 7')" 7
"$B" "$D/b" access maria drugi >/dev/null; "$B" "$D/b" access-off maria test && sleep 4 && has "usunięty klucz nie działa" "$(api "$(sec "$km")" '{"queries":[{"sql":"select 1"}]}' 2)" 'Nieprawidłowy'
grep -q 'odrzucił klucz' "$D/cm.log" || die "tunel MariaDB nie został zerwany"
# Usunięcie bazy odbiera klucze, także trwającym połączeniom.
echo pga | "$B" "$D/b" delete pga 2>/dev/null || die delete; sleep 5
has "po usunięciu bazy klucz nie działa" "$(api $sp '{"queries":[{"sql":"select 1"}]}' 2)" 'Nieprawidłowy'
grep -q 'odrzucił klucz' "$D/cp.log" || die "tunel nie został zerwany"; ok "tunel zerwany"
echo GOTOWE
