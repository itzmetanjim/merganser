package main

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

var reThing = regexp.MustCompile(`^https?://([^/]+)/([^/]+/[^/]+)/(?:issues|pull|discussions)/(\d+)`)

// thing reads a number or an address, and the repository that goes with it.
func (a *app) thing(s string) (string, int64, error) {
	if m := reThing.FindStringSubmatch(s); m != nil {
		if a.repo == "" {
			a.repo = strings.SplitN(s, "/", 4)[0] + "//" + m[1] + "/" + m[2]
			a.at = nil
		}
		n, _ := strconv.ParseInt(m[3], 10, 64)
		return m[2], n, nil
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(s, "#"), 10, 64)
	if err != nil || n <= 0 {
		return "", 0, bad("%q is neither a number nor an address", s)
	}
	r, err := a.base()
	return r, n, err
}

func (a *app) me() (string, error) {
	var m M
	if err := a.get("user", &m); err != nil {
		return "", err
	}
	return str(m, "login"), nil
}

// people turns @me into a name.
func (a *app) people(l []string) ([]string, error) {
	out := slices.Clone(l)
	for i, x := range out {
		if x == "@me" {
			m, err := a.me()
			if err != nil {
				return nil, err
			}
			x = m
		}
		out[i] = strings.TrimPrefix(x, "@")
	}
	return out, nil
}

// stateColor paints the number of an issue or pull request.
func stateColor(state string, draft bool) string {
	switch {
	case draft:
		return "90"
	case state == "OPEN":
		return "32"
	case state == "MERGED":
		return "35"
	}
	return "31"
}

func (a *app) issues() *cobra.Command {
	c := group("issue <command>", "Work with issues", a.issueCreate(), a.issueList("issue"), a.issueStatus(), a.issueView(), a.edit2("issue"), a.comment("issue"),
		a.close("issue"), a.reopen("issue"), a.lock("issue", true), a.lock("issue", false), a.issuePin(true), a.issuePin(false), a.issueDevelop())
	var yes bool
	c.AddCommand(cmd("delete <number>", "Delete an issue", func(_ *cobra.Command, args []string) error {
		r, n, err := a.thing(args[0])
		if err != nil {
			return err
		}
		if err := a.sure(yes, "--yes", "Delete %s#%d for good?", r, n); err != nil {
			return err
		}
		m, err := a.one(r, "Issue", n, "{id}")
		if err != nil {
			return err
		}
		if err := a.graphql("mutation($id:ID!){deleteIssue(input:{issueId:$id}){clientMutationId}}", M{"id": m["id"]}, nil); err != nil {
			return err
		}
		a.note("Deleted issue %s#%d", r, n)
		return nil
	}, func(c *cobra.Command) { c.Flags().BoolVar(&yes, "yes", false, "don't ask") }),
		cmd("transfer <number> <destination-repo>", "Move an issue to another repository", func(_ *cobra.Command, args []string) error {
			r, n, err := a.thing(args[0])
			if err != nil {
				return err
			}
			to, err := repoName(args[1])
			if err != nil {
				return err
			}
			m, err := a.one(r, "Issue", n, "{id}")
			if err != nil {
				return err
			}
			var x M
			if err := a.get("repos/"+to, &x); err != nil {
				return err
			}
			var v M
			if err := a.graphql("mutation($i:ID!,$r:ID!){transferIssue(input:{issueId:$i,repositoryId:$r,createLabelsIfMissing:true}){issue{url}}}", M{"i": m["id"], "r": x["node_id"]}, &v); err != nil {
				return err
			}
			fmt.Fprintln(a.out, str(v, "transferIssue", "issue", "url"))
			return nil
		}))
	return c
}

type filters struct {
	state, author, assignee, milestone, search, mention, app, base, head string
	labels                                                               []string
	limit                                                                int
	web, draft                                                           bool
}

// issueList lists issues or pull requests.
func (a *app) issueList(kind string) *cobra.Command {
	var f filters
	var o output
	pr := kind == "pr"
	fields, node := issueFields, "Issue"
	states := "open, closed or all"
	if pr {
		fields, node, states = pullFields, "PullRequest", "open, closed, merged or all"
	}
	word := map[bool]string{true: "pull requests", false: "issues"}[pr]
	return alias(cmd("list", "List "+word, func(c *cobra.Command, _ []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, err := a.base()
		if err != nil {
			return err
		}
		q := "is:" + kind
		switch f.state {
		case "open", "closed", "merged":
			if !(strings.Contains(f.search, "is:") || strings.Contains(f.search, "state:")) || c.Flags().Changed("state") {
				if f.state == "closed" && pr {
					q += " is:unmerged"
				}
				q += " is:" + f.state
			}
		case "all":
		default:
			return bad("--state is one of %s", states)
		}
		author := f.author
		if f.app != "" {
			author = "app/" + f.app
		}
		q += qualify("author", author) + qualify("assignee", f.assignee) + qualify("mentions", f.mention) + qualify("base", f.base) + qualify("head", f.head)
		if f.milestone != "" {
			t := f.milestone
			if n, err := strconv.Atoi(t); err == nil {
				var m M
				if a.get(fmt.Sprintf("repos/%s/milestones/%d", repo, n), &m) == nil {
					t = str(m, "title")
				}
			}
			q += qualify("milestone", t)
		}
		for _, l := range f.labels {
			q += qualify("label", l)
		}
		if c.Flags().Changed("draft") {
			q += " draft:" + fmt.Sprint(f.draft)
		}
		if f.search != "" {
			q += " " + f.search
		}
		if f.web {
			t, err := a.site()
			if err != nil {
				return err
			}
			return a.open(t.url + "/" + repo + "/" + map[bool]string{true: "pulls", false: "issues"}[pr] + "?q=" + url.QueryEscape(q))
		}
		sel := want
		if want == nil {
			sel = []string{"number", "title", "state", "labels", "updatedAt", "createdAt"}
			if pr {
				sel = append(sel, "headRefName", "isDraft", "isCrossRepository", "headRepositoryOwner")
			}
		}
		l, total, err := a.found(node, q+" repo:"+repo, ask(fields, sel), f.limit)
		if err != nil {
			return err
		}
		if want != nil {
			for i := range l {
				l[i] = pick(l[i], want)
			}
			return o.print(a, l)
		}
		if len(l) == 0 {
			return a.nothing("no %s in %s match", word, repo)
		}
		if a.tty {
			fmt.Fprintf(a.out, "\nShowing %d of %d %s in %s\n\n", len(l), total, word, repo)
		}
		t := a.table("id", "title", "labels", "updated")
		if pr {
			t = a.table("id", "title", "branch", "created")
		}
		for _, x := range l {
			n := str(x, "number")
			if a.tty {
				n = "#" + n
			}
			id := paintCell(stateColor(str(x, "state"), yes(x, "isDraft")), n)
			if pr {
				b := str(x, "headRefName")
				if yes(x, "isCrossRepository") {
					b = str(x, "headRepositoryOwner", "login") + ":" + b
				}
				if a.tty {
					t.row(id, str(x, "title"), cell{text: b, color: "36"}, cell{text: a.time(x, "createdAt"), color: "2", keep: true})
				} else {
					t.row(id, str(x, "title"), b, map[bool]string{true: "DRAFT", false: str(x, "state")}[yes(x, "isDraft")], str(x, "createdAt"))
				}
				continue
			}
			lb := logins(objs(x, "labels"), "name")
			if a.tty {
				t.row(id, str(x, "title"), cell{text: lb}, cell{text: a.time(x, "updatedAt"), color: "2", keep: true})
			} else {
				t.row(id, str(x, "state"), str(x, "title"), lb, str(x, "updatedAt"))
			}
		}
		t.print()
		return nil
	}, o.flags(names(fields)...), func(c *cobra.Command) {
		fl := c.Flags()
		fl.StringVarP(&f.state, "state", "s", "open", states)
		fl.StringVarP(&f.author, "author", "A", "", "by this `person`")
		fl.StringVar(&f.app, "app", "", "by this `app`")
		fl.StringVarP(&f.assignee, "assignee", "a", "", "given to this `person`")
		fl.StringSliceVarP(&f.labels, "label", "l", nil, "with this `label`")
		fl.StringVarP(&f.search, "search", "S", "", "found by this `search`")
		fl.IntVarP(&f.limit, "limit", "L", 30, "how many at most")
		fl.BoolVarP(&f.web, "web", "w", false, "show them in a browser")
		if pr {
			fl.StringVarP(&f.base, "base", "B", "", "into this `branch`")
			fl.StringVarP(&f.head, "head", "H", "", "from this `branch`")
			fl.BoolVarP(&f.draft, "draft", "d", false, "drafts, or with =false what isn't one")
		} else {
			fl.StringVar(&f.mention, "mention", "", "that call this `person`")
			fl.StringVarP(&f.milestone, "milestone", "m", "", "in this `milestone`")
		}
	}), "ls")
}

// nothing says that a list is empty, to people.
func (a *app) nothing(format string, args ...any) error {
	if a.tty {
		fmt.Fprintf(a.err, format+"\n", args...)
	}
	return nil
}

func (a *app) issueStatus() *cobra.Command {
	var o output
	return cmd("status", "Show the issues that concern you", func(*cobra.Command, []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, err := a.base()
		if err != nil {
			return err
		}
		sel := want
		if want == nil {
			sel = []string{"number", "title", "state", "labels", "updatedAt"}
		}
		out := M{}
		if want == nil {
			fmt.Fprintf(a.out, "\nRelevant issues in %s\n\n", repo)
		}
		for _, x := range [][3]string{{"assigned", "Issues assigned to you", "assignee:@me"}, {"mentioned", "Issues mentioning you", "mentions:@me"}, {"createdBy", "Issues opened by you", "author:@me"}} {
			l, _, err := a.found("Issue", "is:issue is:open "+x[2]+" repo:"+repo, ask(issueFields, sel), 25)
			if err != nil {
				return err
			}
			if want != nil {
				out[x[0]] = l
				continue
			}
			fmt.Fprintln(a.out, a.bold(x[1]))
			for _, i := range l {
				lb := logins(objs(i, "labels"), "name")
				if lb != "" {
					lb = "(" + lb + ")"
				}
				fmt.Fprintf(a.out, "  %s  %s  %s\n", a.good("#"+str(i, "number")), str(i, "title"), a.dim(strings.TrimSpace(lb+" "+ago(when(i, "updatedAt")))))
			}
			if len(l) == 0 {
				fmt.Fprintln(a.out, a.dim("  None"))
			}
			fmt.Fprintln(a.out)
		}
		if want != nil {
			return o.print(a, out)
		}
		return nil
	}, o.flags(names(issueFields)...))
}

func (a *app) issueView() *cobra.Command {
	var o output
	var web, all bool
	return cmd("view <number>", "Show an issue", func(_ *cobra.Command, args []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, n, err := a.thing(args[0])
		if err != nil {
			return err
		}
		sel := want
		if want == nil {
			sel = []string{"number", "title", "state", "stateReason", "body", "author", "createdAt", "url", "labels", "assignees", "milestone", "comments", "projectItems", "parent", "subIssues"}
		}
		if web {
			sel = []string{"url"}
		}
		m, err := a.one(repo, "Issue", n, ask(issueFields, sel))
		if want == nil && notFound(err) {
			// Issues and pull requests share their numbers, so it may be one.
			c := a.pullView()
			for k, on := range map[string]bool{"web": web, "comments": all} {
				if on {
					c.Flags().Set(k, "true")
				}
			}
			if e := c.RunE(c, args); !notFound(e) {
				return e
			}
		}
		if err != nil {
			return err
		}
		if web {
			return a.open(str(m, "url"))
		}
		if want != nil {
			return o.print(a, pick(m, want))
		}
		a.page()
		cs := objs(m, "comments")
		if !a.tty {
			if all {
				a.said(cs)
				return nil
			}
			fmt.Fprintf(a.out, "title:\t%s\nstate:\t%s\nauthor:\t%s\nlabels:\t%s\ncomments:\t%d\nassignees:\t%s\nprojects:\t%s\nmilestone:\t%s\nnumber:\t%d\n--\n%s\n", str(m, "title"), str(m, "state"), str(m, "author", "login"), logins(objs(m, "labels"), "name"), len(cs), logins(objs(m, "assignees"), "login"), projectNames(m), str(m, "milestone", "title"), n, str(m, "body"))
			return nil
		}
		st := map[string]string{"OPEN": a.good("Open"), "CLOSED": a.wrong("Closed")}[str(m, "state")]
		fmt.Fprintf(a.out, "%s %s\n%s, opened by %s %s, %s\n", a.bold(str(m, "title")), a.dim(fmt.Sprintf("%s#%d", repo, n)), st, str(m, "author", "login"), ago(when(m, "createdAt")), count(int64(len(cs)), "comment"))
		a.facts(m, [][2]string{{"Assignees", logins(objs(m, "assignees"), "login")}, {"Labels", logins(objs(m, "labels"), "name")}, {"Projects", projectNames(m)}, {"Milestone", str(m, "milestone", "title")}, {"Parent", strings.TrimSpace(hash(str(m, "parent", "number")) + " " + str(m, "parent", "title"))}})
		a.prose(str(m, "body"))
		for _, s := range objs(m, "subIssues") {
			mark := a.good("○")
			if str(s, "state") == "CLOSED" {
				mark = a.plum("✓")
			}
			fmt.Fprintf(a.out, "  %s #%s %s\n", mark, str(s, "number"), str(s, "title"))
		}
		if len(cs) > 0 {
			if all {
				a.said(cs)
			} else {
				if len(cs) > 1 {
					fmt.Fprintln(a.out, a.dim(fmt.Sprintf("———— %s not shown, --comments shows them ————", count(int64(len(cs)-1), "comment"))))
					fmt.Fprintln(a.out)
				}
				a.said(cs[len(cs)-1:])
			}
		}
		fmt.Fprintln(a.out, a.dim("On the web: "+str(m, "url")))
		return nil
	}, o.flags(names(issueFields)...), func(c *cobra.Command) {
		c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
		c.Flags().BoolVarP(&all, "comments", "c", false, "show all comments")
	})
}

func hash(n string) string {
	if n == "" {
		return ""
	}
	return "#" + n
}

func projectNames(m M) string {
	var out []string
	for _, p := range objs(m, "projectItems") {
		s := str(p, "title")
		if x := str(p, "status", "name"); x != "" {
			s += " (" + x + ")"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func (a *app) facts(_ M, l [][2]string) {
	for _, x := range l {
		if x[1] != "" {
			fmt.Fprintf(a.out, "%s %s\n", a.bold(x[0]+":"), x[1])
		}
	}
}

// prose shows Markdown to a person: indented, with the marks left in.
func (a *app) prose(s string) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if s == "" {
		s = a.dim("No description.")
	}
	fmt.Fprintf(a.out, "\n  %s\n\n", strings.ReplaceAll(wrap(s, min(a.width(), 100)-4), "\n", "\n  "))
}

func wrap(s string, w int) string {
	var out []string
	code := false
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			code = !code
		}
		if code || strings.HasPrefix(l, "|") || strings.HasPrefix(l, "    ") {
			out = append(out, l)
			continue
		}
		for len([]rune(l)) > w {
			r := []rune(l)
			i := w
			for i > 0 && r[i] != ' ' {
				i--
			}
			if i == 0 {
				break
			}
			out = append(out, string(r[:i]))
			l = string(r[i+1:])
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func (a *app) said(l []M) {
	for _, c := range l {
		if !a.tty {
			fmt.Fprintf(a.out, "author:\t%s\nassociation:\t%s\nedited:\t%v\nstatus:\t%s\n--\n%s\n--\n", str(c, "author", "login"), strings.ToLower(str(c, "authorAssociation")), yes(c, "includesCreatedEdit"), strings.ToLower(or(str(c, "state"), "none")), str(c, "body"))
			continue
		}
		t := or(str(c, "createdAt"), str(c, "submittedAt"))
		s := map[string]string{"APPROVED": a.good(" approved"), "CHANGES_REQUESTED": a.wrong(" requested changes"), "COMMENTED": " reviewed", "DISMISSED": a.dim(" (set aside)")}[str(c, "state")]
		fmt.Fprintf(a.out, "%s%s %s\n", a.bold(str(c, "author", "login")), s, a.dim(ago(when(t))))
		if str(c, "body") != "" {
			a.prose(str(c, "body"))
		} else {
			fmt.Fprintln(a.out)
		}
	}
}

func (a *app) issueCreate() *cobra.Command {
	var title, milestone, tpl string
	var assignees, labels, projects []string
	var web bool
	var t text
	return alias(cmd("create", "Open an issue", func(c *cobra.Command, _ []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		s, err := a.site()
		if err != nil {
			return err
		}
		if web {
			q := url.Values{}
			for k, v := range map[string]string{"title": title, "body": t.body, "labels": strings.Join(labels, ","), "assignees": strings.Join(assignees, ","), "template": tpl} {
				if v != "" {
					q.Set(k, v)
				}
			}
			return a.open(s.url + "/" + repo + "/issues/new?" + q.Encode())
		}
		if title == "" {
			if !a.ask {
				return bad("--title and --body are needed when nobody can be asked")
			}
			fmt.Fprintf(a.err, "\nA new issue in %s\n\n", repo)
			if title, err = a.question("Title:", ""); err != nil {
				return err
			}
			if title == "" {
				return errors.New("an issue needs a title")
			}
			t.editor = t.editor || !t.set()
		}
		start := ""
		if tpl != "" || t.editor {
			start = a.issueTemplate(repo, tpl)
		}
		body, err := t.read(a, start)
		if err != nil {
			return err
		}
		in := M{"title": title, "body": body}
		if len(labels) > 0 {
			in["labels"] = labels
		}
		if len(assignees) > 0 {
			if in["assignees"], err = a.people(assignees); err != nil {
				return err
			}
		}
		if milestone != "" {
			if in["milestone"], err = a.milestone(repo, milestone); err != nil {
				return err
			}
		}
		var m M
		if err := a.do("POST", "repos/"+repo+"/issues", in, &m); err != nil {
			return err
		}
		if err := a.project(repo, str(m, "node_id"), projects, nil); err != nil {
			a.warn("it was made, but not put into the project: %v", err)
		}
		fmt.Fprintln(a.out, str(m, "html_url"))
		return nil
	}, t.flags("issue"), t.withEditor, func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&title, "title", "t", "", "`title` of the issue")
		f.StringSliceVarP(&assignees, "assignee", "a", nil, "give it to this `person`; @me is you")
		f.StringSliceVarP(&labels, "label", "l", nil, "add this `label`")
		f.StringSliceVarP(&projects, "project", "p", nil, "add it to the project with this `title`")
		f.StringVarP(&milestone, "milestone", "m", "", "add it to this `milestone`")
		f.StringVarP(&tpl, "template", "T", "", "start with the template of this `name`")
		f.BoolVarP(&web, "web", "w", false, "write it in a browser")
	}), "new")
}

func (a *app) issueTemplate(repo, name string) string {
	o, r, _ := strings.Cut(repo, "/")
	var v struct{ Repository struct{ IssueTemplates []M } }
	if a.graphql("query($o:String!,$r:String!){repository(owner:$o,name:$r){issueTemplates{name,body,filename}}}", M{"o": o, "r": r}, &v) != nil {
		return ""
	}
	for _, t := range v.Repository.IssueTemplates {
		if strings.EqualFold(str(t, "name"), name) || strings.EqualFold(str(t, "filename"), name) || name == "" && len(v.Repository.IssueTemplates) == 1 {
			return str(t, "body")
		}
	}
	return ""
}

// milestone finds the number of a milestone by its title.
func (a *app) milestone(repo, s string) (int64, error) {
	l, err := a.list("repos/"+repo+"/milestones?state=all", "", 500)
	if err != nil {
		return 0, err
	}
	for _, m := range l {
		if strings.EqualFold(str(m, "title"), s) || str(m, "number") == s {
			return num(m, "number"), nil
		}
	}
	return 0, fmt.Errorf("there is no milestone %q in %s", s, repo)
}

// project puts something into projects or takes it out, by their titles.
func (a *app) project(repo, id string, add, remove []string) error {
	if len(add)+len(remove) == 0 {
		return nil
	}
	o, r, _ := strings.Cut(repo, "/")
	const p = "projectsV2(first:100){nodes{id,title}}"
	var v M
	if err := a.graphql("query($o:String!,$r:String!){repository(owner:$o,name:$r){"+p+",owner{...on User{"+p+"},...on Organization{"+p+"}}},viewer{"+p+"}}", M{"o": o, "r": r}, &v); err != nil {
		return err
	}
	all := append(append(objs(v, "repository", "owner", "projectsV2", "nodes"), objs(v, "repository", "projectsV2", "nodes")...), objs(v, "viewer", "projectsV2", "nodes")...)
	find := func(t string) (string, error) {
		for _, x := range all {
			if strings.EqualFold(str(x, "title"), t) {
				return str(x, "id"), nil
			}
		}
		return "", fmt.Errorf("there is no project %q", t)
	}
	for _, t := range add {
		pid, err := find(t)
		if err != nil {
			return err
		}
		if err := a.graphql("mutation($p:ID!,$c:ID!){addProjectV2ItemById(input:{projectId:$p,contentId:$c}){item{id}}}", M{"p": pid, "c": id}, nil); err != nil {
			return err
		}
	}
	for _, t := range remove {
		pid, err := find(t)
		if err != nil {
			return err
		}
		var w M
		q := "projectItems(first:100){nodes{id,project{id}}}"
		if err := a.graphql("query($i:ID!){node(id:$i){...on Issue{"+q+"},...on PullRequest{"+q+"}}}", M{"i": id}, &w); err != nil {
			return err
		}
		for _, x := range objs(w, "node", "projectItems", "nodes") {
			if str(x, "project", "id") == pid {
				if err := a.graphql("mutation($p:ID!,$i:ID!){deleteProjectV2Item(input:{projectId:$p,itemId:$i}){deletedItemId}}", M{"p": pid, "i": x["id"]}, nil); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// edit2 changes issues or a pull request.
func (a *app) edit2(kind string) *cobra.Command {
	var title, milestone, base string
	var addA, remA, addL, remL, addP, remP, addR, remR []string
	var noMile bool
	var t text
	pr := kind == "pr"
	use := "edit <numbers>..."
	if pr {
		use = "edit [<number> | <url> | <branch>]"
	}
	return cmd(use, "Change "+map[bool]string{true: "a pull request", false: "issues"}[pr], func(c *cobra.Command, args []string) error {
		f := c.Flags()
		changed := false
		for _, k := range []string{"title", "body", "body-file", "add-assignee", "remove-assignee", "add-label", "remove-label", "add-project", "remove-project", "milestone", "remove-milestone", "base", "add-reviewer", "remove-reviewer"} {
			changed = changed || f.Changed(k)
		}
		if !changed && !a.ask {
			return bad("say what to change with a flag")
		}
		if pr && len(args) == 0 {
			args = []string{""}
		}
		for _, x := range args {
			var repo string
			var n int64
			var err error
			if pr {
				repo, n, err = a.findPull(x)
			} else {
				repo, n, err = a.thing(x)
			}
			if err != nil {
				return err
			}
			var m M
			if err := a.get(fmt.Sprintf("repos/%s/issues/%d", repo, n), &m); err != nil {
				return err
			}
			in := M{}
			if f.Changed("title") {
				in["title"] = title
			}
			if t.set() {
				if in["body"], err = t.read(a, ""); err != nil {
					return err
				}
			}
			if !changed {
				s, err := a.edit(str(m, "title") + "\n\n" + str(m, "body"))
				if err != nil {
					return err
				}
				h, b, _ := strings.Cut(strings.TrimSpace(s), "\n")
				in["title"], in["body"] = strings.TrimSpace(h), strings.TrimSpace(b)
			}
			set := func(have []M, key string, add, rem []string) []string {
				l := []string{}
				for _, h := range have {
					if !slices.ContainsFunc(rem, func(r string) bool { return strings.EqualFold(r, str(h, key)) }) {
						l = append(l, str(h, key))
					}
				}
				for _, y := range add {
					if !slices.ContainsFunc(l, func(r string) bool { return strings.EqualFold(r, y) }) {
						l = append(l, y)
					}
				}
				return l
			}
			if len(addL)+len(remL) > 0 {
				in["labels"] = set(objs(m, "labels"), "name", addL, remL)
			}
			if len(addA)+len(remA) > 0 {
				p, err := a.people(addA)
				if err != nil {
					return err
				}
				q, err := a.people(remA)
				if err != nil {
					return err
				}
				in["assignees"] = set(objs(m, "assignees"), "login", p, q)
			}
			if milestone != "" {
				if in["milestone"], err = a.milestone(repo, milestone); err != nil {
					return err
				}
			} else if noMile {
				in["milestone"] = nil
			}
			if len(in) > 0 {
				if err := a.do("PATCH", fmt.Sprintf("repos/%s/issues/%d", repo, n), in, nil); err != nil {
					return err
				}
			}
			if base != "" {
				if err := a.do("PATCH", fmt.Sprintf("repos/%s/pulls/%d", repo, n), M{"base": base}, nil); err != nil {
					return err
				}
			}
			for how, l := range map[string][]string{"POST": addR, "DELETE": remR} {
				if len(l) > 0 {
					if err := a.reviewers(repo, n, how, l); err != nil {
						return err
					}
				}
			}
			id := str(m, "node_id")
			if pr {
				p, err := a.one(repo, "PullRequest", n, "{id}")
				if err != nil {
					return err
				}
				id = str(p, "id")
			}
			if err := a.project(repo, id, addP, remP); err != nil {
				return err
			}
			fmt.Fprintln(a.out, str(m, "html_url"))
		}
		return nil
	}, t.flags(map[bool]string{true: "pull request", false: "issue"}[pr]), func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&title, "title", "t", "", "the new `title`")
		f.StringSliceVar(&addA, "add-assignee", nil, "give it to this `person` too")
		f.StringSliceVar(&remA, "remove-assignee", nil, "take it from this `person`")
		f.StringSliceVar(&addL, "add-label", nil, "add this `label`")
		f.StringSliceVar(&remL, "remove-label", nil, "remove this `label`")
		f.StringSliceVar(&addP, "add-project", nil, "add it to the project with this `title`")
		f.StringSliceVar(&remP, "remove-project", nil, "take it out of the project with this `title`")
		f.StringVarP(&milestone, "milestone", "m", "", "put it into this `milestone`")
		f.BoolVar(&noMile, "remove-milestone", false, "take it out of its milestone")
		if pr {
			f.StringVarP(&base, "base", "B", "", "merge it into this `branch`")
			f.StringSliceVar(&addR, "add-reviewer", nil, "ask this `person` or team for a review")
			f.StringSliceVar(&remR, "remove-reviewer", nil, "don't ask this `person` or team any more")
		}
	})
}

func (a *app) comment(kind string) *cobra.Command {
	var t text
	var web, last, drop, create, yes bool
	pr := kind == "pr"
	use := "comment <number>"
	if pr {
		use = "comment [<number> | <url> | <branch>]"
	}
	return cmd(use, "Write a comment", func(c *cobra.Command, args []string) error {
		var repo string
		var n int64
		var err error
		if pr {
			repo, n, err = a.findPull(first(args))
		} else {
			repo, n, err = a.thing(args[0])
		}
		if err != nil {
			return err
		}
		if web {
			s, _ := a.site()
			return a.open(fmt.Sprintf("%s/%s/%s/%d#comment-box", s.url, repo, map[bool]string{true: "pull", false: "issues"}[pr], n))
		}
		var mine M
		if last || drop {
			me, err := a.me()
			if err != nil {
				return err
			}
			l, err := a.list(fmt.Sprintf("repos/%s/issues/%d/comments", repo, n), "", 1000)
			if err != nil {
				return err
			}
			for _, x := range l {
				if str(x, "user", "login") == me {
					mine = x
				}
			}
			if mine == nil && !(last && create) {
				return errors.New("you have no comment there")
			}
		}
		if drop {
			if err := a.sure(yes, "--yes", "Delete your last comment?"); err != nil {
				return err
			}
			return a.do("DELETE", fmt.Sprintf("repos/%s/issues/comments/%s", repo, str(mine, "id")), nil, nil)
		}
		if !t.set() {
			if !a.ask {
				return bad("--body, --body-file or --editor is needed")
			}
			t.editor = true
		}
		body, err := t.read(a, str(mine, "body"))
		if err != nil {
			return err
		}
		if strings.TrimSpace(body) == "" {
			return errors.New("the comment is empty")
		}
		var m M
		if mine != nil {
			err = a.do("PATCH", fmt.Sprintf("repos/%s/issues/comments/%s", repo, str(mine, "id")), M{"body": body}, &m)
		} else {
			err = a.do("POST", fmt.Sprintf("repos/%s/issues/%d/comments", repo, n), M{"body": body}, &m)
		}
		if err != nil {
			return err
		}
		fmt.Fprintln(a.out, str(m, "html_url"))
		return nil
	}, t.flags("comment"), t.withEditor, func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVarP(&web, "web", "w", false, "write it in a browser")
		f.BoolVar(&last, "edit-last", false, "change your last comment")
		f.BoolVar(&drop, "delete-last", false, "delete your last comment")
		f.BoolVar(&create, "create-if-none", false, "with --edit-last, write one if there is none")
		f.BoolVar(&yes, "yes", false, "don't ask")
	})
}

func (a *app) close(kind string) *cobra.Command {
	var comment, reason, dup string
	var del bool
	pr := kind == "pr"
	return cmd("close <number>", "Close "+map[bool]string{true: "a pull request", false: "an issue"}[pr], func(_ *cobra.Command, args []string) error {
		var repo string
		var n int64
		var err error
		if pr {
			repo, n, err = a.findPull(args[0])
		} else {
			repo, n, err = a.thing(args[0])
		}
		if err != nil {
			return err
		}
		var m M
		if err := a.get(fmt.Sprintf("repos/%s/issues/%d", repo, n), &m); err != nil {
			return err
		}
		what := fmt.Sprintf("%s#%d (%s)", repo, n, str(m, "title"))
		if str(m, "state") == "closed" {
			a.warn("%s is already closed", what)
			return nil
		}
		in := M{"state": "closed"}
		if !pr {
			switch r := strings.ReplaceAll(reason, " ", "_"); r {
			case "completed", "not_planned", "duplicate":
				in["state_reason"] = r
			case "":
			default:
				return bad("--reason is completed, not planned or duplicate")
			}
		}
		if dup != "" {
			in["state_reason"] = "duplicate"
			comment = strings.TrimSpace(comment + "\n\nDuplicate of #" + strings.TrimPrefix(dup, "#"))
		}
		if comment != "" {
			if err := a.do("POST", fmt.Sprintf("repos/%s/issues/%d/comments", repo, n), M{"body": comment}, nil); err != nil {
				return err
			}
		}
		if err := a.do("PATCH", fmt.Sprintf("repos/%s/issues/%d", repo, n), in, nil); err != nil {
			return err
		}
		a.note("Closed %s", what)
		if del {
			return a.dropBranch(repo, n)
		}
		return nil
	}, func(c *cobra.Command) {
		c.Flags().StringVarP(&comment, "comment", "c", "", "say this `text` too")
		if pr {
			c.Flags().BoolVarP(&del, "delete-branch", "d", false, "delete the branch, here and there")
		} else {
			c.Flags().StringVarP(&reason, "reason", "r", "", "completed, \"not planned\" or duplicate")
			c.Flags().StringVar(&dup, "duplicate-of", "", "the `number` of the issue that it repeats")
		}
	})
}

func (a *app) reopen(kind string) *cobra.Command {
	var comment string
	pr := kind == "pr"
	return cmd("reopen <number>", "Open it again", func(_ *cobra.Command, args []string) error {
		var repo string
		var n int64
		var err error
		if pr {
			repo, n, err = a.findPull(args[0])
		} else {
			repo, n, err = a.thing(args[0])
		}
		if err != nil {
			return err
		}
		if comment != "" {
			if err := a.do("POST", fmt.Sprintf("repos/%s/issues/%d/comments", repo, n), M{"body": comment}, nil); err != nil {
				return err
			}
		}
		if err := a.do("PATCH", fmt.Sprintf("repos/%s/issues/%d", repo, n), M{"state": "open"}, nil); err != nil {
			return err
		}
		a.note("Opened %s#%d again", repo, n)
		return nil
	}, func(c *cobra.Command) { c.Flags().StringVarP(&comment, "comment", "c", "", "say this `text` too") })
}

func (a *app) lock(kind string, on bool) *cobra.Command {
	var reason string
	name, short := "unlock <number>", "Let everybody comment again"
	if on {
		name, short = "lock <number>", "Keep the conversation to collaborators"
	}
	return cmd(name, short, func(*cobra.Command, []string) error { return nil }, func(c *cobra.Command) {
		if on {
			c.Flags().StringVarP(&reason, "reason", "r", "", "off_topic, resolved, spam or too_heated")
		}
		c.RunE = func(_ *cobra.Command, args []string) error {
			repo, n, err := a.thing(args[0])
			if err != nil {
				return err
			}
			p := fmt.Sprintf("repos/%s/issues/%d/lock", repo, n)
			if !on {
				err = a.do("DELETE", p, nil, nil)
			} else {
				in := M{}
				if reason != "" {
					in["lock_reason"] = strings.NewReplacer("off_topic", "off-topic", "too_heated", "too heated").Replace(reason)
				}
				err = a.do("PUT", p, in, nil)
			}
			if err == nil {
				a.note("%s %s#%d", map[bool]string{true: "Locked", false: "Unlocked"}[on], repo, n)
			}
			return err
		}
	})
}

func (a *app) issuePin(on bool) *cobra.Command {
	name, m := "pin <number>", "pinIssue"
	if !on {
		name, m = "unpin <number>", "unpinIssue"
	}
	return cmd(name, map[bool]string{true: "Show an issue above the others", false: "Stop showing it above the others"}[on], func(_ *cobra.Command, args []string) error {
		repo, n, err := a.thing(args[0])
		if err != nil {
			return err
		}
		x, err := a.one(repo, "Issue", n, "{id}")
		if err != nil {
			return err
		}
		if err := a.graphql("mutation($i:ID!){"+m+"(input:{issueId:$i}){issue{id}}}", M{"i": x["id"]}, nil); err != nil {
			return err
		}
		a.note("%s %s#%d", map[bool]string{true: "Pinned", false: "Unpinned"}[on], repo, n)
		return nil
	})
}

func (a *app) issueDevelop() *cobra.Command {
	var name, base, branchRepo string
	var checkout, ls bool
	return cmd("develop <number>", "Make a branch for an issue", func(_ *cobra.Command, args []string) error {
		repo, n, err := a.thing(args[0])
		if err != nil {
			return err
		}
		if ls {
			m, err := a.one(repo, "Issue", n, "{linkedBranches(first:50){nodes{ref{name,repository{url}}}}}")
			if err != nil {
				return err
			}
			t := a.table("branch", "url")
			for _, b := range objs(m, "linkedBranches") {
				t.row(str(b, "ref", "name"), str(b, "ref", "repository", "url")+"/tree/"+str(b, "ref", "name"))
			}
			t.print()
			return nil
		}
		to := repo
		if branchRepo != "" {
			if to, err = repoName(branchRepo); err != nil {
				return err
			}
		}
		m, err := a.one(repo, "Issue", n, "{id,title}")
		if err != nil {
			return err
		}
		var r M
		if err := a.get("repos/"+to, &r); err != nil {
			return err
		}
		var h M
		if err := a.get("repos/"+to+"/git/ref/heads/"+escPath(or(base, str(r, "default_branch"))), &h); err != nil {
			return err
		}
		if name == "" {
			name = fmt.Sprintf("%d-%s", n, slug(str(m, "title")))
		}
		var v M
		if err := a.graphql("mutation($i:ID!,$o:GitObjectID!,$n:String,$r:ID){createLinkedBranch(input:{issueId:$i,oid:$o,name:$n,repositoryId:$r}){linkedBranch{ref{name}}}}", M{"i": m["id"], "o": str(h, "object", "sha"), "n": name, "r": r["node_id"]}, &v); err != nil {
			return err
		}
		b := str(v, "createLinkedBranch", "linkedBranch", "ref", "name")
		fmt.Fprintf(a.out, "%s/tree/%s\n", str(r, "html_url"), b)
		if checkout {
			rem := "origin"
			for _, x := range remotes() {
				if x.path == to {
					rem = x.name
					break
				}
			}
			if err := a.gitRun("fetch", rem, "+refs/heads/"+b+":refs/remotes/"+rem+"/"+b); err != nil {
				return err
			}
			return a.gitRun("checkout", "-B", b, "--track", rem+"/"+b)
		}
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&name, "name", "n", "", "`name` of the branch")
		f.StringVarP(&base, "base", "b", "", "start from this `branch`")
		f.StringVar(&branchRepo, "branch-repo", "", "make it in this `repository`")
		f.BoolVarP(&checkout, "checkout", "c", false, "check it out")
		f.BoolVarP(&ls, "list", "l", false, "list the branches that are there")
	})
}

var reSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = strings.Trim(reSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 50 {
		s = strings.TrimRight(s[:50], "-")
	}
	return s
}
