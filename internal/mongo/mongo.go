// Package mongo steruje jednym procesem MongoDB. O tym, kto jest głównym, decyduje
// junk-db, a nie wybory MongoDB: w jej ustawieniach tylko jeden serwer może nim
// zostać, a głos poza nim ma najwyżej ta kopia, na którą czekają zapisy.
// Dlatego do działania wystarczą dwa serwery z danymi i świadek bez MongoDB.
package mongo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"junkdb/internal/engine"
)

type Mongo struct {
	Root string // katalog z bin/
	Dir  string
	Base string // baza i użytkownik aplikacji
	Node string
	Sec  engine.Secret
	// Members to serwery, które mają trzymać tę bazę.
	Members func() []string
	// Dial łączy z MongoDB na innym serwerze.
	Dial func(id string) (net.Conn, error)

	mu    sync.Mutex
	c     *driver.Client
	links map[string]net.Listener
	hung  time.Time // od kiedy kopia nie odpowiada albo cofa zmiany
	froze bool
}

const (
	sockName = "mongodb-27017.sock"
	setName  = "junkdb"
)

func (m *Mongo) data() string    { return filepath.Join(m.Dir, "data") }
func (m *Mongo) Sock() string    { return filepath.Join(m.Dir, "s", sockName) }
func (m *Mongo) pidFile() string { return filepath.Join(m.Dir, "pid") }
func (m *Mongo) mark() string    { return filepath.Join(m.data(), "junkdb.primary") }
func (m *Mongo) log() string     { return filepath.Join(m.Dir, "mongo.log") }

func exists(f string) bool { _, err := os.Stat(f); return err == nil }

func (m *Mongo) HasData() bool   { return exists(filepath.Join(m.data(), "WiredTiger")) }
func (m *Mongo) IsStandby() bool { return !exists(m.mark()) }

func (m *Mongo) pid() int {
	b, _ := os.ReadFile(m.pidFile())
	p, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if p <= 0 {
		return 0
	}
	// Numer mógł już trafić do innego programu; nasz mongod pracuje w swoim katalogu.
	if d, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", p)); err != nil || d != m.Dir {
		return 0
	}
	return p
}

func (m *Mongo) Running() bool { return m.pid() != 0 }

// host to nazwa serwera w ustawieniach MongoDB: gniazdo względem katalogu bazy.
// Na każdym serwerze jest taka sama, a prowadzi przez tunel junk-db, więc działa
// za NAT-em i nie zajmuje portów.
func host(id string) string { return "s/" + strings.ToLower(id[:min(16, len(id))]) + ".sock" }

func (m *Mongo) name(h string) string {
	for _, id := range append(m.Members(), m.Node) {
		if host(id) == h {
			return id
		}
	}
	return "?" + h
}

// link zakłada gniazda prowadzące do pozostałych serwerów.
func (m *Mongo) link() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.links == nil {
		m.links = map[string]net.Listener{}
	}
	self := filepath.Join(m.Dir, host(m.Node))
	if t, _ := os.Readlink(self); t != sockName {
		os.Remove(self)
		if err := os.Symlink(sockName, self); err != nil {
			return err
		}
	}
	for _, id := range m.Members() {
		if id == m.Node || m.links[id] != nil {
			continue
		}
		f := filepath.Join(m.Dir, host(id))
		os.Remove(f)
		l, err := net.Listen("unix", f)
		if err != nil {
			return err
		}
		m.links[id] = l
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					b, err := m.Dial(id)
					if err != nil {
						return
					}
					defer b.Close()
					go func() { io.Copy(b, c); b.Close(); c.Close() }()
					io.Copy(c, b)
				}()
			}
		}()
	}
	return nil
}

func (m *Mongo) unlink() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range m.links {
		l.Close()
	}
	m.links = nil
	if m.c != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		m.c.Disconnect(ctx)
		cancel()
		m.c = nil
	}
}

type dialer string

func (d dialer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", string(d))
}

// admin: konto wewnętrzne MongoDB. Działa też na kopii, która nie ma jeszcze danych.
func (m *Mongo) admin() (*driver.Database, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.c == nil {
		c, err := driver.Connect(options.Client().SetHosts([]string{"junkdb"}).SetDirect(true).SetDialer(dialer(m.Sock())).
			SetAuth(options.Credential{Username: "__system", Password: m.Sec.Repl, AuthSource: "local", AuthMechanism: "SCRAM-SHA-256"}).
			SetServerSelectionTimeout(2 * time.Second).SetMaxPoolSize(5))
		if err != nil {
			return nil, err
		}
		m.c = c
	}
	return m.c.Database("admin"), nil
}

func (m *Mongo) cmd(ctx context.Context, d time.Duration, out any, q bson.D) error {
	a, err := m.admin()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	r := a.RunCommand(ctx, q)
	if out == nil {
		err = r.Err()
	} else {
		err = r.Decode(out)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", q[0].Key, err)
	}
	return nil
}

func (m *Mongo) spawn(ctx context.Context) error {
	if !exists(m.bin("mongod")) {
		return errors.New("na tym serwerze nie ma MongoDB; uruchom get.sh z poleceniem engine")
	}
	for _, d := range []string{m.data(), filepath.Dir(m.Sock())} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	key := filepath.Join(m.Dir, "key")
	if err := os.WriteFile(key, []byte(m.Sec.Repl), 0o600); err != nil {
		return err
	}
	if err := m.link(); err != nil {
		return err
	}
	os.Remove(m.pidFile())
	os.Remove(m.Sock())
	c := exec.Command(m.bin("mongod"), "--replSet", setName, "--dbpath", m.data(),
		"--unixSocketPrefix", filepath.Dir(m.Sock()), "--bind_ip", m.Sock(), "--filePermissions", "0600", "--keyFile", key,
		"--pidfilepath", m.pidFile(), "--logpath", m.log(), "--logappend", "--logRotate", "reopen", "--quiet",
		"--wiredTigerCacheSizeGB", "0.25", "--oplogSize", "2048",
		"--setParameter", "diagnosticDataCollectionEnabled=false",
		"--setParameter", "writePeriodicNoops=false", // po oddaniu roli nic nie może dopisać się samo
		"--setParameter", "shutdownTimeoutMillisForSignaledShutdown=100")
	c.Dir = m.Dir
	c.Env = append(os.Environ(), "LC_ALL=C")
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	m.froze, m.hung = false, time.Time{}
	dead := make(chan error, 1)
	go func() { dead <- c.Wait() }()
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); {
		select {
		case err := <-dead:
			return fmt.Errorf("mongod: %v: %s", err, m.why())
		case <-time.After(50 * time.Millisecond):
		}
		if m.Running() && m.cmd(ctx, 2*time.Second, nil, bson.D{{Key: "ping", Value: 1}}) == nil {
			return nil
		}
	}
	c.Process.Kill()
	return errors.New("mongod nie wstał w 90 s")
}

func (m *Mongo) bin(p string) string { return filepath.Join(m.Root, "bin", p) }

// why: ostatnie błędy z dziennika.
func (m *Mongo) why() string {
	b, _ := os.ReadFile(m.log())
	b = b[max(0, len(b)-200000):]
	var l []string
	for _, x := range strings.Split(string(b), "\n") {
		if strings.Contains(x, `"s":"E"`) || strings.Contains(x, `"s":"F"`) {
			l = append(l, x[:min(400, len(x))])
		}
	}
	return strings.Join(l[max(0, len(l)-3):], "\n")
}

func (m *Mongo) Init(ctx context.Context) (err error) {
	if err = m.spawn(ctx); err != nil {
		return
	}
	defer func() {
		if err != nil {
			m.Stop("immediate")
		}
	}()
	if err = m.cmd(ctx, 20*time.Second, nil, bson.D{{Key: "replSetInitiate", Value: config{
		ID: setName, Version: 1, Members: []peer{{ID: 0, Host: host(m.Node), Votes: 1, Priority: 1}}, Settings: settings}}}); err != nil {
		return
	}
	if err = m.lead(ctx, 20*time.Second); err != nil {
		return
	}
	if err = m.cmd(ctx, 20*time.Second, nil, bson.D{{Key: "setDefaultRWConcern", Value: 1}, {Key: "defaultWriteConcern", Value: bson.D{{Key: "w", Value: "majority"}}}, {Key: "writeConcern", Value: bson.D{{Key: "w", Value: "majority"}}}}); err != nil {
		return
	}
	a, err := m.admin()
	if err != nil {
		return
	}
	if err = a.Client().Database(m.Base).RunCommand(ctx, bson.D{{Key: "createUser", Value: m.Base}, {Key: "pwd", Value: m.Sec.App}, {Key: "roles", Value: bson.A{"dbOwner"}}}).Err(); err != nil {
		return
	}
	return os.WriteFile(m.mark(), nil, 0o600)
}

func (m *Mongo) Start(ctx context.Context, _ string) error {
	if err := m.spawn(ctx); err != nil {
		return err
	}
	if m.IsStandby() {
		return m.Follow(ctx, false)
	}
	m.lead(ctx, 5*time.Second) // bez kopii z głosem się nie uda; wtedy decyduje junk-db
	return nil
}

func (m *Mongo) Stop(mode string) error {
	defer m.unlink()
	p := m.pid()
	if p == 0 {
		return nil
	}
	gone := func(d time.Duration) bool {
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if m.pid() == 0 {
				return true
			}
		}
		return false
	}
	if mode != "immediate" {
		syscall.Kill(p, syscall.SIGTERM)
		if gone(40 * time.Second) {
			return nil
		}
		if !m.IsStandby() {
			return errors.New("mongod nie chce się zatrzymać")
		}
	}
	syscall.Kill(p, syscall.SIGKILL)
	if !gone(10 * time.Second) {
		return errors.New("mongod nie chce się zatrzymać")
	}
	return nil
}

func (m *Mongo) Ping(ctx context.Context) error {
	return m.cmd(ctx, 2*time.Second, nil, bson.D{{Key: "ping", Value: 1}})
}

func (m *Mongo) Kill() error {
	defer m.unlink()
	return engine.Kill(func() bool { return m.pid() != 0 }, m.pid())
}

// --- ustawienia zespołu ---

type peer struct {
	ID       int    `bson:"_id"`
	Host     string `bson:"host"`
	Votes    int    `bson:"votes"`
	Priority int    `bson:"priority"`
}

type config struct {
	ID       string `bson:"_id"`
	Version  int    `bson:"version"`
	Members  []peer `bson:"members"`
	Settings bson.D `bson:"settings"`
}

// Wybory i tak wygrywa zawsze ten sam serwer, więc czas na nie może być długi:
// dzięki temu chwilowa utrata kopii nie odbiera roli głównemu.
var settings = bson.D{{Key: "electionTimeoutMillis", Value: 30000}, {Key: "heartbeatIntervalMillis", Value: 1000}, {Key: "heartbeatTimeoutSecs", Value: 3}}

func (m *Mongo) config(ctx context.Context) (config, error) {
	var r struct {
		Config config `bson:"config"`
	}
	err := m.cmd(ctx, 5*time.Second, &r, bson.D{{Key: "replSetGetConfig", Value: 1}})
	return r.Config, err
}

// plan układa ustawienia: ten serwer główny, sync z głosem, reszta bez.
func (m *Mongo) plan(old config, sync string) (c config, same, force bool) {
	c = config{ID: setName, Version: old.Version + 1, Settings: settings}
	was, used := map[string]peer{}, map[int]bool{}
	for _, p := range old.Members {
		was[p.Host] = p
		used[p.ID] = true
	}
	ids := slices.Clone(m.Members())
	if !slices.Contains(ids, m.Node) {
		ids = append(ids, m.Node)
	}
	slices.Sort(ids)
	same = len(ids) == len(old.Members)
	for _, id := range ids {
		p := peer{Host: host(id)}
		o, ok := was[p.Host]
		if p.ID = o.ID; !ok {
			for p.ID = 0; used[p.ID]; p.ID++ {
			}
			used[p.ID] = true
		}
		if id == m.Node {
			p.Votes, p.Priority = 1, 1
		} else if id == sync {
			p.Votes = 1
		}
		same = same && ok && o == p
		c.Members = append(c.Members, p)
	}
	for _, o := range old.Members {
		// Odebranie głosu wymaga wymuszenia, bo ten, kto go miał, może nie żyć. Jest
		// bezpieczne, bo wcześniej sieć junk-db uzgodniła, kto jest głównym.
		if o.Votes > 0 && !slices.ContainsFunc(c.Members, func(p peer) bool { return p.Host == o.Host && p.Votes > 0 }) {
			force = true
		}
	}
	return
}

func (m *Mongo) reconfig(ctx context.Context, sync string, force bool) error {
	old, err := m.config(ctx)
	if err != nil {
		return err
	}
	c, same, must := m.plan(old, sync)
	if same {
		return nil
	}
	return m.cmd(ctx, 8*time.Second, nil, bson.D{{Key: "replSetReconfig", Value: c}, {Key: "force", Value: force || must}})
}

// lead: zostań głównym w MongoDB, od razu, bez czekania na termin wyborów.
func (m *Mongo) lead(ctx context.Context, d time.Duration) error {
	var err error
	for end := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		s, e := m.repl(ctx)
		if e == nil && s.State == 1 {
			var h struct {
				Write bool `bson:"isWritablePrimary"`
			}
			if m.cmd(ctx, 2*time.Second, &h, bson.D{{Key: "hello", Value: 1}}) == nil && h.Write {
				return nil
			}
		} else {
			if e == nil && s.State == 2 {
				m.cmd(ctx, 2*time.Second, nil, bson.D{{Key: "replSetFreeze", Value: 0}})
				e = m.cmd(ctx, 4*time.Second, nil, bson.D{{Key: "replSetStepUp", Value: 1}})
			}
			if err = e; err == nil {
				continue
			}
		}
		if time.Now().After(end) {
			return errors.Join(errors.New("MongoDB nie przyjęła jeszcze roli głównego"), err)
		}
	}
}

func (m *Mongo) Lead(ctx context.Context) error { return m.lead(ctx, 0) }

// Tend dopisuje nowe serwery i usuwa odjęte, nie zmieniając głosów.
func (m *Mongo) Tend(ctx context.Context, sync string) error {
	if err := m.link(); err != nil {
		return err
	}
	m.rotate(ctx)
	return m.reconfig(ctx, sync, false)
}

func (m *Mongo) SetSync(ctx context.Context, sync string) error {
	if err := m.reconfig(ctx, sync, false); err != nil {
		return err
	}
	if sync == "" {
		return m.lead(ctx, 5*time.Second)
	}
	return nil
}

func (m *Mongo) Promote(ctx context.Context) error {
	s, err := m.repl(ctx)
	if err != nil {
		return err
	}
	if s.State != 2 && s.State != 1 {
		return errors.New("kopia nie jest jeszcze gotowa do przejęcia bazy")
	}
	// Znacznik przed otwarciem zapisu: po awarii w tym miejscu dane nie udają już kopii.
	if err := os.WriteFile(m.mark(), nil, 0o600); err != nil {
		return err
	}
	if err := m.reconfig(ctx, "", true); err != nil {
		return err
	}
	return m.lead(ctx, 25*time.Second)
}

// Demote: czyste oddanie roli, gdy kopia ma już wszystko.
func (m *Mongo) Demote() error { return os.Remove(m.mark()) }

// Rewind: MongoDB sama cofnie niepotwierdzone zapisy po starcie jako kopia.
func (m *Mongo) Rewind(context.Context) error { return m.Demote() }

// Clone czyści dane; całość pobiera MongoDB po starcie.
func (m *Mongo) Clone(context.Context) error {
	if err := m.Stop("immediate"); err != nil {
		return err
	}
	if err := os.RemoveAll(m.data()); err != nil {
		return err
	}
	return os.MkdirAll(m.data(), 0o700)
}

// Follow pilnuje, żeby kopia nie próbowała sama zostać głównym.
func (m *Mongo) Follow(ctx context.Context, _ bool) error {
	if err := m.link(); err != nil {
		return err
	}
	m.rotate(ctx)
	s, err := m.repl(ctx)
	if err != nil { // świeża kopia jeszcze nie zna zespołu
		return nil
	}
	if s.State == 1 {
		return m.cmd(ctx, 5*time.Second, nil, bson.D{{Key: "replSetStepDown", Value: 86400}, {Key: "force", Value: true}})
	}
	if s.State == 2 && !m.froze {
		err = m.cmd(ctx, 5*time.Second, nil, bson.D{{Key: "replSetFreeze", Value: 86400 * 365}})
		m.froze = err == nil
	}
	return err
}

// --- stan ---

type stamp struct {
	TS bson.Timestamp `bson:"ts"`
}

// lsn: sekunda i numer zmiany w niej. Milion na sekundę to zapas nie do przebicia.
func (s stamp) lsn() int64 { return int64(s.TS.T)<<20 | int64(min(s.TS.I, 1<<20-1)) }

type repl struct {
	State   int `bson:"myState"`
	Members []struct {
		Name    string  `bson:"name"`
		State   int     `bson:"state"`
		Health  float64 `bson:"health"`
		Self    bool    `bson:"self"`
		Applied stamp   `bson:"optime"`
		Durable stamp   `bson:"optimeDurable"`
	} `bson:"members"`
	Optimes struct {
		Applied stamp `bson:"appliedOpTime"`
	} `bson:"optimes"`
}

func (m *Mongo) repl(ctx context.Context) (r repl, err error) {
	err = m.cmd(ctx, 3*time.Second, &r, bson.D{{Key: "replSetGetStatus", Value: 1}})
	return
}

const hangs = 25 * time.Second

func (m *Mongo) Status(ctx context.Context) (s engine.Status, err error) {
	s.Standby = m.IsStandby()
	r, err := m.repl(ctx)
	if s.Standby {
		var ce driver.CommandError
		if errors.As(err, &ce) && ce.Code == 94 { // NotYetInitialized: główny jeszcze jej nie dopisał
			return s, nil
		}
		// Cofanie zmian (stan 9) potrafi się w MongoDB zawiesić na zawsze razem
		// z całym serwerem. Ponowny start zaczyna je od nowa i to pomaga.
		if err != nil || r.State == 9 {
			if m.hung.IsZero() {
				m.hung = time.Now()
			}
			if time.Since(m.hung) > hangs {
				if e := m.Stop("immediate"); e != nil {
					return s, e
				}
				return s, errors.New("kopia zawiesiła się przy wyrównywaniu danych, uruchamiam ją ponownie")
			}
			return s, nil
		}
		m.hung = time.Time{}
	}
	if err != nil {
		return s, err
	}
	s.LSN = r.Optimes.Applied.lsn()
	s.Writable = r.State == 1
	s.Loading = r.State == 5
	if s.Standby {
		for _, x := range r.Members {
			s.Receiving = s.Receiving || r.State == 2 && !x.Self && x.State == 1 && x.Health == 1
		}
		return s, nil
	}
	c, err := m.config(ctx)
	if err != nil {
		return s, err
	}
	for _, p := range c.Members {
		if p.Host == host(m.Node) {
			continue
		}
		x := engine.Replica{Name: m.name(p.Host), Sync: p.Votes > 0}
		if x.Sync {
			s.Sync = x.Name
		}
		for _, y := range r.Members {
			if y.Name == p.Host {
				x.Streaming = y.State == 2 && y.Health == 1
				x.Lag = max(0, s.LSN-y.Durable.lsn())
			}
		}
		s.Replicas = append(s.Replicas, x)
	}
	return s, nil
}

// rotate: dziennik MongoDB rośnie bez końca; zostaje bieżący i jeden stary.
func (m *Mongo) rotate(ctx context.Context) {
	if f, err := os.Stat(m.log()); err == nil && f.Size() > 50<<20 {
		if os.Rename(m.log(), m.log()+".1") == nil {
			m.cmd(ctx, 5*time.Second, nil, bson.D{{Key: "logRotate", Value: 1}})
		}
	}
}

// --- kopie zapasowe ---

func (m *Mongo) tool(ctx context.Context, name string, arg ...string) (*exec.Cmd, func(), error) {
	if !exists(m.bin(name)) {
		return nil, nil, fmt.Errorf("na tym serwerze nie ma programu %s", name)
	}
	f, err := os.CreateTemp(m.Dir, "c") // hasło w pliku, nie na liście procesów
	if err != nil {
		return nil, nil, err
	}
	fmt.Fprintf(f, "uri: \"mongodb://__system:%s@%s/?authSource=local&authMechanism=SCRAM-SHA-256&directConnection=true\"\n", m.Sec.Repl, url.QueryEscape(m.Sock()))
	f.Close()
	c := exec.CommandContext(ctx, m.bin(name), append([]string{"--config", f.Name()}, arg...)...)
	return c, func() { os.Remove(f.Name()) }, nil
}

func (m *Mongo) run(c *exec.Cmd) error {
	f, err := os.CreateTemp("", "junk-db")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	c.Stderr = f
	if err := c.Run(); err != nil {
		b, _ := os.ReadFile(f.Name())
		return fmt.Errorf("%s: %w: %s", filepath.Base(c.Path), err, strings.TrimSpace(string(b[max(0, len(b)-800):])))
	}
	return nil
}

// Backup: cała baza wraz ze zmianami z czasu robienia kopii, czyli stan na jej koniec.
func (m *Mongo) Backup(ctx context.Context, w io.Writer) error {
	c, done, err := m.tool(ctx, "mongodump", "--archive", "--oplog")
	if err != nil {
		return err
	}
	defer done()
	c.Stdout = w
	return m.run(c)
}

// Restore wczytuje kopię, razem z kontami, do nowej bazy z tym samym hasłem aplikacji.
func (m *Mongo) Restore(ctx context.Context, r io.Reader) error {
	if err := m.Init(ctx); err != nil {
		return err
	}
	c, done, err := m.tool(ctx, "mongorestore", "--archive", "--oplogReplay")
	if err == nil {
		defer done()
		c.Stdin = r
		err = m.run(c)
	}
	if err != nil {
		m.Stop("immediate")
	}
	return err
}
