package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"
)

func bundle(t *testing.T, files ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := 0; i < len(files); i += 2 {
		w, err := z.Create(files[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestArchive(t *testing.T) {
	for _, path := range []string{"../bad", "/etc/passwd", "index.html", "a/../b", "x\\y", "."} {
		if _, err := unpack(bundle(t, "index.html", "hello", path, "bad")); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	if _, err := unpack(bundle(t, "nested/index.html", "hello")); err == nil {
		t.Error("missing index")
	}
}

func TestLifecycle(t *testing.T) {
	dir := disk(t.TempDir())
	base, _ := url.Parse("https://preview.example.com")
	start := func() *app {
		c, err := openCatalog(dir)
		if err != nil {
			t.Fatal(err)
		}
		return &app{catalog: c, base: base, auth: auth{token: "token"}, uploads: make(chan struct{}, 1), reads: make(chan struct{}, 3)}
	}
	a := start()
	check := func(method, target string, body []byte, auth bool, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, target, bytes.NewReader(body))
		if auth {
			r.Header.Set("Authorization", "Bearer token")
		}
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, target, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	api := base.String() + "/api/sites"
	site := "https://pr-42.preview.example.com/"
	data := bundle(t, "index.html", "one", "assets/main.js", "alert(1)")
	check("GET", api, nil, false, 401)
	check("PUT", api+"/pr-42", data, false, 401)
	check("PUT", api+"/Invalid", data, true, 400)
	check("PUT", api+"/pr-42?ttl=-1h", data, true, 400)
	check("PUT", api+"/pr-42", data, true, 200)
	a = start()
	check("GET", site+"assets/main.js", nil, false, 200)
	check("GET", site+"api/sites", nil, true, 404)
	check("GET", "https://pr-42.attacker.test/", nil, false, 404)
	check("PUT", api+"/pr-42", []byte("bad"), true, 400)
	if check("GET", site, nil, false, 200) != "one" {
		t.Fatal("broken publish replaced old content")
	}
	check("PUT", api+"/pr-42", bundle(t, "index.html", "two"), true, 200)
	if check("GET", site, nil, false, 200) != "two" {
		t.Fatal("failed replacement")
	}
	check("GET", site+"assets/main.js", nil, false, 404)
	check("DELETE", api+"/pr-42", nil, true, 204)
	check("GET", site, nil, false, 404)
	var s Site
	if err := json.Unmarshal([]byte(check("POST", api+"?ttl=1ns", data, true, 200)), &s); err != nil || s.URL == "" {
		t.Fatal("missing generated URL")
	}
	a = start()
	check("GET", s.URL+"/", nil, false, 404)
	a.clean()
	a.clean()
	entries, err := os.ReadDir(dir.file("objects"))
	if err != nil || len(entries) > 0 {
		t.Fatal("uncollected objects", entries, err)
	}
	idx, _ := start().snapshot(t.Context())
	if len(idx.Sites) != 0 {
		t.Fatal("stale index")
	}
}
func TestSession(t *testing.T) {
	a := app{auth: auth{secure: true, users: map[string]string{"admin": "hash"}}}
	i := &index{Sessions: map[string]session{digest("ok"): {"local:admin", time.Now().Add(time.Hour)}}}
	r := httptest.NewRequest("DELETE", "https://preview.example.com/api/sites/example", nil)
	r.AddCookie(&http.Cookie{Name: "__Host-session", Value: "ok"})
	if _, err := a.access(i, r); err == nil {
		t.Fatal("accepted cross-origin form")
	}
	r.Header.Set("X-Aobako", "1")
	if _, err := a.access(i, r); err != nil {
		t.Fatal("rejected session")
	}
	r.Header.Set("Authorization", "Bearer bogus")
	if _, err := a.access(i, r); err == nil {
		t.Fatal("accepted bogus token")
	}
}
