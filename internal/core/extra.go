package core

import (
	"context"
	"fmt"
	"mime"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-enry/go-enry/v2"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

var usual = []string{"Markdown", "C", "C++", "C#", "CSS", "F#", "Go", "HTML", "Haskell", "Java", "JavaScript", "JSON", "Kotlin", "Lua", "MATLAB", "Objective-C", "OCaml", "Perl", "PHP", "Python", "R", "Ruby", "Rust", "Scala", "Shell", "SQL", "Swift", "TeX", "TSX", "TypeScript", "XML", "YAML", "Text"}

// FileType guesses language and media type from a file name.
func FileType(name string) (lang, ctype string) {
	lang, _ = enry.GetLanguageByFilename(name)
	if lang == "" {
		sure := false
		if lang, sure = enry.GetLanguageByExtension(name); !sure {
			// Several languages share the ending, so the usual one wins.
			l := enry.GetLanguagesByExtension(name, nil, nil)
			if i := slices.IndexFunc(usual, func(x string) bool { return slices.Contains(l, x) }); i >= 0 {
				lang = usual[i]
			}
		}
	}
	ctype, _, _ = strings.Cut(mime.TypeByExtension(path.Ext(name)), ";")
	if ctype == "" {
		ctype = "text/plain"
	}
	return lang, ctype
}

// SyncFork brings a branch of a fork up to date with the repository it was
// made from. discard throws away commits that only the fork has. The first
// result says how it went: none, fast-forward or merge.
func (a *Service) SyncFork(ctx context.Context, r *Repo, branch string, discard bool) (string, string, error) {
	if r.ForkOf == 0 {
		return "", "", Bad(422, "This repository is not a fork.")
	}
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return "", "", err
	}
	up, err := a.RepoByID(ctx, r.ForkOf)
	if err != nil {
		return "", "", Bad(409, "The upstream repository is gone.")
	}
	if err := a.Need(ctx, up, Read, "contents"); err != nil {
		return "", "", err
	}
	if branch == "" {
		branch = r.Branch
	}
	name := up.Owner.Login + ":" + branch
	ctx = copying(ctx)
	g := a.Git(r)
	theirs, err := a.Git(up).Branch(branch)
	if err != nil {
		return "", "", Bad(404, "The upstream repository has no branch %s.", branch)
	}
	if err := g.Fetch(ctx, a.Git(up).Path, nil, "+refs/heads/"+branch+":refs/internal/sync/"+theirs); err != nil {
		return "", "", err
	}
	defer g.DeleteRef(ctx, "refs/internal/sync/"+theirs, "")
	ours, err := g.Branch(branch)
	if err != nil {
		return "fast-forward", name, a.MoveRef(ctx, r, "refs/heads/"+branch, g.Zero(), theirs, "push")
	}
	if g.IsAncestor(ctx, theirs, ours) && !(discard && theirs != ours) {
		return "none", name, nil
	}
	if discard || g.IsAncestor(ctx, ours, theirs) {
		return "fast-forward", name, a.MoveRef(ctx, r, "refs/heads/"+branch, ours, theirs, "push")
	}
	m, err := g.MergeTree(ctx, "", ours, theirs)
	if err != nil {
		return "", "", err
	}
	if len(m.Conflicts) > 0 {
		return "", "", Bad(409, "There are conflicts with the upstream in %s.", strings.Join(m.Conflicts, ", "))
	}
	author, committer, sign := a.webPeople(ctx, nil, nil)
	id, err := g.CommitTree(ctx, m.Tree, []string{ours, theirs}, author, committer, "Merge branch '"+name+"' into "+branch, sign)
	if err != nil {
		return "", "", err
	}
	return "merge", name, a.MoveRef(ctx, r, "refs/heads/"+branch, ours, id, "push")
}

// MergeBranch merges one branch or commit into a branch, outside of a pull
// request. An empty result means there was nothing to do.
func (a *Service) MergeBranch(ctx context.Context, r *Repo, base, head, message string) (string, error) {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return "", err
	}
	g := a.Git(r)
	ours, err := g.Branch(base)
	if err != nil {
		return "", Bad(404, "Base does not exist")
	}
	theirs, err := a.Resolve(ctx, r, head)
	if err != nil {
		return "", Bad(404, "Head does not exist")
	}
	if g.IsAncestor(ctx, theirs, ours) {
		return "", nil
	}
	m, err := g.MergeTree(ctx, "", ours, theirs)
	if err != nil {
		return "", err
	}
	if len(m.Conflicts) > 0 {
		return "", Bad(409, "Merge conflict")
	}
	if message == "" {
		message = fmt.Sprintf("Merge %s into %s", head, base)
	}
	author, committer, sign := a.webPeople(ctx, nil, nil)
	id, err := g.CommitTree(ctx, m.Tree, []string{ours, theirs}, author, committer, message, sign)
	if err != nil {
		return "", err
	}
	return id, a.MoveRef(ctx, r, "refs/heads/"+base, ours, id, "push")
}

// AddAutolink turns text like TICKET-12 into links.
func (a *Service) AddAutolink(ctx context.Context, r *Repo, l *Autolink) error {
	if err := a.Need(ctx, r, Admin, "administration"); err != nil {
		return err
	}
	if l.Prefix == "" || strings.ContainsAny(l.Prefix, " <>\"'") {
		return Invalid("KeyLink", "key_prefix", "missing", "Say what the links start with, without spaces or quotes.")
	}
	if u, err := url.Parse(l.Template); err != nil || u.Scheme != "https" && u.Scheme != "http" || !strings.Contains(l.Template, "<num>") {
		return Invalid("KeyLink", "url_template", "invalid", "The address has to start with https:// or http:// and contain <num> where the number goes.")
	}
	if a.DB.Has(ctx, "SELECT 1 FROM autolinks WHERE repo_id=? AND prefix=?", r.ID, l.Prefix) {
		return Invalid("KeyLink", "key_prefix", "already_exists", "There is already a link for %s.", l.Prefix)
	}
	l.RepoID, l.CreatedAt, l.UpdatedAt = r.ID, db.Now(), db.Now()
	return db.Insert(ctx, a.DB, l)
}

// Autolinks lists the prefixes of a repository.
func (a *Service) Autolinks(ctx context.Context, repoID int64) []*Autolink {
	l, _ := db.Many[Autolink](ctx, a.DB, "WHERE t.repo_id=? ORDER BY t.id", repoID)
	return l
}

// Properties lists the custom properties an organisation defined.
func (a *Service) Properties(ctx context.Context, orgID int64) ([]*Property, error) {
	return db.Many[Property](ctx, a.DB, "WHERE t.org_id=? ORDER BY t.name", orgID)
}

// SaveProperty defines or changes a custom property.
func (a *Service) SaveProperty(ctx context.Context, org *User, p *Property) error {
	if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
		return err
	}
	if p.Name = strings.TrimSpace(p.Name); p.Name == "" || strings.ContainsAny(p.Name, " :\"'") {
		return Invalid("CustomProperty", "property_name", "invalid", "A property needs a name without spaces, colons or quotes.")
	}
	if err := fits("CustomProperty", fit{"property_name", p.Name, 75}, fit{"description", p.Desc, 255}, fit{"default_value", p.Default, 1000}); err != nil {
		return err
	}
	if !slices.Contains([]string{"string", "single_select", "multi_select", "true_false", "url"}, p.ValueType) {
		return Invalid("CustomProperty", "value_type", "invalid", "value_type must be string, single_select, multi_select, true_false or url")
	}
	if p.ValueType != "single_select" && p.ValueType != "multi_select" {
		p.Allowed.V = nil
	} else if len(p.Allowed.V) == 0 {
		return Invalid("CustomProperty", "allowed_values", "missing", "Say which values there are to choose from.")
	}
	if p.Default != "" {
		if err := p.fits(p.value()); err != nil {
			return err
		}
	} else if p.Required {
		return Invalid("CustomProperty", "default_value", "missing", "If every repository needs %s, say what it is where nothing was set.", p.Name)
	}
	p.OrgID = org.ID
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if have, err := db.One[Property](ctx, a.DB, "WHERE t.org_id=? AND t.name=?", org.ID, p.Name); err == nil {
			p.ID = have.ID
			if err := db.Save(ctx, a.DB, p); err != nil {
				return err
			}
			a.Audit(ctx, org.ID, 0, "custom_property.update", map[string]any{"name": p.Name})
		} else if err := db.Insert(ctx, a.DB, p); err != nil {
			return err
		} else {
			a.Audit(ctx, org.ID, 0, "custom_property.create", map[string]any{"name": p.Name})
		}
		if !p.Required {
			return nil
		}
		// What every repository needs, those that are there get now.
		l, err := db.Many[Repo](ctx, a.DB, "WHERE t.owner_id=?", org.ID)
		for _, r := range l {
			if _, ok := r.Properties.V[p.Name]; !ok && err == nil {
				if r.Properties.V == nil {
					r.Properties.V = map[string]any{}
				}
				r.Properties.V[p.Name] = p.value()
				err = db.Save(ctx, a.DB, r, "properties")
			}
		}
		return err
	})
}

// value is what a property is where nothing was set.
func (p *Property) value() any {
	if p.ValueType != "multi_select" {
		return p.Default
	}
	l := []any{}
	for _, s := range strings.Split(p.Default, ",") {
		if s = strings.TrimSpace(s); s != "" {
			l = append(l, s)
		}
	}
	return l
}

// fits checks a value of a property.
func (p *Property) fits(v any) error {
	bad := func(format string, args ...any) error {
		return Invalid("CustomPropertyValue", "value", "invalid", format, args...)
	}
	l, many := v.([]any)
	if s, ok := v.([]string); ok {
		many = true
		for _, x := range s {
			l = append(l, x)
		}
	}
	if !many {
		l = []any{v}
	} else if p.ValueType != "multi_select" {
		return bad("%s has one value, not several.", p.Name)
	}
	for _, x := range l {
		s, ok := x.(string)
		if b, is := x.(bool); is && p.ValueType == "true_false" {
			s, ok = strconv.FormatBool(b), true
		}
		if !ok {
			return bad("%v isn't allowed for %s.", x, p.Name)
		}
		switch p.ValueType {
		case "single_select", "multi_select":
			if !slices.Contains(p.Allowed.V, s) {
				return bad("%s isn't allowed for %s. It can be %s.", s, p.Name, strings.Join(p.Allowed.V, ", "))
			}
		case "true_false":
			if s != "true" && s != "false" {
				return bad("%s is true or false.", p.Name)
			}
		case "url":
			if u, err := url.Parse(s); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
				return bad("%s has to be an address that starts with https:// or http://.", p.Name)
			}
		}
		if utf8.RuneCountInString(s) > 1000 {
			return bad("%s is too long.", p.Name)
		}
	}
	return nil
}

// must gives a repository what its organization wants every one to have.
func (a *Service) mustHave(ctx context.Context, r *Repo) {
	l, _ := db.Many[Property](ctx, a.DB, "WHERE t.org_id=? AND t.required=1", r.OwnerID)
	for _, p := range l {
		if _, ok := r.Properties.V[p.Name]; !ok {
			if r.Properties.V == nil {
				r.Properties.V = map[string]any{}
			}
			r.Properties.V[p.Name] = p.value()
		}
	}
}

// SetProperties sets values of custom properties. nil removes one.
func (a *Service) SetProperties(ctx context.Context, r *Repo, vals map[string]any) error {
	defs, err := a.Properties(ctx, r.OwnerID)
	if err != nil {
		return err
	}
	if r.Properties.V == nil {
		r.Properties.V = map[string]any{}
	}
	for k, v := range vals {
		i := slices.IndexFunc(defs, func(p *Property) bool { return p.Name == k })
		if i < 0 {
			return Invalid("CustomPropertyValue", "property_name", "invalid", "There is no property %s.", k)
		}
		p := defs[i]
		if p.EditedBy != "org_and_repo_actors" {
			if err := a.NeedOrg(ctx, a.Owner(ctx, r), "admin", true); err != nil {
				return Forbid("Only organization owners can change %s.", k)
			}
		}
		if v == nil {
			delete(r.Properties.V, k)
			continue
		}
		if err := p.fits(v); err != nil {
			return err
		}
		r.Properties.V[k] = v
	}
	a.mustHave(ctx, r)
	return a.SaveRepo(ctx, r, "properties")
}

// SaveIssueType adds or changes a type of issues.
func (a *Service) SaveIssueType(ctx context.Context, org *User, t *IssueType) error {
	if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
		return err
	}
	if t.Name = strings.TrimSpace(t.Name); t.Name == "" {
		return Invalid("IssueType", "name", "missing_field", "An issue type needs a name.")
	}
	if err := fits("IssueType", fit{"name", t.Name, 100}, fit{"description", t.Desc, 255}); err != nil {
		return err
	}
	if t.Color != "" && !slices.Contains([]string{"gray", "blue", "green", "yellow", "orange", "red", "pink", "purple"}, t.Color) {
		return Invalid("IssueType", "color", "invalid", "color must be gray, blue, green, yellow, orange, red, pink or purple")
	}
	if a.DB.Has(ctx, "SELECT 1 FROM issue_types WHERE owner_id=? AND LOWER(name)=LOWER(?) AND id<>?", org.ID, t.Name, t.ID) {
		return Invalid("IssueType", "name", "already_exists", "There is already a type called %s.", t.Name)
	}
	t.UpdatedAt = db.Now()
	if t.ID != 0 {
		a.Audit(ctx, org.ID, 0, "issue_type.update", map[string]any{"name": t.Name})
		return db.Save(ctx, a.DB, t)
	}
	if n, _ := a.DB.Int(ctx, "SELECT COUNT(*) FROM issue_types WHERE owner_id=?", org.ID); n >= 25 {
		return Bad(422, "An owner can have 25 issue types.")
	}
	t.OwnerID, t.CreatedAt = org.ID, db.Now()
	a.Audit(ctx, org.ID, 0, "issue_type.create", map[string]any{"name": t.Name})
	return db.Insert(ctx, a.DB, t)
}

// DeleteIssueType takes a type away, from its issues too.
func (a *Service) DeleteIssueType(ctx context.Context, org *User, t *IssueType) error {
	if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
		return err
	}
	a.Audit(ctx, org.ID, 0, "issue_type.delete", map[string]any{"name": t.Name})
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if _, err := a.DB.Exec(ctx, "UPDATE issues SET type_id=0 WHERE type_id=?", t.ID); err != nil {
			return err
		}
		_, err := a.DB.Exec(ctx, "DELETE FROM issue_types WHERE id=?", t.ID)
		return err
	})
}

// AddCommitComment comments on a commit.
func (a *Service) AddCommitComment(ctx context.Context, r *Repo, commit, body, file string, line int64) (*Comment, error) {
	if err := a.mayTalk(ctx, r, nil); err != nil {
		return nil, err
	}
	if strings.TrimSpace(body) == "" {
		return nil, Invalid("CommitComment", "body", "missing_field", "Body can't be blank")
	}
	id, err := a.Resolve(ctx, r, commit)
	if err != nil {
		return nil, err
	}
	who := a.actor(ctx)
	c := &Comment{Kind: OnCommit, RepoID: r.ID, AuthorID: who.ID, Body: body, CommitID: id, Path: file, Line: line, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	if err := db.Insert(ctx, a.DB, c); err != nil {
		return nil, err
	}
	a.Emit(ctx, &Event{Name: "commit_comment", Action: "created", Repo: r, Comment: c, Sender: who})
	return c, nil
}

// Webhooks.

// HookEvents are the events that webhooks can ask for.
var HookEvents = []string{"branch_protection_configuration", "branch_protection_rule", "check_run", "check_suite", "code_scanning_alert", "commit_comment", "create", "delete", "dependabot_alert", "deploy_key", "deployment", "deployment_status", "discussion", "discussion_comment", "fork", "gollum", "installation", "installation_repositories", "issue_comment", "issues", "label", "member", "membership", "merge_group", "meta", "milestone", "organization", "package", "page_build", "ping", "project", "projects_v2", "projects_v2_item", "public", "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread", "push", "registry_package", "release", "repository", "repository_advisory", "repository_dispatch", "repository_import", "repository_ruleset", "secret_scanning_alert", "star", "status", "sub_issues", "team", "team_add", "watch", "workflow_dispatch", "workflow_job", "workflow_run"}

// NeedHooks checks who may manage the webhooks of a repository or an
// organisation.
func (a *Service) NeedHooks(ctx context.Context, h *Hook, write bool) error {
	if !a.Cfg.Components.Webhooks {
		return ErrNotFound
	}
	if h.RepoID != 0 {
		r, err := a.RepoByID(ctx, h.RepoID)
		if err != nil {
			return err
		}
		return a.Need(ctx, r, Admin, "repository_hooks")
	}
	if h.AppID != 0 {
		x, err := db.ByID[App](ctx, a.DB, h.AppID)
		if err != nil {
			return notFound(err)
		}
		return a.needApp(ctx, x)
	}
	return a.NeedOrg(ctx, a.UserByID(ctx, h.OrgID), "admin", write)
}

// SaveHook makes or changes a webhook.
func (a *Service) SaveHook(ctx context.Context, h *Hook) error {
	if err := a.NeedHooks(ctx, h, true); err != nil {
		return err
	}
	u, err := url.Parse(h.URL)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return Invalid("Hook", "url", "invalid", "The address of a webhook has to start with http:// or https://.")
	}
	if err := a.CheckAddress(ctx, u); err != nil {
		return err
	}
	if h.ContentType == "" {
		h.ContentType = "form"
	}
	if h.ContentType != "form" && h.ContentType != "json" {
		return Invalid("Hook", "content_type", "invalid", "content_type must be json or form")
	}
	if len(h.Events.V) == 0 {
		h.Events.V = []string{"push"}
	}
	for _, e := range h.Events.V {
		if e != "*" && !slices.Contains(HookEvents, e) {
			return Invalid("Hook", "events", "invalid", "There is no event called %s.", e)
		}
	}
	h.UpdatedAt = db.Now()
	what := map[bool]string{true: "hook.create", false: "hook.config_changed"}[h.ID == 0]
	if h.ID == 0 {
		h.CreatedAt = db.Now()
		err = db.Insert(ctx, a.DB, h)
	} else {
		err = db.Save(ctx, a.DB, h)
	}
	a.Audit(ctx, h.OrgID, h.RepoID, what, map[string]any{"url": h.URL, "events": h.Events.V})
	return err
}

// DeleteHook removes a webhook with its history.
func (a *Service) DeleteHook(ctx context.Context, h *Hook) error {
	if err := a.NeedHooks(ctx, h, true); err != nil {
		return err
	}
	a.DB.Exec(ctx, "DELETE FROM deliveries WHERE hook_id=?", h.ID)
	a.Audit(ctx, h.OrgID, h.RepoID, "hook.destroy", map[string]any{"url": h.URL})
	_, err := a.DB.Exec(ctx, "DELETE FROM hooks WHERE id=?", h.ID)
	return err
}

// HookSecret gives the secret that signs deliveries.
func (a *Service) HookSecret(h *Hook) string {
	s, _ := a.Unseal(h.Secret)
	return s
}

// Traffic counts a visit or a clone, once per person and day for the unique
// number.
func (a *Service) Traffic(ctx context.Context, r *Repo, kind, page, referrer string) {
	v := From(ctx)
	day := db.Now() / 86400 * 86400
	who := v.IP
	if v.User != nil {
		who = fmt.Sprint(v.User.ID)
	}
	who = a.mac("traffic", fmt.Sprint(day, who))[:16]
	a.DB.Exec(ctx, "INSERT INTO traffic (repo_id,day,kind,page,referrer,who,n) VALUES (?,?,?,?,?,?,1) ON CONFLICT (repo_id,day,kind,page,referrer,who) DO UPDATE SET n=traffic.n+1", r.ID, day, kind, page, referrer, who)
}

// Compared is the difference between two revisions, maybe of two
// repositories of one network.
type Compared struct {
	Base, Head       *Repo
	BaseRef, HeadRef string
	BaseID, HeadID   string
	MergeBase        string
	Ahead, Behind    int
	Git              *git.Repo // has the objects of both
	Direct           bool      // two dots
	release          func()
}

// Close drops what a comparison fetched.
func (c *Compared) Close() {
	if c.release != nil {
		c.release()
	}
}

// Compare resolves "base...head", where head can be owner:branch or
// owner:repo:branch.
func (a *Service) Compare(ctx context.Context, r *Repo, spec string) (*Compared, error) {
	c := &Compared{Base: r, Head: r}
	b, h, ok := strings.Cut(spec, "...")
	if !ok {
		if b, h, ok = strings.Cut(spec, ".."); !ok {
			b, h = r.Branch, spec
		}
		c.Direct = ok
	}
	side := func(s string) (*Repo, string, error) {
		o, ref, ok := strings.Cut(s, ":")
		if !ok {
			return r, s, nil
		}
		if n, x, two := strings.Cut(ref, ":"); two {
			f, err := a.Repo(ctx, o, n, Read, "contents")
			return f, x, err
		}
		if strings.EqualFold(o, r.Owner.Login) {
			return r, ref, nil
		}
		f, ref, err := a.FindHead(ctx, r, s, "")
		if err != nil {
			return nil, "", ErrNotFound
		}
		return f, ref, nil
	}
	var err error
	if c.Base, c.BaseRef, err = side(b); err != nil {
		return nil, err
	}
	if c.Head, c.HeadRef, err = side(h); err != nil {
		return nil, err
	}
	if c.BaseID, err = a.Resolve(ctx, c.Base, c.BaseRef); err != nil {
		return nil, ErrNotFound
	}
	if c.HeadID, err = a.Resolve(ctx, c.Head, c.HeadRef); err != nil {
		return nil, ErrNotFound
	}
	if c.Base.Format != c.Head.Format {
		return nil, Bad(422, "These repositories use different object formats and can't be compared.")
	}
	c.Git = a.Git(c.Base)
	if c.Base.ID != c.Head.ID {
		tmp := "refs/internal/compare/" + RandHex(8)
		if err := c.Git.Fetch(ctx, a.Git(c.Head).Path, nil, "+"+c.HeadID+":"+tmp); err != nil {
			return nil, err
		}
		g := c.Git
		c.release = func() { g.DeleteRef(context.WithoutCancel(ctx), tmp, "") }
	}
	if c.MergeBase, err = c.Git.MergeBase(ctx, c.BaseID, c.HeadID); err != nil {
		c.Close()
		return nil, err
	}
	c.Ahead, c.Behind, err = c.Git.AheadBehind(ctx, c.BaseID, c.HeadID)
	return c, err
}

// From is the commit that the diff of a comparison starts at.
func (c *Compared) From() string {
	if c.Direct {
		return c.BaseID
	}
	return c.MergeBase
}

var _ = oid.SHA1

// MapOr gives the current name of an object ID, or the same ID.
func (a *Service) MapOr(ctx context.Context, r *Repo, id string) string {
	if n := a.MapID(ctx, r, id); n != "" {
		return n
	}
	return id
}

// WriteCommit writes a commit object that no branch points at yet.
func (a *Service) WriteCommit(ctx context.Context, r *Repo, tree string, parents []string, au, co *git.Person, message, signature string) (string, error) {
	if err := a.Need(ctx, r, Write, "contents"); err != nil {
		return "", err
	}
	g := a.Git(r)
	if o, err := g.Stat(tree); err != nil || o.Type != "tree" || !r.Format.Valid(tree) {
		return "", Bad(422, "Tree SHA does not exist")
	}
	for _, p := range parents {
		if o, err := g.Stat(p); err != nil || o.Type != "commit" || !r.Format.Valid(p) {
			return "", Bad(422, "Parent SHA does not exist or is not a commit object")
		}
	}
	if au == nil && co != nil {
		au = co
	}
	author, committer, sign := a.webPeople(ctx, au, co)
	if signature != "" {
		if co == nil && au != nil {
			committer = author
		}
		sign = func([]byte) (string, error) { return signature, nil }
	}
	return g.CommitTree(ctx, tree, parents, author, committer, message, sign)
}

// DeleteProperty removes a custom property and its values.
func (a *Service) DeleteProperty(ctx context.Context, org *User, p *Property) error {
	if err := a.NeedOrg(ctx, org, "admin", true); err != nil {
		return err
	}
	l, err := db.Many[Repo](ctx, a.DB, "WHERE t.owner_id=?", org.ID)
	if err != nil {
		return err
	}
	for _, r := range l {
		if _, ok := r.Properties.V[p.Name]; ok {
			delete(r.Properties.V, p.Name)
			if err := db.Save(ctx, a.DB, r, "properties"); err != nil {
				return err
			}
		}
	}
	a.Audit(ctx, org.ID, 0, "custom_property.destroy", map[string]any{"name": p.Name})
	_, err = a.DB.Exec(ctx, "DELETE FROM properties WHERE id=?", p.ID)
	return err
}
