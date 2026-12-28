package server

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/db/dbtest"
	"github.com/itzmetanjim/merganser/internal/demo"
	"github.com/itzmetanjim/merganser/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

type out struct{ t testing.TB }

func (l out) Write(b []byte) (int, error) { l.t.Logf("%s", b); return len(b), nil }

// start runs an instance with the sample content on a local port.
func start(t testing.TB, change ...func(*config.Config)) (*Server, *httptest.Server, *demo.Demo) {
	t.Helper()
	c := config.Default()
	h := httptest.NewUnstartedServer(nil)
	c.Instance.URL = "http://" + h.Listener.Addr().String()
	c.Instance.Data = t.TempDir()
	c.Database.URL = dbtest.URL(t)
	c.Limits.WebhookPrivate, c.Dependencies.Database, c.Accounts.LeakedPasswords = true, "", ""
	for _, f := range change {
		f(c)
	}
	if err := c.Reload(); err != nil {
		t.Fatal(err)
	}
	x, err := New(c, slog.New(slog.NewTextHandler(out{t}, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		t.Fatal(err)
	}
	d, err := demo.Fill(context.Background(), x.S, x.Fakes()...)
	if err != nil {
		t.Fatal(err)
	}
	h.Config.Handler = x
	h.Start()
	x.S.Start()
	t.Cleanup(func() {
		if x.CI != nil {
			x.CI.Close()
		}
		h.Close()
		x.S.Close()
	})
	return x, h, d
}

func browser() *http.Client {
	j, _ := cookiejar.New(nil)
	return &http.Client{Jar: j, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func signIn(t testing.TB, c *http.Client, base, login string) {
	t.Helper()
	r, err := c.PostForm(base+"/login", url.Values{"login": {login}, "password": {demo.Password}})
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 303 {
		t.Fatalf("signing in gave %d", r.StatusCode)
	}
}

var (
	reLink = regexp.MustCompile(`(?:href|src|action)="(/[^"]*)"`)
	reNum  = regexp.MustCompile(`\d+`)
	reHex  = regexp.MustCompile(`[0-9a-f]{7,64}`)
)

// reGoValue finds what a template prints when it gets more than a text.
var reGoValue = regexp.MustCompile(`>[^<]*(?:map\[\w*:|&lt;nil&gt;|%!\w?\()[^<]*<`)

// TestCrawl follows every link that the pages have, for three people who may
// see different things. Nothing may break and no link may lead nowhere.
func TestCrawl(t *testing.T) {
	x, h, _ := start(t, open, func(c *config.Config) {
		c.AI.Enabled, c.AI.Agents = true, []config.Agent{{ID: "duck", Name: "Rubber duck", Command: []string{"true"}, OnServer: true, SendsTo: "nobody"}}
	})
	t.Cleanup(x.AI.Close)
	for _, who := range []string{"mira", "oyelaran", ""} {
		t.Run("as "+who, func(t *testing.T) {
			t.Parallel()
			crawl(t, h.URL, who)
		})
	}
}

// crawl follows the links as somebody, or as nobody.
func crawl(t *testing.T, base, who string) {
	t.Helper()
	c := browser()
	if who != "" {
		signIn(t, c, base, who)
	}
	seen, kinds := map[string]bool{}, map[string]int{}
	from := map[string]string{}
	todo := []string{"/", "/explore", "/harbor/tidepool", "/harbor/kelp", "/help/api", "/about", "/settings/profile", "/search?q=tide"}
	bad := map[string]string{}
	pages := 0
	type visit struct {
		p, kind string
		u       *url.URL
		code    int
		head    http.Header
		body    string
		err     error
	}
	for len(todo) > 0 && pages < 4000 {
		var now []*visit
		for len(todo) > 0 && len(now) < 12 {
			p := todo[0]
			todo = todo[1:]
			u, err := url.Parse(p)
			if err != nil {
				t.Errorf("bad address %q on %s", p, from[p])
				continue
			}
			u.Fragment = ""
			if seen[u.String()] || strings.HasPrefix(u.Path, "/logout") {
				continue
			}
			seen[u.String()] = true
			// A few of each kind of page are enough.
			q := u.Query()
			var ks []string
			for k := range q {
				ks = append(ks, k)
			}
			slices.Sort(ks)
			kind := reNum.ReplaceAllString(reHex.ReplaceAllString(u.Path, "H"), "N") + "?" + strings.Join(ks, "&")
			if parts := strings.Split(u.Path, "/"); len(parts) > 5 {
				kind = strings.Join(parts[:4], "/") + "/…?" + strings.Join(ks, "&")
				if parts[3] == "actions" {
					kind = strings.Join(parts[:5], "/") + "/" + parts[len(parts)-2] + "?" + strings.Join(ks, "&")
					kind = reNum.ReplaceAllString(kind, "N")
				}
			}
			if kinds[kind]++; kinds[kind] > 5 {
				continue
			}
			now = append(now, &visit{p: p, kind: kind, u: u})
		}
		var wg sync.WaitGroup
		for _, v := range now {
			wg.Go(func() {
				r, err := c.Get(base + v.u.String())
				if v.err = err; err != nil {
					return
				}
				b, _ := io.ReadAll(r.Body)
				r.Body.Close()
				v.code, v.head, v.body = r.StatusCode, r.Header, string(b)
			})
		}
		wg.Wait()
		for _, v := range now {
			pages++
			if v.err != nil {
				t.Fatal(v.err)
			}
			u, p := v.u, v.p
			if os.Getenv("CRAWL") != "" {
				fmt.Println(who, v.code, u, len(v.body))
			}
			switch {
			case v.code >= 400 && v.code != 401 && v.code != 403:
				bad[v.kind] = fmt.Sprintf("%d %s (from %s)", v.code, u, from[p])
			case v.code >= 300 && v.code < 400:
				if l := v.head.Get("Location"); strings.HasPrefix(l, "/") && !strings.HasPrefix(l, "/login") {
					from[l] = u.String()
					todo = append(todo, l)
				}
			}
			if !strings.HasPrefix(v.head.Get("Content-Type"), "text/html") {
				continue
			}
			if strings.Contains(v.body, "ZgotmplZ") {
				bad[v.kind+" z"] = "a value was filtered on " + u.String()
			}
			if m := reGoValue.FindString(v.body); m != "" {
				bad[v.kind+" v"] = "a value was printed as it is on " + u.String() + ": " + m
			}
			for _, m := range misshapen(v.body) {
				bad[" shape "+m] = m + " on " + u.String()
			}
			for _, m := range reLink.FindAllStringSubmatch(v.body, -1) {
				l := html.UnescapeString(m[1])
				if strings.Contains(m[0], "action=") || strings.HasPrefix(l, "/assets/") || strings.HasPrefix(l, "//") {
					continue
				}
				if _, ok := from[l]; !ok {
					from[l] = u.String()
					todo = append(todo, l)
				}
			}
		}
	}
	var ks []string
	for k := range bad {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	for _, k := range ks {
		t.Error(bad[k])
	}
	t.Logf("%d pages", pages)
}
