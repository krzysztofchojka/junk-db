// Package state to wspólny stan sieci, uzgadniany głosowaniem (Raft).
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/hashicorp/raft"

	"junkdb/internal/mesh"
)

// DB to jedna grupa baz: własny proces silnika na każdym z Members.
type DB struct {
	Name     string   `json:"name"`
	ID       string   `json:"id,omitempty"` // odróżnia bazę od usuniętej o tej samej nazwie
	Engine   string   `json:"engine"`
	Port     int      `json:"port"`      // główny: zapis i świeży odczyt
	ReadPort int      `json:"read_port"` // szybki odczyt z najbliższej kopii
	Members  []string `json:"members"`
	// Spare: kopie zapasowe. Nadążają za bazą, ale nie potwierdzają zapisów i nie
	// przejmują bazy: dla serwerów słabych albo dalekich.
	Spare   []string `json:"spare,omitempty"`
	Primary string   `json:"primary"`
	// Sync to kopia, która ma każdy potwierdzony zapis. Tylko ona może przejąć
	// bazę w trybie bezpiecznym. Pusta = główny pracuje sam.
	Sync   string   `json:"sync,omitempty"`
	Cand   string   `json:"cand,omitempty"` // MariaDB: kopia, która dopiero ma zostać pełną
	Safe   bool     `json:"safe"`
	Base   string   `json:"base,omitempty"` // nazwa bazy i użytkownika, gdy inna niż Name (po odtworzeniu)
	From   string   `json:"from,omitempty"` // backup, z którego baza ma powstać
	Move   string   `json:"move,omitempty"` // trwa planowane przełączenie
	Ready  bool     `json:"ready"`          // baza została kiedyś utworzona
	Secret []byte   `json:"secret"`         // hasła, zaszyfrowane przed świadkami
	Rev    uint64   `json:"rev"`
	Public []Public `json:"public,omitempty"` // serwery, które wystawiają bazę w internecie
}

// Public: port bazy widoczny z zewnątrz na jednym serwerze.
type Public struct {
	Node  string   `json:"node"`
	Port  int      `json:"port"`
	Host  string   `json:"host"` // adres z portem widziany z internetu
	Allow []string `json:"allow"`
}

// Folder na dane: nowa baza nigdy nie trafi na dane usuniętej.
func (d DB) Folder() string {
	if d.ID == "" {
		return d.Name
	}
	return d.Name + "." + d.ID
}

// Confirms: czy kopia na tym serwerze może potwierdzać zapisy i przejąć bazę.
func (d DB) Confirms(id string) bool {
	return slices.Contains(d.Members, id) && !slices.Contains(d.Spare, id)
}

// Alone: poza głównym nie ma kopii, która może potwierdzać zapisy.
func (d DB) Alone() bool {
	return !slices.ContainsFunc(d.Members, func(id string) bool { return id != d.Primary && d.Confirms(id) })
}

func (d DB) User() string {
	if d.Base != "" {
		return d.Base
	}
	return d.Name
}

type State struct {
	Nodes  map[string]mesh.Peer `json:"nodes"`
	DBs    map[string]DB        `json:"dbs"`
	Backup []byte               `json:"backup,omitempty"` // miejsce na kopie, zaszyfrowane
	Tokens map[string]Token     `json:"tokens"`           // skrót sekretu → zaproszenie
	Users  map[string]User      `json:"users,omitempty"`
	Site   string               `json:"site,omitempty"` // wspólny adres panelu
	Access map[string]Access    `json:"access,omitempty"`
	Update *Update              `json:"update,omitempty"` // trwa albo stanęła na błędzie
}

// Access: klucz aplikacji łączącej się z jedną bazą spoza sieci.
type Access struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	DB      string    `json:"db"`
	DBID    string    `json:"dbid,omitempty"`
	Hash    string    `json:"hash"`
	Created time.Time `json:"created"`
}

type Update struct {
	ID      string    `json:"id"`
	Version string    `json:"version"`
	Node    string    `json:"node,omitempty"` // czyja kolej
	Since   time.Time `json:"since"`
	Error   string    `json:"error,omitempty"`
}

// User: konto panelu, zaszyfrowane przed świadkami.
type User struct {
	Name string `json:"name"`
	Data []byte `json:"data"` // puste = usuń
	Rev  uint64 `json:"rev"`
}

type Token struct {
	Role  string    `json:"role"`
	Until time.Time `json:"until"`
}

type Cmd struct {
	Op    string     `json:"op"`
	Node  *mesh.Peer `json:"node,omitempty"`
	DB    *DB        `json:"db,omitempty"` // Rev musi być równe obecnemu
	Hash  string     `json:"hash,omitempty"`
	Token *Token     `json:"token,omitempty"`
	Raw   []byte     `json:"raw,omitempty"`
	User  *User      `json:"user,omitempty"` // Rev musi być równe obecnemu
	Text  string     `json:"text,omitempty"`
	// Access: puste Hash = usuń. Update: nil = koniec.
	Access *Access   `json:"access,omitempty"`
	Update *Update   `json:"update,omitempty"`
	Now    time.Time `json:"now,omitzero"`
}

var ErrRev = errors.New("stan bazy zmienił się w międzyczasie")

func Hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// Forget usuwa serwer z sieci i ze wszystkich baz. Jeśli baza była na nim główna,
// przejmuje ją pełna kopia. Bez niej baza zostaje bez głównego i trzeba ją odtworzyć.
func (s *State) Forget(id string) {
	delete(s.Nodes, id)
	for k, d := range s.DBs {
		gone := func(x string) bool { return x == id }
		if !slices.Contains(d.Members, id) && !slices.ContainsFunc(d.Public, func(p Public) bool { return p.Node == id }) {
			continue
		}
		d.Members = slices.DeleteFunc(slices.Clone(d.Members), gone)
		d.Spare = slices.DeleteFunc(slices.Clone(d.Spare), gone)
		d.Public = slices.DeleteFunc(slices.Clone(d.Public), func(p Public) bool { return p.Node == id })
		if d.Primary == id && d.Sync != "" {
			d.Primary, d.Sync = d.Sync, ""
		}
		if d.Sync == id {
			d.Sync = ""
		}
		d.Cand, d.Move = "", ""
		d.Rev++
		s.DBs[k] = d
	}
}

type FSM struct {
	mu sync.RWMutex
	s  State
	// Only: zapis stanu ma zostawić tylko ten serwer (polecenie alone).
	Only string
}

func NewFSM() *FSM {
	return &FSM{s: State{Nodes: map[string]mesh.Peer{}, DBs: map[string]DB{}, Tokens: map[string]Token{}, Users: map[string]User{}, Access: map[string]Access{}}}
}

func (f *FSM) Get() State {
	f.mu.RLock()
	defer f.mu.RUnlock()
	s := State{Site: f.s.Site, Update: f.s.Update, Access: maps.Clone(f.s.Access), Users: maps.Clone(f.s.Users), Backup: f.s.Backup, Nodes: maps.Clone(f.s.Nodes), DBs: maps.Clone(f.s.DBs), Tokens: maps.Clone(f.s.Tokens)}
	for k, d := range s.DBs {
		d.Members, d.Spare, d.Public = slices.Clone(d.Members), slices.Clone(d.Spare), slices.Clone(d.Public)
		s.DBs[k] = d
	}
	return s
}

// Apply zwraca error albo nil jako odpowiedź.
func (f *FSM) Apply(l *raft.Log) any {
	var c Cmd
	if err := json.Unmarshal(l.Data, &c); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch c.Op {
	case "node":
		f.s.Nodes[c.Node.ID] = *c.Node
	case "backup":
		f.s.Backup = c.Raw
	case "token":
		f.s.Tokens[c.Hash] = *c.Token
	case "leave":
		f.s.Forget(c.Text)
	case "join": // zaproszenie działa raz
		t, ok := f.s.Tokens[c.Hash]
		if !ok || c.Now.After(t.Until) || t.Role != c.Node.Role {
			return errors.New("zaproszenie jest nieważne albo zużyte")
		}
		delete(f.s.Tokens, c.Hash)
		f.s.Nodes[c.Node.ID] = *c.Node
	case "db":
		old := f.s.DBs[c.DB.Name]
		if old.Rev != c.DB.Rev {
			return ErrRev
		}
		d := *c.DB
		d.Rev++
		f.s.DBs[d.Name] = d
	case "drop":
		if d, ok := f.s.DBs[c.DB.Name]; !ok || d.ID != c.DB.ID {
			return ErrRev
		}
		delete(f.s.DBs, c.DB.Name)
		maps.DeleteFunc(f.s.Access, func(_ string, a Access) bool { return a.DB == c.DB.Name })
	case "user":
		if f.s.Users[c.User.Name].Rev != c.User.Rev {
			return errors.New("konto zmieniło się w międzyczasie, spróbuj jeszcze raz")
		}
		if len(c.User.Data) == 0 {
			delete(f.s.Users, c.User.Name)
			break
		}
		u := *c.User
		u.Rev++
		f.s.Users[u.Name] = u
	case "site":
		f.s.Site = c.Text
	case "access":
		if c.Access.Hash == "" {
			delete(f.s.Access, c.Access.ID)
		} else {
			f.s.Access[c.Access.ID] = *c.Access
		}
	case "update":
		f.s.Update = c.Update // zawsze nowy obiekt, więc można go oddawać bez kopiowania
	default:
		return errors.New("nieznana zmiana: " + c.Op)
	}
	return nil
}

type snap []byte

func (f *FSM) Snapshot() (raft.FSMSnapshot, error) {
	s := f.Get()
	if f.Only != "" {
		for id := range maps.Clone(s.Nodes) {
			if id != f.Only {
				s.Forget(id)
			}
		}
		s.Update = nil
	}
	b, err := json.Marshal(s)
	return snap(b), err
}
func (s snap) Release() {}
func (s snap) Persist(k raft.SnapshotSink) error {
	if _, err := k.Write(s); err != nil {
		k.Cancel()
		return err
	}
	return k.Close()
}

func (f *FSM) Restore(r io.ReadCloser) error {
	defer r.Close()
	n := NewFSM()
	if err := json.NewDecoder(r).Decode(&n.s); err != nil {
		return err
	}
	if n.s.Users == nil { // zapis sprzed kont
		n.s.Users = map[string]User{}
	}
	if n.s.Access == nil {
		n.s.Access = map[string]Access{}
	}
	f.mu.Lock()
	f.s = n.s
	f.mu.Unlock()
	return nil
}
