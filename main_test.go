package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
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
	t.Setenv("DATABASE_URL", "")
	t.Setenv("REQUIRE_DATABASE", "")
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
	check("PUT", api+"/pr-42?displayName="+strings.Repeat("x", 81), data, true, 400)
	var original Site
	if err := json.Unmarshal([]byte(check("PUT", api+"/pr-42?displayName=First+draft", data, true, 200)), &original); err != nil {
		t.Fatal(err)
	}
	endpoint := api + "/pr-42/expiry"
	check("PUT", endpoint+"?ttl=24h", nil, false, 401)
	for _, query := range []string{"", "?ttl=-1h", "?ttl=bad"} {
		check("PUT", endpoint+query, nil, true, 400)
	}
	listed := func() Site {
		t.Helper()
		var sites []Site
		if err := json.Unmarshal([]byte(check("GET", api, nil, true, 200)), &sites); err != nil || len(sites) != 1 {
			t.Fatalf("unexpected site list: %v, %v", sites, err)
		}
		return sites[0]
	}
	if listed().DisplayName != "First draft" {
		t.Fatal("missing initial display name")
	}
	rename := api + "/pr-42/display-name"
	check("PUT", rename, []byte("test"), false, 401)
	check("PUT", rename, []byte("a\nb"), true, 400)
	check("PUT", rename, []byte("  Über uns & Team  "), true, 204)
	before := time.Now()
	check("PUT", endpoint+"?ttl=24h", nil, true, 204)
	a = start()
	got := listed()
	if got.Expires == nil || got.Expires.Before(before.Add(24*time.Hour)) || got.Expires.After(time.Now().Add(24*time.Hour)) {
		t.Fatalf("unexpected expiration: %v", got.Expires)
	}
	if got.DisplayName != "Über uns & Team" || got.URL != original.URL || got.Revision != original.Revision || !got.Updated.Equal(original.Updated) {
		t.Fatal("metadata update failed or changed deployment")
	}
	check("PUT", endpoint+"?ttl=0", nil, true, 204)
	if listed().Expires != nil {
		t.Fatal("expiration not cleared")
	}
	a = start()
	check("GET", site+"assets/main.js", nil, false, 200)
	check("GET", site+"api/sites", nil, true, 404)
	check("GET", "https://pr-42.attacker.test/", nil, false, 404)
	check("PUT", api+"/pr-42", []byte("bad"), true, 400)
	if check("GET", site, nil, false, 200) != "one" {
		t.Fatal("broken publish replaced old content")
	}
	check("PUT", api+"/pr-42", bundle(t, "index.html", "two"), true, 200)
	if listed().DisplayName != "Über uns & Team" {
		t.Fatal("replacement lost display name")
	}
	check("PUT", rename, nil, true, 204)
	if listed().DisplayName != "" {
		t.Fatal("display name not cleared")
	}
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
	check("PUT", api+"/"+s.Name+"/expiry?ttl=0", nil, true, 404)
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

func TestLegacyWorkspaceMigration(t *testing.T) {
	t.Setenv("REQUIRE_DATABASE", "")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("INITIAL_OWNER", "oidc:owner@example.org")
	dir := disk(t.TempDir())
	ctx := t.Context()
	if err := dir.write(ctx, indexKey, []byte(`{"Sites":{"pr-7":{"Name":"pr-7","Revision":"old"}}}`)); err != nil {
		t.Fatal(err)
	}
	c, err := openCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := c.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	site := idx.Sites["pr-7"]
	if site.Workspace != personal("oidc:owner@example.org") || idx.prefix(site.Workspace) != "" || site.Revision != "old" {
		t.Fatal("old preview lost its host, revision or assigned owner")
	}
	if idx.role("local:admin", site.Workspace) != "" {
		t.Fatal("unexpected access to migrated site")
	}
	if err = c.update(ctx, func(i *index) error { return nil }); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INITIAL_OWNER", "local:admin")
	reopened, err := openCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	after, err := reopened.snapshot(ctx)
	if err != nil || after.Primary != idx.Primary {
		t.Fatal("restart reassigned the original namespace", err)
	}
}

func TestRequireDatabase(t *testing.T) {
	t.Setenv("REQUIRE_DATABASE", "true")
	t.Setenv("DATABASE_URL", "")
	if _, err := openCatalog(disk(t.TempDir())); err == nil {
		t.Fatal("shared deployment fell back to the local catalog")
	}
}

func TestMoveSite(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("REQUIRE_DATABASE", "")
	t.Setenv("INITIAL_OWNER", "local:admin")
	c, err := openCatalog(disk(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://preview.example.com")
	a := app{catalog: c, base: base, auth: auth{token: "token", users: map[string]string{"admin": "hash"}}}
	user := "local:admin"
	owner := personal(user)
	end := time.Now().UTC().Add(time.Hour)
	site := Site{Name: "sample", DisplayName: "Team demo", Workspace: owner, Revision: "v1", Expires: &end, FooterMarkdown: "footer", Paths: map[string]bool{"index.html": true}}
	err = c.update(t.Context(), func(i *index) error {
		i.Sessions[digest("ok")] = session{user, end}
		i.Teams["t1"] = Team{Owner: "local:alex", Members: map[string]bool{user: true}}
		i.Sites["sample"] = site
		i.Sites["t1--taken"] = Site{Workspace: "t1", Name: "taken", Revision: "v2"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := a.handler()
	move := func(from, target, name, revision, token string, want int) {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"Workspace": target, "Name": name, "Revision": revision})
		r := httptest.NewRequest("POST", base.String()+"/api/sites/sample/move", bytes.NewReader(data))
		r.AddCookie(&http.Cookie{Name: "session", Value: "ok"})
		r.Header.Set("X-Aobako", "1")
		r.Header.Set("X-Workspace", from)
		r.Header.Set("Authorization", token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("move %s to %s/%s: got %d want %d", from, target, name, w.Code, want)
		}
	}
	move(owner, "t1", "sample", "v1", "Bearer token", 403)
	move(owner, "t2", "sample", "v1", "", 403)
	move("t2", owner, "sample", "v1", "", 403)
	move(owner, owner, "sample", "v1", "", 400)
	move(owner, "t1", "bad.name", "v1", "", 400)
	move(owner, "t1", strings.Repeat("a", 60), "v1", "", 400)
	move(owner, "t1", "sample", "old", "", 412)
	move(owner, "t1", "taken", "v1", "", 409)
	move(owner, "t1", "renamed", "v1", "", 200)
	move(owner, "t1", "again", "v1", "", 404)
	i, err := c.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	site.Name, site.Workspace = "renamed", "t1"
	if got := i.Sites["t1--renamed"]; !reflect.DeepEqual(got, site) {
		t.Fatalf("moved preview changed: got %+v, want %+v", got, site)
	}
	if len(i.Trash) != 0 || len(i.Sites) != 2 || i.Sites["t1--taken"].Revision != "v2" {
		t.Fatalf("unexpected move result: %+v", i.Sites)
	}
}
