package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/nacl/box"
)

func unbase64(s string) string {
	b, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(s, "\n", ""))
	return string(b)
}

func (a *app) labels() *cobra.Command {
	var o output
	var limit int
	var search, sort, order, color, desc, name string
	var web, force, yes bool
	f := map[string]string{"color": "color", "createdAt": "created_at", "description": "description", "id": "node_id", "isDefault": "default", "name": "name", "updatedAt": "updated_at", "url": "url"}
	look := func(c *cobra.Command) {
		c.Flags().StringVarP(&color, "color", "c", "", "`colour`, as six hex digits")
		c.Flags().StringVarP(&desc, "description", "d", "", "what it means")
	}
	return group("label <command>", "Work with labels",
		alias(cmd("list", "List labels", func(*cobra.Command, []string) error {
			if web {
				return a.webPage("/labels")
			}
			want, err := o.want()
			if err != nil {
				return err
			}
			repo, err := a.base()
			if err != nil {
				return err
			}
			l, err := a.list("repos/"+repo+"/labels", "", 10000)
			if err != nil {
				return err
			}
			if search != "" {
				s := strings.ToLower(search)
				l = slices.DeleteFunc(l, func(m M) bool {
					return !strings.Contains(strings.ToLower(str(m, "name")+" "+str(m, "description")), s)
				})
			}
			if sort == "name" {
				slices.SortStableFunc(l, func(x, y M) int {
					return strings.Compare(strings.ToLower(str(x, "name")), strings.ToLower(str(y, "name")))
				})
			}
			if order == "desc" {
				slices.Reverse(l)
			}
			l = l[:min(limit, len(l))]
			if want != nil {
				out := []M{}
				for _, m := range l {
					x := M{}
					for _, k := range want {
						x[k] = m[f[k]]
					}
					out = append(out, x)
				}
				return o.print(a, out)
			}
			if len(l) == 0 {
				return a.nothing("There are no labels")
			}
			t := a.table("name", "description", "color")
			for _, m := range l {
				t.row(paintCell("1", str(m, "name")), str(m, "description"), paintCell("", "#"+str(m, "color")))
			}
			t.print()
			return nil
		}, o.flags(names(f)...), func(c *cobra.Command) {
			f := c.Flags()
			f.IntVarP(&limit, "limit", "L", 30, "how many at most")
			f.StringVarP(&search, "search", "S", "", "that have this `text`")
			f.StringVar(&sort, "sort", "created", "created or name")
			f.StringVar(&order, "order", "asc", "asc or desc")
			f.BoolVarP(&web, "web", "w", false, "show them in a browser")
		}), "ls"),
		alias(cmd("create <name>", "Make a label", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			in := M{"name": args[0], "color": strings.TrimPrefix(or(color, randomColor()), "#"), "description": desc}
			err = a.do("POST", "repos/"+repo+"/labels", in, nil)
			var x *failure
			if errors.As(err, &x) && x.Code == 422 && force {
				in := M{}
				if color != "" {
					in["color"] = strings.TrimPrefix(color, "#")
				}
				if desc != "" {
					in["description"] = desc
				}
				err = a.do("PATCH", "repos/"+repo+"/labels/"+esc(args[0]), in, nil)
			}
			if err == nil {
				a.note("Made the label %q in %s", args[0], repo)
			}
			return err
		}, look, func(c *cobra.Command) {
			c.Flags().BoolVarP(&force, "force", "f", false, "change it if it is there")
		}), "new"),
		cmd("edit <name>", "Change a label", func(c *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			in := M{}
			if color != "" {
				in["color"] = strings.TrimPrefix(color, "#")
			}
			if c.Flags().Changed("description") {
				in["description"] = desc
			}
			if name != "" {
				in["new_name"] = name
			}
			if len(in) == 0 {
				return bad("say what to change with a flag")
			}
			return a.do("PATCH", "repos/"+repo+"/labels/"+esc(args[0]), in, nil)
		}, look, func(c *cobra.Command) { c.Flags().StringVarP(&name, "name", "n", "", "the new `name`") }),
		cmd("delete <name>", "Delete a label", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			if err := a.sure(yes, "--yes", "Delete the label %q?", args[0]); err != nil {
				return err
			}
			return a.do("DELETE", "repos/"+repo+"/labels/"+esc(args[0]), nil, nil)
		}, func(c *cobra.Command) { c.Flags().BoolVar(&yes, "yes", false, "don't ask") }),
		cmd("clone <source-repository>", "Copy the labels of another repository", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			src, err := repoName(args[0])
			if err != nil {
				return err
			}
			l, err := a.list("repos/"+src+"/labels", "", 10000)
			if err != nil {
				return err
			}
			n := 0
			for _, m := range l {
				in := M{"name": m["name"], "color": m["color"], "description": m["description"]}
				err := a.do("POST", "repos/"+repo+"/labels", in, nil)
				var x *failure
				if errors.As(err, &x) && x.Code == 422 {
					if !force {
						continue
					}
					err = a.do("PATCH", "repos/"+repo+"/labels/"+esc(str(m, "name")), in, nil)
				}
				if err != nil {
					return err
				}
				n++
			}
			a.note("Copied %s from %s", count(int64(n), "label"), src)
			return nil
		}, func(c *cobra.Command) {
			c.Flags().BoolVarP(&force, "force", "f", false, "change those that are there")
		}))
}

func randomColor() string {
	b := make([]byte, 3)
	rand.Read(b)
	return fmt.Sprintf("%02x%02x%02x", 64+b[0]/2, 64+b[1]/2, 64+b[2]/2)
}

// place is where secrets and variables are kept.
type place struct{ env, org, app string }

func (a *app) keep(p place, kind string, user bool) (string, error) {
	switch {
	case user:
		return "user/codespaces/" + kind, nil
	case p.org != "":
		return "orgs/" + p.org + "/" + or(p.app, "actions") + "/" + kind, nil
	}
	repo, err := a.base()
	if err != nil {
		return "", err
	}
	if p.env != "" {
		return "repos/" + repo + "/environments/" + esc(p.env) + "/" + kind, nil
	}
	return "repos/" + repo + "/" + or(p.app, "actions") + "/" + kind, nil
}

func (p *place) flags(c *cobra.Command) {
	c.Flags().StringVarP(&p.env, "env", "e", "", "of this `environment`")
	c.Flags().StringVarP(&p.org, "org", "o", "", "of this `organization`")
}

// dotenv reads lines such as KEY=value.
func dotenv(s string) [][2]string {
	var out [][2]string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimPrefix(strings.TrimSpace(l), "export ")
		k, v, ok := strings.Cut(l, "=")
		if !ok || strings.HasPrefix(l, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) > 1 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			if q := v[0]; q == '"' {
				v = strings.NewReplacer(`\n`, "\n", `\"`, `"`, `\\`, `\`).Replace(v[1 : len(v)-1])
			} else {
				v = v[1 : len(v)-1]
			}
		}
		out = append(out, [2]string{strings.TrimSpace(k), v})
	}
	return out
}

// value reads what is stored: from the flag, a file, or standard input.
func (a *app) value(c *cobra.Command, body, name string, hide bool) (string, error) {
	if c.Flags().Changed("body") {
		return body, nil
	}
	if a.ask {
		if hide {
			return a.secret("The secret " + name + ":")
		}
		return a.question("The value of "+name+":", "")
	}
	b, err := io.ReadAll(a.in)
	return strings.TrimRight(string(b), "\r\n"), err
}

// share says which repositories of an organization may use something.
func (a *app) share(in M, org, vis string, repos []string, none bool) error {
	if org == "" {
		return nil
	}
	if len(repos) > 0 || none {
		vis = "selected"
		ids := []any{}
		for _, r := range repos {
			if !strings.Contains(r, "/") {
				r = org + "/" + r
			}
			var m M
			if err := a.get("repos/"+r, &m); err != nil {
				return err
			}
			ids = append(ids, m["id"])
		}
		in["selected_repository_ids"] = ids
	}
	in["visibility"] = or(vis, "private")
	return nil
}

func (a *app) secrets() *cobra.Command {
	var p place
	var o output
	var body, file, vis string
	var repos []string
	var user, noStore, none bool
	at := func(c *cobra.Command) {
		p.flags(c)
		c.Flags().StringVarP(&p.app, "app", "a", "", "for actions, codespaces or dependabot")
		c.Flags().BoolVarP(&user, "user", "u", false, "")
		c.Flags().MarkHidden("user")
	}
	f := map[string]string{"name": "name", "numSelectedRepos": "num_selected_repos", "selectedReposURL": "selected_repositories_url", "updatedAt": "updated_at", "visibility": "visibility"}
	return group("secret <command>", "Values that only workflows can read",
		alias(cmd("list", "List the names of secrets", func(*cobra.Command, []string) error {
			u, err := a.keep(p, "secrets", user)
			if err != nil {
				return err
			}
			return a.show(&o, u+"#secrets", "", f, 1000, []string{"name", "updated"}, func(m M) []any {
				if v := str(m, "visibility"); v != "" {
					return []any{str(m, "name"), a.time(m, "updated_at"), v}
				}
				return []any{str(m, "name"), a.time(m, "updated_at")}
			})
		}, at, o.flags(names(f)...)), "ls"),
		cmd("set [<secret-name>]", "Set a secret", func(c *cobra.Command, args []string) error {
			u, err := a.keep(p, "secrets", user)
			if err != nil {
				return err
			}
			var l [][2]string
			if file != "" {
				s, err := a.file(file)
				if err != nil {
					return err
				}
				l = dotenv(s)
			} else {
				if len(args) == 0 {
					return bad("name the secret, or use --env-file")
				}
				v, err := a.value(c, body, args[0], true)
				if err != nil {
					return err
				}
				l = [][2]string{{args[0], v}}
			}
			var k M
			if err := a.get(u+"/public-key", &k); err != nil {
				return err
			}
			var key [32]byte
			b, err := base64.StdEncoding.DecodeString(str(k, "key"))
			if err != nil || copy(key[:], b) != 32 {
				return errors.New("the key of the server can't be read")
			}
			for _, x := range l {
				s, err := box.SealAnonymous(nil, []byte(x[1]), &key, rand.Reader)
				if err != nil {
					return err
				}
				v := base64.StdEncoding.EncodeToString(s)
				if noStore {
					fmt.Fprintln(a.out, v)
					continue
				}
				in := M{"encrypted_value": v, "key_id": str(k, "key_id")}
				if err := a.share(in, p.org, vis, repos, none); err != nil {
					return err
				}
				if err := a.do("PUT", u+"/"+esc(x[0]), in, nil); err != nil {
					return err
				}
				a.note("Set the secret %s", x[0])
			}
			return nil
		}, at, func(c *cobra.Command) {
			c.Flags().StringVarP(&body, "body", "b", "", "the `value`; read from standard input if left out")
			c.Flags().StringVarP(&file, "env-file", "f", "", "set all that are in this `file`")
			c.Flags().StringVarP(&vis, "visibility", "v", "", "for an organization: all, private or selected")
			c.Flags().StringSliceVarP(&repos, "repos", "r", nil, "for an organization: only these `repositories`")
			c.Flags().BoolVar(&none, "no-repos-selected", false, "for an organization: no repository yet")
			c.Flags().BoolVar(&noStore, "no-store", false, "print the sealed value and store nothing")
		}),
		alias(cmd("delete <secret-name>", "Delete a secret", func(_ *cobra.Command, args []string) error {
			u, err := a.keep(p, "secrets", user)
			if err != nil {
				return err
			}
			if err := a.do("DELETE", u+"/"+esc(args[0]), nil, nil); err != nil {
				return err
			}
			a.note("Deleted the secret %s", args[0])
			return nil
		}, at), "remove"))
}

func (a *app) variables() *cobra.Command {
	var p place
	var o, og output
	var body, file, vis string
	var repos []string
	f := map[string]string{"createdAt": "created_at", "name": "name", "numSelectedRepos": "num_selected_repos", "selectedReposURL": "selected_repositories_url", "updatedAt": "updated_at", "value": "value", "visibility": "visibility"}
	return group("variable <command>", "Values that workflows can read",
		alias(cmd("list", "List variables", func(*cobra.Command, []string) error {
			u, err := a.keep(p, "variables", false)
			if err != nil {
				return err
			}
			return a.show(&o, u+"#variables", "", f, 1000, []string{"name", "value", "updated"}, func(m M) []any {
				return []any{str(m, "name"), str(m, "value"), a.time(m, "updated_at")}
			})
		}, p.flags, o.flags(names(f)...)), "ls"),
		cmd("get <variable-name>", "Show a variable", func(_ *cobra.Command, args []string) error {
			want, err := og.want()
			if err != nil {
				return err
			}
			u, err := a.keep(p, "variables", false)
			if err != nil {
				return err
			}
			var m M
			if err := a.get(u+"/"+esc(args[0]), &m); err != nil {
				return err
			}
			if want != nil {
				x := M{}
				for _, k := range want {
					x[k] = m[f[k]]
				}
				return og.print(a, x)
			}
			fmt.Fprintln(a.out, str(m, "value"))
			return nil
		}, p.flags, og.flags(names(f)...)),
		cmd("set [<variable-name>]", "Set a variable", func(c *cobra.Command, args []string) error {
			u, err := a.keep(p, "variables", false)
			if err != nil {
				return err
			}
			var l [][2]string
			if file != "" {
				s, err := a.file(file)
				if err != nil {
					return err
				}
				l = dotenv(s)
			} else {
				if len(args) == 0 {
					return bad("name the variable, or use --env-file")
				}
				v, err := a.value(c, body, args[0], false)
				if err != nil {
					return err
				}
				l = [][2]string{{args[0], v}}
			}
			for _, x := range l {
				in := M{"name": x[0], "value": x[1]}
				if err := a.share(in, p.org, vis, repos, false); err != nil {
					return err
				}
				err := a.do("PATCH", u+"/"+esc(x[0]), in, nil)
				if notFound(err) {
					err = a.do("POST", u, in, nil)
				}
				if err != nil {
					return err
				}
				a.note("Set the variable %s", x[0])
			}
			return nil
		}, p.flags, func(c *cobra.Command) {
			c.Flags().StringVarP(&body, "body", "b", "", "the `value`; read from standard input if left out")
			c.Flags().StringVarP(&file, "env-file", "f", "", "set all that are in this `file`")
			c.Flags().StringVarP(&vis, "visibility", "v", "", "for an organization: all, private or selected")
			c.Flags().StringSliceVarP(&repos, "repos", "r", nil, "for an organization: only these `repositories`")
		}),
		alias(cmd("delete <variable-name>", "Delete a variable", func(_ *cobra.Command, args []string) error {
			u, err := a.keep(p, "variables", false)
			if err != nil {
				return err
			}
			if err := a.do("DELETE", u+"/"+esc(args[0]), nil, nil); err != nil {
				return err
			}
			a.note("Deleted the variable %s", args[0])
			return nil
		}, p.flags), "remove"))
}

func (a *app) rulesets() *cobra.Command {
	var org string
	var parents, web, def bool
	var limit int
	at := func(c *cobra.Command) {
		c.Flags().StringVarP(&org, "org", "o", "", "of this `organization`")
		c.Flags().BoolVarP(&parents, "parents", "p", true, "those of the organization too")
		c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
	}
	base := func() (string, error) {
		if org != "" {
			return "orgs/" + org, nil
		}
		r, err := a.base()
		return "repos/" + r, err
	}
	rule := func(r M) {
		fmt.Fprintf(a.out, "- %s", strings.ReplaceAll(str(r, "type"), "_", " "))
		if p, _ := r["parameters"].(map[string]any); len(p) > 0 {
			var l []string
			for _, k := range sorted(p) {
				b, _ := json.Marshal(p[k])
				l = append(l, fmt.Sprintf("%s: %s", strings.ReplaceAll(k, "_", " "), b))
			}
			fmt.Fprintf(a.out, " (%s)", strings.Join(l, ", "))
		}
		fmt.Fprintln(a.out)
	}
	return alias(group("ruleset <command>", "Look at rules for branches and tags",
		alias(cmd("list", "List sets of rules", func(*cobra.Command, []string) error {
			b, err := base()
			if err != nil {
				return err
			}
			if web {
				s, _ := a.site()
				return a.open(s.url + "/" + strings.TrimPrefix(b, "repos/") + "/settings/rules")
			}
			l, err := a.list(b+"/rulesets?includes_parents="+fmt.Sprint(parents), "", limit)
			if err != nil {
				return err
			}
			if len(l) == 0 {
				return a.nothing("There are no rules")
			}
			t := a.table("id", "name", "source", "status", "target")
			for _, m := range l {
				t.row(str(m, "id"), str(m, "name"), str(m, "source")+" ("+strings.ToLower(str(m, "source_type"))+")", str(m, "enforcement"), str(m, "target"))
			}
			t.print()
			return nil
		}, at, func(c *cobra.Command) { c.Flags().IntVarP(&limit, "limit", "L", 30, "how many at most") }), "ls"),
		cmd("view <ruleset-id>", "Show a set of rules", func(_ *cobra.Command, args []string) error {
			b, err := base()
			if err != nil {
				return err
			}
			var m M
			if err := a.get(b+"/rulesets/"+esc(args[0]), &m); err != nil {
				return err
			}
			if web {
				return a.open(str(m, "_links", "html", "href"))
			}
			fmt.Fprintf(a.out, "\n%s\nID: %s\nSource: %s (%s)\nEnforcement: %s\n", a.bold(str(m, "name")), str(m, "id"), str(m, "source"), str(m, "source_type"), str(m, "enforcement"))
			if v := str(m, "current_user_can_bypass"); v != "" && v != "never" {
				fmt.Fprintf(a.out, "You can go around it: %s\n", v)
			}
			if c, _ := m["conditions"].(map[string]any); len(c) > 0 {
				fmt.Fprintf(a.out, "\n%s\n", a.bold("Conditions"))
				for _, k := range sorted(c) {
					x, _ := json.Marshal(c[k])
					fmt.Fprintf(a.out, "- %s: %s\n", strings.ReplaceAll(k, "_", " "), x)
				}
			}
			fmt.Fprintf(a.out, "\n%s\n", a.bold("Rules"))
			for _, r := range objs(m, "rules") {
				rule(r)
			}
			return nil
		}, at),
		cmd("check [<branch>]", "Show the rules for a branch", func(_ *cobra.Command, args []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			b := first(args)
			if def {
				var m M
				if err := a.get("repos/"+repo, &m); err != nil {
					return err
				}
				b = str(m, "default_branch")
			}
			if b == "" {
				if b, err = currentBranch(); err != nil {
					return err
				}
			}
			if web {
				return a.webPage("/settings/rules")
			}
			l, err := a.list("repos/"+repo+"/rules/branches/"+escPath(b), "", 1000)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "%s for %s in %s\n\n", count(int64(len(l)), "rule"), b, repo)
			for _, r := range l {
				rule(r)
			}
			return nil
		}, func(c *cobra.Command) {
			c.Flags().BoolVar(&def, "default", false, "for the default branch")
			c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
		})), "rs")
}

func (a *app) discussions() *cobra.Command {
	fields := map[string]string{"answer": "answer{id,url,author{login}}", "answerChosenAt": "", "author": "author{login}", "body": "", "category": "category{id,name,emoji,slug}", "closed": "", "closedAt": "", "comments": "comments(first:100){nodes{id,author{login},body,createdAt,isAnswer,url,replies(first:100){nodes{id,author{login},body,createdAt,url}}}}", "createdAt": "", "id": "", "isAnswered": "", "labels": "labels(first:50){nodes{id,name,color,description}}", "locked": "", "number": "", "stateReason": "", "title": "", "updatedAt": "", "upvoteCount": "", "url": ""}
	var o, ov output
	var limit int
	var category, state, title, reason, replyTo string
	var answered, web, all bool
	var labels []string
	var t, tc text
	find := func(s, sel string) (string, M, error) {
		repo, n, err := a.thing(s)
		if err != nil {
			return "", nil, err
		}
		ow, r, _ := strings.Cut(repo, "/")
		var v struct{ Repository struct{ Discussion M } }
		if err := a.graphql("query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){discussion(number:$n)"+sel+"}}", M{"o": ow, "r": r, "n": n}, &v); err != nil {
			return "", nil, err
		}
		if v.Repository.Discussion == nil {
			return "", nil, fmt.Errorf("there is no discussion %d in %s", n, repo)
		}
		return repo, shape(v.Repository.Discussion), nil
	}
	cat := func(repo, name string) (repoID, id string, err error) {
		ow, r, _ := strings.Cut(repo, "/")
		var v M
		if err := a.graphql("query($o:String!,$r:String!){repository(owner:$o,name:$r){id,discussionCategories(first:100){nodes{id,name,slug}}}}", M{"o": ow, "r": r}, &v); err != nil {
			return "", "", err
		}
		var l []string
		for _, c := range objs(v, "repository", "discussionCategories", "nodes") {
			if strings.EqualFold(str(c, "name"), name) || strings.EqualFold(str(c, "slug"), name) {
				return str(v, "repository", "id"), str(c, "id"), nil
			}
			l = append(l, str(c, "name"))
		}
		return "", "", fmt.Errorf("there is no category %q; there are %s", name, strings.Join(l, ", "))
	}
	act := func(use, short, m, in string, vars func(M)) *cobra.Command {
		return cmd(use, short, func(_ *cobra.Command, args []string) error {
			_, d, err := find(args[0], "{id}")
			if err != nil {
				return err
			}
			v := M{"i": d["id"]}
			if vars != nil {
				vars(v)
			}
			return a.graphql(m, v, nil)
		})
	}
	return group("discussion <command>", "Work with discussions",
		alias(cmd("list", "List discussions", func(c *cobra.Command, _ []string) error {
			want, err := o.want()
			if err != nil {
				return err
			}
			if web {
				return a.webPage("/discussions")
			}
			repo, err := a.base()
			if err != nil {
				return err
			}
			ow, r, _ := strings.Cut(repo, "/")
			sel := want
			if want == nil {
				sel = []string{"number", "title", "category", "isAnswered", "updatedAt", "closed"}
			}
			v := M{"o": ow, "r": r, "n": min(100, limit)}
			switch state {
			case "open":
				v["s"] = []string{"OPEN"}
			case "closed":
				v["s"] = []string{"CLOSED"}
			case "all":
			default:
				return bad("--state is open, closed or all")
			}
			if category != "" {
				if _, v["c"], err = cat(repo, category); err != nil {
					return err
				}
			}
			if c.Flags().Changed("answered") {
				v["a"] = answered
			}
			var x M
			if err := a.graphql("query($o:String!,$r:String!,$n:Int!,$c:ID,$s:[DiscussionState!],$a:Boolean){repository(owner:$o,name:$r){discussions(first:$n,categoryId:$c,states:$s,answered:$a){nodes"+ask(fields, sel)+"}}}", v, &x); err != nil {
				return err
			}
			l := objs(x, "repository", "discussions", "nodes")
			for i := range l {
				l[i] = shape(l[i])
			}
			if want != nil {
				return o.print(a, l)
			}
			if len(l) == 0 {
				return a.nothing("There are no discussions")
			}
			tb := a.table("id", "title", "category", "answered", "updated")
			for _, d := range l {
				tb.row(paintCell(map[bool]string{true: "35", false: "32"}[yes(d, "closed")], "#"+str(d, "number")), str(d, "title"), str(d, "category", "name"), map[bool]string{true: "✓"}[yes(d, "isAnswered")], a.time(d, "updatedAt"))
			}
			tb.print()
			return nil
		}, o.flags(names(fields)...), func(c *cobra.Command) {
			f := c.Flags()
			f.IntVarP(&limit, "limit", "L", 30, "how many at most")
			f.StringVarP(&category, "category", "c", "", "in this `category`")
			f.StringVarP(&state, "state", "s", "open", "open, closed or all")
			f.BoolVar(&answered, "answered", false, "with an answer, or with =false without")
			f.BoolVarP(&web, "web", "w", false, "show them in a browser")
		}), "ls"),
		cmd("view <number>", "Show a discussion", func(_ *cobra.Command, args []string) error {
			want, err := ov.want()
			if err != nil {
				return err
			}
			sel := want
			if want == nil {
				sel = []string{"number", "title", "author", "body", "category", "createdAt", "comments", "url", "isAnswered", "closed"}
			}
			repo, d, err := find(args[0], ask(fields, sel))
			if err != nil {
				return err
			}
			if web {
				return a.open(str(d, "url"))
			}
			if want != nil {
				return ov.print(a, pick(d, want))
			}
			a.page()
			cs := objs(d, "comments")
			if !a.tty {
				fmt.Fprintf(a.out, "title:\t%s\ncategory:\t%s\nauthor:\t%s\nanswered:\t%v\ncomments:\t%d\nnumber:\t%s\n--\n%s\n", str(d, "title"), str(d, "category", "name"), str(d, "author", "login"), yes(d, "isAnswered"), len(cs), str(d, "number"), str(d, "body"))
			} else {
				fmt.Fprintf(a.out, "%s %s\n%s, started by %s %s, %s\n", a.bold(str(d, "title")), a.dim(repo+"#"+str(d, "number")), str(d, "category", "name"), str(d, "author", "login"), ago(when(d, "createdAt")), count(int64(len(cs)), "comment"))
				a.prose(str(d, "body"))
			}
			if all {
				for _, c := range cs {
					if yes(c, "isAnswer") {
						fmt.Fprintln(a.out, a.good("✓ The answer"))
					}
					a.said([]M{c})
					a.said(objs(c, "replies"))
				}
			}
			return nil
		}, ov.flags(names(fields)...), func(c *cobra.Command) {
			c.Flags().BoolVarP(&all, "comments", "c", false, "show the comments")
			c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
		}),
		alias(cmd("create", "Start a discussion", func(*cobra.Command, []string) error {
			repo, err := a.base()
			if err != nil {
				return err
			}
			if title == "" || category == "" {
				return bad("--title and --category are needed")
			}
			body, err := t.read(a, "")
			if err != nil {
				return err
			}
			rid, cid, err := cat(repo, category)
			if err != nil {
				return err
			}
			var v M
			if err := a.graphql("mutation($r:ID!,$c:ID!,$t:String!,$b:String!){createDiscussion(input:{repositoryId:$r,categoryId:$c,title:$t,body:$b}){discussion{id,url}}}", M{"r": rid, "c": cid, "t": title, "b": body}, &v); err != nil {
				return err
			}
			for _, l := range labels {
				var m M
				if err := a.get("repos/"+repo+"/labels/"+esc(l), &m); err != nil {
					return err
				}
				if err := a.graphql("mutation($i:ID!,$l:[ID!]!){addLabelsToLabelable(input:{labelableId:$i,labelIds:$l}){clientMutationId}}", M{"i": str(v, "createDiscussion", "discussion", "id"), "l": []any{m["node_id"]}}, nil); err != nil {
					return err
				}
			}
			fmt.Fprintln(a.out, str(v, "createDiscussion", "discussion", "url"))
			return nil
		}, t.flags("discussion"), t.withEditor, func(c *cobra.Command) {
			c.Flags().StringVarP(&title, "title", "t", "", "`title` of the discussion")
			c.Flags().StringVarP(&category, "category", "c", "", "in this `category`")
			c.Flags().StringSliceVarP(&labels, "label", "l", nil, "add this `label`")
		}), "new"),
		cmd("comment <number>", "Write a comment", func(_ *cobra.Command, args []string) error {
			_, d, err := find(args[0], "{id}")
			if err != nil {
				return err
			}
			b, err := tc.read(a, "")
			if err != nil {
				return err
			}
			in := M{"i": d["id"], "b": b}
			if replyTo != "" {
				in["r"] = replyTo
			}
			var v M
			if err := a.graphql("mutation($i:ID!,$b:String!,$r:ID){addDiscussionComment(input:{discussionId:$i,body:$b,replyToId:$r}){comment{url}}}", in, &v); err != nil {
				return err
			}
			fmt.Fprintln(a.out, str(v, "addDiscussionComment", "comment", "url"))
			return nil
		}, tc.flags("comment"), tc.withEditor, func(c *cobra.Command) {
			c.Flags().StringVar(&replyTo, "reply-to", "", "answer the comment with this `id`")
		}),
		func() *cobra.Command {
			c := act("close <number>", "Close a discussion", "mutation($i:ID!,$r:DiscussionCloseReason){closeDiscussion(input:{discussionId:$i,reason:$r}){clientMutationId}}", "", func(v M) {
				v["r"] = strings.ToUpper(or(reason, "resolved"))
			})
			c.Flags().StringVarP(&reason, "reason", "r", "resolved", "resolved, outdated or duplicate")
			return c
		}(),
		act("reopen <number>", "Open it again", "mutation($i:ID!){reopenDiscussion(input:{discussionId:$i}){clientMutationId}}", "", nil),
		act("delete <number>", "Delete a discussion", "mutation($i:ID!){deleteDiscussion(input:{id:$i}){clientMutationId}}", "", nil),
	)
}

var reCommit = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

func (a *app) browse() *cobra.Command {
	var no, wiki, projects, releases, set, blame, flows bool
	var branch, commit string
	return cmd("browse [<number> | <path> | <commit>]", "Open the repository in a browser", func(c *cobra.Command, args []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		s, _ := a.site()
		u := s.url + "/" + repo
		x := first(args)
		if c.Flags().Changed("commit") && commit == "" {
			if commit, err = git("rev-parse", "HEAD"); err != nil {
				return err
			}
		}
		switch {
		case wiki:
			u += "/wiki"
		case projects:
			u += "/projects"
		case releases:
			u += "/releases"
		case set:
			u += "/settings"
		case flows:
			u += "/actions"
		case x == "" && commit != "":
			u += "/commit/" + commit
		case x == "" && branch != "":
			u += "/tree/" + escPath(branch)
		case x == "":
		case strings.IndexFunc(strings.TrimPrefix(x, "#"), func(r rune) bool { return r < '0' || r > '9' }) < 0:
			u += "/issues/" + strings.TrimPrefix(x, "#")
		case reCommit.MatchString(x):
			u += "/commit/" + x
		default:
			p, line, _ := strings.Cut(x, ":")
			if d, err := git("rev-parse", "--show-prefix"); err == nil && a.repo == "" {
				p = path.Join(d, p)
			}
			ref := or(commit, branch)
			if ref == "" {
				var m M
				if err := a.get("repos/"+repo, &m); err != nil {
					return err
				}
				ref = str(m, "default_branch")
			}
			kind := map[bool]string{true: "blame", false: "blob"}[blame]
			if strings.HasSuffix(x, "/") {
				kind = "tree"
			}
			u += "/" + kind + "/" + escPath(ref) + "/" + escPath(p)
			if line != "" {
				f, t, ok := strings.Cut(line, "-")
				if u += "#L" + f; ok {
					u += "-L" + t
				}
			}
		}
		if no {
			fmt.Fprintln(a.out, u)
			return nil
		}
		return a.open(u)
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVarP(&no, "no-browser", "n", false, "print the address instead")
		f.BoolVarP(&wiki, "wiki", "w", false, "the wiki")
		f.BoolVarP(&projects, "projects", "p", false, "the projects")
		f.BoolVarP(&releases, "releases", "r", false, "the releases")
		f.BoolVarP(&set, "settings", "s", false, "the settings")
		f.BoolVarP(&flows, "actions", "a", false, "the workflows")
		f.BoolVar(&blame, "blame", false, "who wrote each line")
		f.StringVarP(&branch, "branch", "b", "", "at this `branch`")
		f.StringVarP(&commit, "commit", "c", "", "at this `commit`; the one here if none is named")
		f.Lookup("commit").NoOptDefVal = "HEAD"
	})
}

// snippets are called gists by those who come from elsewhere.
func (a *app) snippets() *cobra.Command {
	var desc, name, file, add, remove, filter string
	var public, web, raw, files, yes, secret, content bool
	var limit int
	host := func(c *cobra.Command) { c.Flags().StringVar(&a.host, "hostname", "", "the `host`") }
	id := func(s string) string { return path.Base(strings.TrimSuffix(s, "/")) }
	get := func(s string) (M, error) {
		var m M
		return m, a.get("gists/"+esc(id(s)), &m)
	}
	show := func(m M) error {
		fs, _ := m["files"].(map[string]any)
		if file != "" {
			f, ok := fs[file]
			if !ok {
				return fmt.Errorf("it has no file %s", file)
			}
			fmt.Fprint(a.out, str(f, "content"))
			return nil
		}
		if files {
			for _, k := range sorted(fs) {
				fmt.Fprintln(a.out, k)
			}
			return nil
		}
		a.page()
		if d := str(m, "description"); d != "" && !raw {
			fmt.Fprintf(a.out, "%s\n\n", a.bold(d))
		}
		for i, k := range sorted(fs) {
			if len(fs) > 1 {
				if i > 0 {
					fmt.Fprintln(a.out)
				}
				fmt.Fprintf(a.out, "%s\n\n", a.cool(k))
			}
			fmt.Fprintln(a.out, strings.TrimSuffix(str(fs[k], "content"), "\n"))
		}
		return nil
	}
	c := group("snippet <command>", "Work with snippets",
		alias(cmd("create [<files>...]", "Share files as a snippet", func(_ *cobra.Command, args []string) error {
			fs := M{}
			if len(args) == 0 {
				args = []string{"-"}
			}
			for _, f := range args {
				l := []string{f}
				if f != "-" {
					if l, _ = filepath.Glob(f); len(l) == 0 {
						return fmt.Errorf("there is no file %s", f)
					}
				}
				for _, x := range l {
					s, err := a.file(x)
					if err != nil {
						return err
					}
					if strings.TrimSpace(s) == "" {
						return fmt.Errorf("%s is empty", x)
					}
					n := filepath.Base(x)
					if x == "-" {
						n = or(name, "snippet.txt")
					}
					fs[n] = M{"content": s}
				}
			}
			var m M
			if err := a.do("POST", "gists", M{"description": desc, "public": public, "files": fs}, &m); err != nil {
				return err
			}
			if web {
				return a.open(str(m, "html_url"))
			}
			fmt.Fprintln(a.out, str(m, "html_url"))
			return nil
		}, func(c *cobra.Command) {
			c.Flags().StringVarP(&desc, "desc", "d", "", "what it is")
			c.Flags().BoolVarP(&public, "public", "p", false, "list it for everybody")
			c.Flags().StringVarP(&name, "filename", "f", "", "`name` of a file from standard input")
			c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
		}), "new"),
		alias(cmd("list", "List your snippets", func(*cobra.Command, []string) error {
			l, err := a.list("gists", "", 1000)
			if err != nil {
				return err
			}
			re := regexp.MustCompile("(?i)")
			if filter != "" {
				if re, err = regexp.Compile("(?i)" + filter); err != nil {
					return err
				}
			}
			t := a.table("id", "description", "files", "visibility", "updated")
			for _, m := range l {
				if len(t.rows) >= limit || public && !yes2(m, "public") || secret && yes2(m, "public") {
					continue
				}
				fs, _ := m["files"].(map[string]any)
				hit := re.MatchString(str(m, "description"))
				for _, k := range sorted(fs) {
					hit = hit || re.MatchString(k)
				}
				if !hit && content {
					if x, err := get(str(m, "id")); err == nil {
						y, _ := x["files"].(map[string]any)
						for _, f := range y {
							hit = hit || re.MatchString(str(f, "content"))
						}
					}
				}
				if !hit {
					continue
				}
				d := str(m, "description")
				if d == "" {
					d = first(sorted(fs))
				}
				t.row(paintCell("", str(m, "id")), cell{text: d, color: "1"}, count(int64(len(fs)), "file"), paintCell(map[bool]string{true: "32", false: "31"}[yes2(m, "public")], map[bool]string{true: "public", false: "secret"}[yes2(m, "public")]), a.time(m, "updated_at"))
			}
			t.print()
			return nil
		}, func(c *cobra.Command) {
			f := c.Flags()
			f.IntVarP(&limit, "limit", "L", 10, "how many at most")
			f.BoolVar(&public, "public", false, "only public ones")
			f.BoolVar(&secret, "secret", false, "only secret ones")
			f.StringVar(&filter, "filter", "", "that match this `expression`")
			f.BoolVar(&content, "include-content", false, "with --filter, look into the files too")
		}), "ls"),
		cmd("view <id>", "Show a snippet", func(_ *cobra.Command, args []string) error {
			m, err := get(args[0])
			if err != nil {
				return err
			}
			if web {
				return a.open(str(m, "html_url"))
			}
			return show(m)
		}, func(c *cobra.Command) {
			c.Flags().StringVarP(&file, "filename", "f", "", "only this `file`")
			c.Flags().BoolVar(&files, "files", false, "only the names of the files")
			c.Flags().BoolVarP(&raw, "raw", "r", false, "without the description")
			c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
		}),
		cmd("edit <id> [<filename>]", "Change a snippet", func(c *cobra.Command, args []string) error {
			m, err := get(args[0])
			if err != nil {
				return err
			}
			in, fs := M{}, M{}
			if c.Flags().Changed("desc") {
				in["description"] = desc
			}
			have, _ := m["files"].(map[string]any)
			switch {
			case add != "":
				src := add
				if len(args) > 1 {
					src = args[1]
				}
				s, err := a.file(src)
				if err != nil {
					return err
				}
				fs[filepath.Base(add)] = M{"content": s}
			case remove != "":
				if have[remove] == nil {
					return fmt.Errorf("it has no file %s", remove)
				}
				fs[remove] = nil
			case file != "" || len(args) > 1 || len(in) == 0:
				n := or(file, first(sorted(have)))
				if have[n] == nil {
					return fmt.Errorf("it has no file %s", n)
				}
				s := ""
				if len(args) > 1 {
					s, err = a.file(args[1])
				} else {
					s, err = a.edit(str(have[n], "content"))
				}
				if err != nil {
					return err
				}
				fs[n] = M{"content": s}
			}
			if len(fs) > 0 {
				in["files"] = fs
			}
			return a.do("PATCH", "gists/"+str(m, "id"), in, nil)
		}, func(c *cobra.Command) {
			c.Flags().StringVarP(&desc, "desc", "d", "", "what it is")
			c.Flags().StringVarP(&add, "add", "a", "", "add this `file`")
			c.Flags().StringVarP(&remove, "remove", "r", "", "remove this `file`")
			c.Flags().StringVarP(&file, "filename", "f", "", "change this `file`")
		}),
		cmd("rename <id> <old-filename> <new-filename>", "Rename a file", func(_ *cobra.Command, args []string) error {
			return a.do("PATCH", "gists/"+esc(id(args[0])), M{"files": M{args[1]: M{"filename": args[2]}}}, nil)
		}),
		cmd("delete <id>", "Delete a snippet", func(_ *cobra.Command, args []string) error {
			if err := a.sure(yes, "--yes", "Delete the snippet %s?", id(args[0])); err != nil {
				return err
			}
			return a.do("DELETE", "gists/"+esc(id(args[0])), nil, nil)
		}, func(c *cobra.Command) { c.Flags().BoolVar(&yes, "yes", false, "don't ask") }),
		cmd("clone <id> [<directory>]", "Clone a snippet", func(c *cobra.Command, args []string) error {
			args, more := afterDash(c, args)
			m, err := get(args[0])
			if err != nil {
				return err
			}
			return a.gitRun(append(append([]string{"clone"}, more...), append([]string{str(m, "git_pull_url")}, args[1:]...)...)...)
		}))
	c.Aliases = []string{"gist"}
	for _, x := range c.Commands() {
		host(x)
	}
	return c
}

func (a *app) orgs() *cobra.Command {
	var limit int
	return group("org <command>", "Work with organizations", alias(cmd("list", "List your organizations", func(*cobra.Command, []string) error {
		l, err := a.list("user/orgs", "", limit)
		if err != nil {
			return err
		}
		for _, m := range l {
			fmt.Fprintln(a.out, str(m, "login"))
		}
		return nil
	}, func(c *cobra.Command) { c.Flags().IntVarP(&limit, "limit", "L", 30, "how many at most") }), "ls"))
}

func (a *app) sshKeys() *cobra.Command {
	var title, kind string
	var yes bool
	return group("ssh-key <command>", "Work with your SSH keys",
		alias(cmd("list", "List them", func(*cobra.Command, []string) error {
			t := a.table("title", "id", "key", "type", "added")
			for _, x := range [][2]string{{"user/keys", "authentication"}, {"user/ssh_signing_keys", "signing"}} {
				l, err := a.list(x[0], "", 1000)
				if err != nil {
					a.warn("%v", err)
					continue
				}
				for _, m := range l {
					if a.tty {
						t.row(str(m, "title"), str(m, "id"), str(m, "key"), x[1], a.time(m, "created_at"))
					} else {
						t.row(str(m, "title"), str(m, "key"), str(m, "created_at"), str(m, "id"), x[1])
					}
				}
			}
			t.print()
			return nil
		}), "ls"),
		cmd("add [<key-file>]", "Add a key", func(_ *cobra.Command, args []string) error {
			k, err := a.file(or(first(args), "-"))
			if err != nil {
				return err
			}
			p := map[string]string{"authentication": "user/keys", "signing": "user/ssh_signing_keys"}[kind]
			if p == "" {
				return bad("--type is authentication or signing")
			}
			if err := a.do("POST", p, M{"title": title, "key": strings.TrimSpace(k)}, nil); err != nil {
				return err
			}
			a.note("Added the key")
			return nil
		}, func(c *cobra.Command) {
			c.Flags().StringVarP(&title, "title", "t", "", "`name` of the key")
			c.Flags().StringVar(&kind, "type", "authentication", "authentication or signing")
		}),
		cmd("delete <id>", "Remove a key", func(_ *cobra.Command, args []string) error {
			if err := a.sure(yes, "--yes", "Remove the key %s?", args[0]); err != nil {
				return err
			}
			err := a.do("DELETE", "user/keys/"+esc(args[0]), nil, nil)
			if notFound(err) {
				err = a.do("DELETE", "user/ssh_signing_keys/"+esc(args[0]), nil, nil)
			}
			return err
		}, func(c *cobra.Command) { c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask") }))
}

func (a *app) gpgKeys() *cobra.Command {
	var title string
	var yes bool
	return group("gpg-key <command>", "Work with your GPG keys",
		alias(cmd("list", "List them", func(*cobra.Command, []string) error {
			l, err := a.list("user/gpg_keys", "", 1000)
			if err != nil {
				return err
			}
			t := a.table("email", "key id", "added", "expires")
			for _, m := range l {
				t.row(logins(objs(m, "emails"), "email"), str(m, "key_id"), a.time(m, "created_at"), or(str(m, "expires_at"), "Never"))
			}
			t.print()
			return nil
		}), "ls"),
		cmd("add [<key-file>]", "Add a key", func(_ *cobra.Command, args []string) error {
			k, err := a.file(or(first(args), "-"))
			if err != nil {
				return err
			}
			return a.do("POST", "user/gpg_keys", M{"name": title, "armored_public_key": k}, nil)
		}, func(c *cobra.Command) { c.Flags().StringVarP(&title, "title", "t", "", "`name` of the key") }),
		cmd("delete <key-id>", "Remove a key", func(_ *cobra.Command, args []string) error {
			l, err := a.list("user/gpg_keys", "", 1000)
			if err != nil {
				return err
			}
			for _, m := range l {
				if strings.EqualFold(str(m, "key_id"), args[0]) || str(m, "id") == args[0] {
					if err := a.sure(yes, "--yes", "Remove the key %s?", args[0]); err != nil {
						return err
					}
					return a.do("DELETE", "user/gpg_keys/"+str(m, "id"), nil, nil)
				}
			}
			return fmt.Errorf("there is no key %s", args[0])
		}, func(c *cobra.Command) { c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask") }))
}

func (a *app) status() *cobra.Command {
	var org string
	var exclude []string
	return cmd("status", "Show what waits for you, in all repositories", func(*cobra.Command, []string) error {
		more := qualify("org", org)
		for _, e := range exclude {
			more += " -repo:" + e
		}
		part := func(title string, l [][2]string) {
			fmt.Fprintln(a.out, a.bold(title))
			for _, x := range l {
				fmt.Fprintf(a.out, "  %s  %s\n", a.cool(x[0]), x[1])
			}
			if len(l) == 0 {
				fmt.Fprintln(a.out, a.dim("  Nothing"))
			}
			fmt.Fprintln(a.out)
		}
		for _, x := range [][3]string{{"Issues given to you", "Issue", "is:issue is:open assignee:@me"}, {"Pull requests given to you", "PullRequest", "is:pr is:open assignee:@me"}, {"Waiting for your review", "PullRequest", "is:pr is:open review-requested:@me"}} {
			l, _, err := a.found(x[1], x[2]+more, "{number,title,repository{nameWithOwner}}", 10)
			if err != nil {
				return err
			}
			var rows [][2]string
			for _, m := range l {
				rows = append(rows, [2]string{str(m, "repository", "nameWithOwner") + "#" + str(m, "number"), str(m, "title")})
			}
			part(x[0], rows)
		}
		l, err := a.list("notifications", "", 100)
		if err != nil {
			return err
		}
		var rows [][2]string
		for _, m := range l {
			r := str(m, "repository", "full_name")
			if (str(m, "reason") == "mention" || str(m, "reason") == "team_mention") && !slices.Contains(exclude, r) && (org == "" || strings.HasPrefix(r, org+"/")) && len(rows) < 10 {
				rows = append(rows, [2]string{r + "#" + path.Base(str(m, "subject", "url")), str(m, "subject", "title")})
			}
		}
		part("You were called", rows)
		return nil
	}, func(c *cobra.Command) {
		c.Flags().StringVarP(&org, "org", "o", "", "only in this `organization`")
		c.Flags().StringSliceVarP(&exclude, "exclude", "e", nil, "leave out this `repository`")
	})
}

func (a *app) api() *cobra.Command {
	var method, input, jq, tpl, cache string
	var raw, fields, heads, previews []string
	var include, pages, silent, slurp, verbose bool
	return cmd("api <endpoint>", "Make a request to the API", func(c *cobra.Command, args []string) error {
		p := args[0]
		for _, k := range []string{"{owner}", "{repo}", "{branch}", ":owner", ":repo", ":branch"} {
			if !strings.Contains(p, k) && !slices.ContainsFunc(append(raw, fields...), func(s string) bool { return strings.Contains(s, "{owner}") || strings.Contains(s, "{repo}") }) {
				continue
			}
			var v string
			if strings.Contains(k, "branch") {
				b, err := currentBranch()
				if err != nil {
					return err
				}
				v = b
			} else {
				r, err := a.base()
				if err != nil {
					return err
				}
				o, n, _ := strings.Cut(r, "/")
				v = map[bool]string{true: o, false: n}[strings.Contains(k, "owner")]
			}
			p = strings.ReplaceAll(p, k, v)
			for i := range fields {
				if strings.HasPrefix(k, "{") {
					fields[i] = strings.ReplaceAll(fields[i], k, v)
				}
			}
		}
		s, err := a.site()
		if err != nil {
			return err
		}
		body := M{}
		for _, f := range raw {
			k, v, ok := strings.Cut(f, "=")
			if !ok {
				return bad("a field is written key=value")
			}
			if err := put(body, k, v); err != nil {
				return err
			}
		}
		for _, f := range fields {
			k, v, ok := strings.Cut(f, "=")
			if !ok {
				if strings.HasSuffix(f, "[]") {
					if err := put(body, f, nil); err != nil {
						return err
					}
					continue
				}
				return bad("a field is written key=value")
			}
			var x any = v
			switch {
			case v == "true", v == "false":
				x = v == "true"
			case v == "null":
				x = nil
			case strings.HasPrefix(v, "@"):
				if x, err = a.file(v[1:]); err != nil {
					return err
				}
			default:
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					x = n
				}
			}
			if err := put(body, k, x); err != nil {
				return err
			}
		}
		h := http.Header{}
		for _, x := range heads {
			k, v, ok := strings.Cut(x, ":")
			if !ok {
				return bad("a header is written \"key: value\"")
			}
			h.Add(strings.TrimSpace(k), strings.TrimSpace(v))
		}
		for _, x := range previews {
			h.Set("Accept", "application/vnd.github."+x+"-preview+json")
		}
		graph := p == "graphql"
		u := p
		if graph {
			u = s.graph()
			q := M{}
			for k, v := range body {
				if k != "query" && k != "operationName" {
					q[k] = v
					delete(body, k)
				}
			}
			if len(q) > 0 {
				body["variables"] = q
			}
		}
		if method == "" {
			method = "GET"
			if len(body) > 0 || input != "" {
				method = "POST"
			}
		}
		var data []byte
		if input != "" {
			b, err := a.file(input)
			if err != nil {
				return err
			}
			data = []byte(b)
		}
		if len(body) > 0 && (method == "GET" || input != "") {
			q := url.Values{}
			for k, v := range body {
				if l, ok := v.([]any); ok {
					for _, x := range l {
						q.Add(k+"[]", fmt.Sprint(x))
					}
				} else {
					q.Set(k, fmt.Sprint(v))
				}
			}
			u += map[bool]string{true: "&", false: "?"}[strings.Contains(u, "?")] + q.Encode()
		} else if len(body) > 0 {
			if data, err = json.Marshal(body); err != nil {
				return err
			}
		}
		if pages && method == "GET" && !graph && !strings.Contains(u, "per_page=") {
			u += map[bool]string{true: "&", false: "?"}[strings.Contains(u, "?")] + "per_page=100"
		}
		var all []any
		for {
			var r io.Reader
			if data != nil {
				r = bytes.NewReader(data)
			}
			if verbose {
				fmt.Fprintf(a.err, "> %s %s\n", method, u)
				if data != nil {
					fmt.Fprintf(a.err, "%s\n", data)
				}
			}
			x, err := a.send(method, u, r, h)
			if err != nil {
				return err
			}
			b, err := io.ReadAll(x.Body)
			x.Body.Close()
			if err != nil {
				return err
			}
			if include || verbose {
				fmt.Fprintf(a.out, "%s %s\n", x.Proto, x.Status)
				for _, k := range sorted(x.Header) {
					fmt.Fprintf(a.out, "%s: %s\n", k, strings.Join(x.Header[k], ", "))
				}
				fmt.Fprintln(a.out)
			}
			var v any
			isJSON := strings.Contains(x.Header.Get("Content-Type"), "json") && decode(bytes.NewReader(b), &v) == nil
			wrong := x.StatusCode >= 300
			if graph && isJSON && len(list(v, "errors")) > 0 {
				wrong = true
			}
			if wrong {
				if !silent {
					a.out.Write(b)
				}
				msg := str(v, "message")
				if graph {
					msg = logins(objs(v, "errors"), "message")
				}
				fmt.Fprintf(a.err, "\nmerg: %s (HTTP %d)\n", or(msg, http.StatusText(x.StatusCode)), x.StatusCode)
				return quiet(1)
			}
			switch {
			case silent:
			case slurp && isJSON:
				all = append(all, v)
			case isJSON && (jq != "" || tpl != ""):
				if err := a.printJSON(v, jq, tpl); err != nil {
					return err
				}
			case isJSON && a.tty:
				var o bytes.Buffer
				json.Indent(&o, bytes.TrimSpace(b), "", "  ")
				o.WriteByte('\n')
				a.out.Write(o.Bytes())
			default:
				a.out.Write(b)
			}
			if !pages {
				break
			}
			if graph {
				i := findPage(at(v, "data"))
				if i == "" {
					break
				}
				q, _ := body["variables"].(M)
				if q == nil {
					q = M{}
				}
				q["endCursor"] = i
				body["variables"] = q
				data, _ = json.Marshal(body)
				continue
			}
			if u = nextPage(x.Header.Get("Link")); u == "" {
				break
			}
		}
		if slurp {
			return a.printJSON(all, jq, tpl)
		}
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&method, "method", "X", "", "`method` of the request")
		f.StringArrayVarP(&raw, "raw-field", "f", nil, "a text as `key=value`")
		f.StringArrayVarP(&fields, "field", "F", nil, "a value as `key=value`: numbers, true, false, null and @file are understood")
		f.StringArrayVarP(&heads, "header", "H", nil, "a header as `key:value`")
		f.StringSliceVarP(&previews, "preview", "p", nil, "")
		f.MarkHidden("preview")
		f.BoolVarP(&include, "include", "i", false, "show the status and headers too")
		f.BoolVar(&pages, "paginate", false, "read all pages")
		f.BoolVar(&slurp, "slurp", false, "with --paginate, one array around all pages")
		f.StringVar(&input, "input", "", "send this `file`, or - for standard input")
		f.StringVarP(&jq, "jq", "q", "", "filter the answer with a jq `expression`")
		f.StringVarP(&tpl, "template", "t", "", "print the answer with a Go `template`")
		f.BoolVar(&silent, "silent", false, "don't print the answer")
		f.BoolVar(&verbose, "verbose", false, "show the request too")
		f.StringVar(&cache, "cache", "", "")
		f.MarkHidden("cache")
		f.StringVar(&a.host, "hostname", "", "the `host`")
		f.StringVarP(&a.repo, "repo", "R", "", "")
		f.MarkHidden("repo")
	})
}

// findPage looks for the cursor of the next page in an answer.
func findPage(v any) string {
	switch x := v.(type) {
	case map[string]any:
		if p, ok := x["pageInfo"].(map[string]any); ok && yes(p, "hasNextPage") {
			return str(p, "endCursor")
		}
		for _, k := range sorted(x) {
			if s := findPage(x[k]); s != "" {
				return s
			}
		}
	case []any:
		for _, y := range x {
			if s := findPage(y); s != "" {
				return s
			}
		}
	}
	return ""
}

var reKey = regexp.MustCompile(`^([^\[]+)((?:\[[^\]]*\])*)$`)

var reSub = regexp.MustCompile(`\[([^\]]*)\]`)

// put stores a value under a key such as a[b][] in an object.
func put(m M, key string, v any) error {
	x := reKey.FindStringSubmatch(key)
	if x == nil {
		return bad("the field %q can't be read", key)
	}
	path := []string{x[1]}
	for _, p := range reSub.FindAllStringSubmatch(x[2], -1) {
		path = append(path, p[1])
	}
	_, err := putAt(m, path, v)
	return err
}

func putAt(at any, path []string, v any) (any, error) {
	if len(path) == 0 {
		return v, nil
	}
	if path[0] == "" {
		l, _ := at.([]any)
		if l == nil {
			l = []any{}
		}
		if len(path) == 1 {
			if v == nil {
				return l, nil
			}
			return append(l, v), nil
		}
		// a[][x]=1 a[][y]=2 fill one object until a key comes again.
		if n := len(l); n > 0 {
			if o, ok := l[n-1].(map[string]any); ok {
				if _, has := o[path[1]]; !has {
					_, err := putAt(o, path[1:], v)
					return l, err
				}
			}
		}
		o, err := putAt(M{}, path[1:], v)
		return append(l, o), err
	}
	m, ok := at.(map[string]any)
	if !ok {
		if at != nil {
			return nil, bad("%q is used as two kinds of things", path[0])
		}
		m = M{}
	}
	x, err := putAt(m[path[0]], path[1:], v)
	m[path[0]] = x
	return m, err
}

func (a *app) completion() *cobra.Command {
	var shell string
	return cmd("completion", "Make a script that completes commands in a shell", func(c *cobra.Command, _ []string) error {
		r := c.Root()
		switch shell {
		case "bash":
			return r.GenBashCompletionV2(a.out, true)
		case "zsh":
			return r.GenZshCompletion(a.out)
		case "fish":
			return r.GenFishCompletion(a.out, true)
		case "powershell":
			return r.GenPowerShellCompletionWithDesc(a.out)
		}
		return bad("--shell is bash, zsh, fish or powershell")
	}, func(c *cobra.Command) {
		c.Flags().StringVarP(&shell, "shell", "s", "bash", "bash, zsh, fish or powershell")
	})
}

// Extensions are programs called merg-NAME, in repositories of that name.

func extensionDir() string {
	d := os.Getenv("XDG_DATA_HOME")
	if d == "" {
		h, _ := os.UserHomeDir()
		d = filepath.Join(h, ".local", "share")
	}
	return filepath.Join(d, "merg", "extensions")
}

func extensionPath(name string) string {
	if strings.ContainsAny(name, `/\.`) {
		return ""
	}
	n := "merg-" + name
	for _, p := range []string{filepath.Join(extensionDir(), n, n)} {
		if runtime.GOOS == "windows" {
			p += ".exe"
		}
		if s, err := os.Stat(p); err == nil && !s.IsDir() {
			return p
		}
	}
	p, err := exec.LookPath(n)
	if err != nil {
		return ""
	}
	return p
}

func (a *app) extensions() *cobra.Command {
	var all, force bool
	have := func() []string {
		l, _ := os.ReadDir(extensionDir())
		var out []string
		for _, e := range l {
			if n, ok := strings.CutPrefix(e.Name(), "merg-"); ok {
				out = append(out, n)
			}
		}
		return out
	}
	return alias(group("extension <command>", "Add commands made by others",
		alias(cmd("list", "List them", func(*cobra.Command, []string) error {
			t := a.table("name", "from")
			for _, n := range have() {
				u, _ := git("-C", filepath.Join(extensionDir(), "merg-"+n), "remote", "get-url", "origin")
				t.row("merg "+n, u)
			}
			t.print()
			return nil
		}), "ls"),
		cmd("install <repository>", "Add one, from a repository called merg-NAME", func(_ *cobra.Command, args []string) error {
			src := args[0]
			if src == "." {
				d, err := os.Getwd()
				if err != nil {
					return err
				}
				if !strings.HasPrefix(filepath.Base(d), "merg-") {
					return errors.New("the directory has to be called merg-NAME")
				}
				if err := os.MkdirAll(extensionDir(), 0o755); err != nil {
					return err
				}
				return os.Symlink(d, filepath.Join(extensionDir(), filepath.Base(d)))
			}
			repo, err := repoName(src)
			if err != nil {
				return err
			}
			n := path.Base(repo)
			if !strings.HasPrefix(n, "merg-") {
				return errors.New("the repository has to be called merg-NAME")
			}
			s, err := a.site()
			if err != nil {
				return err
			}
			u := s.url + "/" + repo + ".git"
			if strings.Contains(src, "://") {
				u = src
			}
			dir := filepath.Join(extensionDir(), n)
			if _, err := os.Stat(dir); err == nil && !force {
				return fmt.Errorf("%s is there already", n)
			}
			if err := os.MkdirAll(extensionDir(), 0o755); err != nil {
				return err
			}
			if err := a.gitRun("clone", "--depth", "1", u, dir); err != nil {
				return err
			}
			if extensionPath(strings.TrimPrefix(n, "merg-")) == "" {
				os.RemoveAll(dir)
				return fmt.Errorf("%s has no program called %s in it", repo, n)
			}
			a.note("Added merg %s", strings.TrimPrefix(n, "merg-"))
			return nil
		}, func(c *cobra.Command) { c.Flags().BoolVar(&force, "force", false, "even if it is there") }),
		cmd("upgrade [<name>]", "Bring them up to date", func(_ *cobra.Command, args []string) error {
			l := args
			if all {
				l = have()
			}
			if len(l) == 0 {
				return bad("name one, or use --all")
			}
			for _, n := range l {
				if err := a.gitRun("-C", filepath.Join(extensionDir(), "merg-"+strings.TrimPrefix(n, "merg-")), "pull", "--ff-only"); err != nil {
					return err
				}
			}
			return nil
		}, func(c *cobra.Command) { c.Flags().BoolVar(&all, "all", false, "all of them") }),
		cmd("remove <name>", "Remove one", func(_ *cobra.Command, args []string) error {
			n := strings.TrimPrefix(args[0], "merg-")
			if !slices.Contains(have(), n) {
				return fmt.Errorf("there is no extension %s", n)
			}
			return os.RemoveAll(filepath.Join(extensionDir(), "merg-"+n))
		})), "extensions", "ext")
}
