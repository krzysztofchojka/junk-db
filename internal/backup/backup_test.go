package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"testing"
)

func TestCrypt(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	for _, n := range []int{0, 1, chunk - 1, chunk, chunk + 1, 3 * chunk, 3*chunk + 7} {
		in := make([]byte, n)
		rand.Read(in)
		var b bytes.Buffer
		if err := Encrypt(&b, bytes.NewReader(in), key, "a/1"); err != nil {
			t.Fatal(err)
		}
		open := func(b []byte, name string) ([]byte, error) {
			r, err := Decrypt(bytes.NewReader(b), key, name)
			if err != nil {
				return nil, err
			}
			return io.ReadAll(r)
		}
		if out, err := open(b.Bytes(), "a/1"); err != nil || !bytes.Equal(in, out) {
			t.Fatalf("%d: %v", n, err)
		}
		if _, err := open(b.Bytes(), "a/2"); err == nil {
			t.Fatalf("%d: przyjęto kopię pod inną nazwą", n)
		}
		for _, cut := range []int{1, 16, 17, chunk + 16} { // także równo na granicy kawałka
			if l := b.Len() - cut; l >= 20 {
				if _, err := open(b.Bytes()[:l], "a/1"); err == nil {
					t.Fatalf("%d: przyjęto kopię uciętą o %d", n, cut)
				}
			}
		}
		x := bytes.Clone(b.Bytes())
		x[len(x)-1] ^= 1
		if _, err := open(x, "a/1"); err == nil {
			t.Fatalf("%d: przyjęto zmienioną kopię", n)
		}
	}
}

func TestPrune(t *testing.T) {
	s, err := Open(Target{URL: "dir:" + t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := range 5 {
		if err := s.Put(ctx, fmt.Sprintf("a/2026010%d.jdb", i), bytes.NewReader(nil)); err != nil {
			t.Fatal(err)
		}
	}
	s.Put(ctx, "ab/1.jdb", bytes.NewReader(nil))
	if err := Prune(ctx, s, "a", 2); err != nil {
		t.Fatal(err)
	}
	l, _ := s.List(ctx, "")
	if fmt.Sprintf("%d %s %s", len(l), l[0].Name, l[1].Name) != "3 a/20260103.jdb a/20260104.jdb" {
		t.Fatal(l)
	}
	if s.Put(ctx, "../x", bytes.NewReader(nil)) == nil {
		t.Fatal("wyjście poza folder")
	}
}
