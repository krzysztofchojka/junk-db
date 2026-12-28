package node

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/hashicorp/yamux"
	_ "github.com/jackc/pgx/v5/stdlib"

	"junkdb/internal/access"
	"junkdb/internal/guard"
	"junkdb/internal/mesh"
	"junkdb/internal/state"
)

func (n *Node) addAccess(db, name string) (string, error) {
	d, ok := n.db(db)
	if !ok {
		return "", errors.New("nie ma takiej bazy")
	}
	if name = strings.TrimSpace(name); name == "" || utf8.RuneCountInString(name) > 40 {
		return "", errors.New("podaj nazwę klucza, do 40 znaków")
	}
	if err := n.all("0.3.0"); err != nil {
		return "", err
	}
	k := access.Key{DB: d.Name, Engine: d.Engine, Port: d.Port, ID: hexed(6), Secret: hexed(24)}
	for _, x := range n.fsm.Get().Nodes {
		if x.Role != "data" || !access.Safe(x.Addr) {
			continue
		}
		if x.ID == d.Primary { // najkrótsza droga na początku
			k.URLs = append([]string{strings.TrimRight(x.Addr, "/")}, k.URLs...)
		} else {
			k.URLs = append(k.URLs, strings.TrimRight(x.Addr, "/"))
		}
	}
	if len(k.URLs) == 0 {
		return "", errors.New("żaden serwer z danymi nie ma adresu https://")
	}
	return k.String(), n.apply(state.Cmd{Op: "access", Access: &state.Access{ID: k.ID, Name: name, DB: d.Name, DBID: d.ID, Hash: state.Hash(k.Secret), Created: time.Now()}})
}

// key sprawdza klucz dostępu z nagłówka.
func (p *panel) key(r *http.Request) (string, state.DB, error) {
	if !safe(r) {
		return "", state.DB{}, httpErr{403, "Łącz się przez https://. Tędy klucz poszedłby otwartym tekstem."}
	}
	id, sec, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	s := p.n.fsm.Get()
	a, ok := s.Access[id]
	if !ok || subtle.ConstantTimeCompare([]byte(a.Hash), []byte(state.Hash(sec))) != 1 {
		// Bez hamulca: sekretu nie da się zgadnąć, a jeden usunięty klucz
		// blokowałby inne aplikacje spod tego samego adresu.
		return "", state.DB{}, httpErr{401, "Nieprawidłowy albo usunięty klucz dostępu."}
	}
	d, ok := s.DBs[a.DB]
	if !ok || d.ID != a.DBID {
		return "", d, httpErr{404, "Tej bazy już nie ma."}
	}
	return id, d, nil
}

func fail(w http.ResponseWriter, err error) {
	code, m := 400, map[string]any{"error": err.Error()}
	var e httpErr
	var wt guard.Wait
	switch {
	case errors.As(err, &wt):
		code, m["wait"] = 429, wt.Seconds()
	case errors.As(err, &e):
		code = e.code
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(m)
}

// tunnel: wiele połączeń z bazą w jednym połączeniu HTTPS. Pierwszy bajt
// każdego mówi, czy chodzi o port główny (0), czy o odczyt (1).
func (p *panel) tunnel(w http.ResponseWriter, r *http.Request) {
	id, d, err := p.key(r)
	if err != nil {
		fail(w, err)
		return
	}
	c := mesh.Upgrade(w, r)
	if c == nil {
		return
	}
	s, err := yamux.Server(c, mesh.MuxConf())
	if err != nil {
		c.Close()
		return
	}
	defer s.Close()
	log.Printf("dostęp: klucz %s połączony z %s", id, d.Name)
	go func() { // usunięty klucz traci też trwające połączenia
		for !s.IsClosed() {
			time.Sleep(2 * time.Second)
			if x, ok := p.n.fsm.Get().Access[id]; !ok || x.DBID != d.ID {
				s.Close()
			}
		}
	}()
	slots := make(chan struct{}, 300)
	for {
		c, err := s.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		go func() {
			defer func() { c.Close(); <-slots }()
			b := make([]byte, 1)
			c.SetReadDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.ReadFull(c, b); err != nil {
				return
			}
			c.SetReadDeadline(time.Time{})
			p.n.mu.Lock()
			x := p.n.runs[d.Name]
			p.n.mu.Unlock()
			if x != nil && x.id == d.ID {
				x.client(c, b[0] == 1)
			}
		}()
	}
}

// --- API SQL, dla hostingów, na których nie można uruchomić programu ---

const (
	sqlTime = 25 * time.Second
	sqlRows = 10000
	sqlSize = 8 << 20
)

type sqlQuery struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params"`
}

type sqlResult struct {
	Columns  []string `json:"columns,omitempty"`
	Rows     [][]any  `json:"rows,omitempty"`
	Affected int64    `json:"affected"`
	InsertID int64    `json:"insert_id,omitempty"`
}

func (p *panel) sql(w http.ResponseWriter, r *http.Request) {
	_, d, err := p.key(r)
	if err != nil {
		fail(w, err)
		return
	}
	if d.Engine == "mongodb" {
		fail(w, bad("To baza MongoDB, a to API rozumie tylko SQL. Połącz się programem junk-db-connect albo przez publiczny port."))
		return
	}
	var in struct {
		Queries []sqlQuery `json:"queries"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, sqlSize))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil || len(in.Queries) == 0 || len(in.Queries) > 1000 {
		fail(w, bad("Wyślij {\"queries\":[{\"sql\":\"…\",\"params\":[…]}]}, od 1 do 1000 zapytań."))
		return
	}
	db, err := p.dbFor(d)
	if err != nil {
		fail(w, err)
		return
	}
	ctx, stop := context.WithTimeout(r.Context(), sqlTime)
	defer stop()
	out, err := runSQL(ctx, db, d.Engine, in.Queries)
	if err != nil {
		if ctx.Err() != nil {
			err = httpErr{408, "Zapytanie trwało zbyt długo albo zostało przerwane."}
		}
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"results": out})
}

func (p *panel) dbFor(d state.DB) (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := d.Folder()
	if x := p.pool[k]; x != nil {
		return x, nil
	}
	s, err := unseal(p.n.cfg.DataKey, d.Name, d.Secret)
	if err != nil {
		return nil, err
	}
	at := net.JoinHostPort("127.0.0.1", strconv.Itoa(d.Port+p.n.cfg.Shift))
	drv, dsn := "pgx", (&url.URL{Scheme: "postgresql", User: url.UserPassword(d.User(), s.App), Host: at, Path: "/" + d.User(), RawQuery: "sslmode=disable"}).String()
	if d.Engine == "mariadb" {
		c := mysql.NewConfig()
		c.User, c.Passwd, c.Net, c.Addr, c.DBName = d.User(), s.App, "tcp", at, d.User()
		drv, dsn = "mysql", c.FormatDSN()
	}
	x, err := sql.Open(drv, dsn)
	if err != nil {
		return nil, err
	}
	x.SetMaxOpenConns(10)
	x.SetMaxIdleConns(3)
	x.SetConnMaxIdleTime(time.Minute)
	x.SetConnMaxLifetime(10 * time.Minute)
	p.pool[k] = x
	return x, nil
}

type runner interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func runSQL(ctx context.Context, db *sql.DB, eng string, qs []sqlQuery) ([]sqlResult, error) {
	var out []sqlResult
	var x runner = db
	if len(qs) > 1 { // wszystkie albo żadne
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		x = tx
	}
	left := sqlSize
	for i, q := range qs {
		r, err := one(ctx, x, eng, q, &left)
		if err != nil {
			return nil, fmt.Errorf("zapytanie %d: %w", i+1, err)
		}
		out = append(out, r)
	}
	if tx, ok := x.(*sql.Tx); ok {
		return out, tx.Commit()
	}
	return out, nil
}

func one(ctx context.Context, x runner, eng string, q sqlQuery, left *int) (r sqlResult, err error) {
	f := strings.Fields(strings.ToLower(bare(q.SQL)))
	if len(f) == 0 {
		return r, errors.New("puste zapytanie")
	}
	switch strings.TrimRight(f[0], ";") {
	// Połączenia są wspólne, więc stan ustawiony tutaj trafiłby do cudzych zapytań.
	case "begin", "start", "commit", "end", "rollback", "abort", "savepoint", "set", "reset", "use", "lock", "unlock", "prepare", "listen", "xa":
		return r, errors.New("tego polecenia nie ma w API; zapytania wysłane razem są jedną transakcją")
	}
	for i, v := range q.Params {
		switch v := v.(type) {
		case json.Number:
			if n, err := v.Int64(); err == nil {
				q.Params[i] = n
			} else if n, err := v.Float64(); err == nil {
				q.Params[i] = n
			}
		case map[string]any: // {"base64":"…"} = bajty
			s, _ := v["base64"].(string)
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil || len(v) != 1 {
				return r, errors.New("parametr musi być liczbą, tekstem, true/false, null albo {\"base64\":\"…\"}")
			}
			q.Params[i] = b
		case []any:
			return r, errors.New("parametr nie może być tablicą")
		}
	}
	reads := map[string]bool{"select": true, "with": true, "show": true, "explain": true, "values": true, "table": true, "describe": true, "desc": true}[f[0]] || strings.HasPrefix(f[0], "(")
	for _, w := range f {
		reads = reads || w == "returning"
	}
	if !reads {
		s, err := x.ExecContext(ctx, q.SQL, q.Params...)
		if err != nil {
			return r, err
		}
		r.Affected, _ = s.RowsAffected()
		if eng == "mariadb" {
			r.InsertID, _ = s.LastInsertId()
		}
		return r, nil
	}
	rows, err := x.QueryContext(ctx, q.SQL, q.Params...)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	if r.Columns, err = rows.Columns(); err != nil {
		return r, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return r, err
	}
	r.Rows = [][]any{}
	for rows.Next() {
		row, ptr := make([]any, len(types)), make([]any, len(types))
		for i := range row {
			ptr[i] = &row[i]
		}
		if err := rows.Scan(ptr...); err != nil {
			return r, err
		}
		for i, v := range row {
			row[i] = plain(v, types[i].DatabaseTypeName())
			if s, ok := row[i].(string); ok {
				*left -= len(s)
			}
			*left -= 8
		}
		if r.Rows = append(r.Rows, row); len(r.Rows) > sqlRows || *left < 0 {
			return r, fmt.Errorf("wynik jest za duży (najwyżej %d wierszy i %d MB); użyj LIMIT", sqlRows, sqlSize>>20)
		}
	}
	r.Affected = int64(len(r.Rows))
	return r, rows.Err()
}

// bare pomija komentarze na początku, żeby rozpoznać rodzaj zapytania.
func bare(s string) string {
	for {
		s = strings.TrimSpace(s)
		end, ok := "\n", strings.HasPrefix(s, "--") || strings.HasPrefix(s, "#")
		if strings.HasPrefix(s, "/*") && !strings.HasPrefix(s, "/*!") {
			end, ok = "*/", true
		}
		if !ok {
			return s
		}
		_, s, _ = strings.Cut(s, end)
	}
}

func plain(v any, t string) any {
	switch v := v.(type) {
	case time.Time:
		return v.Format(time.RFC3339Nano)
	case []byte:
		s := string(v)
		switch {
		case strings.Contains(t, "INT") || t == "YEAR": // MariaDB bez parametrów zwraca liczby tekstem
			return json.Number(s)
		case t == "FLOAT" || t == "DOUBLE" || t == "UNSIGNED BIGINT":
			return json.Number(s)
		case t == "BYTEA" || strings.Contains(t, "BLOB") || strings.Contains(t, "BINARY") || !utf8.ValidString(s):
			return map[string]string{"base64": base64.StdEncoding.EncodeToString(v)}
		}
		return s
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) { // JSON ich nie zna
			return fmt.Sprint(v)
		}
	case float32:
		return plain(float64(v), t)
	case string, bool, int64, uint64, nil:
	default:
		return fmt.Sprint(v)
	}
	return v
}
