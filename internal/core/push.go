package core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/oid"
)

// RefUpdate is a ref that moves from one object to another. An all-zero ID
// means the ref is made or deleted.
type RefUpdate struct {
	Ref, Old, New string
}

// Created and Deleted describe the update.
func (u RefUpdate) Created() bool { return oid.IsZero(u.Old) }
func (u RefUpdate) Deleted() bool { return oid.IsZero(u.New) }

// Push is a finished change of one ref, as events carry it.
type Push struct {
	RefUpdate
	Forced  bool
	Commits []*git.Commit // new ones, oldest first, at most 2048
	Total   int
	Head    *git.Commit
	Via     string // push, pr_merge, merge_queue_merge
}

// pushSession is a push that git is receiving right now.
type pushSession struct {
	ctx     context.Context
	repo    *Repo
	wiki    bool
	snippet *Snippet
	options []string
	updates []RefUpdate
	leak    leak // credentials that may go in
}

type hookServer struct {
	sync.Mutex
	l    net.Listener
	path string
	m    map[string]*pushSession
}

var hookServers sync.Map // *Service to *hookServer

// hooksUp starts the socket that git hooks talk to.
func (a *Service) hooksUp() (*hookServer, error) {
	defer a.Lock("hook-server")()
	if h, ok := hookServers.Load(a); ok {
		return h.(*hookServer), nil
	}
	p := filepath.Join(a.Cfg.Instance.Data, "git", "hook.sock")
	if len(p) > 100 { // the limit of the operating system for socket paths
		p = filepath.Join(os.TempDir(), "forge-"+RandHex(8)+".sock")
	}
	os.Remove(p)
	l, err := net.Listen("unix", p)
	if err != nil {
		return nil, err
	}
	os.Chmod(p, 0o600)
	h := &hookServer{l: l, path: p, m: map[string]*pushSession{}}
	hookServers.Store(a, h)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go a.serveHook(h, c)
		}
	}()
	return h, nil
}

// serveHook answers one pre-receive hook. The hook sends the push ID, the
// push options and object directories, and the updates. An empty answer accepts
// the push.
func (a *Service) serveHook(h *hookServer, c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Minute))
	br := bufio.NewReader(c)
	line := func() string { s, _ := br.ReadString('\n'); return strings.TrimSuffix(s, "\n") }
	id := line()
	h.Lock()
	s := h.m[id]
	h.Unlock()
	if s == nil {
		io.WriteString(c, "unknown push\n")
		return
	}
	var env []string
	for {
		l := line()
		if l == "" {
			break
		}
		if o, ok := strings.CutPrefix(l, "option "); ok {
			if o, err := strconv.Unquote(o); err == nil {
				s.options = append(s.options, o)
			}
			continue
		}
		env = append(env, l)
	}
	for {
		f := strings.SplitN(line(), " ", 3)
		if len(f) != 3 {
			break
		}
		s.updates = append(s.updates, RefUpdate{Ref: f[2], Old: f[0], New: f[1]})
	}
	if s.wiki || s.snippet != nil {
		return
	}
	err := errors.New("internal error")
	a.safely("pre-receive", func() { err = a.checkPush(s, env) })
	if err != nil {
		if StatusOf(err) == 500 {
			a.Log.Error("pre-receive", "repo", s.repo.Full(), "error", err)
		}
		io.WriteString(c, err.Error()+"\n")
	}
}

func (a *Service) checkPush(s *pushSession, env []string) error {
	g := a.Git(s.repo)
	g.Env = env
	defer git.Forget(g.Path)
	for _, u := range s.updates {
		if strings.HasPrefix(u.Ref, "refs/pull/") || strings.HasPrefix(u.Ref, "refs/internal/") {
			return Forbid("%s is kept by the server and can't be pushed.", u.Ref)
		}
		if b, ok := strings.CutPrefix(u.Ref, "refs/heads/"); !ok || u.Deleted() || a.NeedPush(s.ctx, s.repo, b) != nil {
			if err := a.Need(s.ctx, s.repo, Write, "contents"); err != nil {
				return err
			}
		}
		if err := a.CheckUpdate(s.ctx, s.repo, g, u, ""); err != nil {
			return err
		}
	}
	if n := a.Cfg.Limits.PushFileMB; n > 0 {
		if p, size := g.BiggestNew(s.ctx, newIDs(s.updates)); size > int64(n)<<20 {
			return Forbid("%s is %d MB, and the limit here is %d MB. Use large file storage for it.", p, size>>20, n)
		}
	}
	pass, err := passFrom(s.options)
	if err != nil {
		return err
	}
	s.leak, err = a.pushProtection(s.ctx, s.repo, g, s.updates, pass)
	if e := (*Err)(nil); errors.As(err, &e) && e.Secrets != nil {
		e.Message = heldList("This push", e.Secrets, true)
		e.More = " If they are harmless, push again with: git push -o allow-secret\nThat lets them in and lists them under Security, with your name."
	}
	return err
}

func newIDs(us []RefUpdate) []string {
	var out []string
	for _, u := range us {
		if !u.Deleted() {
			out = append(out, u.New)
		}
	}
	return out
}

// HookClient is the program that git runs before it accepts a push.
func HookClient(name string, in io.Reader, out io.Writer) int {
	c, err := net.Dial("unix", os.Getenv("FORGE_HOOK_SOCKET"))
	if err != nil {
		fmt.Fprintln(out, "The server didn't answer. Try again.")
		return 1
	}
	defer c.Close()
	w := bufio.NewWriter(c)
	fmt.Fprintln(w, os.Getenv("FORGE_PUSH_ID"))
	for _, k := range []string{"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH"} {
		if v := os.Getenv(k); v != "" {
			fmt.Fprintf(w, "%s=%s\n", k, v)
		}
	}
	// The client writes the options, so nothing in them may end the line.
	n, _ := strconv.Atoi(os.Getenv("GIT_PUSH_OPTION_COUNT"))
	for i := range min(n, 100) {
		fmt.Fprintf(w, "option %s\n", strconv.Quote(os.Getenv(fmt.Sprintf("GIT_PUSH_OPTION_%d", i))))
	}
	fmt.Fprintln(w)
	io.Copy(w, in)
	fmt.Fprintln(w)
	w.Flush()
	b, err := io.ReadAll(c)
	if err != nil {
		fmt.Fprintln(out, "The server didn't answer. Try again.")
		return 1
	}
	if len(b) > 0 {
		fmt.Fprintf(out, "\n%s\n", b)
		return 1
	}
	return 0
}

// PushTarget is what a git connection reads or writes.
type PushTarget struct {
	Repo    *Repo
	Wiki    bool
	Snippet *Snippet
}

// dir gives the repository on disk behind a target.
func (a *Service) dir(t PushTarget) *git.Repo {
	switch {
	case t.Snippet != nil:
		return &git.Repo{Path: a.GitPath(t.Snippet.Dir), Format: t.Snippet.Format}
	case t.Wiki:
		return &git.Repo{Path: a.wikiPath(t.Repo), Format: t.Repo.Format}
	}
	return a.Git(t.Repo)
}

// UploadPack serves a fetch or clone.
func (a *Service) UploadPack(ctx context.Context, t PushTarget, in io.Reader, out, errOut io.Writer, protocol string, args ...string) error {
	g := a.dir(t)
	c := g.Cmd(ctx, append(append([]string{"upload-pack"}, args...), g.Path)...)
	if protocol != "" {
		c.Env = append(c.Env, "GIT_PROTOCOL="+protocol)
	}
	c.Stdin, c.Stdout, c.Stderr = in, out, errOut
	return c.Run()
}

// UploadArchive serves git archive --remote.
func (a *Service) UploadArchive(ctx context.Context, t PushTarget, in io.Reader, out, errOut io.Writer) error {
	g := a.dir(t)
	c := g.Cmd(ctx, "upload-archive", g.Path)
	c.Stdin, c.Stdout, c.Stderr = in, out, errOut
	return c.Run()
}

// ReceivePack serves a push and does what follows from it.
func (a *Service) ReceivePack(ctx context.Context, t PushTarget, in io.Reader, out, errOut io.Writer, protocol string, args ...string) error {
	h, err := a.hooksUp()
	if err != nil {
		return err
	}
	s := &pushSession{ctx: ctx, repo: t.Repo, wiki: t.Wiki, snippet: t.Snippet}
	id := RandHex(16)
	h.Lock()
	h.m[id] = s
	h.Unlock()
	defer func() { h.Lock(); delete(h.m, id); h.Unlock() }()
	g := a.dir(t)
	c := g.Cmd(ctx, append(append([]string{"receive-pack"}, args...), g.Path)...)
	c.Env = append(c.Env, "FORGE_HOOK_SOCKET="+h.path, "FORGE_PUSH_ID="+id)
	if protocol != "" {
		c.Env = append(c.Env, "GIT_PROTOCOL="+protocol)
	}
	c.Stdin, c.Stdout, c.Stderr = in, out, errOut
	err = c.Run()
	var done []RefUpdate
	for _, u := range s.updates {
		now, rerr := g.RefID(u.Ref)
		if u.Deleted() && rerr != nil || rerr == nil && now == u.New {
			done = append(done, u)
		}
	}
	if len(done) == 0 {
		return err
	}
	bg := context.WithoutCancel(ctx)
	switch {
	case t.Snippet != nil:
		a.DB.Exec(bg, "UPDATE snippets SET updated_at=?, files=? WHERE id=?", db.Now(), a.snippetNames(bg, t.Snippet), t.Snippet.ID)
	case t.Wiki:
		a.Emit(bg, &Event{Name: "gollum", Repo: t.Repo, Sender: From(ctx).User, Extra: map[string]any{"pages": a.wikiChanges(bg, t.Repo, done)}})
	default:
		a.recordLeak(bg, t.Repo, s.leak)
		a.afterPush(bg, t.Repo, done, "push")
	}
	return err
}

// MoveRef changes a ref on the server after checking the rules, for edits on
// the web and through the API. via says how the change came about.
func (a *Service) MoveRef(ctx context.Context, r *Repo, ref, old, id, via string) error {
	g := a.Git(r)
	u := RefUpdate{ref, old, id}
	var found leak
	var err error
	if via != "pr_merge" && via != "merge_queue_merge" && via != "import" {
		if err := a.CheckUpdate(ctx, r, g, u, via); err != nil {
			return err
		}
		pass, _ := ctx.Value(passKey{}).(*SecretPass)
		if found, err = a.pushProtection(ctx, r, g, []RefUpdate{u}, pass); err != nil {
			if e := (*Err)(nil); errors.As(err, &e) && e.Secrets != nil && From(ctx).Session == nil {
				if herr := a.holdSecrets(ctx, r, e); herr != nil {
					return herr
				}
			}
			return err
		}
	}
	if u.Deleted() {
		err = g.DeleteRef(ctx, ref, old)
	} else {
		err = g.UpdateRef(ctx, ref, id, old, via)
	}
	if err != nil {
		if e := refClash(err); e != err {
			return e
		}
		if strings.Contains(err.Error(), "cannot lock ref") {
			return Bad(409, "%s changed in the meantime. Try again.", git.ShortRef(ref))
		}
		return err
	}
	a.recordLeak(ctx, r, found)
	a.afterPush(ctx, r, []RefUpdate{u}, via)
	return nil
}

// afterPush records ref changes and tells everyone who cares.
func (a *Service) afterPush(ctx context.Context, r *Repo, us []RefUpdate, via string) {
	defer a.Lock(fmt.Sprintf("after-push:%d", r.ID))()
	g := a.Git(r)
	v := From(ctx)
	sender := v.User
	if sender == nil {
		sender = a.Owner(ctx, r)
	}
	if _, err := g.Branch(r.Branch); err != nil {
		// The first push decides which branch is shown.
		for _, u := range us {
			if b, ok := strings.CutPrefix(u.Ref, "refs/heads/"); ok && !u.Deleted() {
				if g.SetHead(ctx, b) == nil {
					r.Branch = b
					a.SaveRepo(ctx, r, "branch")
				}
				break
			}
		}
	}
	r.PushedAt = db.Now()
	a.SaveRepo(ctx, r, "pushed_at")
	for i, u := range us {
		branch, isBranch := strings.CutPrefix(u.Ref, "refs/heads/")
		tag, isTag := strings.CutPrefix(u.Ref, "refs/tags/")
		if !isBranch && !isTag {
			continue
		}
		p := &Push{RefUpdate: u, Via: via}
		if !u.Created() && !u.Deleted() {
			p.Forced = !g.IsAncestor(ctx, u.Old, u.New)
		}
		if i < 50 {
			kind := via
			switch {
			case kind != "push":
			case u.Created():
				kind = "branch_creation"
			case u.Deleted():
				kind = "branch_deletion"
			case p.Forced:
				kind = "force_push"
			}
			db.Insert(ctx, a.DB, &Activity{RepoID: r.ID, ActorID: sender.ID, Ref: u.Ref, Before: orZero(u.Old, r), After: orZero(u.New, r), Kind: kind, CreatedAt: db.Now()})
			if !u.Deleted() {
				p.Head, _ = g.Commit(u.New)
				if isBranch {
					a.pushCommits(ctx, r, g, p)
				}
			}
			if u.Created() || u.Deleted() {
				name, kind := branch, "branch"
				if isTag {
					name, kind = tag, "tag"
				}
				a.Emit(ctx, &Event{Name: map[bool]string{true: "create", false: "delete"}[u.Created()], Repo: r, Sender: sender, Push: p, Extra: map[string]any{"ref": name, "ref_type": kind, "pusher_type": map[bool]string{true: "user", false: "deploy_key"}[v.User != nil]}})
			}
			if via != "import" {
				a.Emit(ctx, &Event{Name: "push", Repo: r, Sender: sender, Push: p})
			}
		}
		if isBranch {
			a.refreshPulls(ctx, r, branch, p, sender)
		}
		if isBranch && branch == r.Branch && !u.Deleted() {
			a.linkCommits(ctx, r, p.Commits, sender)
		}
	}
	a.Later(ctx, "repo-info", fmt.Sprint(r.ID), r.ID, 0)
	if r.Mirror.V != nil && r.Mirror.V.Push {
		a.Later(ctx, "mirror", fmt.Sprint(r.ID), r.ID, 5*time.Second)
	}
}

func orZero(id string, r *Repo) string {
	if id == "" {
		return r.Format.Zero()
	}
	return id
}

// pushCommits finds the commits a push brought that no other branch had.
func (a *Service) pushCommits(ctx context.Context, r *Repo, g *git.Repo, p *Push) {
	o := git.LogOptions{Rev: p.New, Limit: 2048, Reverse: true, Topo: true}
	if !p.Created() {
		o.Not = []string{p.Old}
	} else {
		if refs, err := g.RefMap(ctx, "refs/heads/"); err == nil {
			for n, id := range refs {
				if n != p.Ref && len(o.Not) < 200 {
					o.Not = append(o.Not, id)
				}
			}
		}
	}
	n, err := g.Count(ctx, git.LogOptions{Rev: o.Rev, Not: o.Not})
	if err != nil {
		return
	}
	p.Total = n
	o.Skip = max(0, n-2048)
	p.Commits, _ = g.Log(ctx, o)
}

// linkCommits closes issues that commit messages name, once the commits reach
// the default branch, and records mentions.
func (a *Service) linkCommits(ctx context.Context, r *Repo, cs []*git.Commit, sender *User) {
	if len(cs) > 200 {
		cs = cs[len(cs)-200:]
	}
	for _, c := range cs {
		who := a.UserByEmail(ctx, c.Author.Email)
		if who == nil {
			who = sender
		}
		for _, ref := range FindRefs(c.Message) {
			target := r
			if ref.Owner != "" {
				t, err := a.FindRepo(ctx, ref.Owner, ref.Repo)
				// Author lines can be forged, so what counts is who pushed.
				if err != nil || a.UserRole(ctx, sender, t) < Write {
					continue
				}
				target = t
			}
			i, err := a.IssueByNumber(ctx, target, ref.Number)
			if err != nil {
				continue
			}
			if !a.DB.Has(ctx, "SELECT 1 FROM issue_events WHERE issue_id=? AND event='referenced' AND commit_id=?", i.ID, c.ID) {
				a.addEvent(ctx, i, who, "referenced", c.ID, map[string]any{"repo": r.ID})
			}
			if ref.Closes && i.Open() && !i.IsPull {
				a.setState(As(ctx, sender), target, i, "closed", "completed", c.ID)
			}
		}
	}
}
