package main

import (
	"bytes"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/v2/parser"
	goldhtml "github.com/yuin/goldmark/v2/renderer/html"
	"golang.org/x/net/html"
)

const footerLimit = 4096

// Render a small Markdown subset. Rebuild the HTML with only known tags
// and attributes before it can enter the dashboard's trusted template.
func renderFooter(markdown string) (template.HTML, error) {
	if len(markdown) > footerLimit || !utf8.ValidString(markdown) {
		return "", errors.New("footer must be UTF-8 and at most 4096 bytes")
	}
	if strings.TrimSpace(markdown) == "" {
		return "", nil
	}
	var raw bytes.Buffer
	source := []byte(markdown)
	doc := parser.New().Parse(source)
	if err := goldhtml.New().Render(&raw, source, doc); err != nil {
		return "", err
	}
	z := html.NewTokenizer(&raw)
	var out strings.Builder
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if z.Err() != io.EOF {
				return "", z.Err()
			}
			if strings.TrimSpace(out.String()) == "" {
				return "", errors.New("footer is empty")
			}
			return template.HTML(out.String()), nil
		}
		t := z.Token()
		if tt == html.TextToken {
			out.WriteString(html.EscapeString(t.Data))
			continue
		}
		if tt == html.StartTagToken || tt == html.EndTagToken || tt == html.SelfClosingTagToken {
			switch t.Data {
			case "p", "strong", "em", "code", "br", "a":
				if t.Data == "a" && tt == html.StartTagToken {
					var href string
					for _, attr := range t.Attr {
						if attr.Key == "href" {
							href = attr.Val
						}
					}
					u, err := url.Parse(href)
					if err != nil || !((u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil || u.Scheme == "mailto" && u.Opaque != "") {
						return "", errors.New("use absolute HTTP(S) or mailto links")
					}
					out.WriteString(`<a target="_blank" rel="noopener noreferrer" href="` + html.EscapeString(href) + `">`)
				} else {
					t.Attr = nil
					out.WriteString(t.String())
				}
				continue
			}
		}
		return "", errors.New("use text, links, emphasis or inline code in the footer")
	}
}

// Use token offsets so scripts, comments and original formatting survive.
// Mark the inserted bytes so deployment clients can verify the original.
func injectFooter(page []byte, content template.HTML) []byte {
	if content == "" {
		return page
	}
	z := html.NewTokenizer(bytes.NewReader(page))
	pos := len(page)
	for offset := 0; ; {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt == html.EndTagToken {
			tag, _ := z.TagName()
			if string(tag) == "body" || string(tag) == "html" {
				pos = offset
				break
			}
		}
		offset += len(z.Raw())
	}
	const start = `<!--aobako:footer--><footer data-aobako-footer style="display:block;position:static;box-sizing:border-box;clear:both;grid-column:1/-1;flex:0 0 auto;padding:12px 16px;text-align:center;font:14px/1.5 system-ui,sans-serif;overflow-wrap:anywhere">`
	const end = `</footer><!--/aobako:footer-->`
	out := make([]byte, 0, len(page)+len(content)+len(start)+len(end))
	out = append(out, page[:pos]...)
	out = append(out, start...)
	out = append(out, content...)
	out = append(out, end...)
	return append(out, page[pos:]...)
}

func (a *app) setFooter(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, footerLimit))
	if err != nil {
		http.Error(w, "Footer exceeds 4096 bytes", 413)
		return
	}
	markdown := strings.TrimSpace(string(raw))
	if _, err = renderFooter(markdown); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	err = a.update(r.Context(), func(i *index) error {
		id, err := a.access(i, r)
		if err != nil {
			return err
		}
		host := i.prefix(id) + r.PathValue("name")
		site, ok := i.Sites[host]
		if !ok || site.Workspace != id || site.expired() {
			return problem(404)
		}
		site.FooterMarkdown = markdown
		i.Sites[host] = site
		return nil
	})
	if err != nil {
		failure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
