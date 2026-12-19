package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
)

type session struct {
	User  string
	Until time.Time
}
type auth struct {
	users    map[string]string
	token    string
	secure   bool
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
	allowed  []string
}

func (a *auth) setup(ctx context.Context, base string) error {
	a.secure = strings.HasPrefix(base, "https://")
	a.token = os.Getenv("API_TOKEN")
	a.users = map[string]string{}
	if raw := os.Getenv("LOCAL_USERS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &a.users); err != nil || a.users == nil {
			return errors.New("LOCAL_USERS must be a JSON object")
		}
	}
	if password := os.Getenv("LOCAL_PASSWORD_HASH"); password != "" {
		a.users[env("LOCAL_USER", "admin")] = password
	}
	for name, hash := range a.users {
		if name == "" || strings.TrimSpace(name) != name {
			return errors.New("invalid local username")
		}
		if _, err := bcrypt.Cost([]byte(hash)); err != nil {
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
	} else if len(a.users) == 0 {
		return errors.New("enable local or OIDC login")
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

func (a *app) login(w http.ResponseWriter, r *http.Request, user string) {
	id := rand.Text()
	err := a.update(r.Context(), func(i *index) error {
		i.Sessions[digest(id)] = session{user, time.Now().Add(12 * time.Hour)}
		return nil
	})
	if err != nil {
		storageError(w, err)
		return
	}
	a.cookie(w, "session", id, 43200)
	http.Redirect(w, r, "/", 303)
}

func (a *app) routes(m *http.ServeMux, base string) {
	slots := make(chan struct{}, 4)
	m.HandleFunc("POST /auth/login", func(w http.ResponseWriter, r *http.Request) {
		if len(a.users) == 0 || r.Header.Get("Origin") != base {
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
		user := r.PostFormValue("user")
		if bcrypt.CompareHashAndPassword([]byte(a.users[user]), []byte(r.PostFormValue("password"))) != nil {
			http.Redirect(w, r, "/?error=1", 303)
			return
		}
		a.login(w, r, "local:"+user)
	})
	m.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != base {
			http.Error(w, "Forbidden", 403)
			return
		}
		if c, err := r.Cookie(a.cookieName("session")); err == nil {
			if err := a.update(r.Context(), func(i *index) error { delete(i.Sessions, digest(c.Value)); return nil }); err != nil {
				storageError(w, err)
				return
			}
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
				a.login(w, r, "oidc:"+strings.ToLower(claims.Email))
				return
			}
		}
		fail()
	})
}
