package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/emoji"
)

var noCtx = context.Background()

// Conduct lists codes of conduct that a project can adopt.
var conduct = []M{
	{"key": "contributor_covenant", "name": "Contributor Covenant", "home": "https://www.contributor-covenant.org"},
	{"key": "citizen_code_of_conduct", "name": "Citizen Code of Conduct", "home": "https://github.com/stumpsyn/policies"},
}

func (a *API) meta() {
	w := a.S.Cfg.Instance.URL + "/api/v3"
	a.handle("GET", "/", func(c *Ctx) error {
		m := M{}
		for k, p := range map[string]string{
			"current_user_url": "/user", "current_user_authorizations_html_url": "", "authorizations_url": "/authorizations", "code_search_url": "/search/code?q={query}{&page,per_page,sort,order}", "commit_search_url": "/search/commits?q={query}{&page,per_page,sort,order}", "emails_url": "/user/emails", "emojis_url": "/emojis", "events_url": "/events", "feeds_url": "/feeds", "followers_url": "/user/followers", "following_url": "/user/following{/target}", "gists_url": "/gists{/gist_id}",
			"issue_search_url": "/search/issues?q={query}{&page,per_page,sort,order}", "issues_url": "/issues", "keys_url": "/user/keys", "label_search_url": "/search/labels?q={query}&repository_id={repository_id}{&page,per_page}", "notifications_url": "/notifications", "organization_url": "/orgs/{org}", "organization_repositories_url": "/orgs/{org}/repos{?type,page,per_page,sort}", "organization_teams_url": "/orgs/{org}/teams", "public_gists_url": "/gists/public", "rate_limit_url": "/rate_limit", "repository_url": "/repos/{owner}/{repo}",
			"repository_search_url": "/search/repositories?q={query}{&page,per_page,sort,order}", "current_user_repositories_url": "/user/repos{?type,page,per_page,sort}", "starred_url": "/user/starred{/owner}{/repo}", "starred_gists_url": "/gists/starred", "topic_search_url": "/search/topics?q={query}{&page,per_page}", "user_url": "/users/{user}", "user_organizations_url": "/user/orgs", "user_repositories_url": "/users/{user}/repos{?type,page,per_page,sort}", "user_search_url": "/search/users?q={query}{&page,per_page,sort,order}"} {
			m[k] = w + p
		}
		m["current_user_authorizations_html_url"] = a.S.Cfg.Instance.URL + "/settings/connections/applications{/client_id}"
		return c.OK(m)
	})
	a.handle("GET", "/meta", func(c *Ctx) error {
		// installed_version is what clients look at to choose features. The
		// forge object says what this really is.
		m := M{"verifiable_password_authentication": false, "installed_version": c.S.Cfg.Compat.Version, "domains": M{"website": []string{c.S.Cfg.Host()}}, "forge": M{"name": "merganser", "version": core.Version, "instance": c.S.Cfg.Instance.Name, "components": c.S.Cfg.Components.Map(), "object_formats": []string{"sha1", "sha256"}, "default_object_format": c.S.Cfg.Instance.ObjectFormat}}
		if a.SSH != nil {
			m["ssh_key_fingerprints"], m["ssh_keys"] = a.SSH.Fingerprints(), a.SSH.PublicKeys()
			m["forge"].(M)["ssh"] = M{"host": c.S.Cfg.SSH.Host, "port": c.S.Cfg.SSH.Port, "user": c.S.Cfg.SSH.User}
		}
		return c.OK(m)
	})
	a.handle("GET", "/versions", func(c *Ctx) error { return c.OK(Versions) })
	a.handle("GET", "/zen", func(c *Ctx) error {
		l := []string{"Small commits, clear messages.", "Say it plainly.", "Leave the code a little better.", "Review kindly.", "Your data should be yours to move.", "Boring is a feature.", "Measure, then change."}
		return c.send(200, "text/plain;charset=utf-8", []byte(l[int(core.RandHex(1)[0])%len(l)]))
	})
	a.handle("GET", "/rate_limit", func(c *Ctx) error {
		v := c.Viewer()
		who, limit, gql := "ip:"+v.IP, c.S.Cfg.Limits.AnonPerHour, 0
		if v.User != nil {
			who, limit, gql = fmt.Sprintf("user:%d", v.User.ID), c.S.Cfg.Limits.APIPerHour, c.S.Cfg.Limits.GraphQLPoints
		}
		if v.Install != nil {
			who = fmt.Sprintf("inst:%d", v.Install.ID)
		}
		get := func(kind string, limit int, window int64) M {
			used, reset := a.count(kind+":"+who, window, false)
			return M{"limit": limit, "used": min(used, limit), "remaining": max(0, limit-used), "reset": reset, "resource": kind}
		}
		cr := get("core", limit, 3600)
		s := get("search", c.S.Cfg.Limits.SearchPerMin, 60)
		return c.OK(M{"resources": M{"core": cr, "search": s, "code_search": s, "graphql": get("graphql", gql, 3600), "integration_manifest": cr, "source_import": cr, "code_scanning_upload": cr, "actions_runner_registration": cr, "scim": cr}, "rate": cr})
	})
	a.handle("GET", "/emojis", func(c *Ctx) error {
		m := map[string]string{}
		for _, n := range emoji.Names() {
			m[n] = a.S.Cfg.Instance.URL + "/emoji/" + n + ".svg"
		}
		return c.OK(m)
	})
	lic := func(l *core.License) M {
		return M{"key": l.Key, "name": l.Name, "spdx_id": l.SPDX, "url": w + "/licenses/" + l.Key, "node_id": c0(l.Key)}
	}
	a.handle("GET", "/licenses", func(c *Ctx) error {
		l := slices.Clone(core.Licenses)
		if c.Q("featured") == "true" {
			l = l[:3]
		}
		return List(c, l, func(x *core.License) any { return lic(x) })
	})
	a.handle("GET", "/licenses/{license}", func(c *Ctx) error {
		l := core.LicenseByKey(c.P["license"])
		if l == nil {
			return core.ErrNotFound
		}
		m := lic(l)
		m["html_url"], m["description"], m["implementation"], m["permissions"], m["conditions"], m["limitations"], m["body"], m["featured"] = "https://spdx.org/licenses/"+l.SPDX+".html", l.Desc, "Create a text file (typically named LICENSE or LICENSE.txt) in the root of your source code and copy the text of the license into the file.", l.Permissions, l.Conditions, l.Limitations, l.Text(), slices.Index(core.Licenses, l) < 3
		return c.OK(m)
	})
	a.handle("GET", "/gitignore/templates", func(c *Ctx) error { return c.OK(core.GitignoreNames()) })
	a.handle("GET", "/gitignore/templates/{name}", func(c *Ctx) error {
		t := core.GitignoreTemplate(c.P["name"])
		if t == "" {
			return core.ErrNotFound
		}
		if c.Accepts("raw") {
			return c.send(200, "text/plain; charset=utf-8", []byte(t))
		}
		return c.OK(M{"name": c.P["name"], "source": t})
	})
	code := func(m M) M {
		return M{"key": m["key"], "name": m["name"], "html_url": m["home"], "url": w + "/codes_of_conduct/" + m["key"].(string)}
	}
	a.handle("GET", "/codes_of_conduct", func(c *Ctx) error { return c.OK(list(conduct, func(m M) any { return code(m) })) })
	a.handle("GET", "/codes_of_conduct/{key}", func(c *Ctx) error {
		for _, m := range conduct {
			if m["key"] == c.P["key"] {
				return c.OK(code(m))
			}
		}
		return core.ErrNotFound
	})
	a.handle("POST", "/markdown", func(c *Ctx) error {
		var b struct{ Text, Mode, Context string }
		if err := c.Decode(&b); err != nil {
			return err
		}
		var r *core.Repo
		if o, n, ok := strings.Cut(b.Context, "/"); ok {
			r, _ = c.S.Repo(c.Ctx, o, n, core.Read, "metadata")
		}
		return c.html(r, b.Text, pick(b.Mode, "markdown"))
	})
	a.handle("POST", "/markdown/raw", func(c *Ctx) error { return c.html(nil, string(c.Body()), "markdown") })
}

func c0(s string) string { return "MDc6TGljZW5zZQ" + strings.ToUpper(s) }

func (c *Ctx) html(r *core.Repo, text, mode string) error {
	if c.Markdown == nil {
		return core.ErrNotFound
	}
	return c.send(200, "text/html;charset=utf-8", []byte(c.Markdown(c.Ctx, r, text, mode)))
}
