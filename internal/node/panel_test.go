package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"junkdb/internal/mesh"
	"junkdb/internal/state"
)

func TestPanel(t *testing.T) {
	start := func(name string) *Node {
		n, err := New(&Config{Name: name, Seed: mesh.NewSeed(), DataKey: bytes.Repeat([]byte{7}, 32), Role: "data", Dir: t.TempDir(), Listen: "127.0.0.1:" + map[string]string{"a": "27811", "b": "27812"}[name]})
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(context.Background())
		end := make(chan struct{})
		go func() { defer close(end); n.Run(ctx, true) }()
		t.Cleanup(func() { stop(); <-end })
		for i := 0; !n.leased(); i++ {
			if i > 200 {
				t.Fatal("brak lidera")
			}
			time.Sleep(100 * time.Millisecond)
		}
		return n
	}
	a := start("a")
	pass, err := a.resetUser("ala")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.setSite("https://db.example.com"); err != nil {
		t.Fatal(err)
	}
	if b := a.fsm.Get().Users["ala"].Data; bytes.Contains(b, []byte("ala")) {
		t.Fatal("konto nie jest zaszyfrowane")
	}
	type opt struct{ origin, host, cookie, proto, ip string }
	ask := func(o opt, path string, body any) (int, string, map[string]any) {
		t.Helper()
		m, rd := "GET", io.Reader(nil)
		if body != nil {
			b, _ := json.Marshal(body)
			m, rd = "POST", bytes.NewReader(b)
		}
		r, _ := http.NewRequest(m, "http://127.0.0.1:27811/-/api/"+path, rd)
		r.Header.Set("X-JDB", "1")
		for k, v := range map[string]string{"Origin": o.origin, "X-Forwarded-Proto": o.proto, "X-Real-IP": o.ip} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if o.host != "" {
			r.Host = o.host
		}
		if o.cookie != "" {
			r.Header.Set("Cookie", "jdb="+o.cookie)
		}
		w, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Body.Close()
		var out map[string]any
		json.NewDecoder(w.Body).Decode(&out)
		c := ""
		for _, x := range w.Cookies() {
			c = x.Value
			if o.host != "" && (x.Domain != "db.example.com" || !x.Secure || !x.HttpOnly) {
				t.Fatalf("ciasteczko: %+v", x)
			}
		}
		return w.StatusCode, c, out
	}
	site := opt{origin: "https://db.example.com", host: "s1.db.example.com", proto: "https"}
	good := panelReq{User: "ala", Pass: pass}
	code := func(want, got int, what string) {
		t.Helper()
		if want != got {
			t.Fatalf("%s: HTTP %d zamiast %d", what, got, want)
		}
	}
	c, sess, _ := ask(site, "login", good)
	code(200, c, "logowanie")
	x := site
	x.origin = "https://evil.example"
	c, _, _ = ask(x, "login", good)
	code(403, c, "obca strona")
	x.origin = ""
	c, _, _ = ask(x, "login", good)
	code(403, c, "bez Origin")
	c, _, _ = ask(opt{origin: "http://s1.db.example.com", host: "s1.db.example.com"}, "login", good)
	code(403, c, "hasło bez HTTPS")
	c, _, _ = ask(site, "status", nil)
	code(401, c, "bez sesji")
	c, _, _ = ask(site, "admin", nil)
	code(401, c, "opis odzyskiwania bez sesji")
	in := site
	in.cookie = sess
	c, _, st := ask(in, "status", nil)
	code(200, c, "stan")
	c, _, _ = ask(in, "admin", nil)
	code(200, c, "opis odzyskiwania")
	if s, _ := json.Marshal(st); bytes.Contains(s, []byte("hash")) || bytes.Contains(s, []byte("data_key")) {
		t.Fatalf("stan zdradza za dużo: %s", s)
	}
	x = in
	x.cookie = sess[:len(sess)-2] + "AA"
	c, _, _ = ask(x, "status", nil)
	code(401, c, "podrobiona sesja")
	if _, _, ok := a.who(strings.Replace(sess, ".", "A.", 1)); ok {
		t.Fatal("zmieniony bilet przeszedł")
	}
	c, _, _ = ask(in, "do", panelReq{Do: Req{Cmd: "rescue"}, Pass: "zle"})
	code(403, c, "klucz ratunkowy bez hasła")
	c, _, _ = ask(in, "do", panelReq{Do: Req{Cmd: "user", Name: "x"}})
	code(400, c, "polecenie spoza listy")
	c, _, _ = ask(in, "me/only-passkey", panelReq{On: true, Pass: pass})
	code(400, c, "tylko passkey bez passkeya")

	// Zmiana hasła kończy inne sesje, a własną odnawia.
	c, sess2, _ := ask(in, "me/password", panelReq{Pass: pass, New: "zupelnie-nowe-haslo"})
	code(200, c, "zmiana hasła")
	c, _, _ = ask(in, "status", nil)
	code(401, c, "stara sesja po zmianie hasła")
	in.cookie = sess2
	c, _, _ = ask(in, "status", nil)
	code(200, c, "nowa sesja")

	// Bilet z jednego serwera działa na drugim, ale tylko dla tego samego konta.
	b := start("b")
	if _, _, ok := b.who(sess2); ok {
		t.Fatal("bilet zadziałał bez konta")
	}
	u := a.fsm.Get().Users["ala"]
	u.Rev = 0
	if err := b.apply(state.Cmd{Op: "user", User: &u}); err != nil {
		t.Fatal(err)
	}
	b.settle(func(s state.State) bool { return s.Users["ala"].Rev > 0 })
	if _, _, ok := b.who(sess2); !ok {
		t.Fatal("bilet nie działa na drugim serwerze")
	}

	// Zgadywanie hasła jest hamowane, a inne adresy mogą się dalej logować.
	x = site
	x.ip = "203.0.113.5"
	for range 5 {
		c, _, _ = ask(x, "login", panelReq{User: "nikt", Pass: "zle-haslo-1"})
		code(401, c, "złe hasło")
	}
	c, _, _ = ask(x, "login", panelReq{User: "ala", Pass: "zupelnie-nowe-haslo"})
	code(429, c, "hamulec")
	x.ip = "203.0.113.6"
	c, _, _ = ask(x, "login", panelReq{User: "ala", Pass: "zupelnie-nowe-haslo"})
	code(200, c, "inny adres")

	if err := a.dropUser("ala"); err != nil {
		t.Fatal(err)
	}
	c, _, _ = ask(in, "status", nil)
	code(401, c, "usunięte konto")
}

// Zmiana w starej wersji bazy nie może trafić do nowej o tej samej nazwie.
func TestDropState(t *testing.T) {
	n, err := New(&Config{Name: "c", Seed: mesh.NewSeed(), DataKey: make([]byte, 32), Role: "data", Dir: t.TempDir(), Listen: "127.0.0.1:27813"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	end := make(chan struct{})
	go func() { defer close(end); n.Run(ctx, true) }()
	defer func() { stop(); <-end }()
	for i := 0; !n.leased(); i++ {
		time.Sleep(100 * time.Millisecond)
		if i > 200 {
			t.Fatal("brak lidera")
		}
	}
	one := state.DB{Name: "x", ID: "1"}
	if err := n.commit(state.Cmd{Op: "db", DB: &one}); err != nil {
		t.Fatal(err)
	}
	if n.commit(state.Cmd{Op: "drop", DB: &state.DB{Name: "x", ID: "2"}}) == nil {
		t.Fatal("usunięto inną bazę")
	}
	if err := n.commit(state.Cmd{Op: "drop", DB: &one}); err != nil {
		t.Fatal(err)
	}
	one.Rev = 1
	if n.commit(state.Cmd{Op: "db", DB: &one}) == nil {
		t.Fatal("spóźniona zmiana przywróciła usuniętą bazę")
	}
}
