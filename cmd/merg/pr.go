package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func (a *app) pulls() *cobra.Command {
	return group("pr <command>", "Work with pull requests", a.pullCreate(), a.issueList("pr"), a.pullStatus(), a.pullView(), a.pullCheckout(), a.pullChecks(), a.pullDiff(), a.edit2("pr"), a.comment("pr"),
		a.pullReview(), a.pullMerge(), a.pullReady(), a.close("pr"), a.reopen("pr"), a.pullUpdate(), a.pullRevert(), a.lock("pr", true), a.lock("pr", false), a.pullVersions())
}

var rePullRef = regexp.MustCompile(`^refs/pull/(\d+)/head$`)

func currentBranch() (string, error) {
	b, err := git("symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || b == "" {
		return "", errors.New("no branch is checked out here")
	}
	return b, nil
}

// findPull finds a pull request by number, address or branch; the branch that
// is checked out counts when nothing is named.
func (a *app) findPull(s string) (string, int64, error) {
	if reThing.MatchString(s) {
		return a.thing(s)
	}
	if _, err := strconv.Atoi(strings.TrimPrefix(s, "#")); err == nil {
		return a.thing(s)
	}
	repo, err := a.base()
	if err != nil {
		return "", 0, err
	}
	branch := s
	if s == "" {
		if branch, err = currentBranch(); err != nil {
			return "", 0, err
		}
		m, _ := git("config", "--get", "branch."+branch+".merge")
		if x := rePullRef.FindStringSubmatch(m); x != nil {
			n, _ := strconv.ParseInt(x[1], 10, 64)
			return repo, n, nil
		}
		if x, ok := strings.CutPrefix(m, "refs/heads/"); ok {
			branch = x
		}
		r, _ := git("config", "--get", "branch."+branch+".pushremote")
		if r == "" {
			r, _ = git("config", "--get", "branch."+branch+".remote")
		}
		for _, x := range remotes() {
			if (x.name == r || x.url == r) && x.path != "" && !strings.EqualFold(x.path, repo) {
				branch = strings.Split(x.path, "/")[0] + ":" + branch
			}
		}
	}
	owner, b, ok := strings.Cut(branch, ":")
	if !ok {
		owner, b = "", branch
	}
	l, _, err := a.found("PullRequest", "is:pr repo:"+repo+qualify("head", b), "{number,state,headRefName,headRepositoryOwner{login}}", 50)
	if err != nil {
		return "", 0, err
	}
	best := M(nil)
	for _, x := range l {
		if str(x, "headRefName") != b || owner != "" && !strings.EqualFold(str(x, "headRepositoryOwner", "login"), owner) {
			continue
		}
		if best == nil || str(x, "state") == "OPEN" && str(best, "state") != "OPEN" {
			best = x
		}
	}
	if best == nil {
		return "", 0, fmt.Errorf("no pull request in %s comes from the branch %q", repo, branch)
	}
	return repo, num(best, "number"), nil
}

func (a *app) pullCreate() *cobra.Command {
	var title, base, head, milestone, tpl string
	var assignees, labels, projects, reviewers []string
	var web, draft, fill, fillFirst, fillAll, dry, noEdit bool
	var t text
	return alias(cmd("create", "Propose changes", func(c *cobra.Command, _ []string) error {
		repo, err := a.base()
		if err != nil {
			return err
		}
		s, err := a.site()
		if err != nil {
			return err
		}
		var r M
		if err := a.get("repos/"+repo, &r); err != nil {
			return err
		}
		if yes(r, "fork") && a.repo == "" {
			// From a fork, changes usually go to where it came from.
			repo = str(r, "parent", "full_name")
			r, _ = r["parent"].(map[string]any)
		}
		if base == "" {
			b, _ := currentBranch()
			if v, _ := git("config", "--get", "branch."+b+".merg-base"); v != "" {
				base = v
			} else {
				base = str(r, "default_branch")
			}
		}
		if head == "" {
			b, err := currentBranch()
			if err != nil {
				return err
			}
			if head, err = a.pushed(repo, b, dry); err != nil {
				return err
			}
		}
		log := func(f string) []string {
			rem := ""
			for _, x := range remotes() {
				if strings.EqualFold(x.path, repo) {
					rem = x.name + "/"
				}
			}
			from := rem + base
			if _, err := git("rev-parse", "--verify", "-q", from); err != nil {
				from = base
			}
			out, _ := git("log", "--reverse", "--format="+f+"%x00", from+"..HEAD")
			var l []string
			for _, x := range strings.Split(out, "\x00") {
				if x = strings.TrimSpace(x); x != "" {
					l = append(l, x)
				}
			}
			return l
		}
		body, err := t.read(a, a.pullTemplate(repo, tpl))
		if err != nil {
			return err
		}
		if fill || fillFirst || fillAll {
			l := log("%s")
			if len(l) == 0 {
				return fmt.Errorf("there are no commits between %s and this branch", base)
			}
			h, b := l[0], ""
			switch {
			case fillAll:
				b = "- " + strings.Join(log("**%s**%n%n%b"), "\n\n- ")
			case len(l) == 1 || fillFirst:
				b = first(log("%b"))
			default:
				n, _ := currentBranch()
				h, b = strings.ReplaceAll(strings.ReplaceAll(path.Base(n), "-", " "), "_", " "), "- "+strings.Join(l, "\n- ")
			}
			if title == "" {
				title = h
			}
			if !t.set() {
				body = b
			}
		}
		if web {
			q := url.Values{"expand": {"1"}}
			for k, v := range map[string]string{"title": title, "body": body, "labels": strings.Join(labels, ","), "assignees": strings.Join(assignees, ",")} {
				if v != "" {
					q.Set(k, v)
				}
			}
			return a.open(s.url + "/" + repo + "/compare/" + escPath(base) + "..." + escPath(head) + "?" + q.Encode())
		}
		if title == "" {
			if !a.ask {
				return bad("--title and --body, or --fill, are needed when nobody can be asked")
			}
			fmt.Fprintf(a.err, "\nA pull request for %s into %s in %s\n\n", a.cool(head), a.cool(base), repo)
			if title, err = a.question("Title:", first(log("%s"))); err != nil {
				return err
			}
			if !t.set() {
				if y, _ := a.question("Write a description in an editor? [Y/n]", "y"); strings.HasPrefix(strings.ToLower(y), "y") {
					if body, err = a.edit(a.pullTemplate(repo, tpl)); err != nil {
						return err
					}
				}
			}
		}
		if title == "" {
			return errors.New("a pull request needs a title")
		}
		in := M{"title": title, "body": body, "head": head, "base": base, "draft": draft, "maintainer_can_modify": !noEdit}
		if dry {
			fmt.Fprintln(a.out, "Would have made this pull request:")
			for _, k := range []string{"title", "draft", "base", "head", "maintainer_can_modify", "body"} {
				fmt.Fprintf(a.out, "%s:\t%v\n", k, in[k])
			}
			return nil
		}
		var m M
		if err := a.do("POST", "repos/"+repo+"/pulls", in, &m); err != nil {
			return err
		}
		fmt.Fprintln(a.out, str(m, "html_url"))
		n := num(m, "number")
		if len(labels)+len(assignees) > 0 || milestone != "" {
			in := M{}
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
			if err := a.do("PATCH", fmt.Sprintf("repos/%s/issues/%d", repo, n), in, nil); err != nil {
				return err
			}
		}
		if len(reviewers) > 0 {
			if err := a.reviewers(repo, n, "POST", reviewers); err != nil {
				return err
			}
		}
		if len(projects) > 0 {
			return a.project(repo, str(m, "node_id"), projects, nil)
		}
		return nil
	}, t.flags("pull request"), t.withEditor, func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&title, "title", "t", "", "`title` of the pull request")
		f.StringVarP(&base, "base", "B", "", "merge into this `branch`")
		f.StringVarP(&head, "head", "H", "", "the `branch` with the changes, or OWNER:BRANCH")
		f.BoolVarP(&draft, "draft", "d", false, "it isn't ready yet")
		f.BoolVarP(&fill, "fill", "f", false, "title and text from the commits")
		f.BoolVar(&fillFirst, "fill-first", false, "title and text from the first commit")
		f.BoolVar(&fillAll, "fill-verbose", false, "title and text from all commits, with their messages")
		f.StringSliceVarP(&reviewers, "reviewer", "r", nil, "ask this `person` or team for a review")
		f.StringSliceVarP(&assignees, "assignee", "a", nil, "give it to this `person`; @me is you")
		f.StringSliceVarP(&labels, "label", "l", nil, "add this `label`")
		f.StringSliceVarP(&projects, "project", "p", nil, "add it to the project with this `title`")
		f.StringVarP(&milestone, "milestone", "m", "", "add it to this `milestone`")
		f.StringVarP(&tpl, "template", "T", "", "start with the template of this `name`")
		f.BoolVar(&noEdit, "no-maintainer-edit", false, "keep maintainers from pushing to the branch")
		f.BoolVar(&dry, "dry-run", false, "show what would be made")
		f.BoolVarP(&web, "web", "w", false, "write it in a browser")
	}), "new")
}

func (a *app) pullTemplate(repo, name string) string {
	o, r, _ := strings.Cut(repo, "/")
	var v struct {
		Repository struct{ PullRequestTemplates []M }
	}
	if a.graphql("query($o:String!,$r:String!){repository(owner:$o,name:$r){pullRequestTemplates{filename,body}}}", M{"o": o, "r": r}, &v) != nil {
		return ""
	}
	for _, t := range v.Repository.PullRequestTemplates {
		if name == "" || strings.EqualFold(path.Base(str(t, "filename")), path.Base(name)) {
			return str(t, "body")
		}
	}
	return ""
}

// pushed sees to it that a branch is on the server and says how a pull
// request names it.
func (a *app) pushed(repo, branch string, dry bool) (string, error) {
	name := func(p string) string {
		if strings.EqualFold(p, repo) {
			return branch
		}
		return strings.Split(p, "/")[0] + ":" + branch
	}
	here, err := git("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	s, err := a.site()
	if err != nil {
		return "", err
	}
	var mine []remote
	for _, r := range remotes() {
		if a.conf.find(r.host) == s.name || strings.Split(r.host, ":")[0] == strings.Split(s.name, ":")[0] {
			mine = append(mine, r)
		}
	}
	if up, _ := git("config", "--get", "branch."+branch+".remote"); up != "" {
		slices.SortStableFunc(mine, func(x, y remote) int { return b2i(y.name == up) - b2i(x.name == up) })
	}
	for _, r := range mine {
		var m M
		if a.get("repos/"+r.path+"/git/ref/heads/"+escPath(branch), &m) == nil && str(m, "object", "sha") == here {
			return name(r.path), nil
		}
	}
	if dry {
		return name(repo), nil
	}
	for _, r := range mine {
		var m M
		if a.get("repos/"+r.path, &m) == nil && yes(m, "permissions", "push") {
			if a.ask {
				if y, _ := a.question(fmt.Sprintf("Push %s to %s? [Y/n]", branch, r.path), "y"); !strings.HasPrefix(strings.ToLower(y), "y") {
					return "", quiet(2)
				}
			}
			if err := a.gitRun("push", "--set-upstream", r.name, "HEAD:refs/heads/"+branch); err != nil {
				return "", errors.New("the branch couldn't be pushed")
			}
			return name(r.path), nil
		}
	}
	return "", fmt.Errorf("push the branch %s first, to %s or to a fork of it (merg repo fork --remote)", branch, repo)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// reviewers asks people and teams for a review, or stops asking.
func (a *app) reviewers(repo string, n int64, method string, l []string) error {
	in := M{}
	var users, teams []string
	for _, x := range l {
		if _, t, ok := strings.Cut(x, "/"); ok {
			teams = append(teams, t)
		} else {
			users = append(users, x)
		}
	}
	users, err := a.people(users)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		in["reviewers"] = users
	}
	if len(teams) > 0 {
		in["team_reviewers"] = teams
	}
	return a.do(method, fmt.Sprintf("repos/%s/pulls/%d/requested_reviewers", repo, n), in, nil)
}

// checksOf sums up the checks of a pull request.
func checksOf(m M) (pass, fail, wait int) {
	for _, c := range objs(m, "statusCheckRollup") {
		switch bucket(c) {
		case "pass", "skipping":
			pass++
		case "pending":
			wait++
		default:
			fail++
		}
	}
	return
}

func bucket(c M) string {
	s := or(str(c, "conclusion"), str(c, "state"), str(c, "status"))
	switch s {
	case "SUCCESS":
		return "pass"
	case "SKIPPED", "NEUTRAL":
		return "skipping"
	case "ERROR", "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE":
		return "fail"
	case "CANCELLED":
		return "cancel"
	}
	return "pending"
}

func (a *app) checkLine(m M) string {
	p, f, w := checksOf(m)
	switch {
	case f > 0:
		return a.wrong(fmt.Sprintf("× %d/%d checks failing", f, p+f+w))
	case w > 0:
		return a.wait("- Checks pending")
	case p > 0:
		return a.good("✓ Checks passing")
	}
	return ""
}

func (a *app) decision(s string) string {
	switch s {
	case "APPROVED":
		return a.good("✓ Approved")
	case "CHANGES_REQUESTED":
		return a.wrong("+ Changes requested")
	case "REVIEW_REQUIRED":
		return a.wait("- Review required")
	}
	return ""
}

func (a *app) pullStatus() *cobra.Command {
	var o output
	var conflict bool
	return cmd("status", "Show the pull requests that concern you", func(*cobra.Command, []string) error {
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
			sel = []string{"number", "title", "headRefName", "isDraft", "state", "reviewDecision", "statusCheckRollup", "mergeable"}
		}
		show := func(l []M) {
			for _, p := range l {
				fmt.Fprintf(a.out, "  %s  %s %s\n", a.paint(stateColor(str(p, "state"), yes(p, "isDraft")), "#"+str(p, "number")), str(p, "title"), a.cool("["+str(p, "headRefName")+"]"))
				x := []string{a.checkLine(p), a.decision(str(p, "reviewDecision"))}
				if conflict && str(p, "mergeable") == "CONFLICTING" {
					x = append(x, a.wrong("× This branch has conflicts"))
				}
				if s := strings.TrimSpace(strings.Join(x, " ")); s != "" {
					fmt.Fprintln(a.out, "  "+s)
				}
			}
			if len(l) == 0 {
				fmt.Fprintln(a.out, a.dim("  None"))
			}
			fmt.Fprintln(a.out)
		}
		out := M{"currentBranch": nil}
		if want == nil {
			fmt.Fprintf(a.out, "\nRelevant pull requests in %s\n\n", repo)
		}
		if _, n, err := a.findPull(""); err == nil {
			m, err := a.one(repo, "PullRequest", n, ask(pullFields, sel))
			if err != nil {
				return err
			}
			out["currentBranch"] = m
			if want == nil {
				fmt.Fprintln(a.out, a.bold("Current branch"))
				show([]M{m})
			}
		} else if want == nil && a.repo == "" {
			fmt.Fprintf(a.out, "%s\n  %s\n\n", a.bold("Current branch"), a.dim(err.Error()))
		}
		for _, x := range [][3]string{{"createdBy", "Created by you", "author:@me"}, {"needsReview", "Requesting a code review from you", "review-requested:@me"}} {
			l, _, err := a.found("PullRequest", "is:pr is:open "+x[2]+" repo:"+repo, ask(pullFields, sel), 30)
			if err != nil {
				return err
			}
			out[x[0]] = l
			if want == nil {
				fmt.Fprintln(a.out, a.bold(x[1]))
				show(l)
			}
		}
		if want != nil {
			return o.print(a, out)
		}
		return nil
	}, o.flags(names(pullFields)...), func(c *cobra.Command) {
		c.Flags().BoolVarP(&conflict, "conflict-status", "c", false, "say which have conflicts")
	})
}

func (a *app) pullView() *cobra.Command {
	var o output
	var web, all bool
	return cmd("view [<number> | <url> | <branch>]", "Show a pull request", func(_ *cobra.Command, args []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		sel := want
		if want == nil {
			sel = []string{"number", "title", "state", "isDraft", "body", "author", "createdAt", "url", "labels", "assignees", "milestone", "comments", "reviews", "projectItems", "reviewRequests", "additions", "deletions", "baseRefName", "headRefName", "statusCheckRollup", "reviewDecision", "mergeable", "commits", "autoMergeRequest"}
		}
		if web {
			sel = []string{"url"}
		}
		m, err := a.one(repo, "PullRequest", n, ask(pullFields, sel))
		if err != nil {
			return err
		}
		if web {
			return a.open(str(m, "url"))
		}
		if want != nil {
			return o.print(a, pick(m, want))
		}
		var said []M
		for _, r := range objs(m, "reviews") {
			if str(r, "body") != "" || str(r, "state") != "COMMENTED" {
				said = append(said, r)
			}
		}
		said = append(said, objs(m, "comments")...)
		slices.SortStableFunc(said, func(x, y M) int {
			return strings.Compare(or(str(x, "createdAt"), str(x, "submittedAt")), or(str(y, "createdAt"), str(y, "submittedAt")))
		})
		state := str(m, "state")
		if yes(m, "isDraft") && state == "OPEN" {
			state = "DRAFT"
		}
		a.page()
		var rev []string
		seen := map[string]bool{}
		for _, r := range objs(m, "reviewRequests") {
			seen[str(r, "login")] = true
			rev = append(rev, or(str(r, "login"), str(r, "slug"))+" (Requested)")
		}
		last := map[string]string{}
		for _, r := range objs(m, "reviews") {
			if s := str(r, "state"); s != "COMMENTED" || last[str(r, "author", "login")] == "" {
				last[str(r, "author", "login")] = s
			}
		}
		for _, k := range sorted(last) {
			if !seen[k] {
				rev = append(rev, k+" ("+sentence(last[k])+")")
			}
		}
		if !a.tty {
			if all {
				a.said(said)
				return nil
			}
			fmt.Fprintf(a.out, "title:\t%s\nstate:\t%s\nauthor:\t%s\nlabels:\t%s\nassignees:\t%s\nreviewers:\t%s\nprojects:\t%s\nmilestone:\t%s\nnumber:\t%d\nurl:\t%s\nadditions:\t%s\ndeletions:\t%s\nauto-merge:\t%s\n--\n%s\n", str(m, "title"), state, str(m, "author", "login"), logins(objs(m, "labels"), "name"), logins(objs(m, "assignees"), "login"), strings.Join(rev, ", "), projectNames(m), str(m, "milestone", "title"), n, str(m, "url"), str(m, "additions"), str(m, "deletions"), map[bool]string{true: "enabled", false: "disabled"}[m["autoMergeRequest"] != nil], str(m, "body"))
			return nil
		}
		fmt.Fprintf(a.out, "%s %s\n%s, %s wants to merge %s into %s from %s %s\n%s %s %s\n", a.bold(str(m, "title")), a.dim(fmt.Sprintf("%s#%d", repo, n)), a.paint(stateColor(str(m, "state"), yes(m, "isDraft")), sentence(state)), str(m, "author", "login"), count(int64(len(objs(m, "commits"))), "commit"), a.cool(str(m, "baseRefName")), a.cool(str(m, "headRefName")), a.dim(ago(when(m, "createdAt"))), a.good("+"+str(m, "additions")), a.wrong("-"+str(m, "deletions")), strings.TrimSpace(a.checkLine(m)+" "+a.decision(str(m, "reviewDecision"))))
		if str(m, "mergeable") == "CONFLICTING" && state != "MERGED" {
			fmt.Fprintln(a.out, a.wrong("× This branch has conflicts with "+str(m, "baseRefName")))
		}
		a.facts(m, [][2]string{{"Reviewers", strings.Join(rev, ", ")}, {"Assignees", logins(objs(m, "assignees"), "login")}, {"Labels", logins(objs(m, "labels"), "name")}, {"Projects", projectNames(m)}, {"Milestone", str(m, "milestone", "title")}})
		a.prose(str(m, "body"))
		if len(said) > 0 {
			if !all {
				if len(said) > 1 {
					fmt.Fprintln(a.out, a.dim(fmt.Sprintf("———— %d more not shown, --comments shows them ————\n", len(said)-1)))
				}
				said = said[len(said)-1:]
			}
			a.said(said)
		}
		fmt.Fprintln(a.out, a.dim("On the web: "+str(m, "url")))
		return nil
	}, o.flags(names(pullFields)...), func(c *cobra.Command) {
		c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser")
		c.Flags().BoolVarP(&all, "comments", "c", false, "show all comments and reviews")
	})
}

func sentence(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, "_", " "))
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (a *app) pullCheckout() *cobra.Command {
	var branch string
	var detach, force, sub bool
	return cmd("checkout [<number> | <url> | <branch>]", "Check out a pull request", func(_ *cobra.Command, args []string) error {
		return a.checkout(first(args), branch, detach, force, sub)
	}, func(c *cobra.Command) {
		c.Flags().StringVarP(&branch, "branch", "b", "", "`name` for the branch here")
		c.Flags().BoolVar(&detach, "detach", false, "without a branch")
		c.Flags().BoolVarP(&force, "force", "f", false, "throw away what a branch of that name has here")
		c.Flags().BoolVar(&sub, "recurse-submodules", false, "bring submodules up to date too")
	})
}

func (a *app) checkout(s, branch string, detach, force, sub bool) error {
	if s == "" {
		return bad("name a pull request")
	}
	repo, n, err := a.findPull(s)
	if err != nil {
		return err
	}
	m, err := a.one(repo, "PullRequest", n, "{headRefName,isCrossRepository,maintainerCanModify,headRepository{nameWithOwner},headRepositoryOwner{login}}")
	if err != nil {
		return err
	}
	rem, headRem := "", ""
	for _, r := range remotes() {
		if strings.EqualFold(r.path, repo) && rem == "" {
			rem = r.name
		}
		if strings.EqualFold(r.path, str(m, "headRepository", "nameWithOwner")) && headRem == "" {
			headRem = r.name
		}
	}
	if rem == "" {
		t, err := a.site()
		if err != nil {
			return err
		}
		rem = a.cloneURL(t, repo)
	}
	head := str(m, "headRefName")
	if branch == "" {
		branch = head
		if yes(m, "isCrossRepository") && (head == "main" || head == "master") {
			branch = str(m, "headRepositoryOwner", "login") + "/" + head
		}
	}
	from, ref := rem, fmt.Sprintf("refs/pull/%d/head", n)
	if headRem != "" {
		from, ref = headRem, "refs/heads/"+head
	}
	if err := a.gitRun("fetch", "--no-tags", from, ref); err != nil {
		return err
	}
	if detach {
		err = a.gitRun("checkout", "--detach", "FETCH_HEAD")
	} else if _, e := git("rev-parse", "-q", "--verify", "refs/heads/"+branch); e != nil {
		err = a.gitRun("checkout", "-b", branch, "FETCH_HEAD")
	} else if err = a.gitRun("checkout", branch); err == nil {
		if force {
			err = a.gitRun("reset", "--hard", "FETCH_HEAD")
		} else {
			err = a.gitRun("merge", "--ff-only", "FETCH_HEAD")
		}
	}
	if err != nil {
		return err
	}
	if !detach {
		// So that merg finds the pull request again, and pushes go to it.
		git("config", "branch."+branch+".remote", from)
		git("config", "branch."+branch+".merge", ref)
		if headRem == "" && yes(m, "maintainerCanModify") {
			t, _ := a.site()
			git("config", "branch."+branch+".pushRemote", a.cloneURL(t, str(m, "headRepository", "nameWithOwner")))
		}
	}
	if sub {
		if err := a.gitRun("submodule", "sync", "--recursive"); err != nil {
			return err
		}
		return a.gitRun("submodule", "update", "--init", "--recursive")
	}
	return nil
}

func (a *app) pullChecks() *cobra.Command {
	var o output
	var web, watch, required, fast bool
	var every int
	fields := []string{"bucket", "completedAt", "description", "event", "link", "name", "startedAt", "state", "workflow"}
	return cmd("checks [<number> | <url> | <branch>]", "Show the checks of a pull request", func(_ *cobra.Command, args []string) error {
		want, err := o.want()
		if err != nil {
			return err
		}
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		if web {
			t, _ := a.site()
			return a.open(fmt.Sprintf("%s/%s/pull/%d/checks", t.url, repo, n))
		}
		for {
			sel := ask(pullFields, []string{"statusCheckRollup", "headRefName", "baseRefName"})
			if required {
				sel = strings.Replace(sel, "...on CheckRun{", "...on CheckRun{isRequired(pullRequestNumber:"+fmt.Sprint(n)+"),", 1)
				sel = strings.Replace(sel, "...on StatusContext{", "...on StatusContext{isRequired(pullRequestNumber:"+fmt.Sprint(n)+"),", 1)
			}
			m, err := a.one(repo, "PullRequest", n, sel)
			if err != nil {
				return err
			}
			var l []M
			for _, c := range objs(m, "statusCheckRollup") {
				if required && !yes(c, "isRequired") {
					continue
				}
				l = append(l, M{"name": or(str(c, "name"), str(c, "context")), "state": or(str(c, "conclusion"), str(c, "state"), str(c, "status")), "bucket": bucket(c), "link": or(str(c, "detailsUrl"), str(c, "targetUrl")), "startedAt": c["startedAt"], "completedAt": c["completedAt"], "description": or(str(c, "description"), str(c, "title")), "workflow": str(c, "workflowName"), "event": str(c, "event")})
			}
			if len(l) == 0 {
				return fmt.Errorf("no checks were reported on the branch %q", str(m, "headRefName"))
			}
			rank := map[string]int{"fail": 0, "cancel": 1, "pending": 2, "skipping": 3, "pass": 4}
			slices.SortStableFunc(l, func(x, y M) int {
				return rank[str(x, "bucket")]*1000 - rank[str(y, "bucket")]*1000 + strings.Compare(str(x, "name"), str(y, "name"))
			})
			c := map[string]int{}
			for _, x := range l {
				c[str(x, "bucket")]++
			}
			if watch && c["pending"] > 0 && !(fast && c["fail"] > 0) {
				if a.tty {
					fmt.Fprintf(a.err, "\r%d pending, %d failed, %d passed ", c["pending"], c["fail"], c["pass"])
				}
				time.Sleep(time.Duration(max(1, every)) * time.Second)
				continue
			}
			if want != nil {
				for i := range l {
					l[i] = pick(l[i], want)
				}
				return o.print(a, l)
			}
			if a.tty {
				fmt.Fprintf(a.out, "%s\n%d cancelled, %d failing, %d successful, %d skipped, and %d pending checks\n\n", a.bold(map[bool]string{true: "Some checks were not successful", false: map[bool]string{true: "Some checks are still pending", false: "All checks were successful"}[c["pending"] > 0]}[c["fail"]+c["cancel"] > 0]), c["cancel"], c["fail"], c["pass"], c["skipping"], c["pending"])
			}
			t := a.table("", "name", "description", "elapsed", "url")
			for _, x := range l {
				d := ""
				if !when(x, "startedAt").IsZero() && !when(x, "completedAt").IsZero() {
					d = when(x, "completedAt").Sub(when(x, "startedAt")).Round(time.Second).String()
				}
				name := str(x, "name")
				if w := str(x, "workflow"); w != "" {
					name = w + "/" + name
				}
				b := str(x, "bucket")
				if a.tty {
					s := map[string][2]string{"pass": {"32", "✓"}, "fail": {"31", "X"}, "cancel": {"90", "-"}, "skipping": {"90", "-"}, "pending": {"33", "*"}}[b]
					t.row(paintCell(s[0], s[1]), name, str(x, "description"), d, str(x, "link"))
				} else {
					t.row(name, b, or(d, "0"), str(x, "link"), str(x, "description"))
				}
			}
			t.print()
			if c["fail"]+c["cancel"] > 0 {
				return quiet(1)
			}
			if c["pending"] > 0 {
				return quiet(8)
			}
			return nil
		}
	}, o.flags(fields...), func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVarP(&web, "web", "w", false, "show them in a browser")
		f.BoolVar(&watch, "watch", false, "wait until they are done")
		f.BoolVar(&fast, "fail-fast", false, "with --watch, stop at the first that fails")
		f.IntVarP(&every, "interval", "i", 10, "with --watch, `seconds` between looks")
		f.BoolVar(&required, "required", false, "only those that have to pass")
	})
}

func (a *app) pullDiff() *cobra.Command {
	var web, patch, nameOnly bool
	var color string
	var exclude []string
	return cmd("diff [<number> | <url> | <branch>]", "Show the changes of a pull request", func(_ *cobra.Command, args []string) error {
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		if web {
			t, _ := a.site()
			return a.open(fmt.Sprintf("%s/%s/pull/%d/files", t.url, repo, n))
		}
		kind := "diff"
		if patch {
			kind = "patch"
		}
		x, err := a.send("GET", fmt.Sprintf("repos/%s/pulls/%d", repo, n), nil, http.Header{"Accept": {"application/vnd.github." + kind}})
		if err != nil {
			return err
		}
		defer x.Body.Close()
		if x.StatusCode != 200 {
			return a.fail(x)
		}
		b, err := io.ReadAll(x.Body)
		if err != nil {
			return err
		}
		switch color {
		case "always":
			a.color = true
		case "never":
			a.color = false
		case "auto":
		default:
			return bad("--color is always, never or auto")
		}
		a.page()
		skip := false
		for _, l := range strings.SplitAfter(string(b), "\n") {
			if r, ok := strings.CutPrefix(l, "diff --git "); ok {
				_, name, _ := strings.Cut(strings.TrimSpace(r), " b/")
				skip = slices.ContainsFunc(exclude, func(p string) bool {
					ok, _ := path.Match(p, name)
					ok2, _ := path.Match(p, path.Base(name))
					return ok || ok2 || strings.HasPrefix(name, strings.TrimSuffix(p, "/")+"/")
				})
				if nameOnly && !skip {
					fmt.Fprintln(a.out, strings.Trim(name, `"`))
				}
			}
			if skip || nameOnly {
				continue
			}
			if a.color {
				s := strings.TrimSuffix(l, "\n")
				c := ""
				switch {
				case strings.HasPrefix(s, "diff --git"), strings.HasPrefix(s, "+++"), strings.HasPrefix(s, "---"), strings.HasPrefix(s, "index "):
					c = "1"
				case strings.HasPrefix(s, "@@"):
					c = "36"
				case strings.HasPrefix(s, "+"):
					c = "32"
				case strings.HasPrefix(s, "-"):
					c = "31"
				}
				if c != "" {
					l = a.paint(c, s) + l[len(s):]
				}
			}
			fmt.Fprint(a.out, l)
		}
		return nil
	}, func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVarP(&web, "web", "w", false, "show them in a browser")
		f.BoolVar(&patch, "patch", false, "one patch for each commit")
		f.BoolVar(&nameOnly, "name-only", false, "only the names of the files")
		f.StringVar(&color, "color", "auto", "always, never or auto")
		f.StringSliceVarP(&exclude, "exclude", "e", nil, "leave out files that match this `pattern`")
	})
}

func (a *app) pullReview() *cobra.Command {
	var approve, comment, request bool
	var t text
	return cmd("review [<number> | <url> | <branch>]", "Review a pull request", func(_ *cobra.Command, args []string) error {
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		if b2i(approve)+b2i(comment)+b2i(request) != 1 {
			return bad("use one of --approve, --request-changes and --comment")
		}
		body, err := t.read(a, "")
		if err != nil {
			return err
		}
		if body == "" && !approve {
			return bad("say something with --body")
		}
		ev := "APPROVE"
		if comment {
			ev = "COMMENT"
		} else if request {
			ev = "REQUEST_CHANGES"
		}
		if err := a.do("POST", fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, n), M{"event": ev, "body": body}, nil); err != nil {
			return err
		}
		a.note("%s %s#%d", map[string]string{"APPROVE": "Approved", "COMMENT": "Reviewed", "REQUEST_CHANGES": "Requested changes to"}[ev], repo, n)
		return nil
	}, t.flags("review"), func(c *cobra.Command) {
		c.Flags().BoolVarP(&approve, "approve", "a", false, "it is good")
		c.Flags().BoolVarP(&comment, "comment", "c", false, "only a remark")
		c.Flags().BoolVarP(&request, "request-changes", "r", false, "something has to change first")
	})
}

func (a *app) pullMerge() *cobra.Command {
	var merge, squash, rebase, auto, noAuto, del, admin bool
	var subject, match, mail string
	var t text
	return cmd("merge [<number> | <url> | <branch>]", "Merge a pull request", func(c *cobra.Command, args []string) error {
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		m, err := a.one(repo, "PullRequest", n, "{id,title,state,isDraft,mergeStateStatus,baseRefName,headRefName}")
		if err != nil {
			return err
		}
		what := fmt.Sprintf("%s#%d (%s)", repo, n, str(m, "title"))
		if noAuto {
			if err := a.graphql("mutation($i:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$i}){clientMutationId}}", M{"i": m["id"]}, nil); err != nil {
				return err
			}
			a.note("%s won't be merged by itself any more", what)
			return nil
		}
		if str(m, "state") == "MERGED" {
			a.warn("%s was already merged", what)
			if del {
				return a.dropBranch(repo, n)
			}
			return nil
		}
		if b2i(merge)+b2i(squash)+b2i(rebase) > 1 {
			return bad("use one of --merge, --squash and --rebase")
		}
		how := map[bool]string{true: "squash"}[squash] + map[bool]string{true: "rebase"}[rebase] + map[bool]string{true: "merge"}[merge]
		if how == "" {
			var r M
			if err := a.get("repos/"+repo, &r); err != nil {
				return err
			}
			var ways []string
			for _, w := range [][2]string{{"allow_merge_commit", "merge"}, {"allow_squash_merge", "squash"}, {"allow_rebase_merge", "rebase"}} {
				if yes(r, w[0]) {
					ways = append(ways, w[1])
				}
			}
			switch {
			case len(ways) == 1:
				how = ways[0]
			case a.ask:
				if how, err = a.question("How? ["+strings.Join(ways, "/")+"]", first(ways)); err != nil {
					return err
				}
				if !slices.Contains(ways, how) {
					return bad("that isn't one of them")
				}
			default:
				return bad("use --merge, --squash or --rebase when nobody can be asked")
			}
		}
		body, err := t.read(a, "")
		if err != nil {
			return err
		}
		if auto {
			in := M{"i": m["id"], "m": strings.ToUpper(how)}
			if subject != "" {
				in["h"] = subject
			}
			if t.set() {
				in["b"] = body
			}
			err := a.graphql("mutation($i:ID!,$m:PullRequestMergeMethod,$h:String,$b:String){enablePullRequestAutoMerge(input:{pullRequestId:$i,mergeMethod:$m,commitHeadline:$h,commitBody:$b}){clientMutationId}}", in, nil)
			if err == nil {
				a.note("%s will be merged when everything it needs is there", what)
				return nil
			}
			if !strings.Contains(err.Error(), "clean status") {
				return err
			}
		}
		in := M{"merge_method": how}
		if subject != "" {
			in["commit_title"] = subject
		}
		if t.set() {
			in["commit_message"] = body
		}
		if match != "" {
			in["sha"] = match
		}
		if admin {
			in["bypass_rules"] = true
		}
		var res M
		if err := a.do("PUT", fmt.Sprintf("repos/%s/pulls/%d/merge", repo, n), in, &res); err != nil {
			return err
		}
		if !yes(res, "merged") {
			a.note("%s: %s", what, str(res, "message"))
			return nil
		}
		a.note("%s %s", map[string]string{"merge": "Merged", "squash": "Squashed and merged", "rebase": "Rebased and merged"}[how], what)
		if del {
			return a.dropBranch(repo, n)
		}
		return nil
	}, t.flags("commit"), func(c *cobra.Command) {
		f := c.Flags()
		f.BoolVarP(&merge, "merge", "m", false, "with a merge commit")
		f.BoolVarP(&squash, "squash", "s", false, "as one commit")
		f.BoolVarP(&rebase, "rebase", "r", false, "commit by commit, without a merge commit")
		f.BoolVar(&auto, "auto", false, "as soon as everything it needs is there")
		f.BoolVar(&noAuto, "disable-auto", false, "don't merge it by itself any more")
		f.BoolVarP(&del, "delete-branch", "d", false, "delete the branch afterwards, here and there")
		f.BoolVar(&admin, "admin", false, "go around the rules, if you may")
		f.StringVarP(&subject, "subject", "t", "", "first `line` of the commit message")
		f.StringVar(&match, "match-head-commit", "", "only if the branch still ends at this `commit`")
		f.StringVarP(&mail, "author-email", "A", "", "`address` of the author of the commit")
	})
}

// dropBranch deletes the branch of a pull request, there and here.
func (a *app) dropBranch(repo string, n int64) error {
	m, err := a.one(repo, "PullRequest", n, "{baseRefName,headRefName,headRepository{nameWithOwner}}")
	if err != nil {
		return err
	}
	b := str(m, "headRefName")
	if h := str(m, "headRepository", "nameWithOwner"); h != "" {
		if err := a.do("DELETE", "repos/"+h+"/git/refs/heads/"+escPath(b), nil, nil); err != nil {
			var f *failure
			if !errors.As(err, &f) || f.Code != 422 && f.Code != 404 {
				return err
			}
		} else {
			a.note("Deleted the branch %s", b)
		}
	}
	if a.repo != "" && len(remotes()) == 0 {
		return nil
	}
	if cur, err := currentBranch(); err == nil && cur == b {
		base := str(m, "baseRefName")
		if err := a.gitRun("checkout", base); err != nil {
			return nil
		}
		for _, r := range remotes() {
			if strings.EqualFold(r.path, repo) {
				a.gitRun("pull", "--ff-only", r.name, base)
				break
			}
		}
	}
	if _, err := git("rev-parse", "-q", "--verify", "refs/heads/"+b); err == nil {
		if _, err := git("branch", "-D", b); err == nil {
			a.note("Deleted the branch %s here", b)
		}
	}
	return nil
}

func (a *app) pullReady() *cobra.Command {
	var undo bool
	return cmd("ready [<number> | <url> | <branch>]", "Say that a draft is ready", func(_ *cobra.Command, args []string) error {
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		m, err := a.one(repo, "PullRequest", n, "{id,isDraft}")
		if err != nil {
			return err
		}
		f, s := "markPullRequestReadyForReview", "is ready for review"
		if undo {
			f, s = "convertPullRequestToDraft", "is a draft"
		}
		if yes(m, "isDraft") == undo {
			a.warn("%s#%d already %s", repo, n, s)
			return nil
		}
		if err := a.graphql("mutation($i:ID!){"+f+"(input:{pullRequestId:$i}){pullRequest{id}}}", M{"i": m["id"]}, nil); err != nil {
			return err
		}
		a.note("%s#%d %s", repo, n, s)
		return nil
	}, func(c *cobra.Command) { c.Flags().BoolVar(&undo, "undo", false, "make it a draft again") })
}

func (a *app) pullUpdate() *cobra.Command {
	var rebase bool
	return cmd("update-branch [<number> | <url> | <branch>]", "Bring the newest base into a pull request", func(_ *cobra.Command, args []string) error {
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		m, err := a.one(repo, "PullRequest", n, "{id,headRefOid}")
		if err != nil {
			return err
		}
		if err := a.graphql("mutation($i:ID!,$h:GitObjectID,$m:PullRequestBranchUpdateMethod){updatePullRequestBranch(input:{pullRequestId:$i,expectedHeadOid:$h,updateMethod:$m}){pullRequest{id}}}", M{"i": m["id"], "h": m["headRefOid"], "m": map[bool]string{true: "REBASE", false: "MERGE"}[rebase]}, nil); err != nil {
			return err
		}
		a.note("Updated the branch of %s#%d", repo, n)
		return nil
	}, func(c *cobra.Command) { c.Flags().BoolVar(&rebase, "rebase", false, "rebase instead of merging") })
}

func (a *app) pullRevert() *cobra.Command {
	var title string
	var draft bool
	var t text
	return cmd("revert <number>", "Propose to take a merged pull request back", func(_ *cobra.Command, args []string) error {
		repo, n, err := a.findPull(args[0])
		if err != nil {
			return err
		}
		m, err := a.one(repo, "PullRequest", n, "{id}")
		if err != nil {
			return err
		}
		in := M{"i": m["id"], "d": draft}
		if title != "" {
			in["t"] = title
		}
		if t.set() {
			if in["b"], err = t.read(a, ""); err != nil {
				return err
			}
		}
		var v M
		if err := a.graphql("mutation($i:ID!,$t:String,$b:String,$d:Boolean){revertPullRequest(input:{pullRequestId:$i,title:$t,body:$b,draft:$d}){revertPullRequest{url}}}", in, &v); err != nil {
			return err
		}
		fmt.Fprintln(a.out, str(v, "revertPullRequest", "revertPullRequest", "url"))
		return nil
	}, t.flags("pull request"), func(c *cobra.Command) {
		c.Flags().StringVarP(&title, "title", "t", "", "`title` of the new pull request")
		c.Flags().BoolVarP(&draft, "draft", "d", false, "as a draft")
	})
}

// pullVersions shows how a pull request changed between pushes.
func (a *app) pullVersions() *cobra.Command {
	return cmd("versions [<number> | <url> | <branch>] [<from>..<to>]", "List what was pushed to a pull request, or compare two pushes", func(_ *cobra.Command, args []string) error {
		repo, n, err := a.findPull(first(args))
		if err != nil {
			return err
		}
		if len(args) > 1 {
			f, t, _ := strings.Cut(args[1], "..")
			var m M
			if err := a.get(fmt.Sprintf("repos/%s/pulls/%d/versions/%s", repo, n, esc(f+"..."+strings.TrimPrefix(t, "."))), &m); err != nil {
				return err
			}
			a.page()
			_, err := fmt.Fprintln(a.out, strings.TrimRight(str(m, "range_diff"), "\n"))
			return err
		}
		l, err := a.list(fmt.Sprintf("repos/%s/pulls/%d/versions", repo, n), "", 200)
		if err != nil {
			return err
		}
		t := a.table("version", "commit", "by", "pushed")
		for _, x := range l {
			t.row(paintCell("32", str(x, "number")), paintCell("36", str(x, "head_sha")[:min(10, len(str(x, "head_sha")))]), str(x, "user", "login"), a.time(x, "created_at"))
		}
		t.print()
		return nil
	})
}
