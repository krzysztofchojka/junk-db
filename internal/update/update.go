// Package update podnosi wersję programu z panelu. Zaufanie opiera się wyłącznie
// na podpisie wydania: ani serwer sieci, ani GitHub, ani nikt po drodze nie
// wymusi instalacji czegoś, czego nie podpisał klucz wydań, ani cofnięcia do
// starszej, dziurawej wersji.
package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed release.pub
var embedded []byte

// Do podmiany przez -ldflags -X w testach i forkach: pub to klucz publiczny
// (PEM w base64), base to adres wydań.
var (
	pub  string
	base = "https://github.com/krzysztofchojka/junk-db/releases"
)

// Miejsca instalacji z install.sh.
const (
	binPath   = "/usr/local/bin/junk-db"
	unitDir   = "/etc/systemd/system"
	resultDir = "/run/junk-db-update"
	dataDir   = "/var/lib/junk-db"

	maxMeta = 64 << 10
	maxPack = 64 << 20
	maxFile = 256 << 20
)

// envelope poprzedza paczkę. Sums to podpisany SHA256SUMS; jest w nim skrót
// pliku VERSION, więc starego wydania nie da się przedstawić jako nowego.
type envelope struct {
	Sums    []byte `json:"sums"`
	Sig     []byte `json:"sig"`
	Version []byte `json:"version"`
}

func publicKey() (ed25519.PublicKey, error) {
	b := embedded
	if pub != "" {
		var err error
		if b, err = base64.StdEncoding.DecodeString(pub); err != nil {
			return nil, err
		}
	}
	p, _ := pem.Decode(b)
	if p == nil {
		return nil, errors.New("brak klucza wydań w programie")
	}
	k, err := x509.ParsePKIXPublicKey(p.Bytes)
	if err != nil {
		return nil, err
	}
	e, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("klucz wydań ma zły rodzaj")
	}
	return e, nil
}

// verify zwraca wersję z podpisanego spisu.
func (e envelope) verify() (string, error) {
	k, err := publicKey()
	if err != nil {
		return "", err
	}
	if !ed25519.Verify(k, e.Sums, e.Sig) {
		return "", errors.New("podpis wydania się nie zgadza")
	}
	v := strings.TrimSpace(string(e.Version))
	if _, ok := parse(v); !ok || !e.has("VERSION", e.Version) {
		return "", errors.New("wydanie ma złą wersję")
	}
	return v, nil
}

func (e envelope) has(name string, b []byte) bool {
	h := sha256.Sum256(b)
	for l := range strings.Lines(string(e.Sums)) {
		if f := strings.Fields(l); len(f) == 2 && f[1] == name {
			return f[0] == hex.EncodeToString(h[:])
		}
	}
	return false
}

var semver = regexp.MustCompile(`^(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)

func parse(s string) (v [3]int, ok bool) {
	m := semver.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

// Newer: czy a jest nowsza od b. Wersje robocze nie są od niczego nowsze ani starsze.
func Newer(a, b string) bool {
	x, ok1 := parse(a)
	y, ok2 := parse(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func asset() string { return "junk-db-linux-" + runtime.GOARCH + ".tar.gz" }

func get(ctx context.Context, u string, limit int64) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		return nil, err
	}
	defer a.Body.Close()
	if a.StatusCode != 200 {
		return nil, fmt.Errorf("pobieranie %s: HTTP %d", path.Base(u), a.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(a.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("plik wydania jest za duży")
	}
	return b, err
}

func meta(ctx context.Context, from string) (e envelope, v string, err error) {
	for n, to := range map[string]*[]byte{"SHA256SUMS": &e.Sums, "SHA256SUMS.sig": &e.Sig, "VERSION": &e.Version} {
		if *to, err = get(ctx, from+"/"+n, maxMeta/8); err != nil {
			return
		}
	}
	v, err = e.verify()
	return
}

// Latest zwraca numer najnowszego podpisanego wydania.
func Latest(ctx context.Context) (string, error) {
	ctx, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	_, v, err := meta(ctx, base+"/latest/download")
	return v, err
}

// Fetch pobiera wydanie i odkłada je dla instalatora, który sprawdzi wszystko
// jeszcze raz.
func Fetch(ctx context.Context, version, current string) error {
	ctx, stop := context.WithTimeout(ctx, 10*time.Minute)
	defer stop()
	from := base + "/download/v" + version
	e, v, err := meta(ctx, from)
	if err != nil {
		return err
	}
	if v != version {
		return fmt.Errorf("wydanie %s podaje wersję %s", version, v)
	}
	pack, err := get(ctx, from+"/"+asset(), maxPack)
	if err != nil {
		return err
	}
	h, _ := json.Marshal(e)
	raw := append(append(h, '\n'), pack...)
	if _, _, err := read(raw, current); err != nil {
		return err
	}
	return save(filepath.Join(dataDir, "updates", "apply"), raw)
}

// read sprawdza paczkę w całości, zanim cokolwiek z niej zostanie rozpakowane.
func read(raw []byte, current string) (version string, pack []byte, err error) {
	h, pack, ok := bytes.Cut(raw, []byte("\n"))
	var e envelope
	if !ok || json.Unmarshal(h, &e) != nil {
		return "", nil, errors.New("to nie jest paczka aktualizacji")
	}
	if version, err = e.verify(); err != nil {
		return "", nil, err
	}
	if !Newer(version, current) {
		return "", nil, fmt.Errorf("wersja %s nie jest nowsza od %s", version, current)
	}
	if !e.has(asset(), pack) {
		return "", nil, errors.New("paczka jest uszkodzona albo dla innego systemu")
	}
	return version, pack, nil
}

var units = map[string]bool{"junk-db.service": true, "junk-db-update.service": true, "junk-db-update.path": true}

// unpack zwraca program i jednostki systemd; reszta paczki jest pomijana.
func unpack(pack []byte) (bin []byte, unit map[string][]byte, err error) {
	z, err := gzip.NewReader(bytes.NewReader(pack))
	if err != nil {
		return nil, nil, err
	}
	unit = map[string][]byte{}
	t := tar.NewReader(z)
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		n := path.Base(h.Name)
		if h.Typeflag != tar.TypeReg || h.Size > maxFile || n != "junk-db-linux-"+runtime.GOARCH && !units[n] {
			continue
		}
		b, err := io.ReadAll(t)
		if err != nil {
			return nil, nil, err
		}
		if units[n] {
			unit[n] = b
		} else {
			bin = b
		}
	}
	if len(bin) == 0 {
		return nil, nil, errors.New("w paczce nie ma programu")
	}
	return bin, unit, nil
}

// save zapisuje cały plik jednym ruchem.
func save(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".nowy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

func short(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

type result struct {
	Version string `json:"version"`
	Error   string `json:"error"`
}

// Can: czy ten serwer da się zaktualizować z panelu.
func Can(dir, version string) bool {
	exe, err := os.Executable()
	_, ok := parse(version)
	_, err2 := os.Stat(filepath.Join(unitDir, "junk-db-update.path"))
	return err == nil && err2 == nil && ok && exe == binPath && dir == dataDir
}

// Fault mówi, dlaczego instalator odrzucił tę wersję.
func Fault(version string, after time.Time) string {
	var r result
	p := filepath.Join(resultDir, "result")
	b, err := os.ReadFile(p)
	st, err2 := os.Stat(p)
	if err != nil || err2 != nil || st.ModTime().Before(after) || json.Unmarshal(b, &r) != nil || r.Version != version {
		return ""
	}
	return r.Error
}

// Healthy zostawia znak, że ta wersja wstała i widzi sieć: bez niego instalator
// przywróci poprzednią. Sprząta też zużytą paczkę.
func Healthy(version string) {
	d := filepath.Join(dataDir, "updates")
	os.Remove(filepath.Join(d, "apply"))
	save(filepath.Join(d, "ok"), []byte(version))
}

// Tried pamięta między startami, którą próbę ten serwer już zaczął.
func Tried(id string) bool {
	b, _ := os.ReadFile(filepath.Join(dataDir, "updates", "proba"))
	return string(b) == id
}
func Trying(id string) error { return save(filepath.Join(dataDir, "updates", "proba"), []byte(id)) }
