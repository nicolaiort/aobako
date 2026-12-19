package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

type Team struct {
	Name    string
	Owner   string
	Members map[string]bool
}
type token struct {
	ID, Workspace, Name string
}
type workspace struct {
	ID, Name, Prefix, Role string
	Members                []string
	Tokens                 []token
}
type problem int

func (p problem) Error() string { return http.StatusText(int(p)) }
func failure(w http.ResponseWriter, err error) {
	var p problem
	if errors.As(err, &p) {
		http.Error(w, p.Error(), int(p))
		return
	}
	storageError(w, err)
}
func digest(s string) string      { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func personal(user string) string { return "u" + digest(user)[:20] }
func (i *index) prefix(id string) string {
	if id == personal(i.Primary) {
		return ""
	}
	return id + "--"
}
func (i *index) role(user, id string) string {
	if user == "" {
		return ""
	}
	if id == personal(user) {
		return "owner"
	}
	t, ok := i.Teams[id]
	if !ok {
		return ""
	}
	if t.Owner == user {
		return "owner"
	}
	if t.Members[user] {
		return "member"
	}
	return ""
}
func (a *app) configured(user string) bool {
	if name, ok := strings.CutPrefix(user, "local:"); ok {
		return a.users[name] != ""
	}
	for _, email := range a.allowed {
		if "oidc:"+strings.ToLower(strings.TrimSpace(email)) == user {
			return true
		}
	}
	return false
}
func (a *app) identity(i *index, r *http.Request) string {
	c, err := r.Cookie(a.cookieName("session"))
	if err != nil {
		return ""
	}
	s := i.Sessions[digest(c.Value)]
	if time.Now().Before(s.Until) && a.configured(s.User) {
		return s.User
	}
	return ""
}

// Bearer credentials can deploy to one workspace only, never manage access.
func (a *app) access(i *index, r *http.Request) (string, error) {
	id := r.Header.Get("X-Workspace")
	if h := r.Header.Get("Authorization"); h != "" {
		raw, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || raw == "" {
			return "", problem(401)
		}
		scope := i.Tokens[digest(raw)].Workspace
		if a.token != "" && subtle.ConstantTimeCompare([]byte(raw), []byte(a.token)) == 1 {
			scope = personal(i.Primary)
		}
		if scope == "" {
			return "", problem(401)
		}
		if id != "" && id != scope {
			return "", problem(403)
		}
		return scope, nil
	}
	user := a.identity(i, r)
	if user == "" {
		return "", problem(401)
	}
	if r.Method != "GET" && r.Header.Get("X-Aobako") != "1" {
		return "", problem(403)
	}
	if id == "" {
		id = personal(user)
	}
	if i.role(user, id) == "" {
		return "", problem(403)
	}
	return id, nil
}

func (i *index) spaces(user string) []workspace {
	list := []workspace{}
	add := func(id, name string) {
		role := i.role(user, id)
		if role == "" {
			return
		}
		ws := workspace{ID: id, Name: name, Role: role, Prefix: i.prefix(id)}
		if role == "owner" {
			for m := range i.Teams[id].Members {
				ws.Members = append(ws.Members, m)
			}
			sort.Strings(ws.Members)
			for _, t := range i.Tokens {
				if t.Workspace == id {
					ws.Tokens = append(ws.Tokens, t)
				}
			}
			sort.Slice(ws.Tokens, func(x, y int) bool { return ws.Tokens[x].ID < ws.Tokens[y].ID })
		}
		list = append(list, ws)
	}
	add(personal(user), "Personal")
	for id, t := range i.Teams {
		add(id, t.Name)
	}
	teams := list[1:]
	sort.Slice(teams, func(x, y int) bool { return teams[x].ID < teams[y].ID })
	return list
}

func (a *app) workspaces(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		failure(w, problem(403))
		return
	}
	if r.Method == "GET" {
		i, err := a.snapshot(r.Context())
		if err != nil {
			failure(w, err)
			return
		}
		user := a.identity(i, r)
		if user == "" {
			failure(w, problem(401))
			return
		}
		respond(w, i.spaces(user))
		return
	}
	if r.Header.Get("X-Aobako") != "1" {
		failure(w, problem(403))
		return
	}
	var input struct{ Action, ID, Value string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
		failure(w, problem(400))
		return
	}
	value := strings.TrimSpace(input.Value)
	if value == "" || len(value) > 254 {
		failure(w, problem(400))
		return
	}
	var result struct{ ID, Secret string }
	err := a.update(r.Context(), func(i *index) error {
		user := a.identity(i, r)
		if user == "" {
			return problem(401)
		}
		id := input.ID
		if input.Action == "create" {
			if len(value) > 50 || strings.EqualFold(value, "personal") {
				return problem(400)
			}
			id = "t" + strings.ToLower(rand.Text()[:16])
			i.Teams[id] = Team{Name: value, Owner: user, Members: map[string]bool{}}
			result.ID = id
			return nil
		}
		if i.role(user, id) != "owner" {
			return problem(403)
		}
		team, ok := i.Teams[id]
		switch input.Action {
		case "add", "remove":
			if !ok || value == user {
				return problem(400)
			}
			if input.Action == "add" {
				if !a.configured(value) {
					return problem(400)
				}
				team.Members[value] = true
			} else {
				delete(team.Members, value)
			}
		case "issue":
			result.Secret = "ab_" + rand.Text() + rand.Text()
			i.Tokens[digest(result.Secret)] = token{rand.Text(), id, value}
		case "revoke":
			for k, t := range i.Tokens {
				if t.Workspace == id && t.ID == value {
					delete(i.Tokens, k)
					return nil
				}
			}
			return problem(404)
		default:
			return problem(400)
		}
		return nil
	})
	if err != nil {
		failure(w, err)
		return
	}
	respond(w, result)
}
