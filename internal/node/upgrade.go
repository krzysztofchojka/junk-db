package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"junkdb/internal/mesh"
	"junkdb/internal/state"
	"junkdb/internal/update"
)

// Aktualizacja całej sieci. Lider wskazuje jeden serwer naraz, wcześniej oddaje
// z niego bazy, a następny wskazuje dopiero, gdy każda baza znów ma pełną kopię.
// Pierwsze niepowodzenie zatrzymuje całość.

func (n *Node) startUpgrade(version string) error {
	if u := n.fsm.Get().Update; u != nil && u.Error == "" {
		return fmt.Errorf("trwa już aktualizacja do %s", u.Version)
	}
	r, err := n.call("beat-view", struct{}{})
	if err != nil {
		return err
	}
	var old, cannot []string
	for _, p := range n.fsm.Get().Nodes {
		s, ok := r.Seen[p.ID]
		if !ok || r.Now.Sub(s.Seen) > 10*time.Second {
			return fmt.Errorf("serwer %s nie odpowiada; aktualizuj, gdy działają wszystkie", p.Name)
		}
		if update.Newer(version, s.Ver) {
			if old = append(old, p.Name); !s.Can {
				cannot = append(cannot, p.Name)
			}
		}
	}
	if len(old) == 0 {
		return errors.New("wszystkie serwery mają już tę wersję")
	}
	if len(cannot) > 0 {
		slices.Sort(cannot)
		return errors.New("najpierw zaktualizuj poleceniem: " + strings.Join(cannot, ", "))
	}
	return n.apply(state.Cmd{Op: "update", Update: &state.Update{ID: hexed(8), Version: version, Since: time.Now()}})
}

// upgradeStep to jeden krok lidera.
func (n *Node) upgradeStep(s state.State) {
	u := s.Update
	if u == nil || u.Error != "" {
		return
	}
	put := func(u *state.Update) {
		if err := n.commit(state.Cmd{Op: "update", Update: u}); err != nil {
			log.Printf("aktualizacja: %v", err)
		}
	}
	fail := func(f string, a ...any) {
		x := *u
		x.Error = fmt.Sprintf(f, a...)
		log.Printf("aktualizacja zatrzymana: %s", x.Error)
		put(&x)
	}
	n.mu.Lock()
	seen := map[string]NodeStat{}
	for id, x := range n.seen {
		if time.Since(x.Seen) < 5*time.Second {
			seen[id] = x
		}
	}
	since := u.Since
	if n.leadAt.After(since) { // nowy lider nie zna jeszcze pozostałych
		since = n.leadAt
	}
	n.mu.Unlock()
	late := time.Since(since)
	if u.Node != "" {
		x, ok := seen[u.Node]
		if !ok || update.Newer(u.Version, x.Ver) {
			if late > 20*time.Minute {
				fail("%s nie skończył aktualizacji w 20 minut", s.Nodes[u.Node].Name)
			}
			return
		}
	}
	// Obecny gotowy. Dalej dopiero, gdy wszystko jest zdrowe.
	wait := ""
	for _, p := range s.Nodes {
		if _, ok := seen[p.ID]; !ok {
			wait = "serwer " + p.Name + " nie odpowiada"
		}
	}
	for _, d := range s.DBs {
		if d.Move != "" || !seen[d.Primary].DBs[d.Name].Primary || d.Safe && len(d.Members) > 1 && d.Sync == "" {
			wait = "baza " + d.Name + " nie ma pełnej kopii"
		}
	}
	if wait != "" {
		if late > 30*time.Minute {
			fail("%s", wait)
		}
		return
	}
	var l []mesh.Peer
	for _, p := range s.Nodes {
		if update.Newer(u.Version, seen[p.ID].Ver) {
			l = append(l, p)
		}
	}
	if len(l) == 0 {
		log.Printf("aktualizacja do %s skończona", u.Version)
		put(nil)
		return
	}
	last := func(p mesh.Peer) int { // lider na końcu
		if p.ID == n.mesh.ID {
			return 1
		}
		return 0
	}
	slices.SortFunc(l, func(a, b mesh.Peer) int { return cmp.Or(last(a)-last(b), cmpStr(a.Name, b.Name)) })
	next := l[0].ID
	for _, d := range s.DBs {
		if d.Primary == next && d.Sync != "" {
			d.Move = d.Sync
			n.commit(state.Cmd{Op: "db", DB: &d})
			return
		}
	}
	x := *u
	x.Node, x.Since = next, time.Now()
	log.Printf("aktualizacja do %s: kolej na %s", u.Version, l[0].Name)
	put(&x)
}

// upgrader wykonuje aktualizację, gdy przyjdzie kolej na ten serwer.
func (n *Node) upgrader(ctx context.Context) {
	born := time.Now()
	healthy, check, started, at := false, time.Time{}, "", time.Time{}
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(tick):
		}
		can := update.Can(n.cfg.Dir, Version)
		if !n.leased() {
			continue
		}
		if can && !healthy {
			healthy = true
			update.Healthy(Version)
		}
		if n.cfg.Role == "data" && time.Since(check) > 6*time.Hour {
			check = time.Now()
			go n.checkLatest(ctx)
		}
		// Poprzedni instalator pracuje jeszcze chwilę po naszym starcie, a systemd
		// nie zauważyłby paczki odłożonej w tym czasie.
		if time.Since(born) < 20*time.Second {
			continue
		}
		n.mu.Lock()
		u := n.view.Update
		n.mu.Unlock()
		if !can || u == nil || u.Error != "" || u.Node != n.mesh.ID || !update.Newer(u.Version, Version) {
			continue
		}
		if started == u.ID && update.Fault(u.Version, at) == "" { // instalator pracuje
			continue
		}
		err := errors.New("nowa wersja nie wstała, przywrócono poprzednią")
		if update.Tried(u.ID) {
			if f := update.Fault(u.Version, time.Time{}); f != "" {
				err = errors.New(f)
			}
		} else if err = update.Trying(u.ID); err == nil {
			if err = update.Fetch(ctx, u.Version, Version); err == nil {
				log.Printf("wersja %s pobrana, oddaję ją instalatorowi", u.Version)
				started, at = u.ID, time.Now()
				continue
			}
		}
		time.Sleep(tick)
		x := *u
		x.Error = n.cfg.Name + ": " + err.Error()
		n.apply(state.Cmd{Op: "update", Update: &x})
	}
}

func (n *Node) checkLatest(ctx context.Context) (string, error) {
	v, err := update.Latest(ctx)
	if err == nil {
		n.mu.Lock()
		n.latest = v
		n.mu.Unlock()
	}
	return v, err
}
