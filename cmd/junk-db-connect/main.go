// junk-db-connect daje aplikacji spoza sieci lokalny port bazy junk-db.
// Wszystko idzie szyfrowanym połączeniem przez 443, a po awarii serwera
// program sam przechodzi na następny.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"

	"junkdb/internal/access"
	"junkdb/internal/mesh"
)

var version = "dev"

const usage = `junk-db-connect [-port N] [-bind 127.0.0.1] [-file PLIK]

Klucz dostępu (jdbc1.…) podaj w zmiennej JDB_KEY albo w pliku.
Aplikacja łączy się z 127.0.0.1:PORT (zapis i odczyt) albo PORT+1 (odczyt z najbliższej kopii).
`

type client struct {
	key  access.Key
	mu   sync.Mutex
	urls []string
	s    *yamux.Session
	up   chan struct{} // zamknięty, gdy jest połączenie
}

func main() {
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	port := flag.Int("port", 0, "")
	bind := flag.String("bind", "127.0.0.1", "")
	file := flag.String("file", "", "")
	flag.Parse()
	if flag.Arg(0) == "version" {
		fmt.Println(version)
		return
	}
	if err := run(*port, *bind, *file); err != nil {
		fmt.Fprintln(os.Stderr, "Błąd:", err)
		os.Exit(1)
	}
}

func run(port int, bind, file string) error {
	raw := os.Getenv("JDB_KEY")
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	if raw == "" {
		return errors.New("brak klucza\n\n" + usage)
	}
	k, err := access.Parse(raw)
	if err != nil {
		return err
	}
	if port == 0 {
		port = k.Port
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &client{key: k, urls: k.URLs, up: make(chan struct{})}
	for i := range 2 {
		l, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(port+i)))
		if err != nil {
			return fmt.Errorf("%w (inny port: -port)", err)
		}
		go c.serve(ctx, l, byte(i))
	}
	log.Printf("baza %s: zapis %s:%d, odczyt %s:%d", k.DB, bind, port, bind, port+1)
	c.keep(ctx)
	return nil
}

// keep trzyma jedno połączenie z najszybszym działającym serwerem.
func (c *client) keep(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		s, from, err := c.connect(ctx)
		if err != nil {
			log.Printf("brak połączenia: %v", err)
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
			wait = min(wait*2, 15*time.Second)
			continue
		}
		wait = time.Second
		log.Printf("połączono przez %s", from)
		go c.learn(ctx, from)
		c.mu.Lock()
		c.s = s
		close(c.up)
		c.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-s.CloseChan():
			log.Printf("połączenie przez %s zerwane", from)
		}
		c.mu.Lock()
		c.s, c.up = nil, make(chan struct{})
		c.mu.Unlock()
		s.Close()
	}
}

func (c *client) connect(ctx context.Context) (*yamux.Session, string, error) {
	c.mu.Lock()
	l := slices.Clone(c.urls)
	c.mu.Unlock()
	var last, refused error
	for _, u := range sorted(ctx, l) {
		t, stop := context.WithTimeout(ctx, 10*time.Second)
		n, err := mesh.DialHTTP(t, u, "/-/connect", c.key.Auth())
		stop()
		if err == nil {
			var s *yamux.Session
			if s, err = yamux.Client(n, mesh.MuxConf()); err == nil {
				if _, err = s.Ping(); err == nil {
					return s, u, nil
				}
				s.Close()
			}
			n.Close()
		}
		if strings.Contains(err.Error(), "401") {
			refused = errors.New("serwer odrzucił klucz; mógł zostać usunięty")
		}
		last = err
	}
	if refused != nil {
		return nil, "", refused
	}
	if last == nil {
		last = errors.New("żaden serwer nie odpowiada")
	}
	return nil, "", last
}

var web = &http.Client{Timeout: 5 * time.Second}

// sorted mierzy serwery i układa działające od najszybszego.
func sorted(ctx context.Context, l []string) []string {
	type res struct {
		u string
		d time.Duration
	}
	ch := make(chan res, len(l))
	for _, u := range l {
		go func() {
			d := time.Duration(-1)
			for range 2 { // pierwsze zapytanie zestawia połączenie
				at := time.Now()
				r, err := http.NewRequestWithContext(ctx, "GET", u+"/-/ping", nil)
				if err != nil {
					d = -1
					break
				}
				a, err := web.Do(r)
				if err != nil {
					d = -1
					break
				}
				io.Copy(io.Discard, io.LimitReader(a.Body, 4096))
				a.Body.Close()
				if a.StatusCode != 200 {
					d = -1
					break
				}
				d = time.Since(at)
			}
			ch <- res{u, d}
		}()
	}
	var ok []res
	var late <-chan time.Time
wait:
	for range l {
		select {
		case r := <-ch:
			if r.d >= 0 {
				if ok = append(ok, r); late == nil { // na resztę czekamy już krótko
					late = time.After(500 * time.Millisecond)
				}
			}
		case <-late:
			break wait
		}
	}
	slices.SortFunc(ok, func(a, b res) int { return int(a.d - b.d) })
	var o []string
	for _, r := range ok {
		o = append(o, r.u)
	}
	for _, u := range l { // wolniejsze i niedziałające na koniec, na wszelki wypadek
		if !slices.Contains(o, u) {
			o = append(o, u)
		}
	}
	return o
}

// learn dopisuje serwery dodane po utworzeniu klucza, ale tylko spod domen
// już znanych z klucza: dostaną nasz sekret.
func (c *client) learn(ctx context.Context, from string) {
	r, err := http.NewRequestWithContext(ctx, "GET", from+"/-/v1/nodes", nil)
	if err != nil {
		return
	}
	a, err := web.Do(r)
	if err != nil {
		return
	}
	defer a.Body.Close()
	var d struct {
		Nodes []struct {
			URL string `json:"url"`
		} `json:"nodes"`
	}
	if json.NewDecoder(io.LimitReader(a.Body, 1<<20)).Decode(&d) != nil {
		return
	}
	parent := func(s string) string {
		u, _ := url.Parse(s)
		if u == nil {
			return ""
		}
		_, p, _ := strings.Cut(u.Hostname(), ".")
		return p
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range d.Nodes {
		p := parent(n.URL)
		if strings.HasPrefix(n.URL, "https://") && strings.Contains(p, ".") && p == parent(c.key.URLs[0]) && !slices.Contains(c.urls, n.URL) {
			c.urls = append(c.urls, n.URL)
		}
	}
}

func (c *client) serve(ctx context.Context, l net.Listener, kind byte) {
	go func() { <-ctx.Done(); l.Close() }()
	for {
		a, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			if b := c.stream(ctx, kind); b != nil {
				mesh.Pipe(a, b)
			} else {
				a.Close()
			}
		}()
	}
}

// stream czeka chwilę na połączenie, zamiast od razu odmawiać aplikacji.
func (c *client) stream(ctx context.Context, kind byte) net.Conn {
	end := time.After(20 * time.Second)
	for {
		c.mu.Lock()
		s, up := c.s, c.up
		c.mu.Unlock()
		if s != nil {
			if b, err := s.Open(); err == nil {
				if _, err = b.Write([]byte{kind}); err == nil {
					return b
				}
				b.Close()
			}
			time.Sleep(200 * time.Millisecond) // zerwane, zaraz będzie nowe
		}
		select {
		case <-up:
			if s != nil {
				select {
				case <-end:
					return nil
				default:
				}
			}
		case <-end:
			return nil
		case <-ctx.Done():
			return nil
		}
	}
}
