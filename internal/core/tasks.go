package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/itzmetanjim/merganser/internal/db"
)

func yamlTo(b []byte, v any) error { return yaml.Unmarshal(b, v) }

// The client ID and secret that the gh command line program is built with.
// It sends them when somebody signs in to any host, so the device sign-in
// only works if the server knows them. They are public, and give no access.
const (
	ghClientID     = "178c6fc778ccc68e1d6a"
	ghClientSecret = "34ddeff2b558a23d38fba8a6de74f086ede1cc0b"
)

// MergClientID is the client ID of this project's own command line program.
const MergClientID = "merg-command-line"

// registerTasks connects the kinds of background work to their code.
func (a *Service) registerTasks() {
	a.Handle("mail", a.mailTask)
	a.Handle("repo-info", a.updateInfo)
	a.Handle("mirror", a.mirrorTask)
	a.Handle("package-purge", a.purgeTask)
	a.Handle("merge-queue", a.runQueueFor)
	a.Handle("secret-alerts", a.secretAlerts)
	a.Handle("tidy", a.tidy)
	a.Handle("strays", a.strays)
}

// seed makes the records that every instance needs.
func (a *Service) seed(ctx context.Context) error {
	if !a.DB.Has(ctx, "SELECT 1 FROM users WHERE lower_login='ci[bot]'") {
		if err := db.Insert(ctx, a.DB, &User{Login: "ci[bot]", Lower: "ci[bot]", Kind: KindBot, Name: "CI", Status: "active", CreatedAt: db.Now(), UpdatedAt: db.Now()}); err != nil {
			return err
		}
	}
	if err := a.hideCodes(ctx); err != nil {
		return err
	}
	bot := a.CIBot(ctx)
	for _, x := range []*App{
		{Name: "GitHub CLI", Slug: "gh", Desc: "The gh command line program, set up for this server.", ClientID: ghClientID, SecretHash: HashToken(ghClientSecret), Website: "https://cli.github.com"},
		{Name: "merg", Slug: "merg", Desc: "The command line program of this server.", ClientID: MergClientID, PublicOnly: true, Website: a.Cfg.Instance.URL},
	} {
		if a.DB.Has(ctx, "SELECT 1 FROM apps WHERE client_id=?", x.ClientID) {
			continue
		}
		x.Kind, x.OwnerID, x.DeviceFlow, x.Public, x.Builtin, x.CreatedAt, x.UpdatedAt = AppOAuth, bot.ID, true, true, true, db.Now(), db.Now()
		x.Callbacks.V = []string{"http://127.0.0.1/callback", "http://127.0.0.1/"}
		if err := db.Insert(ctx, a.DB, x); err != nil {
			return err
		}
	}
	a.Later(ctx, "tidy", "tidy", nil, time.Minute)
	if a.Get(ctx, "strays") == "" {
		a.Later(ctx, "strays", "strays", nil, 0)
	}
	rows, _ := db.Many[Repo](ctx, a.DB, "WHERE t.mirror LIKE '{%'")
	for _, r := range rows {
		a.Later(ctx, "mirror", fmt.Sprint(r.ID), r.ID, time.Minute)
	}
	return nil
}

// tidy removes what has run out. It puts itself back in the queue.
func (a *Service) tidy(ctx context.Context, _ *Task) error {
	now := db.Now()
	for _, q := range []string{
		"DELETE FROM kv WHERE expires_at>0 AND expires_at<?",
		"DELETE FROM sessions WHERE expires_at<?",
		"DELETE FROM tokens WHERE kind IN ('installation','job','app_user','refresh') AND expires_at>0 AND expires_at<?",
	} {
		a.DB.Exec(ctx, q, now)
	}
	a.DB.Exec(ctx, "DELETE FROM deliveries WHERE created_at<?", now-30*86400)
	a.DB.Exec(ctx, "DELETE FROM events WHERE created_at<?", now-90*86400)
	a.DB.Exec(ctx, "DELETE FROM notifications WHERE done=1 AND saved=0 AND updated_at<?", now-90*86400)
	return a.Later(ctx, "tidy", "tidy", nil, time.Hour)
}

// SetMirror makes a repository follow another one, or push to it.
func (a *Service) SetMirror(ctx context.Context, r *Repo, m *Mirror, user, password string) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	if m == nil {
		r.Mirror.V = nil
		return a.SaveRepo(ctx, r, "mirror")
	}
	if !a.Cfg.Components.Mirrors {
		return Bad(404, "Mirrors are turned off on this server.")
	}
	u, err := url.Parse(m.URL)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return Bad(422, "The address of a mirror has to start with https:// or http://.")
	}
	if err := a.CheckAddress(ctx, u); err != nil {
		return err
	}
	if u.User != nil {
		if user == "" {
			user = u.User.Username()
		}
		if p, ok := u.User.Password(); ok && password == "" {
			password = p
		}
		u.User = nil
		m.URL = u.String()
	}
	if password != "" {
		m.Secret = a.Seal(user + ":" + password)
	}
	if m.Minutes < 10 {
		m.Minutes = 480
	}
	r.Mirror.V = m
	if err := a.SaveRepo(ctx, r, "mirror"); err != nil {
		return err
	}
	return a.Later(ctx, "mirror", fmt.Sprint(r.ID), r.ID, 0)
}

func (a *Service) mirrorTask(ctx context.Context, t *Task) error {
	var id int64
	json.Unmarshal([]byte(t.Payload), &id)
	r, err := a.RepoByID(ctx, id)
	if err != nil || r.Mirror.V == nil || !a.Cfg.Components.Mirrors {
		return nil
	}
	m := r.Mirror.V
	err = a.runMirror(ctx, r, m)
	m.LastAt, m.LastError = db.Now(), ""
	if err != nil {
		m.LastError = err.Error()
		a.Log.Warn("mirror", "repo", r.Full(), "error", err)
	}
	m.NextAt = db.Now() + int64(m.Minutes)*60
	a.SaveRepo(ctx, r, "mirror")
	return a.Later(ctx, "mirror", fmt.Sprint(r.ID), r.ID, time.Duration(m.Minutes)*time.Minute)
}

func (a *Service) runMirror(ctx context.Context, r *Repo, m *Mirror) error {
	user, pass := "", ""
	if m.Secret != "" {
		s, err := a.Unseal(m.Secret)
		if err != nil {
			return err
		}
		user, pass = cut(s, ":")
	}
	if m.Push {
		to, err := a.Reach(ctx, m.URL, user, pass, false)
		if err != nil {
			return err
		}
		_, err = a.Git(r).RunIn(ctx, nil, to.Env, "push", "--prune", "--", to.URL, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
		return err
	}
	return a.CopyFrom(ctx, r, m.URL, user, pass)
}

// CopyFrom makes the branches and tags of a repository the same as those of
// one on another server.
func (a *Service) CopyFrom(ctx context.Context, r *Repo, address, user, pass string) error {
	from, err := a.Reach(ctx, address, user, pass, false)
	if err != nil {
		return err
	}
	return a.CopyRemote(ctx, r, from)
}

// CopyRemote is CopyFrom for an address that was checked already.
func (a *Service) CopyRemote(ctx context.Context, r *Repo, from *Remote) error {
	g := a.Git(r)
	before, err := g.RefMap(ctx, "refs/heads/", "refs/tags/")
	if err != nil {
		return err
	}
	if _, err := g.RunIn(ctx, nil, from.Env, "fetch", "--quiet", "--prune", "--no-tags", "--no-write-fetch-head", "--update-head-ok", "--", from.URL, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"); err != nil {
		return err
	}
	after, err := g.RefMap(ctx, "refs/heads/", "refs/tags/")
	if err != nil {
		return err
	}
	var us []RefUpdate
	for n, id := range after {
		if before[n] != id {
			old := before[n]
			if old == "" {
				old = g.Zero()
			}
			us = append(us, RefUpdate{n, old, id})
		}
	}
	for n, id := range before {
		if after[n] == "" {
			us = append(us, RefUpdate{n, id, g.Zero()})
		}
	}
	if len(us) > 0 {
		a.afterPush(As(ctx, a.Owner(ctx, r)), r, us, "push")
	}
	return nil
}
