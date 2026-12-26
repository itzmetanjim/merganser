package core

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
)

// reserved names are paths of the site itself, so nobody can own them.
var reserved = strings.Fields(`about account admin api apps archive assets avatars blog code collections contact copilot customer-stories dashboard
developer discover discussions docs events explore features federation files followers following forks gist gists graphql healthz help home hooks
inbox integrations invitations issues join journal labels login logout marketplace me members merge-queue milestones mirrors network new nodeinfo
notifications oauth open-source org organizations orgs packages pages passkeys password privacy projects pulls raw recover register remote repositories
readme releases search security session sessions settings setup signup snippets sponsors stars static status support team teams terms topics
trending uploads user users v2 watching well-known wiki workflows`)

var reLogin = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9]|-(?:[A-Za-z0-9])){0,38}$`)

// CheckLogin says whether a name can belong to a new account.
func (a *Service) CheckLogin(ctx context.Context, login string) error {
	if !reLogin.MatchString(login) {
		return Invalid("User", "login", "invalid", "A name has letters, digits and single hyphens, doesn't start or end with a hyphen, and is at most 39 characters long.")
	}
	l := lower(login)
	if slices.Contains(reserved, l) || slices.Contains(a.Cfg.Accounts.ReservedNames, l) {
		return Invalid("User", "login", "reserved", "The name %s is reserved.", login)
	}
	if a.DB.Has(ctx, "SELECT 1 FROM users WHERE lower_login=?", l) {
		return Invalid("User", "login", "already_exists", "The name %s is taken.", login)
	}
	return nil
}

// Ghost stands in for deleted accounts.
var Ghost = &User{ID: 0, Login: "ghost", Lower: "ghost", Kind: KindUser, Name: "Deleted user", Status: "active"}

type cachedUser struct {
	u  *User
	at time.Time
}

// UserByID loads an account. A missing one is the ghost.
func (a *Service) UserByID(ctx context.Context, id int64) *User {
	if id == 0 {
		return Ghost
	}
	if c, ok := a.users.Load(id); ok && time.Since(c.(cachedUser).at) < 10*time.Second {
		return c.(cachedUser).u
	}
	u, err := db.ByID[User](ctx, a.DB, id)
	if err != nil {
		return Ghost
	}
	a.users.Store(id, cachedUser{u, time.Now()})
	return u
}

// SaveUser writes an account.
func (a *Service) SaveUser(ctx context.Context, u *User, cols ...string) error {
	u.UpdatedAt = db.Now()
	if len(cols) > 0 {
		cols = append(cols, "updated_at")
	}
	err := db.Save(ctx, a.DB, u, cols...)
	a.users.Delete(u.ID)
	db.After(ctx, func() { a.users.Delete(u.ID) })
	return err
}

// UserByLogin finds an account by name. Old names of organisations and people
// lead to the new account.
func (a *Service) UserByLogin(ctx context.Context, login string) (*User, error) {
	u, err := db.One[User](ctx, a.DB, "WHERE t.lower_login=?", lower(login))
	if err == db.ErrNotFound {
		if ids, _ := db.Vals[int64](ctx, a.DB, "SELECT target_id FROM redirects WHERE kind='user' AND name=?", lower(login)); len(ids) > 0 {
			u, err = db.ByID[User](ctx, a.DB, ids[0])
		}
	}
	return u, notFound(err)
}

// UsersByLogin finds several accounts and skips unknown names.
func (a *Service) UsersByLogin(ctx context.Context, logins []string) ([]*User, error) {
	low := make([]string, len(logins))
	for i, l := range logins {
		low[i] = lower(l)
	}
	return db.Many[User](ctx, a.DB, "WHERE t.lower_login IN (?)", low)
}

// UserByEmail finds the person who proved that an address is theirs.
func (a *Service) UserByEmail(ctx context.Context, email string) *User {
	email = lower(strings.TrimSpace(email))
	if email == "" {
		return nil
	}
	// ID+login@users.noreply.HOST and login@users.noreply.HOST
	if local, ok := strings.CutSuffix(email, "@users.noreply."+a.Cfg.Hostname()); ok {
		_, login, has := strings.Cut(local, "+")
		if !has {
			login = local
		}
		if u, err := db.One[User](ctx, a.DB, "WHERE t.lower_login=?", login); err == nil {
			return u
		}
		return nil
	}
	ids, _ := db.Vals[int64](ctx, a.DB, "SELECT user_id FROM emails WHERE lower_email=? AND verified=1", email)
	if len(ids) == 0 {
		return nil
	}
	return a.UserByID(ctx, ids[0])
}

// Noreply is an address that identifies a person without revealing theirs.
func (a *Service) Noreply(u *User) string {
	return fmt.Sprintf("%d+%s@users.noreply.%s", u.ID, u.Login, a.Cfg.Hostname())
}

// CommitPerson is the name and address for commits made on the web.
func (a *Service) CommitPerson(u *User) git.Person {
	e := u.Email
	if u.Prefs.V.KeepEmailPrivate || e == "" {
		e = a.Noreply(u)
	}
	return git.Person{Name: u.Display(), Email: e, When: db.Time()}
}

// WebCommitter is the committer of commits that the server signs.
func (a *Service) WebCommitter() git.Person {
	return git.Person{Name: a.Cfg.Instance.Name, Email: "noreply@" + a.Cfg.Hostname(), When: db.Time()}
}

// NewUser is a request for an account.
type NewUser struct {
	Login, Name, Email, Password string
	Admin                        bool
	Verified                     bool   // the address is known to be right
	Status                       string // defaults to active
}

// CreateUser makes an account for a person. The first one runs the instance.
func (a *Service) CreateUser(ctx context.Context, n NewUser) (*User, error) {
	if err := a.CheckLogin(ctx, n.Login); err != nil {
		return nil, err
	}
	m, err := mail.ParseAddress(n.Email)
	if err != nil || m.Address != strings.TrimSpace(n.Email) {
		return nil, Invalid("User", "email", "invalid", "That isn't an email address.")
	}
	n.Email = m.Address
	if a.DB.Has(ctx, "SELECT 1 FROM emails WHERE lower_email=?", lower(n.Email)) {
		return nil, Invalid("User", "email", "already_exists", "That email address is already in use.")
	}
	hash := ""
	if n.Password != "" {
		if err := CheckPassword(n.Password, n.Login); err != nil {
			return nil, err
		}
		hash = a.HashPassword(n.Password)
	}
	if n.Status == "" {
		n.Status = "active"
	}
	u := &User{Login: n.Login, Lower: lower(n.Login), Kind: KindUser, Name: n.Name, Email: n.Email, Password: hash, Admin: n.Admin, Status: n.Status, CreatedAt: db.Now(), UpdatedAt: db.Now()}
	err = a.DB.Tx(ctx, func(ctx context.Context) error {
		if !a.DB.Has(ctx, "SELECT 1 FROM users WHERE kind='user' AND host=''") {
			u.Admin, u.Status, n.Verified = true, "active", true
		}
		if err := db.Insert(ctx, a.DB, u); err != nil {
			return err
		}
		e := &Email{UserID: u.ID, Email: n.Email, Lower: lower(n.Email), Main: true, Verified: n.Verified || a.Cfg.Mail.Host == "", Token: RandToken(32)}
		if err := db.Insert(ctx, a.DB, e); err != nil {
			return err
		}
		if !e.Verified {
			return a.sendVerify(ctx, u, e)
		}
		return nil
	})
	return u, err
}

func (a *Service) sendVerify(ctx context.Context, u *User, e *Email) error {
	return a.SendMail(ctx, &Mail{To: e.Email, Subject: "Confirm your email address", Text: fmt.Sprintf("Hello %s,\n\nplease confirm that this address is yours:\n\n%s/account/verify/%s\n\nIf you didn't ask for this, you can ignore it.\n", u.Display(), a.Cfg.Instance.URL, e.Token)})
}

// VerifyEmail confirms an address by the code that was sent to it.
func (a *Service) VerifyEmail(ctx context.Context, token string) error {
	if token == "" {
		return ErrNotFound
	}
	n, err := a.DB.Exec(ctx, "UPDATE emails SET verified=1, token='' WHERE token=?", token)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// AddEmail adds an address to an account.
func (a *Service) AddEmail(ctx context.Context, u *User, email string) (*Email, error) {
	m, err := mail.ParseAddress(email)
	if err != nil {
		return nil, Invalid("UserEmail", "email", "invalid", "That isn't an email address.")
	}
	if a.DB.Has(ctx, "SELECT 1 FROM emails WHERE lower_email=?", lower(m.Address)) {
		return nil, Invalid("UserEmail", "email", "already_exists", "That email address is already in use.")
	}
	e := &Email{UserID: u.ID, Email: m.Address, Lower: lower(m.Address), Verified: a.Cfg.Mail.Host == "", Token: RandToken(32)}
	if err := db.Insert(ctx, a.DB, e); err != nil {
		return nil, err
	}
	if !e.Verified {
		err = a.sendVerify(ctx, u, e)
	}
	return e, err
}

// RemoveEmail removes an address, but never the main one.
func (a *Service) RemoveEmail(ctx context.Context, u *User, email string) error {
	e, err := db.One[Email](ctx, a.DB, "WHERE t.user_id=? AND t.lower_email=?", u.ID, lower(email))
	if err != nil {
		return notFound(err)
	}
	if e.Main {
		return Invalid("UserEmail", "email", "custom", "Choose another main address first.")
	}
	_, err = a.DB.Exec(ctx, "DELETE FROM emails WHERE id=?", e.ID)
	return err
}

// SetMainEmail picks the address for mail and commits.
func (a *Service) SetMainEmail(ctx context.Context, u *User, email string) error {
	e, err := db.One[Email](ctx, a.DB, "WHERE t.user_id=? AND t.lower_email=? AND t.verified=1", u.ID, lower(email))
	if err != nil {
		return notFound(err)
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		a.DB.Exec(ctx, "UPDATE emails SET main=0 WHERE user_id=?", u.ID)
		a.DB.Exec(ctx, "UPDATE emails SET main=1 WHERE id=?", e.ID)
		u.Email = e.Email
		return a.SaveUser(ctx, u, "email")
	})
}

// Emails lists the addresses of a user, main one first.
func (a *Service) Emails(ctx context.Context, id int64) ([]*Email, error) {
	return db.Many[Email](ctx, a.DB, "WHERE t.user_id=? ORDER BY t.main DESC, t.id", id)
}

// CheckPassword refuses passwords that are easy to guess.
func CheckPassword(p, login string) error {
	if len(p) < 8 {
		return Invalid("User", "password", "too_short", "A password needs at least 8 characters.")
	}
	if len(p) > 1000 {
		return Invalid("User", "password", "too_long", "That password is too long.")
	}
	l := lower(p)
	if strings.Contains(l, lower(login)) && len(p) < 16 || strings.Count(p, p[:1]) == len(p) || slices.Contains([]string{"password", "12345678", "123456789", "qwertyuiop", "password1", "11111111", "iloveyou", "letmein1"}, l) {
		return Invalid("User", "password", "weak", "That password is too easy to guess.")
	}
	return nil
}

// HashPassword makes the stored form of a password.
func (a *Service) HashPassword(p string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	a.passSem <- struct{}{}
	defer func() { <-a.passSem }()
	k := argon2.IDKey([]byte(p), salt, 3, 32*1024, 1, 32)
	return "argon2id$3$32768$1$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(k)
}

// PasswordOK compares a password with its stored form.
func (a *Service) PasswordOK(hash, p string) bool {
	f := strings.Split(hash, "$")
	if len(f) != 6 || f[0] != "argon2id" {
		// Take as long as a real check, so that timing doesn't tell
		// whether the account exists.
		a.HashPassword(p)
		return false
	}
	var t, m uint32
	var par uint8
	fmt.Sscan(f[1], &t)
	fmt.Sscan(f[2], &m)
	fmt.Sscan(f[3], &par)
	salt, _ := base64.RawStdEncoding.DecodeString(f[4])
	want, _ := base64.RawStdEncoding.DecodeString(f[5])
	a.passSem <- struct{}{}
	defer func() { <-a.passSem }()
	got := argon2.IDKey([]byte(p), salt, t, m, par, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// tooMany limits guesses per name.
func (a *Service) tooMany(ctx context.Context, what string, limit int) bool {
	k := "tries:" + what
	var n int
	fmt.Sscan(a.Get(ctx, k), &n)
	if n >= limit {
		return true
	}
	a.Set(ctx, k, fmt.Sprint(n+1), 15*time.Minute)
	return false
}

// SignIn checks a name or address with a password. The caller still has to ask
// for a second factor when the account has one.
func (a *Service) SignIn(ctx context.Context, who, password string) (*User, error) {
	who = strings.TrimSpace(who)
	wrong := Bad(401, "Wrong name or password.")
	if a.tooMany(ctx, "login:"+lower(who), 20) || a.tooMany(ctx, "login-ip:"+From(ctx).IP, 100) {
		return nil, Bad(429, "Too many attempts. Try again in 15 minutes.")
	}
	var u *User
	if strings.Contains(who, "@") {
		u = a.UserByEmail(ctx, who)
	} else {
		u, _ = db.One[User](ctx, a.DB, "WHERE t.lower_login=?", lower(who))
	}
	if u == nil || u.Kind != KindUser || u.Remote() {
		a.PasswordOK("", password)
		return nil, wrong
	}
	if !a.PasswordOK(u.Password, password) {
		return nil, wrong
	}
	a.DB.Exec(ctx, "DELETE FROM kv WHERE k=?", "tries:login:"+lower(who))
	return u, a.mayEnter(u)
}

func (a *Service) mayEnter(u *User) error {
	switch u.Status {
	case "suspended":
		return Forbid("This account is suspended.")
	case "pending":
		return Forbid("This account is waiting for an administrator to approve it.")
	}
	return nil
}

// NewSession signs a browser in and gives the cookie value.
func (a *Service) NewSession(ctx context.Context, u *User, agent, ip string) (string, *Session, error) {
	if err := a.mayEnter(u); err != nil {
		return "", nil, err
	}
	tok := RandToken(40)
	if len(agent) > 300 {
		agent = agent[:300]
	}
	s := &Session{Hash: HashToken(tok), UserID: u.ID, CSRF: RandToken(32), Agent: agent, IP: ip, SudoAt: db.Now(), CreatedAt: db.Now(), SeenAt: db.Now(), ExpiresAt: time.Now().Add(a.Cfg.SessionLife()).Unix()}
	return tok, s, db.Insert(ctx, a.DB, s)
}

// SessionUser finds who a cookie belongs to.
func (a *Service) SessionUser(ctx context.Context, tok string) (*User, *Session, error) {
	s, err := db.One[Session](ctx, a.DB, "WHERE t.hash=? AND t.expires_at>?", HashToken(tok), db.Now())
	if err != nil {
		return nil, nil, err
	}
	u, err := db.ByID[User](ctx, a.DB, s.UserID)
	if err != nil {
		return nil, nil, err
	}
	if err := a.mayEnter(u); err != nil {
		return nil, nil, err
	}
	if now := db.Now(); now-s.SeenAt > 300 {
		a.DB.Exec(ctx, "UPDATE sessions SET seen_at=?, expires_at=? WHERE id=?", now, time.Now().Add(a.Cfg.SessionLife()).Unix(), s.ID)
		a.DB.Exec(ctx, "UPDATE users SET seen_at=? WHERE id=?", now, u.ID)
	}
	return u, s, nil
}

// Time-based one-time codes, RFC 6238.

// NewTOTP makes a secret for an authenticator app.
func NewTOTP() string {
	b := make([]byte, 20)
	rand.Read(b)
	return base32.StdEncoding.EncodeToString(b)
}

// TOTPURL is what the QR code holds.
func (a *Service) TOTPURL(u *User, secret string) string {
	n := a.Cfg.Instance.Name
	return "otpauth://totp/" + url.PathEscape(n+":"+u.Login) + "?" + url.Values{"secret": {secret}, "issuer": {n}}.Encode()
}

// TOTPCode computes the code for a moment.
func TOTPCode(secret string, at time.Time) string {
	k, err := base32.StdEncoding.DecodeString(secret)
	if err != nil {
		return ""
	}
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(at.Unix()/30))
	h := hmac.New(sha1.New, k)
	h.Write(c[:])
	s := h.Sum(nil)
	o := s[19] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(s[o:])&0x7fffffff)%1000000)
}

// CheckCode checks a one-time or recovery code. Each works once.
func (a *Service) CheckCode(ctx context.Context, u *User, code string) bool {
	code = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(code), " ", ""))
	if a.tooMany(ctx, fmt.Sprintf("code:%d", u.ID), 10) {
		return false
	}
	secret, err := a.Unseal(u.TOTP)
	if err == nil && secret != "" && len(code) == 6 {
		for d := -1; d <= 1; d++ {
			if hmac.Equal([]byte(TOTPCode(secret, time.Now().Add(time.Duration(d)*30*time.Second))), []byte(code)) {
				k := fmt.Sprintf("totp:%d:%s", u.ID, code)
				if a.Get(ctx, k) != "" {
					return false
				}
				a.Set(ctx, k, "used", 3*time.Minute)
				a.DB.Exec(ctx, "DELETE FROM kv WHERE k=?", fmt.Sprintf("tries:code:%d", u.ID))
				return true
			}
		}
	}
	h := HashToken(code)
	if i := slices.Index(u.Recovery.V, h); i >= 0 {
		u.Recovery.V = slices.Delete(slices.Clone(u.Recovery.V), i, i+1)
		return a.SaveUser(ctx, u, "recovery") == nil
	}
	return false
}

// EnableTOTP turns two-factor sign-in on and gives the recovery codes.
func (a *Service) EnableTOTP(ctx context.Context, u *User, secret, code string) ([]string, error) {
	ok := false
	for d := -1; d <= 1; d++ {
		ok = ok || TOTPCode(secret, time.Now().Add(time.Duration(d)*30*time.Second)) == strings.TrimSpace(code)
	}
	if !ok {
		return nil, Invalid("User", "code", "invalid", "That code doesn't match. Check the clock of your phone and try the next one.")
	}
	u.TOTP = a.Seal(secret)
	codes, err := a.NewRecoveryCodes(ctx, u)
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, 0, 0, "two_factor_authentication.enabled", nil)
	return codes, a.SaveUser(ctx, u, "totp")
}

// NewRecoveryCodes replaces the recovery codes.
func (a *Service) NewRecoveryCodes(ctx context.Context, u *User) ([]string, error) {
	var codes []string
	u.Recovery.V = nil
	for range 10 {
		c := RandHex(5)
		c = c[:5] + "-" + c[5:]
		codes = append(codes, c)
		u.Recovery.V = append(u.Recovery.V, HashToken(c))
	}
	return codes, a.SaveUser(ctx, u, "recovery")
}

// DisableTOTP turns two-factor sign-in off.
func (a *Service) DisableTOTP(ctx context.Context, u *User) error {
	u.TOTP, u.Recovery.V = "", nil
	a.Audit(ctx, 0, 0, "two_factor_authentication.disabled", nil)
	return a.SaveUser(ctx, u, "totp", "recovery")
}

// SetPassword changes a password and signs other browsers out.
func (a *Service) SetPassword(ctx context.Context, u *User, p string, keep int64) error {
	if err := CheckPassword(p, u.Login); err != nil {
		return err
	}
	u.Password = a.HashPassword(p)
	a.DB.Exec(ctx, "DELETE FROM sessions WHERE user_id=? AND id<>?", u.ID, keep)
	a.Audit(ctx, 0, 0, "user.change_password", nil)
	return a.SaveUser(ctx, u, "password")
}

// Tokens.

// tokenPrefix marks each kind, so that leaked ones can be recognised.
var tokenPrefix = map[string]string{TokenPersonal: "mgp_", TokenFine: "mgf_", TokenOAuth: "mgo_", TokenAppUser: "mgu_", TokenInstall: "mgi_", TokenJob: "mgj_", TokenRefresh: "mgr_"}

// MakeToken gives a new credential string with a checksum at the end.
func MakeToken(kind string) string {
	s := tokenPrefix[kind] + RandToken(30)
	c := crc32.ChecksumIEEE([]byte(s))
	var sum [6]byte
	for i := 5; i >= 0; i-- {
		sum[i] = base62[c%62]
		c /= 62
	}
	return s + string(sum[:])
}

// LooksLikeToken checks prefix and checksum without the database.
func LooksLikeToken(s string) bool {
	if len(s) != 40 || s[:2] != "mg" || s[3] != '_' {
		return false
	}
	c := crc32.ChecksumIEEE([]byte(s[:34]))
	for i := 39; i >= 34; i-- {
		if s[i] != base62[c%62] {
			return false
		}
		c /= 62
	}
	return true
}

// IssueToken stores a new credential and gives its secret, which can't be read
// again.
func (a *Service) IssueToken(ctx context.Context, t *Token) (string, error) {
	s := MakeToken(t.Kind)
	t.Hash, t.LastEight, t.CreatedAt = HashToken(s), s[len(s)-8:], db.Now()
	return s, db.Insert(ctx, a.DB, t)
}

// ViewerByToken finds who a credential belongs to.
func (a *Service) ViewerByToken(ctx context.Context, s string) (*Viewer, error) {
	bad := Bad(401, "Bad credentials")
	if !LooksLikeToken(s) {
		return nil, bad
	}
	t, err := db.One[Token](ctx, a.DB, "WHERE t.hash=?", HashToken(s))
	if err != nil || t.Kind == TokenRefresh || (t.ExpiresAt > 0 && t.ExpiresAt < db.Now()) {
		return nil, bad
	}
	v := &Viewer{Token: t}
	if t.UserID != 0 {
		u, err := db.ByID[User](ctx, a.DB, t.UserID)
		if err != nil || a.mayEnter(u) != nil {
			return nil, bad
		}
		v.User = u
	}
	if t.InstallationID != 0 {
		in, err := db.ByID[Installation](ctx, a.DB, t.InstallationID)
		if err != nil {
			return nil, bad
		}
		if in.SuspendedAt > 0 {
			return nil, Forbid("This installation has been suspended.")
		}
		v.Install = in
	}
	if t.AppID != 0 {
		v.App, _ = db.ByID[App](ctx, a.DB, t.AppID)
	}
	if now := db.Now(); now-t.UsedAt > 60 {
		a.DB.Exec(ctx, "UPDATE tokens SET used_at=? WHERE id=?", now, t.ID)
	}
	return v, nil
}

// DeleteUser removes a person. What they wrote stays, under the ghost.
func (a *Service) DeleteUser(ctx context.Context, u *User) error {
	repos, err := db.Many[Repo](ctx, a.DB, "WHERE t.owner_id=?", u.ID)
	if err != nil {
		return err
	}
	if ids, _ := db.Vals[int64](ctx, a.DB, `SELECT org_id FROM org_members m WHERE m.user_id=? AND m.role='admin' AND m.state='active'
		AND NOT EXISTS (SELECT 1 FROM org_members n WHERE n.org_id=m.org_id AND n.user_id<>m.user_id AND n.role='admin' AND n.state='active')`, u.ID); len(ids) > 0 {
		return Bad(422, "%s is the only owner of %s. Give it another owner or delete it first.", u.Login, a.UserByID(ctx, ids[0]).Login)
	}
	for _, r := range repos {
		if err := a.DeleteRepo(ctx, r); err != nil {
			return err
		}
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, t := range []string{"sessions", "tokens", "emails", "ssh_keys", "gpg_keys", "passkeys", "identities", "org_members", "team_members", "collaborators", "stars", "watches", "follows", "blocks", "notifications", "subscriptions", "issue_assignees", "review_requests", "grants", "replies"} {
			if _, err := a.DB.Exec(ctx, "DELETE FROM "+t+" WHERE user_id=?", u.ID); err != nil {
				return err
			}
		}
		a.DB.Exec(ctx, "DELETE FROM follows WHERE target_id=?", u.ID)
		a.Audit(ctx, 0, 0, "user.delete", map[string]any{"login": u.Login})
		_, err := a.DB.Exec(ctx, "DELETE FROM users WHERE id=?", u.ID)
		a.users.Delete(u.ID)
		return err
	})
}

// RenameUser changes a login and keeps the old one as a redirect.
func (a *Service) RenameUser(ctx context.Context, u *User, login string) error {
	if lower(login) != u.Lower {
		if err := a.CheckLogin(ctx, login); err != nil {
			return err
		}
		a.DB.Exec(ctx, "DELETE FROM redirects WHERE kind='user' AND name=?", lower(login))
		if _, err := a.DB.Exec(ctx, "INSERT INTO redirects (kind,name,target_id) VALUES ('user',?,?) ON CONFLICT (kind,name) DO UPDATE SET target_id=excluded.target_id", u.Lower, u.ID); err != nil {
			return err
		}
	}
	a.Audit(ctx, 0, 0, "user.rename", map[string]any{"from": u.Login, "to": login})
	u.Login, u.Lower = login, lower(login)
	return a.SaveUser(ctx, u, "login", "lower_login")
}

// Block stops a user from interacting with another account.
func (a *Service) Block(ctx context.Context, by, target int64, on bool) error {
	if !on {
		_, err := a.DB.Exec(ctx, "DELETE FROM blocks WHERE user_id=? AND target_id=?", by, target)
		return err
	}
	_, err := a.DB.Exec(ctx, "INSERT INTO blocks (user_id,target_id,created_at) VALUES (?,?,?) ON CONFLICT DO NOTHING", by, target, db.Now())
	a.DB.Exec(ctx, "DELETE FROM follows WHERE (user_id=? AND target_id=?) OR (user_id=? AND target_id=?)", by, target, target, by)
	return err
}

// Blocked reports whether owner has blocked id.
func (a *Service) Blocked(ctx context.Context, owner, id int64) bool {
	return id != 0 && a.DB.Has(ctx, "SELECT 1 FROM blocks WHERE user_id=? AND target_id=?", owner, id)
}

// Follow follows or unfollows a person.
func (a *Service) Follow(ctx context.Context, target *User, on bool) error {
	u, err := NeedScope(ctx, "user:follow", "followers", true)
	if err != nil {
		return err
	}
	if !on {
		_, err := a.DB.Exec(ctx, "DELETE FROM follows WHERE user_id=? AND target_id=?", u.ID, target.ID)
		a.Emit(ctx, &Event{Name: "follow", Action: "deleted", User: target, Sender: u, Quiet: true})
		return err
	}
	if u.ID == target.ID || a.Blocked(ctx, target.ID, u.ID) {
		return Bad(422, "You can't follow this account.")
	}
	_, err = a.DB.Exec(ctx, "INSERT INTO follows (user_id,target_id,created_at) VALUES (?,?,?) ON CONFLICT DO NOTHING", u.ID, target.ID, db.Now())
	a.Emit(ctx, &Event{Name: "follow", User: target, Sender: u, Quiet: true})
	return err
}
