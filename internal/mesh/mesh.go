// Package mesh łączy serwery: wzajemny TLS 1.3 z przypiętymi kluczami w tunelu
// HTTP (działa za nginx i Cloudflare), a w nim wiele strumieni w obie strony.
// Serwery bez wspólnego połączenia rozmawiają przez trzeci, który widzi tylko
// szyfrogram.
package mesh

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

const (
	alpn  = "junk-db/1"
	Path  = "/-/cluster"
	kNew  = "join" // jedyny rodzaj strumienia dozwolony dla obcych
	kBulk = "bulk" // to połączenie służy tylko do przesłania czegoś dużego
)

// Peer: ID to skrót klucza, więc nie da się podszyć pod cudze ID.
type Peer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr,omitempty"` // http(s)://…; pusty = za NAT-em
	Role string `json:"role"`           // data albo witness
}

type Header struct {
	Kind string `json:"k"`
	Arg  string `json:"a,omitempty"`
}

type Mesh struct {
	rtt    rtts
	ID     string
	cert   tls.Certificate
	Peers  func() []Peer
	Handle func(from string, h Header, c net.Conn) // przejmuje c

	mu   sync.Mutex
	sess map[string][]*yamux.Session
}

func NewSeed() []byte {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return k.Seed()
}

func New(seed []byte) (*Mesh, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("uszkodzony klucz serwera")
	}
	k := ed25519.NewKeyFromSeed(seed)
	t := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "junk-db"},
		NotBefore: time.Unix(0, 0), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, k.Public(), k)
	if err != nil {
		return nil, err
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Mesh{ID: idOf(c), cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, sess: map[string][]*yamux.Session{}}, nil
}

func idOf(c *x509.Certificate) string {
	h := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(h[:16]) // PostgreSQL ucina nazwy kopii do 63 znaków
}

func peerID(s tls.ConnectionState) (string, error) {
	if len(s.PeerCertificates) != 1 || s.NegotiatedProtocol != alpn {
		return "", errors.New("to nie jest serwer junk-db")
	}
	return idOf(s.PeerCertificates[0]), nil
}

func (m *Mesh) tlsServer(c net.Conn) (*tls.Conn, string, error) {
	t := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{m.cert}, MinVersion: tls.VersionTLS13,
		NextProtos: []string{alpn}, ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true})
	return m.shake(t, "")
}

func (m *Mesh) tlsClient(c net.Conn, id string) (*tls.Conn, string, error) {
	// Bez CA: tożsamość sprawdza shake, porównując skrót klucza.
	return m.shake(tls.Client(c, &tls.Config{Certificates: []tls.Certificate{m.cert}, MinVersion: tls.VersionTLS13,
		NextProtos: []string{alpn}, InsecureSkipVerify: true}), id)
}

func (m *Mesh) shake(t *tls.Conn, want string) (*tls.Conn, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := t.HandshakeContext(ctx)
	var got string
	if err == nil {
		got, err = peerID(t.ConnectionState())
	}
	if err == nil && want != "" && got != want {
		err = errors.New("inny klucz serwera niż oczekiwany")
	}
	if err != nil {
		t.Close()
		return nil, "", err
	}
	return t, got, nil
}

func (m *Mesh) known(id string) bool {
	for _, p := range m.Peers() {
		if p.ID == id {
			return true
		}
	}
	return false
}

// MuxConf: ustawienia wielu połączeń w jednym tunelu.
func MuxConf() *yamux.Config {
	c := yamux.DefaultConfig()
	c.KeepAliveInterval = 4 * time.Second
	c.ConnectionWriteTimeout = 8 * time.Second
	c.MaxStreamWindowSize = 4 << 20 // długie łącza
	c.LogOutput = io.Discard
	return c
}

func (m *Mesh) add(id string, s *yamux.Session) {
	m.mu.Lock()
	m.sess[id] = append(m.sess[id], s)
	m.mu.Unlock()
}

func (m *Mesh) sessions(id string) []*yamux.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var l []*yamux.Session
	for _, s := range m.sess[id] {
		if !s.IsClosed() {
			l = append(l, s)
		}
	}
	m.sess[id] = l
	return append([]*yamux.Session(nil), l...)
}

// forget: tym połączeniem nie otwieramy już zwykłych strumieni.
func (m *Mesh) forget(id string, s *yamux.Session) {
	m.mu.Lock()
	m.sess[id] = slices.DeleteFunc(slices.Clone(m.sess[id]), func(x *yamux.Session) bool { return x == s })
	m.mu.Unlock()
}

// Connected mówi, czy jest bezpośrednie połączenie.
func (m *Mesh) Connected(id string) bool { return len(m.sessions(id)) > 0 }

// Drop zrywa połączenia z usuniętym serwerem.
func (m *Mesh) Drop(id string) {
	for _, s := range m.sessions(id) {
		s.Close()
	}
}

func (m *Mesh) serve(id string, s *yamux.Session) {
	defer s.Close()
	for {
		c, err := s.AcceptStream()
		if err != nil {
			return
		}
		go m.stream(id, c, s)
	}
}

// stream: via to połączenie, którym strumień przyszedł wprost; nil = przez inny serwer.
func (m *Mesh) stream(from string, c net.Conn, via *yamux.Session) {
	c.SetDeadline(time.Now().Add(15 * time.Second))
	h, err := readHeader(c)
	if err != nil || (h.Kind != kNew && !m.known(from)) {
		c.Close()
		return
	}
	switch {
	case h.Kind == "relay" && via != nil: // prośba o przekazanie do h.Arg
		t, err := m.open(h.Arg, Header{Kind: "relayed"})
		if err != nil || !m.known(h.Arg) {
			c.Close()
			return
		}
		c.SetDeadline(time.Time{})
		Pipe(c, t)
	case h.Kind == "relayed" && via != nil: // ktoś łączy się z nami przez from
		t, id, err := m.tlsServer(c)
		if err != nil {
			c.Close()
			return
		}
		m.stream(id, t, nil)
	case h.Kind == kBulk && via != nil:
		m.forget(from, via)
		c.Write([]byte{'\n'})
		c.Close()
	default:
		c.SetDeadline(time.Time{})
		m.Handle(from, h, c)
	}
}

func readHeader(r io.Reader) (h Header, err error) {
	var b []byte
	one := make([]byte, 1)
	for len(b) < 4096 {
		if _, err = io.ReadFull(r, one); err != nil {
			return
		}
		if one[0] == '\n' {
			return h, json.Unmarshal(b, &h)
		}
		b = append(b, one[0])
	}
	return h, errors.New("za długi nagłówek")
}

func writeHeader(w io.Writer, h Header) error {
	b, _ := json.Marshal(h)
	_, err := w.Write(append(b, '\n'))
	return err
}

// open otwiera strumień tylko po bezpośrednim połączeniu.
func (m *Mesh) open(id string, h Header) (net.Conn, error) {
	err := errors.New("brak połączenia")
	l := m.sessions(id)
	for i := len(l) - 1; i >= 0; i-- {
		c, e := l[i].OpenStream()
		if e == nil {
			if e = writeHeader(c, h); e == nil {
				return c, nil
			}
			c.Close()
		}
		err = e
	}
	return nil, err
}

// Dial otwiera strumień do serwera, w razie potrzeby przez inny.
func (m *Mesh) Dial(id string, h Header) (net.Conn, error) {
	if id == m.ID {
		a, b := net.Pipe()
		go m.Handle(id, h, b)
		return a, nil
	}
	c, err := m.open(id, h)
	if err == nil {
		return c, nil
	}
	for _, p := range m.Peers() {
		if p.ID == id || p.ID == m.ID || !m.Connected(p.ID) {
			continue
		}
		r, e := m.open(p.ID, Header{Kind: "relay", Arg: id})
		if e != nil {
			continue
		}
		t, _, e := m.tlsClient(r, id)
		if e != nil {
			r.Close()
			continue
		}
		if e = writeHeader(t, h); e == nil {
			return t, nil
		}
		t.Close()
	}
	return nil, fmt.Errorf("serwer %.8s nieosiągalny: %w", id, err)
}

// DialBulk otwiera strumień w osobnym połączeniu, żeby kopiowanie całej bazy nie
// zatykało tunelu, którym idą zapytania i głosy sieci. Gdy się nie da, zwykły Dial.
func (m *Mesh) DialBulk(id string, h Header) (net.Conn, error) {
	for _, p := range m.Peers() {
		if p.ID != id || p.ID == m.ID || p.Addr == "" {
			continue
		}
		s, err := m.connect(context.Background(), p.Addr, id)
		if err != nil {
			break
		}
		if c, err := bulk(s, h); err == nil {
			go m.serve(id, s) // druga strona mogła zdążyć otworzyć tu swój strumień
			return only{c, s}, nil
		}
		s.Close()
	}
	return m.Dial(id, h)
}

func bulk(s *yamux.Session, h Header) (net.Conn, error) {
	c, err := s.OpenStream()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := writeHeader(c, Header{Kind: kBulk}); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil { // starsza wersja zamyka bez odpowiedzi
		return nil, err
	}
	d, err := s.OpenStream()
	if err != nil {
		return nil, err
	}
	return d, writeHeader(d, h)
}

// only: strumień, z którym kończy się całe połączenie.
type only struct {
	net.Conn
	s *yamux.Session
}

func (o only) Close() error { o.Conn.Close(); return o.s.Close() }

// Run utrzymuje połączenia ze wszystkimi serwerami, które mają adres.
func (m *Mesh) Run(ctx context.Context) {
	go m.measure(ctx)
	busy := map[string]bool{}
	var mu sync.Mutex
	for ctx.Err() == nil {
		for _, p := range m.Peers() {
			mu.Lock()
			skip := busy[p.ID] || p.ID == m.ID || p.Addr == "" || m.Connected(p.ID)
			if !skip {
				busy[p.ID] = true
			}
			mu.Unlock()
			if skip {
				continue
			}
			go func() {
				s, err := m.connect(ctx, p.Addr, p.ID)
				if err == nil {
					m.add(p.ID, s)
					go m.serve(p.ID, s)
				}
				mu.Lock()
				delete(busy, p.ID)
				mu.Unlock()
			}()
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (m *Mesh) connect(ctx context.Context, addr, id string) (*yamux.Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	c, err := DialHTTP(ctx, addr, Path, "")
	if err != nil {
		return nil, err
	}
	t, _, err := m.tlsClient(c, id)
	if err != nil {
		c.Close()
		return nil, err
	}
	return yamux.Client(t, MuxConf())
}

// DialNew łączy się przed dołączeniem do sieci: adres i klucz są w zaproszeniu.
func (m *Mesh) DialNew(ctx context.Context, addr, id string) (net.Conn, error) {
	s, err := m.connect(ctx, addr, id)
	if err != nil {
		return nil, err
	}
	c, err := s.OpenStream()
	if err != nil {
		return nil, err
	}
	return c, writeHeader(c, Header{Kind: kNew})
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// DialHTTP zestawia tunel przez 443. auth trafia do nagłówka Authorization.
func DialHTTP(ctx context.Context, addr, path, auth string) (net.Conn, error) {
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("zły adres serwera %q", addr)
	}
	d := &net.Dialer{KeepAlive: 15 * time.Second}
	port := u.Port()
	var c net.Conn
	if u.Scheme == "https" {
		if port == "" {
			port = "443"
		}
		c, err = (&tls.Dialer{NetDialer: d, Config: &tls.Config{NextProtos: []string{"http/1.1"}}}).DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	} else {
		if port == "" {
			port = "80"
		}
		c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	}
	if err != nil {
		return nil, err
	}
	// Proxy i CDN przepuszczają tylko WebSocket, więc tak się przedstawiamy;
	// po odpowiedzi 101 idą już zwykłe bajty TLS.
	c.SetDeadline(time.Now().Add(10 * time.Second))
	key := base64.StdEncoding.EncodeToString(NewSeed()[:16])
	if auth != "" {
		auth = "Authorization: " + auth + "\r\n"
	}
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\n%sConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n", path, u.Host, auth, key)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		c.Close()
		if err == nil {
			err = fmt.Errorf("%s: odpowiedź %s", addr, resp.Status)
		}
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return bufConn{c, r}, nil
}

// Upgrade przejmuje połączenie HTTP na tunel; przy błędzie sam odpowiada.
func Upgrade(w http.ResponseWriter, r *http.Request) net.Conn {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "tu łączą się tylko programy junk-db", http.StatusUpgradeRequired)
		return nil
	}
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "wymagane HTTP/1.1", http.StatusHTTPVersionNotSupported)
		return nil
	}
	c.SetDeadline(time.Time{})
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
	return bufConn{c, rw.Reader}
}

// ServeHTTP przyjmuje tunel.
func (m *Mesh) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := Upgrade(w, r)
	if c == nil {
		return
	}
	t, id, err := m.tlsServer(c)
	if err != nil {
		c.Close()
		return
	}
	s, err := yamux.Server(t, MuxConf())
	if err != nil {
		c.Close()
		return
	}
	if m.known(id) {
		m.add(id, s)
		log.Printf("sieć: połączył się %.8s", id)
	} else { // obcy ma chwilę na pokazanie zaproszenia
		time.AfterFunc(60*time.Second, func() { s.Close() })
	}
	m.serve(id, s)
}

// Pipe łączy dwa połączenia i kończy oba, gdy skończy się jedno.
func Pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(d, s net.Conn) { io.Copy(d, s); done <- struct{}{} }
	go cp(a, b)
	go cp(b, a)
	<-done
	a.Close()
	b.Close()
	<-done
}
