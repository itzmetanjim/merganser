package core

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
)

var reLatin = regexp.MustCompile(`[^a-z0-9_]+`)

// CreateApp registers an app for the viewer or one of their organisations.
func (a *Service) CreateApp(ctx context.Context, owner *User, x *App) error {
	if !a.Cfg.Components.Apps {
		return ErrNotFound
	}
	if err := a.NeedOwner(ctx, owner); err != nil {
		return err
	}
	if err := a.checkApp(ctx, x); err != nil {
		return err
	}
	x.OwnerID, x.CreatedAt, x.UpdatedAt = owner.ID, db.Now(), db.Now()
	x.ClientID = map[string]string{AppOAuth: "Ov", AppInstallable: "Iv"}[x.Kind] + RandToken(18)
	first := strings.Trim(reLatin.ReplaceAllString(Slug(x.Name), "-"), "-") // its account is called so
	if first == "" {
		first = "app"
	}
	if first == "ci" || strings.HasPrefix(first, "ai-") {
		first = "app-" + first // the server has accounts of its own with such names
	}
	x.Slug = first
	// The account of a deleted app stays with what it wrote, so nobody else gets it.
	for n := 2; a.DB.Has(ctx, "SELECT 1 FROM apps WHERE slug=?", x.Slug) || a.DB.Has(ctx, "SELECT 1 FROM users WHERE lower_login=?", x.Slug+"[bot]"); n++ {
		x.Slug = first + "-" + strconv.Itoa(n)
	}
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		if x.Kind == AppInstallable {
			bot := &User{Login: x.Slug + "[bot]", Lower: x.Slug + "[bot]", Kind: KindBot, Name: x.Name, Status: "active", CreatedAt: db.Now(), UpdatedAt: db.Now()}
			if err := db.Insert(ctx, a.DB, bot); err != nil {
				return err
			}
			x.BotID = bot.ID
		}
		return db.Insert(ctx, a.DB, x)
	})
}

func (a *Service) checkApp(ctx context.Context, x *App) error {
	if x.Name = strings.TrimSpace(x.Name); x.Name == "" {
		return Invalid("App", "name", "missing_field", "An app needs a name.")
	}
	if err := fits("App", fit{"name", x.Name, 100}, fit{"description", x.Desc, maxBody}); err != nil {
		return err
	}
	if x.Kind == AppOAuth && len(x.Callbacks.V) == 0 {
		return Invalid("App", "callback_urls", "missing_field", "An OAuth app needs a callback address.")
	}
	for _, c := range x.Callbacks.V {
		if u, err := url.Parse(c); err != nil || u.Scheme == "" || u.Scheme == "javascript" || u.Scheme == "data" {
			return Invalid("App", "callback_urls", "invalid", "%q isn't an address.", c)
		}
	}
	for k, v := range x.Permissions.V {
		if permLevel(v) < 0 || v == "" {
			return Invalid("App", "permissions", "invalid", "The permission %s must be read, write or admin.", k)
		}
	}
	return nil
}

// SaveApp stores changes to an app.
func (a *Service) SaveApp(ctx context.Context, x *App) error {
	if err := a.needApp(ctx, x); err != nil {
		return err
	}
	if err := a.checkApp(ctx, x); err != nil {
		return err
	}
	x.UpdatedAt = db.Now()
	if x.BotID != 0 {
		a.DB.Exec(ctx, "UPDATE users SET name=? WHERE id=?", x.Name, x.BotID)
		a.users.Delete(x.BotID)
	}
	return db.Save(ctx, a.DB, x)
}

func (a *Service) needApp(ctx context.Context, x *App) error {
	if x.Builtin {
		return ErrNotFound
	}
	return a.NeedOwner(ctx, a.UserByID(ctx, x.OwnerID))
}

// DeleteApp removes an app with everything it was given.
func (a *Service) DeleteApp(ctx context.Context, x *App) error {
	if err := a.needApp(ctx, x); err != nil {
		return err
	}
	return a.dropApp(ctx, x)
}

func (a *Service) dropApp(ctx context.Context, x *App) error {
	return a.DB.Tx(ctx, func(ctx context.Context) error {
		for _, q := range []string{"DELETE FROM tokens WHERE app_id=?", "DELETE FROM grants WHERE app_id=?", "DELETE FROM installation_repos WHERE installation_id IN (SELECT id FROM installations WHERE app_id=?)", "DELETE FROM installations WHERE app_id=?", "DELETE FROM hooks WHERE app_id=?", "DELETE FROM apps WHERE id=?"} {
			if _, err := a.DB.Exec(ctx, q, x.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// NewAppSecret makes a client secret. The old one stops working.
func (a *Service) NewAppSecret(ctx context.Context, x *App) (string, error) {
	if err := a.Sure(ctx); err != nil {
		return "", err
	}
	if err := a.needApp(ctx, x); err != nil {
		return "", err
	}
	s := RandHex(20)
	x.SecretHash, x.SecretTail = HashToken(s), s[len(s)-8:]
	return s, db.Save(ctx, a.DB, x, "secret_hash", "secret_tail")
}

// NewAppKey makes a key that an app signs its requests with, and gives the
// private half.
func (a *Service) NewAppKey(ctx context.Context, x *App) (string, error) {
	if err := a.Sure(ctx); err != nil {
		return "", err
	}
	if err := a.needApp(ctx, x); err != nil {
		return "", err
	}
	k, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return "", err
	}
	pub, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return "", err
	}
	if x.Keys.V == nil {
		x.Keys.V = map[string]AppKey{}
	}
	sum := sha256.Sum256(pub)
	x.Keys.V[base64.StdEncoding.EncodeToString(sum[:])] = AppKey{PEM: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})), At: db.Now()}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})), db.Save(ctx, a.DB, x, "keys")
}

// DropAppKey takes a key away. What it signed isn't believed any more.
func (a *Service) DropAppKey(ctx context.Context, x *App, print string) error {
	if err := a.needApp(ctx, x); err != nil {
		return err
	}
	if _, ok := x.Keys.V[print]; !ok {
		return ErrNotFound
	}
	delete(x.Keys.V, print)
	return db.Save(ctx, a.DB, x, "keys")
}

// Installed gives the installation of an app for an owner, or nil.
func (a *Service) Installed(ctx context.Context, x *App, owner *User) *Installation {
	in, err := db.One[Installation](ctx, a.DB, "WHERE t.app_id=? AND t.owner_id=?", x.ID, owner.ID)
	if err != nil {
		return nil
	}
	return in
}

// Wants reports whether the app asks for something that whoever installed it
// didn't agree to yet.
func (in *Installation) Wants(x *App) bool {
	rank := map[string]int{"read": 1, "write": 2, "admin": 3}
	for k, v := range x.Permissions.V {
		if rank[v] > rank[in.Permissions.V[k]] {
			return true
		}
	}
	return false
}

// AppBySlug and AppByClient find apps.
func (a *Service) AppBySlug(ctx context.Context, slug string) (*App, error) {
	x, err := db.One[App](ctx, a.DB, "WHERE t.slug=?", lower(slug))
	return x, notFound(err)
}

func (a *Service) AppByClient(ctx context.Context, id string) (*App, error) {
	if id == "" {
		return nil, ErrNotFound
	}
	x, err := db.One[App](ctx, a.DB, "WHERE t.client_id=?", id)
	return x, notFound(err)
}

// SecretOK checks an app's client secret.
func (x *App) SecretOK(s string) bool {
	return x.SecretHash != "" && subtle.ConstantTimeCompare([]byte(HashToken(s)), []byte(x.SecretHash)) == 1
}

// CallbackOK checks where an app wants people sent. The path may go deeper
// than the registered one, and programs on the person's own machine may use
// any port.
func (x *App) CallbackOK(to string) bool {
	u, err := url.Parse(to)
	if err != nil || u.User != nil || u.Fragment != "" || strings.Contains(u.Path, "..") {
		return false
	}
	for _, c := range x.Callbacks.V {
		r, err := url.Parse(c)
		if err != nil || r.Scheme != u.Scheme || r.Hostname() != u.Hostname() {
			continue
		}
		h := r.Hostname()
		local := h == "127.0.0.1" || h == "localhost" || h == "::1"
		if r.Port() != u.Port() && !local {
			continue
		}
		p := strings.TrimSuffix(r.Path, "/")
		if u.Path == p || strings.HasPrefix(u.Path, p+"/") {
			return true
		}
	}
	return false
}

// CleanScopes keeps the scopes that exist, without repeats and without those
// that another one includes: repo stands for repo:status and the others too.
func CleanScopes(s string) []string {
	l := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
	out := []string{}
	for _, x := range l {
		if slices.Contains(AllScopes, x) && !slices.Contains(out, x) && !slices.ContainsFunc(l, func(y string) bool { return slices.Contains(Included(y), x) }) {
			out = append(out, x)
		}
	}
	return out
}

type oauthCode struct {
	App       int64
	User      int64
	Scopes    []string
	Redirect  string
	Challenge string
}

// Authorize records that a person lets an app in, and gives the code that the
// app trades for a token.
func (a *Service) Authorize(ctx context.Context, x *App, scopes []string, redirect, challenge string) (string, error) {
	v := From(ctx)
	if v.User == nil || v.Token != nil {
		return "", ErrLogin
	}
	if err := a.NeedAddress(ctx); err != nil {
		return "", err
	}
	a.recordGrant(ctx, x, v.User, scopes)
	code := RandHex(20)
	b, _ := json.Marshal(oauthCode{x.ID, v.User.ID, scopes, redirect, challenge})
	return code, a.Set(ctx, "oauth-code:"+HashToken(code), string(b), 10*time.Minute)
}

func (a *Service) recordGrant(ctx context.Context, x *App, u *User, scopes []string) {
	g, err := db.One[Grant](ctx, a.DB, "WHERE t.app_id=? AND t.user_id=?", x.ID, u.ID)
	if err != nil {
		db.Insert(ctx, a.DB, &Grant{AppID: x.ID, UserID: u.ID, Scopes: Strings{V: scopes}, CreatedAt: db.Now(), UpdatedAt: db.Now()})
	} else {
		for _, s := range scopes {
			if !slices.Contains(g.Scopes.V, s) {
				g.Scopes.V = append(g.Scopes.V, s)
			}
		}
		g.UpdatedAt = db.Now()
		db.Save(ctx, a.DB, g)
	}
	a.Audit(As(ctx, u), 0, 0, "oauth_authorization.create", map[string]any{"app": x.Name, "scopes": scopes})
}

// Granted reports whether a person already let an app have these scopes.
func (a *Service) Granted(ctx context.Context, x *App, userID int64, scopes []string) bool {
	g, err := db.One[Grant](ctx, a.DB, "WHERE t.app_id=? AND t.user_id=?", x.ID, userID)
	if err != nil {
		return false
	}
	for _, s := range scopes {
		if !scopesCover(g.Scopes.V, s) {
			return false
		}
	}
	return true
}

func (a *Service) appToken(ctx context.Context, x *App, userID int64, scopes []string) (string, error) {
	t := &Token{UserID: userID, AppID: x.ID, Name: x.Name, Kind: TokenOAuth, Scopes: Strings{V: scopes}}
	if x.Kind == AppInstallable {
		t.Kind, t.Scopes.V, t.Permissions = TokenAppUser, nil, x.Permissions
	}
	return a.IssueToken(ctx, t)
}

// Exchange trades a code for a token.
func (a *Service) Exchange(ctx context.Context, x *App, secret, code, redirect, verifier string) (string, []string, error) {
	var c oauthCode
	if json.Unmarshal([]byte(a.Take(ctx, "oauth-code:"+HashToken(code))), &c) != nil || c.App != x.ID {
		return "", nil, Bad(400, "bad_verification_code")
	}
	if !x.SecretOK(secret) && !(x.PublicOnly && c.Challenge != "") {
		return "", nil, Bad(400, "incorrect_client_credentials")
	}
	if redirect != "" && redirect != c.Redirect {
		return "", nil, Bad(400, "redirect_uri_mismatch")
	}
	if c.Challenge != "" {
		sum := sha256.Sum256([]byte(verifier))
		if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.Challenge)) != 1 {
			return "", nil, Bad(400, "bad_verification_code")
		}
	}
	t, err := a.appToken(ctx, x, c.User, c.Scopes)
	return t, c.Scopes, err
}

// Device is a sign-in that a program started and a person finishes in their
// browser.
type Device struct {
	App    int64
	Code   string // what the person types
	Scopes []string
	User   int64
	Denied bool
	Polled int64
}

const deviceLife = 15 * time.Minute

func (a *Service) saveDevice(ctx context.Context, hash string, d *Device) error {
	b, _ := json.Marshal(d)
	return a.Set(ctx, "device:"+hash, string(b), deviceLife)
}

// StartDevice begins a device sign-in.
func (a *Service) StartDevice(ctx context.Context, x *App, scopes []string) (device, user string, err error) {
	if !x.DeviceFlow {
		return "", "", Bad(400, "device_flow_disabled")
	}
	device = RandHex(20)
	const letters = "BCDFGHJKLMNPQRSTVWXZ"
	b := make([]byte, 8)
	rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	user = string(b[:4]) + "-" + string(b[4:])
	h := HashToken(device)
	if err := a.saveDevice(ctx, h, &Device{App: x.ID, Code: user, Scopes: scopes}); err != nil {
		return "", "", err
	}
	return device, user, a.Set(ctx, "device-code:"+user, h, deviceLife)
}

// FindDevice looks up what a person typed.
func (a *Service) FindDevice(ctx context.Context, code string) (*Device, *App, error) {
	code = strings.ToUpper(strings.TrimSpace(strings.ReplaceAll(code, " ", "")))
	if len(code) == 8 {
		code = code[:4] + "-" + code[4:]
	}
	if a.tooMany(ctx, "device:"+strconv.FormatInt(From(ctx).ID(), 10), 30) {
		return nil, nil, Bad(429, "Too many tries. Wait a few minutes.")
	}
	var d Device
	if json.Unmarshal([]byte(a.Get(ctx, "device:"+a.Get(ctx, "device-code:"+code))), &d) != nil || d.User != 0 || d.Denied {
		return nil, nil, Bad(404, "That code is wrong or has run out.")
	}
	x, err := db.ByID[App](ctx, a.DB, d.App)
	return &d, x, err
}

// AnswerDevice lets a waiting program in, or turns it away.
func (a *Service) AnswerDevice(ctx context.Context, code string, allow bool) error {
	v := From(ctx)
	if v.User == nil || v.Token != nil {
		return ErrLogin
	}
	if allow {
		if err := a.NeedAddress(ctx); err != nil {
			return err
		}
	}
	d, x, err := a.FindDevice(ctx, code)
	if err != nil {
		return err
	}
	h := a.Take(ctx, "device-code:"+d.Code)
	if h == "" {
		return ErrNotFound
	}
	if allow {
		d.User = v.User.ID
		a.recordGrant(ctx, x, v.User, d.Scopes)
	} else {
		d.Denied = true
	}
	return a.saveDevice(ctx, h, d)
}

// PollDevice gives the token once the person has answered.
func (a *Service) PollDevice(ctx context.Context, x *App, device string) (string, []string, error) {
	h := HashToken(device)
	var d Device
	if json.Unmarshal([]byte(a.Get(ctx, "device:"+h)), &d) != nil || d.App != x.ID {
		return "", nil, Bad(400, "expired_token")
	}
	if d.Denied {
		return "", nil, Bad(400, "access_denied")
	}
	if d.User == 0 {
		return "", nil, Bad(400, "authorization_pending")
	}
	if a.Take(ctx, "device:"+h) == "" {
		return "", nil, Bad(400, "expired_token")
	}
	t, err := a.appToken(ctx, x, d.User, d.Scopes)
	return t, d.Scopes, err
}

// ViewerByJWT signs in an installable app as itself, by a short-lived token
// that it signed with its key.
func (a *Service) ViewerByJWT(ctx context.Context, s string) (*Viewer, error) {
	bad := Bad(401, "A JSON web token could not be decoded")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return nil, bad
	}
	var head struct{ Alg string }
	var c struct {
		Iss any
		Iat float64
		Exp float64
	}
	dec := func(s string, v any) bool {
		b, err := base64.RawURLEncoding.DecodeString(s)
		return err == nil && json.Unmarshal(b, v) == nil
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !dec(parts[0], &head) || !dec(parts[1], &c) || head.Alg != "RS256" {
		return nil, bad
	}
	var x *App
	switch v := c.Iss.(type) {
	case float64:
		x, err = db.ByID[App](ctx, a.DB, int64(v))
	case string:
		if n, e := strconv.ParseInt(v, 10, 64); e == nil {
			x, err = db.ByID[App](ctx, a.DB, n)
		} else {
			x, err = a.AppByClient(ctx, v)
		}
	default:
		return nil, bad
	}
	if err != nil || x.Kind != AppInstallable {
		return nil, Bad(401, "Integration not found")
	}
	now := float64(time.Now().Unix())
	if c.Exp < now {
		return nil, Bad(401, "'Expiration time' claim ('exp') must be a numeric value representing the future time at which the assertion expires")
	}
	if c.Exp > now+660 || c.Iat > now+60 {
		return nil, Bad(401, "'Expiration time' claim ('exp') is too far in the future")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	for _, k := range x.Keys.V {
		b, _ := pem.Decode([]byte(k.PEM))
		if b == nil {
			continue
		}
		pk, err := x509.ParsePKIXPublicKey(b.Bytes)
		if err != nil {
			continue
		}
		if r, ok := pk.(*rsa.PublicKey); ok && rsa.VerifyPKCS1v15(r, crypto.SHA256, sum[:], sig) == nil {
			return &Viewer{App: x}, nil
		}
	}
	return nil, bad
}

// Install puts an app on an account. Without repos it gets all of them.
func (a *Service) Install(ctx context.Context, x *App, owner *User, repos []int64) (*Installation, error) {
	if err := a.NeedOwner(ctx, owner); err != nil {
		return nil, err
	}
	if err := a.NeedAddress(ctx); err != nil {
		return nil, err
	}
	if x.Kind != AppInstallable || !x.Public && x.OwnerID != owner.ID {
		return nil, ErrNotFound
	}
	in, err := db.One[Installation](ctx, a.DB, "WHERE t.app_id=? AND t.owner_id=?", x.ID, owner.ID)
	fresh := err != nil
	if fresh {
		in = &Installation{AppID: x.ID, OwnerID: owner.ID, CreatedAt: db.Now()}
	}
	in.AllRepos, in.Permissions, in.Events, in.UpdatedAt = repos == nil, x.Permissions, x.Events, db.Now()
	return in, a.DB.Tx(ctx, func(ctx context.Context) error {
		if fresh {
			if err := db.Insert(ctx, a.DB, in); err != nil {
				return err
			}
		} else if err := db.Save(ctx, a.DB, in); err != nil {
			return err
		}
		a.DB.Exec(ctx, "DELETE FROM installation_repos WHERE installation_id=?", in.ID)
		for _, id := range repos {
			r, err := a.RepoByID(ctx, id)
			if err != nil || r.OwnerID != owner.ID {
				return Bad(422, "Choose repositories of %s.", owner.Login)
			}
			a.DB.Exec(ctx, "INSERT INTO installation_repos (installation_id,repo_id) VALUES (?,?) ON CONFLICT DO NOTHING", in.ID, id)
		}
		a.DB.Exec(ctx, "DELETE FROM tokens WHERE installation_id=?", in.ID)
		if fresh {
			a.Emit(ctx, &Event{Name: "installation", Action: "created", Org: owner, Sender: From(ctx).User, Extra: map[string]any{"app": x.ID, "installation": map[string]any{"id": in.ID, "app_id": x.ID, "account": map[string]any{"login": owner.Login, "id": owner.ID}}}})
		}
		return nil
	})
}

// Uninstall takes an app off an account.
func (a *Service) Uninstall(ctx context.Context, in *Installation) error {
	v := From(ctx)
	if !(v.User == nil && v.App != nil && v.App.ID == in.AppID) {
		if err := a.NeedOwner(ctx, a.UserByID(ctx, in.OwnerID)); err != nil {
			return err
		}
	}
	return a.dropInstallation(ctx, in)
}

func (a *Service) dropInstallation(ctx context.Context, in *Installation) error {
	a.DB.Exec(ctx, "DELETE FROM tokens WHERE installation_id=?", in.ID)
	a.DB.Exec(ctx, "DELETE FROM installation_repos WHERE installation_id=?", in.ID)
	_, err := a.DB.Exec(ctx, "DELETE FROM installations WHERE id=?", in.ID)
	return err
}

// InstallRepos lists what an installation reaches. nil is everything the
// account has.
func (a *Service) InstallRepos(ctx context.Context, in *Installation) []int64 {
	if in.AllRepos {
		return nil
	}
	l, _ := db.Vals[int64](ctx, a.DB, "SELECT repo_id FROM installation_repos WHERE installation_id=?", in.ID)
	if l == nil {
		l = []int64{}
	}
	return l
}

// InstallToken makes a token for an installation. It can be limited further,
// but never widened.
func (a *Service) InstallToken(ctx context.Context, in *Installation, repos []int64, perms map[string]string) (string, *Token, error) {
	v := From(ctx)
	if v.App == nil || v.App.ID != in.AppID || v.User != nil {
		return "", nil, ErrNotFound
	}
	if in.SuspendedAt > 0 {
		return "", nil, Forbid("This installation has been suspended")
	}
	have := a.InstallRepos(ctx, in)
	if repos == nil {
		repos = have
	} else {
		for _, id := range repos {
			r, err := a.RepoByID(ctx, id)
			if err != nil || r.OwnerID != in.OwnerID || have != nil && !slices.Contains(have, id) {
				return "", nil, Bad(422, "There is at least one repository that does not exist or is not accessible to the parent installation.")
			}
		}
	}
	p := in.Permissions.V
	if len(perms) > 0 {
		for k, l := range perms {
			if permLevel(l) > permLevel(p[k]) {
				return "", nil, Bad(422, "The permissions requested are not granted to this installation.")
			}
		}
		p = perms
	}
	t := &Token{Kind: TokenInstall, UserID: v.App.BotID, Name: v.App.Name, AppID: v.App.ID, InstallationID: in.ID, OwnerID: in.OwnerID, Permissions: Perms{V: p}, Repos: Ints{V: repos}, ExpiresAt: db.Now() + 3600}
	s, err := a.IssueToken(ctx, t)
	return s, t, err
}
