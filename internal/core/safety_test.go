package core

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/db"
)

// session signs somebody in at a browser and gives the context of that.
func session(t *testing.T, a *Service, u *User) (context.Context, *Session) {
	t.Helper()
	tok, _, err := a.NewSession(context.Background(), u, "Test", "192.0.2.7")
	ok(t, err)
	u, s, err := a.SessionUser(context.Background(), tok)
	ok(t, err)
	return With(context.Background(), &Viewer{User: u, Session: s, IP: "192.0.2.7"}), s
}

func newKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	ok(t, err)
	k, err := ssh.NewPublicKey(pub)
	ok(t, err)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// What outlasts a session needs a fresh sign that it is them.
func TestSure(t *testing.T) {
	a := newService(t)
	user(t, a, "root")
	u, plain := user(t, a, "ada")
	ctx, s := session(t, a, u)
	app := &App{Name: "Boat", Kind: AppOAuth, Callbacks: Strings{V: []string{"https://boat.example"}}}
	ok(t, a.CreateApp(ctx, u, app))
	secret := NewTOTP()
	do := map[string]func(ctx context.Context) error{
		"an SSH key": func(ctx context.Context) error {
			return a.AddSSHKey(ctx, &SSHKey{UserID: u.ID, Use: "auth", PublicKey: newKey(t)})
		},
		"a GPG key":     func(ctx context.Context) error { _, err := a.AddGPGKey(ctx, u, "", "no key"); return err },
		"an address":    func(ctx context.Context) error { _, err := a.AddEmail(ctx, u, RandHex(4)+"@example.org"); return err },
		"the main one":  func(ctx context.Context) error { return a.SetMainEmail(ctx, u, "ada@example.com") },
		"a passkey":     func(ctx context.Context) error { _, _, err := a.NewPasskey(ctx, u); return err },
		"none":          func(ctx context.Context) error { return a.RemovePasskey(ctx, u, 99) },
		"a second step": func(ctx context.Context) error { _, err := a.EnableTOTP(ctx, u, secret, "nope"); return err },
		"codes":         func(ctx context.Context) error { _, err := a.NewRecoveryCodes(ctx, u); return err },
		"no more step":  func(ctx context.Context) error { return a.DisableTOTP(ctx, u) },
		"an app secret": func(ctx context.Context) error { _, err := a.NewAppSecret(ctx, app); return err },
		"an app key":    func(ctx context.Context) error { _, err := a.NewAppKey(ctx, app); return err },
	}
	for name, f := range do {
		s.SudoAt = db.Now() - 14*60
		if err := f(ctx); errors.Is(err, ErrSure) {
			t.Errorf("%s asks 14 minutes after signing in", name)
		}
		s.SudoAt = db.Now() - 16*60
		if err := f(ctx); !errors.Is(err, ErrSure) {
			t.Errorf("%s asks nothing 16 minutes after signing in: %v", name, err)
		}
		if err := f(plain); errors.Is(err, ErrSure) {
			t.Errorf("%s asks a program", name)
		}
	}

	fails(t, a.ConfirmPassword(ctx, "wrong"), 403, "isn't your current password")
	if !errors.Is(a.Sure(ctx), ErrSure) {
		t.Error("a wrong password counts")
	}
	ok(t, a.ConfirmPassword(ctx, "correct horse battery"))
	ok(t, a.Sure(ctx))
	if n := must1(a.DB.Int(ctx, "SELECT sudo_at FROM sessions WHERE id=?", s.ID))(t); db.Now()-n > 5 {
		t.Errorf("the session was confirmed at %d", n)
	}
	for range 10 {
		fails(t, a.ConfirmPassword(ctx, "wrong"), 403, "")
	}
	fails(t, a.ConfirmPassword(ctx, "correct horse battery"), 429, "Too many")
}

func TestWeakPasswords(t *testing.T) {
	a := newService(t)
	ctx := context.Background()
	for _, p := range []string{"Password123", "password1!", "P@ssw0rd", "p4ssw0rd2024", "qwerty123", "letmein123", "football1", "Football!!", "12345678", "20001224", "aaaaaaaa", "abcabcabc", "xyxyxyxyxy", "admin123", "adminadmin", "Welcome1", "Summer2026!", "iloveyou2", "ada12345", "Ada-2026!", "merganser1", "1qazwsx", "00000000000", "jonas-boat"} {
		if err := a.CheckPassword(ctx, p, map[bool]string{true: "jonas", false: "ada"}[strings.HasPrefix(p, "jonas")]); err == nil {
			t.Errorf("%s is accepted", p)
		}
	}
	for _, p := range []string{"low water", "low water at dawn", "correct horse battery", "gR7#kq0z", "tr0ub4dor", "passwordless-boat", "0451-harbor", "ünïcödé wörds", "314159265358979"} {
		if err := a.CheckPassword(ctx, p, "ada"); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	fails(t, a.CheckPassword(ctx, "a boat!", "ada"), 422, "at least 8")
	fails(t, a.CheckPassword(ctx, "éééé", "ada"), 422, "at least 8")
}

// Only the first five digits of the hash leave the server.
func TestLeakedPasswords(t *testing.T) {
	a := newService(t)
	ctx := context.Background()
	sum := func(p string) string {
		h := sha1.Sum([]byte(p))
		return strings.ToUpper(hex.EncodeToString(h[:]))
	}
	const known, padded, fine = "a boat in the reeds", "a boat in the harbor", "a boat on the hill"
	var asked []string
	code := 200
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		r.Header.Write(&b)
		asked = append(asked, r.Method+" "+r.URL.String()+"\n"+b.String())
		w.WriteHeader(code)
		fmt.Fprintf(w, "%s:3\r\n%s:42\r\n%s:0\r\n", strings.Repeat("0", 35), sum(known)[5:], sum(padded)[5:])
	}))
	defer h.Close()
	a.Cfg.Accounts.LeakedPasswords = h.URL + "/"
	fails(t, a.CheckPassword(ctx, known, "ada"), 422, "leaked")
	ok(t, a.CheckPassword(ctx, padded, "ada"))
	ok(t, a.CheckPassword(ctx, fine, "ada"))
	for i, p := range []string{known, padded, fine} {
		q := asked[i]
		if !strings.HasPrefix(q, "GET /range/"+sum(p)[:5]+"\n") || !strings.Contains(q, "Add-Padding: true") {
			t.Errorf("it asked %q", q)
		}
		if up := strings.ToUpper(q); strings.Contains(up, sum(p)[:7]) || strings.Contains(up, sum(p)[5:20]) || strings.Contains(q, "boat") {
			t.Errorf("more than five digits went out: %q", q)
		}
	}
	// The easy ones are known without asking.
	fails(t, a.CheckPassword(ctx, "Password123", "ada"), 422, "easy to guess")
	if len(asked) != 3 {
		t.Errorf("it asked %d times", len(asked))
	}
	code = 503
	ok(t, a.CheckPassword(ctx, known, "ada"))
	h.Close()
	ok(t, a.CheckPassword(ctx, known, "ada"))
	if _, err := a.CreateUser(ctx, NewUser{Login: "ada", Email: "ada@example.com", Password: known}); err != nil {
		t.Errorf("without the service nobody can join: %v", err)
	}
}

// Nothing in the database lets anybody in by itself.
func TestHiddenCodes(t *testing.T) {
	a := newService(t)
	a.Cfg.Mail.Host = "mail.invalid"
	var mu sync.Mutex
	var sent []*Mail
	a.Mailer = func(_ context.Context, m *Mail) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, m)
		return nil
	}
	_, root := user(t, a, "root")
	link := func(to, what string) string { // sends what waits, and reads the last mail
		t.Helper()
		for _, p := range must1(a.DB.Strs(root, "SELECT payload FROM queue WHERE kind='mail'"))(t) {
			for _, x := range []string{to, "http", "forge.test", what} {
				if strings.Contains(p, x) {
					t.Errorf("a waiting mail shows %q: %.120s", x, p)
				}
			}
		}
		for _, x := range must1(db.Many[Task](root, a.DB, "WHERE t.kind='mail' ORDER BY t.id"))(t) {
			ok(t, a.mailTask(root, x))
			must1(a.DB.Exec(root, "DELETE FROM queue WHERE id=?", x.ID))(t)
		}
		m := sent[len(sent)-1]
		_, code, found := strings.Cut(m.Letter.URL, what)
		if m.To != to || !found {
			t.Fatalf("the last mail goes to %s with %s", m.To, m.Letter.URL)
		}
		for _, q := range []string{"SELECT token FROM emails", "SELECT code FROM invites", "SELECT sealed FROM invites", "SELECT k FROM kv", "SELECT v FROM kv"} {
			if slices.Contains(must1(a.DB.Strs(root, q))(t), code) {
				t.Errorf("%s has the code", q)
			}
		}
		return code
	}

	ada, ctx := user(t, a, "ada")
	first := link("ada@example.com", "/account/verify/")
	ok(t, a.VerifyAgain(ctx, ada, "ada@example.com"))
	second := link("ada@example.com", "/account/verify/")
	_, err := a.VerifyEmail(ctx, first)
	fails(t, err, 404, "newer")
	if a.UserByEmail(ctx, "ada@example.com") != nil {
		t.Error("the address counts before it is confirmed")
	}
	must1(a.VerifyEmail(ctx, second))(t)
	fails(t, a.VerifyAgain(ctx, ada, "ada@example.com"), 422, "already")
	if a.UserByEmail(ctx, "ada@example.com") == nil {
		t.Error("the address isn't confirmed")
	}

	x := must1(a.InviteUser(root, "bo@example.com", nil, ""))(t)
	code, _, _ := strings.Cut(link("bo@example.com", "/invite/"), "?")
	if a.InviteLink(x) != "http://forge.test/invite/"+code {
		t.Errorf("the page for administrators shows %s", a.InviteLink(x))
	}
	a.Cfg.Accounts.Registration = "invite"
	_, err = a.Join(context.Background(), NewUser{Login: "bo", Email: "bo@example.com", Password: "a small boat"}, x.Code)
	fails(t, err, 404, "") // what is in the database is no invitation
	must1(a.Join(context.Background(), NewUser{Login: "bo", Email: "bo@example.com", Password: "a small boat"}, code))(t)

	ok(t, a.StartReset(ctx, "ada@example.com"))
	code = link("ada@example.com", "/password/reset/")
	other, err := a.ResetLink(root, ada)
	ok(t, err)
	_, err = a.FinishReset(ctx, code, "Password123")
	fails(t, err, 422, "easy") // and the link is still good
	must1(a.FinishReset(ctx, code, "a boat of my own"))(t)
	_, err = a.FinishReset(ctx, code, "another boat of my own")
	fails(t, err, 404, "")
	if a.ResetUser(ctx, strings.TrimPrefix(other, "http://forge.test/password/reset/")) != nil {
		t.Error("another link still works after the password was changed")
	}

	// What older versions left behind works, but not in the open.
	oldLink, oldInvite := RandToken(32), RandToken(24)
	must1(a.DB.Exec(root, "UPDATE emails SET verified=0, token=? WHERE user_id=?", oldLink, ada.ID))(t)
	must1(a.DB.Exec(root, "INSERT INTO invites (code,email,role,inviter_id,created_at) VALUES (?,'','',1,1)", oldInvite))(t)
	for range 2 { // each start does it
		ok(t, a.seed(root))
	}
	if a.DB.Has(root, "SELECT 1 FROM emails WHERE token=?", oldLink) || a.DB.Has(root, "SELECT 1 FROM invites WHERE code=? OR sealed=?", oldInvite, oldInvite) {
		t.Error("old codes are still readable")
	}
	must1(a.VerifyEmail(root, oldLink))(t)
	if y := must1(a.Invitation(root, oldInvite))(t); a.InviteLink(y) != "http://forge.test/invite/"+oldInvite {
		t.Errorf("the old invitation leads to %s", a.InviteLink(y))
	}
	b, _ := json.Marshal(&Mail{To: "old@example.com", Subject: "Old", Text: "still here"})
	ok(t, a.mailTask(root, &Task{Payload: string(b)}))
	if m := sent[len(sent)-1]; m.To != "old@example.com" || m.Text != "still here" {
		t.Errorf("a mail from before the update: %+v", m)
	}
}

// Guesses at the same moment count one by one, and right ones don't count.
func TestSignInLimit(t *testing.T) {
	a := newService(t)
	user(t, a, "ada")
	from := func(ip string) context.Context { return With(context.Background(), &Viewer{IP: ip}) }
	var wrong, stopped atomic.Int64
	var wg sync.WaitGroup
	for range 80 {
		wg.Go(func() {
			switch _, err := a.SignIn(from("192.0.2.1"), "ada", "nope"); StatusOf(err) {
			case 401:
				wrong.Add(1)
			case 429:
				stopped.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if wrong.Load() != 20 || stopped.Load() != 60 {
		t.Errorf("%d guesses were looked at and %d refused", wrong.Load(), stopped.Load())
	}
	_, err := a.SignIn(from("192.0.2.2"), "ada", "correct horse battery")
	fails(t, err, 429, "Too many")

	// More tries don't make the wait longer, and afterwards it works again.
	end := must1(a.DB.Int(context.Background(), "SELECT expires_at FROM kv WHERE k='tries:login:ada'"))(t)
	a.SignIn(from("192.0.2.2"), "ada", "nope")
	if n := must1(a.DB.Int(context.Background(), "SELECT expires_at FROM kv WHERE k='tries:login:ada'"))(t); n != end || n > db.Now()+15*60 {
		t.Errorf("the wait went from %d to %d", end, n)
	}
	must1(a.DB.Exec(context.Background(), "UPDATE kv SET expires_at=1 WHERE k LIKE 'tries:%'"))(t)
	must1(a.SignIn(from("192.0.2.2"), "ada", "correct horse battery"))(t)

	user(t, a, "bo")
	for i := range 110 { // an office behind one address
		if _, err := a.SignIn(from("192.0.2.3"), []string{"ada", "bo"}[i%2], "correct horse battery"); err != nil {
			t.Fatalf("sign-in %d: %v", i, err)
		}
		if i == 20 && testing.Short() {
			break
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	a := newService(t)
	u, ctx := user(t, a, "ada")
	secret := NewTOTP()
	_, err := a.NewRecoveryCodes(ctx, u)
	fails(t, err, 422, "second step")
	fails(t, a.CheckCode(ctx, u, ""), 401, "")
	codes := must1(a.EnableTOTP(ctx, u, secret, " "+TOTPCode(secret, time.Now())+" "))(t)
	fails(t, a.CheckCode(ctx, u, TOTPCode(secret, time.Now())), 401, "used already") // the one it was turned on with
	_, err = a.EnableTOTP(ctx, u, NewTOTP(), "000000")
	fails(t, err, 422, "on already")
	if len(codes) != 10 || len(strings.ReplaceAll(codes[0], "-", "")) != 16 {
		t.Fatalf("codes: %q", codes)
	}
	fresh := func() *User { return must1(db.ByID[User](ctx, a.DB, u.ID))(t) }
	ok(t, a.CheckCode(ctx, fresh(), strings.ToUpper(strings.ReplaceAll(codes[0], "-", " "))))
	fails(t, a.CheckCode(ctx, fresh(), codes[0]), 401, "")

	// Two people with the same code: one gets in.
	var in atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		x := fresh()
		wg.Go(func() {
			if a.CheckCode(ctx, x, codes[1]) == nil {
				in.Add(1)
			}
		})
	}
	wg.Wait()
	if in.Load() != 1 {
		t.Errorf("one code let %d in", in.Load())
	}
	if n := len(fresh().Recovery.V); n != 8 {
		t.Errorf("%d codes are left", n)
	}

	// Those of older versions are shorter, and have their dash in the hash.
	must1(a.DB.Exec(ctx, "DELETE FROM kv WHERE k LIKE 'tries:%'"))(t)
	must1(a.DB.Exec(ctx, "UPDATE users SET recovery=? WHERE id=?", Strings{V: []string{HashToken("0a1b2-c3d4e"), HashToken("11111-22222")}}, u.ID))(t)
	ok(t, a.CheckCode(ctx, fresh(), "0a1b2-c3d4e"))
	ok(t, a.CheckCode(ctx, fresh(), "1111122222"))
	fails(t, a.CheckCode(ctx, fresh(), "0a1b2-c3d4e"), 401, "")
	for range 9 {
		a.CheckCode(ctx, fresh(), "nope")
	}
	fails(t, a.CheckCode(ctx, fresh(), "nope"), 429, "Too many")
}

// A password that was stored with other costs is stored anew at the next
// sign-in.
func TestRehash(t *testing.T) {
	a := newService(t)
	u, ctx := user(t, a, "ada")
	salt := []byte("0123456789abcdef")
	old := "argon2id$1$8192$1$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(argon2.IDKey([]byte("correct horse battery"), salt, 1, 8192, 1, 32))
	must1(a.DB.Exec(ctx, "UPDATE users SET password=? WHERE id=?", old, u.ID))(t)
	hash := func() string { return must1(a.DB.Str(ctx, "SELECT password FROM users WHERE id=?", u.ID))(t) }
	a.SignIn(ctx, "ada", "nope")
	if hash() != old {
		t.Error("a wrong password changed it")
	}
	must1(a.SignIn(ctx, "ada", "correct horse battery"))(t)
	now := hash()
	if !strings.HasPrefix(now, "argon2id$3$32768$1$") {
		t.Errorf("it is stored as %.24s", now)
	}
	must1(a.SignIn(ctx, "ada", "correct horse battery"))(t)
	if hash() != now {
		t.Error("it is stored anew each time")
	}
}

func TestSSHKeys(t *testing.T) {
	a := newService(t)
	_, root := user(t, a, "root")
	ada, ctx := user(t, a, "ada")
	bo, bctx := user(t, a, "bo")
	r := must1(a.CreateRepo(ctx, ada, NewRepo{Name: "demo"}))(t)
	one, two := newKey(t), newKey(t)
	add := func(ctx context.Context, u *User, use, key string) error {
		return a.AddSSHKey(ctx, &SSHKey{UserID: u.ID, Use: use, Title: "Boat", PublicKey: key})
	}
	ok(t, add(ctx, ada, "auth", one))
	ok(t, add(ctx, ada, "signing", one))
	for use, n := range map[string]int{"": 2, "auth": 1, "signing": 1} {
		if l := must1(a.SSHKeys(ctx, ada.ID, use))(t); len(l) != n {
			t.Errorf("%d keys for %q, want %d", len(l), use, n)
		}
	}
	taken := func(err error) *KeyTaken {
		t.Helper()
		fails(t, err, 422, "key is already in use") // the words that gh looks for
		var k *KeyTaken
		if !errors.As(err, &k) {
			t.Fatalf("%T", err)
		}
		return k
	}
	if k := taken(add(ctx, ada, "auth", one)); k.Own == nil || k.Own.Title != "Boat" {
		t.Errorf("their own key: %+v", k)
	}
	if k := taken(add(bctx, bo, "auth", one)); k.Own != nil || k.Repo != nil || k.By != nil {
		t.Errorf("it tells who has it: %+v", k)
	}
	if k := taken(add(root, bo, "auth", one)); k.By == nil || k.By.ID != ada.ID {
		t.Errorf("an administrator isn't told who has it: %+v", k)
	}
	ok(t, a.AddSSHKey(ctx, &SSHKey{RepoID: r.ID, Use: "deploy", PublicKey: two}))
	if k := taken(add(ctx, ada, "auth", two)); k.Repo == nil || k.Repo.ID != r.ID {
		t.Errorf("a deploy key of their own: %+v", k)
	}
	if k := taken(add(bctx, bo, "auth", two)); k.Own != nil || k.Repo != nil {
		t.Errorf("it tells which repository has it: %+v", k)
	}

	// Somebody was taken out of the database by hand.
	must1(a.DB.Exec(root, "DELETE FROM users WHERE id=?", ada.ID))(t)
	ok(t, add(bctx, bo, "auth", one))
	ok(t, add(bctx, bo, "signing", newKey(t)))
	if l := must1(a.SSHKeys(ctx, ada.ID, ""))(t); len(l) != 0 {
		t.Errorf("%d keys of nobody hold others back", len(l))
	}
	_, _, err := ParseSSHKey(one[:40])
	fails(t, err, 422, "damaged")
	_, _, err = ParseSSHKey("ssh-foo AAAAB3NzaC1mb28=")
	fails(t, err, 422, "aren't supported")
}

func TestScopes(t *testing.T) {
	for in, want := range map[string]string{
		"":                               "",
		"repo,repo:status public_repo":   "repo",
		"repo:status public_repo":        "repo:status public_repo",
		"user, gist, user:email":         "user gist",
		"read:org write:org admin:org":   "admin:org",
		"read:org write:org":             "write:org",
		"gist gist nonsense workflow":    "gist workflow",
		"read:packages delete:packages":  "read:packages delete:packages",
		"manage_runners:org,admin:org":   "admin:org",
		"write:gpg_key read:public_key ": "write:gpg_key read:public_key",
	} {
		if s := strings.Join(CleanScopes(in), " "); s != want {
			t.Errorf("%q became %q, want %q", in, s, want)
		}
	}
	for _, s := range AllScopes { // the short list still covers all that was asked for
		for _, x := range Included(s) {
			if !scopesCover(CleanScopes(s+" "+x), x) || !slices.Contains(AllScopes, x) {
				t.Errorf("%s doesn't cover %s", s, x)
			}
		}
	}
}
