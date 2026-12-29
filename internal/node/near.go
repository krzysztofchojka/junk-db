package node

import (
	"log"
	"time"

	"junkdb/internal/state"
)

// Każdy zapis czeka na pełną kopię, więc powinna nią być najbliższa z aktualnych.
// Po awarii bywa nią dalsza; gdy bliższa wróci i nadrobi, baza przechodzi z powrotem.
const (
	nearFor  = time.Minute      // tyle bliższa kopia musi działać bez przerwy
	nearRest = 10 * time.Minute // najwyżej jedna taka zmiana na ten czas
)

// closer: różnica, którą widać w czasie zapisu, a nie zwykłe wahania.
func closer(a, b time.Duration) bool { return a+20*time.Millisecond < b && a*2 < b }

type copyOf struct {
	id  string
	rtt time.Duration
	lag int64
}

// nearest: najmniej spóźniona z tych, od których żadna nie jest wyraźnie bliżej.
func nearest(l []copyOf) (best copyOf) {
	if len(l) == 0 {
		return
	}
	first := l[0].rtt
	for _, x := range l {
		first = min(first, x.rtt)
	}
	for _, x := range l {
		if !closer(first, x.rtt) && (best.id == "" || x.lag < best.lag) {
			best = x
		}
	}
	return
}

// comeBack: czy zwolnić obecną pełną kopię, żeby zastąpiła ją bliższa z listy l.
func (r *run) comeBack(d state.DB, l []copyOf) bool {
	x := nearest(l)
	if d.Move != "" || x.id == "" || x.id == d.Sync || !closer(x.rtt, r.n.mesh.RTT(d.Sync)) {
		r.near = time.Time{}
		return false
	}
	if r.near.IsZero() {
		r.near = time.Now()
	}
	if time.Since(r.near) < nearFor || time.Since(r.swapped) < nearRest {
		return false
	}
	r.near, r.swapped = time.Time{}, time.Now()
	log.Printf("%s: kopia %.8s jest bliżej (%d ms zamiast %d ms), to ona będzie potwierdzać zapisy", r.name, x.id, x.rtt.Milliseconds(), r.n.mesh.RTT(d.Sync).Milliseconds())
	return true
}
