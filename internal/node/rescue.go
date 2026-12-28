package node

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/raft"

	"junkdb/internal/mesh"
	"junkdb/internal/state"
	"junkdb/internal/update"
)

// Odbudowa po stracie serwerów, na stałe.

const rescuePrefix = "jdbkey1."

func (n *Node) rescueKey() (string, error) {
	if n.cfg.Role != "data" {
		return "", errors.New("świadek nie ma klucza")
	}
	return rescuePrefix + base64.RawURLEncoding.EncodeToString(n.cfg.DataKey), nil
}

// ParseRescue: klucz ratunkowy jako klucz haseł i kopii nowej sieci.
func ParseRescue(s string) ([]byte, error) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(s), rescuePrefix)
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if !ok || err != nil || len(b) != 32 {
		return nil, errors.New("to nie jest cały klucz ratunkowy (zaczyna się od " + rescuePrefix + ")")
	}
	return b, nil
}

// removeNode wykonuje lider: skreśla serwer, który nie wróci.
func (n *Node) removeNode(id string) error {
	s := n.fsm.Get()
	p, ok := s.Nodes[id]
	if !ok {
		return errors.New("nie ma takiego serwera")
	}
	if u := s.Update; u != nil && u.Error == "" {
		return errors.New("trwa aktualizacja, poczekaj do jej końca")
	}
	n.mu.Lock()
	last := n.leadAt
	if x := n.seen[id].Seen; x.After(last) {
		last = x
	}
	var old []string
	for k, q := range s.Nodes { // starsza wersja nie zna tej zmiany i miałaby inny stan
		if x, ok := n.seen[k]; k != id && ok && update.Newer("0.5.1", x.Ver) {
			old = append(old, q.Name)
		}
	}
	ready := !n.leadAt.IsZero()
	n.mu.Unlock()
	if id == n.mesh.ID || !ready || time.Since(last) < leaseTTL+margin {
		return fmt.Errorf("serwer %s działa albo przestał przed chwilą; najpierw go wyłącz i odczekaj 10 sekund", p.Name)
	}
	if len(old) > 0 {
		slices.Sort(old)
		return errors.New("najpierw zaktualizuj do 0.5.1: " + strings.Join(old, ", "))
	}
	for _, d := range s.DBs {
		if d.Primary == id {
			return fmt.Errorf("baza %s była główna na %s i żaden serwer nie ma jej pełnej kopii; usuń ją, a potem odtwórz z backupu", d.Name, p.Name)
		}
	}
	if err := n.raft.RemoveServer(raft.ServerID(id), 0, 10*time.Second).Error(); err != nil {
		return err
	}
	if err := n.commit(state.Cmd{Op: "leave", Text: id}); err != nil {
		return err
	}
	n.mu.Lock()
	delete(n.seen, id)
	delete(n.grant, id)
	n.mu.Unlock()
	log.Printf("serwer %s (%.8s) usunięty z sieci", p.Name, id)
	return nil
}

// Alone zostawia w sieci tylko ten serwer, gdy większość przepadła na zawsze.
// Usługa musi stać.
func Alone(c *Config) (string, error) {
	if c.Role != "data" {
		return "", errors.New("świadek nie ma danych ani kluczy; załóż nową sieć z klucza ratunkowego")
	}
	if x, err := net.Dial("unix", filepath.Join(c.Dir, "ctl.sock")); err == nil {
		x.Close()
		return "", errors.New("najpierw zatrzymaj usługę: sudo systemctl stop junk-db")
	}
	if _, err := os.Stat(filepath.Join(c.Dir, "raft", "log.db")); err != nil {
		return "", errors.New("ten serwer nie zna jeszcze stanu sieci")
	}
	n, err := New(c)
	if err != nil {
		return "", err
	}
	rc, st, sn, err := n.stores()
	if err != nil {
		return "", err
	}
	defer st.Close()
	n.fsm.Only = n.mesh.ID
	_, tr := raft.NewInmemTransport("")
	if err := raft.RecoverCluster(rc, n.fsm, st, st, sn, tr, n.only()); err != nil {
		return "", err
	}
	c.Peers = []mesh.Peer{n.self()}
	if err := c.Save(c.file); err != nil {
		return "", err
	}
	s, me := n.fsm.Get(), n.mesh.ID
	var out []string
	for _, d := range s.DBs {
		switch {
		case d.Primary == me || d.Sync == me:
			out = append(out, d.Name+": komplet danych, ruszy tutaj")
		default:
			out = append(out, d.Name+": tu nie ma pełnej kopii, odtwórz z backupu")
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n"), nil
}
