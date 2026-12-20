package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const maxSize = 64 << 20

type store interface {
	read(context.Context, string) ([]byte, error)
	write(context.Context, string, []byte) error
	remove(context.Context, string) error
}
type disk string

func (d disk) file(k string) string                             { return filepath.Join(string(d), k) }
func (d disk) read(_ context.Context, k string) ([]byte, error) { return os.ReadFile(d.file(k)) }
func (d disk) write(_ context.Context, k string, b []byte) error {
	p := d.file(k)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	tmp := p + "." + rand.Text()
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (d disk) remove(_ context.Context, k string) error {
	err := os.Remove(d.file(k))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

type bucket struct {
	client *minio.Client
	name   string
}

func (b bucket) read(ctx context.Context, k string) ([]byte, error) {
	obj, err := b.client.GetObject(ctx, b.name, k, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	data, err := io.ReadAll(obj)
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return nil, fs.ErrNotExist
	}
	return data, err
}

func (b bucket) write(ctx context.Context, k string, data []byte) error {
	_, err := b.client.PutObject(ctx, b.name, k, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{})
	return err
}

func (b bucket) remove(ctx context.Context, k string) error {
	return b.client.RemoveObject(ctx, b.name, k, minio.RemoveObjectOptions{})
}

func storage() store {
	name := os.Getenv("S3_BUCKET")
	if name == "" {
		return disk(env("DATA_DIR", "data"))
	}
	u, err := url.Parse(env("S3_ENDPOINT", "https://s3.amazonaws.com"))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Path != "" {
		log.Fatal("invalid S3_ENDPOINT")
	}
	c, err := minio.New(u.Host, &minio.Options{Secure: u.Scheme == "https", Region: os.Getenv("S3_REGION"), Creds: credentials.NewStaticV4(required("S3_ACCESS_KEY"), required("S3_SECRET_KEY"), os.Getenv("S3_SESSION_TOKEN"))})
	if err != nil {
		log.Fatal(err)
	}
	return bucket{c, name}
}

type Site struct {
	DisplayName    string `json:",omitempty"`
	FooterMarkdown string `json:",omitempty"`
	Workspace      string
	Name           string
	URL            string
	Updated        time.Time
	Expires        *time.Time
	Files          int
	Bytes          int
	Revision       string
	Paths          map[string]bool `json:",omitempty"`
}
type index struct {
	Sites    map[string]Site
	Trash    []string
	Primary  string
	Teams    map[string]Team
	Sessions map[string]session
	Tokens   map[string]token
}
type catalog struct {
	store
	mu  sync.RWMutex
	raw []byte
	db  *pgxpool.Pool
}

const indexKey = "aobako.json"

func openCatalog(s store) (*catalog, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := &catalog{store: s}
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		db, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return nil, err
		}
		c.db = db
		if err = c.initialize(ctx); err != nil {
			db.Close()
			return nil, err
		}
	} else {
		if os.Getenv("REQUIRE_DATABASE") == "true" {
			return nil, errors.New("DATABASE_URL required for shared metadata")
		}
		raw, err := c.seed(ctx)
		if err != nil {
			return nil, err
		}
		c.raw = raw
	}
	return c, nil
}

func (c *catalog) seed(ctx context.Context) ([]byte, error) {
	raw, err := c.read(ctx, indexKey)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if errors.Is(err, fs.ErrNotExist) {
		raw = []byte(`{"Sites":{}}`)
	}
	idx, err := decode(raw)
	if err != nil {
		return nil, err
	}
	if idx.Primary == "" {
		idx.Primary = env("INITIAL_OWNER", "local:"+env("LOCAL_USER", "admin"))
		for k, site := range idx.Sites {
			site.Workspace = personal(idx.Primary)
			idx.Sites[k] = site
		}
	}
	return json.Marshal(idx)
}

func decode(raw []byte) (*index, error) {
	idx := &index{Teams: map[string]Team{}, Sessions: map[string]session{}, Tokens: map[string]token{}}
	if err := json.Unmarshal(raw, idx); err != nil || idx.Sites == nil || idx.Teams == nil || idx.Sessions == nil || idx.Tokens == nil {
		return nil, errors.New("invalid site index")
	}
	return idx, nil
}

func (c *catalog) initialize(ctx context.Context) error {
	tx, err := c.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(42617259)"); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS aobako_catalog (id integer PRIMARY KEY, payload bytea NOT NULL)"); err != nil {
		return err
	}
	var exists bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM aobako_catalog WHERE id=1)").Scan(&exists); err != nil {
		return err
	}
	if !exists {
		raw, err := c.seed(ctx)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO aobako_catalog VALUES (1,$1)", raw); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (c *catalog) snapshot(ctx context.Context) (*index, error) {
	var raw []byte
	if c.db == nil {
		c.mu.RLock()
		raw = c.raw
		c.mu.RUnlock()
	} else if err := c.db.QueryRow(ctx, "SELECT payload FROM aobako_catalog WHERE id=1").Scan(&raw); err != nil {
		return nil, err
	}
	return decode(raw)
}

// Every mutation starts from the latest committed state. Never hold the SQL
// row lock while uploading or deleting objects in the backing store.
func (c *catalog) update(ctx context.Context, fn func(*index) error) error {
	apply := func(raw []byte) ([]byte, error) {
		idx, err := decode(raw)
		if err != nil {
			return nil, err
		}
		if err = fn(idx); err != nil {
			return nil, err
		}
		return json.Marshal(idx)
	}
	if c.db == nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		raw, err := apply(c.raw)
		if err != nil {
			return err
		}
		if err = c.write(ctx, indexKey, raw); err == nil {
			c.raw = raw
		}
		return err
	}
	tx, err := c.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	var raw []byte
	if err = tx.QueryRow(ctx, "SELECT payload FROM aobako_catalog WHERE id=1 FOR UPDATE").Scan(&raw); err != nil {
		return err
	}
	raw, err = apply(raw)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE aobako_catalog SET payload=$1 WHERE id=1", raw); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func key(rev, path string) string {
	return "objects/" + rev + "-" + fmt.Sprintf("%x", sha256.Sum256([]byte(path)))
}
func (i *index) retire(s Site) {
	for p := range s.Paths {
		i.Trash = append(i.Trash, key(s.Revision, p))
	}
}
func (s Site) expired() bool { return s.Expires != nil && !time.Now().Before(*s.Expires) }

func (c *catalog) clean() {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	idx, err := c.snapshot(ctx)
	if err != nil {
		log.Print(err)
		return
	}
	// Revision keys are never reused. Duplicate deletes by replicas are safe.
	done := map[string]bool{}
	for _, k := range idx.Trash {
		if err := c.remove(ctx, k); err == nil {
			done[k] = true
		} else {
			log.Print(err)
		}
	}
	dirty := len(done) > 0
	for _, s := range idx.Sites {
		dirty = dirty || s.expired()
	}
	for _, s := range idx.Sessions {
		dirty = dirty || time.Now().After(s.Until)
	}
	if !dirty {
		return
	}
	err = c.update(ctx, func(i *index) error {
		keep := i.Trash[:0]
		for _, k := range i.Trash {
			if !done[k] {
				keep = append(keep, k)
			}
		}
		i.Trash = keep
		for id, s := range i.Sessions {
			if time.Now().After(s.Until) {
				delete(i.Sessions, id)
			}
		}
		for n, s := range i.Sites {
			if s.expired() {
				i.retire(s)
				delete(i.Sites, n)
			}
		}
		return nil
	})
	if err != nil {
		log.Print(err)
	}
}

func unpack(b []byte) (map[string][]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(z.File) > 2000 {
		return nil, errors.New("expected a ZIP with at most 2000 entries")
	}
	files := map[string][]byte{}
	left := maxSize
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() || !fs.ValidPath(f.Name) || f.Name == "." || strings.ContainsAny(f.Name, "\\\x00") || len(f.Name) > 1024 || files[f.Name] != nil {
			return nil, errors.New("invalid or duplicate ZIP entry")
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(r, int64(left+1)))
		r.Close()
		if err != nil || len(data) > left {
			return nil, errors.New("corrupt ZIP or expanded size exceeds 64 MiB")
		}
		left -= len(data)
		files[f.Name] = data
	}
	if files["index.html"] == nil {
		return nil, errors.New("include index.html at the ZIP root")
	}
	return files, nil
}
