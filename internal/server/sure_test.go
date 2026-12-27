package server

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/config"
	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/demo"
)

// provider stands in for a service that people sign in with. It lets everybody
// in as sub, and notes what it was asked.
type provider struct {
	*httptest.Server
	key    *rsa.PrivateKey
	sub    string
	unsure bool // it doesn't vouch for the address
	asked  url.Values
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &provider{key: k, sub: "one"}
	b64 := base64.RawURLEncoding.EncodeToString
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	m := http.NewServeMux()
	m.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	m.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k", "n": b64(k.N.Bytes()), "e": "AQAB"}}})
	})
	m.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		p.asked = r.URL.Query()
		http.Redirect(w, r, p.asked.Get("redirect_uri")+"?code=c&state="+url.QueryEscape(p.asked.Get("state")), http.StatusFound)
	})
	m.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		head, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k", "typ": "JWT"})
		body, _ := json.Marshal(map[string]any{"iss": p.URL, "aud": "forge", "sub": p.sub, "nonce": p.asked.Get("nonce"), "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "email": p.sub + "@example.net", "email_verified": !p.unsure, "preferred_username": "out-" + p.sub})
		s := b64(head) + "." + b64(body)
		sum := sha256.Sum256([]byte(s))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
		answer(w, map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": s + "." + b64(sig)})
	})
	p.Server = httptest.NewServer(m)
	t.Cleanup(p.Close)
	return p
}

// TestConfirm goes through confirming without a script, as a plain browser
// does it.
func TestConfirm(t *testing.T) {
	out := newProvider(t)
	x, h, _ := start(t, func(c *config.Config) {
		c.Components.OIDCLogin = true
		c.OIDC = []config.OIDC{{ID: "club", Name: "The club", Issuer: out.URL, ClientID: "forge", ClientSecret: "s", Create: true}}
	})
	ctx := context.Background()
	old := func() {
		t.Helper()
		if _, err := x.S.DB.Exec(ctx, "UPDATE sessions SET sudo_at=1"); err != nil {
			t.Fatal(err)
		}
	}
	// follow goes where a link leads, to the first page that is one.
	follow := func(c *http.Client, at string) (string, string) {
		t.Helper()
		if strings.HasPrefix(at, "/") {
			at = h.URL + at
		}
		for range 10 {
			r, err := c.Get(at)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode < 300 || r.StatusCode > 399 {
				return strings.TrimPrefix(at, h.URL), string(b)
			}
			u, _ := r.Request.URL.Parse(r.Header.Get("Location"))
			at = u.String()
		}
		t.Fatalf("%s goes round in circles", at)
		return "", ""
	}
	confirm := func(c *http.Client, at, password string) *http.Response {
		t.Helper()
		u, _ := url.Parse(at)
		if u.Path != "/login/confirm" {
			t.Fatalf("it asks nothing and is at %s", at)
		}
		r, err := c.PostForm(h.URL+"/login/confirm", url.Values{"password": {password}, "return_to": {u.Query().Get("return_to")}})
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r
	}

	t.Run("with a password", func(t *testing.T) {
		c := browser()
		signIn(t, c, h.URL, "jonas")
		old()
		// A form that is sent gets the question, and nothing happens.
		q, _ := http.NewRequest("POST", h.URL+"/settings/emails", strings.NewReader("do=add&email=new@example.org"))
		q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		q.Header.Set("Referer", h.URL+"/settings/emails")
		r, err := c.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if to := r.Header.Get("Location"); to != "/login/confirm?return_to=%2Fsettings%2Femails" || x.S.DB.Has(ctx, "SELECT 1 FROM emails WHERE email='new@example.org'") {
			t.Fatalf("%d to %s", r.StatusCode, to)
		}
		// Letting a program in is asked before its page.
		app := "/login/oauth/authorize?client_id=" + core.MergClientID + "&redirect_uri=" + url.QueryEscape("http://127.0.0.1/callback") + "&scope=repo&state=s"
		at, _ := follow(c, app)
		if r := confirm(c, at, "nope"); r.StatusCode != 403 {
			t.Errorf("a wrong password gave %d", r.StatusCode)
		}
		r = confirm(c, at, demo.Password)
		if to := r.Header.Get("Location"); r.StatusCode != 303 || to != app {
			t.Fatalf("%d to %s", r.StatusCode, to)
		}
		if at, page := follow(c, app); at != app || !strings.Contains(page, "Let it in") {
			t.Errorf("then it is at %s", at)
		}
		if r := confirm(c, "/login/confirm?return_to=//example.com/", demo.Password); r.Header.Get("Location") != "/" {
			t.Errorf("it leads away to %s", r.Header.Get("Location"))
		}
	})

	t.Run("with an outside account", func(t *testing.T) {
		c := browser()
		if at, _ := follow(c, "/login/with/club?return_to=/settings/profile"); at != "/settings/profile" {
			t.Fatalf("signing in led to %s", at)
		}
		if out.asked.Get("prompt") != "" {
			t.Error("a plain sign-in asks the provider to ask again")
		}
		u, err := x.S.UserByLogin(ctx, "out-one")
		if err != nil || u.Password != "" {
			t.Fatal(u, err)
		}
		old()
		at, page := follow(c, "/settings/tokens/new")
		if !strings.HasPrefix(at, "/login/confirm") || strings.Contains(page, `type="password"`) || !strings.Contains(page, `href="/login/with/club?return_to=%2fsettings%2ftokens%2fnew"`) {
			t.Fatalf("at %s: %s", at, page)
		}
		out.sub = "two" // somebody else is signed in there
		if at, page := follow(c, "/login/with/club?return_to=/settings/tokens/new"); strings.HasPrefix(at, "/settings") || !strings.Contains(page, "another account at The club") {
			t.Errorf("another account of the provider confirms: %s", at)
		}
		out.sub = "one"
		if at, _ := follow(c, "/login/with/club?return_to=/settings/tokens/new"); at != "/settings/tokens/new" {
			t.Errorf("confirming led to %s", at)
		}
		if out.asked.Get("prompt") != "login" {
			t.Error("the provider isn't told to ask again")
		}
	})

	t.Run("connecting one", func(t *testing.T) {
		c := browser()
		signIn(t, c, h.URL, "tess")
		old()
		out.sub = "three"
		at, _ := follow(c, "/login/with/club?return_to=/settings/security")
		r := confirm(c, at, demo.Password)
		if at, page := follow(c, r.Header.Get("Location")); at != "/settings/security" || !strings.Contains(page, "Connected.") {
			t.Errorf("connecting led to %s", at)
		}
		out.sub = "one" // belongs to the account from above
		if at, page := follow(c, "/login/with/club?return_to=/settings/security"); strings.HasPrefix(at, "/settings") || !strings.Contains(page, "somebody else") {
			t.Errorf("an account of somebody else was connected: %s", at)
		}
	})
}
