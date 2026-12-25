package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// search looks through everything. Its flags turn into parts of the query.
func (a *app) search() *cobra.Command {
	type flag struct{ name, short, key, help string } // key "" is the name itself; a key with ? takes no value
	issue := []flag{{"app", "", "author", "by this `app`"}, {"assignee", "", "", "given to this `person`"}, {"author", "", "", "by this `person`"}, {"closed", "", "", "closed at this `date`"}, {"commenter", "", "", "with a comment by this `person`"}, {"comments", "", "", "with this `number` of comments"}, {"created", "", "", "made at this `date`"},
		{"interactions", "", "", "with this `number` of comments and reactions"}, {"involves", "", "", "that this `person` takes part in"}, {"language", "", "", "in code of this `language`"}, {"match", "", "in", "look only in title, body or comments"}, {"mentions", "", "", "that call this `person`"}, {"milestone", "", "", "in this `milestone`"}, {"project", "", "", "in this project, as `owner/number`"},
		{"reactions", "", "", "with this `number` of reactions"}, {"state", "", "state", "open or closed"}, {"team-mentions", "", "team", "that call this `team`"}, {"updated", "", "", "changed at this `date`"}, {"visibility", "", "is", "in public, internal or private repositories"}, {"no-assignee", "", "no:assignee?", "given to nobody"}, {"no-label", "", "no:label?", "without a label"}, {"no-milestone", "", "no:milestone?", "without a milestone"}, {"no-project", "", "no:project?", "in no project"}, {"locked", "", "is:locked?", "that are locked"}, {"archived", "", "archived!", "in archived repositories, or with =false not"}}
	pull := append(slices.Clone(issue), []flag{{"base", "B", "", "into this `branch`"}, {"head", "H", "", "from this `branch`"}, {"checks", "", "status", "pending, success or failure"}, {"draft", "", "draft!", "drafts, or with =false what isn't one"}, {"merged", "", "is:merged?", "that are merged"}, {"merged-at", "", "merged", "merged at this `date`"}, {"review", "", "", "none, required, approved or changes_requested"}, {"review-requested", "", "", "that wait for this `person`"}, {"reviewed-by", "", "", "reviewed by this `person`"}}...)
	repo := []flag{{"archived", "", "archived!", "archived ones, or with =false others"}, {"created", "", "", "made at this `date`"}, {"followers", "", "", "with this `number` of followers"}, {"forks", "", "", "with this `number` of forks"}, {"good-first-issues", "", "", "with this `number` of issues to start with"}, {"help-wanted-issues", "", "", "with this `number` of issues that need help"}, {"include-forks", "", "fork", "false, true or only"}, {"language", "", "", "in this `language`"},
		{"match", "", "in", "look only in name, description or readme"}, {"number-topics", "", "topics", "with this `number` of topics"}, {"size", "", "", "of this `size` in kilobytes"}, {"stars", "", "", "with this `number` of stars"}, {"updated", "", "pushed", "changed at this `date`"}, {"visibility", "", "is", "public, internal or private"}}
	commit := []flag{{"author", "", "", "by this `person`"}, {"author-date", "", "", "written at this `date`"}, {"author-email", "", "", "by this `address`"}, {"author-name", "", "", "by this `name`"}, {"committer", "", "", "committed by this `person`"}, {"committer-date", "", "", "committed at this `date`"}, {"committer-email", "", "", "committed by this `address`"}, {"committer-name", "", "", "committed by this `name`"}, {"hash", "", "", "with this `name`"}, {"merge", "", "merge!", "merge commits, or with =false others"}, {"parent", "", "", "after this `commit`"}, {"tree", "", "", "with this `tree`"}, {"visibility", "", "is", "in public, internal or private repositories"}}
	code := []flag{{"extension", "", "", "in files with this `ending`"}, {"filename", "", "", "in files of this `name`"}, {"language", "", "", "in this `language`"}, {"match", "", "in", "look only in file or path"}, {"size", "", "", "in files of this `size`"}}

	make := func(kind, short, web string, flags []flag, sorts string, fields []string, run func(q url.Values, limit int, want []string, o *output) error) *cobra.Command {
		var o output
		vals, bools := map[string]*string{}, map[string]*bool{}
		var repos, owners, labels, topics, licenses []string
		var limit int
		var sort, order string
		var inWeb, prs bool
		return cmd(kind+" [<query>...]", short, func(c *cobra.Command, args []string) error {
			want, err := o.want()
			if err != nil {
				return err
			}
			var q []string
			for _, x := range args {
				if strings.ContainsAny(x, " \t") && len(args) > 1 {
					x = `"` + x + `"`
				}
				q = append(q, x)
			}
			f := c.Flags()
			for _, x := range flags {
				k := or(x.key, x.name)
				if !f.Changed(x.name) {
					continue
				}
				if y, ok := strings.CutSuffix(k, "?"); ok {
					if *bools[x.name] {
						q = append(q, y)
					}
				} else if y, ok := strings.CutSuffix(k, "!"); ok {
					q = append(q, y+":"+fmt.Sprint(*bools[x.name]))
				} else {
					v := *vals[x.name]
					if x.name == "app" {
						v = "app/" + v
					}
					for _, y := range strings.Split(v, ",") {
						q = append(q, strings.TrimSpace(qualify(k, y)))
					}
				}
			}
			for _, x := range repos {
				q = append(q, "repo:"+x)
			}
			for _, x := range owners {
				q = append(q, "user:"+x)
			}
			for _, x := range labels {
				q = append(q, strings.TrimSpace(qualify("label", x)))
			}
			for _, x := range topics {
				q = append(q, strings.TrimSpace(qualify("topic", x)))
			}
			for _, x := range licenses {
				q = append(q, strings.TrimSpace(qualify("license", x)))
			}
			if len(q) == 0 {
				return bad("say what to look for")
			}
			switch kind {
			case "issues":
				if !prs {
					q = append(q, "type:issue")
				}
			case "prs":
				q = append(q, "type:pr")
			}
			s := strings.Join(q, " ")
			if inWeb {
				t, err := a.site()
				if err != nil {
					return err
				}
				return a.open(t.url + "/search?type=" + web + "&q=" + url.QueryEscape(s))
			}
			v := url.Values{"q": {s}}
			if f.Changed("sort") && sort != "best-match" {
				v.Set("sort", sort)
				v.Set("order", order)
			}
			return run(v, limit, want, &o)
		}, o.flags(fields...), func(c *cobra.Command) {
			f := c.Flags()
			for _, x := range flags {
				if strings.HasSuffix(x.key, "?") || strings.HasSuffix(x.key, "!") {
					bools[x.name] = f.BoolP(x.name, x.short, false, x.help)
				} else {
					vals[x.name] = f.StringP(x.name, x.short, "", x.help)
				}
			}
			if kind != "repos" {
				f.StringSliceVarP(&repos, "repo", "R", nil, "in this `repository`")
			}
			f.StringSliceVar(&owners, "owner", nil, "in repositories of this `owner`")
			if kind == "issues" || kind == "prs" {
				f.StringSliceVar(&labels, "label", nil, "with this `label`")
			}
			if kind == "issues" {
				f.BoolVar(&prs, "include-prs", false, "pull requests too")
			}
			if kind == "repos" {
				f.StringSliceVar(&topics, "topic", nil, "about this `topic`")
				f.StringSliceVar(&licenses, "license", nil, "with this `license`")
			}
			f.IntVarP(&limit, "limit", "L", 30, "how many at most")
			if sorts != "" {
				f.StringVar(&sort, "sort", "best-match", sorts)
				f.StringVar(&order, "order", "desc", "asc or desc")
			}
			f.BoolVarP(&inWeb, "web", "w", false, "show it in a browser")
		})
	}
	things := func(pr bool) func(q url.Values, limit int, want []string, o *output) error {
		return func(q url.Values, limit int, want []string, o *output) error {
			l, err := a.list("search/issues?"+q.Encode(), "items", limit)
			if err != nil {
				return err
			}
			rp := func(m M) string { _, r, _ := strings.Cut(str(m, "repository_url"), "/repos/"); return r }
			if want != nil {
				out := []M{}
				for _, m := range l {
					r := rp(m)
					_, n, _ := strings.Cut(r, "/")
					user := func(u any) M {
						return M{"id": str(u, "node_id"), "login": str(u, "login"), "type": str(u, "type"), "is_bot": str(u, "type") == "Bot", "url": str(u, "html_url")}
					}
					var as, ls []any
					for _, x := range objs(m, "assignees") {
						as = append(as, user(x))
					}
					for _, x := range objs(m, "labels") {
						ls = append(ls, M{"id": x["node_id"], "name": x["name"], "color": x["color"], "description": x["description"]})
					}
					st := str(m, "state")
					if str(m, "pull_request", "merged_at") != "" {
						st = "merged"
					}
					x := M{"assignees": as, "author": user(m["user"]), "authorAssociation": m["author_association"], "body": m["body"], "closedAt": m["closed_at"], "commentsCount": m["comments"], "createdAt": m["created_at"], "id": m["node_id"], "isDraft": yes(m, "draft"), "isLocked": m["locked"], "isPullRequest": m["pull_request"] != nil, "labels": ls, "number": m["number"], "repository": M{"name": n, "nameWithOwner": r}, "state": st, "title": m["title"], "updatedAt": m["updated_at"], "url": m["html_url"]}
					out = append(out, pick(x, want))
				}
				return o.print(a, out)
			}
			if len(l) == 0 {
				return a.nothing("Nothing was found")
			}
			t := a.table("repo", "id", "title", "labels", "updated")
			for _, m := range l {
				st := strings.ToUpper(str(m, "state"))
				if str(m, "pull_request", "merged_at") != "" {
					st = "MERGED"
				}
				lb := logins(objs(m, "labels"), "name")
				if a.tty {
					t.row(rp(m), paintCell(stateColor(st, yes(m, "draft")), "#"+str(m, "number")), str(m, "title"), lb, a.time(m, "updated_at"))
				} else {
					t.row(rp(m), str(m, "number"), strings.ToLower(st), str(m, "title"), lb, str(m, "updated_at"))
				}
			}
			t.print()
			return nil
		}
	}
	thingFields := []string{"assignees", "author", "authorAssociation", "body", "closedAt", "commentsCount", "createdAt", "id", "isLocked", "isPullRequest", "labels", "number", "repository", "state", "title", "updatedAt", "url"}
	repoMap := map[string]string{"createdAt": "created_at", "defaultBranch": "default_branch", "description": "description", "forksCount": "forks_count", "fullName": "full_name", "hasDownloads": "has_downloads", "hasIssues": "has_issues", "hasPages": "has_pages", "hasProjects": "has_projects", "hasWiki": "has_wiki", "homepage": "homepage", "id": "node_id", "isArchived": "archived", "isDisabled": "disabled", "isFork": "fork", "isPrivate": "private", "language": "language", "license": "license", "name": "name", "openIssuesCount": "open_issues_count", "owner": "owner", "pushedAt": "pushed_at", "size": "size", "stargazersCount": "stargazers_count", "updatedAt": "updated_at", "url": "html_url", "visibility": "visibility", "watchersCount": "watchers_count"}
	return group("search <command>", "Look through all repositories",
		make("issues", "Look for issues", "issues", issue, "comments, created, interactions, reactions or updated", thingFields, things(false)),
		make("prs", "Look for pull requests", "pulls", pull, "comments, created, interactions, reactions or updated", append(slices.Clone(thingFields), "isDraft"), things(true)),
		make("repos", "Look for repositories", "repositories", repo, "forks, help-wanted-issues, stars or updated", names(repoMap), func(q url.Values, limit int, want []string, o *output) error {
			return a.show(o, "search/repositories?"+q.Encode()+"#items", "", repoMap, limit, []string{"name", "description", "visibility", "updated"}, func(m M) []any {
				v := []string{str(m, "visibility")}
				if yes(m, "fork") {
					v = append(v, "fork")
				}
				if yes(m, "archived") {
					v = append(v, "archived")
				}
				return []any{paintCell("1", str(m, "full_name")), str(m, "description"), strings.Join(v, ", "), a.time(m, "updated_at")}
			})
		}),
		make("commits", "Look for commits", "commits", commit, "author-date or committer-date", []string{"author", "commit", "committer", "id", "parents", "repository", "sha", "url"}, func(q url.Values, limit int, want []string, o *output) error {
			return a.show(o, "search/commits?"+q.Encode()+"#items", "", map[string]string{"author": "author", "commit": "commit", "committer": "committer", "id": "node_id", "parents": "parents", "repository": "repository", "sha": "sha", "url": "html_url"}, limit, []string{"repo", "sha", "message", "author", "created"}, func(m M) []any {
				h, _, _ := strings.Cut(str(m, "commit", "message"), "\n")
				id := str(m, "sha")
				if a.tty {
					id = id[:min(10, len(id))]
				}
				return []any{str(m, "repository", "full_name"), paintCell("36", id), h, or(str(m, "author", "login"), str(m, "commit", "author", "name")), a.time(m, "commit", "author", "date")}
			})
		}),
		make("code", "Look through code", "code", code, "", []string{"path", "repository", "sha", "textMatches", "url"}, func(q url.Values, limit int, want []string, o *output) error {
			var v struct{ Items []M }
			x, err := a.send("GET", "search/code?"+q.Encode()+fmt.Sprintf("&per_page=%d", min(100, limit)), nil, http.Header{"Accept": {"application/vnd.github.text-match+json"}})
			if err != nil {
				return err
			}
			defer x.Body.Close()
			if x.StatusCode != 200 {
				return a.fail(x)
			}
			if err := decode(x.Body, &v); err != nil {
				return err
			}
			if want != nil {
				out := []M{}
				for _, m := range v.Items {
					r, _ := m["repository"].(map[string]any)
					out = append(out, pick(M{"path": m["path"], "sha": m["sha"], "url": m["html_url"], "textMatches": m["text_matches"], "repository": M{"id": str(r, "node_id"), "nameWithOwner": str(r, "full_name"), "url": str(r, "html_url"), "isFork": yes(r, "fork"), "isPrivate": yes(r, "private")}}, want))
				}
				return o.print(a, out)
			}
			if len(v.Items) == 0 {
				return a.nothing("Nothing was found")
			}
			for _, m := range v.Items {
				if a.tty {
					fmt.Fprintf(a.out, "%s %s\n", a.bold(str(m, "repository", "full_name")), a.cool(str(m, "path")))
				}
				for _, t := range objs(m, "text_matches") {
					if str(t, "property") != "content" {
						continue
					}
					for _, l := range strings.Split(strings.TrimRight(str(t, "fragment"), "\n"), "\n") {
						if a.tty {
							fmt.Fprintln(a.out, "\t"+l)
						} else if strings.TrimSpace(l) != "" {
							fmt.Fprintf(a.out, "%s:%s: %s\n", str(m, "repository", "full_name"), str(m, "path"), strings.TrimSpace(l))
						}
					}
				}
				if a.tty {
					fmt.Fprintln(a.out)
				}
			}
			return nil
		}))
}
