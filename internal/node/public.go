package node

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"junkdb/internal/mesh"
	"junkdb/internal/state"
	"junkdb/internal/update"
)

// Publiczny port bazy, dla zwykłych sterowników (PDO, WordPress) bez programów
// junk-db. Bramka wymaga TLS, sprawdza adres i wpuszcza tylko użytkownika
// aplikacji, żeby nikt z internetu nie zgadywał haseł kont administracyjnych.

// all: czy żaden serwer nie ma starszej wersji. Starsza nie rozumie nowych
// zmian stanu i rozjechałaby się z resztą.
func (n *Node) all(since string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id := range n.view.Nodes {
		if x, ok := n.others[id]; !ok || x.Ver == "" || update.Newer(since, x.Ver) {
			return fmt.Errorf("najpierw wszystkie serwery muszą działać i mieć wersję %s lub nowszą", since)
		}
	}
	return nil
}

func (n *Node) setPublic(q Req) error {
	id, err := n.find(q.Node)
	if err != nil {
		return err
	}
	if err := n.all("0.4.0"); err != nil {
		return err
	}
	n.mu.Lock()
	v := n.view
	n.mu.Unlock()
	if v.Nodes[id].Role != "data" {
		return errors.New("świadek nie może wystawiać baz")
	}
	if q.Port < 1024 || q.Port > 65535 {
		return errors.New("port musi być między 1024 a 65535")
	}
	host := strings.TrimSpace(q.Host)
	if host == "" {
		if u, err := url.Parse(v.Nodes[id].Addr); err == nil {
			host = u.Hostname()
		}
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(q.Port))
	}
	h, p, _ := net.SplitHostPort(host)
	if x, err := strconv.Atoi(p); err != nil || x < 1 || x > 65535 || h == "" || strings.ContainsAny(h, "/@ ,;'\"") {
		return errors.New("podaj adres widoczny z internetu, np. s1.example.com albo s1.example.com:20647")
	}
	var allow []string
	for _, a := range q.Allow {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		x, err := netip.ParsePrefix(a)
		if err != nil {
			ip, err := netip.ParseAddr(a)
			if err != nil {
				return fmt.Errorf("%q to nie adres IP ani sieć", a)
			}
			x = netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen())
		}
		allow = append(allow, x.Masked().String())
	}
	if len(allow) == 0 {
		return errors.New("podaj, skąd wolno się łączyć; 0.0.0.0/0 wpuszcza wszystkich")
	}
	for _, d := range v.DBs {
		clash := q.Port == d.Port || q.Port == d.ReadPort
		for _, x := range d.Public {
			clash = clash || x.Node == id && x.Port == q.Port && d.Name != q.Name
		}
		if clash {
			return fmt.Errorf("port %d zajmuje baza %s", q.Port, d.Name)
		}
	}
	return n.change(q.Name, func(d *state.DB) error {
		l := slices.DeleteFunc(slices.Clone(d.Public), func(x state.Public) bool { return x.Node == id })
		d.Public = append(l, state.Public{Node: id, Port: q.Port, Host: host, Allow: allow})
		return nil
	})
}

func (n *Node) dropPublic(q Req) error {
	id, err := n.find(q.Node)
	if err != nil {
		return err
	}
	return n.change(q.Name, func(d *state.DB) error {
		d.Public = slices.DeleteFunc(slices.Clone(d.Public), func(x state.Public) bool { return x.Node == id })
		return nil
	})
}

// --- certyfikaty ---

// authority: urząd certyfikacji sieci. Klucz wynika z klucza danych, więc każdy
// serwer z danymi ma ten sam, a aplikacji wystarczy jeden plik na zawsze.
func (n *Node) authority() (*x509.Certificate, *ecdsa.PrivateKey, error) {
	if len(n.cfg.DataKey) != 32 {
		return nil, nil, errors.New("świadek nie ma klucza")
	}
	for i := byte(0); ; i++ {
		b, err := hkdf.Key(sha256.New, n.cfg.DataKey, nil, "junk-db/ca/"+string('0'+rune(i)), 32)
		if err != nil {
			return nil, nil, err
		}
		k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), b)
		if err != nil { // jedna szansa na 2^32
			continue
		}
		t := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "junk-db CA"},
			NotBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2056, 1, 1, 0, 0, 0, 0, time.UTC),
			IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(nil, t, t, k.Public(), k) // bez losowości: zawsze ten sam plik
		if err != nil {
			return nil, nil, err
		}
		c, err := x509.ParseCertificate(der)
		return c, k, err
	}
}

func (n *Node) caPEM() (string, error) {
	c, _, err := n.authority()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))), nil
}

func (n *Node) leaf(host string) (*tls.Certificate, error) {
	ca, key, err := n.authority()
	if err != nil {
		return nil, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	t := &x509.Certificate{SerialNumber: new(big.Int).SetBytes(random(16)), Subject: pkix.Name{CommonName: "junk-db"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		t.IPAddresses = []net.IP{ip}
	} else {
		t.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, ca, k.Public(), key)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, err
}

// --- nasłuch ---

type gate struct {
	p     state.Public
	dbid  string
	l     net.Listener
	born  time.Time
	close func()
}

func same(a, b state.Public) bool {
	return a.Node == b.Node && a.Port == b.Port && a.Host == b.Host && slices.Equal(a.Allow, b.Allow)
}

// gates otwiera i zamyka publiczne porty według wspólnego stanu.
func (n *Node) gates(ctx context.Context) {
	open := map[string]*gate{}
	defer func() {
		for _, g := range open {
			g.close()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(tick):
		}
		if n.cfg.Role != "data" {
			return
		}
		n.mu.Lock()
		dbs, runs := n.view.DBs, map[string]*run{}
		for k, r := range n.runs {
			runs[k] = r
		}
		n.mu.Unlock()
		want := map[string]state.Public{}
		for name, d := range dbs {
			for _, p := range d.Public {
				if r := runs[name]; p.Node == n.mesh.ID && r != nil && r.id == d.ID {
					want[name] = p
				}
			}
		}
		for name, g := range open {
			// Certyfikat żyje 90 dni; odnowienie nie zrywa trwających połączeń.
			if p, ok := want[name]; !ok || !same(p, g.p) || g.dbid != dbs[name].ID {
				g.close()
				delete(open, name)
			}
		}
		for name, p := range want {
			if open[name] != nil {
				continue
			}
			g, err := n.gate(runs[name], dbs[name], p)
			msg := ""
			if err != nil {
				msg = err.Error()
			} else {
				open[name] = g
				log.Printf("%s: publiczny port %d otwarty dla %s", name, p.Port, strings.Join(p.Allow, ", "))
			}
			n.mu.Lock()
			if msg != "" && n.pubErr[name] != msg {
				log.Printf("%s: publiczny port: %s", name, msg)
			}
			n.pubErr[name] = msg
			n.mu.Unlock()
		}
		n.mu.Lock()
		for name := range n.pubErr {
			if _, ok := want[name]; !ok {
				delete(n.pubErr, name)
			}
		}
		n.mu.Unlock()
	}
}

func (n *Node) gate(r *run, d state.DB, p state.Public) (*gate, error) {
	host, _, err := net.SplitHostPort(p.Host)
	if err != nil {
		return nil, err
	}
	var nets []netip.Prefix
	for _, a := range p.Allow {
		x, err := netip.ParsePrefix(a)
		if err != nil {
			return nil, err
		}
		nets = append(nets, x)
	}
	l, err := net.Listen("tcp", ":"+strconv.Itoa(p.Port))
	if err != nil {
		return nil, fmt.Errorf("port %d jest na tym serwerze zajęty albo niedostępny", p.Port)
	}
	ctx, stop := context.WithCancel(context.Background())
	certs := make(chan *tls.Certificate, 1)
	certs <- nil
	conf := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (c *tls.Certificate, err error) {
		c = <-certs
		defer func() { certs <- c }()
		if c != nil {
			if x, err := x509.ParseCertificate(c.Certificate[0]); err == nil && time.Until(x.NotAfter) > 30*24*time.Hour {
				return c, nil
			}
		}
		x, err := n.leaf(host)
		if err != nil {
			return nil, err
		}
		c = x
		return c, nil
	}}
	slots := make(chan struct{}, 300)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				time.Sleep(100 * time.Millisecond) // np. brak deskryptorów
				continue
			}
			ip := netip.MustParseAddrPort(c.RemoteAddr().String()).Addr().Unmap()
			if !slices.ContainsFunc(nets, func(x netip.Prefix) bool { return x.Contains(ip) }) {
				c.Close()
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				c.Close()
				continue
			}
			go func() {
				defer func() { c.Close(); <-slots }()
				end := context.AfterFunc(ctx, func() { c.Close() }) // zamknięty port zrywa też trwające
				defer end()
				switch d.Engine {
				case "mariadb":
					r.gateMaria(c, conf, d.User())
				case "mongodb":
					r.gateMongo(c, conf)
				default:
					r.gatePg(c, conf, d.User())
				}
			}()
		}
	}()
	return &gate{p: p, dbid: d.ID, l: l, close: func() { stop(); l.Close() }}, nil
}

const greet = 15 * time.Second // tyle ma obcy na przedstawienie się

// --- PostgreSQL ---

const (
	pgSSL    = 80877103
	pgGSS    = 80877104
	pgCancel = 80877102
)

func pgFail(c net.Conn, code, m string) {
	b := []byte("SFATAL\x00VFATAL\x00C" + code + "\x00M" + m + "\x00\x00")
	c.Write(append(binary.BigEndian.AppendUint32([]byte{'E'}, uint32(len(b)+4)), b...))
}

func pgStart(c net.Conn) ([]byte, uint32, error) {
	h := make([]byte, 8)
	if _, err := io.ReadFull(c, h); err != nil {
		return nil, 0, err
	}
	l := binary.BigEndian.Uint32(h)
	if l < 8 || l > 10000 {
		return nil, 0, errors.New("zły początek połączenia")
	}
	b := append(h, make([]byte, l-8)...)
	_, err := io.ReadFull(c, b[8:])
	return b, binary.BigEndian.Uint32(h[4:]), err
}

// again oddaje najpierw to, co już przeczytano.
type again struct {
	net.Conn
	r io.Reader
}

func (a again) Read(b []byte) (int, error) { return a.r.Read(b) }

func (r *run) gatePg(c net.Conn, conf *tls.Config, user string) {
	c.SetDeadline(time.Now().Add(greet))
	for range 2 {
		_, code, err := pgStart(c)
		if err != nil {
			return
		}
		if code == pgGSS { // sterownik pyta najpierw o Kerberosa
			c.Write([]byte{'N'})
			continue
		}
		if code != pgSSL {
			pgFail(c, "28000", "wymagane szyfrowanie: sslmode=verify-full albo require")
			return
		}
		break
	}
	if _, err := c.Write([]byte{'S'}); err != nil {
		return
	}
	conf = conf.Clone()
	conf.NextProtos = []string{"postgresql"}
	t := tls.Server(c, conf)
	if t.Handshake() != nil {
		return
	}
	b, code, err := pgStart(t)
	if err != nil {
		return
	}
	if code != pgCancel { // przerwanie zapytania ma własny sekret i nic nie otwiera
		who := ""
		f := bytes.Split(b[8:], []byte{0})
		for i := 0; i+1 < len(f) && len(f[i]) > 0; i += 2 {
			switch string(f[i]) {
			case "user":
				who = string(f[i+1])
			case "replication":
				who = "\x00"
			}
		}
		if code>>16 != 3 || who != user {
			pgFail(t, "28000", "tym portem łączy się tylko użytkownik "+user)
			return
		}
	}
	c.SetDeadline(time.Time{})
	r.client(again{t, io.MultiReader(bytes.NewReader(b), t)}, false)
}

// --- MongoDB ---

// TLS od pierwszego bajtu. Nazwy użytkownika nie sprawdzamy: jedyne konto poza
// aplikacją ma losowe hasło, 192 bity, którego nie da się zgadnąć.
func (r *run) gateMongo(c net.Conn, conf *tls.Config) {
	t := tls.Server(c, conf)
	ctx, stop := context.WithTimeout(context.Background(), greet)
	err := t.HandshakeContext(ctx)
	stop()
	if err == nil {
		r.client(t, false)
	}
}

// --- MariaDB ---

// Serwer mówi tu pierwszy, a pakiet z prośbą o TLS przesuwa numerację. Silnik nie
// wie o TLS, więc do końca logowania poprawiamy numery.
const myTLS = 0x0800

func myRead(c net.Conn) (seq byte, b []byte, err error) {
	h := make([]byte, 4)
	if _, err = io.ReadFull(c, h); err != nil {
		return
	}
	l := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
	if l == 0 || l > 1<<16 {
		return 0, nil, errors.New("zły pakiet")
	}
	b = make([]byte, l)
	_, err = io.ReadFull(c, b)
	return h[3], b, err
}

func myWrite(c net.Conn, seq byte, b []byte) error {
	_, err := c.Write(append([]byte{byte(len(b)), byte(len(b) >> 8), byte(len(b) >> 16), seq}, b...))
	return err
}

func myFail(c net.Conn, seq byte, m string) {
	myWrite(c, seq, append([]byte{0xff, 0x15, 0x04}, "#28000"+m...)) // 1045
}

func (r *run) gateMaria(c net.Conn, conf *tls.Config, user string) {
	e, far := net.Pipe() // e: silnik, choćby na innym serwerze
	defer e.Close()
	go r.client(far, false)
	c.SetDeadline(time.Now().Add(25 * time.Second)) // z przełączaniem bazy
	e.SetDeadline(time.Now().Add(25 * time.Second))
	seq, b, err := myRead(e)
	if err != nil {
		return
	}
	z := bytes.IndexByte(b, 0)
	at := z + 1 + 4 + 8 + 1 // wersja, wątek, sól, zero
	if b[0] != 10 || z < 0 || len(b) < at+2 {
		myWrite(c, seq, b)
		return
	}
	b[at+1] |= myTLS >> 8
	if myWrite(c, seq, b) != nil {
		return
	}
	seq, b, err = myRead(c)
	if err != nil || len(b) < 32 {
		return
	}
	if len(b) != 32 || binary.LittleEndian.Uint32(b)&myTLS == 0 {
		myFail(c, seq+1, "Wymagane szyfrowanie: wlacz SSL w ustawieniach polaczenia")
		return
	}
	t := tls.Server(c, conf)
	if t.Handshake() != nil {
		return
	}
	seq, b, err = myRead(t)
	if err != nil || len(b) < 34 {
		return
	}
	if who, _, ok := bytes.Cut(b[32:], []byte{0}); !ok || string(who) != user {
		myFail(t, seq+1, "Tym portem laczy sie tylko uzytkownik "+user)
		return
	}
	b[1] &^= myTLS >> 8
	for range 10 {
		if myWrite(e, seq-1, b) != nil {
			return
		}
		if seq, b, err = myRead(e); err != nil || myWrite(t, seq+1, b) != nil {
			return
		}
		if b[0] == 0xff {
			return
		}
		if b[0] == 0 { // zalogowany; dalej numeracja zaczyna się od nowa
			c.SetDeadline(time.Time{})
			e.SetDeadline(time.Time{})
			mesh.Pipe(t, e)
			return
		}
		if seq, b, err = myRead(t); err != nil {
			return
		}
	}
}
