// Package maria steruje jednym procesem MariaDB. Tak jak w PostgreSQL, serwer
// słucha tylko na prywatnym gnieździe.
package maria

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"

	"junkdb/internal/engine"
)

type Maria struct {
	Root string // katalog z usr/ (własna kopia MariaDB)
	Dir  string
	Base string // baza i użytkownik aplikacji
	Node string
	Port int
	Sec  engine.Secret
	// Fetch otwiera strumień z kopią od głównego.
	Fetch func() (io.ReadCloser, error)
}

func (m *Maria) data() string    { return filepath.Join(m.Dir, "data") }
func (m *Maria) Sock() string    { return filepath.Join(m.Dir, "s", "m") }
func (m *Maria) pidFile() string { return filepath.Join(m.Dir, "pid") }
func (m *Maria) mark() string    { return filepath.Join(m.data(), "junkdb.primary") }
func (m *Maria) conf() string    { return filepath.Join(m.Dir, "my.cnf") }

func exists(f string) bool { _, err := os.Stat(f); return err == nil }

func (m *Maria) HasData() bool   { return exists(filepath.Join(m.data(), "mysql")) }
func (m *Maria) IsStandby() bool { return !exists(m.mark()) }

func (m *Maria) pid() int {
	b, _ := os.ReadFile(m.pidFile())
	p, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if p <= 0 {
		return 0
	}
	// Numer mógł już trafić do innego programu; mariadbd pracuje w swoim katalogu danych.
	if d, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", p)); err != nil || d != m.data() {
		return 0
	}
	return p
}

func (m *Maria) Running() bool { return m.pid() != 0 }

func (m *Maria) cmd(ctx context.Context, name string, arg ...string) *exec.Cmd {
	for _, d := range []string{"usr/sbin", "usr/bin"} {
		if p := filepath.Join(m.Root, d, name); exists(p) {
			name = p
			break
		}
	}
	c := exec.CommandContext(ctx, name, arg...)
	libs, _ := filepath.Glob(filepath.Join(m.Root, "usr/lib/*-linux-gnu"))
	c.Env = append(os.Environ(), "LC_ALL=C", "LD_LIBRARY_PATH="+strings.Join(libs, ":"),
		"PATH="+filepath.Join(m.Root, "usr/bin")+":"+filepath.Join(m.Root, "usr/sbin")+":"+os.Getenv("PATH"))
	return c
}

func (m *Maria) run(c *exec.Cmd) error {
	f, err := os.CreateTemp("", "junk-db")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if c.Stdout == nil {
		c.Stdout = f
	}
	c.Stderr = f
	if err := c.Run(); err != nil {
		b, _ := os.ReadFile(f.Name())
		return fmt.Errorf("%s: %w: %s", filepath.Base(c.Path), err, strings.TrimSpace(string(b[max(0, len(b)-800):])))
	}
	return nil
}

func (m *Maria) serverID() uint32 {
	h := sha256.Sum256([]byte(m.Node))
	return binary.BigEndian.Uint32(h[:]) | 1
}

func (m *Maria) writeConf(wait bool) error {
	if err := os.MkdirAll(filepath.Dir(m.Sock()), 0o700); err != nil {
		return err
	}
	ro, semi := "0", "0"
	if m.IsStandby() {
		ro = "1"
	} else if wait {
		semi = "1"
	}
	return os.WriteFile(m.conf(), []byte(fmt.Sprintf(`[client]
socket=%[2]s
[mariadbd]
datadir=%[1]s
socket=%[2]s
pid-file=%[3]s
basedir=%[4]s/usr
plugin-dir=%[4]s/usr/lib/mysql/plugin
lc-messages-dir=%[4]s/usr/share/mysql
skip-networking
log-error=%[5]s
tmpdir=%[6]s
server-id=%[7]d
character-set-server=utf8mb4
max-connections=200
max-allowed-packet=64M
innodb-buffer-pool-size=128M
performance-schema=off
log-bin=binlog
relay-log=relay
log-slave-updates=1
binlog-format=ROW
binlog-expire-logs-seconds=604800
gtid-strict-mode=1
sync-binlog=1
innodb-flush-log-at-trx-commit=1
sync-relay-log=1
skip-slave-start=1
slave-net-timeout=8
slave-parallel-threads=2
rpl-semi-sync-master-wait-point=AFTER_SYNC
rpl-semi-sync-master-wait-no-slave=1
rpl-semi-sync-master-timeout=4000000000
rpl-semi-sync-master-enabled=%[8]s
rpl-semi-sync-slave-enabled=0
read-only=%[9]s
`, m.data(), m.Sock(), m.pidFile(), m.Root, filepath.Join(m.Dir, "maria.log"), filepath.Join(m.Dir, "tmp"), m.serverID(), semi, ro)), 0o600)
}

func (m *Maria) Init(ctx context.Context) error {
	if err := os.MkdirAll(m.data(), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(m.Dir, "tmp"), 0o700); err != nil {
		return err
	}
	if err := m.writeConf(false); err != nil {
		return err
	}
	if err := m.run(m.cmd(ctx, "mariadb-install-db", "--defaults-file="+m.conf(), "--basedir="+m.Root+"/usr", "--datadir="+m.data(),
		"--auth-root-authentication-method=normal", "--skip-test-db", "--skip-name-resolve")); err != nil {
		return err
	}
	if err := os.WriteFile(m.mark(), nil, 0o600); err != nil {
		return err
	}
	pw := m.Sec.Super
	m.Sec.Super = "" // świeży root nie ma hasła
	err := m.Start(ctx, "")
	if err == nil {
		err = m.with(ctx, func(c *sql.Conn) error {
			b := "`" + m.Base + "`"
			for _, q := range []string{
				"delete from mysql.global_priv where User='' or (User='root' and Host<>'localhost')",
				"flush privileges",
				"create user junkdb_repl@localhost identified by '" + m.Sec.Repl + "'",
				"grant replication slave on *.* to junkdb_repl@localhost",
				"create database " + b,
				"create user " + b + "@localhost identified by '" + m.Sec.App + "'",
				"grant all on " + b + ".* to " + b + "@localhost",
				"alter user root@localhost identified by '" + pw + "'",
			} {
				if _, err := c.ExecContext(ctx, q); err != nil {
					return fmt.Errorf("%.40s: %w", q, err)
				}
			}
			return nil
		})
	}
	m.Sec.Super = pw
	if err != nil && m.Running() {
		m.Stop("immediate")
	}
	return err
}

func (m *Maria) Start(ctx context.Context, sync string) error {
	if err := os.MkdirAll(filepath.Join(m.Dir, "tmp"), 0o700); err != nil {
		return err
	}
	if err := m.writeConf(sync != ""); err != nil {
		return err
	}
	os.Remove(m.pidFile())
	c := m.cmd(context.Background(), "mariadbd", "--defaults-file="+m.conf())
	c.Dir = m.data()
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	dead := make(chan error, 1)
	go func() { dead <- c.Wait() }()
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); {
		select {
		case err := <-dead:
			b, _ := os.ReadFile(filepath.Join(m.Dir, "maria.log"))
			return fmt.Errorf("mariadbd: %v: %s", err, b[max(0, len(b)-600):])
		case <-time.After(200 * time.Millisecond):
		}
		if m.Running() && m.with(ctx, func(*sql.Conn) error { return nil }) == nil {
			if m.IsStandby() {
				return m.follow(ctx)
			}
			return nil
		}
	}
	c.Process.Kill()
	return errors.New("mariadbd nie wstał w 90 s")
}

// repoint: port replikacji jest inny po każdym starcie junk-db.
func (m *Maria) repoint(ctx context.Context, c *sql.Conn, s map[string]string) error {
	if s == nil || s["Master_Port"] == strconv.Itoa(m.Port) {
		return nil
	}
	for _, q := range []string{"stop slave", fmt.Sprintf("change master to master_port=%d", m.Port), "start slave"} {
		if _, err := c.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// follow podłącza kopię do lokalnego portu, który zawsze prowadzi do głównego.
func (m *Maria) follow(ctx context.Context) error {
	return m.with(ctx, func(c *sql.Conn) error {
		s, err := row(ctx, c, "show slave status")
		if err != nil {
			return err
		}
		if s == nil {
			// Po planowanym oddaniu roli ostatnie zmiany są nasze własne.
			pos := "@@global.gtid_current_pos"
			f := filepath.Join(m.Dir, "gtid")
			if b, err := os.ReadFile(f); err == nil { // świeżo pobrana kopia
				pos = "'" + string(b) + "'"
			}
			for _, q := range []string{
				"set global gtid_slave_pos=" + pos,
				fmt.Sprintf("change master to master_host='127.0.0.1', master_port=%d, master_user='junkdb_repl', master_password='%s', master_connect_retry=1, master_ssl=0, master_use_gtid=slave_pos", m.Port, m.Sec.Repl),
			} {
				if _, err := c.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			os.Remove(f)
		} else if err := m.repoint(ctx, c, s); err != nil {
			return err
		}
		_, err = c.ExecContext(ctx, "start slave")
		return err
	})
}

func (m *Maria) Stop(mode string) error {
	p := m.pid()
	if p == 0 {
		return nil
	}
	sig, d := syscall.SIGTERM, 40*time.Second
	if mode == "immediate" {
		sig, d = syscall.SIGKILL, 10*time.Second
	}
	syscall.Kill(p, sig)
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if m.pid() == 0 {
			return nil
		}
	}
	return errors.New("mariadbd nie chce się zatrzymać")
}

func (m *Maria) Ping(ctx context.Context) error {
	return m.with(ctx, func(c *sql.Conn) error {
		var x int
		return c.QueryRowContext(ctx, "select 1").Scan(&x)
	})
}

func (m *Maria) Kill() error { return engine.Kill(m.Running, m.pid()) }

// Promote najpierw wykonuje wszystko, co kopia już odebrała i potwierdziła.
func (m *Maria) Promote(ctx context.Context) error {
	return m.with(ctx, func(c *sql.Conn) error {
		if _, err := c.ExecContext(ctx, "stop slave io_thread"); err != nil {
			return err
		}
		s, err := row(ctx, c, "show slave status")
		if err != nil {
			return err
		}
		if s != nil {
			if s["Slave_SQL_Running"] != "Yes" {
				if _, err := c.ExecContext(ctx, "start slave sql_thread"); err != nil {
					return err
				}
			}
			var r sql.NullInt64
			if pos := s["Gtid_IO_Pos"]; pos != "" {
				if err := c.QueryRowContext(ctx, "select master_gtid_wait(?, 25)", pos).Scan(&r); err != nil {
					return err
				}
				if r.Int64 != 0 {
					return errors.New("kopia jeszcze nadrabia odebrane zmiany")
				}
			}
		}
		// Znacznik przed otwarciem zapisu: po awarii w tym miejscu dane nie udają już kopii.
		if err := os.WriteFile(m.mark(), nil, 0o600); err != nil {
			return err
		}
		for _, q := range []string{"stop slave", "reset slave all", "set global rpl_semi_sync_slave_enabled=0", "set global rpl_semi_sync_master_enabled=0", "set global read_only=0",
			// Świeża albo odtworzona baza ma pusty dziennik, więc bez choć jednego
			// wpisu nowe kopie nie znałyby swojej pozycji.
			touch} {
			if _, err := c.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

const touch = "grant replication slave on *.* to junkdb_repl@localhost" // niczego nie zmienia

func (m *Maria) Touch(ctx context.Context) error {
	return m.with(ctx, func(c *sql.Conn) error { _, err := c.ExecContext(ctx, touch); return err })
}

// Demote: czyste oddanie roli, gdy kopia ma już wszystko.
func (m *Maria) Demote() error { return os.Remove(m.mark()) }

// ReadOnly wstrzymuje zapisy przed planowanym przełączeniem.
func (m *Maria) ReadOnly(ctx context.Context, on bool) error {
	return m.with(ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, "set global read_only=?", on)
		return err
	})
}

func (m *Maria) SetSync(ctx context.Context, sync string) error {
	if err := m.writeConf(sync != ""); err != nil {
		return err
	}
	return m.with(ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, "set global rpl_semi_sync_master_enabled=?", sync != "")
		return err
	})
}

func (m *Maria) Follow(ctx context.Context, semi bool) error {
	return m.with(ctx, func(c *sql.Conn) error {
		s, err := row(ctx, c, "show slave status")
		if err == nil {
			err = m.repoint(ctx, c, s)
		}
		if err != nil {
			return err
		}
		var on bool
		if err := c.QueryRowContext(ctx, "select @@global.rpl_semi_sync_slave_enabled").Scan(&on); err != nil || on == semi {
			return err
		}
		if _, err := c.ExecContext(ctx, "set global rpl_semi_sync_slave_enabled=?", semi); err != nil {
			return err
		}
		for _, q := range []string{"stop slave io_thread", "start slave io_thread"} { // działa od nowego połączenia
			if _, err := c.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

// Rewind: MariaDB nie umie bezpiecznie cofnąć historii, więc zawsze pełna kopia.
func (m *Maria) Rewind(context.Context) error { return errors.New("MariaDB pobiera całość") }

func (m *Maria) with(ctx context.Context, f func(*sql.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	k := mysql.NewConfig()
	k.Net, k.Addr, k.User, k.Passwd = "unix", m.Sock(), "root", m.Sec.Super
	k.Timeout, k.InterpolateParams = 5*time.Second, true
	k.Logger = &mysql.NopLogger{}
	d, err := sql.Open("mysql", k.FormatDSN())
	if err != nil {
		return err
	}
	defer d.Close()
	c, err := d.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return f(c)
}

// row zwraca pierwszy wiersz jako mapę albo nil.
func row(ctx context.Context, c *sql.Conn, q string) (map[string]string, error) {
	r, err := c.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cols, err := r.Columns()
	if err != nil || !r.Next() {
		return nil, errors.Join(err, r.Err())
	}
	v, p := make([]sql.RawBytes, len(cols)), make([]any, len(cols))
	for i := range v {
		p[i] = &v[i]
	}
	if err := r.Scan(p...); err != nil {
		return nil, err
	}
	o := map[string]string{}
	for i, k := range cols {
		o[k] = string(v[i])
	}
	return o, nil
}

// seq: numer ostatniej zmiany z pozycji GTID „domena-serwer-numer” (używamy jednej domeny).
func seq(g string) int64 {
	var n int64
	for _, x := range strings.Split(g, ",") {
		if i := strings.LastIndexByte(x, '-'); i >= 0 {
			v, _ := strconv.ParseInt(x[i+1:], 10, 64)
			n = max(n, v)
		}
	}
	return n
}

func (m *Maria) Status(ctx context.Context) (s engine.Status, err error) {
	s.Standby = m.IsStandby()
	err = m.with(ctx, func(c *sql.Conn) error {
		if s.Standby {
			r, err := row(ctx, c, "show slave status")
			if err != nil {
				return err
			}
			if r == nil {
				return errors.New("replikacja nie jest ustawiona")
			}
			s.Receiving = r["Slave_IO_Running"] == "Yes" && r["Slave_SQL_Running"] == "Yes"
			s.LSN = seq(r["Gtid_IO_Pos"])
			v, err := row(ctx, c, "show global status like 'Rpl_semi_sync_slave_status'")
			s.Semi = v["Value"] == "ON"
			return err
		}
		var pos string
		if err := c.QueryRowContext(ctx, "select @@global.gtid_binlog_pos, @@global.rpl_semi_sync_master_enabled").Scan(&pos, &s.Semi); err != nil {
			return err
		}
		s.LSN = seq(pos)
		v, err := row(ctx, c, "show global status like 'Rpl_semi_sync_master_clients'")
		s.Clients, _ = strconv.Atoi(v["Value"])
		return err
	})
	return
}

// Backup: strumień xbstream działającej bazy, bez zatrzymywania zapisów.
func (m *Maria) Backup(ctx context.Context, w io.Writer) error {
	t, err := os.MkdirTemp(filepath.Join(m.Dir, "tmp"), "b")
	if err != nil {
		return err
	}
	defer os.RemoveAll(t)
	sec := filepath.Join(t, "c") // hasło w pliku, nie na liście procesów
	if err := os.WriteFile(sec, []byte("[mariadb-backup]\nuser=root\npassword="+m.Sec.Super+"\nsocket="+m.Sock()+"\ndatadir="+m.data()+"\n"), 0o600); err != nil {
		return err
	}
	c := m.cmd(ctx, "mariadb-backup", "--defaults-file="+sec, "--backup", "--stream=xbstream", "--target-dir="+t)
	c.Stdout = w
	return m.run(c)
}

var gtidLine = regexp.MustCompile(`\d+-\d+-\d+(,\d+-\d+-\d+)*\s*$`)

// unpack rozpakowuje strumień do data.new i przygotowuje go do startu.
func (m *Maria) unpack(ctx context.Context, r io.Reader) (gtid string, err error) {
	n := m.data() + ".new"
	if err = os.RemoveAll(n); err != nil {
		return
	}
	if err = os.MkdirAll(n, 0o700); err != nil {
		return
	}
	c := m.cmd(ctx, "mbstream", "-x", "-C", n)
	c.Stdin = r
	if err = m.run(c); err != nil {
		return
	}
	info := func() []byte {
		for _, f := range []string{"mariadb_backup_binlog_info", "xtrabackup_binlog_info"} {
			if b, e := os.ReadFile(filepath.Join(n, f)); e == nil {
				return b
			}
		}
		return nil
	}()
	if info == nil { // ten plik powstaje na końcu, więc jego brak to ucięty strumień
		return "", errors.New("niepełna kopia: strumień urwał się przed końcem")
	}
	gtid = strings.TrimSpace(string(gtidLine.Find(info)))
	return gtid, m.run(m.cmd(ctx, "mariadb-backup", "--prepare", "--target-dir="+n))
}

func (m *Maria) swap() error {
	old := m.data() + ".old"
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if exists(m.data()) {
		if err := os.Rename(m.data(), old); err != nil {
			return err
		}
	}
	if err := os.Rename(m.data()+".new", m.data()); err != nil {
		return err
	}
	return os.RemoveAll(old)
}

func (m *Maria) Clone(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Join(m.Dir, "tmp"), 0o700); err != nil {
		return err
	}
	r, err := m.Fetch()
	if err != nil {
		return err
	}
	defer r.Close()
	gtid, err := m.unpack(ctx, r)
	if err != nil {
		return err
	}
	if gtid == "" {
		return errors.New("kopia nie ma pozycji replikacji")
	}
	if err := m.swap(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(m.Dir, "gtid"), []byte(gtid), 0o600)
}

func (m *Maria) Restore(ctx context.Context, r io.Reader) error {
	if err := os.MkdirAll(filepath.Join(m.Dir, "tmp"), 0o700); err != nil {
		return err
	}
	if _, err := m.unpack(ctx, r); err != nil {
		return err
	}
	if err := m.swap(); err != nil {
		return err
	}
	return os.WriteFile(m.mark(), nil, 0o600)
}
