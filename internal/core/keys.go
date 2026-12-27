package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"golang.org/x/crypto/ssh"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/git"
	"github.com/itzmetanjim/merganser/internal/sshsig"
)

// loadSigner reads the key that signs commits made on the web, or makes it.
func loadSigner(p string) (ssh.Signer, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		blk, err := ssh.MarshalPrivateKey(k, "web commits")
		if err != nil {
			return nil, err
		}
		b = pem.EncodeToMemory(blk)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(b)
}

// SignCommit signs commits that the server makes for people.
func (a *Service) SignCommit(b []byte) (string, error) { return sshsig.Sign(a.signer, "git", b) }

// WebKey is the public key behind SignCommit.
func (a *Service) WebKey() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(a.signer.PublicKey()))) + " " + a.Cfg.Hostname()
}

// ParseSSHKey reads a line as found in a .pub file and explains what is wrong
// with it.
func ParseSSHKey(s string) (ssh.PublicKey, string, error) {
	bad := func(format string, args ...any) (ssh.PublicKey, string, error) {
		return nil, "", Invalid("PublicKey", "key", "invalid", format, args...)
	}
	s = strings.TrimSpace(s)
	if strings.Contains(s, "PRIVATE KEY") {
		return bad("That is a private key. Never share it. Paste the file that ends in .pub instead.")
	}
	f := strings.Fields(s)
	if len(f) < 2 {
		return bad("The key is invalid. It should start with its type, such as ssh-ed25519.")
	}
	switch {
	case strings.HasPrefix(f[0], "ssh-mldsa44-ed25519@openssh.com"):
		return bad("This key was made by an experimental version in OpenSSH 10.4 or 10.5, and the final format is different. Make a new one with OpenSSH 10.6 or newer: ssh-keygen -t mldsa44-ed25519")
	case f[0] == "ssh-dss":
		return bad("DSA keys are too weak. Make a new one with ssh-keygen -t ed25519.")
	case strings.Contains(f[0], "-cert"):
		return bad("That is a certificate. Paste the plain public key.")
	}
	k, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(s))
	if err != nil {
		raw, derr := base64.StdEncoding.DecodeString(f[1])
		if derr != nil {
			return bad("The key is damaged. Copy the whole line of the .pub file.")
		}
		if _, err := ssh.ParsePublicKey(raw); err != nil && strings.Contains(err.Error(), "unknown key algorithm") {
			return bad("Keys of type %s aren't supported here.", f[0])
		}
		return bad("The key is damaged. Copy the whole line of the .pub file.")
	}
	if ck, ok := k.(ssh.CryptoPublicKey); ok {
		if r, ok := ck.CryptoPublicKey().(*rsa.PublicKey); ok && r.N.BitLen() < 2048 {
			return bad("RSA keys need at least 2048 bits. This one has %d.", r.N.BitLen())
		}
	}
	return k, comment, nil
}

// PostQuantum reports whether a key type also resists quantum computers.
func PostQuantum(keyType string) bool { return strings.Contains(keyType, "mldsa") }

// AddSSHKey adds a key to a person (use auth or signing) or to a repository
// (use deploy).
func (a *Service) AddSSHKey(ctx context.Context, k *SSHKey) error {
	if err := a.Sure(ctx); err != nil {
		return err
	}
	pk, comment, err := ParseSSHKey(k.PublicKey)
	if err != nil {
		return err
	}
	k.KeyType = pk.Type()
	k.PublicKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk)))
	k.Fingerprint = ssh.FingerprintSHA256(pk)
	if k.Title = strings.TrimSpace(k.Title); k.Title == "" {
		k.Title = comment
	}
	if k.Title == "" {
		k.Title = k.KeyType
	}
	if err := fits("PublicKey", fit{"title", k.Title, 255}); err != nil {
		return err
	}
	uses := []string{k.Use}
	if k.Use != "signing" {
		uses = []string{"auth", "deploy"} // one key signs in as one thing
	}
	// What was left behind by an account or a repository that is gone doesn't
	// hold a key back.
	if _, err := a.DB.Exec(ctx, "DELETE FROM ssh_keys WHERE fingerprint=? AND (user_id<>0 AND user_id NOT IN (SELECT id FROM users) OR repo_id<>0 AND repo_id NOT IN (SELECT id FROM repos))", k.Fingerprint); err != nil {
		return err
	}
	if h, err := db.One[SSHKey](ctx, a.DB, "WHERE t.fingerprint=? AND t.use IN (?)", k.Fingerprint, uses); err == nil {
		return a.keyTaken(ctx, k, h)
	}
	k.AddedBy, k.CreatedAt = From(ctx).ID(), db.Now()
	if err := db.Insert(ctx, a.DB, k); err != nil {
		return err
	}
	a.Audit(ctx, 0, k.RepoID, map[bool]string{true: "deploy_key.create", false: "public_key.create"}[k.RepoID != 0], map[string]any{"title": k.Title, "fingerprint": k.Fingerprint})
	if k.UserID != 0 && k.Use == "auth" {
		u := a.UserByID(ctx, k.UserID)
		a.SendLetter(ctx, a.address(ctx, u), "A new SSH key was added to your account", &Letter{Title: "A new SSH key", Hello: u.Display(),
			Text:   []string{"A key was added to your account " + u.Login + ". Whoever has it can push and pull as you."},
			Facts:  [][2]string{{"Name", k.Title}, {"Fingerprint", k.Fingerprint}},
			Button: "Look at your keys", URL: a.Cfg.Instance.URL + "/settings/keys",
			After: []string{"If this wasn't you, remove the key there and change your password."}})
	}
	return nil
}

// KeyTaken says that a key is known here already.
type KeyTaken struct {
	Own  *SSHKey // the one that the person has, if it is theirs
	Repo *Repo   // the repository that has it, if they manage it
	By   *User   // who has it, for those who run the instance
	err  error
}

// Error is what programs that add keys look for.
func (k *KeyTaken) Error() string { return k.err.Error() }
func (k *KeyTaken) Unwrap() error { return k.err }

// keyTaken tells no more about the holder than the person may know.
func (a *Service) keyTaken(ctx context.Context, k, h *SSHKey) error {
	t := &KeyTaken{err: Invalid("PublicKey", "key", "custom", "key is already in use")}
	switch {
	case h.UserID != 0 && h.UserID == From(ctx).ID():
		t.Own = h
	case h.RepoID != 0:
		if r, err := a.RepoByID(ctx, h.RepoID); err == nil && a.Role(ctx, From(ctx), r) >= Admin {
			t.Repo = r
		}
	case From(ctx).SiteAdmin():
		t.By = a.UserByID(ctx, h.UserID)
	}
	return t
}

// DeleteSSHKey removes a key.
func (a *Service) DeleteSSHKey(ctx context.Context, k *SSHKey) error {
	a.Audit(ctx, 0, k.RepoID, map[bool]string{true: "deploy_key.destroy", false: "public_key.delete"}[k.RepoID != 0], map[string]any{"title": k.Title, "fingerprint": k.Fingerprint})
	_, err := a.DB.Exec(ctx, "DELETE FROM ssh_keys WHERE id=?", k.ID)
	return err
}

// SSHKeys lists the keys of a user for a use, or all with an empty one.
func (a *Service) SSHKeys(ctx context.Context, userID int64, use string) ([]*SSHKey, error) {
	if use == "" {
		return db.Many[SSHKey](ctx, a.DB, "WHERE t.user_id=? ORDER BY t.id", userID)
	}
	return db.Many[SSHKey](ctx, a.DB, "WHERE t.user_id=? AND t.use=? ORDER BY t.id", userID, use)
}

// ViewerBySSH finds who may sign in with a key. For a deploy key the result
// has no user, and the repository is given.
func (a *Service) ViewerBySSH(ctx context.Context, pk ssh.PublicKey) (*Viewer, *SSHKey, error) {
	k, err := db.One[SSHKey](ctx, a.DB, "WHERE t.fingerprint=? AND t.use IN ('auth','deploy')", ssh.FingerprintSHA256(pk))
	if err != nil {
		return nil, nil, err
	}
	if db.Now()-k.UsedAt > 60 {
		a.DB.Exec(ctx, "UPDATE ssh_keys SET used_at=? WHERE id=?", db.Now(), k.ID)
	}
	if k.Use == "deploy" {
		perm := "write"
		if k.ReadOnly {
			perm = "read"
		}
		// It acts like an app that has only this repository.
		return &Viewer{SSH: true, Token: &Token{Kind: TokenDeploy, Permissions: Perms{V: map[string]string{"metadata": "read", "contents": perm, "workflows": perm}}, Repos: Ints{V: []int64{k.RepoID}}}}, k, nil
	}
	u, err := db.ByID[User](ctx, a.DB, k.UserID)
	if err != nil {
		return nil, nil, err
	}
	return &Viewer{User: u, SSH: true}, k, a.mayEnter(u)
}

// AddGPGKey adds an OpenPGP key. With an error that is about a key that is
// known here already, it gives that key as well.
func (a *Service) AddGPGKey(ctx context.Context, u *User, name, armored string) (*GPGKey, error) {
	if err := a.Sure(ctx); err != nil {
		return nil, err
	}
	es, err := openpgp.ReadArmoredKeyRing(strings.NewReader(armored))
	if err != nil || len(es) == 0 {
		return nil, Invalid("GpgKey", "armored_public_key", "invalid", "That isn't an OpenPGP public key. It should start with -----BEGIN PGP PUBLIC KEY BLOCK-----.")
	}
	e := es[0]
	if e.PrivateKey != nil {
		return nil, Invalid("GpgKey", "armored_public_key", "invalid", "That is a private key. Never share it. Export the public key instead.")
	}
	k := &GPGKey{UserID: u.ID, Name: name, KeyID: e.PrimaryKey.KeyIdString(), CreatedAt: db.Now()}
	if _, err := a.DB.Exec(ctx, "DELETE FROM gpg_keys WHERE key_id=? AND user_id NOT IN (SELECT id FROM users)", k.KeyID); err != nil {
		return nil, err
	}
	if a.DB.Has(ctx, "SELECT 1 FROM gpg_keys WHERE key_id=?", k.KeyID) {
		return k, Invalid("GpgKey", "key_id", "already_exists", "key_id already exists")
	}
	for _, s := range e.Subkeys {
		k.Subkeys.V = append(k.Subkeys.V, s.PublicKey.KeyIdString())
	}
	for _, id := range e.Identities {
		k.Emails.V = append(k.Emails.V, id.UserId.Email)
	}
	slices.Sort(k.Emails.V)
	if id := e.PrimaryIdentity(); id != nil && id.SelfSignature.KeyLifetimeSecs != nil && *id.SelfSignature.KeyLifetimeSecs > 0 {
		k.ExpiresAt = e.PrimaryKey.CreationTime.Unix() + int64(*id.SelfSignature.KeyLifetimeSecs)
	}
	var b bytes.Buffer
	w, err := armor.Encode(&b, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, err
	}
	if err := e.Serialize(w); err != nil {
		return nil, err
	}
	w.Close()
	k.Armored = b.String() + "\n"
	return k, db.Insert(ctx, a.DB, k)
}

// Verification says what is known about a signature.
type Verification struct {
	Verified    bool
	Reason      string // valid, unsigned, unknown_key, unverified_email, bad_email, invalid, ...
	Signature   string
	Payload     string
	Signer      *User
	ByServer    bool
	KeyType     string
	Fingerprint string
	At          time.Time
}

// Verify checks a signature by the key's owner. email is the committer's or
// tagger's address.
func (a *Service) Verify(ctx context.Context, sig string, signed []byte, email string) Verification {
	v := Verification{Reason: "unsigned", Signature: sig, Payload: string(signed)}
	if sig == "" {
		v.Payload = ""
		return v
	}
	owner := func(id int64) {
		u := a.UserByID(ctx, id)
		v.Signer = u
		switch e := a.UserByEmail(ctx, email); {
		case e == nil:
			v.Reason = "no_user"
			if a.DB.Has(ctx, "SELECT 1 FROM emails WHERE lower_email=? AND user_id=?", lower(email), id) {
				v.Reason = "unverified_email"
			}
		case e.ID != id:
			v.Reason = "bad_email"
		default:
			v.Verified, v.Reason = true, "valid"
		}
	}
	switch {
	case strings.HasPrefix(sig, "-----BEGIN SSH SIGNATURE"):
		pk, err := sshsig.Verify(sig, "git", signed)
		if pk == nil {
			v.Reason = "unknown_signature_type"
			return v
		}
		v.KeyType, v.Fingerprint = pk.Type(), ssh.FingerprintSHA256(pk)
		if err != nil {
			v.Reason = "invalid"
			return v
		}
		if bytes.Equal(pk.Marshal(), a.signer.PublicKey().Marshal()) {
			v.Verified, v.Reason, v.ByServer = true, "valid", true
			return v
		}
		k, err := db.One[SSHKey](ctx, a.DB, "WHERE t.fingerprint=? AND t.use='signing'", v.Fingerprint)
		if err != nil {
			v.Reason = "unknown_key"
			return v
		}
		v.At = time.Unix(k.CreatedAt, 0)
		owner(k.UserID)
	case strings.HasPrefix(sig, "-----BEGIN PGP SIGNATURE"):
		v.KeyType = "openpgp"
		id := pgpIssuer(sig)
		if id == "" {
			v.Reason = "malformed_signature"
			return v
		}
		v.Fingerprint = id
		k, err := db.One[GPGKey](ctx, a.DB, "WHERE t.key_id=? OR t.subkeys LIKE ?", id, `%"`+id+`"%`)
		if err != nil {
			v.Reason = "unknown_key"
			return v
		}
		ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(k.Armored))
		if err != nil {
			v.Reason = "gpgverify_error"
			return v
		}
		block, err := armor.Decode(strings.NewReader(sig))
		if err != nil {
			v.Reason = "malformed_signature"
			return v
		}
		s, _, err := openpgp.VerifyDetachedSignature(ring, bytes.NewReader(signed), block.Body, nil)
		if err != nil && !strings.Contains(err.Error(), "expired") {
			v.Reason = "invalid"
			return v
		}
		if s != nil && k.ExpiresAt > 0 && s.CreationTime.Unix() > k.ExpiresAt {
			v.Reason = "expired_key"
			return v
		}
		v.At = time.Unix(k.CreatedAt, 0)
		owner(k.UserID)
	case strings.HasPrefix(sig, "-----BEGIN SIGNED MESSAGE"):
		v.KeyType, v.Reason = "smime", "unknown_signature_type"
	default:
		v.Reason = "unknown_signature_type"
	}
	return v
}

func pgpIssuer(sig string) string {
	b, err := armor.Decode(strings.NewReader(sig))
	if err != nil {
		return ""
	}
	p, err := packet.Read(b.Body)
	s, ok := p.(*packet.Signature)
	if err != nil || !ok {
		return ""
	}
	if s.IssuerKeyId != nil {
		return fmt.Sprintf("%016X", *s.IssuerKeyId)
	}
	if n := len(s.IssuerFingerprint); n >= 8 {
		return strings.ToUpper(hex.EncodeToString(s.IssuerFingerprint[n-8:]))
	}
	return ""
}

// VerifyCommit checks a commit's signature.
func (a *Service) VerifyCommit(ctx context.Context, c *git.Commit) Verification {
	return a.Verify(ctx, c.Signature, c.Signed, c.Committer.Email)
}
