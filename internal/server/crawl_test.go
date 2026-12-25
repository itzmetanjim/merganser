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
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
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
	c.Limits.WebhookPrivate = true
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
	d, err := demo.Fill(context.Background(), x.S)
	if err != nil {
		t.Fatal(err)
	}
	h.Config.Handler = x
	h.Start()
	x.S.Start()
	t.Cleanup(func() { h.Close(); x.S.Close() })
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

// TestCrawl follows every link that the pages have, for three people who may
// see different things. Nothing may break and no link may lead nowhere.
func TestCrawl(t *testing.T) {
	_, h, _ := start(t)
	for _, who := range []string{"mira", "oyelaran", ""} {
		t.Run("as "+who, func(t *testing.T) {
			c := browser()
			if who != "" {
				signIn(t, c, h.URL, who)
			}
			seen, kinds := map[string]bool{}, map[string]int{}
			from := map[string]string{}
			todo := []string{"/", "/explore", "/harbor/tidepool", "/harbor/kelp", "/help/api", "/about", "/settings/profile", "/search?q=tide"}
			bad := map[string]string{}
			pages := 0
			for len(todo) > 0 && pages < 4000 {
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
				}
				if kinds[kind]++; kinds[kind] > 5 {
					continue
				}
				pages++
				r, err := c.Get(h.URL + u.String())
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(r.Body)
				r.Body.Close()
				if os.Getenv("CRAWL") != "" {
					fmt.Println(who, r.StatusCode, u, len(b))
				}
				switch {
				case r.StatusCode >= 500:
					bad[kind] = fmt.Sprintf("%d %s (from %s)", r.StatusCode, u, from[p])
				case r.StatusCode == 404 || r.StatusCode == 400:
					bad[kind] = fmt.Sprintf("%d %s (from %s)", r.StatusCode, u, from[p])
				case r.StatusCode >= 300 && r.StatusCode < 400:
					if l := r.Header.Get("Location"); strings.HasPrefix(l, "/") && !strings.HasPrefix(l, "/login") {
						from[l] = u.String()
						todo = append(todo, l)
					}
				}
				if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
					continue
				}
				if strings.Contains(string(b), "ZgotmplZ") {
					bad[kind+" z"] = "a value was filtered on " + u.String()
				}
				for _, m := range reLink.FindAllStringSubmatch(string(b), -1) {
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
			var ks []string
			for k := range bad {
				ks = append(ks, k)
			}
			slices.Sort(ks)
			for _, k := range ks {
				t.Error(bad[k])
			}
			t.Logf("%d pages", pages)
		})
	}
}
