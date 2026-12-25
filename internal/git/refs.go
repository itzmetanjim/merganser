package git

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/oid"
)

// Ref is a branch, tag or other name.
type Ref struct {
	Name   string // full name, such as refs/heads/main
	ID     string // object it points at
	Type   string // commit or tag
	Commit string // commit after following tags
	When   time.Time
	Who    string // author or tagger name
	Email  string
	Title  string
}

// Short is the name without refs/heads/ or refs/tags/.
func (r *Ref) Short() string { return ShortRef(r.Name) }

// ShortRef strips the usual prefixes.
func ShortRef(s string) string {
	for _, p := range []string{"refs/heads/", "refs/tags/", "refs/"} {
		if x, ok := strings.CutPrefix(s, p); ok {
			return x
		}
	}
	return s
}

const refFormat = "%(refname)%00%(objectname)%00%(objecttype)%00%(*objectname)%00%(creatordate:unix)%00%(authorname)%(taggername)%00%(authoremail)%(taggeremail)%00%(contents:subject)"

// Refs lists refs under the prefixes, sorted by a git sort key.
func (r *Repo) Refs(ctx context.Context, sort string, limit int, prefixes ...string) ([]*Ref, error) {
	args := []string{"for-each-ref", "--format=" + refFormat}
	if sort != "" {
		args = append(args, "--sort="+sort)
	}
	if limit > 0 {
		args = append(args, fmt.Sprintf("--count=%d", limit))
	}
	out, err := r.Run(ctx, append(args, prefixes...)...)
	if err != nil {
		return nil, err
	}
	var refs []*Ref
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		f := strings.Split(l, "\x00")
		if len(f) != 8 {
			continue
		}
		x := &Ref{Name: f[0], ID: f[1], Type: f[2], Commit: f[3], Who: f[5], Email: strings.Trim(f[6], "<>"), Title: f[7]}
		if x.Commit == "" {
			x.Commit = x.ID
		}
		x.When = unix(f[4])
		refs = append(refs, x)
	}
	return refs, nil
}

// Branches lists branches, newest first.
func (r *Repo) Branches(ctx context.Context) ([]*Ref, error) {
	return r.Refs(ctx, "-committerdate", 0, "refs/heads/")
}

// Tags lists tags, newest first.
func (r *Repo) Tags(ctx context.Context) ([]*Ref, error) {
	return r.Refs(ctx, "-creatordate", 0, "refs/tags/")
}

// RefMap gives every ref name with its object, cheaply.
func (r *Repo) RefMap(ctx context.Context, prefixes ...string) (map[string]string, error) {
	out, err := r.Run(ctx, append([]string{"for-each-ref", "--format=%(objectname) %(refname)"}, prefixes...)...)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if id, name, ok := strings.Cut(l, " "); ok {
			m[name] = id
		}
	}
	return m, nil
}

// RefID gives the object a full ref name points at.
func (r *Repo) RefID(name string) (string, error) {
	o, err := r.Stat(name)
	if err != nil {
		return "", err
	}
	return o.ID, nil
}

// Branch gives the head commit of a branch.
func (r *Repo) Branch(name string) (string, error) {
	if name == "" {
		return "", ErrNotFound
	}
	return r.RefID("refs/heads/" + name)
}

// IsEmpty reports whether there are no branches.
func (r *Repo) IsEmpty(ctx context.Context) bool {
	out, err := r.Run(ctx, "for-each-ref", "--count=1", "--format=x", "refs/heads/")
	return err != nil || len(out) == 0
}

// ValidRef reports whether git accepts a full ref name.
func ValidRef(name string) bool {
	if strings.HasPrefix(name, "-") || strings.Contains(name, "\n") {
		return false
	}
	return exec.Command("git", "check-ref-format", name).Run() == nil
}

// ValidBranch reports whether name can be a branch.
func ValidBranch(name string) bool {
	return name != "" && name != "HEAD" && !strings.HasPrefix(name, "refs/") && !strings.HasPrefix(name, "-") && ValidRef("refs/heads/"+name)
}

// UpdateRef moves a ref. old guards against races: the all-zero ID means the
// ref must not exist, and the empty string means any value will do.
func (r *Repo) UpdateRef(ctx context.Context, name, id, old, why string) error {
	args := []string{"update-ref", "--create-reflog", "-m", why, name, id}
	if old != "" {
		args = append(args, old)
	}
	_, err := r.Run(ctx, args...)
	return err
}

// DeleteRef removes a ref.
func (r *Repo) DeleteRef(ctx context.Context, name, old string) error {
	args := []string{"update-ref", "-d", name}
	if old != "" {
		args = append(args, old)
	}
	_, err := r.Run(ctx, args...)
	return err
}

// Head is the branch that HEAD points at.
func (r *Repo) Head(ctx context.Context) string {
	s, _ := r.Line(ctx, "symbolic-ref", "--short", "HEAD")
	return s
}

// SetHead points HEAD at a branch.
func (r *Repo) SetHead(ctx context.Context, branch string) error {
	_, err := r.Run(ctx, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	return err
}

// Fetch copies refs from another repository, by path or address.
func (r *Repo) Fetch(ctx context.Context, src string, env []string, specs ...string) error {
	args := append([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-gc", "--", src}, specs...)
	_, err := r.RunIn(ctx, nil, env, args...)
	return err
}

// IsAncestor reports whether a is reachable from b.
func (r *Repo) IsAncestor(ctx context.Context, a, b string) bool {
	if a == b {
		return true
	}
	_, err := r.Run(ctx, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// MergeBase finds the best common ancestor. It is empty when there is none.
func (r *Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	s, err := r.Line(ctx, "merge-base", a, b)
	if exitCode(err) == 1 {
		return "", nil
	}
	return s, err
}

// AheadBehind counts the commits only in head and only in base.
func (r *Repo) AheadBehind(ctx context.Context, base, head string) (ahead, behind int, err error) {
	s, err := r.Line(ctx, "rev-list", "--left-right", "--count", base+"..."+head, "--")
	if err != nil {
		return 0, 0, err
	}
	_, err = fmt.Sscan(s, &behind, &ahead)
	return ahead, behind, err
}

// Contains lists the branches and tags that contain a commit.
func (r *Repo) Contains(ctx context.Context, id string, limit int) (branches, tags []string) {
	out, _ := r.Run(ctx, "for-each-ref", "--contains="+id, fmt.Sprintf("--count=%d", limit), "--format=%(refname)", "refs/heads/", "refs/tags/")
	for _, l := range strings.Fields(string(out)) {
		if b, ok := strings.CutPrefix(l, "refs/heads/"); ok {
			branches = append(branches, b)
		} else if t, ok := strings.CutPrefix(l, "refs/tags/"); ok {
			tags = append(tags, t)
		}
	}
	return
}

// Zero is the all-zero ID of the repository's format.
func (r *Repo) Zero() string { return r.Format.Zero() }

// DetectFormat asks a remote which object format it uses.
func DetectFormat(ctx context.Context, src string, env ...string) (oid.Format, error) {
	c := exec.CommandContext(ctx, "git", "ls-remote", "--", src)
	c.Env = Env(env...)
	out, err := c.Output()
	if err != nil {
		return "", wrap(err, []string{"ls-remote"}, "can't read "+src)
	}
	id, _, _ := strings.Cut(string(out), "\t")
	if oid.SHA256.Valid(id) {
		return oid.SHA256, nil
	}
	return oid.SHA1, nil
}
