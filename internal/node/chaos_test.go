package node

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Prawdziwe procesy i prawdziwy PostgreSQL. Wymaga JDB_PG_BIN (i ewentualnie JDB_PG_LIB).

type proc struct {
	t    *testing.T
	dir  string
	name string
	cmd  *exec.Cmd
}

var bin string

func sh(t *testing.T, args ...string) string {
	t.Helper()
	o, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, o)
	}
	return strings.TrimSpace(string(o))
}

var nextPort atomic.Int32

// Poniżej zakresu portów tymczasowych, żeby nikt nie zajął ich w trakcie testu.
func freePort(t *testing.T) int {
	base, err := strconv.Atoi(os.Getenv("JDB_TEST_PORT")) // różny dla testów uruchamianych obok siebie
	if err != nil {
		base = 20000
	}
	for range 50 {
		p := base + int(nextPort.Add(20))
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			l.Close()
			return p
		}
	}
	t.Fatal("brak wolnego portu")
	return 0
}

func (p *proc) start() {
	f, err := os.OpenFile(p.dir+".log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		p.t.Fatal(err)
	}
	p.cmd = exec.Command(bin, p.dir, "run")
	p.cmd.Stdout, p.cmd.Stderr = f, f
	if err := p.cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	f.Close()
}

func isMaria() bool { return os.Getenv("JDB_ENGINE") == "mariadb" }
func isMongo() bool { return os.Getenv("JDB_ENGINE") == "mongodb" }

// client: to samo w SQL i w MongoDB: tabela liczb.
type client struct {
	sql *sql.DB
	col *mongo.Collection
}

func dial(u string) client {
	name := "pgx"
	if isMongo() {
		x, _ := url.Parse(u)
		c, err := mongo.Connect(options.Client().ApplyURI(u).SetMaxPoolSize(1).SetServerSelectionTimeout(22 * time.Second))
		if err != nil {
			panic(err)
		}
		return client{col: c.Database(strings.Trim(x.Path, "/")).Collection("t")}
	}
	if isMaria() {
		x, _ := url.Parse(u)
		pw, _ := x.User.Password()
		name, u = "mysql", fmt.Sprintf("%s:%s@tcp(%s)%s?interpolateParams=true", x.User.Username(), pw, x.Host, x.Path)
	}
	d, err := sql.Open(name, u)
	if err != nil {
		panic(err)
	}
	d.SetMaxOpenConns(1)
	return client{sql: d}
}

func (c client) Close() {
	if c.sql != nil {
		c.sql.Close()
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	c.col.Database().Client().Disconnect(ctx)
}

func (c client) create(ctx context.Context) (err error) {
	if c.sql != nil {
		_, err = c.sql.ExecContext(ctx, "create table t(i int primary key)")
		return
	}
	return c.col.Database().CreateCollection(ctx, "t")
}

func (c client) add(ctx context.Context, i int) (err error) {
	if c.sql != nil {
		_, err = c.sql.ExecContext(ctx, fmt.Sprintf("insert into t values(%d)", i))
		return
	}
	_, err = c.col.InsertOne(ctx, bson.D{{Key: "_id", Value: i}})
	return
}

func (c client) all(ctx context.Context) (l []int, err error) {
	if c.sql == nil {
		cur, err := c.col.Find(ctx, bson.D{})
		if err != nil {
			return nil, err
		}
		var r []struct {
			I int `bson:"_id"`
		}
		err = cur.All(ctx, &r)
		for _, x := range r {
			l = append(l, x.I)
		}
		return l, err
	}
	rows, err := c.sql.QueryContext(ctx, "select i from t")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		if err := rows.Scan(&i); err != nil {
			return nil, err
		}
		l = append(l, i)
	}
	return l, rows.Err()
}

// postmaster sprawdza katalog procesu: numer ze starego pliku mógł już trafić do cudzego programu.
func (p *proc) postmaster() int {
	l, _ := filepath.Glob(filepath.Join(p.dir, "db/app*"))
	if len(l) == 0 {
		return 0
	}
	f := "data/postmaster.pid"
	cwd := filepath.Join(l[0], "data")
	if isMaria() || isMongo() {
		f = "pid"
	}
	if isMongo() {
		cwd = l[0]
	}
	b, _ := os.ReadFile(filepath.Join(l[0], f))
	i, _ := strconv.Atoi(strings.SplitN(string(b), "\n", 2)[0])
	if d, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", i)); err != nil || d != cwd {
		return 0
	}
	return i
}

func (p *proc) kill() { // jak wyrwanie wtyczki
	p.cmd.Process.Kill()
	if i := p.postmaster(); i > 0 {
		syscall.Kill(i, syscall.SIGKILL)
	}
	p.cmd.Wait()
}

func (p *proc) status() (s Status) {
	o, err := exec.Command(bin, p.dir, "status", "-json").Output()
	if err == nil {
		json.Unmarshal(o, &s)
	}
	return
}

func wait(t *testing.T, what string, d time.Duration, f func() bool) time.Duration {
	t.Helper()
	at := time.Now()
	for !f() {
		if time.Since(at) > d {
			t.Fatalf("nie doczekałem się: %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return time.Since(at)
}

// writer zapisuje kolejne numery i pamięta tylko potwierdzone.
type writer struct {
	mu   sync.Mutex
	ok   map[int]bool
	last time.Time
	gap  time.Duration
}

func (w *writer) reset() { w.mu.Lock(); w.gap = 0; w.mu.Unlock() }
func (w *writer) stat() (int, time.Time, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.ok), w.last, w.gap
}

func (w *writer) run(ctx context.Context, addr string, base int) {
	c := dial(addr)
	defer c.Close()
	for i := base; ctx.Err() == nil; i++ {
		q, cancel := context.WithTimeout(ctx, 25*time.Second)
		err := c.add(q, i)
		cancel()
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		w.mu.Lock()
		w.ok[i] = true
		if !w.last.IsZero() {
			w.gap = max(w.gap, time.Since(w.last))
		}
		w.last = time.Now()
		w.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
}

// Trzy niezależne sieci naraz, żeby całość trwała około minuty.
func TestChaosPower(t *testing.T)  { t.Parallel(); chaos(t, "power") }
func TestChaosFreeze(t *testing.T) { t.Parallel(); chaos(t, "freeze") }
func TestChaosQuorum(t *testing.T) { t.Parallel(); chaos(t, "quorum") }
func TestChaosHang(t *testing.T)   { t.Parallel(); chaos(t, "hang") }
func TestChaosRescue(t *testing.T) { t.Parallel(); chaos(t, "rescue") }

var build sync.Once

func chaos(t *testing.T, part string) {
	pgbin, eng := os.Getenv("JDB_PG_BIN"), "postgres"
	if isMaria() || isMongo() {
		eng = os.Getenv("JDB_ENGINE")
	}
	if pgbin == "" && eng == "postgres" {
		t.Skip("brak JDB_PG_BIN")
	}
	root, err := os.MkdirTemp("", "jdb") // t.TempDir ma za długą ścieżkę dla gniazd
	if err != nil {
		t.Fatal(err)
	}
	build.Do(func() {
		if bin = os.Getenv("JDB_BIN"); bin != "" {
			return
		}
		bin = filepath.Join(os.TempDir(), fmt.Sprintf("junk-db-test-%d", os.Getpid()))
		if o, err := exec.Command("go", "build", "-race", "-o", bin, "../..").CombinedOutput(); err != nil {
			t.Errorf("%v %s", err, o)
		}
	})
	ps := map[string]*proc{}
	t.Cleanup(func() {
		for _, p := range ps {
			if p.cmd != nil {
				p.kill()
			}
			if t.Failed() {
				b, _ := os.ReadFile(p.dir + ".log")
				t.Logf("=== %s\n%s", p.name, b)
				b = nil
				if l, _ := filepath.Glob(filepath.Join(p.dir, "db/app*/*.log")); len(l) > 0 {
					b, _ = os.ReadFile(l[0])
				}
				t.Logf("=== %s silnik\n%s", p.name, b[max(0, len(b)-3000):])
			}
		}
		l, _ := filepath.Glob("/proc/[0-9]*/cmdline") // silniki przeżywają zabity program
		for _, f := range l {
			if b, _ := os.ReadFile(f); strings.Contains(string(b), root+"/") {
				if i, _ := strconv.Atoi(strings.Split(f, "/")[2]); i > 1 && i != os.Getpid() {
					syscall.Kill(i, syscall.SIGKILL)
				}
			}
		}
		os.RemoveAll(root)
	})
	mk := func(name string) (*proc, []string) {
		p := &proc{t: t, dir: filepath.Join(root, name), name: name}
		ps[name] = p
		l := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		a := []string{"-name", name, "-listen", l, "-pg-bin", pgbin, "-pg-lib", os.Getenv("JDB_PG_LIB"), "-maria", os.Getenv("JDB_MARIA"), "-mongo", os.Getenv("JDB_MONGO")}
		if name == "b" { // jedna maszyna, więc porty baz nie mogą się pokrywać
			a = append(a, "-port-shift", "10")
		}
		if name == "c" {
			a = append(a, "-port-shift", "20")
		}
		if name != "w" { // świadek jest za NAT-em
			a = append(a, "-addr", "http://"+l)
		}
		return p, a
	}
	a, args := mk("a")
	sh(t, append([]string{a.dir, "init"}, args...)...)
	a.start()
	wait(t, "lider", 20*time.Second, func() bool { return a.status().Leased })
	join := func(from *proc, name, role string) (p *proc, args []string, inv string) {
		p, args = mk(name)
		inv = sh(t, from.dir, "invite", role)
		sh(t, append(append([]string{p.dir, "join"}, args...), inv)...)
		p.start()
		wait(t, "dołączenie "+name, 30*time.Second, func() bool { return p.status().Leased })
		return
	}
	for _, x := range [][2]string{{"b", "data"}, {"w", "witness"}} {
		p, args, inv := join(a, x[0], x[1])
		if o, err := exec.Command(bin, append(append([]string{p.dir + "2", "join"}, args...), inv)...).CombinedOutput(); err == nil {
			t.Fatalf("zaproszenie zadziałało dwa razy: %s", o)
		}
	}
	b, w := ps["b"], ps["w"]

	port := freePort(t)
	var out []byte
	wait(t, "utworzenie bazy", 20*time.Second, func() bool { // a musi najpierw poznać wersje wszystkich
		out, err = exec.Command(bin, a.dir, "create", "-engine", eng, "-port", fmt.Sprint(port), "app", "a,b").CombinedOutput()
		return err == nil || !strings.Contains(string(out), "najpierw wszystkie")
	})
	if err != nil {
		t.Fatalf("create: %s", out)
	}
	full := func() bool { d := a.status().State.DBs["app"]; return d.Sync != "" }
	fullAny := func() bool {
		for _, p := range ps {
			// Dopiero co wznowiony serwer zna jeszcze stary stan, stąd dzierżawa.
			if s := p.status(); s.Leased && s.State.DBs["app"].Sync != "" && s.Seen[s.State.DBs["app"].Primary].DBs["app"].Primary {
				return true
			}
		}
		return false
	}
	t.Logf("pełna kopia po %v", wait(t, "pełna kopia", 60*time.Second, full))
	if strings.Contains(string(must(os.ReadFile(filepath.Join(w.dir, "config.json")))), "data_key") {
		t.Fatal("świadek ma klucz haseł")
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	addr := func(p *proc) string {
		return strings.Split(sh(t, p.dir, "url", "app"), "\n")[0]
	}
	ua, ub := addr(a), addr(b)
	c := dial(ua)
	if err := c.create(ctx); err != nil {
		t.Fatal(err)
	}
	c.Close()
	// Dwie aplikacje, po jednej na serwer; razem mają zapisywać mimo każdej awarii.
	wa, wb := &writer{ok: map[int]bool{}}, &writer{ok: map[int]bool{}}
	var wg sync.WaitGroup
	wg.Go(func() { wa.run(ctx, ua, 0) })
	wg.Go(func() { wb.run(ctx, ub, 100_000_000) })

	primary := func() *proc {
		for _, p := range ps {
			s := p.status()
			if d, ok := s.State.DBs["app"]; ok && s.Leased {
				return ps[s.State.Nodes[d.Primary].Name]
			}
		}
		return nil
	}
	other := func(p *proc) (*proc, *writer) {
		if p == a {
			return b, wb
		}
		return a, wa
	}
	moves := func(what string, hurt func(*proc), heal func(*proc)) {
		t.Helper()
		wait(t, "pełna kopia przed: "+what, 90*time.Second, fullAny)
		time.Sleep(time.Second)
		p := primary()
		o, wr := other(p)
		wr.reset()
		at := time.Now()
		hurt(p)
		wait(t, "nowy główny po: "+what, 40*time.Second, func() bool {
			s := o.status()
			return s.State.Nodes[s.State.DBs["app"].Primary].Name == o.name
		})
		wait(t, "zapisy po: "+what, 30*time.Second, func() bool {
			_, l, _ := wr.stat()
			return time.Since(l) < time.Second && time.Since(at) > 2*time.Second
		})
		_, _, gap := wr.stat()
		t.Logf("%-28s przerwa w zapisie %v", what, gap.Round(100*time.Millisecond))
		heal(p)
	}
	verify := func(u, where string) {
		c := dial(u)
		defer c.Close()
		l, err := c.all(context.Background())
		if err != nil {
			t.Fatal(where, err)
		}
		have := map[int]bool{}
		for _, i := range l {
			have[i] = true
		}
		lost := 0
		for _, w := range []*writer{wa, wb} {
			for i := range w.ok {
				if !have[i] {
					lost++
				}
			}
		}
		t.Logf("%s: potwierdzone %d, w bazie %d, utracone %d", where, len(wa.ok)+len(wb.ok), len(l), lost)
		if lost > 0 {
			t.Errorf("%s: utracono potwierdzone zapisy: %d", where, lost)
		}
	}
	switch part {
	case "power":
		moves("wyrwana wtyczka", (*proc).kill, (*proc).start)
		moves("druga wyrwana wtyczka", (*proc).kill, (*proc).start)
		if isMongo() { // MongoDB potrafi zawiesić się przy wyrównywaniu danych
			wait(t, "pełna kopia przed zawieszeniem", 90*time.Second, fullAny)
			o, _ := other(primary())
			old := o.postmaster()
			syscall.Kill(old, syscall.SIGSTOP)
			at := wait(t, "ponowny start zawieszonej kopii", 60*time.Second, func() bool { i := o.postmaster(); return i > 0 && i != old })
			t.Logf("zawieszona kopia uruchomiona ponownie po %v", at.Round(time.Second))
			wait(t, "główny bez zawieszonej kopii", 5*time.Second, func() bool { _, l, _ := wa.stat(); return time.Since(l) < time.Second })
		}
	case "freeze":
		moves("zawieszony program", func(p *proc) { p.cmd.Process.Signal(syscall.SIGSTOP) }, func(p *proc) { p.cmd.Process.Signal(syscall.SIGCONT) })
		moves("planowane przełączenie", func(p *proc) { o, _ := other(p); sh(t, p.dir, "switch", "app", o.name) }, func(p *proc) {
			at := time.Now()
			wait(t, "pełna kopia po przełączeniu", 60*time.Second, fullAny)
			t.Logf("dawny główny znów pełną kopią po %v", time.Since(at).Round(100*time.Millisecond))
			// Czyste przełączenie nie może kosztować pobierania całej bazy.
			b, _ := os.ReadFile(p.dir + ".log")
			if i := bytes.LastIndex(b, []byte("odłożone")); i > 0 {
				t.Errorf("przełączenie nie poszło za pierwszym razem: %s", b[max(0, i-200):])
			}
			if n := bytes.Count(b, []byte("wracam jako kopia")); n > 1 { // raz po zawieszeniu
				t.Errorf("dawny główny wstał jeszcze raz (%d)", n)
			}
		})
	case "hang": // silnik żyje, ale nie odpowiada; serwer wokół niego jest zdrowy
		stuck := func(p *proc) { // razem z procesami połączeń PostgreSQL
			top := p.postmaster()
			l, _ := filepath.Glob("/proc/[0-9]*/stat")
			for _, f := range l {
				b, _ := os.ReadFile(f)
				if x := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:])); len(x) > 1 && x[1] == strconv.Itoa(top) {
					i, _ := strconv.Atoi(filepath.Base(filepath.Dir(f)))
					syscall.Kill(i, syscall.SIGSTOP)
				}
			}
			syscall.Kill(top, syscall.SIGSTOP)
		}
		old := 0
		for _, what := range []string{"zawieszony silnik", "drugi zawieszony silnik"} {
			moves(what, func(p *proc) { old = p.postmaster(); stuck(p) }, func(p *proc) {
				wait(t, "zawieszony proces zabity", 20*time.Second, func() bool { return p.postmaster() != old })
				at := time.Now()
				wait(t, "dawny główny znów pełną kopią", 90*time.Second, fullAny)
				t.Logf("dawny główny znów pełną kopią po %v", time.Since(at).Round(100*time.Millisecond))
			})
		}
		// Krótkie zacięcie nie może niczego przełączać ani zabijać.
		time.Sleep(time.Second)
		p := primary()
		old = p.postmaster()
		syscall.Kill(old, syscall.SIGSTOP)
		time.Sleep(6 * time.Second)
		syscall.Kill(old, syscall.SIGCONT)
		time.Sleep(3 * time.Second)
		if primary() != p || p.postmaster() != old {
			t.Errorf("krótkie zacięcie przełączyło bazę")
		}
		// Nie ma kto przejąć: silnik ma wstać od nowa u siebie.
		wait(t, "pełna kopia przed zawieszeniem samotnego", 90*time.Second, fullAny)
		o, _ := other(p)
		_, wr := other(o)
		o.kill()
		wait(t, "praca bez kopii", 40*time.Second, func() bool {
			_, l, _ := wr.stat()
			return p.status().State.DBs["app"].Sync == "" && time.Since(l) < time.Second
		})
		old = p.postmaster()
		wr.reset()
		stuck(p)
		wait(t, "ponowny start samotnego silnika", 90*time.Second, func() bool {
			_, l, _ := wr.stat()
			i := p.postmaster()
			return i > 0 && i != old && time.Since(l) < time.Second
		})
		_, _, gap := wr.stat()
		t.Logf("samotny zawieszony silnik: przerwa w zapisie %v", gap.Round(100*time.Millisecond))
		o.start()
		wait(t, "powrót kopii", 60*time.Second, fullAny)
	case "quorum":
		wait(t, "pełna kopia", 90*time.Second, fullAny)
		p := primary()
		_, before, _ := wa.stat()
		syscall.Kill(p.postmaster(), syscall.SIGKILL)
		wait(t, "powrót samego silnika", 40*time.Second, func() bool {
			_, l1, _ := wa.stat()
			_, l2, _ := wb.stat()
			return l1.After(before.Add(3*time.Second)) && time.Since(l1) < time.Second && time.Since(l2) < time.Second
		})

		// Bez większości nie wolno potwierdzać zapisów.
		wait(t, "pełna kopia", 90*time.Second, fullAny)
		p = primary()
		o, _ := other(p)
		w.kill()
		o.kill()
		time.Sleep(leaseTTL + 3*time.Second)
		_, l1, _ := wa.stat()
		_, l2, _ := wb.stat()
		time.Sleep(4 * time.Second)
		_, m1, _ := wa.stat()
		_, m2, _ := wb.stat()
		if !m1.Equal(l1) || !m2.Equal(l2) {
			t.Fatal("odcięty serwer dalej potwierdza zapisy")
		}
		w.start()
		o.start()
		wait(t, "powrót po utracie większości", 60*time.Second, func() bool { _, l, _ := wa.stat(); return l.After(m1) && time.Since(l) < time.Second })

		// Padają oba serwery z danymi, wraca tylko główny: ma wszystko, więc rusza sam.
		wait(t, "pełna kopia przed podwójną awarią", 90*time.Second, fullAny)
		p = primary()
		o, _ = other(p)
		_, wr := other(o)
		p.kill()
		o.kill()
		p.start()
		at := time.Now()
		wait(t, "praca głównego bez kopii", 60*time.Second, func() bool { _, l, _ := wr.stat(); return l.After(at) && time.Since(l) < time.Second })
		t.Logf("po awarii obu główny pracuje sam, przerwa w zapisie %v", time.Since(at).Round(100*time.Millisecond))
		o.start()
		wait(t, "powrót kopii", 40*time.Second, func() bool {
			s := o.status()
			for id, x := range s.Seen {
				if s.State.Nodes[id].Name == o.name && time.Since(x.Seen) < 3*time.Second && x.DBs["app"].Recv {
					return s.Leased
				}
			}
			return false
		})
	}
	if part == "rescue" {
		say := func(p *proc, in string, args ...string) (string, error) {
			c := exec.Command(bin, append([]string{p.dir}, args...)...)
			c.Stdin = strings.NewReader(in)
			o, err := c.CombinedOutput()
			return strings.TrimSpace(string(o)), err
		}
		sh(t, a.dir, "backup-to", "dir:"+filepath.Join(root, "kopie"))
		key := sh(t, a.dir, "rescue")

		// Jeden serwer przepadł: skreślamy go i dodajemy nowy.
		if o, err := say(a, "", "remove", "w"); err == nil || !strings.Contains(o, "działa") {
			t.Fatalf("usunięto działający serwer: %s", o)
		}
		w.kill()
		wait(t, "usunięcie martwego świadka", 30*time.Second, func() bool { _, err := say(a, "", "remove", "w"); return err == nil })
		wait(t, "dwa serwery w stanie", 10*time.Second, func() bool { return len(b.status().State.Nodes) == 2 })
		v, _, _ := join(a, "v", "witness")
		w.start()
		time.Sleep(3 * time.Second)
		if w.status().Leased || len(a.status().State.Nodes) != 3 {
			t.Fatal("usunięty serwer wrócił do sieci")
		}
		w.kill()

		// Przepadły dwa z trzech: ostatni zostaje sam, z kompletem danych.
		wait(t, "pełna kopia przed stratą dwóch", 90*time.Second, fullAny)
		time.Sleep(time.Second)
		p := primary()
		o, wr := other(p)
		if _, err := say(o, o.name, "alone"); err == nil {
			t.Fatal("alone zadziałało przy działającym programie")
		}
		p.kill()
		v.kill()
		time.Sleep(time.Second)
		o.cmd.Process.Signal(syscall.SIGTERM)
		o.cmd.Wait()
		if x, err := say(o, "nie", "alone"); err == nil {
			t.Fatalf("alone bez potwierdzenia: %s", x)
		}
		x, err := say(o, o.name, "alone")
		if err != nil || !strings.Contains(x, "app: komplet danych") {
			t.Fatalf("alone: %v %s", err, x)
		}
		at := time.Now()
		o.start()
		wait(t, "praca ostatniego serwera", 60*time.Second, func() bool { _, l, _ := wr.stat(); return l.After(at) && time.Since(l) < time.Second })
		t.Logf("ostatni serwer przyjmuje zapisy po %v", time.Since(at).Round(100*time.Millisecond))
		p.start() // dawny główny nie może wrócić jako druga wersja bazy
		time.Sleep(leaseTTL + margin)
		if p.status().Leased || len(o.status().State.Nodes) != 1 {
			t.Fatal("skreślony serwer znów działa")
		}
		p.kill()
		stop()
		wg.Wait()
		verify(addr(o), "ostatni serwer")

		// Odbudowa: nowy serwer dostaje pełną kopię.
		c, _, _ := join(o, "c", "data")
		wait(t, "przydzielenie bazy", 10*time.Second, func() bool { _, err := say(o, "", "members", "app", o.name+",c"); return err == nil })
		wait(t, "kopia na nowym serwerze", 60*time.Second, func() bool { return o.status().State.DBs["app"].Sync != "" })
		name := sh(t, o.dir, "backup", "app")
		old := sh(t, o.dir, "url", "app")

		// Przepadło wszystko: nowa sieć z samego klucza i kopii.
		o.kill()
		c.kill()
		n, args := mk("n")
		os.Setenv("JDB_RESCUE", "jdbkey1.zle") // tylko ten test go używa
		if x, err := say(n, "", append([]string{"init"}, args...)...); err == nil {
			t.Fatalf("zły klucz przyjęty: %s", x)
		}
		os.Setenv("JDB_RESCUE", key)
		sh(t, append([]string{n.dir, "init"}, args...)...)
		n.start()
		wait(t, "nowa sieć", 20*time.Second, func() bool { return n.status().Leased })
		sh(t, n.dir, "backup-to", "dir:"+filepath.Join(root, "kopie"))
		if l := sh(t, n.dir, "backups"); !strings.Contains(l, name) {
			t.Fatalf("nowa sieć nie widzi kopii: %s", l)
		}
		wait(t, "odtworzenie", 20*time.Second, func() bool {
			_, err := say(n, "", "restore", "-port", fmt.Sprint(port), name, "app", "n")
			return err == nil
		})
		wait(t, "odtworzona baza", 60*time.Second, func() bool {
			s := n.status()
			return s.Seen[s.State.DBs["app"].Primary].DBs["app"].Primary
		})
		u := func(s string) string { x, _ := url.Parse(strings.Split(s, "\n")[0]); return x.User.String() + x.Path }
		if now := sh(t, n.dir, "url", "app"); u(now) != u(old) {
			t.Fatal("po odtworzeniu zmieniło się hasło aplikacji")
		}
		time.Sleep(time.Second)
		verify(addr(n), "nowa sieć z klucza")
		return
	}
	wait(t, "pełna kopia na koniec", 90*time.Second, fullAny)
	stop()
	wg.Wait()
	verify(ua, "główny")
	if part == "quorum" { // kopia zapasowa i odtworzenie jako druga baza
		sh(t, a.dir, "backup-to", "-keep", "2", "dir:"+filepath.Join(root, "kopie"))
		name := sh(t, b.dir, "backup", "app") // b prosi głównego, kimkolwiek jest
		port2 := freePort(t)
		sh(t, a.dir, "restore", "-port", fmt.Sprint(port2), name, "druga", "a,b")
		at := wait(t, "pełna kopia odtworzonej bazy", 90*time.Second, func() bool { return a.status().State.DBs["druga"].Sync != "" })
		t.Logf("kopia %s odtworzona w %v", name, at.Round(time.Second))
		verify(strings.Split(sh(t, a.dir, "url", "druga"), "\n")[0], "odtworzona")
	}
	time.Sleep(time.Second)
	for _, p := range []*proc{a, b} { // port odczytu na każdym serwerze
		verify(strings.Split(sh(t, p.dir, "url", "app"), "\n")[1], "odczyt "+p.name)
	}
	if part == "freeze" { // mniej kopii, znów dwie, a na koniec usunięcie i nowa baza o tej samej nazwie
		p := primary()
		o, _ := other(p)
		if out, err := exec.Command(bin, p.dir, "members", "app", o.name).CombinedOutput(); err == nil {
			t.Fatalf("odebrano bazę głównemu: %s", out)
		}
		ctx2 := context.Background()
		trash := func(p *proc) int { l, _ := filepath.Glob(filepath.Join(p.dir, "kosz/app*")); return len(l) }
		sh(t, p.dir, "members", "app", p.name)
		wait(t, "kopia w koszu", 30*time.Second, func() bool { return trash(o) == 1 })
		c := dial(addr(o))
		if err := c.add(ctx2, -1); err != nil { // zapis nie może już czekać na odjętą kopię
			t.Fatal(err)
		}
		c.Close()
		sh(t, p.dir, "members", "app", p.name+","+o.name)
		wait(t, "kopia wróciła", 60*time.Second, fullAny)
		cmd := exec.Command(bin, p.dir, "delete", "app")
		cmd.Stdin = strings.NewReader("app\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		wait(t, "obie w koszu", 40*time.Second, func() bool { return trash(o) == 2 && trash(p) == 1 })
		sh(t, p.dir, "create", "-engine", eng, "-port", fmt.Sprint(port), "app", "a,b")
		time.Sleep(3 * time.Second)
		wait(t, "nowa baza o tej samej nazwie", 60*time.Second, fullAny)
		c = dial(addr(o))
		if err := c.create(ctx2); err != nil {
			t.Fatalf("nowa baza nie jest pusta: %v", err)
		}
		c.Close()
		t.Logf("kopia odjęta, dodana, baza usunięta i utworzona od nowa")
	}
	for _, p := range ps {
		if l, _ := os.ReadFile(p.dir + ".log"); strings.Contains(string(l), "DATA RACE") {
			t.Errorf("%s: wyścig w pamięci", p.name)
		}
	}
}

func TestMain(m *testing.M) {
	c := m.Run()
	if os.Getenv("JDB_BIN") == "" && bin != "" {
		os.Remove(bin)
	}
	os.Exit(c)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
