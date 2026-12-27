package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/db"
)

// letters collects what is mailed.
type letters struct {
	t    *testing.T
	a    *Service
	mu   sync.Mutex
	sent []*Mail
}

// holding gives a service that holds back accounts without a confirmed
// address, and an administrator.
func holding(t *testing.T) (*Service, *letters, *User, context.Context) {
	t.Helper()
	a := newService(t)
	a.Cfg.Accounts.VerifyEmail, a.Cfg.Mail.Host = true, "mail.invalid"
	l := &letters{t: t, a: a}
	a.Mailer = func(_ context.Context, m *Mail) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.sent = append(l.sent, m)
		return nil
	}
	root, ctx := user(t, a, "root")
	return a, l, root, ctx
}

// take sends what waits and gives it.
func (l *letters) take() []*Mail {
	l.t.Helper()
	ctx := context.Background()
	for _, x := range must1(db.Many[Task](ctx, l.a.DB, "WHERE t.kind='mail' ORDER BY t.id"))(l.t) {
		ok(l.t, l.a.mailTask(ctx, x))
		must1(l.a.DB.Exec(ctx, "DELETE FROM queue WHERE id=?", x.ID))(l.t)
	}
	out := l.sent
	l.sent = nil
	return out
}

// code reads the newest link that an address got.
func (l *letters) code(to string) string {
	l.t.Helper()
	s := ""
	for _, m := range l.take() {
		if _, c, found := strings.Cut(m.Letter.URL, "/account/verify/"); found && m.To == to {
			s = c
		}
	}
	if s == "" {
		l.t.Fatalf("%s got no link", to)
	}
	return s
}

// Everything that GitHub holds back waits for a confirmed address, and nothing
// else does.
func TestHeld(t *testing.T) {
	a, box, root, admin := holding(t)
	ada, ctx := user(t, a, "ada")
	link := box.code("ada@example.com")

	text := "text"
	r := must1(a.CreateRepo(admin, root, NewRepo{Name: "lake", Init: true}))(t)
	tpl := must1(a.CreateRepo(admin, root, NewRepo{Name: "form", Init: true}))(t)
	tpl.Template = true
	ok(t, a.SaveRepo(admin, tpl, "template"))
	put(t, a, admin, r, "side", "main", "Side", "side.txt", "side\n")
	put(t, a, admin, r, "more", "main", "More", "more.txt", "more\n")
	i := must1(a.CreateIssue(admin, r, NewIssue{Title: "Ice"}))(t)
	pr := must1(a.CreatePull(admin, r, NewPull{NewIssue: NewIssue{Title: "Side"}, Head: "side", Base: "main"}))(t)
	done := must1(a.CreatePull(admin, r, NewPull{NewIssue: NewIssue{Title: "More"}, Head: "more", Base: "main"}))(t)
	must1(a.Merge(admin, r, done, MergeOptions{}))(t)
	r.Settings.V.Discussions = true
	ok(t, a.SaveRepo(admin, r, "settings"))
	cats := must1(a.Categories(admin, r))(t)
	cat := cats[slices.IndexFunc(cats, func(c *Category) bool { return c.Format != "announcement" })]
	talk := must1(a.CreateDiscussion(admin, r, NewDiscussion{Title: "Fish", Body: "Any?", Category: cat.ID}))(t)
	snip := must1(a.CreateSnippet(admin, "", true, []SnippetFile{{Name: "a.txt", Text: &text}}, ""))(t)
	org := must1(a.CreateOrg(admin, "harbor", "", ""))(t)
	must1(a.SetMember(admin, org, ada, "member", false))(t)
	in := must1(a.SetCollaborator(admin, r, ada, Write))(t)
	other := must1(a.CreateOrg(admin, "pier", "", ""))(t)
	must1(a.SetMember(admin, other, ada, "admin", true))(t)
	board := must1(a.CreateProject(admin, other, "Board"))(t)
	app := &App{Name: "Gull", Kind: AppInstallable, Public: true}
	ok(t, a.CreateApp(admin, root, app))
	gh := must1(a.AppByClient(ctx, ghClientID))(t)
	device := func() string {
		_, code, err := a.StartDevice(ctx, gh, nil)
		ok(t, err)
		return code
	}
	ok(t, a.AnswerRepoInvite(ctx, in.ID, true)) // GitHub names only those of organisations
	head := must1(a.Resolve(ctx, r, "main"))(t)

	type act struct {
		what string
		do   func(context.Context) error
	}
	held := []act{
		{"make a repository", func(ctx context.Context) error { _, err := a.CreateRepo(ctx, ada, NewRepo{Name: "boat"}); return err }},
		{"make one for an organization", func(ctx context.Context) error {
			_, err := a.CreateRepo(ctx, other, NewRepo{Name: "boat"})
			return err
		}},
		{"fork", func(ctx context.Context) error { _, err := a.Fork(ctx, r, ada, ForkOptions{}); return err }},
		{"use a template", func(ctx context.Context) error {
			_, err := a.Generate(ctx, tpl, ada, NewRepo{Name: "filled"}, false)
			return err
		}},
		{"open an issue", func(ctx context.Context) error { _, err := a.CreateIssue(ctx, r, NewIssue{Title: "Ice"}); return err }},
		{"comment", func(ctx context.Context) error { _, err := a.AddComment(ctx, r, i, "Yes"); return err }},
		{"open a pull request", func(ctx context.Context) error {
			_, err := a.CreatePull(ctx, r, NewPull{NewIssue: NewIssue{Title: "Hers"}, Head: "hers", Base: "main"})
			return err
		}},
		{"undo a pull request", func(ctx context.Context) error { _, err := a.Revert(ctx, r, done, "", "", false); return err }},
		{"comment on a line", func(ctx context.Context) error {
			_, err := a.AddLineComment(ctx, r, pr, LineComment{Body: "Hm", Path: "side.txt", Line: 1})
			return err
		}},
		{"start a review", func(ctx context.Context) error {
			_, err := a.PendComment(ctx, r, pr, LineComment{Body: "Hm", Path: "side.txt", Line: 1})
			return err
		}},
		{"finish a review", func(ctx context.Context) error {
			v := a.PendingReview(ctx, pr.IssueID)
			if v == nil {
				v = &Review{State: "PENDING", AuthorID: ada.ID}
			}
			return a.SubmitReview(ctx, r, pr, v, "COMMENT", "Fine")
		}},
		{"approve", func(ctx context.Context) error {
			_, err := a.CreateReview(ctx, r, pr, NewReview{Event: "APPROVE"})
			return err
		}},
		{"comment on a commit", func(ctx context.Context) error {
			_, err := a.AddCommitComment(ctx, r, head, "Nice", "", 0)
			return err
		}},
		{"start a discussion", func(ctx context.Context) error {
			_, err := a.CreateDiscussion(ctx, r, NewDiscussion{Title: "Fog", Body: "Thick", Category: cat.ID})
			return err
		}},
		{"answer in a discussion", func(ctx context.Context) error { _, err := a.AddDiscussionComment(ctx, r, talk, "Pike", 0); return err }},
		{"star", func(ctx context.Context) error { return a.Star(ctx, r, true) }},
		{"make a project", func(ctx context.Context) error { _, err := a.CreateProject(ctx, ada, "Plan"); return err }},
		{"rename a project", func(ctx context.Context) error { board.Title = "Boards"; return a.SaveProject(ctx, board) }},
		{"fill a project", func(ctx context.Context) error { _, err := a.AddItem(ctx, board, nil, "Paint", ""); return err }},
		{"link a project", func(ctx context.Context) error { return a.LinkProject(ctx, board, r, true) }},
		{"make a snippet", func(ctx context.Context) error {
			_, err := a.CreateSnippet(ctx, "", true, []SnippetFile{{Name: "a.txt", Text: &text}}, "")
			return err
		}},
		{"change a snippet", func(ctx context.Context) error {
			s := *snip
			s.OwnerID = ada.ID
			return a.EditSnippet(ctx, &s, &text, nil, nil)
		}},
		{"fork a snippet", func(ctx context.Context) error { _, err := a.ForkSnippet(ctx, snip); return err }},
		{"star a snippet", func(ctx context.Context) error { return a.StarSnippet(ctx, snip, true) }},
		{"comment on a snippet", func(ctx context.Context) error { _, err := a.AddSnippetComment(ctx, snip, "Ha"); return err }},
		{"let a program in", func(ctx context.Context) error {
			_, err := a.Authorize(ctx, gh, nil, "http://127.0.0.1/callback", "")
			return err
		}},
		{"let a device in", func(ctx context.Context) error { return a.AnswerDevice(ctx, device(), true) }},
		{"install an app", func(ctx context.Context) error { _, err := a.Install(ctx, app, ada, nil); return err }},
		{"join an organization", func(ctx context.Context) error { _, err := a.AnswerInvite(ctx, org, true); return err }},
	}
	if !a.Held(ctx, ada) {
		t.Fatal("ada isn't held back")
	}
	for _, x := range held {
		t.Run("can't "+x.what, func(t *testing.T) { fails(t, x.do(ctx), 403, "Confirm your email address first") })
	}
	if err := a.Star(ctx, r, true); !strings.Contains(err.Error(), "ada@example.com") || !strings.Contains(err.Error(), "http://forge.test/settings/emails") {
		t.Errorf("it doesn't say where to go on: %v", err)
	}

	// This goes on without.
	put(t, a, ctx, r, "hers", "main", "Hers", "hers.txt", "hers\n")
	if c := must1(a.Git(r).Commit("hers"))(t); c.Author.Email != a.Noreply(ada) {
		t.Errorf("a commit made here has the address %s", c.Author.Email)
	}
	for _, x := range []act{
		{"read", func(ctx context.Context) error { _, err := a.Repo(ctx, "root", "lake", Read, ""); return err }},
		{"take a star back", func(ctx context.Context) error { return a.Star(ctx, r, false) }},
		{"watch", func(ctx context.Context) error { return a.Watch(ctx, r, "all") }},
		{"follow", func(ctx context.Context) error { return a.Follow(ctx, root, true) }},
		{"react", func(ctx context.Context) error {
			_, _, err := a.React(ctx, r, "issue", i.ID, "heart", true)
			return err
		}},
		{"turn a program away", func(ctx context.Context) error { return a.AnswerDevice(ctx, device(), false) }},
		{"add an SSH key", func(ctx context.Context) error {
			return a.AddSSHKey(ctx, &SSHKey{UserID: ada.ID, Use: "auth", Title: "k", PublicKey: newKey(t)})
		}},
	} {
		t.Run("can "+x.what, func(t *testing.T) { ok(t, x.do(ctx)) })
	}

	// Nothing but the link goes to an address that may be somebody else's.
	must1(a.AddComment(admin, r, i, "@ada look"))(t)
	for _, m := range box.take() {
		if m.To == "ada@example.com" {
			t.Errorf("ada got %q", m.Subject)
		}
	}
	ada.EmailPublic = true
	if a.PublicEmail(ctx, ada) != "" {
		t.Error("everybody sees the address")
	}

	must1(a.VerifyEmail(context.Background(), link))(t)
	if a.PublicEmail(ctx, ada) != "ada@example.com" {
		t.Error("nobody sees the address")
	}
	for _, x := range held {
		t.Run("can then "+x.what, func(t *testing.T) { ok(t, x.do(ctx)) })
	}
	must1(a.AddComment(admin, r, i, "@ada look"))(t)
	if !slices.ContainsFunc(box.take(), func(m *Mail) bool { return m.To == "ada@example.com" }) {
		t.Error("ada gets no mail")
	}
}

// Turning the setting on locks nobody out, and neither does having no mail.
func TestHeldNobodyOut(t *testing.T) {
	a, _, root, _ := holding(t)
	bg := context.Background()
	a.Cfg.Accounts.VerifyEmail = false
	old, _ := user(t, a, "old")
	if a.Held(bg, old) {
		t.Error("held back while the setting is off")
	}
	a.Cfg.Accounts.VerifyEmail = true
	a.startHolding(bg)
	young, _ := user(t, a, "young")
	is := func(what string, u *User, want bool) {
		t.Helper()
		if a.Held(bg, u) != want {
			t.Errorf("%s, %s: held back is %v", what, u.Login, !want)
		}
	}
	is("turned on", root, false)
	is("turned on", old, false)
	is("turned on", young, true)
	must1(a.DB.Exec(bg, "UPDATE emails SET verified=0"))(t)
	is("no address of the administrator is confirmed", root, false)
	is("a bot", a.CIBot(bg), false)
	is("nobody", &User{}, false)
	is("somebody from elsewhere", &User{ID: 9999, Kind: KindUser, Host: "far.example"}, false)
	a.spared.Store(0)
	a.startHolding(bg)
	is("started again", old, false)
	is("started again", young, true)
	young.Admin = true
	is("now runs the instance", young, false)
	young.Admin = false

	a.Cfg.Mail.Host = ""
	is("no mail server", young, false)
	if l := a.Cfg.Warnings(); len(l) != 1 || !strings.Contains(l[0], "verify_email") {
		t.Errorf("it warns of %q", l)
	}
	a.startHolding(bg)
	late, _ := user(t, a, "late")
	if a.UserByEmail(bg, "late@example.com") == nil {
		t.Error("nobody can confirm this address, and it doesn't count either")
	}
	a.Cfg.Mail.Host = "mail.invalid"
	a.startHolding(bg)
	is("mail came back", young, false) // was let through meanwhile
	is("mail came back", late, false)
	if len(config.Default().Warnings()) != 0 || len(a.Cfg.Warnings()) != 0 {
		t.Error("it warns of nothing")
	}
}

func TestConfirmLinks(t *testing.T) {
	a, box, _, admin := holding(t)
	bg := context.Background()
	ada, ctx := user(t, a, "ada")
	addresses := func() string {
		s := ""
		for _, e := range must1(a.Emails(bg, ada.ID))(t) {
			s += " " + strings.TrimSuffix(e.Email, "@example.com")
			if e.Main {
				s += "*"
			}
			if e.Verified {
				s += "+"
			}
		}
		return strings.TrimSpace(s)
	}
	want := func(s string) {
		t.Helper()
		if addresses() != s {
			t.Errorf("addresses: %s, want %s", addresses(), s)
		}
		if u := must1(db.ByID[User](bg, a.DB, ada.ID))(t); !strings.HasPrefix(addresses(), strings.TrimSuffix(u.Email, "@example.com")+"*") {
			t.Errorf("the account has %s", u.Email)
		}
	}
	bad := func(code string, as error) {
		t.Helper()
		if _, err := a.VerifyEmail(bg, code); !errors.Is(err, as) {
			t.Errorf("got %v, want %v", err, as)
		}
	}

	first := box.code("ada@example.com")
	bad("", ErrLinkGone)
	bad("nonsense", ErrLinkGone)
	must1(a.DB.Exec(bg, "UPDATE emails SET sent_at=sent_at-86401 WHERE user_id=?", ada.ID))(t)
	bad(first, ErrLinkOld)
	want("ada*")
	ok(t, a.VerifyAgain(ctx, ada, ""))
	second := box.code("ada@example.com")
	bad(first, ErrLinkGone)

	// They mistyped the address: the right one takes over once it is confirmed.
	_, err := a.AddEmail(ctx, ada, "root@example.com")
	fails(t, err, 422, "already in use")
	must1(a.AddEmail(ctx, ada, "adb@example.com"))(t)
	want("ada* adb")
	fails(t, a.RemoveEmail(ctx, ada, "ada@example.com"), 422, "main")
	fails(t, a.SetMainEmail(ctx, ada, "adb@example.com"), 404, "")
	third := box.code("adb@example.com")
	must1(a.VerifyEmail(bg, third))(t)
	want("adb*+ ada")
	if e := must1(a.VerifyEmail(bg, third))(t); !e.Verified { // clicked twice
		t.Error("it isn't confirmed any more")
	}
	if a.Held(bg, ada) {
		t.Error("still held back")
	}
	ada = must1(db.ByID[User](bg, a.DB, ada.ID))(t)
	must1(a.VerifyEmail(bg, second))(t) // the other one doesn't take over any more
	want("adb*+ ada+")
	ok(t, a.RemoveEmail(ctx, ada, "ada@example.com"))
	want("adb*+")
	bad(second, ErrLinkGone)

	// Older versions could leave a main address that isn't confirmed beside
	// one that is.
	must1(a.AddEmail(ctx, ada, "adc@example.com"))(t)
	must1(a.DB.Exec(bg, "UPDATE emails SET main=1-main WHERE user_id=?", ada.ID))(t)
	ada.Email = "adc@example.com"
	ok(t, a.SaveUser(bg, ada, "email"))
	want("adc* adb+")
	fails(t, a.RemoveEmail(ctx, ada, "adb@example.com"), 422, "only confirmed")

	// An administrator needs no mail.
	_, err = a.ConfirmEmail(admin, ada, "nobody@example.com")
	fails(t, err, 404, "ada has no such address")
	if e := must1(a.ConfirmEmail(admin, ada, ""))(t); e.Email != "adc@example.com" {
		t.Errorf("confirmed %s", e.Email)
	}
	want("adc*+ adb+")
	bob, _ := user(t, a, "bob")
	must1(a.ConfirmEmail(admin, bob, "BOB@example.com"))(t)
	if a.Held(bg, bob) || a.UserByEmail(bg, "bob@example.com") == nil {
		t.Error("bob isn't confirmed")
	}
	must1(a.ConfirmEmail(admin, bob, ""))(t)

	// Mail to an address that may be somebody else's has a limit.
	cat, cats := user(t, a, "cat")
	for range 4 {
		ok(t, a.VerifyAgain(cats, cat, ""))
	}
	must1(a.AddEmail(cats, cat, "cat1@example.com"))(t)
	fails(t, a.VerifyAgain(cats, cat, ""), 429, "")
	_, err = a.AddEmail(cats, cat, "cat2@example.com")
	fails(t, err, 429, "")
	if a.DB.Has(bg, "SELECT 1 FROM emails WHERE email='cat2@example.com'") {
		t.Error("the address is there without a link")
	}

	// The password lets them in by any address of theirs.
	if u := must1(a.SignIn(bg, "Cat@example.com", "correct horse battery"))(t); u.ID != cat.ID {
		t.Error("signed in as somebody else")
	}
	_, err = a.SignIn(bg, "cat@example.com", "wrong horse battery")
	fails(t, err, 401, "")
}

// A link that was mailed shows whose address it is. The same invitation passed
// on by hand doesn't.
func TestInvitedAddress(t *testing.T) {
	a, box, _, admin := holding(t)
	bg := context.Background()
	org := must1(a.CreateOrg(admin, "harbor", "", ""))(t)
	join := func(login, email, code, proof string) *User {
		t.Helper()
		return must1(a.Join(bg, NewUser{Login: login, Email: email, Password: "correct horse battery", Proof: proof}, code))(t)
	}
	invite := func(email string) (string, string) {
		t.Helper()
		x := must1(a.InviteUser(admin, email, org, "member"))(t)
		l := box.take()
		code, proof, found := strings.Cut(l[len(l)-1].Letter.URL, "?proof=")
		if !found || a.InviteLink(x) != code {
			t.Fatalf("the mail has %s, the page %s", l[len(l)-1].Letter.URL, a.InviteLink(x))
		}
		return strings.TrimPrefix(code, "http://forge.test/invite/"), proof
	}
	state := func(u *User) string {
		t.Helper()
		return must1(a.Membership(bg, org.ID, u.ID))(t).State
	}

	code, proof := invite("ann@example.com")
	ann := join("ann", "Ann@example.com", code, proof)
	if a.Held(bg, ann) || state(ann) != "active" || len(box.take()) != 0 {
		t.Error("ann has to confirm the address that the invitation went to")
	}
	code2, _ := invite("ben@example.com")
	ben := join("ben", "ben@example.com", code2, proof) // that of another one
	if !a.Held(bg, ben) || state(ben) != "pending" {
		t.Error("ben came by a link that anybody could have")
	}
	code, proof = invite("cleo@example.com")
	cleo := join("cleo", "cleo@home.example", code, proof)
	if !a.Held(bg, cleo) || state(cleo) != "pending" {
		t.Error("cleo took another address than the one that was invited")
	}
	must1(a.VerifyEmail(bg, box.code("cleo@home.example")))(t)
	must1(a.AnswerInvite(As(bg, cleo), org, true))(t)
	if state(cleo) != "active" {
		t.Error("cleo can't join")
	}
}
