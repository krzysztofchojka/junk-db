// Package backup szyfruje kopie zapasowe, zanim opuszczą serwer, i trzyma je
// w S3 (np. junk-cloud) albo w folderze.
package backup

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Store: miejsce na kopie. Nazwy to baza/czas.jdb.
type Store interface {
	String() string
	Put(ctx context.Context, name string, r io.Reader) error
	Get(ctx context.Context, name string) (io.ReadCloser, error)
	List(ctx context.Context, prefix string) ([]Item, error)
	Delete(ctx context.Context, name string) error
}

type Item struct {
	Name string    `json:"name"`
	Size int64     `json:"size"`
	Time time.Time `json:"time"`
}

type Target struct {
	URL    string `json:"url"` // https://host/bucket/folder albo dir:/ścieżka
	Key    string `json:"key,omitempty"`
	Secret string `json:"secret,omitempty"`
	Keep   int    `json:"keep"`            // ile ostatnich kopii każdej bazy zostawić
	Nodes  []Node `json:"nodes,omitempty"` // junk-cloud: serwery znane przy ustawianiu
}

// Open wybiera serwer raz: wysyłanie w częściach musi skończyć się tam, gdzie
// się zaczęło. Dlatego magazyn otwieramy od nowa do każdej operacji.
func Open(ctx context.Context, t Target) (Store, error) {
	if d, ok := strings.CutPrefix(t.URL, "dir:"); ok {
		if !filepath.IsAbs(d) {
			return nil, errors.New("folder na kopie musi mieć pełną ścieżkę")
		}
		return dir(d), nil
	}
	u, err := url.Parse(t.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("adres kopii to https://serwer/bucket albo dir:/folder")
	}
	b, pre, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
	if b == "" {
		return nil, errors.New("w adresie S3 brakuje nazwy bucketu")
	}
	if len(t.Nodes) > 0 {
		f, err := fastest(ctx, t)
		if err != nil {
			return nil, err
		}
		if u, err = url.Parse(f); err != nil {
			return nil, err
		}
	}
	c, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(t.Key, t.Secret, ""), Secure: u.Scheme == "https", BucketLookup: minio.BucketLookupPath})
	if err != nil {
		return nil, err
	}
	if pre != "" {
		pre += "/"
	}
	return &s3{c, b, pre, u.Host}, nil
}

type s3 struct {
	c           *minio.Client
	bucket, pre string
	host        string
}

func (s *s3) Put(ctx context.Context, name string, r io.Reader) error {
	_, err := s.c.PutObject(ctx, s.bucket, s.pre+name, r, -1, minio.PutObjectOptions{PartSize: 16 << 20, ContentType: "application/octet-stream"})
	return err
}
func (s *s3) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	return s.c.GetObject(ctx, s.bucket, s.pre+name, minio.GetObjectOptions{})
}
func (s *s3) List(ctx context.Context, prefix string) (l []Item, err error) {
	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: s.pre + prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		l = append(l, Item{strings.TrimPrefix(o.Key, s.pre), o.Size, o.LastModified})
	}
	return
}
func (s *s3) Delete(ctx context.Context, name string) error {
	return s.c.RemoveObject(ctx, s.bucket, s.pre+name, minio.RemoveObjectOptions{})
}

func (s *s3) String() string { return s.host }

type dir string

func (d dir) String() string { return string(d) }

func (d dir) path(name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", errors.New("zła nazwa kopii")
	}
	return filepath.Join(string(d), name), nil
}
func (d dir) Put(_ context.Context, name string, r io.Reader) error {
	p, err := d.path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		os.Remove(p + ".part")
		return err
	}
	return os.Rename(p+".part", p)
}
func (d dir) Get(_ context.Context, name string) (io.ReadCloser, error) {
	p, err := d.path(name)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}
func (d dir) List(_ context.Context, prefix string) (l []Item, err error) {
	m, _ := filepath.Glob(filepath.Join(string(d), "*", "*.jdb"))
	for _, p := range m {
		n, _ := filepath.Rel(string(d), p)
		if i, err := os.Stat(p); err == nil && strings.HasPrefix(n, prefix) {
			l = append(l, Item{n, i.Size(), i.ModTime()})
		}
	}
	return
}
func (d dir) Delete(_ context.Context, name string) error {
	p, err := d.path(name)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

// Prune zostawia keep najnowszych kopii bazy.
func Prune(ctx context.Context, s Store, db string, keep int) error {
	l, err := s.List(ctx, db+"/")
	if err != nil || keep < 1 {
		return err
	}
	slices.SortFunc(l, func(a, b Item) int { return strings.Compare(b.Name, a.Name) }) // nazwa zawiera czas
	for _, x := range l[min(keep, len(l)):] {
		err = errors.Join(err, s.Delete(ctx, x.Name))
	}
	return err
}

// --- szyfrowanie: kawałki AES-GCM z numerem; ostatni jest oznaczony, więc
// ucięty plik nie przejdzie jako cały ---

var magic = []byte("JDB1")

const chunk = 1 << 20

func aead(key, salt []byte, name string) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, key, salt, "junk-db backup "+name, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func nonce(i uint64, last bool) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], i)
	if last {
		n[0] = 1
	}
	return n
}

// Encrypt przepisuje r do w. name wchodzi do klucza, więc kopii nie da się podmienić na inną.
func Encrypt(w io.Writer, r io.Reader, key []byte, name string) error {
	salt := make([]byte, 16)
	rand.Read(salt)
	a, err := aead(key, salt, name)
	if err != nil {
		return err
	}
	if _, err := w.Write(append(slices.Clone(magic), salt...)); err != nil {
		return err
	}
	buf, next := make([]byte, chunk), make([]byte, chunk)
	n, err := io.ReadFull(r, buf)
	for i := uint64(0); ; i++ {
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		m, e := 0, err
		if err == nil {
			m, e = io.ReadFull(r, next)
			if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
				return e
			}
		}
		last := err != nil || m == 0
		if _, err := w.Write(a.Seal(nil, nonce(i, last), buf[:n], nil)); err != nil {
			return err
		}
		if last {
			return nil
		}
		buf, next, n, err = next, buf, m, e
	}
}

type reader struct {
	r    io.Reader
	a    cipher.AEAD
	i    uint64
	buf  []byte // odszyfrowane
	cur  []byte // wczytany z wyprzedzeniem kawałek
	done bool
}

func Decrypt(r io.Reader, key []byte, name string) (io.Reader, error) {
	h := make([]byte, 20)
	if _, err := io.ReadFull(r, h); err != nil || !bytes.Equal(h[:4], magic) {
		return nil, errors.New("to nie jest kopia junk-db")
	}
	a, err := aead(key, h[4:], name)
	if err != nil {
		return nil, err
	}
	d := &reader{r: r, a: a}
	d.cur, err = d.next()
	return d, err
}

func (d *reader) next() ([]byte, error) {
	b := make([]byte, chunk+16)
	n, err := io.ReadFull(d.r, b)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	}
	return b[:n], err
}

func (d *reader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.done {
			return 0, io.EOF
		}
		ahead, err := d.next()
		if err != nil {
			return 0, err
		}
		last := len(ahead) == 0
		if d.buf, err = d.a.Open(nil, nonce(d.i, last), d.cur, nil); err != nil {
			return 0, fmt.Errorf("kopia jest uszkodzona, ucięta albo zaszyfrowana innym kluczem")
		}
		d.cur, d.done = ahead, last
		d.i++
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}
