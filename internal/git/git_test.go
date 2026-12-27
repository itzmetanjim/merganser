package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/oid"
)

func TestMain(m *testing.M) {
	d, _ := os.MkdirTemp("", "git")
	if err := Setup(d, ""); err != nil {
		panic(err)
	}
	code := m.Run()
	Shutdown()
	os.RemoveAll(d)
	os.Exit(code)
}

// each runs a test once per object format.
func each(t *testing.T, f func(t *testing.T, r *Repo)) {
	for _, format := range oid.Formats {
		t.Run(string(format), func(t *testing.T) {
			r, err := Init(context.Background(), t.TempDir()+"/r.git", format, "main")
			if err != nil {
				t.Fatal(err)
			}
			f(t, r)
		})
	}
}

var who = Person{"Ada Example", "ada@example.org", time.Unix(1700000000, 0).In(time.FixedZone("", 6*3600))}

func commit(t *testing.T, r *Repo, branch, parent, msg string, ch ...Change) string {
	t.Helper()
	ctx := context.Background()
	tree, err := r.WriteTree(ctx, parent, ch)
	if err != nil {
		t.Fatal(err)
	}
	var ps []string
	if parent != "" {
		ps = []string{parent}
	}
	id, err := r.CommitTree(ctx, tree, ps, who, who, msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.UpdateRef(ctx, "refs/heads/"+branch, id, "", "test"); err != nil {
		t.Fatal(err)
	}
	if !r.Format.Valid(id) {
		t.Fatalf("%s isn't a %s id", id, r.Format)
	}
	return id
}

func TestHistory(t *testing.T) {
	each(t, func(t *testing.T, r *Repo) {
		ctx := context.Background()
		if !r.IsEmpty(ctx) {
			t.Error("should be empty")
		}
		a := commit(t, r, "main", "", "First\n\nBody text\nCo-authored-by: Bo <bo@example.org>", Change{Path: "a.txt", Data: []byte("one\ntwo\nthree\n")}, Change{Path: "dir/ü \"q\".txt", Data: []byte("x\n")})
		b := commit(t, r, "main", a, "Second", Change{Path: "a.txt", Data: []byte("one\n2\nthree\nfour")}, Change{Path: "dir/run.sh", Data: []byte("#!/bin/sh\n"), Mode: "100755"})
		c, err := r.Commit("main")
		if err != nil || c.ID != b || c.Parent() != a || c.Title() != "Second" {
			t.Fatal(c, err)
		}
		c, _ = r.Commit(a[:8])
		if c == nil || c.Body() == "" || len(c.CoAuthors()) != 1 || c.Author.String() != "Ada Example <ada@example.org> 1700000000 +0600" {
			t.Fatalf("%+v", c)
		}
		for _, bad := range []string{"nope", "--all", "main..x", "", "main:a.txt", "HEAD~1", "main@{0}"} {
			if id, err := r.Resolve(bad); err == nil {
				t.Errorf("%q resolved to %s", bad, id)
			}
		}
		es, err := r.Tree(ctx, "main", "", false)
		if err != nil || len(es) != 2 || es[0].Path != "dir" {
			t.Fatal(es, err)
		}
		if e, err := r.Entry(ctx, "main", "dir/run.sh"); err != nil || e.Mode != "100755" || e.Size != 10 {
			t.Error(e, err)
		}
		if _, err := r.Entry(ctx, "main", "dir/none"); err != ErrNotFound {
			t.Error(err)
		}
		lc, err := r.LastChanges(ctx, "main", "", []string{"dir", "a.txt"})
		if err != nil || lc["dir"] == nil || lc["dir"].ID != b {
			t.Error(lc, err)
		}
		lc, _ = r.LastChanges(ctx, "main", "dir", []string{"ü \"q\".txt", "run.sh"})
		if lc["ü \"q\".txt"] == nil || lc["ü \"q\".txt"].ID != a || lc["run.sh"].ID != b {
			t.Error(lc)
		}
		d, err := r.Diff(ctx, a, b, DiffOptions{})
		if err != nil || len(d) != 2 || d[0].Additions != 2 || d[0].Deletions != 1 || len(d[0].Hunks) != 1 {
			t.Fatalf("%+v %v", d[0], err)
		}
		last := d[0].Hunks[0].Lines[len(d[0].Hunks[0].Lines)-1]
		if last.Text != "four" || !last.NoEOL || last.New != 4 {
			t.Errorf("%+v", last)
		}
		d, err = r.Diff(ctx, "", a, DiffOptions{})
		if err != nil || len(d) != 2 || d[1].Status != "added" || len(d[1].Hunks) != 1 {
			t.Fatalf("%+v %v", d, err)
		}
		bl, err := r.Blame(ctx, "main", "a.txt")
		if err != nil || len(bl) != 4 || bl[0].Commit.ID != a || bl[1].Commit.ID != b || bl[1].Previous != a {
			t.Fatal(bl, err)
		}
		if n, _ := r.Count(ctx, LogOptions{Rev: "main"}); n != 2 {
			t.Error(n)
		}
		if ms, err := r.Grep(ctx, "main", "THREE", false, 10); err != nil || len(ms) != 1 || ms[0].Line != 3 || ms[0].Path != "a.txt" {
			t.Error(ms, err)
		}
	})
}

func TestMergeAndReplay(t *testing.T) {
	each(t, func(t *testing.T, r *Repo) {
		ctx := context.Background()
		base := commit(t, r, "main", "", "Base", Change{Path: "a", Data: []byte("1\n2\n3\n4\n5\n6\n7\n8\n9\n")})
		m := commit(t, r, "main", base, "Main", Change{Path: "a", Data: []byte("one\n2\n3\n4\n5\n6\n7\n8\n9\n")})
		x := commit(t, r, "topic", base, "Topic 1", Change{Path: "a", Data: []byte("1\n2\n3\n4\n5\n6\n7\n8\nnine\n")})
		y := commit(t, r, "topic", x, "Topic 2", Change{Path: "b", Data: []byte("b")})
		bad := commit(t, r, "bad", base, "Bad", Change{Path: "a", Data: []byte("eins\n2\n3\n4\n5\n6\n7\n8\n9\n")})
		mt, err := r.MergeTree(ctx, "", m, y)
		if err != nil || len(mt.Conflicts) != 0 || !r.Format.Valid(mt.Tree) {
			t.Fatal(mt, err)
		}
		if mt, err = r.MergeTree(ctx, "", m, bad); err != nil || len(mt.Conflicts) != 1 || mt.Conflicts[0] != "a" {
			t.Fatal(mt, err)
		}
		if a, b, err := r.AheadBehind(ctx, "main", "topic"); a != 2 || b != 1 || err != nil {
			t.Error(a, b, err)
		}
		id, err := r.Replay(ctx, m, []string{x, y}, who, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := r.Count(ctx, LogOptions{Rev: id, Not: []string{m}}); n != 2 || !r.IsAncestor(ctx, m, id) {
			t.Error(n)
		}
		o, _ := r.Blob(id, "a")
		if !strings.HasPrefix(string(o.Data), "one\n") || !strings.HasSuffix(string(o.Data), "nine\n") {
			t.Error(string(o.Data))
		}
		var ce *ErrConflict
		if _, err := r.Replay(ctx, m, []string{bad}, who, nil, nil); !errors.As(err, &ce) {
			t.Error(err)
		}
	})
}

func TestCleanPath(t *testing.T) {
	for _, bad := range []string{"", "/", ".git/config", "a/.GIT/x", "a\nb", ".."} {
		if p, err := CleanPath(bad); err == nil {
			t.Errorf("%q gave %q", bad, p)
		}
	}
	if p, _ := CleanPath("../a/./b"); p != "a/b" {
		t.Error(p)
	}
}

// Commands start beside a running server, whose git reads the same files.
func TestWriteWhole(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gitconfig")
	a, b := bytes.Repeat([]byte("a"), 9000), bytes.Repeat([]byte("b"), 5000)
	if err := WriteWhole(p, a, 0o755); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		for i := range 400 {
			if err := WriteWhole(p, [][]byte{b, a}[i%2], 0o755); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, a) && !bytes.Equal(got, b) {
			t.Fatalf("read %d bytes in the middle: %v", len(got), err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if l, _ := os.ReadDir(filepath.Dir(p)); len(l) != 1 {
				t.Errorf("%d files are left", len(l))
			}
			if s, _ := os.Stat(p); s.Mode().Perm() != 0o755 {
				t.Errorf("the mode is %v", s.Mode())
			}
			return
		default:
		}
	}
}
