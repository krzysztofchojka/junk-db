package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"junkdb/internal/mesh"
	"junkdb/internal/state"
)

// Sterowanie z wiersza poleceń przez gniazdo dostępne tylko dla właściciela.
type Req struct {
	Cmd     string   `json:"cmd"`
	Name    string   `json:"name,omitempty"`
	Role    string   `json:"role,omitempty"`
	Node    string   `json:"node,omitempty"`
	Members []string `json:"members,omitempty"`
	Port    int      `json:"port,omitempty"`
	Safe    bool     `json:"safe,omitempty"`
}

type Status struct {
	Leader string              `json:"leader"`
	Leased bool                `json:"leased"`
	State  state.State         `json:"state"`
	Seen   map[string]NodeStat `json:"seen"`
}

func (n *Node) control() (net.Listener, error) {
	p := filepath.Join(n.cfg.Dir, "ctl.sock")
	os.Remove(p)
	l, err := net.Listen("unix", p)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(p, 0o600); err != nil {
		return nil, err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var q Req
				if json.NewDecoder(c).Decode(&q) != nil {
					return
				}
				t, err := n.do(q)
				r := reply{Text: t}
				if err != nil {
					r.Error = err.Error()
				}
				json.NewEncoder(c).Encode(r)
			}()
		}
	}()
	return l, nil
}

// Ask wysyła polecenie do działającego programu.
func Ask(dir string, q Req) (string, error) {
	c, err := net.Dial("unix", filepath.Join(dir, "ctl.sock"))
	if err != nil {
		return "", errors.New("junk-db nie działa na tym serwerze")
	}
	defer c.Close()
	r, err := exchange(c, q, 60*time.Second)
	return r.Text, err
}

func (n *Node) find(name string) (string, error) {
	for _, p := range n.peers() {
		if p.Name == name || p.ID == name {
			return p.ID, nil
		}
	}
	return "", fmt.Errorf("nie ma serwera %q", name)
}

func (n *Node) do(q Req) (string, error) {
	switch q.Cmd {
	case "status":
		_, id := n.raft.LeaderWithID()
		s := Status{Leader: string(id), Leased: n.leased(), State: n.fsm.Get()}
		s.State.Tokens = nil
		if r, err := n.call("beat-view", struct{}{}); err == nil {
			s.Seen = r.Seen
		}
		b, err := json.Marshal(s)
		return string(b), err
	case "invite":
		if q.Role != "data" && q.Role != "witness" {
			return "", errors.New("rola to data albo witness")
		}
		if q.Role == "data" && n.cfg.Role != "data" {
			return "", errors.New("serwer z danymi zaproś z innego serwera z danymi")
		}
		if n.cfg.Addr == "" {
			return "", errors.New("ten serwer nie ma adresu; zaproś z serwera publicznego")
		}
		sec := hexed(24)
		if err := n.apply(state.Cmd{Op: "token", Hash: state.Hash(sec), Token: &state.Token{Role: q.Role, Until: time.Now().Add(time.Hour)}}); err != nil {
			return "", err
		}
		b, _ := json.Marshal(invite{n.cfg.Addr, n.mesh.ID, sec, q.Role})
		return "jdb1." + base64.RawURLEncoding.EncodeToString(b), nil
	case "create":
		var ids []string
		for _, m := range q.Members {
			id, err := n.find(m)
			if err != nil {
				return "", err
			}
			ids = append(ids, id)
		}
		return "", n.CreateDB(q.Name, q.Port, ids, q.Safe)
	case "url":
		d, ok := n.db(q.Name)
		if !ok {
			return "", errors.New("nie ma takiej bazy")
		}
		s, err := unseal(n.cfg.DataKey, d.Name, d.Secret)
		if err != nil {
			return "", err
		}
		u := "postgresql://" + d.Name + ":" + s.App + "@127.0.0.1:%d/" + d.Name + "?sslmode=disable"
		return fmt.Sprintf(u+"\n"+u, d.Port+n.cfg.Shift, d.ReadPort+n.cfg.Shift), nil
	case "switch":
		id, err := n.find(q.Node)
		if err != nil {
			return "", err
		}
		d, ok := n.db(q.Name)
		if !ok {
			return "", errors.New("nie ma takiej bazy")
		}
		if d.Sync != id {
			return "", errors.New("ten serwer nie ma teraz kompletnej kopii")
		}
		d.Move = id
		return "", n.apply(state.Cmd{Op: "db", DB: &d})
	}
	return "", errors.New("nieznane polecenie")
}

type invite struct {
	Addr   string `json:"a"`
	ID     string `json:"i"`
	Secret string `json:"s"`
	Role   string `json:"r"`
}

// Join dołącza do sieci i uzupełnia cfg. Ponowienie po błędzie wymaga nowego zaproszenia.
func Join(ctx context.Context, cfg *Config, token string) error {
	raw, ok := strings.CutPrefix(strings.TrimSpace(token), "jdb1.")
	b, err := base64.RawURLEncoding.DecodeString(raw)
	var t invite
	if err == nil {
		err = json.Unmarshal(b, &t)
	}
	if !ok || err != nil {
		return errors.New("to nie jest zaproszenie junk-db")
	}
	m, err := mesh.New(cfg.Seed)
	if err != nil {
		return err
	}
	m.Peers = func() []mesh.Peer { return nil }
	c, err := m.DialNew(ctx, t.Addr, t.ID)
	if err != nil {
		return err
	}
	defer c.Close()
	cfg.Role = t.Role
	r, err := exchange(c, joinReq{t.Secret, mesh.Peer{ID: m.ID, Name: cfg.Name, Addr: cfg.Addr, Role: t.Role}}, 20*time.Second)
	if err != nil {
		return err
	}
	if t.Role == "data" && len(r.Key) != 32 {
		return errors.New("sieć nie przekazała klucza haseł")
	}
	cfg.DataKey = r.Key
	for _, p := range r.State.Nodes {
		cfg.Peers = append(cfg.Peers, p)
	}
	return nil
}
