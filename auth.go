package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
)

type session struct {
	user  string
	until time.Time
}
type auth struct {
	mu                    sync.Mutex
	sessions              map[string]session
	user, password, token string
	secure                bool
	oauth                 *oauth2.Config
	verifier              *oidc.IDTokenVerifier
	allowed               []string
}

func (a *auth) setup(ctx context.Context, base string) error {
	a.sessions = map[string]session{}
	a.secure = strings.HasPrefix(base, "https://")
	a.token = os.Getenv("API_TOKEN")
	a.user = env("LOCAL_USER", "admin")
	a.password = os.Getenv("LOCAL_PASSWORD_HASH")
	if a.password != "" {
		if _, err := bcrypt.Cost([]byte(a.password)); err != nil {
			return err
		}
	}
	issuer := os.Getenv("OIDC_ISSUER")
	if issuer != "" {
		p, err := oidc.NewProvider(ctx, issuer)
		if err != nil {
			return err
		}
		a.allowed = strings.Split(required("OIDC_EMAILS"), ",")
		a.oauth = &oauth2.Config{ClientID: required("OIDC_CLIENT_ID"), ClientSecret: required("OIDC_CLIENT_SECRET"), Endpoint: p.Endpoint(), RedirectURL: base + "/auth/callback", Scopes: []string{"openid", "email"}}
		a.verifier = p.Verifier(&oidc.Config{ClientID: a.oauth.ClientID})
	} else if a.password == "" {
		required("LOCAL_PASSWORD_HASH")
	}
	return nil
}

func (a *auth) cookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: a.cookieName(name), Value: value, Path: "/", HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
}

func (a *auth) cookieName(n string) string {
	if a.secure {
		return "__Host-" + n
	}
	return n
}

func (a *auth) login(w http.ResponseWriter, r *http.Request, user string) {
	id := rand.Text()
	a.mu.Lock()
	for k, v := range a.sessions {
		if time.Now().After(v.until) {
			delete(a.sessions, k)
		}
	}
	a.sessions[id] = session{user, time.Now().Add(12 * time.Hour)}
	a.mu.Unlock()
	a.cookie(w, "session", id, 43200)
	http.Redirect(w, r, "/", 303)
}

func (a *auth) identity(r *http.Request) string {
	c, err := r.Cookie(a.cookieName("session"))
	if err != nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[c.Value]
	if time.Now().Before(s.until) {
		return s.user
	}
	return ""
}

func (a *auth) api(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	if h != "" {
		return a.token != "" && subtle.ConstantTimeCompare([]byte(h), []byte("Bearer "+a.token)) == 1
	}
	return a.identity(r) != "" && (r.Method == "GET" || r.Header.Get("X-Aobako") == "1")
}

func (a *auth) routes(m *http.ServeMux, base string) {
	slots := make(chan struct{}, 4)
	m.HandleFunc("POST /auth/login", func(w http.ResponseWriter, r *http.Request) {
		if a.password == "" || r.Header.Get("Origin") != base {
			http.Error(w, "Forbidden", 403)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "Busy", 429)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if bcrypt.CompareHashAndPassword([]byte(a.password), []byte(r.PostFormValue("password"))) != nil || r.PostFormValue("user") != a.user {
			http.Redirect(w, r, "/?error=1", 303)
			return
		}
		a.login(w, r, a.user)
	})
	m.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != base {
			http.Error(w, "Forbidden", 403)
			return
		}
		if c, err := r.Cookie(a.cookieName("session")); err == nil {
			a.mu.Lock()
			delete(a.sessions, c.Value)
			a.mu.Unlock()
		}
		a.cookie(w, "session", "", -1)
		http.Redirect(w, r, "/", 303)
	})
	if a.oauth == nil {
		return
	}
	m.HandleFunc("GET /auth/oidc", func(w http.ResponseWriter, r *http.Request) {
		state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
		a.cookie(w, "oidc", state+"."+nonce+"."+verifier, 300)
		http.Redirect(w, r, a.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), 302)
	})
	m.HandleFunc("GET /auth/callback", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(a.cookieName("oidc"))
		a.cookie(w, "oidc", "", -1)
		fail := func() { http.Redirect(w, r, "/?error=1", 303) }
		if err != nil {
			fail()
			return
		}
		parts := strings.Split(c.Value, ".")
		if len(parts) != 3 || parts[0] == "" || parts[0] != r.URL.Query().Get("state") {
			fail()
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		t, err := a.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(parts[2]))
		if err != nil {
			fail()
			return
		}
		raw, _ := t.Extra("id_token").(string)
		id, err := a.verifier.Verify(ctx, raw)
		if err != nil || id.Nonce != parts[1] {
			fail()
			return
		}
		var claims struct {
			Email    string
			Verified bool `json:"email_verified"`
		}
		if id.Claims(&claims) != nil || !claims.Verified || claims.Email == "" {
			fail()
			return
		}
		for _, email := range a.allowed {
			if strings.EqualFold(strings.TrimSpace(email), claims.Email) {
				a.login(w, r, claims.Email)
				return
			}
		}
		fail()
	})
}
