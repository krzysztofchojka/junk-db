package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"

	"junkdb/internal/engine"
	"junkdb/internal/maria"
	"junkdb/internal/mesh"
	"junkdb/internal/mongo"
	"junkdb/internal/pg"
	"junkdb/internal/state"
)

// run pilnuje jednej bazy na tym serwerze. Na serwerze bez kopii tylko
// przekazuje połączenia tam, gdzie ona jest.
type run struct {
	n    *Node
	name string
	id   string
	dir  string
	pg   engine.Engine

	open  atomic.Bool // główny z ważnymi ustawieniami: wolno przyjmować połączenia
	read  atomic.Bool // świeża kopia do odczytu
	up    atomic.Bool // proces silnika działa
	watch atomic.Bool // silnik powinien odpowiadać, pilnuje tego watchdog
	hung  atomic.Bool // silnik zawisł; następny krok zabija go i oddaje bazę
	conns sync.Map    // połączenia do lokalnego głównego, do zerwania przy utracie dzierżawy

	mu       sync.Mutex
	st       DBStat
	fails    int
	lost     time.Time // od kiedy kopia synchroniczna nie odpowiada
	target   int64     // zmiana, którą kandydat na pełną kopię musi mieć
	near     time.Time // od kiedy działa kopia bliższa niż pełna
	swapped  time.Time // ostatnia zmiana pełnej kopii na bliższą
	idle     time.Time // od kiedy ta kopia nic nie dostaje
	stopping bool
	gone     bool       // baza usunięta, trwa sprzątanie; pod n.mu
	saving   sync.Mutex // trwa kopia zapasowa
	busy     sync.Mutex // trzyma je krok w toku
	changed  time.Time  // ostatnia własna zmiana stanu; pod busy
	cancel   func()     // przerywa zapytania kroku w toku
	lis      []net.Listener
}

// db: stan tej bazy, a nie innej, która dostała nazwę po usuniętej.
func (r *run) db() (state.DB, bool) {
	d, ok := r.n.db(r.name)
	return d, ok && d.ID == r.id
}

func (r *run) stat() DBStat { r.mu.Lock(); defer r.mu.Unlock(); return r.st }

// sync uruchamia pilnowanie każdej znanej bazy.
func (n *Node) sync() {
	if n.cfg.Role != "data" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for name, r := range n.runs {
		if d, ok := n.view.DBs[name]; (ok && d.ID == r.id) || r.gone || !time.Now().Before(n.lease) {
			continue
		}
		r.gone = true
		go func() {
			log.Printf("%s: baza usunięta z sieci", name)
			r.shutdown()
			n.trash(r.dir)
			n.mu.Lock()
			delete(n.runs, name)
			n.mu.Unlock()
		}()
	}
	maps.DeleteFunc(n.bad, func(name, _ string) bool { _, ok := n.view.DBs[name]; return !ok })
	for name, d := range n.view.DBs {
		if n.runs[name] != nil {
			continue
		}
		sec, err := unseal(n.cfg.DataKey, name, d.Secret)
		if err != nil {
			log.Printf("%s: %v", name, err)
			continue
		}
		dir := filepath.Join(n.cfg.Dir, "db", d.Folder())
		r := &run{n: n, name: name, id: d.ID, dir: dir}
		feed, err := r.feed()
		if err != nil {
			log.Printf("%s: %v", name, err)
			continue
		}
		switch d.Engine {
		case "mariadb":
			root := n.cfg.Maria
			if root == "" {
				root = "/opt/junk-db/maria"
			}
			r.pg = &maria.Maria{Root: root, Dir: dir, Base: d.User(), Node: n.mesh.ID, Port: feed, Sec: sec, Fetch: r.fetch}
		case "mongodb":
			r.pg = &mongo.Mongo{Root: n.mongoRoot(), Dir: dir, Base: d.User(), Node: n.mesh.ID, Sec: sec, Members: func() []string {
				d, _ := r.db()
				return d.Members
			}, Dial: func(id string) (net.Conn, error) {
				return n.mesh.Dial(id, mesh.Header{Kind: "mongo", Arg: name})
			}}
		case "postgres":
			r.pg = &pg.PG{Bin: n.cfg.PgBin, Lib: n.cfg.PgLib, Dir: dir, Base: d.User(), Node: n.mesh.ID, Port: d.Port + n.cfg.Shift, Sec: sec}
		default:
			n.bad[name] = "ta wersja junk-db nie zna silnika " + d.Engine
			for _, l := range r.lis {
				l.Close()
			}
			continue
		}
		if err := r.listen(d); err != nil {
			if n.bad[name] != err.Error() {
				log.Printf("%s: %v", name, err)
			}
			n.bad[name] = err.Error()
			for _, l := range r.lis {
				l.Close()
			}
			continue
		}
		delete(n.bad, name)
		n.runs[name] = r
		go r.loop()
		go r.guard()
		go r.watchdog()
	}
}

func (r *run) loop() {
	for {
		r.busy.Lock()
		r.mu.Lock()
		end := r.stopping
		r.mu.Unlock()
		if end {
			r.busy.Unlock()
			return
		}
		err := r.step()
		if err != nil {
			log.Printf("%s: %v", r.name, err)
		}
		r.mu.Lock()
		r.st.Error = ""
		if err != nil {
			r.st.Error = err.Error()
		}
		r.mu.Unlock()
		r.busy.Unlock()
		time.Sleep(tick / 2)
	}
}

// guard działa niezależnie od step, który może utknąć na długiej operacji.
func (r *run) guard() {
	for {
		time.Sleep(100 * time.Millisecond)
		if d, _ := r.db(); r.open.Load() && (!r.n.leased() || d.Primary != r.n.mesh.ID) {
			r.fence()
		}
		r.mu.Lock()
		end := r.stopping
		r.mu.Unlock()
		if end {
			return
		}
	}
}

const (
	pingWait  = 2 * time.Second // tyle silnik ma na odpowiedź
	hangs     = 5               // tyle ciszy pod rząd i bazę przejmuje pełna kopia (ok. 12 s)
	hangsHard = 15              // a tyle, gdy nie ma jej kto przejąć: ponowny start (ok. 40 s)
)

// watchdog wykrywa silnik, który działa, ale nie odpowiada. Dzierżawa tego nie
// widzi, bo sam serwer jest zdrowy. Liczymy kolejne próby, a nie czas: po
// uśpieniu całej maszyny silnik dostaje nową szansę.
func (r *run) watchdog() {
	silent := 0
	for {
		time.Sleep(pingWait / 4)
		r.mu.Lock()
		end := r.stopping
		r.mu.Unlock()
		if end {
			return
		}
		if !r.watch.Load() || r.hung.Load() {
			silent = 0
			continue
		}
		ctx, stop := context.WithTimeout(context.Background(), pingWait)
		at := time.Now()
		err := r.pg.Ping(ctx)
		stop()
		// Szybki błąd to też odpowiedź, a martwym procesem zajmuje się step.
		if err == nil || time.Since(at) < pingWait*9/10 || !r.pg.Running() {
			silent = 0
			continue
		}
		if silent++; silent < hangs || !r.watch.Load() {
			continue
		}
		d, _ := r.db()
		if silent < hangsHard && (d.Primary != r.n.mesh.ID || !r.standing(d.Sync)) {
			continue
		}
		log.Printf("%s: silnik nie odpowiada (%d prób), zatrzymuję go", r.name, silent)
		r.hung.Store(true)
		r.fence()
		r.mu.Lock()
		if r.cancel != nil {
			r.cancel()
		}
		r.mu.Unlock()
	}
}

// standing: kopia, która odzywa się do lidera i może przejąć bazę. Nie musi już
// odbierać zmian, bo główny właśnie zamilkł.
func (r *run) standing(id string) bool {
	if id == "" {
		return false
	}
	s, _, ok := r.heard(id)
	return ok && s.Running && !s.Primary
}

// unhang zabija zawieszony silnik i dopiero potem oddaje bazę pełnej kopii, więc
// nigdy nie ma dwóch głównych. Bez takiej kopii silnik po prostu wstaje od nowa.
func (r *run) unhang(d state.DB) error {
	r.fence()
	r.read.Store(false)
	r.note(false, false, engine.Status{})
	err := r.pg.Kill()
	if d.Primary == r.n.mesh.ID && r.standing(d.Sync) {
		log.Printf("%s: silnik zawisł, oddaję bazę kopii %.8s", r.name, d.Sync)
		d.Primary, d.Sync, d.Cand, d.Move = d.Sync, "", "", ""
		if e := r.put(d); e != nil {
			return errors.Join(err, e)
		}
	} else if err != nil {
		return err
	}
	r.hung.Store(false)
	return err
}

// fence odcina aplikacje natychmiast, zanim silnik zdąży się zatrzymać.
func (r *run) fence() {
	r.open.Store(false)
	r.conns.Range(func(k, _ any) bool { k.(net.Conn).Close(); return true })
}

func (r *run) shutdown() {
	r.mu.Lock()
	r.stopping = true
	r.mu.Unlock()
	r.busy.Lock()
	defer r.busy.Unlock()
	for _, l := range r.lis {
		l.Close()
	}
	r.open.Store(false)
	if r.pg.HasData() && r.pg.Running() {
		if err := r.pg.Stop("fast"); err != nil {
			r.cut()
		}
	}
	r.fence()
}

// cut zatrzymuje silnik natychmiast, także taki, który nie słucha poleceń.
func (r *run) cut() error {
	if err := r.pg.Stop("immediate"); err == nil {
		return nil
	}
	return r.pg.Kill()
}

func (r *run) note(up, primary bool, s engine.Status) {
	r.up.Store(up)
	r.watch.Store(up)
	r.mu.Lock()
	r.st.Running, r.st.Primary, r.st.LSN, r.st.Recv, r.st.Semi = up, primary, s.LSN, s.Receiving, s.Semi
	r.mu.Unlock()
}

// put zapisuje zmianę w sieci. Następny krok poczeka na stan nowszy od niej:
// ze starym dawny główny wstawałby jeszcze raz i zaczynał przełączanie od nowa.
func (r *run) put(d state.DB) error {
	err := r.n.apply(state.Cmd{Op: "db", DB: &d})
	r.changed = time.Now()
	return err
}

func (r *run) step() error {
	r.n.mu.Lock()
	sent := r.n.lease.Add(-leaseTTL)
	r.n.mu.Unlock()
	if r.n.leased() && !sent.After(r.changed) {
		return nil
	}
	d, ok := r.db()
	me := r.n.mesh.ID
	if !ok {
		return nil
	}
	if !slices.Contains(d.Members, me) {
		return r.leave()
	}
	if r.hung.Load() && r.n.leased() {
		return r.unhang(d)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r.mu.Lock()
	r.cancel = stop
	r.mu.Unlock()
	if d.Primary == me {
		return r.asPrimary(ctx, d)
	}
	return r.asReplica(ctx, d)
}

// leave: ten serwer nie ma już trzymać kopii.
func (r *run) leave() error {
	if !r.pg.HasData() || !r.n.leased() {
		return nil
	}
	r.read.Store(false)
	r.fence()
	r.note(false, false, engine.Status{})
	if r.pg.Running() {
		if err := r.pg.Stop("fast"); err != nil {
			return err
		}
	}
	log.Printf("%s: ten serwer nie trzyma już kopii", r.name)
	return r.n.trash(r.dir)
}

// trash odkłada dane na tydzień, na wypadek pomyłki.
func (n *Node) trash(dir string) error {
	t := filepath.Join(n.cfg.Dir, "kosz")
	if err := os.MkdirAll(t, 0o700); err != nil {
		return err
	}
	err := os.Rename(dir, filepath.Join(t, filepath.Base(dir)+"-"+time.Now().UTC().Format(stamp)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// tidy odkłada foldery baz usuniętych, gdy ten serwer nie działał, i czyści kosz.
func (n *Node) tidy(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		if n.leased() && n.cfg.Role == "data" {
			keep := map[string]bool{}
			n.mu.Lock()
			for _, d := range n.view.DBs {
				keep[d.Folder()] = true
			}
			for _, r := range n.runs {
				keep[filepath.Base(r.dir)] = true
			}
			n.mu.Unlock()
			l, _ := os.ReadDir(filepath.Join(n.cfg.Dir, "db"))
			for _, e := range l {
				if !keep[e.Name()] {
					log.Printf("%s: folder usuniętej bazy przenoszę do kosza", e.Name())
					n.trash(filepath.Join(n.cfg.Dir, "db", e.Name()))
				}
			}
		}
		l, _ := os.ReadDir(filepath.Join(n.cfg.Dir, "kosz"))
		for _, e := range l {
			at := e.Name()[max(0, len(e.Name())-len(stamp)):]
			if t, err := time.Parse(stamp, at); err == nil && time.Since(t) > 7*24*time.Hour {
				os.RemoveAll(filepath.Join(n.cfg.Dir, "kosz", e.Name()))
			}
		}
	}
}

func (r *run) asPrimary(ctx context.Context, d state.DB) error {
	r.read.Store(false)
	if !r.n.leased() {
		r.fence()
		if r.pg.HasData() && !r.pg.IsStandby() && r.pg.Running() {
			log.Printf("%s: brak większości serwerów, zatrzymuję zapis", r.name)
			r.note(false, false, engine.Status{})
			return r.cut()
		}
		return nil
	}
	if !r.pg.HasData() {
		if d.Ready { // pusta baza w miejscu utraconej skasowałaby też kopie
			return errors.New("brak danych na głównym serwerze; przełącz bazę na kopię albo odtwórz backup")
		}
		if err := r.initDB(ctx, d); err != nil {
			if r.pg.HasData() && r.pg.Running() {
				r.pg.Stop("immediate")
			}
			os.RemoveAll(filepath.Join(r.dir, "data"))
			return err
		}
	}
	if !r.pg.Running() {
		r.note(false, false, engine.Status{})
		if err := r.pg.Start(ctx, d.Sync); err != nil {
			r.fails++
			if r.fails >= 3 && d.Sync != "" { // silnik nie wstaje, oddaj bazę kopii
				log.Printf("%s: silnik nie wstaje, oddaję bazę kopii", r.name)
				d.Primary, d.Sync, d.Cand, d.Move = d.Sync, "", "", ""
				return errors.Join(err, r.put(d))
			}
			return err
		}
	}
	r.fails = 0
	s, err := r.pg.Status(ctx)
	if err != nil {
		r.watch.Store(true) // wstał, więc ma odpowiadać
		return err
	}
	if s.Standby {
		log.Printf("%s: przejmuję rolę głównego", r.name)
		if err := r.pg.Promote(ctx); err != nil {
			return err
		}
		if s, err = r.pg.Status(ctx); err != nil {
			return err
		}
	}
	r.note(true, true, s)
	if !d.Ready {
		if m, ok := r.pg.(*maria.Maria); ok {
			if err := m.Touch(ctx); err != nil {
				return err
			}
		}
		d.Ready = true
		return r.put(d)
	}
	if d.Move != "" {
		return r.move(d)
	}
	keep := r.keepSync
	switch d.Engine {
	case "mariadb":
		keep = r.keepSemi
	case "mongodb":
		keep = r.keepMongo
	}
	if err := keep(ctx, d, s); err != nil {
		return err
	}
	if r.n.leased() {
		r.open.Store(true)
	}
	return nil
}

// keepSync utrzymuje zgodność trzech rzeczy: uzgodnionego d.Sync, ustawienia
// PostgreSQL i tego, która kopia żyje. Kolejność jest istotna: kopię ogłaszamy
// dopiero, gdy ma wszystko, a zwalniamy silnik z czekania dopiero, gdy sieć
// uzgodni, że ta kopia nie może już przejąć bazy.
func (r *run) keepSync(ctx context.Context, d state.DB, s engine.Status) error {
	find := func(id string) (engine.Replica, bool) {
		for _, x := range s.Replicas {
			if x.Name == id && x.Streaming {
				return x, true
			}
		}
		return engine.Replica{}, false
	}
	ready := func(lag int64) (l []copyOf) {
		for _, x := range s.Replicas {
			if x.Streaming && x.Lag < lag && d.Confirms(x.Name) {
				l = append(l, copyOf{x.Name, r.n.mesh.RTT(x.Name), x.Lag})
			}
		}
		return
	}
	alone := func() error {
		d.Sync = ""
		if err := r.put(d); err != nil { // nowy Rev unieważnia też zgłoszenia w drodze
			return err
		}
		return r.pg.SetSync(ctx, "")
	}
	if !d.Safe {
		if d.Sync != "" || s.Sync != "" {
			return alone()
		}
		return nil
	}
	if d.Sync != "" {
		if !d.Confirms(d.Sync) { // właśnie stała się zapasowa
			return alone()
		}
		if s.Sync != d.Sync {
			return r.pg.SetSync(ctx, d.Sync)
		}
		if _, ok := find(d.Sync); ok {
			r.lost = time.Time{}
			if r.comeBack(d, ready(1<<20)) {
				return alone()
			}
			return nil
		}
		if r.lost.IsZero() {
			r.lost = time.Now()
		}
		if time.Since(r.lost) < 5*time.Second {
			return nil
		}
		log.Printf("%s: kopia %.8s nie odpowiada, pracuję bez niej", r.name, d.Sync)
		r.lost = time.Time{}
		return alone()
	}
	if s.Sync != "" {
		x, ok := find(s.Sync)
		if !ok || !d.Confirms(s.Sync) {
			return alone()
		}
		if !x.Sync {
			return nil
		}
		// Od chwili Sync każdy zapis czeka na tę kopię; poczekaj jeszcze, aż
		// potwierdzi to, co powstało wcześniej.
		target := s.LSN
		for range 50 {
			now, err := r.pg.Status(ctx)
			if err != nil {
				return err
			}
			s = now
			if x, ok = find(s.Sync); !ok {
				return alone()
			}
			if x.Sync && s.LSN-x.Lag >= target {
				d.Sync = x.Name
				log.Printf("%s: kopia %.8s ma komplet, zapisy są w dwóch miejscach", r.name, x.Name)
				return r.put(d)
			}
			time.Sleep(100 * time.Millisecond)
		}
		return nil
	}
	if x := nearest(ready(16 << 20)); x.id != "" {
		return r.pg.SetSync(ctx, x.id)
	}
	return nil
}

// keepMongo: keepSync poprzedzone tym, czego inne silniki nie potrzebują. Po
// starcie MongoDB zostaje głównym dopiero za zgodą kopii, na którą czeka.
func (r *run) keepMongo(ctx context.Context, d state.DB, s engine.Status) error {
	m := r.pg.(*mongo.Mongo)
	if s.Writable {
		if err := m.Tend(ctx, s.Sync); err != nil {
			return err
		}
		return r.keepSync(ctx, d, s)
	}
	r.fence()
	err := m.Lead(ctx)
	if err == nil {
		return errors.New("MongoDB właśnie przyjęła rolę głównego")
	}
	if d.Sync != "" {
		if r.lost.IsZero() {
			r.lost = time.Now()
		}
		if time.Since(r.lost) < 5*time.Second {
			return err
		}
		log.Printf("%s: kopia %.8s nie odpowiada, pracuję bez niej", r.name, d.Sync)
		r.lost = time.Time{}
		d.Sync = ""
		if err := r.put(d); err != nil {
			return err
		}
	}
	return errors.Join(m.SetSync(ctx, ""), errors.New("MongoDB zaczyna pracę bez kopii"))
}

// drainMongo odcina aplikacje i czeka, aż kopia odbierze ostatni zapis.
func (r *run) drainMongo(m *mongo.Mongo, to string) error {
	ctx := context.Background()
	r.fence()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		s, err := m.Status(ctx)
		if err != nil {
			break
		}
		for _, x := range s.Replicas {
			if x.Name == to && x.Streaming && x.Lag == 0 {
				r.watch.Store(false)
				if err := m.Stop("fast"); err != nil {
					return err
				}
				return m.Demote()
			}
		}
	}
	return errors.New("przełączenie odłożone: kopia nie nadąża")
}

// peer: kopia, która odzywa się i na bieżąco odbiera zmiany.
func (r *run) peer(id string) (DBStat, bool) {
	s, seen, ok := r.heard(id)
	if !seen {
		return DBStat{}, false
	}
	return s, ok && s.Running && !s.Primary && s.Recv
}

// heard: co lider ostatnio wiedział o kopii. ok tylko dla świeżych wiadomości.
func (r *run) heard(id string) (s DBStat, seen, ok bool) {
	r.n.mu.Lock()
	defer r.n.mu.Unlock()
	x, ok := r.n.others[id]
	if !ok || !time.Now().Before(r.n.lease) {
		return DBStat{}, false, false
	}
	// Wiek liczymy zegarem lidera, względem naszego własnego wpisu.
	age := r.n.others[r.n.mesh.ID].Seen.Sub(x.Seen)
	return x.DBs[r.name], true, age < 4*time.Second
}

// keepSemi: to samo co keepSync, ale w MariaDB główny nie wybiera, kto
// potwierdza zapisy. Dlatego sieć wskazuje jedną kopię (Cand), tylko ona
// włącza potwierdzanie, a główny pilnuje, żeby potwierdzał dokładnie jeden.
func (r *run) keepSemi(ctx context.Context, d state.DB, s engine.Status) error {
	alone := func() error {
		d.Sync, d.Cand, r.target, r.lost = "", "", 0, time.Time{}
		if err := r.put(d); err != nil {
			return err
		}
		return r.pg.SetSync(ctx, "")
	}
	if !d.Safe {
		if d.Sync != "" || d.Cand != "" || s.Semi {
			return alone()
		}
		return nil
	}
	ready := func(lag int64) (l []copyOf) {
		for _, m := range d.Members {
			if x, ok := r.peer(m); ok && d.Confirms(m) && s.LSN-x.LSN < lag {
				l = append(l, copyOf{m, r.n.mesh.RTT(m), s.LSN - x.LSN})
			}
		}
		return
	}
	id := d.Sync
	if id == "" {
		id = d.Cand
	}
	if id == "" {
		if s.Semi {
			return alone()
		}
		if x := nearest(ready(10000)); x.id != "" {
			d.Cand = x.id
			return r.put(d)
		}
		return nil
	}
	if !d.Confirms(id) { // właśnie stała się zapasowa
		return alone()
	}
	x, ok := r.peer(id)
	if ok = ok && x.Semi && s.Clients == 1; !ok {
		if r.lost.IsZero() {
			r.lost = time.Now()
		}
		wait := 5 * time.Second
		if d.Sync == "" {
			wait = 15 * time.Second // kandydat dopiero się przełącza
		}
		if time.Since(r.lost) < wait {
			return nil
		}
		log.Printf("%s: kopia %.8s nie potwierdza zapisów, pracuję bez niej", r.name, id)
		return alone()
	}
	r.lost = time.Time{}
	if !s.Semi {
		r.target = 0
		return r.pg.SetSync(ctx, id)
	}
	if d.Sync != "" {
		if r.comeBack(d, ready(100)) {
			return alone()
		}
		return nil
	}
	if r.target == 0 { // zmierzone już przy włączonym czekaniu
		r.target = max(s.LSN, 1)
	}
	if x.LSN < r.target {
		return nil
	}
	r.target = 0
	d.Sync, d.Cand = id, ""
	log.Printf("%s: kopia %.8s ma komplet, zapisy są w dwóch miejscach", r.name, id)
	return r.put(d)
}

// drain wstrzymuje zapisy i czeka, aż kopia odbierze ostatni.
func (r *run) drain(m *maria.Maria, to string) error {
	ctx := context.Background()
	if err := m.ReadOnly(ctx, true); err != nil {
		return err
	}
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		s, err := m.Status(ctx)
		if err != nil {
			break
		}
		if x, ok := r.peer(to); ok && x.LSN >= s.LSN {
			r.watch.Store(false)
			if err := m.Stop("fast"); err != nil {
				return err
			}
			return m.Demote()
		}
	}
	return errors.Join(errors.New("przełączenie odłożone: kopia nie nadąża"), m.ReadOnly(ctx, false))
}

// move: planowane przełączenie. Zwykłe zatrzymanie PostgreSQL czeka, aż kopia
// odbierze wszystko, więc nic nie ginie.
func (r *run) move(d state.DB) error {
	if d.Move != d.Sync {
		d.Move = ""
		return errors.Join(errors.New("przełączenie anulowane: ta kopia nie ma kompletu danych"), r.put(d))
	}
	r.open.Store(false)
	switch m := r.pg.(type) {
	case *maria.Maria:
		if err := r.drain(m, d.Move); err != nil {
			return err
		}
	case *mongo.Mongo:
		if err := r.drainMongo(m, d.Move); err != nil {
			return err
		}
	}
	r.watch.Store(false)
	if err := r.pg.Stop("fast"); err != nil {
		return err
	}
	r.note(false, false, engine.Status{})
	d.Primary, d.Sync, d.Cand, d.Move = d.Move, "", "", ""
	return r.put(d)
}

func (r *run) asReplica(ctx context.Context, d state.DB) error {
	if r.open.Load() {
		r.fence()
	}
	if r.pg.HasData() && !r.pg.IsStandby() {
		r.read.Store(false)
		r.note(false, false, engine.Status{})
		if r.pg.Running() {
			if err := r.cut(); err != nil {
				return err
			}
		}
		if !r.n.leased() {
			return nil
		}
		log.Printf("%s: byłem głównym, wracam jako kopia", r.name)
		if err := r.pg.Rewind(ctx); err != nil {
			log.Printf("%s: cofnięcie nieudane, pobieram całość: %v", r.name, err)
			return r.pg.Clone(ctx)
		}
	}
	if !d.Ready || (!r.pg.HasData() && !r.n.leased()) {
		return nil
	}
	if !r.pg.HasData() {
		log.Printf("%s: pobieram kopię", r.name)
		if err := r.pg.Clone(ctx); err != nil {
			return err
		}
	}
	if !r.pg.Running() {
		r.read.Store(false)
		r.note(false, false, engine.Status{})
		if err := r.pg.Start(ctx, ""); err != nil {
			return err
		}
		r.idle = time.Time{} // świeży start; dawny pomiar kazałby od razu pobierać drugi raz
	}
	s, err := r.pg.Status(ctx)
	if err != nil {
		r.watch.Store(true)
		return err
	}
	r.note(true, !s.Standby, s)
	r.read.Store(s.Receiving)
	if err := r.pg.Follow(ctx, r.n.leased() && (d.Sync == r.n.mesh.ID || d.Cand == r.n.mesh.ID)); err != nil {
		return err
	}
	if s.Receiving || s.Loading || !r.n.leased() {
		r.idle = time.Time{}
		return nil
	}
	if r.idle.IsZero() {
		r.idle = time.Now()
	}
	// Główny jest osiągalny, a mimo to nic nie przychodzi: za duża przerwa.
	// Kopii uznanej za pełną nie ruszamy, dopóki sieć jej nie zwolni.
	if time.Since(r.idle) > time.Minute && d.Sync != r.n.mesh.ID && r.reachable(d) {
		r.idle = time.Time{}
		log.Printf("%s: kopia zbyt stara, pobieram od nowa", r.name)
		if err := r.pg.Stop("fast"); err != nil {
			return err
		}
		return r.pg.Clone(ctx)
	}
	return nil
}

func (r *run) reachable(d state.DB) bool {
	c := r.remote(d.Primary)
	if c == nil {
		return false
	}
	c.Close()
	return true
}

// --- porty dla aplikacji ---

func (r *run) listen(d state.DB) error {
	for i, p := range []int{d.Port, d.ReadPort} {
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p+r.n.cfg.Shift)))
		if errors.Is(err, syscall.EADDRINUSE) {
			return fmt.Errorf("port %d zajmuje na tym serwerze inny program; zwolnij go albo utwórz bazę na innym porcie", p+r.n.cfg.Shift)
		}
		if err != nil {
			return err
		}
		r.lis = append(r.lis, l)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go r.client(c, i == 1)
			}
		}()
	}
	return nil
}

// feed to osobny port dla replikacji MariaDB. Nie czeka na nowego głównego jak
// porty aplikacji: czekający wątek replikacji wstrzymywałby własną promocję.
func (r *run) feed() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	r.lis = append(r.lis, l)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				if d, ok := r.db(); ok && d.Primary != r.n.mesh.ID {
					if b := r.remote(d.Primary); b != nil {
						mesh.Pipe(c, b)
						return
					}
				}
				c.Close()
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func (r *run) client(c net.Conn, readOnly bool) {
	if readOnly && r.read.Load() {
		if b, err := net.Dial("unix", r.pg.Sock()); err == nil {
			mesh.Pipe(c, b)
			return
		}
	}
	// W trakcie przełączania chwilę czekamy, zamiast od razu odmawiać.
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		if d, ok := r.db(); ok {
			if d.Primary == r.n.mesh.ID {
				if r.open.Load() {
					r.local(c)
					return
				}
			} else if b := r.remote(d.Primary); b != nil {
				mesh.Pipe(c, b)
				return
			}
		}
		if time.Now().After(end) {
			c.Close()
			return
		}
	}
}

// remote łączy z głównym; bajt powitalny odróżnia go od serwera, który dopiero nim zostaje.
func (r *run) remote(id string) net.Conn {
	b, err := r.n.mesh.Dial(id, mesh.Header{Kind: "db", Arg: r.name})
	if err != nil {
		return nil
	}
	b.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := b.Read(make([]byte, 1)); err != nil {
		b.Close()
		return nil
	}
	b.SetReadDeadline(time.Time{})
	return b
}

func (r *run) local(c net.Conn) {
	b, err := net.Dial("unix", r.pg.Sock())
	if err != nil {
		c.Close()
		return
	}
	r.conns.Store(c, nil)
	defer r.conns.Delete(c)
	if !r.open.Load() { // zdążyło się zmienić przed zapisaniem połączenia
		c.Close()
	}
	mesh.Pipe(c, b)
}

// serveDB obsługuje połączenie z innego serwera i nigdy nie przekazuje go dalej.
func (n *Node) serveDB(from, name string, c net.Conn) {
	n.mu.Lock()
	r := n.runs[name]
	n.mu.Unlock()
	if r == nil || n.role(from) != "data" || !r.open.Load() {
		c.Close()
		return
	}
	if _, err := c.Write([]byte{1}); err != nil {
		c.Close()
		return
	}
	r.local(c)
}

func (n *Node) mongoRoot() string {
	if n.cfg.Mongo != "" {
		return n.cfg.Mongo
	}
	return "/opt/junk-db/mongo"
}

// serveMongo łączy MongoDB z innego serwera z tutejszą. Hasło i tak sprawdza ona
// sama, a kto jest głównym, zależy wyłącznie od wspólnego stanu.
func (n *Node) serveMongo(from, name string, c net.Conn) {
	n.mu.Lock()
	r := n.runs[name]
	n.mu.Unlock()
	if r == nil || n.role(from) != "data" {
		c.Close()
		return
	}
	d, ok := r.db()
	if !ok || d.Engine != "mongodb" || !slices.Contains(d.Members, from) {
		c.Close()
		return
	}
	b, err := net.Dial("unix", r.pg.Sock())
	if err != nil {
		c.Close()
		return
	}
	mesh.Pipe(c, b)
}

// fetch prosi głównego o strumień z pełną kopią (MariaDB).
func (r *run) fetch() (io.ReadCloser, error) {
	d, ok := r.db()
	if !ok {
		return nil, errors.New("nie znam tej bazy")
	}
	c, err := r.n.mesh.DialBulk(d.Primary, mesh.Header{Kind: "clone", Arg: r.name})
	if err != nil {
		return nil, err
	}
	z, err := zstd.NewReader(c, zstd.WithDecoderConcurrency(1))
	if err != nil {
		c.Close()
		return nil, err
	}
	return packed{z, c}, nil
}

type packed struct {
	*zstd.Decoder
	c net.Conn
}

func (p packed) Close() error { p.Decoder.Close(); return p.c.Close() }

func (n *Node) serveClone(from, name string, c net.Conn) {
	defer c.Close()
	n.mu.Lock()
	r := n.runs[name]
	n.mu.Unlock()
	if r == nil || n.role(from) != "data" || !r.open.Load() {
		return
	}
	// Łącza między serwerami bywają wolne, a świeże pliki InnoDB to głównie zera.
	z, err := zstd.NewWriter(c, zstd.WithEncoderConcurrency(1))
	if err == nil {
		// Przy błędzie nie kończymy strumienia, więc odbiorca pozna, że jest ucięty.
		if err = r.pg.Backup(context.Background(), z); err == nil {
			err = z.Close()
		}
	}
	if err != nil {
		log.Printf("%s: wysyłanie kopii: %v", name, err)
	}
}
