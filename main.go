package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

//go:embed web/*
var assets embed.FS
var slug = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func required(k string) string {
	v := os.Getenv(k)
	if v == "" {
		log.Fatalf("set %s", k)
	}
	return v
}

type app struct {
	*catalog
	auth
	base    *url.URL
	uploads chan struct{}
	reads   chan struct{}
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "hash" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 256))
		if err != nil {
			log.Fatal(err)
		}
		b = bytes.TrimRight(b, "\r\n")
		if len(b) < 10 {
			log.Fatal("use at least ten characters")
		}
		h, err := bcrypt.GenerateFromPassword(b, 12)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(string(h))
		return
	}
	base, err := url.Parse(env("BASE_URL", "http://localhost:8080"))
	if err != nil || base.Hostname() == "" || base.String() != base.Scheme+"://"+base.Host || (base.Scheme != "https" && base.Scheme != "http") {
		log.Fatal("expected BASE_URL like https://preview.example.org")
	}
	c, err := openCatalog(storage())
	if err != nil {
		log.Fatal(err)
	}
	a := &app{catalog: c, base: base, uploads: make(chan struct{}, 1), reads: make(chan struct{}, 3)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err = a.setup(ctx, base.String()); err != nil {
		log.Fatal(err)
	}
	go func() {
		for {
			c.clean()
			time.Sleep(time.Minute)
		}
	}()
	s := http.Server{Addr: env("LISTEN", ":8080"), Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 90 * time.Second, WriteTimeout: 3 * time.Minute, IdleTimeout: 60 * time.Second}
	log.Printf("Serving %s", base)
	log.Fatal(s.ListenAndServe())
}

func (a *app) handler() http.Handler {
	m := http.NewServeMux()
	a.routes(m, a.base.String())
	page := template.Must(template.ParseFS(assets, "web/index.html"))
	m.Handle("GET /web/", http.FileServerFS(assets))
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if err := page.Execute(w, map[string]any{"User": a.identity(r), "Local": a.password != "", "OIDC": a.oauth != nil, "Error": r.URL.Query().Has("error"), "Domain": a.base.Host}); err != nil {
			log.Print(err)
		}
	})
	m.HandleFunc("GET /api/sites", a.list)
	m.HandleFunc("PUT /api/sites/{name}", a.publish)
	m.HandleFunc("POST /api/sites", a.publish)
	m.HandleFunc("DELETE /api/sites/{name}", a.deleteSite)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/healthz" && !strings.HasSuffix(r.Host, "."+a.base.Host) {
			w.WriteHeader(200)
			return
		}
		if !strings.EqualFold(r.Host, a.base.Host) {
			a.preview(w, r)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") && !a.api(r) {
			http.Error(w, "Unauthorized", 401)
			return
		}
		m.ServeHTTP(w, r)
	})
}

func (a *app) preview(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "Method not allowed", 405)
		return
	}
	name, ok := strings.CutSuffix(strings.ToLower(r.Host), "."+a.base.Host)
	if !ok || !slug.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	if strings.HasSuffix(r.URL.Path, "/") {
		p += "index.html"
	}
	select {
	case a.reads <- struct{}{}:
		defer func() { <-a.reads }()
	case <-r.Context().Done():
		return
	}
	a.RLock()
	s, ok := a.Sites[name]
	if !ok || s.expired() || !s.Paths[p] {
		a.RUnlock()
		http.NotFound(w, r)
		return
	}
	b, err := a.read(r.Context(), key(s.Revision, p))
	a.RUnlock()
	if err != nil {
		storageError(w, err)
		return
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if r.Header.Get("Service-Worker") == "script" {
		http.Error(w, "Service workers disabled on reusable origins", 403)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(p)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, p, time.Time{}, bytes.NewReader(b))
}

func respond(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func storageError(w http.ResponseWriter, err error) {
	log.Print(err)
	http.Error(w, "Storage unavailable", 503)
}

func (a *app) public(s Site) Site {
	s.Paths = nil
	s.URL = a.base.Scheme + "://" + s.Name + "." + a.base.Host
	return s
}

func (a *app) list(w http.ResponseWriter, r *http.Request) {
	sites := []Site{}
	a.RLock()
	for _, s := range a.Sites {
		if !s.expired() {
			sites = append(sites, a.public(s))
		}
	}
	a.RUnlock()
	sort.Slice(sites, func(i, j int) bool { return sites[i].Updated.After(sites[j].Updated) })
	respond(w, sites)
}

func (a *app) deleteSite(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	a.Lock()
	defer a.Unlock()
	if _, ok := a.Sites[n]; !ok {
		http.NotFound(w, r)
		return
	}
	if err := a.replace(r.Context(), n, nil); err != nil {
		storageError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (a *app) publish(w http.ResponseWriter, r *http.Request) {
	select {
	case a.uploads <- struct{}{}:
		defer func() { <-a.uploads }()
	default:
		http.Error(w, "Another upload is running. Retry shortly.", 429)
		return
	}
	n := r.PathValue("name")
	if r.Method == "POST" {
		n = "p-" + strings.ToLower(rand.Text()[:12])
	}
	if !slug.MatchString(n) {
		http.Error(w, "Use a lowercase DNS label", 400)
		return
	}
	if r.Header.Get("If-None-Match") == "*" {
		a.RLock()
		current, exists := a.Sites[n]
		a.RUnlock()
		if exists && !current.expired() {
			http.Error(w, "Preview already exists", 412)
			return
		}
	}
	s := Site{Name: n, Revision: rand.Text(), Paths: map[string]bool{}}
	duration := r.URL.Query().Get("ttl")
	if duration == "" {
		duration = "0"
	}
	ttl, err := time.ParseDuration(duration)
	if err != nil || ttl < 0 {
		http.Error(w, "Invalid TTL", 400)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSize))
	if err != nil {
		http.Error(w, "Cannot read upload (64 MiB limit)", 413)
		return
	}
	files, err := unpack(b)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 80*time.Second)
	defer cancel()
	for p, data := range files {
		s.Paths[p] = true
		s.Files++
		s.Bytes += len(data)
		err = a.write(ctx, key(s.Revision, p), data)
		if err != nil {
			break
		}
	}
	s.Updated = time.Now().UTC()
	if ttl > 0 {
		t := s.Updated.Add(ttl)
		s.Expires = &t
	}
	a.Lock()
	if err == nil {
		err = a.replace(ctx, n, &s)
	} else {
		for p := range s.Paths {
			a.Trash = append(a.Trash, key(s.Revision, p))
		}
	}
	a.Unlock()
	if err != nil {
		storageError(w, err)
		return
	}
	respond(w, a.public(s))
}
