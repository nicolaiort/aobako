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
	"unicode"
	"unicode/utf8"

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
	footer template.HTML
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
	a.footer, err = renderFooter(os.Getenv("FOOTER_MARKDOWN"))
	if err != nil {
		log.Fatalf("FOOTER_MARKDOWN: %v", err)
	}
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
		i, err := a.snapshot(r.Context())
		if err != nil {
			failure(w, err)
			return
		}
		if err := page.Execute(w, map[string]any{"User": a.identity(i, r), "Local": len(a.users) > 0, "OIDC": a.oauth != nil, "Error": r.URL.Query().Has("error"), "Domain": a.base.Host, "Footer": a.footer}); err != nil {
			log.Print(err)
		}
	})
	m.HandleFunc("GET /api/workspaces", a.workspaces)
	m.HandleFunc("POST /api/workspaces", a.workspaces)
	m.HandleFunc("GET /api/sites", a.list)
	m.HandleFunc("PUT /api/sites/{name}", a.publish)
	m.HandleFunc("POST /api/sites", a.publish)
	m.HandleFunc("DELETE /api/sites/{name}", a.deleteSite)
	m.HandleFunc("POST /api/sites/{name}/move", a.moveSite)
	m.HandleFunc("PUT /api/sites/{name}/display-name", a.setDisplayName)
	m.HandleFunc("PUT /api/sites/{name}/expiry", a.setExpiry)
	m.HandleFunc("PUT /api/sites/{name}/footer", a.setFooter)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/healthz" && !strings.HasSuffix(r.Host, "."+a.base.Host) {
			if a.db != nil {
				ctx, cancel := context.WithTimeout(r.Context(), time.Second)
				defer cancel()
				if err := a.db.Ping(ctx); err != nil {
					storageError(w, err)
					return
				}
			}
			w.WriteHeader(200)
			return
		}
		if !strings.EqualFold(r.Host, a.base.Host) {
			a.preview(w, r)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "same-origin")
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
	i, err := a.snapshot(r.Context())
	if err != nil {
		failure(w, err)
		return
	}
	s, ok := i.Sites[name]
	if !ok || s.expired() || !s.Paths[p] {

		http.NotFound(w, r)
		return
	}
	b, err := a.read(r.Context(), key(s.Revision, p))

	if err != nil {
		storageError(w, err)
		return
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if r.Header.Get("Service-Worker") == "script" {
		http.Error(w, "Service workers disabled on reusable origins", 403)
		return
	}
	ext := strings.ToLower(path.Ext(p))
	if ext == ".html" || ext == ".htm" {
		footer := a.footer
		if s.FooterMarkdown != "" {
			footer, err = renderFooter(s.FooterMarkdown)
			if err != nil {
				storageError(w, err)
				return
			}
		}
		b = injectFooter(b, footer)
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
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

func (a *app) public(host string, s Site) Site {
	s.Paths = nil
	s.URL = a.base.Scheme + "://" + host + "." + a.base.Host
	return s
}

func (a *app) list(w http.ResponseWriter, r *http.Request) {
	sites := []Site{}
	i, err := a.snapshot(r.Context())
	if err != nil {
		failure(w, err)
		return
	}
	id, err := a.access(i, r)
	if err != nil {
		failure(w, err)
		return
	}
	for host, s := range i.Sites {
		if s.Workspace == id && !s.expired() {
			sites = append(sites, a.public(host, s))
		}
	}

	sort.Slice(sites, func(i, j int) bool { return sites[i].Updated.After(sites[j].Updated) })
	respond(w, sites)
}

func (a *app) deleteSite(w http.ResponseWriter, r *http.Request) {
	err := a.update(r.Context(), func(i *index) error {
		id, err := a.access(i, r)
		if err != nil {
			return err
		}
		host := i.prefix(id) + r.PathValue("name")
		old, ok := i.Sites[host]
		if !ok || old.Workspace != id {
			return problem(404)
		}
		i.retire(old)
		delete(i.Sites, host)
		return nil
	})
	if err != nil {
		failure(w, err)
		return
	}
	w.WriteHeader(204)
}

func (a *app) editSite(w http.ResponseWriter, r *http.Request, edit func(*Site)) {
	err := a.update(r.Context(), func(i *index) error {
		id, err := a.access(i, r)
		if err != nil {
			return err
		}
		host := i.prefix(id) + r.PathValue("name")
		site, ok := i.Sites[host]
		if !ok || site.Workspace != id || site.expired() {
			return problem(404)
		}
		edit(&site)
		i.Sites[host] = site
		return nil
	})
	if err != nil {
		failure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func expiry(start time.Time, ttl time.Duration) *time.Time {
	if ttl == 0 {
		return nil
	}
	end := start.Add(ttl)
	return &end
}

func validDisplayName(name string) bool {
	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= 80 && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (a *app) setDisplayName(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	name := strings.TrimSpace(string(raw))
	if err != nil || !validDisplayName(name) {
		http.Error(w, "Use a single line of up to 80 characters", 400)
		return
	}
	a.editSite(w, r, func(site *Site) {
		site.DisplayName = name
	})
}

func (a *app) setExpiry(w http.ResponseWriter, r *http.Request) {
	ttl, err := time.ParseDuration(r.URL.Query().Get("ttl"))
	if err != nil || ttl < 0 {
		http.Error(w, "Invalid TTL", 400)
		return
	}
	a.editSite(w, r, func(site *Site) {
		site.Expires = expiry(time.Now().UTC(), ttl)
	})
}

var reserved = regexp.MustCompile("^[ut][a-z0-9]+--")

func (i *index) validLabel(id, name string) bool {
	prefix := i.prefix(id)
	return slug.MatchString(name) && len(prefix+name) <= 63 &&
		(prefix != "" || !reserved.MatchString(name) || i.Sites[name].Workspace == id)
}

func (a *app) moveSite(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		failure(w, problem(403))
		return
	}
	var input struct{ Workspace, Name, Revision string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
		failure(w, problem(400))
		return
	}
	var moved Site
	err := a.update(r.Context(), func(i *index) error {
		source, err := a.access(i, r)
		if err != nil {
			return err
		}
		if i.role(a.identity(i, r), input.Workspace) == "" {
			return problem(403)
		}
		if source == input.Workspace || !i.validLabel(input.Workspace, input.Name) {
			return problem(400)
		}
		from := i.prefix(source) + r.PathValue("name")
		site, ok := i.Sites[from]
		if !ok || site.Workspace != source || site.expired() {
			return problem(404)
		}
		if site.Revision != input.Revision {
			return problem(412)
		}
		to := i.prefix(input.Workspace) + input.Name
		if old, exists := i.Sites[to]; exists {
			if old.Workspace != input.Workspace || !old.expired() {
				return problem(409)
			}
			i.retire(old)
		}
		delete(i.Sites, from)
		site.Workspace, site.Name = input.Workspace, input.Name
		i.Sites[to] = site
		moved = a.public(to, site)
		return nil
	})
	if err != nil {
		failure(w, err)
		return
	}
	respond(w, moved)
}

func (a *app) publish(w http.ResponseWriter, r *http.Request) {
	i, err := a.snapshot(r.Context())
	if err != nil {
		failure(w, err)
		return
	}
	id, err := a.access(i, r)
	if err != nil {
		failure(w, err)
		return
	}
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
	host := i.prefix(id) + n
	if !i.validLabel(id, n) {
		http.Error(w, "Invalid or reserved preview label", 400)
		return
	}
	s := Site{Workspace: id, Name: n, Revision: rand.Text(), Paths: map[string]bool{}}
	query := r.URL.Query()
	s.DisplayName = strings.TrimSpace(query.Get("displayName"))
	if !validDisplayName(s.DisplayName) {
		http.Error(w, "Use a single line of up to 80 characters", 400)
		return
	}
	duration := query.Get("ttl")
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
	s.Expires = expiry(s.Updated, ttl)
	// Re-check membership and preconditions under the same lock as publication.
	var denied error
	writeErr := err
	err = a.update(ctx, func(latest *index) error {
		current, accessErr := a.access(latest, r)
		old, exists := latest.Sites[host]
		switch {
		case writeErr != nil:
			denied = writeErr
		case accessErr != nil:
			denied = accessErr
		case current != id || exists && old.Workspace != id:
			denied = problem(403)
		case exists && !old.expired() && r.Header.Get("If-None-Match") == "*":
			denied = problem(412)
		default:
			if !old.expired() {
				s.FooterMarkdown = old.FooterMarkdown
				if !query.Has("displayName") {
					s.DisplayName = old.DisplayName
				}
			}
			latest.retire(old)
			latest.Sites[host] = s
			return nil
		}
		latest.retire(s)
		return nil
	})
	if err != nil {
		failure(w, err)
		return
	}
	if denied != nil {
		failure(w, denied)
		return
	}
	respond(w, a.public(host, s))
}
