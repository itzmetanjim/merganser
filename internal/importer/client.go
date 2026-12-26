// Package importer brings repositories over from GitHub, from servers that
// speak its API, and from anywhere that git can clone from. It keeps the
// numbers, dates and authors of what it brings.
package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
)

// M is an object.
type M = map[string]any

// place is a repository on another server.
type place struct {
	Web, API, GraphQL string // addresses of the server, API and GraphQL empty when only git works
	Owner, Name       string
	Clone             string
}

func (p place) full() string { return p.Owner + "/" + p.Name }

func (p place) host() string { u, _ := url.Parse(p.Web); return u.Host }

// locate reads an address that somebody typed.
func locate(s string) (place, error) {
	s = strings.TrimSpace(s)
	if a, b, ok := strings.Cut(s, "/"); ok && !strings.Contains(a, ".") && !strings.Contains(a, ":") && b != "" && !strings.Contains(b, "/") {
		s = "https://github.com/" + s
	}
	if r, ok := strings.CutPrefix(s, "git@"); ok {
		h, p, _ := strings.Cut(r, ":")
		s = "https://" + h + "/" + p
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return place{}, core.Bad(422, "Give the address of a repository, such as https://github.com/mira/tidepool.")
	}
	l := strings.Split(strings.Trim(u.Path, "/"), "/")
	p := place{Web: u.Scheme + "://" + u.Host}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	p.Clone = strings.TrimSuffix(u.String(), "/")
	if len(l) < 2 {
		if l[0] == "" {
			return p, core.Bad(422, "That is the address of a server, not of a repository.")
		}
		p.Name = strings.TrimSuffix(l[0], ".git")
		return p, nil
	}
	p.Owner, p.Name = l[0], strings.TrimSuffix(l[len(l)-1], ".git")
	switch h := strings.ToLower(u.Host); {
	case h == "github.com" || h == "www.github.com":
		p.Web, p.API, p.GraphQL = "https://github.com", "https://api.github.com", "https://api.github.com/graphql"
	case strings.HasSuffix(h, ".ghe.com"):
		p.API, p.GraphQL = u.Scheme+"://api."+h, u.Scheme+"://api."+h+"/graphql"
	default:
		p.API, p.GraphQL = p.Web+"/api/v3", p.Web+"/api/graphql"
	}
	if len(l) > 2 && (p.Web == "https://github.com" || l[2] == "tree" || l[2] == "issues" || l[2] == "pulls") {
		p.Name = l[1] // the address of a page in it
	}
	if p.Owner == l[0] && p.Name == strings.TrimSuffix(l[1], ".git") {
		p.Clone = p.Web + "/" + p.full() + ".git"
	}
	return p, nil
}

// client asks the API of another server.
type client struct {
	place
	token string
	http  *http.Client
	say   func(string) // told about waits
}

var (
	errGone  = errors.New("not there")
	errToken = core.Bad(422, "The other server doesn't accept this token.")
)

func (c *client) do(ctx context.Context, method, at, accept string, body any) (*http.Response, error) {
	if strings.HasPrefix(at, "/") {
		at = c.API + at
	}
	home, _ := url.Parse(c.API)
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	for try := 0; ; try++ {
		q, err := http.NewRequestWithContext(ctx, method, at, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		q.Header.Set("Accept", accept)
		q.Header.Set("User-Agent", "merganser-import")
		if b != nil {
			q.Header.Set("Content-Type", "application/json")
		}
		if c.token != "" && home != nil && (q.URL.Host == home.Host || q.URL.Host == c.host()) {
			q.Header.Set("Authorization", "Bearer "+c.token)
		}
		r, err := c.http.Do(q)
		wait := time.Duration(0)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if try >= 4 {
				return nil, core.Bad(502, "%s doesn't answer.", q.URL.Host)
			}
			wait = time.Second << try
		case r.StatusCode >= 300 && r.StatusCode < 400 && r.Header.Get("Location") != "":
			r.Body.Close()
			to, err := q.URL.Parse(r.Header.Get("Location"))
			if err != nil || try > 12 {
				return nil, core.Bad(502, "%s sends us nowhere.", q.URL.Host)
			}
			at = to.String()
			continue
		case r.StatusCode == 429 || r.StatusCode == 403 && (r.Header.Get("X-RateLimit-Remaining") == "0" || r.Header.Get("Retry-After") != ""):
			r.Body.Close()
			if try > 12 {
				return nil, core.Bad(502, "%s keeps saying that it was asked too often.", q.URL.Host)
			}
			wait = time.Minute
			if n, err := strconv.Atoi(r.Header.Get("Retry-After")); err == nil {
				wait = time.Duration(n+1) * time.Second
			} else if n, err := strconv.ParseInt(r.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
				wait = max(time.Until(time.Unix(n, 0)), 0) + 2*time.Second
			}
			wait = min(wait, 65*time.Minute)
			c.say(fmt.Sprintf("Waiting until %s, because %s only takes so many requests per hour", time.Now().Add(wait).UTC().Format("15:04 UTC"), q.URL.Host))
		case r.StatusCode >= 500 && try < 4:
			r.Body.Close()
			wait = time.Second << try
		case r.StatusCode == 404 || r.StatusCode == 410 || r.StatusCode == 451:
			r.Body.Close()
			return nil, errGone
		case r.StatusCode == 401:
			r.Body.Close()
			return nil, errToken
		case r.StatusCode >= 400:
			var m struct{ Message string }
			json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&m)
			r.Body.Close()
			return nil, core.Bad(422, "%s answered %d to %s: %s", q.URL.Host, r.StatusCode, q.URL.Path, m.Message)
		default:
			return r, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

const jsonType = "application/vnd.github+json"

func (c *client) get(ctx context.Context, at string, out any) error {
	_, err := c.page(ctx, at, out)
	return err
}

func (c *client) page(ctx context.Context, at string, out any) (next string, err error) {
	r, err := c.do(ctx, "GET", at, jsonType, nil)
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		return "", core.Bad(502, "The answer of %s to %s can't be read: %v", c.host(), r.Request.URL.Path, err)
	}
	for _, l := range strings.Split(r.Header.Get("Link"), ",") {
		if u, rel, ok := strings.Cut(l, ">;"); ok && strings.Contains(rel, `rel="next"`) {
			next = strings.TrimPrefix(strings.TrimSpace(u), "<")
			if a, err := url.Parse(next); err != nil || a.Host != r.Request.URL.Host {
				return "", core.Bad(502, "%s sends us to another server.", c.host())
			}
		}
	}
	return next, nil
}

// each walks through a list, page by page, until f gives false.
func each[T any](ctx context.Context, c *client, at string, f func(*T) (bool, error)) error {
	if strings.Contains(at, "?") {
		at += "&per_page=100"
	} else {
		at += "?per_page=100"
	}
	for at != "" {
		var l []*T
		next, err := c.page(ctx, at, &l)
		if err != nil {
			return err
		}
		for _, x := range l {
			if more, err := f(x); err != nil || !more {
				return err
			}
		}
		at = next
	}
	return nil
}

func (c *client) graph(ctx context.Context, q string, vars M, out any) error {
	r, err := c.do(ctx, "POST", c.GraphQL, "application/json", M{"query": q, "variables": vars})
	if err != nil {
		return err
	}
	defer r.Body.Close()
	var a struct {
		Data   json.RawMessage
		Errors []struct{ Message string }
	}
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		return err
	}
	if len(a.Errors) > 0 {
		return core.Bad(422, "%s", a.Errors[0].Message)
	}
	return json.Unmarshal(a.Data, out)
}

// file gets something that isn't JSON.
func (c *client) file(ctx context.Context, at, accept string) (io.ReadCloser, http.Header, error) {
	r, err := c.do(ctx, "GET", at, accept, nil)
	if err != nil {
		return nil, nil, err
	}
	return r.Body, r.Header, nil
}
