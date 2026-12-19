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
	Name     string
	URL      string
	Updated  time.Time
	Expires  *time.Time
	Files    int
	Bytes    int
	Revision string
	Paths    map[string]bool `json:",omitempty"`
}
type index struct {
	Sites map[string]Site
	Trash []string
}
type catalog struct {
	sync.RWMutex
	store
	index
}

const indexKey = "aobako.json"

func openCatalog(s store) (*catalog, error) {
	c := &catalog{store: s, index: index{Sites: map[string]Site{}}}
	b, err := s.read(context.Background(), indexKey)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &c.index); err != nil || c.Sites == nil {
		return nil, errors.New("invalid site index")
	}
	return c, nil
}

func key(rev, path string) string {
	return "objects/" + rev + "-" + fmt.Sprintf("%x", sha256.Sum256([]byte(path)))
}

func (c *catalog) save(ctx context.Context) error {
	b, err := json.Marshal(c.index)
	if err != nil {
		return err
	}
	return c.write(ctx, indexKey, b)
}

// Commit the new revision and retirement list together. Call with write lock.
func (c *catalog) replace(ctx context.Context, name string, next *Site) error {
	old, ok := c.Sites[name]
	prev := c.Trash
	for p := range old.Paths {
		c.Trash = append(c.Trash, key(old.Revision, p))
	}
	delete(c.Sites, name)
	if next != nil {
		c.Sites[name] = *next
	}
	if err := c.save(ctx); err != nil {
		c.Trash = prev
		delete(c.Sites, name)
		if ok {
			c.Sites[name] = old
		}
		return err
	}
	return nil
}

func (s Site) expired() bool { return s.Expires != nil && !time.Now().Before(*s.Expires) }
func (c *catalog) clean() {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	c.Lock()
	for n, s := range c.Sites {
		if s.expired() {
			if err := c.replace(ctx, n, nil); err != nil {
				log.Print(err)
			}
		}
	}
	pending := append([]string(nil), c.Trash...)
	c.Unlock()
	if len(pending) == 0 {
		return
	}
	var failed []string
	for _, k := range pending {
		if err := c.remove(ctx, k); err != nil {
			failed = append(failed, k)
		}
	}
	c.Lock()
	defer c.Unlock()
	c.Trash = append(failed, c.Trash[len(pending):]...)
	if err := c.save(ctx); err != nil {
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
