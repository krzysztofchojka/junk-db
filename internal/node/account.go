package node

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"junkdb/internal/state"
)

// Konta panelu leżą we wspólnym stanie, zaszyfrowane kluczem danych: świadek
// przechowuje je, ale nie zna nawet skrótu hasła.
type account struct {
	Name    string    `json:"name"`
	Salt    []byte    `json:"salt"`
	Hash    []byte    `json:"hash"`
	OnlyKey bool      `json:"only_key,omitempty"` // hasło nie wystarcza do logowania
	Keys    []passkey `json:"keys,omitempty"`
	Epoch   int       `json:"epoch"` // zmiana kończy wszystkie sesje
	rev     uint64
}

type passkey struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	RP      string          `json:"rp"`
	Created int64           `json:"created"`
	Cred    json.RawMessage `json:"cred"`
}

var goodUser = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

func passHash(pass string, salt []byte) []byte {
	return argon2.IDKey([]byte(pass), salt, 3, 32<<10, 1, 32)
}

func (a *account) setPass(p string) error {
	if len(p) < 10 || len(p) > 200 {
		return errors.New("Hasło musi mieć od 10 do 200 znaków.")
	}
	a.Salt = random(16)
	a.Hash = passHash(p, a.Salt)
	a.Epoch++
	return nil
}

func (n *Node) account(name string) (a account, ok bool) {
	u, ok := n.fsm.Get().Users[name]
	if !ok {
		return a, false
	}
	b, err := open(n.cfg.DataKey, "\x00user/"+name, u.Data)
	if err != nil || json.Unmarshal(b, &a) != nil {
		return a, false
	}
	a.rev = u.Rev
	return a, a.Name == name
}

func (n *Node) accounts() (l []account) {
	for name := range n.fsm.Get().Users {
		if a, ok := n.account(name); ok {
			l = append(l, a)
		}
	}
	slices.SortFunc(l, func(a, b account) int { return cmpStr(a.Name, b.Name) })
	return
}

// saveUser zapisuje konto, jeśli od odczytu nikt go nie zmienił, i czeka, aż
// zmiana dotrze na ten serwer: następne zapytanie ma już widzieć nową wersję.
func (n *Node) saveUser(a account) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if b, err = sealed(n.cfg.DataKey, "\x00user/"+a.Name, b); err != nil {
		return err
	}
	if err := n.apply(state.Cmd{Op: "user", User: &state.User{Name: a.Name, Data: b, Rev: a.rev}}); err != nil {
		return err
	}
	n.settle(func(s state.State) bool { return s.Users[a.Name].Rev > a.rev })
	return nil
}

func (n *Node) settle(done func(state.State) bool) {
	for end := time.Now().Add(3 * time.Second); !done(n.fsm.Get()) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
}

// resetUser zakłada konto albo nadaje nowe hasło istniejącemu. Zdejmuje też
// wymóg passkeya, więc jest wyjściem po zgubieniu urządzenia.
func (n *Node) resetUser(name string) (string, error) {
	if n.cfg.Role != "data" {
		return "", errors.New("zrób to na serwerze z danymi")
	}
	if !goodUser.MatchString(name) {
		return "", errors.New("nazwa konta: małe litery, cyfry, kropka, _ i -, do 32 znaków")
	}
	a, ok := n.account(name)
	if !ok {
		a = account{Name: name, rev: n.fsm.Get().Users[name].Rev}
	}
	pass := strings.ToLower(base64.RawURLEncoding.EncodeToString(random(15)))
	if err := a.setPass(pass); err != nil {
		return "", err
	}
	a.OnlyKey = false
	return pass, n.saveUser(a)
}

func (n *Node) dropUser(name string) error {
	u, ok := n.fsm.Get().Users[name]
	if !ok {
		return errors.New("nie ma takiego konta")
	}
	err := n.apply(state.Cmd{Op: "user", User: &state.User{Name: name, Rev: u.Rev}})
	n.settle(func(s state.State) bool { return s.Users[name].Rev != u.Rev })
	return err
}

func (n *Node) setSite(s string) error {
	u, err := url.Parse(s)
	if s != "" && (err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "") {
		return errors.New("adres panelu to https://domena")
	}
	return n.apply(state.Cmd{Op: "site", Text: strings.TrimRight(s, "/")})
}

// --- sesje ---
//
// Sesja to podpisany bilet, więc każdy serwer z danymi sprawdzi go sam, także
// bez większości w sieci: panel ma pokazać awarię, a nie paść razem z nią.

const sessionFor = 12 * time.Hour

type ticket struct {
	User string `json:"u"`
	Exp  int64  `json:"e"`
	Mark string `json:"m"`
}

func (n *Node) mac(kind string, b []byte) []byte {
	k := sha256.Sum256(append([]byte("junk-db/"+kind+"/"), n.cfg.DataKey...))
	m := hmac.New(sha256.New, k[:])
	m.Write(b)
	return m.Sum(nil)
}

func (n *Node) mark(a account) string {
	b, _ := json.Marshal([]any{a.Name, a.Hash, a.Epoch})
	return hex.EncodeToString(n.mac("mark", b)[:12])
}

func (n *Node) ticket(a account) string {
	b, _ := json.Marshal(ticket{a.Name, time.Now().Add(sessionFor).Unix(), n.mark(a)})
	e := base64.RawURLEncoding
	return e.EncodeToString(b) + "." + e.EncodeToString(n.mac("session", b))
}

func (n *Node) who(t string) (account, int64, bool) {
	x, y, _ := strings.Cut(t, ".")
	b, err := base64.RawURLEncoding.DecodeString(x)
	sig, err2 := base64.RawURLEncoding.DecodeString(y)
	var k ticket
	if err != nil || err2 != nil || !hmac.Equal(sig, n.mac("session", b)) || json.Unmarshal(b, &k) != nil || time.Now().Unix() > k.Exp {
		return account{}, 0, false
	}
	a, ok := n.account(k.User)
	return a, k.Exp, ok && subtle.ConstantTimeCompare([]byte(k.Mark), []byte(n.mark(a))) == 1
}
