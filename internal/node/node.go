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
	"sync"
	"time"

	"github.com/hashicorp/raft"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"

	"junkdb/internal/mesh"
	"junkdb/internal/pg"
	"junkdb/internal/state"
)

// Główny obsługuje zapisy tylko z ważną dzierżawą, liczoną od chwili wysłania
// prośby. Lider liczy ją od późniejszej chwili odpowiedzi i dodaje zapas, więc
// nowy główny nie powstanie, dopóki stary mógłby jeszcze działać.
const (
	leaseTTL = 6 * time.Second
	margin   = 2 * time.Second
	tick     = time.Second
)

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
	Error   string `json:"error,omitempty"`
}

type beat struct {
	DBs map[string]DBStat `json:"dbs"`
}

type NodeStat struct {
	Seen time.Time         `json:"seen"`
	DBs  map[string]DBStat `json:"dbs"`
}

type reply struct {
	Error string              `json:"error,omitempty"`
	State *state.State        `json:"state,omitempty"`
	Seen  map[string]NodeStat `json:"seen,omitempty"`
	Key   []byte              `json:"key,omitempty"`
	Text  string              `json:"text,omitempty"`
}

type Node struct {
	cfg  *Config
	mesh *mesh.Mesh
	fsm  *state.FSM
	raft *raft.Raft
	in   chan net.Conn // połączenia Raft

	mu     sync.Mutex
	view   state.State // stan z ostatniej odpowiedzi lidera
	lease  time.Time
	runs   map[string]*run
	bad    map[string]string   // bazy, których nie da się tu uruchomić, i powód
	seen   map[string]NodeStat // tylko lider
	grant  map[string]time.Time
	leadAt time.Time // zero = nie jestem gotowym liderem
}

func New(cfg *Config) (*Node, error) {
	m, err := mesh.New(cfg.Seed)
	if err != nil {
		return nil, err
	}
	n := &Node{cfg: cfg, mesh: m, fsm: state.NewFSM(), in: make(chan net.Conn), runs: map[string]*run{}, bad: map[string]string{},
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
	dir := filepath.Join(n.cfg.Dir, "raft")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	c := raft.DefaultConfig()
	c.LocalID = raft.ServerID(n.mesh.ID)
	c.HeartbeatTimeout, c.ElectionTimeout, c.LeaderLeaseTimeout = 2*time.Second, 2*time.Second, 1500*time.Millisecond
	c.CommitTimeout = 100 * time.Millisecond
	c.SnapshotThreshold, c.TrailingLogs = 1024, 1024
	c.LogLevel = "ERROR"
	st, err := raftboltdb.NewBoltStore(filepath.Join(dir, "log.db"))
	if err != nil {
		return err
	}
	sn, err := raft.NewFileSnapshotStore(dir, 2, io.Discard)
	if err != nil {
		return err
	}
	tr := raft.NewNetworkTransport(layer{n}, 3, 8*time.Second, io.Discard)
	if bootstrap {
		if err := raft.BootstrapCluster(c, st, st, sn, tr, raft.Configuration{Servers: []raft.Server{{ID: c.LocalID, Address: raft.ServerAddress(n.mesh.ID)}}}); err != nil && !errors.Is(err, raft.ErrCantBootstrap) {
			return err
		}
	}
	n.raft, err = raft.NewRaft(c, n.fsm, st, st, sn, tr)
	return err
}

// Run działa do końca ctx. bootstrap zakłada nową sieć.
func (n *Node) Run(ctx context.Context, bootstrap bool) error {
	l, err := net.Listen("tcp", n.cfg.Listen)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle(mesh.Path, n.mesh)
	mux.HandleFunc("/-/ping", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
	defer srv.Close()
	if err := n.startRaft(bootstrap); err != nil {
		return err
	}
	ctl, err := n.control()
	if err != nil {
		return err
	}
	defer ctl.Close()
	go n.mesh.Run(ctx)
	go n.lead(ctx)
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
	c.SetDeadline(time.Now().Add(d))
	if err = json.NewEncoder(c).Encode(in); err == nil {
		err = json.NewDecoder(io.LimitReader(c, 16<<20)).Decode(&r)
	}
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
	case "db":
		n.serveDB(from, h.Arg, c)
	case "beat", "beat-view", "apply", "join":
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
		r.Seen = maps.Clone(n.seen)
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
	n.grant[from], n.seen[from] = now, NodeStat{now, b.DBs}
	s := n.fsm.Get()
	s.Tokens = nil
	r.State = &s
	return
}

// beat prosi lidera o dzierżawę i bierze od niego aktualny stan.
func (n *Node) beat() {
	b := beat{DBs: map[string]DBStat{}}
	n.mu.Lock()
	for k, r := range n.runs {
		b.DBs[k] = r.stat()
	}
	for k, e := range n.bad {
		b.DBs[k] = DBStat{Error: e}
	}
	n.mu.Unlock()
	sent := time.Now()
	r, err := n.call("beat", b)
	if err == nil && r.State != nil {
		n.mu.Lock()
		n.view, n.lease = *r.State, sent.Add(leaseTTL)
		n.mu.Unlock()
		n.remember(r.State.Nodes)
	}
	n.sync()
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
				d.Primary, d.Sync, d.Move = to, "", ""
				if err := n.commit(state.Cmd{Op: "db", DB: &d}); err != nil {
					log.Printf("%s: przełączenie nieudane: %v", d.Name, err)
				}
			}
		}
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
		if m != d.Primary && alive(m) && n.seen[m].DBs[d.Name].LSN > lsn {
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

func seal(key []byte, name string, s pg.Secret) ([]byte, error) {
	a, err := gcm(key)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(s)
	nonce := random(a.NonceSize())
	return a.Seal(nonce, nonce, b, []byte(name)), nil
}

func unseal(key []byte, name string, b []byte) (s pg.Secret, err error) {
	a, err := gcm(key)
	if err != nil {
		return s, err
	}
	if len(b) < a.NonceSize() {
		return s, errors.New("uszkodzone hasła bazy")
	}
	p, err := a.Open(nil, b[:a.NonceSize()], b[a.NonceSize():], []byte(name))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(p, &s)
}

func random(k int) []byte { b := make([]byte, k); rand.Read(b); return b }
func hexed(k int) string  { return hex.EncodeToString(random(k)) }

var goodName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)

func (n *Node) CreateDB(name string, port int, members []string, safe bool) error {
	if !goodName.MatchString(name) || name == "postgres" || name == "junkdb_repl" {
		return errors.New("nazwa bazy: małe litery, cyfry i _, do 31 znaków")
	}
	if n.cfg.Role != "data" {
		return errors.New("świadek nie ma klucza haseł; utwórz bazę z serwera z danymi")
	}
	n.mu.Lock()
	s := n.view
	n.mu.Unlock()
	if _, ok := s.DBs[name]; ok {
		return errors.New("taka baza już istnieje")
	}
	for _, d := range s.DBs {
		for _, p := range []int{port, port + 1} {
			if p == d.Port || p == d.ReadPort {
				return fmt.Errorf("port %d zajmuje baza %s", p, d.Name)
			}
		}
	}
	if len(members) == 0 {
		return errors.New("wybierz co najmniej jeden serwer")
	}
	for _, m := range members {
		if s.Nodes[m].Role != "data" {
			return fmt.Errorf("serwer %.8s nie trzyma danych", m)
		}
	}
	sec, err := seal(n.cfg.DataKey, name, pg.Secret{Super: hexed(24), Repl: hexed(24), App: hexed(16)})
	if err != nil {
		return err
	}
	return n.apply(state.Cmd{Op: "db", DB: &state.DB{Name: name, Engine: "postgres", Port: port, ReadPort: port + 1,
		Members: members, Primary: members[0], Safe: safe, Secret: sec}})
}
