package mesh

import (
	"io"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// Kopiowanie idzie osobnym połączeniem, które nie trafia do zwykłej puli i kończy się razem z nim.
func TestBulk(t *testing.T) {
	a, _ := New(NewSeed())
	b, _ := New(NewSeed())
	srv := httptest.NewServer(b)
	defer srv.Close()
	peers := func() []Peer { return []Peer{{ID: a.ID}, {ID: b.ID, Addr: srv.URL}} }
	a.Peers, b.Peers = peers, peers
	b.Handle = func(_ string, h Header, c net.Conn) { io.WriteString(c, h.Kind+h.Arg); c.Close() }
	a.Handle = func(_ string, _ Header, c net.Conn) { c.Close() }
	c, err := a.DialBulk(b.ID, Header{Kind: "clone", Arg: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(c); string(got) != "clonex" {
		t.Fatalf("odebrano %q", got)
	}
	if a.Connected(b.ID) || b.Connected(a.ID) {
		t.Fatal("połączenie do kopiowania trafiło do zwykłych")
	}
	c.Close()

	// Starsza wersja nie zna „bulk” i zamyka strumień: ma zostać zwykła droga.
	x, y := net.Pipe()
	s, _ := yamux.Client(x, MuxConf())
	o, _ := yamux.Server(y, MuxConf())
	defer s.Close()
	defer o.Close()
	go func() {
		if c, err := o.AcceptStream(); err == nil {
			readHeader(c)
			c.Close()
		}
	}()
	at := time.Now()
	if _, err := bulk(s, Header{Kind: "clone"}); err == nil || time.Since(at) > 5*time.Second {
		t.Fatalf("starsza wersja: %v po %v", err, time.Since(at))
	}
}
