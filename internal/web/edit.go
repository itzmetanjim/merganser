package web

import (
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/git"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// place decides where an edit goes: to the branch itself, or to a copy when
// the viewer can't write here.
func (w *Web) editForm(kind string) Handler {
	return Signed(func(p *Page) error {
		rv, err := p.rev(p.V("rest"))
		if err != nil {
			if !w.S.Git(p.Repo).IsEmpty(p.Ctx) {
				return err
			}
			rv = &Rev{Name: p.Repo.Branch, Kind: "branch"}
			if _, f, ok := strings.Cut(p.V("rest"), "/"); ok {
				rv.Path = f
			}
		}
		if rv.Kind != "branch" {
			return core.Bad(422, "Files can only be changed on a branch, not on a tag or an old commit.")
		}
		if p.Repo.Archived {
			return core.ErrForbidden
		}
		d := M{"Tab": "code", "Rev": rv, "What": kind, "Title": map[string]string{"edit": "Edit", "new": "New file", "delete": "Remove", "upload": "Upload"}[kind] + " " + rv.Path, "Patch": w.nextPatch(p)}
		d["MayPush"] = w.S.NeedPush(p.Ctx, p.Repo, rv.Name) == nil
		d["First"] = rv.Commit == "" // rules for changes don't hold for the first commit
		if d["MayPush"] == true && d["First"] == false {
			if rs, err := w.S.RulesFor(p.Ctx, p.Repo, "refs/heads/"+rv.Name); err == nil {
				for _, r := range rs {
					if r.Type == "pull_request" {
						d["Guarded"] = true
					}
				}
			}
		}
		if kind == "edit" || kind == "delete" {
			g := w.S.Git(p.Repo)
			e, err := g.Entry(p.Ctx, rv.Commit, rv.Path)
			if err != nil {
				return core.ErrNotFound
			}
			d["E"] = e
			if kind == "edit" {
				o, err := g.Read(e.ID)
				if err != nil {
					return err
				}
				if !isText(o.Data) || o.Size > int64(w.S.Cfg.Limits.FileMB)<<20 {
					return core.Bad(422, "This file can't be edited here. Upload a new version instead.")
				}
				d["Text"] = string(o.Data)
			}
		}
		if kind == "new" {
			d["Name"], d["Text"] = p.Q("filename"), p.Q("value")
			switch t := p.Q("template"); {
			case t == "license":
				d["Name"] = "LICENSE"
				d["Licenses"] = core.Licenses
			case t == "gitignore":
				d["Name"] = ".gitignore"
				d["Ignores"] = core.GitignoreNames()
			}
			if l := core.LicenseByKey(p.Q("license")); l != nil {
				d["Name"], d["Text"] = "LICENSE", l.Fill(p.User.Display())
			}
			if g := core.GitignoreTemplate(p.Q("ignore")); g != "" {
				d["Name"], d["Text"] = ".gitignore", g
			}
		}
		// Cancel leads to the nearest folder that is there.
		up := rv.Up()
		if kind != "edit" && kind != "delete" {
			up = rv.Path
		}
		for g := w.S.Git(p.Repo); up != ""; {
			if e, err := g.Entry(p.Ctx, rv.Commit, up); err == nil && e.IsDir() {
				break
			}
			if up = path.Dir(up); up == "." {
				up = ""
			}
		}
		d["Home"] = p.Link("tree", rv.Name, up)
		return p.Render("repo/edit", d)
	})
}

// nextPatch offers a branch name such as mira-patch-2.
func (w *Web) nextPatch(p *Page) string {
	for i := 1; ; i++ {
		n := p.User.Login + "-patch-" + strconv.Itoa(i)
		if _, err := w.S.Git(p.Repo).Branch(n); err != nil {
			return n
		}
	}
}

func (w *Web) saveEdit(kind string) Handler {
	return func(p *Page) error {
		rest := p.V("rest")
		rv, err := p.rev(rest)
		if err != nil {
			if !w.S.Git(p.Repo).IsEmpty(p.Ctx) {
				return err
			}
			rv = &Rev{Name: p.Repo.Branch, Kind: "branch"}
			if _, f, ok := strings.Cut(rest, "/"); ok {
				rv.Path = f
			}
		}
		if rv.Kind != "branch" {
			return core.Bad(422, "Files can only be changed on a branch.")
		}
		fc := core.FileCommit{Branch: rv.Name, Expect: map[string]string{}, Real: true}
		name := strings.Trim(path.Clean("/"+p.F("path")), "/")
		word := ""
		switch kind {
		case "delete":
			g := w.S.Git(p.Repo)
			e, err := g.Entry(p.Ctx, rv.Commit, rv.Path)
			if err != nil {
				return core.ErrNotFound
			}
			if !e.IsDir() {
				fc.Changes = []git.Change{{Path: rv.Path, Delete: true}}
			} else {
				es, err := g.Tree(p.Ctx, rv.Commit, rv.Path, true)
				if err != nil {
					return err
				}
				for _, x := range es {
					if !x.IsDir() {
						fc.Changes = append(fc.Changes, git.Change{Path: x.Path, Delete: true})
					}
				}
			}
			word = "Remove " + path.Base(rv.Path)
			name = ""
		case "upload":
			if err := p.R.ParseMultipartForm(32 << 20); err != nil {
				return core.Bad(400, "The files didn't arrive in one piece.")
			}
			dir := rv.Path
			for _, h := range p.R.MultipartForm.File["files"] {
				f, err := h.Open()
				if err != nil {
					return err
				}
				b, err := io.ReadAll(io.LimitReader(f, int64(w.S.Cfg.Limits.FileMB)<<20+1))
				f.Close()
				if err != nil {
					return err
				}
				if len(b) > w.S.Cfg.Limits.FileMB<<20 {
					return core.Bad(413, "%s is bigger than %d MB, which is the most this page takes. Push it with git, or use large file storage.", h.Filename, w.S.Cfg.Limits.FileMB)
				}
				fc.Changes = append(fc.Changes, git.Change{Path: strings.Trim(path.Join(dir, path.Clean("/"+h.Filename)), "/"), Data: b})
			}
			if len(fc.Changes) == 0 {
				return core.Invalid("Commit", "files", "missing", "Pick at least one file.")
			}
			word = "Add " + strconv.Itoa(len(fc.Changes)) + " files"
			if len(fc.Changes) == 1 {
				word = "Add " + path.Base(fc.Changes[0].Path)
			}
			name = dir
		default:
			if name == "" {
				return core.Invalid("Commit", "path", "missing", "The file needs a name.")
			}
			text := p.Raw("text")
			if p.F("eol") != "crlf" {
				text = strings.ReplaceAll(text, "\r\n", "\n")
			}
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			c := []git.Change{{Path: name, Data: []byte(text)}}
			word = "Add " + path.Base(name)
			if kind == "edit" {
				word = "Change " + path.Base(name)
				if name != rv.Path {
					if _, err := w.S.Git(p.Repo).Entry(p.Ctx, rv.Commit, name); err == nil {
						return core.Invalid("Commit", "path", "already_exists", "There already is a file called %s.", name)
					}
					if e, err := w.S.Git(p.Repo).Entry(p.Ctx, rv.Commit, rv.Path); err == nil {
						c[0].Mode = e.Mode
					}
					c = append(c, git.Change{Path: rv.Path, Delete: true})
					word = "Rename " + path.Base(rv.Path) + " to " + path.Base(name)
				}
				fc.Expect[rv.Path] = p.F("blob")
			} else if _, err := w.S.Git(p.Repo).Entry(p.Ctx, rv.Commit, name); err == nil && rv.Commit != "" {
				return core.Invalid("Commit", "path", "already_exists", "There already is a file called %s.", name)
			}
			fc.Changes = c
		}
		fc.Message = p.F("title")
		if fc.Message == "" {
			fc.Message = word
		}
		if b := strings.TrimSpace(p.Text("body")); b != "" {
			fc.Message += "\n\n" + b
		}
		r := p.Repo
		if w.S.NeedPush(p.Ctx, r, rv.Name) != nil && p.Role < core.Write {
			// Somebody without access works on a copy.
			f, err := w.S.Fork(p.Ctx, r, p.User, core.ForkOptions{})
			if err != nil {
				return err
			}
			for range 100 {
				if !w.S.Git(f).IsEmpty(p.Ctx) {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			w.S.SyncFork(p.Ctx, f, rv.Name, false)
			r = f
			fc.From, fc.Branch = rv.Name, p.F("branch")
			if _, err := w.S.Git(f).Branch(fc.Branch); err == nil {
				fc.Branch += "-" + strconv.FormatInt(time.Now().Unix()%100000, 10)
			}
		} else if p.F("where") == "new" {
			fc.From, fc.Branch = rv.Name, p.F("branch")
		}
		id, err := w.S.CommitFiles(p.Ctx, r, fc)
		if err != nil {
			return err
		}
		if fc.Branch != rv.Name {
			head := fc.Branch
			if r != p.Repo {
				head = r.Owner.Login + ":" + r.Name + ":" + fc.Branch
			}
			return p.Go(p.Path("/compare/%s...%s?expand=1", escPath(rv.Name), escPath(head)))
		}
		switch kind {
		case "delete":
			return p.Go(p.Link("tree", rv.Name, rv.Up()), "Removed in "+id[:7]+".")
		case "upload":
			return p.Go(p.Link("tree", rv.Name, name), "Added in "+id[:7]+".")
		}
		return p.Go(p.Link("blob", rv.Name, name), "Saved in "+id[:7]+".")
	}
}

func (w *Web) newBranch(p *Page) error {
	n := p.F("name")
	if _, err := w.S.CreateBranch(p.Ctx, p.Repo, n, p.F("from")); err != nil {
		return err
	}
	return p.Go(p.Link("tree", n, ""), "Created the branch "+n+".")
}

func (w *Web) branchAct(p *Page) error {
	n := p.F("name")
	switch p.V("act") {
	case "delete":
		id, _ := w.S.Git(p.Repo).Branch(n)
		if err := w.S.DeleteBranch(p.Ctx, p.Repo, n); err != nil {
			return err
		}
		return p.Back("Deleted " + n + ". It pointed at " + id[:min(len(id), 12)] + ".")
	case "rename":
		if err := w.S.RenameBranch(p.Ctx, p.Repo, n, p.F("to")); err != nil {
			return err
		}
		return p.Go(p.Path("/branches"), "Renamed "+n+" to "+p.F("to")+". Old links lead to the new name.")
	}
	return core.ErrNotFound
}

// upload takes a file that was dropped into a comment.
func (w *Web) upload(p *Page) error {
	f, h, err := p.R.FormFile("file")
	if err != nil {
		return core.Bad(400, "No file arrived.")
	}
	defer f.Close()
	var repo int64
	if n := p.F("repo"); n != "" {
		a, b, _ := strings.Cut(n, "/")
		r, err := w.S.Repo(p.Ctx, a, b, core.Read, "")
		if err != nil {
			return err
		}
		repo = r.ID
	}
	x, err := w.S.AddUpload(p.Ctx, repo, h.Filename, f)
	if err != nil {
		return err
	}
	u := "/files/" + x.Token + "/" + escPath(x.Name)
	md := "[" + x.Name + "](" + u + ")"
	switch Shown(x.Name) {
	case "image":
		md = "!" + md
	case "video":
		md = "<video src=\"" + u + "\" controls></video>"
	}
	return p.JSON(200, M{"url": u, "markdown": md})
}

func (w *Web) uploaded(p *Page) error {
	x, body, err := w.S.OpenUpload(p.Ctx, p.V("token"))
	if err != nil {
		return core.ErrNotFound
	}
	defer body.Close()
	p.W.Header().Set("Cache-Control", "private, max-age=86400")
	k := Shown(x.Name)
	ct := "application/octet-stream"
	if k == "image" || k == "video" || k == "audio" || k == "pdf" {
		_, ct = core.FileType(x.Name)
	}
	return p.file(x.Name, ct, x.Size, body, ct == "application/octet-stream")
}
