// Package testkit starts a service with some made-up content for tests.
package testkit

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db/dbtest"
	"github.com/itzmetanjim/merganser/internal/git"
)

// Main answers when git calls the test binary as its hook.
func Main(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "hook" {
		os.Exit(core.HookClient(os.Args[2], os.Stdin, os.Stderr))
	}
	os.Exit(m.Run())
}

type tlog struct{ t testing.TB }

func (l tlog) Write(b []byte) (int, error) { l.t.Logf("%s", bytes.TrimSpace(b)); return len(b), nil }

// Service gives a service with an empty database in a temporary directory.
func Service(t testing.TB, change ...func(*config.Config)) *core.Service {
	t.Helper()
	c := config.Default()
	c.Instance.Data = t.TempDir()
	c.Instance.URL = "http://forge.test"
	c.Database.URL = "sqlite:" + c.Instance.Data + "/forge.db"
	if u := dbtest.URL(t); u != "" {
		c.Database.URL = u
	}
	c.Limits.WebhookPrivate = true
	c.Dependencies.Database, c.Accounts.LeakedPasswords = "", ""
	for _, f := range change {
		f(c)
	}
	if err := c.Reload(); err != nil {
		t.Fatal(err)
	}
	s, err := core.New(c, slog.New(slog.NewTextHandler(tlog{t}, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// User makes an account and gives a context that acts as it.
func User(t testing.TB, s *core.Service, login string) (*core.User, context.Context) {
	t.Helper()
	u, err := s.CreateUser(context.Background(), core.NewUser{Login: login, Email: login + "@example.com", Password: "correct horse battery"})
	if err != nil {
		t.Fatal(err)
	}
	return u, core.As(context.Background(), u)
}

// Put commits files, given as pairs of path and text.
func Put(t testing.TB, s *core.Service, ctx context.Context, r *core.Repo, branch, from, msg string, files ...string) string {
	t.Helper()
	var ch []git.Change
	for i := 0; i < len(files); i += 2 {
		ch = append(ch, git.Change{Path: files[i], Data: []byte(files[i+1])})
	}
	id, err := s.CommitFiles(ctx, r, core.FileCommit{Branch: branch, From: from, Message: msg, Changes: ch})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Token issues a personal token, with every scope when none is named.
func Token(t testing.TB, s *core.Service, u *core.User, scopes ...string) string {
	t.Helper()
	if len(scopes) == 0 {
		scopes = core.AllScopes
	}
	tok, err := s.IssueToken(core.As(context.Background(), u), &core.Token{UserID: u.ID, Kind: core.TokenPersonal, Name: "test", Scopes: core.Strings{V: scopes}})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}
