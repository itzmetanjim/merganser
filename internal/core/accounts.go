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
	"encoding/json"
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
developer discover discussions docs events explore features federation files followers following forks ghost gist gists graphql healthz help home hooks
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
	if id <= 0 {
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
	for _, x := range []fit{{"name", u.Name, 255}, {"bio", u.Bio, 1000}, {"pronouns", u.Pronouns, 40}, {"company", u.Company, 255}, {"location", u.Location, 255}, {"website", u.Website, 1000}} {
		if !slices.Contains(cols, x.field) {
			continue
		}
		if x.field == "website" {
			x.field = "blog"
		}
		if err := fits("User", x); err != nil {
			return err
		}
	}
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

// AuthorPatterns finds the commits of somebody in a log: everything that an
// account signs with, or else the text as it is.
func (a *Service) AuthorPatterns(ctx context.Context, who string) []string {
	if who = strings.TrimSpace(who); who == "" {
		return nil
	}
	if name := strings.TrimPrefix(who, "@"); !strings.Contains(name, "@") {
		if u, err := a.UserByLogin(ctx, name); err == nil {
			return a.AuthorOf(ctx, u)
		}
	}
	return []string{who}
}

// AuthorOf lists what the commits of an account have as their address.
func (a *Service) AuthorOf(ctx context.Context, u *User) []string {
	host := "@users.noreply." + a.Cfg.Hostname() + ">"
	l := []string{"<" + u.Login + host, "+" + u.Login + host}
	if u.Email != "" && u.Kind != KindUser {
		l = append(l, "<"+u.Email+">")
	}
	ms, _ := a.Emails(ctx, u.ID)
	for _, m := range ms {
		if m.Verified {
			l = append(l, "<"+m.Email+">")
		}
	}
	return l
}

// Noreply is an address that identifies a person without revealing theirs.
func (a *Service) Noreply(u *User) string {
	return fmt.Sprintf("%d+%s@users.noreply.%s", u.ID, u.Login, a.Cfg.Hostname())
}

// CommitPerson is the name and address for commits made on the web.
func (a *Service) CommitPerson(ctx context.Context, u *User) git.Person {
	e := a.address(ctx, u)
	if u.Prefs.V.KeepEmailPrivate || e == "" || !a.DB.Has(ctx, "SELECT 1 FROM emails WHERE user_id=? AND lower_email=? AND verified=1", u.ID, lower(e)) {
		e = a.Noreply(u) // an address that nobody confirmed may be somebody else's, and leads to nobody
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
	Proof                        string // from the mail with the invitation, see provenInvite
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
	if err := fits("User", fit{"name", n.Name, 255}); err != nil {
		return nil, err
	}
	hash := ""
	if n.Password != "" {
		if err := a.CheckPassword(ctx, n.Password, n.Login); err != nil {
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
		e := &Email{UserID: u.ID, Email: n.Email, Lower: lower(n.Email), Main: true, Verified: n.Verified || a.Cfg.Mail.Host == ""}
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

// How passwords are stored: Argon2id with these costs. Raise them here, and
// each password is stored anew the next time its owner signs in.
const (
	hashTime   = 3
	hashMemory = 32 * 1024 // KiB
	hashLanes  = 1
)

var hashPrefix = fmt.Sprintf("argon2id$%d$%d$%d$", hashTime, hashMemory, hashLanes)

// HashPassword makes the stored form of a password.
func (a *Service) HashPassword(p string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	a.passSem <- struct{}{}
	defer func() { <-a.passSem }()
	k := argon2.IDKey([]byte(p), salt, hashTime, hashMemory, hashLanes, 32)
	return hashPrefix + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(k)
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

var errTries = &Err{Status: 429, Message: "Too many attempts. Try again in 15 minutes."}

// tooMany counts a guess and reports whether there were too many. It does both
// in one step, so that guesses at the same moment count as well. The time
// starts again with each guess that still counts, not with those above the
// limit.
func (a *Service) tooMany(ctx context.Context, what string, limit int) bool {
	now := db.Now()
	n, err := a.DB.Int(ctx, `INSERT INTO kv (k,v,expires_at) VALUES (?,'1',?) ON CONFLICT (k) DO UPDATE SET
		v=CASE WHEN kv.expires_at>? THEN CAST(CAST(kv.v AS BIGINT)+1 AS TEXT) ELSE '1' END,
		expires_at=CASE WHEN kv.expires_at>? AND CAST(kv.v AS BIGINT)>=? THEN kv.expires_at ELSE excluded.expires_at END
		RETURNING CAST(v AS BIGINT)`, "tries:"+what, now+15*60, now, now, limit)
	if err != nil {
		a.Log.Error("counting attempts", "error", err)
		return true
	}
	return n > int64(limit)
}

// forgive starts the count of guesses again after a right one.
func (a *Service) forgive(ctx context.Context, what string) {
	a.DB.Exec(ctx, "DELETE FROM kv WHERE k=?", "tries:"+what)
}

// once reports whether a thing happens for the first time within a while.
func (a *Service) once(ctx context.Context, k string, ttl time.Duration) bool {
	now := db.Now()
	n, err := a.DB.Exec(ctx, "INSERT INTO kv (k,v,expires_at) VALUES (?,'used',?) ON CONFLICT (k) DO UPDATE SET expires_at=excluded.expires_at WHERE kv.expires_at<=?", k, now+int64(ttl/time.Second), now)
	return err == nil && n == 1
}

// SignIn checks a name or address with a password. The caller still has to ask
// for a second factor when the account has one.
func (a *Service) SignIn(ctx context.Context, who, password string) (*User, error) {
	who = strings.TrimSpace(who)
	wrong := Bad(401, "Wrong name or password.")
	from := "login-ip:" + From(ctx).IP
	if a.tooMany(ctx, "login:"+lower(who), 20) || a.tooMany(ctx, from, 100) {
		return nil, errTries
	}
	var u *User
	if strings.Contains(who, "@") {
		if u = a.UserByEmail(ctx, who); u == nil {
			// One that isn't confirmed will do as well, as the password
			// decides.
			if ids, _ := db.Vals[int64](ctx, a.DB, "SELECT user_id FROM emails WHERE lower_email=?", lower(who)); len(ids) > 0 {
				u, _ = db.ByID[User](ctx, a.DB, ids[0])
			}
		}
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
	// Only wrong guesses count, or an office behind one address would lock
	// itself out.
	a.forgive(ctx, "login:"+lower(who))
	a.DB.Exec(ctx, "UPDATE kv SET v=CAST(CAST(v AS BIGINT)-1 AS TEXT) WHERE k=? AND CAST(v AS BIGINT)>0", "tries:"+from)
	if !strings.HasPrefix(u.Password, hashPrefix) {
		was := u.Password
		u.Password = a.HashPassword(password)
		a.DB.Exec(ctx, "UPDATE users SET password=? WHERE id=? AND password=?", u.Password, u.ID, was)
		a.users.Delete(u.ID)
	}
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
	if err := db.Insert(ctx, a.DB, s); err != nil {
		return "", nil, err
	}
	_, err := a.DB.Exec(ctx, "UPDATE users SET seen_at=? WHERE id=?", s.SeenAt, u.ID)
	return tok, s, err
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

// plainCode takes out what people and apps put into codes to read them more
// easily.
func plainCode(s string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "\u00a0", "", "\t", "", "-", "").Replace(strings.TrimSpace(s)))
}

// rightNow reports whether a code belongs to a secret at this moment, or half a
// minute earlier or later.
func rightNow(secret, code string) bool {
	ok := false
	for d := -1; d <= 1; d++ {
		c := TOTPCode(secret, time.Now().Add(time.Duration(d)*30*time.Second))
		ok = hmac.Equal([]byte(c), []byte(code)) && c != "" || ok
	}
	return ok
}

// CheckCode checks a one-time or recovery code. Each works once.
func (a *Service) CheckCode(ctx context.Context, u *User, code string) error {
	wrong := Bad(401, "That code is wrong or was used already.")
	tries := fmt.Sprintf("code:%d", u.ID)
	if a.tooMany(ctx, tries, 10) {
		return errTries
	}
	code = plainCode(code)
	secret, err := a.Unseal(u.TOTP)
	if err != nil || secret == "" {
		return wrong
	}
	if len(code) == 6 && rightNow(secret, code) {
		if !a.once(ctx, fmt.Sprintf("totp:%d:%s", u.ID, code), 3*time.Minute) {
			return wrong
		}
		a.forgive(ctx, tries)
		return nil
	}
	if a.useRecovery(ctx, u, code) {
		a.forgive(ctx, tries)
		return nil
	}
	return wrong
}

// useRecovery crosses out a recovery code. Of two people who use one at the
// same moment, only the first gets in.
func (a *Service) useRecovery(ctx context.Context, u *User, code string) bool {
	hash := HashToken(code)
	if len(code) == 10 {
		hash = HashToken(code[:5] + "-" + code[5:]) // how they looked before
	}
	was, err := a.DB.Str(ctx, "SELECT recovery FROM users WHERE id=?", u.ID)
	var l []string
	if err != nil || json.Unmarshal([]byte(was), &l) != nil {
		return false
	}
	i := slices.Index(l, hash)
	if i < 0 {
		return false
	}
	u.Recovery.V = slices.Delete(l, i, i+1)
	n, err := a.DB.Exec(ctx, "UPDATE users SET recovery=?, updated_at=? WHERE id=? AND recovery=?", u.Recovery, db.Now(), u.ID, was)
	a.users.Delete(u.ID)
	if err == nil && n == 1 {
		a.Audit(As(ctx, u), 0, 0, "two_factor_authentication.recovery_code_used", map[string]any{"left": len(u.Recovery.V)})
		return true
	}
	return false
}

// EnableTOTP turns two-factor sign-in on and gives the recovery codes.
func (a *Service) EnableTOTP(ctx context.Context, u *User, secret, code string) ([]string, error) {
	if err := a.Sure(ctx); err != nil {
		return nil, err
	}
	if u.TOTP != "" {
		return nil, Bad(422, "Two-factor authentication is on already.")
	}
	if code = plainCode(code); !rightNow(secret, code) {
		return nil, Invalid("User", "code", "invalid", "That code doesn't match. Check the clock of your phone and try the next one.")
	}
	a.once(ctx, fmt.Sprintf("totp:%d:%s", u.ID, code), 3*time.Minute)
	u.TOTP = a.Seal(secret)
	codes := u.newRecoveryCodes()
	if err := a.SaveUser(ctx, u, "totp", "recovery"); err != nil {
		return nil, err
	}
	a.Audit(ctx, 0, 0, "two_factor_authentication.enabled", nil)
	return codes, nil
}

// newRecoveryCodes makes ten codes of 80 random bits, and keeps their hashes.
func (u *User) newRecoveryCodes() []string {
	var codes []string
	u.Recovery.V = nil
	for range 10 {
		b := make([]byte, 10)
		rand.Read(b)
		c := strings.ToLower(base32.StdEncoding.EncodeToString(b))
		u.Recovery.V = append(u.Recovery.V, HashToken(c))
		codes = append(codes, c[:4]+"-"+c[4:8]+"-"+c[8:12]+"-"+c[12:])
	}
	return codes
}

// NewRecoveryCodes replaces the recovery codes.
func (a *Service) NewRecoveryCodes(ctx context.Context, u *User) ([]string, error) {
	if err := a.Sure(ctx); err != nil {
		return nil, err
	}
	if u.TOTP == "" {
		return nil, Bad(422, "Turn on two-factor authentication first.")
	}
	codes := u.newRecoveryCodes()
	a.Audit(ctx, 0, 0, "two_factor_authentication.recovery_codes_regenerated", nil)
	return codes, a.SaveUser(ctx, u, "recovery")
}

// DisableTOTP turns two-factor sign-in off.
func (a *Service) DisableTOTP(ctx context.Context, u *User) error {
	if err := a.Sure(ctx); err != nil {
		return err
	}
	u.TOTP, u.Recovery.V = "", nil
	a.Audit(ctx, 0, 0, "two_factor_authentication.disabled", nil)
	return a.SaveUser(ctx, u, "totp", "recovery")
}

// SetPassword changes a password and signs other browsers out. Links to choose
// a new one that are still on their way stop working.
func (a *Service) SetPassword(ctx context.Context, u *User, p string, keep int64) error {
	if err := a.CheckPassword(ctx, p, u.Login); err != nil {
		return err
	}
	u.Password = a.HashPassword(p)
	a.DB.Exec(ctx, "DELETE FROM sessions WHERE user_id=? AND id<>?", u.ID, keep)
	a.DB.Exec(ctx, "DELETE FROM kv WHERE k LIKE 'reset:%' AND v=?", fmt.Sprint(u.ID))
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
	if err := fits("Token", fit{"name", t.Name, 255}); err != nil {
		return "", err
	}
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
	if about := map[string]any{"from": u.Login, "to": login}; u.IsOrg() {
		a.Audit(ctx, u.ID, 0, "org.rename", about)
	} else {
		a.Audit(ctx, 0, 0, "user.rename", about)
	}
	u.Login, u.Lower = login, lower(login)
	return a.SaveUser(ctx, u, "login", "lower_login")
}

// Block stops a user from interacting with another account.
func (a *Service) Block(ctx context.Context, by, target int64, on bool) error {
	owner, who := a.UserByID(ctx, by), a.UserByID(ctx, target)
	if !on {
		n, err := a.DB.Exec(ctx, "DELETE FROM blocks WHERE user_id=? AND target_id=?", by, target)
		if n > 0 && owner.IsOrg() {
			a.Audit(ctx, by, 0, "org.unblock_user", map[string]any{"user": who.Login})
		}
		return err
	}
	if by == target {
		return Bad(422, "You can't block yourself.")
	}
	if owner.IsOrg() {
		if who.IsOrg() || a.IsMember(ctx, by, target) {
			return Bad(422, "%s can't be blocked while they belong to %s. Remove them from it first.", who.Login, owner.Login)
		}
		a.Audit(ctx, by, 0, "org.block_user", map[string]any{"user": who.Login})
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
