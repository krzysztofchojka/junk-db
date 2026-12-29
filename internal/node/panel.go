package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"junkdb/internal/backup"
	"junkdb/internal/guard"
	"junkdb/internal/state"
	"junkdb/internal/update"
)

// Panel to statyczna strona i to API. Strona może leżeć gdziekolwiek (u nas na
// Cloudflare); każdy serwer podaje też jej kopię pod własnym adresem.

// Opis odzyskiwania dostają tylko zalogowani.
//
//go:embed admin.md
var adminDoc string

//go:embed web
var webFiles embed.FS

type httpErr struct {
	code int
	msg  string
}

func (e httpErr) Error() string { return e.msg }

func bad(s string) error { return httpErr{400, s} }

type panel struct {
	n     *Node
	guard *guard.Guard
	argon chan struct{} // każde sprawdzenie hasła zajmuje 32 MiB

	mu   sync.Mutex
	wait map[string]ceremony // challenge → rozpoczęta operacja passkeya
	jobs map[string]*job
	pool map[string]*sql.DB // baza → połączenia API SQL
}

type ceremony struct {
	user, name, rp string
	data           webauthn.SessionData
	exp            time.Time
}

type job struct {
	at   time.Time
	done chan struct{}
	out  any
	err  error
}

// csp: skrypty tylko od nas, a połączenia tylko z serwerami spod domeny panelu.
func csp(site string) string {
	c := "'self'"
	if u, _ := url.Parse(site); u != nil && u.Hostname() != "" {
		c += " https://*." + u.Hostname()
	}
	return "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; connect-src " + c + "; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}

func (n *Node) panel(mux *http.ServeMux) {
	p := &panel{n: n, guard: guard.New(), argon: make(chan struct{}, 1), wait: map[string]ceremony{}, jobs: map[string]*job{}, pool: map[string]*sql.DB{}}
	mux.HandleFunc("GET /-/ping", func(w http.ResponseWriter, r *http.Request) { public(w, map[string]string{"node": n.mesh.ID}) })
	mux.HandleFunc("GET /-/v1/nodes", func(w http.ResponseWriter, r *http.Request) { public(w, n.directory()) })
	mux.HandleFunc("/-/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	if n.cfg.Role != "data" { // świadek nie zna kont ani haseł
		return
	}
	mux.HandleFunc("/-/api/{path...}", p.serve)
	mux.HandleFunc("GET /-/connect", p.tunnel)
	mux.HandleFunc("POST /-/v1/sql", p.sql)
	sub, _ := fs.Sub(webFiles, "web")
	files := http.FileServerFS(sub)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp(n.fsm.Get().Site))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}

func public(w http.ResponseWriter, v any) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

type dirNode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// reachable: serwery, z którymi można połączyć się przez HTTPS pod domeną panelu.
func (n *Node) reachable() []dirNode {
	s := n.fsm.Get()
	l := []dirNode{}
	site, _ := url.Parse(s.Site)
	for _, x := range s.Nodes {
		u, err := url.Parse(x.Addr)
		if err == nil && x.Role == "data" && u.Scheme == "https" && site != nil && site.Hostname() != "" && under(u.Hostname(), site.Hostname()) {
			l = append(l, dirNode{x.ID, x.Name, "https://" + u.Host})
		}
	}
	slices.SortFunc(l, func(a, b dirNode) int { return cmpStr(a.Name, b.Name) })
	return l
}

func (n *Node) directory() any {
	return map[string]any{"site": n.fsm.Get().Site, "nodes": n.reachable()}
}

func under(host, rp string) bool { return host == rp || strings.HasSuffix(host, "."+rp) }

func reqHost(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		h = strings.Trim(r.Host, "[]")
	}
	return strings.ToLower(h)
}

func (p *panel) site() (full, host string) {
	full = p.n.fsm.Get().Site
	if u, err := url.Parse(full); err == nil {
		host = u.Hostname()
	}
	return
}

// origin: strona panelu albo ten sam adres, pod którym działa ten serwer.
func (p *panel) origin(r *http.Request) (string, bool) {
	o := r.Header.Get("Origin")
	if site, _ := p.site(); o != "" && o == site {
		return o, true
	}
	u, err := url.Parse(o)
	return o, err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// safe: hasło nie może iść otwartym tekstem przez internet.
func safe(r *http.Request) bool {
	ip := net.ParseIP(reqHost(r))
	return isHTTPS(r) || reqHost(r) == "localhost" || ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

func (p *panel) cookie(w http.ResponseWriter, r *http.Request, v string, age int) {
	c := http.Cookie{Name: "jdb", Value: v, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: age, Secure: isHTTPS(r)}
	if _, d := p.site(); d != "" && under(reqHost(r), d) {
		c.Domain = d // jedno logowanie na wszystkie serwery
	}
	http.SetCookie(w, &c)
}

func (p *panel) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/json")
	h.Add("Vary", "Origin")
	o, ours := p.origin(r)
	if ours {
		h.Set("Access-Control-Allow-Origin", o)
		h.Set("Access-Control-Allow-Credentials", "true")
		h.Set("Access-Control-Allow-Headers", "Content-Type, X-JDB")
		h.Set("Access-Control-Allow-Methods", "GET, POST")
		h.Set("Access-Control-Max-Age", "3600")
	}
	if r.Method == "OPTIONS" {
		w.WriteHeader(204)
		return
	}
	out, err := p.route(w, r, ours)
	if err != nil {
		fail(w, err)
		return
	}
	if out == nil {
		out = map[string]bool{"ok": true}
	}
	json.NewEncoder(w).Encode(out)
}

type panelReq struct {
	User      string          `json:"user"`
	Pass      string          `json:"pass"`
	New       string          `json:"new"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	On        bool            `json:"on"`
	Challenge string          `json:"challenge"`
	Cred      json.RawMessage `json:"cred"`
	Do        Req             `json:"do"`
}

func (p *panel) route(w http.ResponseWriter, r *http.Request, ours bool) (any, error) {
	path := r.PathValue("path")
	var in panelReq
	if r.Method == "POST" {
		if !ours || r.Header.Get("X-JDB") != "1" {
			return nil, httpErr{403, "Zapytanie nie pochodzi z panelu."}
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			return nil, bad("Nieprawidłowe zapytanie.")
		}
		switch path {
		case "login", "passkey/start", "passkey/login":
			if !safe(r) {
				return nil, httpErr{403, "Otwórz panel przez https://. Tędy hasło poszłoby otwartym tekstem."}
			}
		}
		switch path {
		case "login":
			return nil, p.login(w, r, in)
		case "passkey/start":
			return p.keyStart(r)
		case "passkey/login":
			return nil, p.keyLogin(w, r, in)
		case "logout":
			p.cookie(w, r, "", -1)
			return nil, nil
		}
	} else if r.Method != "GET" {
		return nil, httpErr{405, "Zła metoda."}
	}
	var a account
	found := false
	for _, c := range r.CookiesNamed("jdb") {
		if x, exp, ok := p.n.who(c.Value); ok {
			a, found = x, true
			if time.Until(time.Unix(exp, 0)) < sessionFor/2 {
				p.cookie(w, r, p.n.ticket(a), int(sessionFor.Seconds()))
			}
			break
		}
	}
	if !found {
		return nil, httpErr{401, "Zaloguj się."}
	}
	if r.Method == "GET" {
		switch path {
		case "status":
			return p.status(a), nil
		case "admin":
			return map[string]string{"text": adminDoc}, nil
		case "job":
			return p.poll(r.URL.Query().Get("id"))
		}
		return nil, httpErr{404, "Nie ma takiego adresu."}
	}
	renew := func(err error) (any, error) { // własna sesja przeżywa zmianę, która kończy pozostałe
		if err == nil {
			a, _ = p.n.account(a.Name)
			p.cookie(w, r, p.n.ticket(a), int(sessionFor.Seconds()))
		}
		return nil, err
	}
	switch path {
	case "do":
		return p.do(a, in)
	case "me/password":
		if err := p.confirm(a, in.Pass); err != nil {
			return nil, err
		}
		if err := a.setPass(in.New); err != nil {
			return nil, err
		}
		return renew(p.n.saveUser(a))
	case "me/logout-all":
		a.Epoch++
		return renew(p.n.saveUser(a))
	case "me/passkey/start":
		if err := p.confirm(a, in.Pass); err != nil {
			return nil, err
		}
		return p.keyNew(r, a, in.Name)
	case "me/passkey/add":
		return nil, p.keyAdd(r, a, in)
	case "me/passkey/delete":
		if err := p.confirm(a, in.Pass); err != nil {
			return nil, err
		}
		a.Keys = slices.DeleteFunc(a.Keys, func(k passkey) bool { return k.ID == in.ID })
		a.OnlyKey = a.OnlyKey && len(a.Keys) > 0
		return nil, p.n.saveUser(a)
	case "me/only-passkey":
		if err := p.confirm(a, in.Pass); err != nil {
			return nil, err
		}
		if in.On && len(a.Keys) == 0 {
			return nil, bad("Najpierw dodaj passkey.")
		}
		a.OnlyKey = in.On
		return nil, p.n.saveUser(a)
	case "access/add":
		if err := p.confirm(a, in.Pass); err != nil {
			return nil, err
		}
		log.Printf("panel: %s dodaje klucz dostępu do %s", a.Name, in.Name)
		k, err := p.n.addAccess(in.Name, in.New)
		return map[string]string{"key": k}, err
	case "access/delete":
		return nil, p.n.apply(state.Cmd{Op: "access", Access: &state.Access{ID: in.ID}})
	case "users/add", "users/delete":
		if err := p.confirm(a, in.Pass); err != nil {
			return nil, err
		}
		if path == "users/delete" {
			if in.User == a.Name {
				return nil, bad("Nie możesz usunąć własnego konta.")
			}
			log.Printf("panel: %s usuwa konto %s", a.Name, in.User)
			return nil, p.n.dropUser(in.User)
		}
		if _, ok := p.n.account(in.User); ok {
			return nil, bad("Takie konto już istnieje.")
		}
		pass, err := p.n.resetUser(in.User)
		log.Printf("panel: %s dodaje konto %s", a.Name, in.User)
		return map[string]string{"pass": pass}, err
	}
	return nil, httpErr{404, "Nie ma takiego adresu."}
}

// --- logowanie ---

func (p *panel) check(a account, pass string) bool {
	p.argon <- struct{}{}
	defer func() { <-p.argon }()
	if a.Hash == nil { // ten sam czas dla nieistniejącego konta
		a.Salt = make([]byte, 16)
	}
	return subtle.ConstantTimeCompare(passHash(pass, a.Salt), a.Hash) == 1
}

func (p *panel) login(w http.ResponseWriter, r *http.Request, in panelReq) error {
	ip, acc := guard.Net(guard.ClientIP(r)), "u/"+in.User
	if err := p.guard.Check(ip, acc); err != nil {
		return err
	}
	if len(in.Pass) > 200 || len(in.User) > 32 {
		return httpErr{401, "Zły login lub hasło."}
	}
	a, ok := p.n.account(in.User)
	if !p.check(a, in.Pass) || !ok {
		p.guard.Fail(ip, guard.PerIP)
		p.guard.Fail(acc, guard.PerAccount)
		log.Printf("panel: nieudane logowanie z %s", guard.ClientIP(r))
		return httpErr{401, "Zły login lub hasło."}
	}
	p.guard.OK(ip, acc)
	if a.OnlyKey {
		return httpErr{403, "To konto loguje się tylko passkeyem."}
	}
	p.open(w, r, a, "hasłem")
	return nil
}

func (p *panel) open(w http.ResponseWriter, r *http.Request, a account, how string) {
	log.Printf("panel: %s zalogowany(-a) %s z %s", a.Name, how, guard.ClientIP(r))
	p.cookie(w, r, p.n.ticket(a), int(sessionFor.Seconds()))
}

// confirm: hasło jeszcze raz przed zmianą, której sama sesja nie powinna wystarczyć.
func (p *panel) confirm(a account, pass string) error {
	k := "c/" + a.Name
	if err := p.guard.Check(k); err != nil {
		return err
	}
	if !p.check(a, pass) {
		p.guard.Fail(k, guard.PerIP)
		return httpErr{403, "Złe hasło."}
	}
	p.guard.OK(k)
	return nil
}

// --- passkey ---

type waUser struct {
	a  account
	rp string
}

func handleOf(name string) []byte {
	h := sha256.Sum256([]byte("junk-db/passkey/" + name))
	return h[:]
}
func (w waUser) WebAuthnID() []byte          { return handleOf(w.a.Name) }
func (w waUser) WebAuthnName() string        { return w.a.Name }
func (w waUser) WebAuthnDisplayName() string { return w.a.Name }
func (w waUser) WebAuthnCredentials() (o []webauthn.Credential) {
	for _, k := range w.a.Keys {
		var c webauthn.Credential
		if k.RP == w.rp && json.Unmarshal(k.Cred, &c) == nil {
			o = append(o, c)
		}
	}
	return
}

// relying: passkey należy do domeny panelu, więc działa też na serwerach pod nią.
func (p *panel) relying(r *http.Request) (*webauthn.WebAuthn, string, error) {
	o, ok := p.origin(r)
	u, err := url.Parse(o)
	if !ok || err != nil || net.ParseIP(u.Hostname()) != nil || u.Scheme != "https" && u.Hostname() != "localhost" {
		return nil, "", bad("Passkey działa tylko, gdy panel jest otwarty przez https:// i domenę.")
	}
	rp := strings.ToLower(u.Hostname())
	if _, s := p.site(); s != "" && under(rp, s) {
		rp = s
	}
	wa, err := webauthn.New(&webauthn.Config{RPID: rp, RPDisplayName: "junk-db", RPOrigins: []string{o},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired}})
	return wa, rp, err
}

func (p *panel) begin(c ceremony) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for k, x := range p.wait {
		if now.After(x.exp) || len(p.wait) > 5000 {
			delete(p.wait, k)
		}
	}
	c.exp = now.Add(3 * time.Minute)
	p.wait[c.data.Challenge] = c
}

// take oddaje operację tylko raz, więc odpowiedzi nie da się powtórzyć.
func (p *panel) take(challenge, user string) (ceremony, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.wait[challenge]
	if !ok || c.user != user || time.Now().After(c.exp) {
		return c, bad("Minął czas na potwierdzenie. Spróbuj jeszcze raz.")
	}
	delete(p.wait, challenge)
	return c, nil
}

func (p *panel) keyNew(r *http.Request, a account, name string) (any, error) {
	if len(a.Keys) >= 20 {
		return nil, bad("Masz już 20 passkeyów. Usuń któryś.")
	}
	wa, rp, err := p.relying(r)
	if err != nil {
		return nil, err
	}
	u := waUser{a, rp}
	var ex []protocol.CredentialDescriptor
	for _, c := range u.WebAuthnCredentials() {
		ex = append(ex, c.Descriptor())
	}
	o, s, err := wa.BeginRegistration(u, webauthn.WithExclusions(ex))
	if err != nil {
		return nil, err
	}
	p.begin(ceremony{user: a.Name, name: name, rp: rp, data: *s})
	return o, nil
}

func (p *panel) keyAdd(r *http.Request, a account, in panelReq) error {
	c, err := p.take(in.Challenge, a.Name)
	if err != nil {
		return err
	}
	wa, rp, err := p.relying(r)
	if err != nil {
		return err
	}
	x, err := protocol.ParseCredentialCreationResponseBody(bytes.NewReader(in.Cred))
	if err != nil || rp != c.rp {
		return bad("Przeglądarka zwróciła nieprawidłowy passkey.")
	}
	cr, err := wa.CreateCredential(waUser{a, rp}, c.data, x)
	if err != nil {
		return bad("Passkey odrzucony: " + err.Error())
	}
	b, err := json.Marshal(cr)
	if err != nil {
		return err
	}
	name := []rune(strings.TrimSpace(c.name))
	if len(name) == 0 {
		name = []rune("passkey")
	}
	a.Keys = append(a.Keys, passkey{hexed(6), string(name[:min(len(name), 40)]), rp, time.Now().UnixMilli(), b})
	log.Printf("panel: %s dodaje passkey", a.Name)
	return p.n.saveUser(a)
}

func (p *panel) keyStart(r *http.Request) (any, error) {
	if err := p.guard.Check(guard.Net(guard.ClientIP(r))); err != nil {
		return nil, err
	}
	wa, rp, err := p.relying(r)
	if err != nil {
		return nil, err
	}
	o, s, err := wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, err
	}
	p.begin(ceremony{rp: rp, data: *s})
	return o, nil
}

func (p *panel) keyLogin(w http.ResponseWriter, r *http.Request, in panelReq) error {
	ip := guard.Net(guard.ClientIP(r))
	if err := p.guard.Check(ip); err != nil {
		return err
	}
	c, err := p.take(in.Challenge, "")
	if err != nil {
		return err
	}
	var a account
	err = func() error {
		wa, rp, err := p.relying(r)
		if err != nil {
			return err
		}
		x, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(in.Cred))
		if err != nil {
			return err
		}
		if rp != c.rp {
			return errors.New("inna domena")
		}
		_, cr, err := wa.ValidatePasskeyLogin(func(_, handle []byte) (webauthn.User, error) {
			for _, y := range p.n.accounts() {
				if bytes.Equal(handleOf(y.Name), handle) {
					a = y
					return waUser{y, rp}, nil
				}
			}
			return nil, errors.New("nieznane konto")
		}, c.data, x)
		if err != nil {
			return err
		}
		if cr.Authenticator.CloneWarning { // licznik mają tylko klucze sprzętowe
			return errors.New("licznik klucza się cofnął")
		}
		if cr.Authenticator.SignCount > 0 {
			for i, k := range a.Keys {
				var old webauthn.Credential
				if json.Unmarshal(k.Cred, &old) == nil && bytes.Equal(old.ID, cr.ID) {
					if a.Keys[i].Cred, err = json.Marshal(cr); err != nil {
						return err
					}
				}
			}
			return p.n.saveUser(a)
		}
		return nil
	}()
	if err != nil {
		p.guard.Fail(ip, guard.PerIP)
		log.Printf("panel: odrzucony passkey z %s: %v", guard.ClientIP(r), err)
		return httpErr{401, "Ten passkey nie pasuje do żadnego konta."}
	}
	p.guard.OK(ip)
	p.open(w, r, a, "passkeyem")
	return nil
}

// --- stan i polecenia ---

type panelNode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr"`
	Role string `json:"role"`
	Ver  string `json:"ver"`
	Age  int64  `json:"age"` // sekundy od ostatniego kontaktu; -1 = brak
}

type panelDB struct {
	state.DB
	Secret bool              `json:"secret,omitempty"` // przesłania zaszyfrowane hasła
	Stats  map[string]DBStat `json:"stats"`
}

func (p *panel) status(a account) any {
	n := p.n
	s := n.fsm.Get()
	seen, now := map[string]NodeStat{}, time.Now()
	leased := n.leased()
	if leased {
		if r, err := n.call("beat-view", struct{}{}); err == nil {
			seen = r.Seen
			if !r.Now.IsZero() {
				now = r.Now
			}
		}
	}
	_, lead := n.raft.LeaderWithID()
	nodes := []panelNode{}
	for _, x := range s.Nodes {
		v := panelNode{x.ID, x.Name, x.Addr, x.Role, "", -1}
		if b, ok := seen[x.ID]; ok {
			v.Ver, v.Age = b.Ver, max(0, int64(now.Sub(b.Seen)/time.Second))
		}
		nodes = append(nodes, v)
	}
	slices.SortFunc(nodes, func(a, b panelNode) int { return cmpStr(a.Name, b.Name) })
	dbs := []panelDB{}
	for _, d := range s.DBs {
		v := panelDB{DB: d, Stats: map[string]DBStat{}}
		for id, b := range seen {
			if st, ok := b.DBs[d.Name]; ok {
				v.Stats[id] = st
			}
		}
		dbs = append(dbs, v)
	}
	slices.SortFunc(dbs, func(a, b panelDB) int { return cmpStr(a.Name, b.Name) })
	type key struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		RP      string `json:"rp"`
		Created int64  `json:"created"`
	}
	keys := []key{}
	for _, k := range a.Keys {
		keys = append(keys, key{k.ID, k.Name, k.RP, k.Created})
	}
	users := []string{}
	for _, u := range n.accounts() {
		users = append(users, u.Name)
	}
	var to any
	if len(s.Backup) > 0 {
		var t backup.Target
		if b, err := open(n.cfg.DataKey, "\x00backup", s.Backup); err == nil && json.Unmarshal(b, &t) == nil {
			to = map[string]any{"url": t.URL, "keep": t.Keep, "junkcloud": len(t.Nodes) > 0}
		}
	}
	acc := []state.Access{}
	for _, x := range s.Access {
		x.Hash = ""
		acc = append(acc, x)
	}
	slices.SortFunc(acc, func(a, b state.Access) int { return a.Created.Compare(b.Created) })
	n.mu.Lock()
	latest := n.latest
	n.mu.Unlock()
	if !update.Newer(latest, Version) {
		latest = ""
		for _, x := range nodes { // ten serwer jest już nowy, ale inne nie
			if update.Newer(Version, x.Ver) {
				latest = Version
			}
		}
	}
	return map[string]any{"access": acc, "latest": latest, "update": s.Update, "me": map[string]any{"name": a.Name, "only_key": a.OnlyKey, "keys": keys}, "users": users,
		"node": n.mesh.ID, "shift": n.cfg.Shift, "leader": lead, "quorum": leased, "site": s.Site, "nodes": nodes, "dbs": dbs, "backup": to}
}

// do uruchamia polecenie. Długie (kopia dużej bazy) wracają z numerem, o który
// strona dopytuje: proxy po drodze zrywają zapytania po minucie.
func (p *panel) do(a account, in panelReq) (any, error) {
	q := in.Do
	switch q.Cmd {
	case "public-off", "ca", "create", "restore", "members", "spare", "switch", "url", "backup", "backups", "invite", "update-check", "update-stop":
	case "backup-to", "drop", "rescue", "update", "public", "remove":
		if err := p.confirm(a, in.Pass); err != nil {
			return nil, err
		}
		if q.Cmd == "backup-to" && !strings.HasPrefix(q.Target.URL, "https://") {
			return nil, bad("Z panelu można ustawić tylko adres https://. Folder na serwerze ustaw poleceniem backup-to.")
		}
	default:
		return nil, bad("Nieznane polecenie.")
	}
	if q.Cmd != "backups" && q.Cmd != "url" {
		log.Printf("panel: %s: %s %s", a.Name, q.Cmd, q.Name)
	}
	j := &job{at: time.Now(), done: make(chan struct{})}
	go func() {
		defer close(j.done)
		defer func() {
			if e := recover(); e != nil {
				j.err = fmt.Errorf("błąd wewnętrzny: %v", e)
			}
		}()
		if q.Cmd == "backups" {
			_, s, err := p.n.target()
			if err != nil {
				j.err = err
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			l, err := s.List(ctx, "")
			if l == nil {
				l = []backup.Item{}
			}
			j.out, j.err = l, err
			return
		}
		t, err := p.n.do(q)
		j.out, j.err = t, err
	}()
	id := hexed(16)
	p.mu.Lock()
	for k, x := range p.jobs {
		if time.Since(x.at) > 24*time.Hour {
			delete(p.jobs, k)
		}
	}
	p.jobs[id] = j
	p.mu.Unlock()
	return p.await(id, j)
}

func (p *panel) poll(id string) (any, error) {
	p.mu.Lock()
	j := p.jobs[id]
	p.mu.Unlock()
	if j == nil {
		return nil, httpErr{404, "Ten serwer nie zna tego zadania. Sprawdź na liście, czy się udało."}
	}
	return p.await(id, j)
}

func (p *panel) await(id string, j *job) (any, error) {
	select {
	case <-j.done:
		if j.err != nil {
			return nil, j.err
		}
		return map[string]any{"result": j.out}, nil
	case <-time.After(10 * time.Second):
		return map[string]any{"job": id}, nil
	}
}
