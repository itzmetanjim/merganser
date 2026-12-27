package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// releaseView is a release as it is drawn.
type releaseView struct {
	*core.Release
	S      *Said
	Assets []*core.Asset
	Latest bool
	Commit *CommitView
	Behind int
	Talk   *core.Discussion
}

func (w *Web) releaseViews(p *Page, l []*core.Release) ([]*releaseView, error) {
	latest, _ := w.S.LatestRelease(p.Ctx, p.Repo.ID)
	ids := make([]int64, len(l))
	for i, x := range l {
		ids[i] = x.ID
	}
	re, err := w.S.ReactionCounts(p.Ctx, "release", ids...)
	if err != nil {
		return nil, err
	}
	g := w.S.Git(p.Repo)
	var out []*releaseView
	for _, x := range l {
		v := &releaseView{Release: x, Latest: latest != nil && latest.ID == x.ID}
		v.S = p.say(&Said{Kind: "release", ID: x.ID, Anchor: "release-" + itoa(x.ID), By: p.U(x.AuthorID), Body: x.Body, At: x.PublishedAt, Reacts: re[x.ID]})
		if v.Assets, err = w.S.Assets(p.Ctx, x.ID); err != nil {
			return nil, err
		}
		if id, err := g.RefID("refs/tags/" + x.Tag); err == nil {
			if c, err := g.Commit(id); err == nil {
				v.Commit = p.commitView(c)
				if !x.Draft {
					if _, b, err := g.AheadBehind(p.Ctx, c.ID, "refs/heads/"+p.Repo.Branch); err == nil {
						v.Behind = b
					}
				}
			}
		}
		if x.DiscussionID != 0 {
			v.Talk, _ = db.ByID[core.Discussion](p.Ctx, w.S.DB, x.DiscussionID)
		}
		out = append(out, v)
	}
	return out, nil
}

func (w *Web) releasesOn(p *Page) error {
	if !w.S.ReleasesOn(p.Repo) {
		return core.ErrNotFound
	}
	return nil
}

func (w *Web) releases(p *Page) error {
	if err := w.releasesOn(p); err != nil {
		return err
	}
	all, err := w.S.Releases(p.Ctx, p.Repo)
	if err != nil {
		return err
	}
	if q := strings.ToLower(p.Q("q")); q != "" {
		var l []*core.Release
		for _, x := range all {
			if strings.Contains(strings.ToLower(x.Name+" "+x.Tag+" "+x.Body), q) {
				l = append(l, x)
			}
		}
		all = l
	}
	pg := p.pager(10, len(all))
	from := min((p.Num()-1)*10, len(all))
	l, err := w.releaseViews(p, all[from:min(from+10, len(all))])
	if err != nil {
		return err
	}
	return p.Render("repo/releases", M{"Tab": "code", "Title": "Releases", "L": l, "Pager": pg})
}

func (w *Web) releasesAtom(p *Page) error {
	l, err := w.S.Releases(p.Ctx, p.Repo)
	if err != nil {
		return err
	}
	var out []atomEntry
	for _, x := range l {
		if !x.Draft && len(out) < 20 {
			who := ""
			if u := p.U(x.AuthorID); u != nil {
				who = u.Login
			}
			u := w.S.Cfg.Instance.URL + p.Path("/releases/tag/%s", escPath(x.Tag))
			e := atomEntry{ID: u, Title: orTag(x), Updated: time.Unix(x.PublishedAt, 0).UTC().Format(time.RFC3339), Link: atomLink{Href: u}}
			e.Author.Name, e.Content.Type, e.Content.Body = who, "html", string(p.MD(x.Body))
			out = append(out, e)
		}
	}
	return p.feed("Releases of "+p.Repo.Full(), out)
}

func orTag(x *core.Release) string {
	if x.Name != "" {
		return x.Name
	}
	return x.Tag
}

func (w *Web) release(p *Page) error {
	if err := w.releasesOn(p); err != nil {
		return err
	}
	x, err := w.S.ReleaseByTag(p.Ctx, p.Repo, p.V("tag"))
	if err != nil {
		if _, e := w.S.Git(p.Repo).RefID("refs/tags/" + p.V("tag")); e == nil {
			return p.Go(p.Link("tree", p.V("tag"), ""))
		}
		return err
	}
	l, err := w.releaseViews(p, []*core.Release{x})
	if err != nil {
		return err
	}
	return p.Render("repo/release", M{"Tab": "code", "Title": orTag(x), "X": l[0]})
}

func (w *Web) latestRelease(p *Page) error {
	x, err := w.S.LatestRelease(p.Ctx, p.Repo.ID)
	if err != nil {
		return p.Go(p.Path("/releases"))
	}
	if f := p.V("file"); f != "" {
		return p.Go(p.Path("/releases/download/%s/%s", escPath(x.Tag), escPath(f)))
	}
	return p.Go(p.Path("/releases/tag/%s", escPath(x.Tag)))
}

func (w *Web) releaseFile(p *Page) error {
	x, err := w.S.ReleaseByTag(p.Ctx, p.Repo, p.V("tag"))
	if err != nil {
		return err
	}
	l, err := w.S.Assets(p.Ctx, x.ID)
	if err != nil {
		return err
	}
	for _, f := range l {
		if f.Name == p.V("file") {
			b, _, err := w.S.Blobs.Get(p.Ctx, f.Blob)
			if err != nil {
				return err
			}
			defer b.Close()
			if p.R.Method == "GET" && p.R.Header.Get("Range") == "" {
				w.S.DB.Exec(p.Ctx, "UPDATE assets SET downloads=downloads+1 WHERE id=?", f.ID)
			}
			h := p.W.Header()
			h.Set("Content-Type", f.ContentType)
			h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(f.Name))
			http.ServeContent(p.W, p.R, "", time.Unix(f.UpdatedAt, 0), b)
			return nil
		}
	}
	return core.ErrNotFound
}

// editedRelease is the release that somebody changes. A draft has no tag of
// its own yet, so its address also has its number.
func (w *Web) editedRelease(p *Page) (*core.Release, error) {
	if id := whole(p.Q("draft")); id != 0 {
		return w.S.Release(p.Ctx, p.Repo, id)
	}
	return w.S.ReleaseByTag(p.Ctx, p.Repo, p.V("tag"))
}

func (w *Web) releaseForm(p *Page) error {
	if err := w.releasesOn(p); err != nil {
		return err
	}
	x := &core.Release{Tag: p.Q("tag"), Name: p.Q("title"), Body: p.Q("body"), Target: p.Repo.Branch, Prerelease: p.Q("prerelease") == "1"}
	if t := p.Q("target"); t != "" {
		x.Target = t
	}
	d := M{"Tab": "code", "Title": "New release"}
	if p.On("notes") && p.wantsJSON() {
		if x.Tag == "" {
			return core.Bad(422, "Say first which tag the release is for.")
		}
		name, body, err := w.S.Notes(p.Ctx, p.Repo, x.Tag, x.Target, p.Q("since"))
		if err != nil {
			return err
		}
		return p.JSON(200, M{"name": name, "body": body})
	}
	if t := p.V("tag"); t != "" {
		y, err := w.editedRelease(p)
		if err != nil {
			return err
		}
		x = y
		d["Title"] = "Edit " + orTag(x)
		d["Assets"], _ = w.S.Assets(p.Ctx, x.ID)
	}
	g := w.S.Git(p.Repo)
	d["Tags"], _ = g.Refs(p.Ctx, "-creatordate", 200, "refs/tags/")
	d["Branches"], _ = g.Refs(p.Ctx, "-committerdate", 200, "refs/heads/")
	d["X"] = x
	if w.S.DiscussionsOn(p.Repo) && x.DiscussionID == 0 {
		d["Categories"], _ = w.S.Categories(p.Ctx, p.Repo)
	}
	return p.Render("repo/release-form", d)
}

func (w *Web) releaseSave(p *Page) error {
	r := p.Repo
	x := &core.Release{}
	if t := p.V("tag"); t != "" {
		y, err := w.editedRelease(p)
		if err != nil {
			return err
		}
		x = y
	}
	x.Tag, x.Name, x.Body, x.Target, x.Prerelease = p.F("tag"), p.F("name"), p.Text("body"), p.F("target"), p.On("prerelease")
	if x.Tag == "" {
		return core.Invalid("Release", "tag_name", "missing_field", "A release needs a tag.")
	}
	draft := p.F("do") == "draft"
	x.Latest = map[bool]string{true: "true", false: "legacy"}[p.On("latest")]
	if x.Prerelease {
		x.Latest = "false"
	}
	// Files first, so that nobody sees the release without them.
	files := []struct {
		name, ctype string
		open        func() (io.ReadCloser, error)
	}{}
	if m := p.R.MultipartForm; m != nil {
		for _, h := range m.File["files"] {
			if h.Filename == "" {
				continue
			}
			files = append(files, struct {
				name, ctype string
				open        func() (io.ReadCloser, error)
			}{h.Filename, h.Header.Get("Content-Type"), func() (io.ReadCloser, error) { return h.Open() }})
		}
	}
	x.Draft = draft || len(files) > 0 && x.ID == 0
	if err := w.S.SaveRelease(p.Ctx, r, x); err != nil {
		return err
	}
	for _, id := range p.Fs("drop") {
		if f, err := w.S.AssetByID(p.Ctx, r, whole(id)); err == nil && f.ReleaseID == x.ID {
			if err := w.S.DeleteAsset(p.Ctx, r, f); err != nil {
				return err
			}
		}
	}
	for _, f := range files {
		b, err := f.open()
		if err != nil {
			return err
		}
		_, err = w.S.AddAsset(p.Ctx, r, x, f.name, "", f.ctype, b)
		b.Close()
		if err != nil {
			return err
		}
	}
	if x.Draft && !draft {
		x.Draft = false
		if err := w.S.SaveRelease(p.Ctx, r, x); err != nil {
			return err
		}
	}
	if c := p.FN("category"); c != 0 && !x.Draft && x.DiscussionID == 0 {
		t, err := w.S.CreateDiscussion(p.Ctx, r, core.NewDiscussion{Title: orTag(x), Category: c, Body: x.Body})
		if err != nil {
			return err
		}
		x.DiscussionID = t.ID
		if err := w.S.SaveRelease(p.Ctx, r, x); err != nil {
			return err
		}
	}
	if x.Draft {
		return p.Go(p.Path("/releases"), "Saved as a draft. Only people who can write here see it.")
	}
	return p.Go(p.Path("/releases/tag/%s", escPath(x.Tag)))
}

func (w *Web) releaseDelete(p *Page) error {
	x, err := w.S.Release(p.Ctx, p.Repo, p.N("id"))
	if err != nil {
		return err
	}
	if err := w.S.DeleteRelease(p.Ctx, p.Repo, x); err != nil {
		return err
	}
	if p.On("tag") {
		g := w.S.Git(p.Repo)
		if id, err := g.RefID("refs/tags/" + x.Tag); err == nil {
			if err := w.S.MoveRef(p.Ctx, p.Repo, "refs/tags/"+x.Tag, id, g.Zero(), "push"); err != nil {
				return err
			}
		}
	}
	return p.Go(p.Path("/releases"), "Deleted the release.")
}
