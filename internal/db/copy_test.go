package db_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/db/dbtest"
)

// sqliteFile gives a test a fresh SQLite database in a temporary directory.
func sqliteFile(t *testing.T) string {
	t.Helper()
	return "sqlite:" + filepath.Join(t.TempDir(), "test.db")
}

// seed puts a few rows into tables that cover what a copy has to get right:
// an id that the database makes up, a table without one, a NULL, an empty
// string and a longer piece of text.
func seed(t *testing.T, d *db.DB) {
	t.Helper()
	ctx := context.Background()
	ins := func(q string, args ...any) {
		t.Helper()
		if _, err := d.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	ins("INSERT INTO users (id, login, lower_login, kind, bio, created_at, updated_at) VALUES (1, 'Mira', 'mira', 'user', NULL, 10, 10)")
	ins("INSERT INTO users (id, login, lower_login, kind, bio, created_at, updated_at) VALUES (2, 'Jonas', 'jonas', 'user', '', 11, 11)")
	ins("INSERT INTO collaborators VALUES (1, 2, 'write')")
	ins("INSERT INTO artifacts (id, repo_id, run_id, name, size, blob, expired, created_at, updated_at, expires_at) VALUES (7, 1, 1, 'log.txt', 5, 'hello', 0, 10, 10, 0)")
}

func checkCopied(t *testing.T, dst *db.DB) {
	t.Helper()
	ctx := context.Background()
	n := func(q string) int64 {
		t.Helper()
		x, err := dst.Int(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	if x := n("SELECT COUNT(*) FROM users"); x != 2 {
		t.Fatalf("users: got %d, want 2", x)
	}
	if x := n("SELECT COUNT(*) FROM collaborators"); x != 1 {
		t.Fatalf("collaborators: got %d, want 1", x)
	}
	if x := n("SELECT COUNT(*) FROM artifacts"); x != 1 {
		t.Fatalf("artifacts: got %d, want 1", x)
	}
	bio, err := dst.Str(ctx, "SELECT bio FROM users WHERE id=1")
	if err != nil || bio != "" {
		t.Fatalf("NULL bio: got %q, %v", bio, err)
	}
	bio, err = dst.Str(ctx, "SELECT bio FROM users WHERE id=2")
	if err != nil || bio != "" {
		t.Fatalf("empty bio: got %q, %v", bio, err)
	}
	blob, err := dst.Str(ctx, "SELECT blob FROM artifacts WHERE id=7")
	if err != nil || blob != "hello" {
		t.Fatalf("blob: got %q, %v", blob, err)
	}
}

func TestCopy(t *testing.T) {
	targets := map[string]func(t *testing.T) *db.DB{
		"sqlite": func(t *testing.T) *db.DB {
			d, err := db.Open(sqliteFile(t))
			if err != nil {
				t.Fatal(err)
			}
			return d
		},
	}
	if u := dbtest.URL(t); u != "" {
		targets["postgres"] = func(t *testing.T) *db.DB {
			d, err := db.Open(u)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
	}
	for name, open := range targets {
		t.Run("to "+name, func(t *testing.T) {
			src, err := db.Open(sqliteFile(t))
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			dst := open(t)
			defer dst.Close()
			ctx := context.Background()
			if err := core.Migrate(ctx, src); err != nil {
				t.Fatal(err)
			}
			if err := core.Migrate(ctx, dst); err != nil {
				t.Fatal(err)
			}
			seed(t, src)
			if err := db.Copy(ctx, src, dst, func(table string, n int64) {
				t.Logf("copied %s: %d", table, n)
			}); err != nil {
				t.Fatal(err)
			}
			checkCopied(t, dst)
			// A copied id column must leave the sequence behind it, so the
			// next row on the destination gets a fresh number.
			if _, err := dst.Exec(ctx, "INSERT INTO users (login, lower_login, kind, created_at, updated_at) VALUES ('Tess', 'tess', 'user', 12, 12)"); err != nil {
				t.Fatal(err)
			}
			id, err := dst.Int(ctx, "SELECT id FROM users WHERE login='Tess'")
			if err != nil {
				t.Fatal(err)
			}
			if id != 3 {
				t.Fatalf("new user id: got %d, want 3", id)
			}
			// Copying again would write over the copy, so it refuses.
			if err := db.Copy(ctx, src, dst, nil); err == nil {
				t.Fatal("second copy: got no error, want a refusal")
			}
		})
	}
}

func TestCopyMissingColumn(t *testing.T) {
	src, err := db.Open(sqliteFile(t))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := db.Open(sqliteFile(t))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	ctx := context.Background()
	if err := core.Migrate(ctx, src); err != nil {
		t.Fatal(err)
	}
	if err := core.Migrate(ctx, dst); err != nil {
		t.Fatal(err)
	}
	// A table the source knows and the destination doesn't comes from
	// running the two sides with different versions of merganser.
	if _, err := src.Exec(ctx, "ALTER TABLE users ADD COLUMN middle_name TEXT"); err != nil {
		t.Fatal(err)
	}
	seed(t, src)
	err = db.Copy(ctx, src, dst, nil)
	if err == nil || err.Error() != "users of the source has middle_name, which the destination doesn't: run both sides with the same version of merganser" {
		t.Fatalf("got %v, want the missing-column error", err)
	}
}

// The number of an account that was deleted last must not come back for
// somebody else after a copy, whichever way it goes.
func TestCopyKeepsCounting(t *testing.T) {
	open := func(u string) *db.DB {
		t.Helper()
		d, err := db.Open(u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		if err := core.Migrate(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	pairs := map[string]func() (*db.DB, *db.DB){
		"sqlite to sqlite": func() (*db.DB, *db.DB) { return open(sqliteFile(t)), open(sqliteFile(t)) },
	}
	if dbtest.URL(t) != "" {
		pairs["sqlite to postgres"] = func() (*db.DB, *db.DB) { return open(sqliteFile(t)), open(dbtest.URL(t)) }
		pairs["postgres to sqlite"] = func() (*db.DB, *db.DB) { return open(dbtest.URL(t)), open(sqliteFile(t)) }
	}
	for name, make := range pairs {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			src, dst := make()
			add := func(d *db.DB, login string) int64 {
				t.Helper()
				if _, err := d.Exec(ctx, "INSERT INTO users (login, lower_login, kind, created_at, updated_at) VALUES (?, ?, 'user', 1, 1)", login, login); err != nil {
					t.Fatal(err)
				}
				id, err := d.Int(ctx, "SELECT id FROM users WHERE login=?", login)
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			for _, l := range []string{"mira", "jonas", "tess"} {
				add(src, l)
			}
			if _, err := src.Exec(ctx, "DELETE FROM users WHERE id>1"); err != nil {
				t.Fatal(err)
			}
			if err := db.Copy(ctx, src, dst, nil); err != nil {
				t.Fatal(err)
			}
			if id := add(dst, "oyelaran"); id != 4 {
				t.Errorf("the next account is number %d, not 4", id)
			}
			// A table that never held anything starts at 1.
			if _, err := dst.Exec(ctx, "INSERT INTO replies (user_id, title, body) VALUES (1, 'a', 'b')"); err != nil {
				t.Fatal(err)
			}
			if id, _ := dst.Int(ctx, "SELECT id FROM replies"); id != 1 {
				t.Errorf("the first reply is number %d", id)
			}
		})
	}
}
