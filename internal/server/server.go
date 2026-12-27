// Package server puts the parts of an instance together.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/ai"
	"github.com/itzmetanjim/merganser/internal/api"
	"github.com/itzmetanjim/merganser/internal/ci"
	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/fed"
	"github.com/itzmetanjim/merganser/internal/graphql"
	"github.com/itzmetanjim/merganser/internal/importer"
	"github.com/itzmetanjim/merganser/internal/letter"
	"github.com/itzmetanjim/merganser/internal/registry"
	"github.com/itzmetanjim/merganser/internal/sites"
	"github.com/itzmetanjim/merganser/internal/supply"
	"github.com/itzmetanjim/merganser/internal/transport"
	"github.com/itzmetanjim/merganser/internal/web"
	"github.com/itzmetanjim/merganser/internal/webhook"
)

// Server is a running instance.
type Server struct {
	S        *core.Service
	API      *api.API
	Web      *web.Web
	SSH      *transport.SSH
	Git      http.Handler
	CI       *ci.CI
	Sites    *sites.Sites
	Packages *registry.Registry
	Supply   *supply.Supply
	AI       *ai.AI
	Fed      *fed.Fed
	Import   *importer.Importer

	gql   http.Handler
	paths []mount
	hosts []func(host string) http.Handler
	stops []func()
}

type mount struct {
	prefix string
	h      http.Handler
}

// New opens the data of an instance and prepares every component that is on.
func New(c *config.Config, log *slog.Logger) (*Server, error) {
	s, err := core.New(c, log)
	if err != nil {
		return nil, err
	}
	x := &Server{S: s, API: api.New(s), Git: &transport.HTTP{S: s}}
	letter.New(s)
	if c.Components.SSH {
		if x.SSH, err = transport.NewSSH(s); err != nil {
			s.Close()
			return nil, err
		}
		x.API.SSH = x.SSH
	}
	x.Web = web.New(s, x.API)
	if x.SSH != nil {
		x.Web.SSHKeys = x.SSH.Fingerprints
	}
	if c.Components.Webhooks {
		h := webhook.New(s, x.API)
		x.API.Ping, x.API.Redeliver = h.Ping, h.Redeliver
	}
	if c.Components.GraphQL {
		x.gql = graphql.Handler(x.API)
	}
	if c.Components.CI {
		if x.CI, err = ci.New(s, x.API, x.Web); err != nil {
			s.Close()
			return nil, err
		}
		x.Mount("/_ci", x.CI)
		x.OnStop(x.CI.Close)
	}
	if c.Components.Packages {
		x.Packages = registry.New(s, x.API, x.Web)
		x.Mount("/v2", x.Packages)
		x.Mount("/_registry", x.Packages)
		x.Host(x.Packages.Host)
	}
	if c.Components.Dependencies || c.Components.CodeScanning {
		x.Supply = supply.New(s, x.API, x.Web)
	}
	if c.AI.Enabled {
		if x.AI, err = ai.New(s, x.API, x.Web, x.CI); err != nil {
			s.Close()
			return nil, err
		}
		x.OnStop(x.AI.Close)
	}
	if c.Components.Import {
		x.Import = importer.New(s, x.API, x.Web)
		if x.CI != nil {
			x.Import.Vars = func(ctx context.Context, r *core.Repo, name, value string) error {
				_, err := x.CI.Put(ctx, "variable", ci.Place{Repo: r.ID}, name, value, "", nil)
				return err
			}
		}
	}
	if c.Components.Federation {
		if x.Fed, err = fed.New(s, x.Web); err != nil {
			s.Close()
			return nil, err
		}
		for _, p := range []string{"/_fed", "/.well-known/webfinger", "/.well-known/nodeinfo", "/nodeinfo"} {
			x.Mount(p, x.Fed)
		}
	}
	if c.Components.Pages {
		x.Sites = sites.New(s, x.API, x.Web)
		if c.Pages.Domain != "" || c.Pages.Listen != "" {
			x.Host(x.Sites.Host)
		}
		if x.CI != nil {
			x.CI.Publish, x.CI.SiteURL = x.Sites.Publish, x.Sites.SiteURL
		}
	}
	return x, nil
}

// Fakes gives the components that the sample content uses.
func (x *Server) Fakes() []any {
	var l []any
	if x.CI != nil {
		l = append(l, x.CI)
	}
	if x.Sites != nil {
		l = append(l, x.Sites)
	}
	return l
}

// Mount serves everything below a path with another handler.
func (x *Server) Mount(prefix string, h http.Handler) {
	x.paths = append(x.paths, mount{prefix, h})
}

// Host lets a component answer for other host names. It gives nil for names
// that it doesn't know.
func (x *Server) Host(f func(host string) http.Handler) { x.hosts = append(x.hosts, f) }

// OnStop adds something to do when the instance stops.
func (x *Server) OnStop(f func()) { x.stops = append(x.stops, f) }

func below(p, prefix string) (string, bool) {
	r, ok := strings.CutPrefix(p, prefix)
	if !ok || (r != "" && r[0] != '/') {
		return "", false
	}
	if r == "" {
		r = "/"
	}
	return r, true
}

// strip hands a request on with a shorter path.
func strip(h http.Handler, w http.ResponseWriter, r *http.Request, prefix string) {
	r2 := *r
	u := *r.URL
	r2.URL = &u
	u.Path = strings.TrimPrefix(u.Path, prefix)
	if u.Path == "" {
		u.Path = "/"
	}
	if u.RawPath != "" {
		if u.RawPath = strings.TrimPrefix(u.RawPath, prefix); u.RawPath == "" {
			u.RawPath = "/"
		}
	}
	h.ServeHTTP(w, &r2)
}

func (x *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.RemoteAddr = net.JoinHostPort(x.client(r), "0")
	w.Header().Set("Server", "Merganser")
	if x.S.Cfg.Secure() {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	host := strings.ToLower(r.Host)
	if host != x.S.Cfg.Host() {
		if sub, ok := strings.CutSuffix(host, "."+x.S.Cfg.Host()); ok && (sub == "api" || sub == "uploads") {
			if p := r.URL.Path; p == "/graphql" || p == "/api/graphql" {
				x.graph(w, r)
				return
			}
			x.API.ServeHTTP(w, r)
			return
		}
		for _, f := range x.hosts {
			if h := f(host); h != nil {
				h.ServeHTTP(w, r)
				return
			}
		}
	}
	p := r.URL.Path
	if p == "/healthz" {
		x.health(w, r)
		return
	}
	if strings.HasPrefix(p, "/api/") {
		switch _, ok := below(p, "/api/v3"); {
		case p == "/api/graphql" || p == "/api/v3/graphql":
			x.graph(w, r)
			return
		case ok:
			strip(x.API, w, r, "/api/v3")
			return
		case strings.HasPrefix(p, "/api/uploads/"):
			strip(x.API, w, r, "/api/uploads")
			return
		}
	}
	for _, m := range x.paths {
		if _, ok := below(p, m.prefix); ok {
			m.h.ServeHTTP(w, r)
			return
		}
	}
	if x.Fed != nil {
		if h := x.Fed.Page(r); h != nil {
			h.ServeHTTP(w, r)
			return
		}
	}
	if _, _, ok := transport.Match(p); ok && !strings.Contains(p, "/tree/") && !strings.Contains(p, "/blob/") {
		x.Git.ServeHTTP(w, r)
		return
	}
	x.Web.ServeHTTP(w, r)
}

func (x *Server) graph(w http.ResponseWriter, r *http.Request) {
	if x.gql == nil {
		http.NotFound(w, r)
		return
	}
	x.gql.ServeHTTP(w, r)
}

func (x *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, stop := context.WithTimeout(r.Context(), 3*time.Second)
	defer stop()
	if err := x.S.DB.Ping(ctx); err != nil {
		http.Error(w, "database", 503)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Write([]byte("ok\n"))
}

// client is the address of whoever asks, seen through trusted proxies.
func (x *Server) client(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	trusted := x.S.Cfg.HTTP.TrustedProxy
	if slices.Contains(trusted, host) {
		l := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		for i := len(l) - 1; i >= 0; i-- {
			if s := strings.TrimSpace(l[i]); s != "" && !slices.Contains(trusted, s) && net.ParseIP(s) != nil {
				return s
			}
		}
	}
	return host
}

// Run serves until the context ends.
func (x *Server) Run(ctx context.Context) error {
	c := x.S.Cfg
	l, err := net.Listen("tcp", c.HTTP.Listen)
	if err != nil {
		return err
	}
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	p.SetUnencryptedHTTP2(true)
	h := &http.Server{Handler: x, ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute, Protocols: p, ErrorLog: slog.NewLogLogger(x.S.Log.Handler(), slog.LevelDebug)}
	bad := make(chan error, 2)
	go func() {
		if c.HTTP.TLSCert != "" {
			bad <- h.ServeTLS(l, c.HTTP.TLSCert, c.HTTP.TLSKey)
		} else {
			bad <- h.Serve(l)
		}
	}()
	if x.SSH != nil {
		sl, err := net.Listen("tcp", c.SSH.Listen)
		if err != nil {
			h.Close()
			return err
		}
		go func() {
			if err := x.SSH.Serve(sl); err != nil {
				bad <- err
			}
		}()
	}
	if c.Pages.Listen != "" && x.Sites != nil {
		l2, err := net.Listen("tcp", c.Pages.Listen)
		if err != nil {
			l.Close()
			return err
		}
		h2 := &http.Server{Handler: x.Sites, ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: h.ErrorLog}
		go h2.Serve(l2)
		defer h2.Close()
	}
	x.S.Start()
	x.S.Log.Info("ready", "url", c.Instance.URL, "http", l.Addr().String(), "ssh", c.SSH.Listen, "data", c.Instance.Data)
	select {
	case err = <-bad:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	case <-ctx.Done():
		x.S.Log.Info("stopping")
	}
	end, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	for _, f := range x.stops {
		f()
	}
	h.Shutdown(end)
	if x.SSH != nil {
		x.SSH.Close()
	}
	x.S.Close()
	return err
}
