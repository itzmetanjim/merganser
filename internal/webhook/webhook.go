// Package webhook tells other programs about events over HTTP.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Sender delivers webhooks.
type Sender struct {
	S *core.Service
	// Retry says how long to wait before each further try after a failure of
	// the other side.
	Retry  []time.Duration
	client *http.Client
}

// New connects a sender to the events of a service and to the API.
func New(s *core.Service, a *api.API) *Sender {
	w := &Sender{S: s, client: core.Client(s.Cfg.Limits.WebhookPrivate, 10*time.Second), Retry: []time.Duration{30 * time.Second, 5 * time.Minute, time.Hour}}
	s.On(w.event)
	s.Handle("webhook", w.task)
	if a != nil {
		a.Ping, a.Redeliver = w.Ping, w.Redeliver
	}
	return w
}

type job struct {
	Delivery int64
	Try      int
}

// hooks finds who wants to know about an event.
func (w *Sender) hooks(ctx context.Context, e *core.Event) []*core.Hook {
	q, args := []string{}, []any{}
	owner := int64(0)
	if e.Repo != nil {
		owner = e.Repo.OwnerID
		q = append(q, "(t.repo_id=? AND t.app_id=0)", "(t.org_id=? AND t.app_id=0)", "t.app_id IN (SELECT app_id FROM installations i WHERE i.owner_id=? AND i.suspended_at=0 AND (i.all_repos=1 OR EXISTS (SELECT 1 FROM installation_repos r WHERE r.installation_id=i.id AND r.repo_id=?)))")
		args = append(args, e.Repo.ID, owner, owner, e.Repo.ID)
	} else if e.Org != nil {
		owner = e.Org.ID
		q = append(q, "(t.org_id=? AND t.app_id=0)", "t.app_id IN (SELECT app_id FROM installations i WHERE i.owner_id=? AND i.suspended_at=0)")
		args = append(args, owner, owner)
	}
	if len(q) == 0 {
		return nil
	}
	l, err := db.Many[core.Hook](ctx, w.S.DB, "WHERE t.active=1 AND ("+strings.Join(q, " OR ")+")", args...)
	if err != nil {
		w.S.Log.Error("webhooks", "error", err)
	}
	app, _ := e.Extra["app"].(int64)
	return slices.DeleteFunc(l, func(h *core.Hook) bool {
		if e.Name == "installation" {
			return h.AppID != app
		}
		return !slices.Contains(h.Events.V, "*") && !slices.Contains(h.Events.V, e.Name)
	})
}

func (w *Sender) event(ctx context.Context, e *core.Event) {
	if !w.S.Cfg.Components.Webhooks || e.Name == "follow" {
		return
	}
	hooks := w.hooks(ctx, e)
	if len(hooks) == 0 {
		return
	}
	who := e.Sender
	if e.Repo != nil && e.Repo.Private() {
		who = w.S.Owner(ctx, e.Repo) // the hook may see what its repository has
	}
	p := api.Renderer(core.As(ctx, who), w.S).Payload(e)
	for _, h := range hooks {
		if err := w.queue(ctx, h, e.Name, e.Action, p, repoID(e)); err != nil {
			w.S.Log.Error("webhook", "hook", h.ID, "error", err)
		}
	}
}

func repoID(e *core.Event) int64 {
	if e.Repo != nil {
		return e.Repo.ID
	}
	return 0
}

func (w *Sender) queue(ctx context.Context, h *core.Hook, event, action string, p api.M, repo int64) error {
	if h.AppID != 0 {
		// Apps learn which installation the event belongs to.
		id, _ := w.S.DB.Int(ctx, "SELECT id FROM installations WHERE app_id=? AND owner_id=(SELECT owner_id FROM repos WHERE id=?)", h.AppID, repo)
		if id != 0 {
			q := api.M{}
			for k, v := range p {
				q[k] = v
			}
			q["installation"] = api.M{"id": id, "node_id": "I" + strconv.FormatInt(id, 10)}
			p = q
		}
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(b) > 25<<20 {
		return fmt.Errorf("the payload of %s is over 25 MB", event)
	}
	d := &core.Delivery{HookID: h.ID, GUID: guid(), Event: event, Action: action, Status: "pending", URL: h.URL, Payload: string(b), RepoID: repo, CreatedAt: db.Now()}
	if err := db.Insert(ctx, w.S.DB, d); err != nil {
		return err
	}
	return w.S.Later(ctx, "webhook", "", job{Delivery: d.ID}, 0)
}

func guid() string {
	s := core.RandHex(16)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func (w *Sender) task(ctx context.Context, t *core.Task) error {
	var j job
	if err := json.Unmarshal([]byte(t.Payload), &j); err != nil {
		return nil
	}
	d, err := db.ByID[core.Delivery](ctx, w.S.DB, j.Delivery)
	if err != nil {
		return nil // the hook is gone
	}
	h, err := db.ByID[core.Hook](ctx, w.S.DB, d.HookID)
	if err != nil {
		return nil
	}
	if d.Status != "pending" {
		n := *d
		n.ID, n.Redelivery, n.CreatedAt, n.Status, n.Code = 0, true, db.Now(), "pending", 0
		if err := db.Insert(ctx, w.S.DB, &n); err != nil {
			return err
		}
		d = &n
	}
	if !w.send(ctx, h, d) && j.Try < len(w.Retry) && h.Active {
		return w.S.Later(ctx, "webhook", "", job{Delivery: d.ID, Try: j.Try + 1}, w.Retry[j.Try])
	}
	return nil
}

func sign(f func() hash.Hash, secret, body string) string {
	m := hmac.New(f, []byte(secret))
	m.Write([]byte(body))
	return hex.EncodeToString(m.Sum(nil))
}

// send makes one request and records what came of it. It reports false when
// a later try may help.
func (w *Sender) send(ctx context.Context, h *core.Hook, d *core.Delivery) bool {
	body, ctype := d.Payload, "application/json"
	if h.ContentType == "form" {
		body, ctype = "payload="+url.QueryEscape(d.Payload), "application/x-www-form-urlencoded"
	}
	head := map[string]string{"Accept": "*/*", "Content-Type": ctype, "User-Agent": "Forge-Hookshot/" + core.Version}
	kind, target := "repository", h.RepoID
	switch {
	case h.AppID != 0:
		kind, target = "integration", h.AppID
	case h.OrgID != 0:
		kind, target = "organization", h.OrgID
	}
	set := func(prefix string) {
		head[prefix+"Event"], head[prefix+"Delivery"], head[prefix+"Hook-ID"] = d.Event, d.GUID, strconv.FormatInt(h.ID, 10)
		head[prefix+"Hook-Installation-Target-Type"], head[prefix+"Hook-Installation-Target-ID"] = kind, strconv.FormatInt(target, 10)
	}
	set("X-Forge-")
	if w.S.Cfg.Compat.Headers {
		set("X-GitHub-")
	}
	if s := w.S.HookSecret(h); s != "" {
		sum := sign(sha256.New, s, body)
		head["X-Forge-Signature-256"] = "sha256=" + sum
		if w.S.Cfg.Compat.Headers {
			head["X-Hub-Signature-256"], head["X-Hub-Signature"] = "sha256="+sum, "sha1="+sign(sha1.New, s, body)
		}
	}
	d.RequestHeaders.V = map[string]any{}
	for k, v := range head {
		d.RequestHeaders.V[k] = v
	}
	d.URL = h.URL
	start := time.Now()
	good, again := false, true
	req, err := http.NewRequestWithContext(ctx, "POST", h.URL, bytes.NewReader([]byte(body)))
	if err == nil {
		for k, v := range head {
			req.Header.Set(k, v)
		}
		var res *http.Response
		c := w.client
		if h.Insecure {
			c = core.InsecureClient(w.S.Cfg.Limits.WebhookPrivate, 10*time.Second)
		}
		if res, err = c.Do(req); err == nil {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
			res.Body.Close()
			d.Code, d.Response = int64(res.StatusCode), strings.ToValidUTF8(string(b), "\ufffd")
			d.ResponseHeaders.V = map[string]any{}
			for k := range res.Header {
				d.ResponseHeaders.V[k] = res.Header.Get(k)
			}
			d.Status = http.StatusText(res.StatusCode)
			good = res.StatusCode < 300
			again = res.StatusCode >= 500 || res.StatusCode == 429
			if good {
				d.Status = "OK"
			}
		}
	}
	if err != nil {
		d.Status = "failed to connect to host"
		if strings.Contains(err.Error(), "imeout") {
			d.Status = "timed out"
		}
		d.Response = err.Error()
	}
	d.Duration = time.Since(start).Milliseconds()
	if err := db.Save(ctx, w.S.DB, d); err != nil {
		w.S.Log.Error("webhook", "error", err)
	}
	w.S.DB.Exec(ctx, "UPDATE hooks SET last_code=?, last_message=? WHERE id=?", d.Code, d.Status, h.ID)
	return good || !again
}

// Ping sends a hello, so that people can see whether a new hook works.
func (w *Sender) Ping(ctx context.Context, h *core.Hook) error {
	x := api.Renderer(ctx, w.S)
	p := api.M{"zen": "Small commits, clear messages.", "hook_id": h.ID, "hook": x.Hook(h)}
	if u := core.From(ctx).User; u != nil {
		p["sender"] = x.User(u)
	}
	if h.RepoID != 0 {
		if r, err := w.S.RepoByID(ctx, h.RepoID); err == nil {
			p["repository"] = x.Repo(r)
		}
	} else if h.OrgID != 0 {
		p["organization"] = x.Org(w.S.UserByID(ctx, h.OrgID))
	}
	return w.queue(ctx, h, "ping", "", p, h.RepoID)
}

// Redeliver sends the same thing once more.
func (w *Sender) Redeliver(ctx context.Context, d *core.Delivery) error {
	return w.S.Later(ctx, "webhook", "", job{Delivery: d.ID, Try: len(w.Retry)}, 0)
}
