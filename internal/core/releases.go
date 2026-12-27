package core

import (
	"context"
	"fmt"
	"io"
	"mime"
	"path"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// ReleasesOn reports whether a repository has releases.
func (a *Service) ReleasesOn(r *Repo) bool {
	return a.Cfg.Components.Releases && !r.Settings.V.NoReleases
}

func (a *Service) seesDrafts(ctx context.Context, r *Repo) bool {
	return a.Can(ctx, r, Write, "contents")
}

// Releases lists releases, newest first. Drafts are for people who can write.
func (a *Service) Releases(ctx context.Context, r *Repo) ([]*Release, error) {
	q := "WHERE t.repo_id=?"
	if !a.seesDrafts(ctx, r) {
		q += " AND t.draft=0"
	}
	return db.Many[Release](ctx, a.DB, q+" ORDER BY t.draft DESC, t.published_at DESC, t.id DESC", r.ID)
}

// Release finds a release by ID.
func (a *Service) Release(ctx context.Context, r *Repo, id int64) (*Release, error) {
	x, err := db.ByID[Release](ctx, a.DB, id)
	if err != nil || x.RepoID != r.ID || x.Draft && !a.seesDrafts(ctx, r) {
		return nil, ErrNotFound
	}
	return x, nil
}

// ReleaseByTag finds a published release.
func (a *Service) ReleaseByTag(ctx context.Context, r *Repo, tag string) (*Release, error) {
	x, err := db.One[Release](ctx, a.DB, "WHERE t.repo_id=? AND t.tag=? AND t.draft=0", r.ID, tag)
	return x, notFound(err)
}

// LatestRelease is the one shown as latest: marked so by hand, or the newest
// full release.
func (a *Service) LatestRelease(ctx context.Context, repoID int64) (*Release, error) {
	x, err := db.One[Release](ctx, a.DB, "WHERE t.repo_id=? AND t.draft=0 AND t.prerelease=0 ORDER BY CASE t.latest WHEN 'true' THEN 0 WHEN 'false' THEN 2 ELSE 1 END, t.published_at DESC, t.id DESC", repoID)
	return x, notFound(err)
}

// SaveRelease makes or changes a release. Publishing makes the tag if it
// doesn't exist.
func (a *Service) SaveRelease(ctx context.Context, r *Repo, x *Release) error {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return err
	}
	if x.Tag = strings.TrimSpace(x.Tag); !git.ValidRef("refs/tags/" + x.Tag) {
		return Invalid("Release", "tag_name", "invalid", "That can't be the name of a tag.")
	}
	var was *Release
	if x.ID != 0 {
		was, _ = db.ByID[Release](ctx, a.DB, x.ID)
		if was != nil && was.Immutable && (was.Tag != x.Tag || x.Draft) {
			return Bad(422, "An immutable release can't change its tag.")
		}
	}
	if a.DB.Has(ctx, "SELECT 1 FROM releases WHERE repo_id=? AND tag=? AND draft=0 AND id<>?", r.ID, x.Tag, x.ID) && !x.Draft {
		return Invalid("Release", "tag_name", "already_exists", "A release for %s already exists.", x.Tag)
	}
	if x.Target == "" {
		x.Target = r.Branch
	}
	if x.Latest == "" {
		x.Latest = "legacy"
	}
	x.RepoID, x.UpdatedAt = r.ID, db.Now()
	who := a.actor(ctx)
	publish := !x.Draft && (was == nil || was.Draft)
	if publish {
		g := a.Git(r)
		if _, err := g.RefID("refs/tags/" + x.Tag); err != nil {
			id, err := a.Resolve(ctx, r, x.Target)
			if err != nil {
				return Invalid("Release", "target_commitish", "invalid", "There is no such branch or commit to make the tag from.")
			}
			if err := a.MoveRef(ctx, r, "refs/tags/"+x.Tag, g.Zero(), id, "push"); err != nil {
				return err
			}
		}
		x.PublishedAt = db.Now()
		x.Immutable = r.Settings.V.ImmutableTags
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if x.Latest == "true" {
			a.DB.Exec(ctx, "UPDATE releases SET latest='legacy' WHERE repo_id=? AND latest='true' AND id<>?", r.ID, x.ID)
		}
		if x.ID == 0 {
			x.CreatedAt = db.Now()
			if x.AuthorID == 0 {
				x.AuthorID = who.ID
			}
			if err := db.Insert(ctx, a.DB, x); err != nil {
				return err
			}
			a.Emit(ctx, &Event{Name: "release", Action: "created", Repo: r, Release: x, Sender: who, Quiet: true})
		} else {
			if err := db.Save(ctx, a.DB, x); err != nil {
				return err
			}
			if !publish {
				a.Emit(ctx, &Event{Name: "release", Action: "edited", Repo: r, Release: x, Sender: who})
			}
		}
		if publish {
			a.Emit(ctx, &Event{Name: "release", Action: "published", Repo: r, Release: x, Sender: who})
			a.Emit(ctx, &Event{Name: "release", Action: map[bool]string{true: "prereleased", false: "released"}[x.Prerelease], Repo: r, Release: x, Sender: who, Quiet: true})
		}
		return nil
	})
}

// DeleteRelease removes a release and its files, but not the tag.
func (a *Service) DeleteRelease(ctx context.Context, r *Repo, x *Release) error {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return err
	}
	as, err := a.Assets(ctx, x.ID)
	if err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "DELETE FROM assets WHERE release_id=?", x.ID)
		a.DB.Exec(ctx, "DELETE FROM releases WHERE id=?", x.ID)
		a.Emit(ctx, &Event{Name: "release", Action: "deleted", Repo: r, Release: x, Sender: a.actor(ctx)})
		db.After(ctx, func() {
			for _, f := range as {
				a.Blobs.Delete(context.Background(), f.Blob)
			}
		})
		return nil
	})
}

// Assets lists the files of a release.
func (a *Service) Assets(ctx context.Context, releaseID int64) ([]*Asset, error) {
	return db.Many[Asset](ctx, a.DB, "WHERE t.release_id=? ORDER BY t.id", releaseID)
}

// AssetByID finds a file of a release that the viewer may see.
func (a *Service) AssetByID(ctx context.Context, r *Repo, id int64) (*Asset, error) {
	f, err := db.ByID[Asset](ctx, a.DB, id)
	if err != nil || f.RepoID != r.ID {
		return nil, ErrNotFound
	}
	if _, err := a.Release(ctx, r, f.ReleaseID); err != nil {
		return nil, err
	}
	return f, nil
}

// CleanFileName makes a name safe to use in an address.
func CleanFileName(n string) string {
	n = path.Base(strings.ReplaceAll(n, "\\", "/"))
	var b strings.Builder
	dot := true // nothing starts with one
	for _, c := range norm.NFC.String(n) {
		switch {
		case unicode.In(c, unicode.L, unicode.N, unicode.M) || strings.ContainsRune("_-+@", c):
			b.WriteRune(c)
			dot = false
		case !dot:
			b.WriteByte('.')
			dot = c != '.' // "app (1).zip" is app.1.zip, but a..b keeps both
		}
	}
	return strings.TrimRight(b.String(), ".")
}

// AddAsset stores a file of a release.
func (a *Service) AddAsset(ctx context.Context, r *Repo, x *Release, name, label, ctype string, body io.Reader) (*Asset, error) {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return nil, err
	}
	if x.Immutable && !x.Draft {
		return nil, Bad(422, "Cannot upload assets to an immutable release.")
	}
	if name = CleanFileName(name); name == "" {
		return nil, Invalid("ReleaseAsset", "name", "missing_field", "The file needs a name.")
	}
	if a.DB.Has(ctx, "SELECT 1 FROM assets WHERE release_id=? AND name=?", x.ID, name) {
		return nil, Invalid("ReleaseAsset", "name", "already_exists", "This release already has a file called %s.", name)
	}
	if ctype == "" {
		if ctype = mime.TypeByExtension(path.Ext(name)); ctype == "" {
			ctype = "application/octet-stream"
		}
	}
	key, size, sum, err := a.PutBlob(ctx, "release", body, int64(a.Cfg.Limits.UploadMB)<<20)
	if err != nil {
		return nil, err
	}
	f := &Asset{RepoID: r.ID, ReleaseID: x.ID, Name: name, Label: label, ContentType: ctype, Size: size, Digest: "sha256:" + sum, Blob: key, UploaderID: a.actor(ctx).ID, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	return f, db.Insert(ctx, a.DB, f)
}

// DeleteAsset removes a file of a release.
func (a *Service) DeleteAsset(ctx context.Context, r *Repo, f *Asset) error {
	x, err := a.Release(ctx, r, f.ReleaseID)
	if err != nil {
		return err
	}
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return err
	}
	if x.Immutable && !x.Draft {
		return Bad(422, "Cannot delete assets of an immutable release.")
	}
	if _, err := a.DB.Exec(ctx, "DELETE FROM assets WHERE id=?", f.ID); err != nil {
		return err
	}
	return a.Blobs.Delete(ctx, f.Blob)
}

// Notes writes release notes from the pull requests merged since the last
// release.
func (a *Service) Notes(ctx context.Context, r *Repo, tag, target, prev string) (string, string, error) {
	g := a.Git(r)
	if target == "" {
		target = r.Branch
	}
	head, err := g.RefID("refs/tags/" + tag)
	if err != nil {
		if head, err = a.Resolve(ctx, r, target); err != nil {
			return "", "", ErrNotFound
		}
	}
	if prev == "" {
		// Another tag of the same commit says nothing about what is new.
		before := head
		if x, err := g.Line(ctx, "rev-parse", "--verify", "--quiet", head+"^"); err == nil {
			before = x
		}
		if s, err := g.Line(ctx, "describe", "--tags", "--abbrev=0", "--exclude="+tag, before); err == nil {
			prev = s
		}
	}
	o := git.LogOptions{Rev: head, Limit: 5000}
	if prev != "" {
		id, err := g.RefID("refs/tags/" + prev)
		if err != nil {
			return "", "", Invalid("Release", "previous_tag_name", "invalid", "There is no tag %s.", prev)
		}
		o.Not = []string{id}
	}
	ids, err := g.LogIDs(ctx, o)
	if err != nil {
		return "", "", err
	}
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	all, err := db.Many[Pull](ctx, a.DB, "WHERE t.repo_id=? AND t.merged_at>0 ORDER BY t.merged_at", r.ID)
	if err != nil {
		return "", "", err
	}
	type cat struct {
		title    string
		labels   []string
		exLabels []string
		exWho    []string
		lines    []string
	}
	cats := []*cat{{title: "Other changes", labels: []string{"*"}}}
	var exLabels, exWho []string
	if _, b := a.Config(r, "", "release.yml"); b != nil {
		var c struct {
			Changelog struct {
				Exclude struct {
					Labels  []string
					Authors []string
				}
				Categories []struct {
					Title   string
					Labels  []string
					Exclude struct {
						Labels  []string
						Authors []string
					}
				}
			}
		}
		if yamlTo(b, &c) == nil {
			exLabels, exWho = c.Changelog.Exclude.Labels, c.Changelog.Exclude.Authors
			if len(c.Changelog.Categories) > 0 {
				cats = nil
				for _, k := range c.Changelog.Categories {
					cats = append(cats, &cat{title: k.Title, labels: k.Labels, exLabels: k.Exclude.Labels, exWho: k.Exclude.Authors})
				}
			}
		}
	}
	has := func(l []string, s string) bool {
		return slices.ContainsFunc(l, func(x string) bool { return x == "*" || strings.EqualFold(x, s) })
	}
	var fresh []string
	seen := map[int64]bool{}
	for _, p := range all {
		i, err := db.ByID[Issue](ctx, a.DB, p.IssueID)
		if err != nil {
			continue
		}
		first := !seen[i.AuthorID]
		seen[i.AuthorID] = true
		if !set[p.MergeID] && !set[p.HeadID] {
			continue
		}
		who := a.UserByID(ctx, i.AuthorID).Login
		lm, _ := a.IssueLabels(ctx, i.ID)
		var names []string
		for _, l := range lm[i.ID] {
			names = append(names, l.Name)
		}
		if has(exWho, who) || slices.ContainsFunc(names, func(n string) bool { return has(exLabels, n) }) {
			continue
		}
		url := a.Cfg.Instance.URL + "/" + r.Full() + fmt.Sprintf("/pull/%d", i.Number)
		for _, c := range cats {
			if has(c.exWho, who) || slices.ContainsFunc(names, func(n string) bool { return has(c.exLabels, n) }) {
				continue
			}
			if slices.Contains(c.labels, "*") || slices.ContainsFunc(names, func(n string) bool { return has(c.labels, n) }) {
				c.lines = append(c.lines, fmt.Sprintf("* %s by @%s in %s", i.Title, who, url))
				break
			}
		}
		if first {
			fresh = append(fresh, fmt.Sprintf("* @%s made their first contribution in %s", who, url))
		}
	}
	var b strings.Builder
	n := 0
	for _, c := range cats {
		if len(c.lines) > 0 {
			n++
		}
	}
	if n > 0 {
		b.WriteString("## What's changed\n")
		for _, c := range cats {
			if len(c.lines) == 0 {
				continue
			}
			if len(cats) > 1 {
				b.WriteString("### " + c.title + "\n")
			}
			b.WriteString(strings.Join(c.lines, "\n") + "\n")
		}
		b.WriteString("\n")
	}
	if len(fresh) > 0 {
		b.WriteString("## New contributors\n" + strings.Join(fresh, "\n") + "\n\n")
	}
	base := a.Cfg.Instance.URL + "/" + r.Full()
	if prev != "" {
		fmt.Fprintf(&b, "**Full changelog**: %s/compare/%s...%s", base, prev, tag)
	} else {
		fmt.Fprintf(&b, "**Full changelog**: %s/commits/%s", base, tag)
	}
	return tag, b.String(), nil
}
