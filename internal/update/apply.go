package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const service = "junk-db.service"

// swap podmienia program jednym ruchem, a poprzedni zostawia obok jako .old.
func swap(exe string, bin []byte, version string) error {
	tmp := exe + ".new"
	os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = f.Write(bin)
	err = errors.Join(err, f.Chmod(0o755), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	// Czy w ogóle rusza na tym komputerze i jest tym, za co się podaje.
	c, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	out, err := exec.CommandContext(c, tmp, "version").Output()
	if err != nil {
		return fmt.Errorf("nowa wersja się nie uruchamia: %w", err)
	}
	if s := strings.TrimSpace(string(out)); s != version {
		return fmt.Errorf("paczka %s zawiera wersję %s", version, short(errors.New(s)))
	}
	os.Remove(exe + ".old")
	if err := os.Link(exe, exe+".old"); err != nil {
		return err
	}
	if err := os.Rename(tmp, exe); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(exe)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func systemctl(a ...string) (string, error) {
	b, err := exec.Command("systemctl", a...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("systemctl %s: %s", a[0], bytes.TrimSpace(b))
	}
	return strings.TrimSpace(string(b)), err
}

// Apply działa jako root z jednostki junk-db-update.service. Folder danych
// należy do usługi, więc niczemu stamtąd nie ufa: czyta plik raz do pamięci,
// sprawdza podpis i wersję, a zapisuje tylko w folderach roota.
func Apply(version string) error {
	raw, err := grab(filepath.Join(dataDir, "updates", "apply"), maxMeta+maxPack)
	if errors.Is(err, os.ErrNotExist) {
		return nil // usługa posprzątała po sobie
	}
	if err != nil {
		return err
	}
	v, pack, err := read(raw, version)
	if err != nil {
		return err
	}
	bin, unit, err := unpack(pack)
	if err != nil {
		return err
	}
	log.Printf("aktualizacja %s → %s", version, v)
	err = install(v, bin, unit)
	r := result{Version: v}
	if err != nil {
		r.Error = short(err)
	}
	b, _ := json.Marshal(r)
	if e := os.WriteFile(filepath.Join(resultDir, "result"), b, 0o644); e == nil {
		os.Chmod(filepath.Join(resultDir, "result"), 0o644) // niezależnie od umask
	}
	return err
}

// grab czyta zwykły plik; dowiązania, potoki i urządzenia odrzuca.
func grab(p string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, errors.New("to nie jest paczka aktualizacji")
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

func putUnits(m map[string][]byte) error {
	for n, b := range m {
		p := filepath.Join(unitDir, n)
		if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, b) {
			continue
		}
		if err := save(p, b); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o644); err != nil {
			return err
		}
	}
	_, err := systemctl("daemon-reload")
	return err
}

func install(v string, bin []byte, unit map[string][]byte) error {
	old := map[string][]byte{}
	for n := range unit {
		if b, err := os.ReadFile(filepath.Join(unitDir, n)); err == nil {
			old[n] = b
		}
	}
	if err := swap(binPath, bin, v); err != nil {
		return err
	}
	err := putUnits(unit)
	if err == nil {
		err = restart(v)
	}
	if err == nil {
		log.Printf("działa wersja %s", v)
		return nil
	}
	log.Printf("wersja %s nie działa, wracam do poprzedniej: %v", v, err)
	e := os.Rename(binPath+".old", binPath)
	e = errors.Join(e, putUnits(old))
	_, e2 := systemctl("restart", service)
	if e = errors.Join(e, e2); e != nil {
		return fmt.Errorf("%w; powrót do poprzedniej też się nie udał: %w", err, e)
	}
	return fmt.Errorf("nowa wersja nie wstała, przywrócono poprzednią: %w", err)
}

// startFor: tyle ma program, żeby wstać i zobaczyć sieć. Wywrócony widać od razu
// po zmianie numeru procesu.
const startFor = 4 * time.Minute

func restart(v string) error {
	from := time.Now()
	if _, err := systemctl("restart", service); err != nil {
		return err
	}
	pid := func() string {
		s, err := systemctl("show", "-p", "ActiveState", "-p", "MainPID", service)
		if err != nil || !strings.Contains(s, "ActiveState=active") {
			return ""
		}
		return s
	}
	first := pid()
	ok := time.Time{}
	for time.Since(from) < startFor {
		time.Sleep(time.Second)
		if p := pid(); p == "" || p != first {
			return errors.New("program kończy pracę zaraz po starcie")
		}
		if ok.IsZero() {
			p := filepath.Join(dataDir, "updates", "ok")
			st, err := os.Lstat(p)
			if b, e := grab(p, 100); err == nil && e == nil && string(b) == v && st.ModTime().After(from) {
				ok = time.Now()
			}
		} else if time.Since(ok) > 5*time.Second {
			return nil
		}
	}
	return errors.New("program nie zgłosił gotowości")
}
