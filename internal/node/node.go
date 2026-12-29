// Package node spina całość: głosowanie, dzierżawę głównego, przełączanie
// i lokalne porty dla aplikacji.
package node

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/raft"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"

	"junkdb/internal/engine"
	"junkdb/internal/mesh"
	"junkdb/internal/state"
	"junkdb/internal/update"
)

// Główny obsługuje zapisy tylko z ważną dzierżawą, liczoną od chwili wysłania
// prośby. Lider liczy ją od późniejszej chwili odpowiedzi i dodaje zapas, więc
// nowy główny nie powstanie, dopóki stary mógłby jeszcze działać.
const (
	leaseTTL = 6 * time.Second
	margin   = 2 * time.Second
	tick     = time.Second
)

// Version ustawia program główny.
var Version = "dev"

type Config struct {
	Name    string `json:"name"`
	Seed    []byte `json:"seed"`
	Listen  string `json:"listen"` // HTTP dla tunelu i /-/ping
	Addr    string `json:"addr,omitempty"`
	Role    string `json:"role"`
	DataKey []byte `json:"data_key,omitempty"` // świadek go nie ma
	Dir     string `json:"dir"`
	PgBin   string `json:"pg_bin,omitempty"`
	PgLib   string `json:"pg_lib,omitempty"`
	Maria   string `json:"maria,omitempty"` // katalog z usr/ MariaDB
	Mongo   string `json:"mongo,omitempty"` // katalog z bin/ MongoDB
	// Shift przesuwa lokalne porty baz, gdy na tym serwerze są zajęte.
	Shift int         `json:"port_shift,omitempty"`
	Peers []mesh.Peer `json:"peers"` // ostatnio znane, na czas startu
	file  string
}

func Load(file string) (*Config, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	c := &Config{file: file}
	return c, json.Unmarshal(b, c)
}

func (c *Config) Save(file string) error {
	c.file = file
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.WriteFile(file+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

type DBStat struct {
	Running bool   `json:"running"`
	Primary bool   `json:"primary"`
	LSN     int64  `json:"lsn"`
	Recv    bool   `json:"recv,omitempty"` // kopia dostaje zmiany na bieżąco
	Semi    bool   `json:"semi,omitempty"` // MariaDB: kopia potwierdza zapisy
	Error   string `json:"error,omitempty"`
	Public  string `json:"public,omitempty"` // dlaczego publiczny port nie działa
	Backup  string `json:"backup,omitempty"` // dlaczego ostatnia kopia zapasowa się nie udała
}

type beat struct {
	Ver   string            `json:"ver,omitempty"`
	Can   bool              `json:"can,omitempty"`   // da się aktualizować z panelu
	Mongo bool              `json:"mongo,omitempty"` // MongoDB jest nieobowiązkowa
	DBs   map[string]DBStat `json:"dbs"`
}

type NodeStat struct {
	Ver   string            `json:"ver,omitempty"`
	Can   bool              `json:"can,omitempty"`
	Mongo bool              `json:"mongo,omitempty"`
	Seen  time.Time         `json:"seen"`
	DBs   map[string]DBStat `json:"dbs"`
}

type reply struct {
	Error string              `json:"error,omitempty"`
	State *state.State        `json:"state,omitempty"`
	Seen  map[string]NodeStat `json:"seen,omitempty"`
	Key   []byte              `json:"key,omitempty"`
	Text  string              `json:"text,omitempty"`
	Now   time.Time           `json:"now,omitzero"` // zegar lidera, do liczenia wieku Seen
}

type Node struct {
	cfg  *Config
	mesh *mesh.Mesh
	fsm  *state.FSM
	raft *raft.Raft
	in   chan net.Conn // połączenia Raft

	mu     sync.Mutex
	view   state.State         // stan z ostatniej odpowiedzi lidera
	others map[string]NodeStat // i to, co wtedy wiedział o serwerach
	lease  time.Time
	runs   map[string]*run
	bad    map[string]string   // bazy, których nie da się tu uruchomić, i powód
	seen   map[string]NodeStat // tylko lider
	grant  map[string]time.Time
	leadAt time.Time // zero = nie jestem gotowym liderem
	latest string    // najnowsze wydanie na GitHubie
	can    bool
	pubErr map[string]string // baza → dlaczego publiczny port nie działa
}

func New(cfg *Config) (*Node, error) {
	m, err := mesh.New(cfg.Seed)
	if err != nil {
		return nil, err
	}
	n := &Node{cfg: cfg, mesh: m, fsm: state.NewFSM(), in: make(chan net.Conn), runs: map[string]*run{}, bad: map[string]string{}, pubErr: map[string]string{},
		seen: map[string]NodeStat{}, grant: map[string]time.Time{}}
	m.Peers, m.Handle = n.peers, n.handle
	return n, nil
}

func (n *Node) ID() string { return n.mesh.ID }

func (n *Node) self() mesh.Peer {
	return mesh.Peer{ID: n.mesh.ID, Name: n.cfg.Name, Addr: n.cfg.Addr, Role: n.cfg.Role}
}

// peers: uzgodniony stan, a przed pierwszą synchronizacją lista z dysku.
func (n *Node) peers() []mesh.Peer {
	var l []mesh.Peer
	for _, p := range n.fsm.Get().Nodes {
		l = append(l, p)
	}
	if len(l) == 0 {
		n.mu.Lock()
		l = n.cfg.Peers
		n.mu.Unlock()
	}
	return l
}

func (n *Node) role(id string) string {
	for _, p := range n.peers() {
		if p.ID == id {
			return p.Role
		}
	}
	return ""
}

// Raft przez naszą sieć: adresem jest ID serwera.
type layer struct{ n *Node }

type addr string

func (a addr) Network() string { return "junk-db" }
func (a addr) String() string  { return string(a) }

func (l layer) Accept() (net.Conn, error) {
	c, ok := <-l.n.in
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l layer) Close() error   { return nil }
func (l layer) Addr() net.Addr { return addr(l.n.mesh.ID) }
func (l layer) Dial(a raft.ServerAddress, _ time.Duration) (net.Conn, error) {
	return l.n.mesh.Dial(string(a), mesh.Header{Kind: "raft"})
}

func (n *Node) startRaft(bootstrap bool) error {
	c, st, sn, err := n.stores()
	if err != nil {
		return err
	}
	tr := raft.NewNetworkTransport(layer{n}, 3, 8*time.Second, io.Discard)
	if bootstrap {
		if err := raft.BootstrapCluster(c, st, st, sn, tr, n.only()); err != nil && !errors.Is(err, raft.ErrCantBootstrap) {
			return err
		}
	}
	n.raft, err = raft.NewRaft(c, n.fsm, st, st, sn, tr)
	return err
}

// only: sieć złożona z samego tego serwera.
func (n *Node) only() raft.Configuration {
	return raft.Configuration{Servers: []raft.Server{{ID: raft.ServerID(n.mesh.ID), Address: raft.ServerAddress(n.mesh.ID)}}}
}

func (n *Node) stores() (*raft.Config, *raftboltdb.BoltStore, *raft.FileSnapshotStore, error) {
	dir := filepath.Join(n.cfg.Dir, "raft")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, nil, err
	}
	c := raft.DefaultConfig()
	c.LocalID = raft.ServerID(n.mesh.ID)
	c.HeartbeatTimeout, c.ElectionTimeout, c.LeaderLeaseTimeout = 2*time.Second, 2*time.Second, 1500*time.Millisecond
	c.CommitTimeout = 100 * time.Millisecond
	c.SnapshotThreshold, c.TrailingLogs = 1024, 1024
	c.LogLevel = "ERROR"
	st, err := raftboltdb.NewBoltStore(filepath.Join(dir, "log.db"))
	if err != nil {
		return nil, nil, nil, err
	}
	sn, err := raft.NewFileSnapshotStore(dir, 2, io.Discard)
	return c, st, sn, err
}

// Run działa do końca ctx. bootstrap zakłada nową sieć.
func (n *Node) Run(ctx context.Context, bootstrap bool) error {
	l, err := net.Listen("tcp", n.cfg.Listen)
	if err != nil {
		return err
	}
	n.can = update.Can(n.cfg.Dir, Version)
	mux := http.NewServeMux()
	mux.Handle(mesh.Path, n.mesh)
	n.panel(mux)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := n.startRaft(bootstrap); err != nil {
		l.Close()
		return err
	}
	go srv.Serve(l)
	defer srv.Close()
	ctl, err := n.control()
	if err != nil {
		return err
	}
	defer ctl.Close()
	go n.mesh.Run(ctx)
	go n.lead(ctx)
	go n.nightly(ctx)
	go n.tidy(ctx)
	go n.upgrader(ctx)
	go n.gates(ctx)
	log.Printf("junk-db: serwer %s (%.8s) działa", n.cfg.Name, n.mesh.ID)
	for ctx.Err() == nil {
		n.beat()
		select {
		case <-ctx.Done():
		case <-time.After(tick):
		}
	}
	// Czyste wyjście: zatrzymaj silniki, żeby start był szybki.
	n.mu.Lock()
	n.lease = time.Time{}
	rs := make([]*run, 0, len(n.runs))
	for _, r := range n.runs {
		rs = append(rs, r)
	}
	n.mu.Unlock()
	var wg sync.WaitGroup
	for _, r := range rs {
		wg.Go(r.shutdown)
	}
	wg.Wait()
	return n.raft.Shutdown().Error()
}

// call wysyła prośbę do lidera (albo wykonuje ją, gdy sami nim jesteśmy).
func (n *Node) call(kind string, in any) (reply, error) {
	_, id := n.raft.LeaderWithID()
	if id == "" {
		return reply{}, errors.New("sieć nie ma teraz większości serwerów")
	}
	c, err := n.mesh.Dial(string(id), mesh.Header{Kind: kind})
	if err != nil {
		return reply{}, err
	}
	defer c.Close()
	return exchange(c, in, 5*time.Second)
}

func exchange(c net.Conn, in any, d time.Duration) (r reply, err error) {
	b, err := json.Marshal(in)
	if err != nil {
		return r, err
	}
	c.SetDeadline(time.Now().Add(d))
	// Osobno, bo druga strona może odpowiedzieć, zanim odbierze ostatni bajt,
	// a połączenie z samym sobą nie ma bufora.
	go c.Write(append(b, '\n'))
	err = json.NewDecoder(io.LimitReader(c, 16<<20)).Decode(&r)
	if err == nil && r.Error != "" {
		err = errors.New(r.Error)
	}
	return
}

func (n *Node) apply(c state.Cmd) error { _, err := n.call("apply", c); return err }

func (n *Node) commit(c state.Cmd) error {
	b, _ := json.Marshal(c)
	f := n.raft.Apply(b, 4*time.Second)
	if err := f.Error(); err != nil {
		return err
	}
	if err, ok := f.Response().(error); ok {
		return err
	}
	return nil
}

func (n *Node) handle(from string, h mesh.Header, c net.Conn) {
	switch h.Kind {
	case "raft":
		select {
		case n.in <- c:
		case <-time.After(5 * time.Second):
			c.Close()
		}
	case "save": // prośba o kopię zapasową do głównego
		defer c.Close()
		n.mu.Lock()
		r := n.runs[h.Arg]
		n.mu.Unlock()
		var a reply
		err := errors.New("nie znam tej bazy")
		if r != nil && n.role(from) == "data" {
			a.Text, err = r.backupNow(context.Background())
		}
		if err != nil {
			a.Error = err.Error()
		}
		json.NewEncoder(c).Encode(a)
	case "clone":
		n.serveClone(from, h.Arg, c)
	case "mongo":
		n.serveMongo(from, h.Arg, c)
	case "db":
		n.serveDB(from, h.Arg, c)
	case "beat", "beat-view", "apply", "join", "leave":
		defer c.Close()
		c.SetDeadline(time.Now().Add(12 * time.Second))
		r, err := n.leader(from, h.Kind, json.NewDecoder(io.LimitReader(c, 1<<20)))
		if err != nil {
			r = reply{Error: err.Error()}
		}
		json.NewEncoder(c).Encode(r)
	default:
		c.Close()
	}
}

// steady: czy działa większość obecnych serwerów. Bez niej dołączanie utknęłoby
// w połowie, np. gdy poprzedni nowy serwer jeszcze nie wstał.
func (n *Node) steady(id string) error {
	nodes := n.fsm.Get().Nodes
	n.mu.Lock()
	defer n.mu.Unlock()
	up, off := 0, []string{}
	for k, p := range nodes {
		if x, ok := n.seen[k]; ok && time.Since(x.Seen) < 3*time.Second {
			up++
		} else if k != id {
			off = append(off, p.Name)
		}
	}
	if up <= len(nodes)/2 {
		slices.Sort(off)
		return fmt.Errorf("najpierw musi działać: %s; spróbuj za chwilę, to zaproszenie jest nadal ważne", strings.Join(off, ", "))
	}
	return nil
}

type joinReq struct {
	Secret string    `json:"secret"`
	Node   mesh.Peer `json:"node"`
}

func (n *Node) leader(from, kind string, d *json.Decoder) (r reply, err error) {
	switch kind {
	case "join":
		var q joinReq
		if err = d.Decode(&q); err != nil {
			return
		}
		if from != n.mesh.ID && n.role(from) == "" {
			q.Node.ID = from // obcy może dołączyć tylko jako on sam
		}
		if n.raft.State() != raft.Leader {
			if n.role(from) != "" { // już przekazane, nie krąż
				return r, errors.New("trwa wybór lidera, spróbuj ponownie")
			}
			r, err = n.call("join", q)
		} else {
			if err = n.steady(q.Node.ID); err != nil {
				return
			}
			if err = n.commit(state.Cmd{Op: "join", Hash: state.Hash(q.Secret), Node: &q.Node, Now: time.Now()}); err != nil {
				return
			}
			if err = n.raft.AddVoter(raft.ServerID(q.Node.ID), raft.ServerAddress(q.Node.ID), 0, 10*time.Second).Error(); err != nil {
				return
			}
			s := n.fsm.Get()
			r.State = &state.State{Nodes: s.Nodes}
		}
		if err == nil && q.Node.Role == "data" {
			r.Key = n.cfg.DataKey // świadek pośredniczący sam go nie ma
		}
		return
	case "leave":
		var id string
		if err = d.Decode(&id); err == nil {
			err = n.removeNode(id)
		}
		return
	case "apply":
		var c state.Cmd
		if err = d.Decode(&c); err == nil {
			err = n.commit(c)
		}
		return
	}
	if kind == "beat-view" {
		if err = d.Decode(&struct{}{}); err != nil {
			return
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		r.Seen, r.Now = maps.Clone(n.seen), time.Now()
		return
	}
	var b beat
	if err = d.Decode(&b); err != nil {
		return
	}
	n.mu.Lock()
	ready := !n.leadAt.IsZero()
	n.mu.Unlock()
	if !ready {
		return r, errors.New("lider jeszcze się przygotowuje")
	}
	if err = n.raft.VerifyLeader().Error(); err != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	// Zapis dzierżawy i odczyt stanu pod jedną blokadą: przełączenie robi to samo.
	now := time.Now()
	n.grant[from], n.seen[from] = now, NodeStat{b.Ver, b.Can, b.Mongo, now, b.DBs}
	s := n.fsm.Get()
	s.Tokens, s.Users, s.Access = nil, nil, nil
	r.State, r.Seen = &s, maps.Clone(n.seen)
	return
}

// beat prosi lidera o dzierżawę i bierze od niego aktualny stan.
func (n *Node) beat() {
	b := beat{Ver: Version, Can: n.can, Mongo: n.hasMongo(), DBs: map[string]DBStat{}}
	n.mu.Lock()
	for k, r := range n.runs {
		s := r.stat()
		s.Public = n.pubErr[k]
		b.DBs[k] = s
	}
	for k, e := range n.bad {
		b.DBs[k] = DBStat{Error: e}
	}
	n.mu.Unlock()
	sent := time.Now()
	r, err := n.call("beat", b)
	if err == nil && r.State != nil {
		n.mu.Lock()
		n.view, n.lease, n.others = *r.State, sent.Add(leaseTTL), r.Seen
		n.mu.Unlock()
		n.remember(r.State.Nodes)
		if me := n.self(); r.State.Nodes[me.ID].ID != "" && r.State.Nodes[me.ID] != me { // zmieniony adres albo nazwa
			n.apply(state.Cmd{Op: "node", Node: &me})
		}
	}
	n.sync()
}

func (n *Node) hasMongo() bool {
	_, err := os.Stat(filepath.Join(n.mongoRoot(), "bin", "mongod"))
	return err == nil
}

func (n *Node) remember(nodes map[string]mesh.Peer) {
	var l []mesh.Peer
	for _, p := range nodes {
		l = append(l, p)
	}
	slices.SortFunc(l, func(a, b mesh.Peer) int { return cmpStr(a.ID, b.ID) })
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cfg.file != "" && !slices.Equal(l, n.cfg.Peers) {
		n.cfg.Peers = l
		if err := n.cfg.Save(n.cfg.file); err != nil {
			log.Printf("zapis ustawień: %v", err)
		}
	}
}

func cmpStr(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func (n *Node) leased() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return time.Now().Before(n.lease)
}

func (n *Node) db(name string) (state.DB, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	d, ok := n.view.DBs[name]
	return d, ok
}

// lead: pętla lidera. Przenosi bazę, gdy dzierżawa głównego na pewno wygasła.
func (n *Node) lead(ctx context.Context) {
	for ctx.Err() == nil {
		time.Sleep(tick / 2)
		if n.raft.State() != raft.Leader {
			n.mu.Lock()
			n.leadAt = time.Time{}
			n.mu.Unlock()
			continue
		}
		n.mu.Lock()
		fresh := n.leadAt.IsZero()
		n.mu.Unlock()
		if fresh {
			if n.raft.Barrier(5*time.Second).Error() != nil {
				continue
			}
			me := n.self()
			if n.fsm.Get().Nodes[me.ID] != me {
				if n.commit(state.Cmd{Op: "node", Node: &me}) != nil {
					continue
				}
			}
			n.mu.Lock()
			n.leadAt, n.grant, n.seen = time.Now(), map[string]time.Time{}, map[string]NodeStat{}
			n.mu.Unlock()
		}
		for _, d := range n.fsm.Get().DBs {
			if to := n.successor(d); to != "" {
				log.Printf("%s: główny %.8s nie odpowiada, przejmuje %.8s", d.Name, d.Primary, to)
				d.Primary, d.Sync, d.Cand, d.Move = to, "", "", ""
				if err := n.commit(state.Cmd{Op: "db", DB: &d}); err != nil {
					log.Printf("%s: przełączenie nieudane: %v", d.Name, err)
				}
			}
		}
		n.upgradeStep(n.fsm.Get())
	}
}

func (n *Node) successor(d state.DB) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	last := n.leadAt
	if last.IsZero() {
		return ""
	}
	if g := n.grant[d.Primary]; g.After(last) {
		last = g
	}
	if !d.Ready || time.Since(last) < leaseTTL+margin {
		return ""
	}
	alive := func(id string) bool {
		s, ok := n.seen[id]
		return ok && time.Since(s.Seen) < 3*time.Second && s.DBs[d.Name].Running && !s.DBs[d.Name].Primary
	}
	if d.Sync != "" && alive(d.Sync) {
		return d.Sync
	}
	if d.Safe { // żadna inna kopia nie gwarantuje kompletu danych
		return ""
	}
	best, lsn := "", int64(-1)
	for _, m := range d.Members {
		if m != d.Primary && d.Confirms(m) && alive(m) && n.seen[m].DBs[d.Name].LSN > lsn {
			best, lsn = m, n.seen[m].DBs[d.Name].LSN
		}
	}
	return best
}

// --- hasła: szyfrowane, bo świadek trzyma kopię wspólnego stanu ---

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func sealed(key []byte, name string, b []byte) ([]byte, error) {
	a, err := gcm(key)
	if err != nil {
		return nil, err
	}
	nonce := random(a.NonceSize())
	return a.Seal(nonce, nonce, b, []byte(name)), nil
}

func open(key []byte, name string, b []byte) ([]byte, error) {
	a, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(b) < a.NonceSize() {
		return nil, errors.New("uszkodzone dane")
	}
	return a.Open(nil, b[:a.NonceSize()], b[a.NonceSize():], []byte(name))
}

func seal(key []byte, name string, s engine.Secret) ([]byte, error) {
	b, _ := json.Marshal(s)
	return sealed(key, name, b)
}

func unseal(key []byte, name string, b []byte) (s engine.Secret, err error) {
	p, err := open(key, name, b)
	if err != nil {
		return s, fmt.Errorf("hasła bazy %s: %w", name, err)
	}
	return s, json.Unmarshal(p, &s)
}

func random(k int) []byte { b := make([]byte, k); rand.Read(b); return b }
func hexed(k int) string  { return hex.EncodeToString(random(k)) }

var goodName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)

func (n *Node) createDB(d state.DB, sec engine.Secret) error {
	if !goodName.MatchString(d.Name) || slices.Contains([]string{"postgres", "junkdb_repl", "mysql", "root", "sys", "information_schema", "performance_schema", "admin", "local", "config"}, d.Name) {
		return errors.New("nazwa bazy: małe litery, cyfry i _, do 31 znaków, bez nazw zajętych przez silnik")
	}
	if !slices.Contains([]string{"postgres", "mariadb", "mongodb"}, d.Engine) {
		return errors.New("silnik to postgres, mariadb albo mongodb")
	}
	if d.Engine == "mongodb" { // starsza wersja wzięłaby ją za PostgreSQL
		if err := n.all("0.5.0"); err != nil {
			return err
		}
	}
	if n.cfg.Role != "data" {
		return errors.New("świadek nie ma klucza haseł; utwórz bazę z serwera z danymi")
	}
	n.mu.Lock()
	s := n.view
	n.mu.Unlock()
	if _, ok := s.DBs[d.Name]; ok {
		return errors.New("taka baza już istnieje")
	}
	if d.Port == 0 { // pierwszy wolny za innymi bazami
		d.Port = map[string]int{"postgres": 15432, "mariadb": 13306, "mongodb": 17017}[d.Engine]
		for again := true; again; {
			again = false
			for _, x := range s.DBs {
				if d.Port+1 >= x.Port && d.Port <= x.ReadPort {
					d.Port, again = x.ReadPort+1, true
				}
			}
		}
	}
	d.ID = hexed(4)
	d.ReadPort = d.Port + 1
	if d.Port < 1024 || d.ReadPort > 65535 {
		return errors.New("port musi być między 1024 a 65534")
	}
	for _, x := range s.DBs {
		for _, p := range []int{d.Port, d.ReadPort} {
			if p == x.Port || p == x.ReadPort {
				return fmt.Errorf("port %d zajmuje baza %s", p, x.Name)
			}
		}
	}
	if len(d.Members) == 0 {
		return errors.New("wybierz co najmniej jeden serwer")
	}
	for _, m := range d.Members {
		if s.Nodes[m].Role != "data" {
			return fmt.Errorf("serwer %.8s nie trzyma danych", m)
		}
	}
	if err := n.fits(d.Engine, d.Members); err != nil {
		return err
	}
	var err error
	if d.Secret, err = seal(n.cfg.DataKey, d.Name, sec); err != nil {
		return err
	}
	d.Primary = d.Members[0]
	return n.apply(state.Cmd{Op: "db", DB: &d})
}

// fits: czy wybrane serwery mają ten silnik.
func (n *Node) fits(engine string, ids []string) error {
	if engine != "mongodb" {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, id := range ids {
		if _, ok := n.others[id]; !ok {
			return fmt.Errorf("serwer %s jeszcze się nie odezwał, spróbuj za chwilę", n.view.Nodes[id].Name)
		}
		if !n.others[id].Mongo {
			return fmt.Errorf("na serwerze %s nie ma MongoDB. Zainstaluj ją tam raz: curl -fsSL https://github.com/krzysztofchojka/junk-db/releases/latest/download/get.sh | sudo sh -s engine", n.view.Nodes[id].Name)
		}
	}
	return nil
}

// change zmienia ustawienia bazy na prośbę człowieka. Główny sam zapisuje w tym
// samym miejscu, więc przy zderzeniu czytamy stan od nowa i próbujemy jeszcze raz.
func (n *Node) change(name string, f func(*state.DB) error) (err error) {
	for range 8 {
		d, ok := n.db(name)
		if !ok {
			return errors.New("nie ma takiej bazy")
		}
		if err = f(&d); err != nil {
			return
		}
		if err = n.apply(state.Cmd{Op: "db", DB: &d}); err == nil || err.Error() != state.ErrRev.Error() {
			return
		}
		time.Sleep(tick * 6 / 10)
	}
	return
}

// setMembers zmienia, które serwery trzymają kopię i które z kopii są zapasowe.
// Główny musi zostać. ids albo spare równe nil zostawia obecne.
func (n *Node) setMembers(name string, ids, spare []string) error {
	if len(spare) > 0 { // starsza wersja zgubiłaby to ustawienie
		if err := n.all("0.5.6"); err != nil {
			return err
		}
	}
	nodes := n.peers()
	var l []string
	for _, id := range ids {
		if !slices.ContainsFunc(nodes, func(p mesh.Peer) bool { return p.ID == id && p.Role == "data" }) {
			return fmt.Errorf("serwer %.8s nie trzyma danych", id)
		}
		if !slices.Contains(l, id) {
			l = append(l, id)
		}
	}
	return n.change(name, func(d *state.DB) error {
		if d.Move != "" {
			return errors.New("trwa przełączanie, spróbuj za chwilę")
		}
		l := l
		if ids == nil {
			l = d.Members
		}
		if err := n.fits(d.Engine, slices.DeleteFunc(slices.Clone(l), func(id string) bool { return slices.Contains(d.Members, id) })); err != nil {
			return err
		}
		if !slices.Contains(l, d.Primary) {
			return errors.New("na tym serwerze baza jest główna; najpierw przełącz ją na inny")
		}
		if spare == nil {
			spare = d.Spare
		} else if i := slices.IndexFunc(spare, func(id string) bool { return !slices.Contains(l, id) }); ids == nil && i >= 0 {
			return fmt.Errorf("serwer %.8s nie trzyma kopii tej bazy", spare[i])
		}
		d.Spare = slices.DeleteFunc(slices.Clone(spare), func(id string) bool { return !slices.Contains(l, id) })
		if slices.Contains(d.Spare, d.Primary) {
			return errors.New("na tym serwerze baza jest główna; najpierw przełącz ją na inny")
		}
		if d.Members = l; !slices.Contains(l, d.Sync) {
			d.Sync = ""
		}
		if !slices.Contains(l, d.Cand) {
			d.Cand = ""
		}
		return nil
	})
}
