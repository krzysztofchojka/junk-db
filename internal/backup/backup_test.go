package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCrypt(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	for _, n := range []int{0, 1, chunk - 1, chunk, chunk + 1, 3 * chunk, 3*chunk + 7} {
		in := make([]byte, n)
		rand.Read(in)
		var b bytes.Buffer
		if err := Encrypt(&b, bytes.NewReader(in), key, "a/1"); err != nil {
			t.Fatal(err)
		}
		open := func(b []byte, name string) ([]byte, error) {
			r, err := Decrypt(bytes.NewReader(b), key, name)
			if err != nil {
				return nil, err
			}
			return io.ReadAll(r)
		}
		if out, err := open(b.Bytes(), "a/1"); err != nil || !bytes.Equal(in, out) {
			t.Fatalf("%d: %v", n, err)
		}
		if _, err := open(b.Bytes(), "a/2"); err == nil {
			t.Fatalf("%d: przyjęto kopię pod inną nazwą", n)
		}
		for _, cut := range []int{1, 16, 17, chunk + 16} { // także równo na granicy kawałka
			if l := b.Len() - cut; l >= 20 {
				if _, err := open(b.Bytes()[:l], "a/1"); err == nil {
					t.Fatalf("%d: przyjęto kopię uciętą o %d", n, cut)
				}
			}
		}
		x := bytes.Clone(b.Bytes())
		x[len(x)-1] ^= 1
		if _, err := open(x, "a/1"); err == nil {
			t.Fatalf("%d: przyjęto zmienioną kopię", n)
		}
	}
}

func TestPrune(t *testing.T) {
	s, err := Open(context.Background(), Target{URL: "dir:" + t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := range 5 {
		if err := s.Put(ctx, fmt.Sprintf("a/2026010%d.jdb", i), bytes.NewReader(nil)); err != nil {
			t.Fatal(err)
		}
	}
	s.Put(ctx, "ab/1.jdb", bytes.NewReader(nil))
	if err := Prune(ctx, s, "a", 2); err != nil {
		t.Fatal(err)
	}
	l, _ := s.List(ctx, "")
	if fmt.Sprintf("%d %s %s", len(l), l[0].Name, l[1].Name) != "3 a/20260103.jdb a/20260104.jdb" {
		t.Fatal(l)
	}
	if s.Put(ctx, "../x", bytes.NewReader(nil)) == nil {
		t.Fatal("wyjście poza folder")
	}
}

// Trzy serwery: szybki, wolny i podszywający się. Strona z listą może zniknąć.
func TestFastest(t *testing.T) {
	srv := map[string]*httptest.Server{}
	var list string
	down := map[string]bool{}
	mk := func(name, id string, d time.Duration) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case down[name]:
				w.WriteHeader(502)
			case r.URL.Path == "/-/ping":
				time.Sleep(d)
				fmt.Fprintf(w, `{"node":%q}`, id)
			case r.URL.Path == "/nodes.json" && name == "site", r.URL.Path == "/-/v1/nodes":
				io.WriteString(w, list)
			default:
				w.WriteHeader(404)
			}
		}))
		t.Cleanup(s.Close)
		srv[name] = s
	}
	mk("site", "", 0)
	mk("fast", "f", 0)
	mk("slow", "s", 60*time.Millisecond)
	mk("fake", "inny", 0)
	list = fmt.Sprintf(`{"site":%q,"nodes":[{"id":"s","s3":%q},{"id":"f","s3":%q},{"id":"x","s3":%q},{"id":"o","s3":"http://obcy.example"}]}`,
		srv["site"].URL, srv["slow"].URL, srv["fast"].URL, srv["fake"].URL)
	ctx := context.Background()
	g := Target{URL: srv["site"].URL + "/kopie/x"}
	Discover(ctx, &g)
	if len(g.Nodes) != 3 {
		t.Fatalf("lista: %v", g.Nodes)
	}
	want := func(name string) {
		t.Helper()
		s, err := Open(ctx, g)
		if name == "" {
			if err == nil {
				t.Fatal("wybrano serwer, choć żaden nie działa")
			}
			return
		}
		if err != nil || "http://"+s.String() != srv[name].URL {
			t.Fatalf("chciałem %s, mam %v, %v", name, s, err)
		}
	}
	want("fast")
	down["fast"] = true
	want("slow")
	down["site"] = true // lista od działającego serwera
	want("slow")
	down["fast"] = false
	want("fast")
	down["fast"], down["slow"] = true, true
	want("")
	plain := Target{URL: srv["fake"].URL + "/b"}
	list = "{}"
	Discover(ctx, &plain)
	if s, err := Open(ctx, plain); err != nil || !strings.Contains(srv["fake"].URL, s.String()) {
		t.Fatal("zwykłe S3", s, err)
	}
}
