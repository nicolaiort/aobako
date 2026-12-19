package main

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestFooterMarkdown(t *testing.T) {
	f, err := renderFooter("**Legal** · [Info](https://example.org/a?x=1&y=2)")
	if err != nil || !strings.Contains(string(f), "<strong>Legal</strong>") || !strings.Contains(string(f), `href="https://example.org/a?x=1&amp;y=2"`) {
		t.Fatal(f, err)
	}
	for _, bad := range []string{"<script>alert(1)</script>", "![x](https://example.org/a)", "[bad](javascript:alert)", "[bad](//host/path)", "[bad](/privacy)", strings.Repeat("x", footerLimit+1)} {
		if f, err := renderFooter(bad); err == nil {
			t.Errorf("accepted unsafe or unsupported Markdown %q", f)
		}
	}
	for _, part := range []string{"</BODY>\n</html>", "</html>", ""} {
		prefix := `<script>let s="</body>"</script><!-- </body> --><p>Demo</p>`
		doc := []byte(prefix + part)
		got := string(injectFooter(doc, f))
		if !strings.HasPrefix(got, prefix+"<!--aobako:footer-->") || !strings.HasSuffix(got, "<!--/aobako:footer-->"+part) {
			t.Fatal(got)
		}
		if string(injectFooter(doc, "")) != string(doc) {
			t.Fatal("empty footer changed response")
		}
	}
}
func TestProjectFooter(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("REQUIRE_DATABASE", "")
	c, err := openCatalog(disk(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://preview.example.org")
	footer, _ := renderFooter("[Imprint](https://example.org/imprint)")
	app := &app{catalog: c, base: base, footer: footer, auth: auth{token: "test"}, uploads: make(chan struct{}, 1), reads: make(chan struct{}, 3)}
	handler := app.handler()
	call := func(method, target, body string, status int, headers ...string) string {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, target, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	api := base.String() + "/api/sites/project"
	site := "https://project.preview.example.org/"
	auth := []string{"Authorization", "Bearer test"}
	upload := func() {
		call("PUT", api, string(bundle(t, "index.html", "<body>page</body>", "dir/index.html", "nested", "x.htm", "x", "script.js", "unchanged")), 200, auth...)
	}
	upload()
	for _, u := range []string{base.String() + "/", site, site + "dir/", site + "x.htm"} {
		if !strings.Contains(call("GET", u, "", 200), "Imprint") {
			t.Fatal(u)
		}
	}
	if call("GET", site+"script.js", "", 200) != "unchanged" {
		t.Fatal("changed script")
	}
	call("PUT", api+"/footer", "override", 401)
	call("PUT", api+"/footer", "override", 403, "Authorization", "Bearer test", "X-Workspace", "another")
	call("PUT", api+"/footer", "[bad](javascript:alert)", 400, auth...)
	call("PUT", api+"/footer", "override", 204, auth...)
	upload()
	if body := call("GET", site, "", 200); !strings.Contains(body, "override") || strings.Contains(body, "Imprint") {
		t.Fatal(body)
	}
	if strings.Contains(call("GET", base.String()+"/", "", 200), "override") {
		t.Fatal("project footer escaped into dashboard")
	}
	call("PUT", api+"/footer", "", 204, auth...)
	if !strings.Contains(call("GET", site, "", 200), "Imprint") {
		t.Fatal("failed to restore default")
	}
}
