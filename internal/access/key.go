// Package access opisuje klucz, którym aplikacja spoza sieci łączy się z jedną
// bazą przez HTTPS.
package access

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strings"
)

type Key struct {
	URLs   []string `json:"u"` // serwery znane przy tworzeniu klucza
	DB     string   `json:"n"`
	Engine string   `json:"e"`
	Port   int      `json:"p"`
	ID     string   `json:"i"`
	Secret string   `json:"s"`
}

const prefix = "jdbc1."

func (k Key) String() string {
	b, _ := json.Marshal(k)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

func (k Key) Auth() string { return "Bearer " + k.ID + "." + k.Secret }

func Parse(s string) (k Key, err error) {
	x, ok := strings.CutPrefix(strings.TrimSpace(s), prefix)
	b, err := base64.RawURLEncoding.DecodeString(x)
	if err == nil {
		err = json.Unmarshal(b, &k)
	}
	if !ok || err != nil || len(k.URLs) == 0 || k.ID == "" {
		return k, errors.New("to nie jest klucz dostępu junk-db (zaczyna się od jdbc1.)")
	}
	for _, u := range k.URLs {
		if !Safe(u) {
			return k, errors.New("klucz zawiera adres bez szyfrowania: " + u)
		}
	}
	return k, nil
}

// Safe: klucz i dane idą tylko przez HTTPS; wyjątkiem jest ten sam komputer.
func Safe(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && ip != nil && ip.IsLoopback()
}
