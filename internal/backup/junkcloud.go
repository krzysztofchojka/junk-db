package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Node to serwer junk-cloud z jego publicznej listy.
type Node struct {
	ID string `json:"id"`
	S3 string `json:"s3"`
}

var client = &http.Client{Timeout: 8 * time.Second}

func getJSON(ctx context.Context, u string, v any) error {
	r, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	a, err := client.Do(r)
	if err != nil {
		return err
	}
	defer a.Body.Close()
	if a.StatusCode != 200 {
		return fmt.Errorf("%s: HTTP %d", u, a.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(a.Body, 1<<20)).Decode(v)
}

// directory pobiera listę serwerów od strony panelu albo dowolnego serwera.
func directory(ctx context.Context, base string) (l []Node, err error) {
	for _, p := range []string{"/nodes.json", "/-/v1/nodes"} {
		var d struct {
			Site    string   `json:"site"`
			Nodes   []Node   `json:"nodes"`
			Revoked []string `json:"revoked"`
		}
		if err = getJSON(ctx, base+p, &d); err != nil {
			continue
		}
		site, _ := url.Parse(d.Site)
		for _, n := range d.Nodes {
			// Tylko serwery spod domeny panelu i o tym samym protokole: lista
			// nie może wysłać kopii pod obcy adres.
			u, e := url.Parse(n.S3)
			if e == nil && site != nil && site.Hostname() != "" && n.ID != "" && u.Scheme == site.Scheme &&
				(u.Hostname() == site.Hostname() || strings.HasSuffix(u.Hostname(), "."+site.Hostname())) {
				l = append(l, Node{n.ID, u.Scheme + "://" + u.Host})
			}
		}
		if len(l) > 0 {
			return l, nil
		}
		err = errors.New("lista serwerów jest pusta")
	}
	return nil, err
}

func base(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// Discover sprawdza, czy pod adresem jest junk-cloud. Jeśli tak, zapamiętuje
// jego serwery; zwykłe S3 zostawia bez zmian.
func Discover(ctx context.Context, t *Target) {
	if t.Nodes = nil; strings.HasPrefix(t.URL, "http") {
		t.Nodes, _ = directory(ctx, base(t.URL))
	}
}

var last sync.Map // adres z ustawień → ostatnia pobrana lista

// fastest zwraca najszybszy działający serwer. Listę podaje strona, a gdy leży,
// którykolwiek z zapamiętanych serwerów.
func fastest(ctx context.Context, t Target) (string, error) {
	known := t.Nodes
	if l, ok := last.Load(t.URL); ok {
		known = l.([]Node)
	}
	l, err := directory(ctx, base(t.URL))
	for i := 0; err != nil && i < len(known); i++ {
		l, err = directory(ctx, known[i].S3)
	}
	if err != nil {
		l = known
	} else {
		last.Store(t.URL, l)
	}
	type res struct {
		url string
		d   time.Duration
	}
	c := make(chan res, len(l))
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, n := range l {
		go func() {
			best := time.Duration(-1)
			for i := range 3 { // pierwsze zapytanie zestawia połączenie
				var p struct {
					Node string `json:"node"`
				}
				at := time.Now()
				if getJSON(pctx, n.S3+"/-/ping", &p) != nil || p.Node != n.ID {
					best = -1
					break
				}
				if d := time.Since(at); i > 0 && (best < 0 || d < best) {
					best = d
				}
			}
			c <- res{n.S3, best}
		}()
	}
	var best res
	for range l {
		r := <-c
		if r.d < 0 {
			continue
		}
		if best.url == "" { // ktoś działa: na resztę czekamy już tylko chwilę
			time.AfterFunc(time.Second, cancel)
		}
		if best.url == "" || r.d < best.d {
			best = r
		}
	}
	if best.url == "" {
		return "", errors.New("żaden serwer junk-cloud nie odpowiada")
	}
	return best.url, nil
}
