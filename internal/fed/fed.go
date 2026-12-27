// Package fed lets instances work together. People can star and follow
// repositories elsewhere, open issues there, answer, and offer changes from a
// copy that they keep here. It speaks ActivityPub, with the words of ForgeFed
// for what a forge adds. Only what is public ever leaves the instance.
package fed

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/markup"
	"github.com/itzmetanjim/merganser/internal/web"
)

// M is an object.
type M = map[string]any

// Fed is the component.
type Fed struct {
	S    *core.Service
	Web  *web.Web
	Mark *markup.Renderer

	client *http.Client
	key    *rsa.PrivateKey
	pub    string // the public half, as others read it

	mu        sync.Mutex
	recent    map[string]cached
	blocks    []string
	blockedAt time.Time
}

type cached struct {
	doc  M
	when time.Time
}

const (
	kind   = "application/activity+json"
	accept = `application/activity+json, application/ld+json; profile="https://www.w3.org/ns/activitystreams"`
	all    = "https://www.w3.org/ns/activitystreams#Public"
	most   = 1 << 20
)

// New connects the component to an instance.
func New(s *core.Service, w *web.Web) (*Fed, error) {
	x := &Fed{S: s, Web: w, Mark: &markup.Renderer{S: s}, client: core.Client(s.Cfg.Federation.AllowPrivateHosts, 20*time.Second), recent: map[string]cached{}}
	ctx := context.Background()
	text := s.Get(ctx, "fed-key")
	if text == "" {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return nil, err
		}
		b, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			return nil, err
		}
		text = s.Seal(string(b))
		if err := s.Set(ctx, "fed-key", text, 0); err != nil {
			return nil, err
		}
	}
	text, err := s.Unseal(text)
	if err != nil {
		return nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey([]byte(text))
	if err != nil {
		return nil, err
	}
	x.key = k.(*rsa.PrivateKey)
	b, err := x509.MarshalPKIXPublicKey(&x.key.PublicKey)
	if err != nil {
		return nil, err
	}
	x.pub = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: b}))
	s.On(x.event)
	s.Handle("fed-send", x.sendTask)
	s.Handle("fed-tell", x.tellTask)
	s.Handle("fed-take", x.takeTask)
	s.Handle("fed-copy", x.copyTask)
	s.Handle("fed-goodbye", x.goodbyeTask)
	s.Handle("fed-gone", x.goneTask)
	x.pages()
	return x, nil
}

// Allowed reports whether this instance talks to a host.
func (x *Fed) Allowed(host string) bool {
	host = strings.ToLower(host)
	bare := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		bare = h
	}
	in := func(l []string) bool {
		for _, s := range l {
			s = strings.ToLower(s)
			if s == host || s == bare || strings.HasPrefix(s, "*.") && strings.HasSuffix(bare, s[1:]) {
				return true
			}
		}
		return false
	}
	c := x.S.Cfg.Federation
	return host != "" && host != x.S.Cfg.Host() && !in(c.Block) && !in(x.blocked()) && (c.Mode == "open" || in(c.Allow))
}

// check refuses addresses that this instance doesn't talk to.
func (x *Fed) check(ctx context.Context, address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, core.Bad(422, "That isn't an address of another server.")
	}
	free := x.S.Cfg.Federation.AllowPrivateHosts
	if u.Scheme != "https" && !(free && u.Scheme == "http") {
		return nil, core.Bad(422, "Other servers are only reached over HTTPS.")
	}
	if !x.Allowed(u.Host) {
		return nil, core.Bad(422, "This server doesn't talk to %s.", u.Host)
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !free && (ip.IsPrivate() || ip.IsLoopback()) {
		return nil, core.Bad(422, "This server doesn't talk to %s.", u.Host)
	}
	return u, nil
}

// Signatures, by the draft that every server of this kind understands.

const signed = "(request-target) host date digest content-type"

func signing(r *http.Request, names []string) (string, error) {
	var l []string
	for _, n := range names {
		v := r.Header.Get(n)
		switch n {
		case "(request-target)":
			v = strings.ToLower(r.Method) + " " + r.URL.RequestURI()
		case "host":
			v = r.Host
			if v == "" {
				v = r.URL.Host
			}
		}
		if v == "" {
			return "", core.Bad(401, "The signature covers %s, which isn't there.", n)
		}
		l = append(l, n+": "+v)
	}
	return strings.Join(l, "\n"), nil
}

func (x *Fed) sign(r *http.Request, actor string, body []byte) error {
	r.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	names := strings.Fields(signed)[:3]
	if body != nil {
		h := sha256.Sum256(body)
		r.Header.Set("Digest", "SHA-256="+base64.StdEncoding.EncodeToString(h[:]))
		names = strings.Fields(signed)
	}
	text, err := signing(r, names)
	if err != nil {
		return err
	}
	h := sha256.Sum256([]byte(text))
	sig, err := rsa.SignPKCS1v15(rand.Reader, x.key, crypto.SHA256, h[:])
	if err != nil {
		return err
	}
	r.Header.Set("Signature", fmt.Sprintf(`keyId="%s#key",algorithm="rsa-sha256",headers="%s",signature="%s"`, actor, strings.Join(names, " "), base64.StdEncoding.EncodeToString(sig)))
	return nil
}

func params(s string) map[string]string {
	m := map[string]string{}
	for s != "" {
		k, rest, ok := strings.Cut(s, "=")
		if !ok {
			break
		}
		v := ""
		if strings.HasPrefix(rest, `"`) {
			v, rest, _ = strings.Cut(rest[1:], `"`)
			rest = strings.TrimPrefix(strings.TrimSpace(rest), ",")
		} else {
			v, rest, _ = strings.Cut(rest, ",")
		}
		m[strings.TrimSpace(k)] = v
		s = strings.TrimSpace(rest)
	}
	return m
}

// verify finds out who sent a request.
func (x *Fed) verify(ctx context.Context, r *http.Request, body []byte) (*core.User, M, error) {
	bad := func(s string, args ...any) (*core.User, M, error) { return nil, nil, core.Bad(401, s, args...) }
	p := params(r.Header.Get("Signature"))
	if p["keyId"] == "" || p["signature"] == "" {
		return bad("Requests here have to be signed.")
	}
	names := strings.Fields(strings.ToLower(p["headers"]))
	for _, n := range []string{"(request-target)", "host", "date", "digest"} {
		if !slices.Contains(names, n) {
			return bad("The signature has to cover %s.", n)
		}
	}
	when, err := http.ParseTime(r.Header.Get("Date"))
	if err != nil || time.Since(when).Abs() > time.Hour {
		return bad("The date of the request is off by more than an hour.")
	}
	h := sha256.Sum256(body)
	ok := false
	for _, d := range strings.Split(r.Header.Get("Digest"), ",") {
		if v, is := strings.CutPrefix(strings.TrimSpace(d), "SHA-256="); is || strings.HasPrefix(strings.ToLower(strings.TrimSpace(d)), "sha-256=") {
			if !is {
				_, v, _ = strings.Cut(d, "=")
			}
			ok = ok || v == base64.StdEncoding.EncodeToString(h[:])
		}
	}
	if !ok {
		return bad("The digest doesn't fit the body.")
	}
	text, err := signing(r, names)
	if err != nil {
		return nil, nil, err
	}
	sig, err := base64.StdEncoding.DecodeString(p["signature"])
	if err != nil {
		return bad("The signature can't be read.")
	}
	sum := sha256.Sum256([]byte(text))
	id, _, _ := strings.Cut(p["keyId"], "#")
	for _, fresh := range []bool{false, true} {
		u, doc, err := x.Actor(ctx, id, fresh)
		if err != nil {
			return bad("The sender can't be looked up: %v", err)
		}
		if k, err := publicKey(doc); err == nil && rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) == nil {
			return u, doc, nil
		}
	}
	return bad("The signature is wrong.")
}

func publicKey(doc M) (*rsa.PublicKey, error) {
	k, _ := doc["publicKey"].(M)
	if str(k, "owner") != str(doc, "id") {
		return nil, errors.New("the key belongs to somebody else")
	}
	b, _ := pem.Decode([]byte(str(k, "publicKeyPem")))
	if b == nil {
		return nil, errors.New("there is no key")
	}
	v, err := x509.ParsePKIXPublicKey(b.Bytes)
	if err != nil {
		if v, err = x509.ParsePKCS1PublicKey(b.Bytes); err != nil {
			return nil, err
		}
	}
	r, ok := v.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("the key isn't an RSA key")
	}
	return r, nil
}

// Reading from elsewhere.

func str(m M, k string) string { s, _ := m[k].(string); return s }

// ref is the address of something that is given whole or by its address.
func ref(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case M:
		if s := str(v, "id"); s != "" {
			return s
		}
		return str(v, "href")
	case []any:
		if len(v) > 0 {
			return ref(v[0])
		}
	}
	return ""
}

func refs(v any) []string {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		var l []string
		for _, e := range v {
			l = append(l, ref(e))
		}
		return l
	}
	return []string{ref(v)}
}

func is(doc M, kinds ...string) bool {
	for _, t := range refs(doc["type"]) {
		if slices.Contains(kinds, t) {
			return true
		}
	}
	return false
}

func host(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// raw gets a document. What it says about itself has to come from the server
// that it was read from.
// deleted is the answer about something that was there and never comes back.
type deleted struct{ error }

func (e deleted) Unwrap() error { return e.error }

func (x *Fed) raw(ctx context.Context, address, want string) (M, string, error) {
	address, _, _ = strings.Cut(address, "#")
	for range 4 {
		u, err := x.check(ctx, address)
		if err != nil {
			return nil, "", err
		}
		q, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
		if err != nil {
			return nil, "", err
		}
		q.Header.Set("Accept", want)
		q.Header.Set("User-Agent", x.S.Cfg.Instance.Name+" (+"+x.S.Cfg.Instance.URL+")")
		if err := x.sign(q, x.self(), nil); err != nil {
			return nil, "", err
		}
		r, err := x.client.Do(q)
		if err != nil {
			return nil, "", core.Bad(502, "%s doesn't answer: %v", u.Host, errors.Unwrap(err))
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, most+1))
		r.Body.Close()
		if err != nil {
			return nil, "", core.Bad(502, "%s broke off.", u.Host)
		}
		if r.StatusCode >= 300 && r.StatusCode < 400 {
			to, err := u.Parse(r.Header.Get("Location"))
			if err != nil {
				return nil, "", core.Bad(502, "%s sends us nowhere.", u.Host)
			}
			address = to.String()
			continue
		}
		if r.StatusCode != 200 || len(b) > most {
			err := core.Bad(map[bool]int{true: 404, false: 502}[r.StatusCode == 404 || r.StatusCode == 410], "%s answered %d.", u.Host, r.StatusCode)
			if r.StatusCode == http.StatusGone {
				err = deleted{err}
			}
			return nil, "", err
		}
		var m M
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, "", core.Bad(422, "There is nothing at %s that this server understands.", address)
		}
		return m, address, nil
	}
	return nil, "", core.Bad(502, "That address leads in circles.")
}

// Get reads an object from another instance.
func (x *Fed) Get(ctx context.Context, address string, fresh bool) (M, error) {
	address, _, _ = strings.Cut(address, "#")
	if _, err := x.check(ctx, address); err != nil {
		return nil, err // also what was read before the server was blocked
	}
	x.mu.Lock()
	c, ok := x.recent[address]
	if len(x.recent) > 2000 {
		clear(x.recent)
	}
	x.mu.Unlock()
	if ok && !fresh && time.Since(c.when) < 5*time.Minute {
		return c.doc, nil
	}
	m, at, err := x.raw(ctx, address, accept)
	if err != nil {
		return nil, err
	}
	id := str(m, "id")
	if id == "" {
		return nil, core.Bad(422, "There is nothing at %s that this server understands.", address)
	}
	if host(id) != host(at) {
		return nil, core.Bad(422, "%s speaks for %s.", host(at), host(id))
	}
	if id != at {
		// The page of something was given. Its own address has the last word.
		if m, at, err = x.raw(ctx, id, accept); err != nil {
			return nil, err
		}
		if str(m, "id") != id || host(at) != host(id) {
			return nil, core.Bad(422, "%s doesn't know its own address.", id)
		}
	}
	x.mu.Lock()
	x.recent[address], x.recent[id] = cached{m, time.Now()}, cached{m, time.Now()}
	x.mu.Unlock()
	return m, nil
}

var people = []string{"Person", "Service", "Application", "Organization", "Group"}

// Actor reads an account or a repository elsewhere. For a person, it also
// gives the account that stands for them here.
func (x *Fed) Actor(ctx context.Context, address string, fresh bool) (*core.User, M, error) {
	doc, err := x.Get(ctx, address, fresh)
	if err != nil {
		return nil, nil, err
	}
	if !is(doc, people...) || is(doc, "Repository") {
		return nil, doc, nil
	}
	name := str(doc, "preferredUsername")
	id := str(doc, "id")
	u, err := x.S.SaveRemote(ctx, &core.User{Login: name + "@" + host(id), Name: clip(str(doc, "name"), 100), Bio: clip(plain(str(doc, "summary")), 300), Website: str(doc, "url"), Host: host(id), ActorURL: id})
	if err != nil {
		return nil, nil, err
	}
	return u, doc, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// Find turns what somebody types into the address of an object: a page, an
// account such as @mira@example.org, or the address itself.
func (x *Fed) Find(ctx context.Context, s string) (string, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "://") {
		return s, nil
	}
	name, h, ok := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(s, "acct:"), "@"), "@")
	if !ok || name == "" || h == "" || strings.Contains(h, "/") {
		if a, b, ok := strings.Cut(s, "/"); ok && strings.Contains(a, ".") && b != "" {
			return "https://" + s, nil
		}
		return "", core.Bad(422, "Give the address of a page on another server, or an account such as mira@example.org.")
	}
	m, err := x.finger(ctx, name, h)
	if err != nil {
		return "", err
	}
	for _, l := range list(m["links"]) {
		if l, ok := l.(M); ok && str(l, "rel") == "self" && strings.Contains(str(l, "type"), "json") {
			return str(l, "href"), nil
		}
	}
	return "", core.Bad(404, "%s has no account %s.", h, name)
}

func (x *Fed) finger(ctx context.Context, name, h string) (M, error) {
	at := "https"
	if x.S.Cfg.Federation.AllowPrivateHosts && !x.S.Cfg.Secure() {
		at = "http"
	}
	m, _, err := x.raw(ctx, at+"://"+h+"/.well-known/webfinger?resource="+url.QueryEscape("acct:"+name+"@"+h), "application/jrd+json, application/json")
	return m, err
}

func list(v any) []any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		return v
	}
	return []any{v}
}

// Sending.

type parcel struct {
	From, To string
	Body     json.RawMessage
}

// Send puts an activity in the queue for one or more inboxes.
func (x *Fed) Send(ctx context.Context, from string, activity M, inboxes ...string) error {
	activity["@context"] = words
	if str(activity, "id") == "" {
		activity["id"] = x.url("/_fed/activities/%s", core.RandHex(16))
	}
	activity["actor"] = from
	b, err := json.Marshal(activity)
	if err != nil {
		return err
	}
	slices.Sort(inboxes)
	for _, to := range slices.Compact(inboxes) {
		if to == "" || !x.Allowed(host(to)) {
			continue
		}
		if err := x.S.Later(ctx, "fed-send", "", parcel{from, to, b}, 0); err != nil {
			return err
		}
	}
	return nil
}

func (x *Fed) sendTask(ctx context.Context, t *core.Task) error {
	var p parcel
	if json.Unmarshal([]byte(t.Payload), &p) != nil {
		return nil
	}
	u, err := x.check(ctx, p.To)
	if err != nil {
		return nil // blocked since then
	}
	q, err := http.NewRequestWithContext(ctx, "POST", u.String(), bytes.NewReader(p.Body))
	if err != nil {
		return nil
	}
	q.Header.Set("Content-Type", kind)
	q.Header.Set("User-Agent", x.S.Cfg.Instance.Name+" (+"+x.S.Cfg.Instance.URL+")")
	if err := x.sign(q, p.From, p.Body); err != nil {
		return err
	}
	r, err := x.client.Do(q)
	if err != nil {
		x.host(ctx, u.Host, err.Error())
		return err
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 500))
	r.Body.Close()
	switch {
	case r.StatusCode < 300:
		x.host(ctx, u.Host, "")
		return nil
	case r.StatusCode == 429 || r.StatusCode >= 500:
		err = fmt.Errorf("%s answered %s", u.Host, r.Status)
		x.host(ctx, u.Host, err.Error())
		return err
	}
	x.S.Log.Warn("federation", "to", p.To, "status", r.StatusCode, "answer", string(b))
	x.host(ctx, u.Host, fmt.Sprintf("answered %s: %s", r.Status, b))
	return nil
}

// host remembers how it went with another server, for the administrators.
func (x *Fed) host(ctx context.Context, h, problem string) {
	x.S.DB.Exec(ctx, "INSERT INTO fed_hosts (host,name,software,state,last_error,seen_at) VALUES (?,'','','',?,?) ON CONFLICT (host) DO UPDATE SET last_error=excluded.last_error, seen_at=CASE WHEN excluded.last_error='' THEN excluded.seen_at ELSE fed_hosts.seen_at END", h, problem, db.Now())
}
