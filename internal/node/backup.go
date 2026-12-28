package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"junkdb/internal/backup"
	"junkdb/internal/state"
)

const stamp = "20060102-150405"

// target odszyfrowuje wspólne ustawienie miejsca na kopie.
func (n *Node) target() (t backup.Target, s backup.Store, err error) {
	var b []byte
	for i := 0; i < 8 && len(b) == 0; i++ { // świeże ustawienie dociera tu z opóźnieniem
		if i > 0 {
			time.Sleep(tick / 2)
		}
		n.mu.Lock()
		b = n.view.Backup
		n.mu.Unlock()
	}
	if len(b) == 0 {
		return t, nil, errors.New("nie ustawiono miejsca na kopie zapasowe")
	}
	if n.cfg.Role != "data" {
		return t, nil, errors.New("świadek nie ma dostępu do kopii")
	}
	p, err := open(n.cfg.DataKey, "\x00backup", b)
	if err != nil {
		return t, nil, err
	}
	if err = json.Unmarshal(p, &t); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		s, err = backup.Open(ctx, t)
	}
	return
}

func (n *Node) setTarget(t backup.Target) (string, error) {
	if n.cfg.Role != "data" {
		return "", errors.New("ustaw to z serwera z danymi")
	}
	if t.Keep < 1 {
		return "", errors.New("zostaw co najmniej jedną kopię")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	backup.Discover(ctx, &t)
	s, err := backup.Open(ctx, t)
	if err != nil {
		return "", err
	}
	// Próba zapisu, odczytu i usunięcia, zanim ktoś na tym polegnie.
	name := "proba/" + time.Now().UTC().Format(stamp) + ".jdb"
	if err := s.Put(ctx, name, strings.NewReader("junk-db")); err != nil {
		return "", fmt.Errorf("próbny zapis: %w", err)
	}
	r, err := s.Get(ctx, name)
	if err != nil {
		return "", fmt.Errorf("próbny odczyt: %w", err)
	}
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(b) != "junk-db" {
		return "", fmt.Errorf("próbny odczyt zwrócił co innego: %v", err)
	}
	if err := s.Delete(ctx, name); err != nil {
		return "", fmt.Errorf("próbne usunięcie: %w", err)
	}
	p, _ := json.Marshal(t)
	x, err := sealed(n.cfg.DataKey, "\x00backup", p)
	if err != nil {
		return "", err
	}
	msg := "Zapis, odczyt i usuwanie działają: " + s.String()
	if len(t.Nodes) > 0 {
		msg += fmt.Sprintf("\nTo junk-cloud (serwerów: %d); do każdej kopii wybiorę najszybszy działający.", len(t.Nodes))
	}
	return msg, n.apply(state.Cmd{Op: "backup", Raw: x})
}

// backupNow robi kopię na głównym serwerze bazy.
func (r *run) backupNow(ctx context.Context) (string, error) {
	d, ok := r.n.db(r.name)
	if !ok || !r.open.Load() {
		return "", errors.New("kopię robi serwer, na którym baza jest główna")
	}
	if !r.saving.TryLock() {
		return "", errors.New("kopia już trwa")
	}
	defer r.saving.Unlock()
	t, s, err := r.n.target()
	if err != nil {
		return "", err
	}
	name := r.name + "/" + time.Now().UTC().Format(stamp) + ".jdb"
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	raw, enc := io.Pipe()
	plain, eng := io.Pipe()
	go func() {
		// Nagłówek wystarcza, by odtworzyć bazę nawet w zupełnie nowej sieci.
		h, _ := json.Marshal(backupHead{d.Engine, d.User(), d.Secret, d.Name})
		z, err := zstd.NewWriter(eng, zstd.WithEncoderConcurrency(1))
		if err == nil {
			_, err = fmt.Fprintf(z, "%s\n", h)
		}
		if err == nil {
			err = r.pg.Backup(ctx, z)
		}
		if err == nil {
			err = z.Close()
		}
		eng.CloseWithError(err) // nil = zwykły koniec
	}()
	go func() { enc.CloseWithError(backup.Encrypt(enc, plain, r.n.cfg.DataKey, name)) }()
	err = s.Put(ctx, name, raw)
	raw.CloseWithError(errors.New("wysyłanie przerwane"))
	plain.CloseWithError(errors.New("wysyłanie przerwane"))
	if err != nil {
		return "", err
	}
	if err := backup.Prune(ctx, s, r.name, t.Keep); err != nil {
		log.Printf("%s: usuwanie starych kopii: %v", r.name, err)
	}
	return name, nil
}

type packedFile struct {
	z *zstd.Decoder
	c io.Closer
}

func (p packedFile) Close() error { p.z.Close(); return p.c.Close() }

type backupHead struct {
	Engine string `json:"engine"`
	Base   string `json:"base"`
	Secret []byte `json:"secret"`
	Name   string `json:"name"`
}

func (n *Node) openBackup(ctx context.Context, name string) (h backupHead, body io.Reader, c io.Closer, err error) {
	_, s, err := n.target()
	if err != nil {
		return
	}
	r, err := s.Get(ctx, name)
	if err != nil {
		return
	}
	defer func() {
		if err != nil {
			r.Close()
		}
	}()
	e, err := backup.Decrypt(r, n.cfg.DataKey, name)
	if err != nil {
		return
	}
	p, err := zstd.NewReader(e, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return
	}
	var line []byte
	for one := make([]byte, 1); len(line) < 8192; line = append(line, one[0]) {
		if _, err = io.ReadFull(p, one); err != nil {
			return
		}
		if one[0] == '\n' {
			return h, p, packedFile{p, r}, json.Unmarshal(line, &h)
		}
	}
	err = errors.New("uszkodzony początek kopii")
	return
}

// restoreDB zakłada nową bazę z kopii; istniejącej nigdy nie nadpisuje.
func (n *Node) restoreDB(from, name string, port int, members []string) error {
	h, _, c, err := n.openBackup(context.Background(), from)
	if err != nil {
		return err
	}
	c.Close()
	sec, err := unseal(n.cfg.DataKey, h.Name, h.Secret)
	if err != nil {
		return err
	}
	return n.createDB(state.DB{Name: name, Engine: h.Engine, Base: h.Base, From: from, Port: port, Members: members, Safe: true}, sec)
}

// initDB: pusta baza albo odtworzona z kopii.
func (r *run) initDB(ctx context.Context, d state.DB) error {
	if d.From == "" {
		return r.pg.Init(ctx)
	}
	log.Printf("%s: odtwarzam z kopii %s", r.name, d.From)
	_, body, c, err := r.n.openBackup(ctx, d.From)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := r.pg.Restore(ctx, body); err != nil {
		return err
	}
	// Reszta strumienia musi się zgodzić co do bajtu, zanim uznamy kopię za całą.
	_, err = io.Copy(io.Discard, body)
	return err
}

// nightly: raz na dobę kopia każdej bazy, dla której ten serwer jest główny.
// O tym, czy pora, decyduje najnowsza kopia w magazynie, więc zmiana głównego
// ani restart niczego nie dubluje.
func (n *Node) nightly(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Minute):
		}
		_, s, err := n.target()
		if err != nil {
			continue
		}
		n.mu.Lock()
		var rs []*run
		for _, r := range n.runs {
			rs = append(rs, r)
		}
		n.mu.Unlock()
		for _, r := range rs {
			if !r.open.Load() {
				continue
			}
			l, err := s.List(ctx, r.name+"/")
			if err == nil && slices.ContainsFunc(l, func(i backup.Item) bool { return time.Since(i.Time) < 23*time.Hour }) {
				continue
			}
			if err == nil {
				_, err = r.backupNow(ctx)
			}
			if err != nil {
				log.Printf("%s: kopia zapasowa nieudana: %v", r.name, err)
			}
			r.mu.Lock()
			r.st.Backup = ""
			if err != nil {
				r.st.Backup = err.Error()
			}
			r.mu.Unlock()
		}
	}
}
