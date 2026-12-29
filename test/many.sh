#!/bin/bash
# many.sh SILNIK:SCENARIUSZ…: testy awarii obok siebie, np. mariadb:Power postgres:Freeze
cd "$(dirname "$0")"; R=/opt/junk-db; L=$(uname -m)-linux-gnu
export JDB_PG_BIN=$R/pg18/usr/lib/postgresql/18/bin JDB_PG_LIB=$R/pg18/usr/lib/$L JDB_MARIA=$R/maria JDB_MONGO=${JDB_MONGO:-$R/mongo} JDB_BIN=${JDB_BIN:-$PWD/junk-db-linux-$(dpkg --print-architecture)}
i=0; for t in "$@"; do i=$((i+1)); (JDB_ENGINE=${t%:*} JDB_TEST_PORT=$((20000+i*500)) timeout 230 ./chaos.test -test.v -test.run "${t#*:}" > l$i.log 2>&1) & done; wait
i=0; bad=0; for t in "$@"; do i=$((i+1)); echo "== $t"; grep -E "przerwa|główny:|^---|chaos_test.go:[0-9]+: (nie docz|\[|odcięty|główny|kopia|backup|zawieszona)|panic|Błąd" l$i.log | cut -c1-240; grep -q '^--- PASS' l$i.log || bad=1; done; exit $bad
