package mesh

import (
	"context"
	"sync"
	"time"
)

// Far: odległość serwera, do którego nie było jeszcze bezpośredniego połączenia.
const Far = time.Second

const pings = 6

// rtts pamięta ostatnie pomiary do każdego serwera. Liczy się najkrótszy: dłuższe
// biorą się z chwilowego obciążenia, a nie z odległości.
type rtts struct {
	mu sync.Mutex
	m  map[string][]time.Duration
}

func (r *rtts) add(id string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string][]time.Duration{}
	}
	l := append(r.m[id], d)
	r.m[id] = l[max(0, len(l)-pings):]
}

// RTT zwraca czas odpowiedzi serwera. Po zerwaniu połączenia zostaje ostatni znany.
func (m *Mesh) RTT(id string) time.Duration {
	m.rtt.mu.Lock()
	defer m.rtt.mu.Unlock()
	d := Far
	for _, x := range m.rtt.m[id] {
		d = min(d, x)
	}
	return d
}

func (m *Mesh) measure(ctx context.Context) {
	for ctx.Err() == nil {
		var wg sync.WaitGroup
		for _, p := range m.Peers() {
			if l := m.sessions(p.ID); p.ID != m.ID && len(l) > 0 {
				wg.Go(func() {
					if d, err := l[len(l)-1].Ping(); err == nil {
						m.rtt.add(p.ID, d)
					}
				})
			}
		}
		wg.Wait()
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}
