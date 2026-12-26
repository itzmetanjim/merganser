package ci

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/crypto/nacl/box"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// Secret is a stored secret or variable.
type Secret struct {
	ID         int64     `db:"id"`
	Kind       string    `db:"kind"` // actions, dependabot, codespaces, or variable
	OwnerID    int64     `db:"owner_id"`
	RepoID     int64     `db:"repo_id"`
	EnvID      int64     `db:"environment_id"`
	Name       string    `db:"name"`
	Value      string    `db:"value"` // sealed
	Visibility string    `db:"visibility"`
	Repos      core.Ints `db:"repos"`
	CreatedAt  int64     `db:"created_at"`
	UpdatedAt  int64     `db:"updated_at"`
}

// Table names the table.
func (Secret) Table() string { return "secrets" }

// Place is where secrets belong: an organisation, a repository or an
// environment.
type Place struct {
	Owner, Repo, Env int64
}

// key gives the pair that values are sealed for on their way here.
func (c *CI) key(ctx context.Context) (pub, priv *[32]byte, id string, err error) {
	defer c.S.Lock("ci-key")()
	s := c.S.Get(ctx, "ci-secret-key")
	if s == "" {
		_, k, err := box.GenerateKey(rand.Reader)
		if err != nil {
			return nil, nil, "", err
		}
		s = c.S.Seal(string(k[:]))
		if err := c.S.Set(ctx, "ci-secret-key", s, 0); err != nil {
			return nil, nil, "", err
		}
	}
	k, err := c.S.Unseal(s)
	if err != nil {
		return nil, nil, "", err
	}
	priv = new([32]byte)
	copy(priv[:], k)
	pub = publicOf(priv)
	h := sha256.Sum256(pub[:])
	return pub, priv, fmt.Sprint(binary.BigEndian.Uint64(h[:8]) >> 2), nil
}

// open reads a value that was sealed for the server.
func (c *CI) open(ctx context.Context, sealed, id string) (string, error) {
	pub, priv, want, err := c.key(ctx)
	if err != nil {
		return "", err
	}
	if id != "" && id != want {
		return "", core.Bad(422, "The key_id is not the one of the public key of this server.")
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", core.Bad(422, "encrypted_value has to be Base64")
	}
	out, ok := box.OpenAnonymous(nil, b, pub, priv)
	if !ok {
		return "", core.Bad(422, "encrypted_value can't be read; it has to be sealed with the public key of this server.")
	}
	return string(out), nil
}

var reName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Put stores a secret or a variable. The caller has checked who asks.
func (c *CI) Put(ctx context.Context, kind string, p Place, name, value, visibility string, repos []int64) (created bool, err error) {
	what := map[bool]string{true: "Variable", false: "Secret"}[kind == "variable"]
	if !reName.MatchString(name) || len(name) > 255 {
		return false, core.Bad(422, "%s names can only contain alphanumeric characters ([a-z], [A-Z], [0-9]) or underscores (_). Spaces are not allowed. Must start with a letter ([a-z], [A-Z]) or underscores (_).", what)
	}
	name = strings.ToUpper(name)
	if strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "FORGE_") {
		return false, core.Bad(422, "%s names must not start with GITHUB_ or FORGE_.", what)
	}
	if len(value) > 64<<10 {
		return false, core.Bad(422, "The value is over 64 KB.")
	}
	s, err := c.find(ctx, kind, p, name)
	if err != nil {
		s = &Secret{Kind: kind, OwnerID: p.Owner, RepoID: p.Repo, EnvID: p.Env, Name: name, CreatedAt: db.Now()}
	}
	s.Value, s.UpdatedAt = c.S.Seal(value), db.Now()
	if value == "" {
		s.Value = ""
	}
	if p.Owner != 0 {
		s.Visibility, s.Repos.V = or(visibility, "private"), repos
	}
	c.S.Audit(ctx, p.Owner, p.Repo, strings.ToLower(what)+map[bool]string{true: ".create", false: ".update"}[s.ID == 0], M{"name": name})
	if s.ID == 0 {
		return true, db.Insert(ctx, c.S.DB, s)
	}
	return false, db.Save(ctx, c.S.DB, s)
}

func (c *CI) find(ctx context.Context, kind string, p Place, name string) (*Secret, error) {
	s, err := db.One[Secret](ctx, c.S.DB, "WHERE t.kind=? AND t.owner_id=? AND t.repo_id=? AND t.environment_id=? AND t.name=?", kind, p.Owner, p.Repo, p.Env, strings.ToUpper(name))
	if err != nil {
		return nil, core.ErrNotFound
	}
	return s, nil
}

// All lists what is stored in one place.
func (c *CI) All(ctx context.Context, kind string, p Place) ([]*Secret, error) {
	return db.Many[Secret](ctx, c.S.DB, "WHERE t.kind=? AND t.owner_id=? AND t.repo_id=? AND t.environment_id=? ORDER BY t.name", kind, p.Owner, p.Repo, p.Env)
}

// FromOwner lists what an organisation shares with a repository.
func (c *CI) FromOwner(ctx context.Context, kind string, r *core.Repo) []*Secret {
	l, _ := c.All(ctx, kind, Place{Owner: r.OwnerID})
	return slices.DeleteFunc(l, func(s *Secret) bool {
		switch s.Visibility {
		case "all":
			return false
		case "selected":
			return !slices.Contains(s.Repos.V, r.ID)
		}
		return !r.Private()
	})
}

// Drop deletes a secret or a variable.
func (c *CI) Drop(ctx context.Context, kind string, p Place, name string) error {
	s, err := c.find(ctx, kind, p, name)
	if err != nil {
		return err
	}
	c.S.Audit(ctx, p.Owner, p.Repo, map[bool]string{true: "variable", false: "secret"}[kind == "variable"]+".delete", M{"name": s.Name})
	_, err = c.S.DB.Exec(ctx, "DELETE FROM secrets WHERE id=?", s.ID)
	return err
}

// values gives what a job of a repository can use: the nearer place wins.
func (c *CI) values(ctx context.Context, r *core.Repo, kind, env string) map[string]string {
	out := map[string]string{}
	add := func(l []*Secret) {
		for _, s := range l {
			v, err := c.S.Unseal(s.Value)
			if err != nil {
				c.log().Error("secret", "name", s.Name, "error", err)
				continue
			}
			out[s.Name] = v
		}
	}
	add(c.FromOwner(ctx, kind, r))
	l, _ := c.All(ctx, kind, Place{Repo: r.ID})
	add(l)
	if env != "" {
		if e, err := c.S.Environment(ctx, r.ID, env); err == nil {
			l, _ := c.All(ctx, kind, Place{Env: e.ID, Repo: r.ID})
			add(l)
		}
	}
	return out
}
