package ci

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
)

// day stands in for the API of Daytona. It wants a key for the regions that do
// there, and a sandbox goes through the statuses it is given.
type day struct {
	t       *testing.T
	then    []string // answers after the first one
	drop    bool     // the first answer to a create gets lost
	keys    []string
	waits   int
	started int
	deleted int
}

func (d *day) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	say := func(code int, v string) { w.WriteHeader(code); io.WriteString(w, v) }
	switch r.Method + " " + r.URL.Path {
	case "POST /sandboxes":
		var m struct {
			Region string `json:"region_id"`
			Key    string `json:"idempotency_key"`
		}
		json.Unmarshal(b, &m)
		switch m.Region {
		case "earth", "us", "us-east", "eu", "eu-central":
			if m.Key == "" {
				say(400, `{"error":{"code":"IDEMPOTENCY_KEY_REQUIRED"}}`)
				return
			}
		}
		if len(m.Key) > 256 || strings.ContainsFunc(m.Key, func(c rune) bool { return c <= ' ' || c > '~' }) {
			d.t.Errorf("the key %q isn't one", m.Key)
		}
		if d.keys = append(d.keys, m.Key); d.drop && len(d.keys) == 1 {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		say(202, `{"id":"day1","status":"pending","toolbox_proxy_url":"http://`+r.Host+`/toolbox"}`)
	case "GET /sandboxes/day1":
		say(200, d.then[min(d.waits, len(d.then)-1)])
		d.waits++
	case "POST /toolbox/day1/processes":
		d.started++
		say(201, `{"id":"proc1"}`)
	case "DELETE /sandboxes/day1":
		d.deleted++
		say(202, `{"id":"day1","status":"deleting"}`)
	default:
		d.t.Errorf("nobody should ask %s %s", r.Method, r.URL)
		say(404, `{}`)
	}
}

func (d *day) start(region string) (string, error) {
	h := httptest.NewServer(d)
	defer h.Close()
	c := config.Default()
	c.CI.DaytonaKey, c.CI.DaytonaURL, c.CI.DaytonaRegion = "key", h.URL, region
	return daytona{}.start(context.Background(), &CI{S: &core.Service{Cfg: c}}, &core.Job{ID: 7}, "token")
}

func TestDaytonaRegions(t *testing.T) {
	seen := map[string]bool{}
	for _, region := range []string{"", "earth", "us", "us-east", "eu", "eu-central", "eu-central-fra-1"} {
		d := &day{t: t, then: []string{`{"status":"running"}`}}
		if id, err := d.start(region); err != nil || id != "day1" || d.started != 1 || d.deleted != 0 {
			t.Errorf("%q: %s, %v, started %d, deleted %d", region, id, err, d.started, d.deleted)
			continue
		}
		if seen[d.keys[0]] {
			t.Error("two sandboxes have one key", d.keys[0])
		}
		seen[d.keys[0]] = true
	}
}

func TestDaytonaLostAnswer(t *testing.T) {
	d := &day{t: t, drop: true, then: []string{`{"status":"running"}`}}
	if id, err := d.start("us"); err != nil || id != "day1" {
		t.Fatal(id, err)
	}
	if len(d.keys) != 2 || d.keys[0] != d.keys[1] {
		t.Error("asking again used other keys", d.keys)
	}
}

func TestDaytonaFailures(t *testing.T) {
	for _, x := range []struct{ status, more, want string }{
		{"failed", `,"error":"boot_timed_out"`, "is failed: boot_timed_out"},
		{"lost", `,"error":"the host went away"`, "is lost: the host went away"},
		{"deleting", ``, "is deleting: no reason was given"},
		{"deleted", `,"error":null,"last_error":null`, "is deleted: no reason was given"},
		{"stopping", ``, "is stopping: "},
		{"stopped", `,"last_error":"QUEUE_TIMEOUT"`, "is stopped: QUEUE_TIMEOUT"},
	} {
		d := &day{t: t, then: []string{`{"status":"booting"}`, `{"status":"` + x.status + `"` + x.more + `}`}}
		id, err := d.start("")
		if err == nil || !strings.Contains(err.Error(), x.want) || id != "" {
			t.Errorf("%s: %q, %v", x.status, id, err)
		}
		if d.waits != 2 || d.started != 0 || d.deleted != 1 {
			t.Errorf("%s: asked %d times, started %d, deleted %d", x.status, d.waits, d.started, d.deleted)
		}
	}
}
