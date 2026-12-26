package ci

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/ci/flow"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// issuer signs tokens that tell other services which job is talking to them,
// so that a job can get into a cloud without a stored password.
type issuer struct {
	key *rsa.PrivateKey
	id  string
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (c *CI) issuer(ctx context.Context) (*issuer, error) {
	c.mu.Lock()
	x := c.oidc
	c.mu.Unlock()
	if x != nil {
		return x, nil
	}
	defer c.S.Lock("ci-oidc")()
	var k *rsa.PrivateKey
	if s := c.S.Get(ctx, "ci-oidc-key"); s != "" {
		b, err := c.S.Unseal(s)
		if err != nil {
			return nil, err
		}
		if k, err = x509.ParsePKCS1PrivateKey([]byte(b)); err != nil {
			return nil, err
		}
	} else {
		var err error
		if k, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			return nil, err
		}
		if err := c.S.Set(ctx, "ci-oidc-key", c.S.Seal(string(x509.MarshalPKCS1PrivateKey(k))), 0); err != nil {
			return nil, err
		}
	}
	h := sha256.Sum256(k.N.Bytes())
	x = &issuer{k, hex.EncodeToString(h[:10])}
	c.mu.Lock()
	c.oidc = x
	c.mu.Unlock()
	return x, nil
}

func (c *CI) issuerURL() string { return c.S.Cfg.Instance.URL + "/_ci/oidc" }

func (c *CI) serveOIDC(w http.ResponseWriter, r *http.Request, p string) error {
	x, err := c.issuer(r.Context())
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	switch p {
	case ".well-known/openid-configuration":
		return reply(w, 200, M{"issuer": c.issuerURL(), "jwks_uri": c.issuerURL() + "/jwks", "subject_types_supported": []string{"public", "pairwise"}, "response_types_supported": []string{"id_token"}, "id_token_signing_alg_values_supported": []string{"RS256"}, "scopes_supported": []string{"openid"},
			"claims_supported": []string{"sub", "aud", "exp", "iat", "iss", "jti", "nbf", "ref", "sha", "repository", "repository_id", "repository_owner", "repository_owner_id", "run_id", "run_number", "run_attempt", "actor", "actor_id", "workflow", "workflow_ref", "head_ref", "base_ref", "event_name", "ref_type", "environment", "job_workflow_ref"}})
	case "jwks":
		return reply(w, 200, M{"keys": []any{M{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": x.id, "n": b64(x.key.N.Bytes()), "e": b64(big.NewInt(int64(x.key.E)).Bytes())}}})
	}
	return core.ErrNotFound
}

func (c *CI) idToken(w http.ResponseWriter, r *http.Request, j *core.Job) error {
	ctx := r.Context()
	if j.Permissions.V["id-token"] != "write" {
		return core.Forbid("The job needs the permission id-token: write.")
	}
	run, err := db.ByID[core.Run](ctx, c.S.DB, j.RunID)
	if err != nil {
		return err
	}
	repo, err := c.S.RepoByID(ctx, j.RepoID)
	if err != nil {
		return err
	}
	x, err := c.issuer(ctx)
	if err != nil {
		return err
	}
	g := c.github(ctx, repo, run)
	aud := or(r.URL.Query().Get("audience"), c.S.Cfg.Instance.URL+"/"+repo.Owner.Login)
	sub := "repo:" + repo.Full() + ":"
	switch {
	case j.Environment != "":
		sub += "environment:" + strings.ReplaceAll(j.Environment, ":", "%3A")
	case run.Event == "pull_request":
		sub += "pull_request"
	default:
		sub += "ref:" + run.Ref
	}
	now := time.Now().Unix()
	m := M{"iss": c.issuerURL(), "sub": sub, "aud": aud, "iat": now, "nbf": now - 60, "exp": now + 600, "jti": core.RandHex(16), "runner_environment": "self-hosted", "repository_visibility": repo.Visibility}
	for _, k := range []string{"ref", "sha", "repository", "repository_id", "repository_owner", "repository_owner_id", "run_id", "run_number", "run_attempt", "actor", "actor_id", "workflow", "workflow_ref", "workflow_sha", "head_ref", "base_ref", "event_name", "ref_type"} {
		m[k] = flow.Text(g[k])
	}
	m["ref_protected"] = flow.Text(g["ref_protected"])
	m["job_workflow_ref"] = m["workflow_ref"]
	if s := specOf(j); s.Src != "" {
		m["job_workflow_ref"] = s.Src + "/" + s.File + "@" + s.Ref
	} else if s.File != "" {
		m["job_workflow_ref"] = repo.Full() + "/" + s.File + "@" + run.Ref
	}
	if j.Environment != "" {
		m["environment"] = j.Environment
	}
	head, _ := json.Marshal(M{"typ": "JWT", "alg": "RS256", "kid": x.id})
	body, _ := json.Marshal(m)
	s := b64(head) + "." + b64(body)
	h := sha256.Sum256([]byte(s))
	sig, err := rsa.SignPKCS1v15(rand.Reader, x.key, crypto.SHA256, h[:])
	if err != nil {
		return err
	}
	return reply(w, 200, M{"count": 1, "value": s + "." + b64(sig)})
}

// foreign reads a file of another repository: from here if the caller may see
// it, and otherwise from where actions come from.
func (c *CI) foreign(ctx context.Context, r *core.Repo, from, file, ref string) ([]byte, error) {
	owner, name, _ := strings.Cut(from, "/")
	if x, err := c.S.FindRepo(ctx, owner, name); err == nil {
		if x.Private() && x.OwnerID != r.OwnerID {
			return nil, core.ErrNotFound
		}
		id, err := c.S.Git(x).Resolve(ref)
		if err != nil {
			return nil, core.Bad(404, "there is no %s in %s", ref, from)
		}
		o, err := c.S.Git(x).Blob(id, file)
		if err != nil {
			return nil, core.Bad(404, "there is no file %s in %s", file, from)
		}
		return o.Data, nil
	}
	base := strings.TrimSuffix(c.S.Cfg.CI.ActionsURL, "/")
	if base == "" {
		return nil, core.Bad(404, "there is no repository %s here", from)
	}
	return c.fetched(ctx, base+"/"+from, ref, file)
}

func b64std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
