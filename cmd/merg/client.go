package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/brand"
)

// M is an object from the API.
type M = map[string]any

// failure is an answer that isn't a success.
type failure struct {
	Code int
	URL  string
	Msg  string
	Body []byte
}

func (f *failure) Error() string {
	return fmt.Sprintf("%s (HTTP %d, %s)", f.Msg, f.Code, f.URL)
}

func notFound(err error) bool {
	var f *failure
	return errors.As(err, &f) && f.Code == 404
}

func (s *site) rest() string {
	if s.name == "github.com" {
		return "https://api.github.com"
	}
	return s.url + "/api/v3"
}

func (s *site) graph() string {
	if s.name == "github.com" {
		return "https://api.github.com/graphql"
	}
	return s.url + "/api/graphql"
}

// send makes one request. The path may be a whole address.
func (a *app) send(method, path string, body io.Reader, head http.Header) (*http.Response, error) {
	s, err := a.site()
	if err != nil {
		return nil, err
	}
	u := path
	if !strings.Contains(path, "://") {
		u = s.rest() + "/" + strings.TrimPrefix(path, "/")
	}
	r, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Accept", "application/vnd.github+json")
	r.Header.Set("User-Agent", "merg/"+brand.Version)
	r.Header.Set("Time-Zone", time.Local.String())
	if body != nil {
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	// The token goes to its own host and nowhere else.
	if h := r.URL.Host; s.token != "" && (h == s.name || h == "api."+s.name || h == "uploads."+s.name) {
		r.Header.Set("Authorization", "token "+s.token)
	}
	for k, v := range head {
		r.Header[k] = v
	}
	if os.Getenv("MERG_DEBUG") != "" {
		fmt.Fprintf(a.err, "* %s %s\n", method, u)
	}
	x, err := http.DefaultClient.Do(r)
	if err != nil {
		var e *url.Error
		if errors.As(err, &e) {
			return nil, fmt.Errorf("%s can't be reached: %w", s.name, e.Err)
		}
		return nil, err
	}
	return x, nil
}

func (a *app) fail(x *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(x.Body, 1<<20))
	f := &failure{Code: x.StatusCode, URL: x.Request.URL.String(), Body: b, Msg: http.StatusText(x.StatusCode)}
	var m struct {
		Message string
		Errors  []json.RawMessage
	}
	if json.Unmarshal(b, &m) == nil && m.Message != "" {
		f.Msg = m.Message
		for _, e := range m.Errors {
			var o struct{ Message, Resource, Field, Code string }
			var s string
			if json.Unmarshal(e, &s) == nil {
				f.Msg += "\n" + s
			} else if json.Unmarshal(e, &o) == nil {
				if o.Message != "" {
					f.Msg += "\n" + o.Message
				} else if o.Field != "" {
					f.Msg += "\n" + o.Resource + "." + o.Field + ": " + strings.ReplaceAll(o.Code, "_", " ")
				}
			}
		}
	}
	if x.StatusCode == 401 && a.at != nil {
		if a.at.token == "" {
			return needLogin{a.at.name}
		}
		f.Msg += "\nThe token isn't valid any more. Sign in again with: merg auth login --hostname " + a.at.name
	}
	return f
}

// do sends an object and reads one.
func (a *app) do(method, path string, in, out any) error {
	_, err := a.doPage(method, path, in, out)
	return err
}

func (a *app) doPage(method, path string, in, out any) (next string, err error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return "", err
		}
		body = bytes.NewReader(b)
	}
	x, err := a.send(method, path, body, nil)
	if err != nil {
		return "", err
	}
	defer x.Body.Close()
	if x.StatusCode >= 300 {
		return "", a.fail(x)
	}
	if out != nil && x.StatusCode != 204 {
		d := json.NewDecoder(x.Body)
		d.UseNumber()
		if err := d.Decode(out); err != nil && err != io.EOF {
			return "", fmt.Errorf("the answer of %s can't be read: %w", path, err)
		}
	}
	return nextPage(x.Header.Get("Link")), nil
}

var reNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func nextPage(link string) string {
	if m := reNext.FindStringSubmatch(link); m != nil {
		return m[1]
	}
	return ""
}

func (a *app) get(path string, out any) error { return a.do("GET", path, nil, out) }

// list reads pages until there are enough. The key names the list inside of
// answers that have a count around it.
func (a *app) list(path, key string, limit int) ([]M, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	path += sep + fmt.Sprintf("per_page=%d", min(100, max(1, limit)))
	out := []M{}
	for path != "" && len(out) < limit {
		var l []M
		var err error
		if key == "" {
			path, err = a.doPage("GET", path, nil, &l)
		} else {
			var raw map[string]json.RawMessage
			if path, err = a.doPage("GET", path, nil, &raw); err == nil {
				d := json.NewDecoder(bytes.NewReader(raw[key]))
				d.UseNumber()
				err = d.Decode(&l)
			}
		}
		if err != nil {
			return nil, err
		}
		out = append(out, l...)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// graphql asks with a query.
func (a *app) graphql(q string, vars M, out any) error {
	s, err := a.site()
	if err != nil {
		return err
	}
	var r struct {
		Data   json.RawMessage
		Errors []struct {
			Message string
			Type    string
			Path    []any
		}
	}
	if err := a.do("POST", s.graph(), M{"query": q, "variables": vars}, &r); err != nil {
		return err
	}
	if len(r.Errors) > 0 {
		var l []string
		code := 422
		for _, e := range r.Errors {
			l = append(l, e.Message)
			if e.Type == "NOT_FOUND" {
				code = 404
			}
		}
		return &failure{Code: code, URL: s.graph(), Msg: strings.Join(l, "\n")}
	}
	if out == nil {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(r.Data))
	d.UseNumber()
	return d.Decode(out)
}

// at reads a value deep inside of an answer.
func at(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func str(v any, path ...string) string {
	switch x := at(v, path...).(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return fmt.Sprint(x)
	default:
		return fmt.Sprint(x)
	}
}

func num(v any, path ...string) int64 {
	switch x := at(v, path...).(type) {
	case json.Number:
		n, _ := x.Int64()
		return n
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

func yes(v any, path ...string) bool { b, _ := at(v, path...).(bool); return b }

func list(v any, path ...string) []any { l, _ := at(v, path...).([]any); return l }

func objs(v any, path ...string) []M {
	var out []M
	for _, x := range list(v, path...) {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func when(v any, path ...string) time.Time {
	t, _ := time.Parse(time.RFC3339, str(v, path...))
	return t
}

func esc(s string) string { return url.PathEscape(s) }

func escPath(s string) string {
	p := strings.Split(s, "/")
	for i := range p {
		p[i] = url.PathEscape(p[i])
	}
	return strings.Join(p, "/")
}

func decode(r io.Reader, v any) error {
	d := json.NewDecoder(r)
	d.UseNumber()
	return d.Decode(v)
}
