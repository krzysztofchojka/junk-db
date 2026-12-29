// Package pg steruje jednym procesem PostgreSQL. Serwer słucha wyłącznie na
// gnieździe w prywatnym katalogu, więc nikt nie ominie kontroli przełączania.
package pg

import (
	"bytes"
	"slices"
	"strconv"

	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"junkdb/internal/engine"
)

type PG struct {
	Bin, Lib string // katalog programów i ewentualnych bibliotek
	Dir      string // tu leżą data, sock i pg.log
	Node     string // nazwa kopii widoczna dla głównego
	Port     int    // lokalny port główny, którym kopia pobiera zmiany
	Base     string // baza i użytkownik aplikacji
	Sec      engine.Secret
}

func (p *PG) data() string { return filepath.Join(p.Dir, "data") }
func (p *PG) Sock() string { return filepath.Join(p.Dir, "s", ".s.PGSQL.5432") }

func (p *PG) env() []string {
	e := append(os.Environ(), "LC_ALL=C", "PGCONNECT_TIMEOUT=10", "PGPASSWORD="+p.Sec.Super)
	if p.Lib != "" {
		e = append(e, "LD_LIBRARY_PATH="+p.Lib)
	}
	return e
}

func (p *PG) run(ctx context.Context, name string, arg ...string) error {
	c := exec.CommandContext(ctx, filepath.Join(p.Bin, name), arg...)
	c.Env = p.env()
	// Plik zamiast potoku: potok trzymałby proces potomny postgres.
	f, err := os.CreateTemp("", "junk-db")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	c.Stdout, c.Stderr = f, f
	if err := c.Run(); err != nil {
		b, _ := os.ReadFile(f.Name())
		if len(b) > 800 {
			b = b[len(b)-800:]
		}
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(b)))
	}
	return nil
}

func exists(f string) bool { _, err := os.Stat(f); return err == nil }

func (p *PG) HasData() bool   { return exists(filepath.Join(p.data(), "PG_VERSION")) }
func (p *PG) IsStandby() bool { return exists(filepath.Join(p.data(), "standby.signal")) }

func (p *PG) Running() bool {
	return p.run(context.Background(), "pg_ctl", "status", "-D", p.data()) == nil
}

const conf = `
# junk-db: ustawienia stałe
listen_addresses = ''
port = 5432
max_connections = 200
wal_level = replica
wal_log_hints = on
hot_standby = on
hot_standby_feedback = on
max_wal_senders = 16
wal_keep_size = 1GB
wal_sender_timeout = 10s
wal_receiver_timeout = 10s
wal_retrieve_retry_interval = 1s
password_encryption = scram-sha-256
logging_collector = off
jit = off
include 'junkdb.conf'
`

// writeConf zapisuje ustawienia zależne od roli.
func (p *PG) writeConf(sync string) error {
	up := fmt.Sprintf("host=127.0.0.1 port=%d user=junkdb_repl password=%s application_name=%s sslmode=disable connect_timeout=10", p.Port, p.Sec.Repl, p.Node)
	s := fmt.Sprintf("unix_socket_directories = '%s'\nunix_socket_permissions = 0700\nprimary_conninfo = '%s'\nsynchronous_standby_names = '%s'\n",
		filepath.Dir(p.Sock()), up, quoteSync(sync))
	return os.WriteFile(filepath.Join(p.data(), "junkdb.conf"), []byte(s), 0o600)
}

func quoteSync(s string) string {
	if s == "" {
		return ""
	}
	return `"` + s + `"`
}

// Init tworzy nową, pustą bazę i zostawia ją uruchomioną.
func (p *PG) Init(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(p.Sock()), 0o700); err != nil {
		return err
	}
	pw := filepath.Join(p.Dir, "pw")
	if err := os.WriteFile(pw, []byte(p.Sec.Super+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(pw)
	// Wbudowane porządkowanie tekstu: systemowe różni się między wersjami glibc
	// i po cichu psułoby indeksy na kopiach.
	if err := p.run(ctx, "initdb", "-D", p.data(), "-U", "postgres", "--pwfile="+pw, "-A", "scram-sha-256", "-k",
		"--encoding=UTF8", "--locale=C", "--locale-provider=builtin", "--builtin-locale=C.UTF-8"); err != nil {
		return err
	}
	hba := "local all all scram-sha-256\nlocal replication junkdb_repl scram-sha-256\n"
	if err := os.WriteFile(filepath.Join(p.data(), "pg_hba.conf"), []byte(hba), 0o600); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(p.data(), "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(conf)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := p.Start(ctx, ""); err != nil {
		return err
	}
	return p.with(ctx, "postgres", func(c *pgx.Conn) error {
		app := pgx.Identifier{p.Base}.Sanitize()
		for _, q := range []string{ // hasła są szesnastkowe, więc bez cudzysłowów w środku
			"create role junkdb_repl login replication password '" + p.Sec.Repl + "'",
			"create role " + app + " login password '" + p.Sec.App + "'",
			"create database " + app + " owner " + app,
		} {
			if _, err := c.Exec(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *PG) Start(ctx context.Context, sync string) error {
	if err := p.writeConf(sync); err != nil {
		return err
	}
	return p.run(ctx, "pg_ctl", "start", "-D", p.data(), "-l", filepath.Join(p.Dir, "pg.log"), "-w", "-t", "60")
}

// Stop: fast czeka, aż kopie dostaną wszystko; immediate ucina od razu.
func (p *PG) Stop(mode string) error {
	return p.run(context.Background(), "pg_ctl", "stop", "-D", p.data(), "-m", mode, "-w", "-t", "30")
}

func (p *PG) Ping(ctx context.Context) error {
	return p.with(ctx, "postgres", func(c *pgx.Conn) error { return c.Ping(ctx) })
}

// Kill: razem z procesami połączeń, bo dopóki żyją, PostgreSQL nie wstanie ponownie.
func (p *PG) Kill() error {
	b, _ := os.ReadFile(filepath.Join(p.data(), "postmaster.pid"))
	top, _ := strconv.Atoi(strings.SplitN(string(b), "\n", 2)[0])
	// Numer mógł już trafić do innego programu.
	if d, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", top)); top <= 1 || err != nil || d != p.data() {
		return nil
	}
	all := []int{top}
	l, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, f := range l {
		b, _ := os.ReadFile(f)
		// „numer (nazwa) stan rodzic …”; nazwa może mieć w sobie nawias
		if x := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:])); len(x) > 1 && x[1] == strconv.Itoa(top) {
			i, _ := strconv.Atoi(filepath.Base(filepath.Dir(f)))
			all = append(all, i)
		}
	}
	alive := func() bool {
		return slices.ContainsFunc(all, func(i int) bool {
			d, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", i))
			return err == nil && d == p.data()
		})
	}
	return engine.Kill(alive, all...)
}

func (p *PG) Promote(ctx context.Context) error {
	return p.run(ctx, "pg_ctl", "promote", "-D", p.data(), "-w", "-t", "30")
}

func (p *PG) SetSync(ctx context.Context, sync string) error {
	if err := p.writeConf(sync); err != nil {
		return err
	}
	return p.with(ctx, "postgres", func(c *pgx.Conn) error {
		if _, err := c.Exec(ctx, "select pg_reload_conf()"); err != nil {
			return err
		}
		for range 50 { // reload działa z opóźnieniem
			var v string
			if err := c.QueryRow(ctx, "show synchronous_standby_names").Scan(&v); err != nil {
				return err
			}
			if v == quoteSync(sync) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		return errors.New("PostgreSQL nie przyjął zmiany kopii synchronicznej")
	})
}

// Clone pobiera całą bazę obok i podmienia ją dopiero po sukcesie.
func (p *PG) Clone(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(p.Sock()), 0o700); err != nil {
		return err
	}
	n, old := p.data()+".new", p.data()+".old"
	if err := os.RemoveAll(n); err != nil {
		return err
	}
	c := *p
	c.Sec.Super = p.Sec.Repl // PGPASSWORD
	if err := c.run(ctx, "pg_basebackup", "-h", "127.0.0.1", "-p", fmt.Sprint(p.Port), "-U", "junkdb_repl", "-D", n, "-X", "stream", "-c", "fast", "--compress=server-zstd:3"); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(n, "standby.signal"), nil, 0o600); err != nil {
		return err
	}
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if exists(p.data()) {
		if err := os.Rename(p.data(), old); err != nil {
			return err
		}
	}
	if err := os.Rename(n, p.data()); err != nil {
		return err
	}
	return os.RemoveAll(old)
}

// Rewind cofa byłego głównego do miejsca, w którym rozeszły się historie.
func (p *PG) Rewind(ctx context.Context) error {
	src := fmt.Sprintf("host=127.0.0.1 port=%d user=postgres dbname=postgres sslmode=disable", p.Port)
	if err := p.run(ctx, "pg_rewind", "-D", p.data(), "--source-server="+src); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(p.data(), "standby.signal"), nil, 0o600)
}

func (p *PG) with(ctx context.Context, db string, f func(*pgx.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		return err
	}
	cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Database = filepath.Dir(p.Sock()), 5432, "postgres", p.Sec.Super, db
	cfg.Fallbacks = nil
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer c.Close(context.Background())
	return f(c)
}

func (p *PG) Status(ctx context.Context) (s engine.Status, err error) {
	err = p.with(ctx, "postgres", func(c *pgx.Conn) error {
		if err := c.QueryRow(ctx, `select pg_is_in_recovery(),
			(case when pg_is_in_recovery() then greatest(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn()) else pg_current_wal_lsn() end - '0/0')::bigint,
			exists(select 1 from pg_stat_wal_receiver where status='streaming'), trim(both '"' from current_setting('synchronous_standby_names'))`).
			Scan(&s.Standby, &s.LSN, &s.Receiving, &s.Sync); err != nil || s.Standby {
			return err
		}
		r, err := c.Query(ctx, `select application_name, state='streaming', sync_state='sync', coalesce(pg_current_wal_lsn()-flush_lsn, 1e15)::bigint
			from pg_stat_replication where application_name not like 'pg\_%'`)
		if err != nil {
			return err
		}
		s.Replicas, err = pgx.CollectRows(r, pgx.RowToStructByPos[engine.Replica])
		return err
	})
	return
}

func (p *PG) Follow(context.Context, bool) error { return nil } // wybiera główny

// Backup: spójny tar działającej bazy razem z dziennikiem potrzebnym do startu.
func (p *PG) Backup(ctx context.Context, w io.Writer) error {
	c := exec.CommandContext(ctx, filepath.Join(p.Bin, "pg_basebackup"), "-h", filepath.Dir(p.Sock()), "-p", "5432", "-U", "junkdb_repl", "-D", "-", "-F", "tar", "-X", "fetch", "-c", "fast")
	q := *p
	q.Sec.Super = p.Sec.Repl
	c.Env, c.Stdout = q.env(), w
	var e strings.Builder
	c.Stderr = &e
	if err := c.Run(); err != nil {
		return fmt.Errorf("pg_basebackup: %w: %s", err, strings.TrimSpace(e.String()))
	}
	return nil
}

func (p *PG) Restore(ctx context.Context, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(p.Sock()), 0o700); err != nil {
		return err
	}
	n := p.data() + ".new"
	if err := os.RemoveAll(n); err != nil {
		return err
	}
	if err := os.MkdirAll(n, 0o700); err != nil {
		return err
	}
	c := exec.CommandContext(ctx, "tar", "-xf", "-", "-C", n)
	c.Stdin = r
	if o, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("rozpakowanie: %w: %.300s", err, o)
	}
	if !exists(filepath.Join(n, "backup_label")) {
		return errors.New("niepełna kopia zapasowa")
	}
	os.Remove(filepath.Join(n, "standby.signal"))
	return os.Rename(n, p.data())
}
