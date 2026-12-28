// Package guard spowalnia zgadywanie haseł: po kilku błędach każda kolejna
// próba wymaga coraz dłuższej przerwy.
package guard

import (
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// Rule: po Free błędach przerwa First, potem dwa razy dłuższa, najwyżej Max.
type Rule struct {
	Free       int
	First, Max time.Duration
}

var (
	// PerIP: jeden adres. Łapie też spam na wiele kont naraz.
	PerIP = Rule{5, 10 * time.Second, 15 * time.Minute}
	// PerAccount: konto atakowane z wielu adresów. Najwyżej minuta, bo tę
	// przerwę może wywołać obcy, a czeka na nią także właściciel.
	PerAccount = Rule{5, 5 * time.Second, time.Minute}
)

// Wait to odmowa z czasem do następnej próby.
type Wait time.Duration

func (w Wait) Seconds() int { return int(time.Duration(w)/time.Second) + 1 }
func (w Wait) Error() string {
	return fmt.Sprintf("Za dużo prób logowania, odczekaj %d s.", w.Seconds())
}

type entry struct {
	n           int
	until, last time.Time
}

type Guard struct {
	mu  sync.Mutex
	m   map[string]*entry
	now func() time.Time
}

func New() *Guard {
	return &Guard{m: map[string]*entry{}, now: time.Now}
}

// Check zwraca Wait, gdy któryś z kluczy ma przerwę.
func (g *Guard) Check(keys ...string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var d time.Duration
	for _, k := range keys {
		if e := g.m[k]; e != nil {
			d = max(d, e.until.Sub(g.now()))
		}
	}
	if d > 0 {
		return Wait(d)
	}
	return nil
}

// Fail zapisuje błąd. Zwraca true, gdy właśnie on zaczął serię przerw.
func (g *Guard) Fail(k string, r Rule) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if len(g.m) > 10000 { // tylko stare: zalew nazw nie może skasować cudzej blokady
		for x, e := range g.m {
			if now.Sub(e.last) > time.Hour {
				delete(g.m, x)
			}
		}
	}
	e := g.m[k]
	if e == nil {
		if len(g.m) > 200000 {
			return false
		}
		e = &entry{}
		g.m[k] = e
	}
	if now.Sub(e.last) > 24*time.Hour {
		e.n = 0
	}
	e.last = now
	if e.n++; e.n < r.Free {
		return false
	}
	e.until = now.Add(min(r.Max, r.First<<min(e.n-r.Free, 10)))
	return e.n == r.Free
}

// OK zeruje liczniki po udanym logowaniu.
func (g *Guard) OK(keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range keys {
		delete(g.m, k)
	}
}

// ClientIP: nagłówek od reverse proxy liczy się tylko z sieci prywatnej.
func ClientIP(r *http.Request) string {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(h)
	if x := net.ParseIP(r.Header.Get("X-Real-IP")); x != nil && ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		return x.String()
	}
	return h
}

// Net to klucz adresu. W IPv6 jeden klient ma całą sieć /64.
func Net(s string) string {
	if ip := net.ParseIP(s); ip != nil {
		if s = ip.String(); ip.To4() == nil {
			s = ip.Mask(net.CIDRMask(64, 128)).String()
		}
	}
	return "ip/" + s
}
