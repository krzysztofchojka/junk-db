package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerify(t *testing.T) {
	k, key, _ := ed25519.GenerateKey(nil)
	der, _ := x509.MarshalPKIXPublicKey(k)
	pub = base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	defer func() { pub = "" }()
	pack := []byte("paczka")
	mk := func(v string) envelope {
		ver := []byte(v + "\n")
		s := fmt.Appendf(nil, "%x  VERSION\n%x  %s\n", sha256.Sum256(ver), sha256.Sum256(pack), asset())
		return envelope{s, ed25519.Sign(key, s), ver}
	}
	raw := func(e envelope, p []byte) []byte { b, _ := json.Marshal(e); return append(append(b, '\n'), p...) }
	if v, p, err := read(raw(mk("1.2.0"), pack), "1.1.9"); err != nil || v != "1.2.0" || string(p) != "paczka" {
		t.Fatal(v, err)
	}
	for what, x := range map[string]struct {
		b   []byte
		cur string
	}{
		"ta sama wersja": {raw(mk("1.2.0"), pack), "1.2.0"},
		"cofnięcie":      {raw(mk("1.2.0"), pack), "1.10.0"},
		"wersja robocza": {raw(mk("1.2.0"), pack), "1.0.0-dev"},
		"podmiana":       {raw(mk("1.2.0"), []byte("wirus")), "1.0.0"},
		"cudza wersja":   {raw(func() envelope { e := mk("1.2.0"); e.Version = []byte("9.9.9\n"); return e }(), pack), "1.0.0"},
		"zły podpis":     {raw(func() envelope { e := mk("1.2.0"); e.Sums = append(e.Sums, '\n'); return e }(), pack), "1.0.0"},
		"śmieci":         {[]byte("x"), "1.0.0"},
	} {
		if _, _, err := read(x.b, x.cur); err == nil {
			t.Errorf("%s: przeszło", what)
		}
	}
	e := mk("1.3.0")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
		case "VERSION":
			w.Write(e.Version)
		case "SHA256SUMS":
			w.Write(e.Sums)
		case "SHA256SUMS.sig":
			w.Write(e.Sig)
		}
	}))
	defer s.Close()
	old := base
	base = s.URL
	defer func() { base = old }()
	if v, err := Latest(context.Background()); err != nil || v != "1.3.0" {
		t.Fatal(v, err)
	}
}
