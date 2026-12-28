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
	Engine   string   `json:"engine"`
	Port     int      `json:"port"`      // główny: zapis i świeży odczyt
	ReadPort int      `json:"read_port"` // szybki odczyt z najbliższej kopii
	Members  []string `json:"members"`
	Primary  string   `json:"primary"`
	// Sync to kopia, która ma każdy potwierdzony zapis. Tylko ona może przejąć
	// bazę w trybie bezpiecznym. Pusta = główny pracuje sam.
	Sync   string `json:"sync,omitempty"`
	Cand   string `json:"cand,omitempty"` // MariaDB: kopia, która dopiero ma zostać pełną
	Safe   bool   `json:"safe"`
	Base   string `json:"base,omitempty"` // nazwa bazy i użytkownika, gdy inna niż Name (po odtworzeniu)
	From   string `json:"from,omitempty"` // backup, z którego baza ma powstać
	Move   string `json:"move,omitempty"` // trwa planowane przełączenie
	Ready  bool   `json:"ready"`          // baza została kiedyś utworzona
	Secret []byte `json:"secret"`         // hasła, zaszyfrowane przed świadkami
	Rev    uint64 `json:"rev"`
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
	Now   time.Time  `json:"now,omitzero"`
}

var ErrRev = errors.New("stan bazy zmienił się w międzyczasie")

func Hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

type FSM struct {
	mu sync.RWMutex
	s  State
}

func NewFSM() *FSM {
	return &FSM{s: State{Nodes: map[string]mesh.Peer{}, DBs: map[string]DB{}, Tokens: map[string]Token{}}}
}

func (f *FSM) Get() State {
	f.mu.RLock()
	defer f.mu.RUnlock()
	s := State{Backup: f.s.Backup, Nodes: maps.Clone(f.s.Nodes), DBs: maps.Clone(f.s.DBs), Tokens: maps.Clone(f.s.Tokens)}
	for k, d := range s.DBs {
		d.Members = slices.Clone(d.Members)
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
	default:
		return errors.New("nieznana zmiana: " + c.Op)
	}
	return nil
}

type snap []byte

func (f *FSM) Snapshot() (raft.FSMSnapshot, error) {
	b, err := json.Marshal(f.Get())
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
	f.mu.Lock()
	f.s = n.s
	f.mu.Unlock()
	return nil
}
