package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// projects works with projects through GraphQL.
func (a *app) projects() *cobra.Command {
	var owner, title, format, jq, tpl string
	var limit int
	var undo, closed, web, drafts bool
	var desc, readme, vis, id, item, field, project, kind, choice, iteration, date, body, link, team, src, dst, query string
	var number float64
	var options []string
	var wipe bool
	c := group("project <command>", "Work with projects")

	const fields = "id,number,title,shortDescription,readme,url,public,closed,template,items{totalCount},fields{totalCount},owner{__typename,...on User{login},...on Organization{login}}"
	as := func(p M) M {
		return M{"id": p["id"], "number": p["number"], "title": p["title"], "shortDescription": str(p, "shortDescription"), "readme": str(p, "readme"), "url": p["url"], "public": p["public"], "closed": p["closed"], "items": p["items"], "fields": p["fields"], "owner": M{"type": str(p, "owner", "__typename"), "login": str(p, "owner", "login")}}
	}
	out := func(v any) (bool, error) {
		if format == "" {
			if jq != "" || tpl != "" {
				return true, bad("--jq and --template need --format json")
			}
			return false, nil
		}
		if format != "json" {
			return true, bad("--format is json")
		}
		return true, a.printJSON(v, jq, tpl)
	}
	who := func() (string, error) {
		if owner == "" || owner == "@me" {
			return a.me()
		}
		return owner, nil
	}
	ownerID := func(login string) (string, error) {
		var m M
		err := a.get("users/"+esc(login), &m)
		return str(m, "node_id"), err
	}
	find := func(args []string, sel string) (M, error) {
		n, err := strconv.ParseInt(first(args), 10, 64)
		if err != nil {
			return nil, bad("name a project by its number; merg project list shows them")
		}
		o, err := who()
		if err != nil {
			return nil, err
		}
		var v M
		if err := a.graphql("query($o:String!,$n:Int!){repositoryOwner(login:$o){...on User{projectV2(number:$n){"+sel+"}},...on Organization{projectV2(number:$n){"+sel+"}}}}", M{"o": o, "n": n}, &v); err != nil {
			return nil, err
		}
		p, _ := at(v, "repositoryOwner", "projectV2").(map[string]any)
		if p == nil {
			return nil, fmt.Errorf("%s has no project %d", o, n)
		}
		return p, nil
	}
	one := func(c *cobra.Command) { c.Flags().StringVar(&owner, "owner", "", "`login` of the owner; @me is you") }
	fmtd := func(c *cobra.Command) {
		c.Flags().StringVar(&format, "format", "", "json")
		c.Flags().StringVarP(&jq, "jq", "q", "", "filter the JSON with a jq `expression`")
		c.Flags().StringVarP(&tpl, "template", "t", "", "print the JSON with a Go `template`")
	}
	lim := func(c *cobra.Command) { c.Flags().IntVarP(&limit, "limit", "L", 30, "how many at most") }
	// do runs a mutation that answers with a project.
	do := func(name, input string, in M, note string) error {
		var v M
		if err := a.graphql("mutation($in:"+input+"!){"+name+"(input:$in){projectV2{"+fields+"}}}", M{"in": in}, &v); err != nil {
			return err
		}
		p, _ := at(v, name, "projectV2").(map[string]any)
		if done, err := out(as(p)); done {
			return err
		}
		if note != "" {
			a.note(note, str(p, "title"))
		}
		fmt.Fprintln(a.out, str(p, "url"))
		return nil
	}
	items := func(args []string) (M, []M, error) {
		vals := "fieldValues(first:50){nodes{__typename,...on ProjectV2ItemFieldTextValue{text,field{...on ProjectV2FieldCommon{name}}},...on ProjectV2ItemFieldNumberValue{number,field{...on ProjectV2FieldCommon{name}}},...on ProjectV2ItemFieldDateValue{date,field{...on ProjectV2FieldCommon{name}}},...on ProjectV2ItemFieldSingleSelectValue{name,optionId,field{...on ProjectV2FieldCommon{name}}},...on ProjectV2ItemFieldIterationValue{title,startDate,duration,iterationId,field{...on ProjectV2FieldCommon{name}}}}}"
		thing := "number,title,body,url,repository{nameWithOwner},labels(first:50){nodes{name}},assignees(first:50){nodes{login}},milestone{title,description,dueOn}"
		p, err := find(args, "id,number,title")
		if err != nil {
			return nil, nil, err
		}
		var l []M
		after := any(nil)
		for len(l) < limit {
			var v M
			if err := a.graphql("query($p:ID!,$n:Int!,$a:String,$q:String){node(id:$p){...on ProjectV2{items(first:$n,after:$a,query:$q){totalCount,nodes{id,type,"+vals+",content{__typename,...on DraftIssue{id,title,body},...on Issue{"+thing+"},...on PullRequest{"+thing+"}}},pageInfo{hasNextPage,endCursor}}}}}", M{"p": p["id"], "n": min(100, limit-len(l)), "a": after, "q": query}, &v); err != nil {
				return nil, nil, err
			}
			x := at(v, "node", "items")
			p["total"] = at(x, "totalCount")
			for _, i := range objs(x, "nodes") {
				l = append(l, shape(i))
			}
			if !yes(x, "pageInfo", "hasNextPage") {
				break
			}
			after = str(x, "pageInfo", "endCursor")
		}
		return p, l, nil
	}
	itemJSON := func(i M) M {
		m := M{"id": i["id"], "title": str(i, "content", "title")}
		ct := M{"type": str(i, "content", "__typename"), "title": str(i, "content", "title"), "body": str(i, "content", "body")}
		if str(i, "content", "__typename") == "DraftIssue" {
			ct["id"] = str(i, "content", "id")
		} else {
			ct["number"], ct["repository"], ct["url"] = at(i, "content", "number"), str(i, "content", "repository", "nameWithOwner"), str(i, "content", "url")
			var ls, as []any
			for _, x := range objs(i, "content", "labels") {
				ls = append(ls, x["name"])
			}
			for _, x := range objs(i, "content", "assignees") {
				as = append(as, x["login"])
			}
			if ls != nil {
				m["labels"] = ls
			}
			if as != nil {
				m["assignees"] = as
			}
			if x := at(i, "content", "milestone"); x != nil {
				m["milestone"] = x
			}
			m["repository"] = "https://" + a.at.name + "/" + str(ct, "repository")
		}
		m["content"] = ct
		for _, f := range objs(i, "fieldValues") {
			n := str(f, "field", "name")
			if n == "" || n == "Title" {
				continue
			}
			k := strings.ToLower(n[:1]) + n[1:]
			switch str(f, "__typename") {
			case "ProjectV2ItemFieldTextValue":
				m[k] = f["text"]
			case "ProjectV2ItemFieldNumberValue":
				m[k] = f["number"]
			case "ProjectV2ItemFieldDateValue":
				m[k] = f["date"]
			case "ProjectV2ItemFieldSingleSelectValue":
				m[k] = f["name"]
			case "ProjectV2ItemFieldIterationValue":
				m[k] = M{"title": f["title"], "startDate": f["startDate"], "duration": f["duration"], "iterationId": f["iterationId"]}
			}
		}
		return m
	}
	onItem := func(name, input, answer string, args []string, more M) error {
		p, err := find(args, "id")
		if err != nil {
			return err
		}
		in := M{"projectId": p["id"], "itemId": item}
		for k, v := range more {
			in[k] = v
		}
		var v M
		if err := a.graphql("mutation($in:"+input+"!){"+name+"(input:$in){"+answer+"}}", M{"in": in}, &v); err != nil {
			return err
		}
		if done, err := out(M{"id": item}); done {
			return err
		}
		a.note("Done")
		return nil
	}
	c.AddCommand(
		alias(cmd("list", "List projects", func(*cobra.Command, []string) error {
			o, err := who()
			if err != nil {
				return err
			}
			if web {
				s, _ := a.site()
				return a.open(s.url + "/" + o + "?tab=projects")
			}
			const p = "projectsV2(first:100){totalCount,nodes{" + fields + "}}"
			var v M
			if err := a.graphql("query($o:String!){repositoryOwner(login:$o){...on User{"+p+"},...on Organization{"+p+"}}}", M{"o": o}, &v); err != nil {
				return err
			}
			if v["repositoryOwner"] == nil {
				return fmt.Errorf("there is nobody called %s", o)
			}
			l := []M{}
			for _, x := range objs(v, "repositoryOwner", "projectsV2", "nodes") {
				if (closed || !yes(x, "closed")) && len(l) < limit {
					l = append(l, as(x))
				}
			}
			if done, err := out(M{"projects": l, "totalCount": at(v, "repositoryOwner", "projectsV2", "totalCount")}); done {
				return err
			}
			if len(l) == 0 {
				return a.nothing("%s has no projects", o)
			}
			t := a.table("number", "title", "state", "id")
			for _, x := range l {
				t.row(str(x, "number"), str(x, "title"), map[bool]string{true: "closed", false: "open"}[yes(x, "closed")], str(x, "id"))
			}
			t.print()
			return nil
		}, one, fmtd, lim, func(c *cobra.Command) {
			c.Flags().BoolVar(&closed, "closed", false, "closed ones too")
			c.Flags().BoolVarP(&web, "web", "w", false, "show them in a browser")
		}), "ls"),
		cmd("view [<number>]", "Show a project", func(_ *cobra.Command, args []string) error {
			p, err := find(args, fields)
			if err != nil {
				return err
			}
			if web {
				return a.open(str(p, "url"))
			}
			if done, err := out(as(p)); done {
				return err
			}
			fmt.Fprintf(a.out, "%s\n%s\n", a.bold(str(p, "title")), str(p, "shortDescription"))
			fmt.Fprintf(a.out, "%s, %s, %s\n", map[bool]string{true: "Public", false: "Private"}[yes(p, "public")], count(num(p, "items", "totalCount"), "item"), count(num(p, "fields", "totalCount"), "field"))
			if r := str(p, "readme"); r != "" {
				a.prose(r)
			}
			fmt.Fprintln(a.out, a.dim(str(p, "url")))
			return nil
		}, one, fmtd, func(c *cobra.Command) { c.Flags().BoolVarP(&web, "web", "w", false, "show it in a browser") }),
		cmd("create", "Make a project", func(*cobra.Command, []string) error {
			if title == "" {
				return bad("--title is needed")
			}
			o, err := who()
			if err != nil {
				return err
			}
			i, err := ownerID(o)
			if err != nil {
				return err
			}
			return do("createProjectV2", "CreateProjectV2Input", M{"ownerId": i, "title": title}, "Made the project %q")
		}, one, fmtd, func(c *cobra.Command) { c.Flags().StringVar(&title, "title", "", "its `name`") }),
		cmd("edit [<number>]", "Change a project", func(c *cobra.Command, args []string) error {
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			in := M{"projectId": p["id"]}
			f := c.Flags()
			if f.Changed("title") {
				in["title"] = title
			}
			if f.Changed("description") {
				in["shortDescription"] = desc
			}
			if f.Changed("readme") {
				in["readme"] = readme
			}
			if vis != "" {
				in["public"] = strings.EqualFold(vis, "public")
			}
			if len(in) == 1 {
				return bad("say what to change with a flag")
			}
			return do("updateProjectV2", "UpdateProjectV2Input", in, "Changed the project %q")
		}, one, fmtd, func(c *cobra.Command) {
			c.Flags().StringVar(&title, "title", "", "its `name`")
			c.Flags().StringVarP(&desc, "description", "d", "", "what it is, in a line")
			c.Flags().StringVar(&readme, "readme", "", "a longer `text` about it")
			c.Flags().StringVar(&vis, "visibility", "", "PUBLIC or PRIVATE")
		}),
		cmd("close [<number>]", "Close a project", func(_ *cobra.Command, args []string) error {
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			return do("updateProjectV2", "UpdateProjectV2Input", M{"projectId": p["id"], "closed": !undo}, map[bool]string{true: "Opened the project %q again", false: "Closed the project %q"}[undo])
		}, one, fmtd, func(c *cobra.Command) { c.Flags().BoolVar(&undo, "undo", false, "open it again") }),
		cmd("delete [<number>]", "Delete a project", func(_ *cobra.Command, args []string) error {
			p, err := find(args, fields)
			if err != nil {
				return err
			}
			if err := a.graphql("mutation($p:ID!){deleteProjectV2(input:{projectId:$p}){projectV2{id}}}", M{"p": p["id"]}, nil); err != nil {
				return err
			}
			if done, err := out(as(p)); done {
				return err
			}
			a.note("Deleted the project %q", str(p, "title"))
			return nil
		}, one, fmtd),
		cmd("copy [<number>]", "Make a copy of a project", func(_ *cobra.Command, args []string) error {
			owner = src
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			owner = dst
			o, err := who()
			if err != nil {
				return err
			}
			i, err := ownerID(o)
			if err != nil {
				return err
			}
			if title == "" {
				return bad("--title is needed")
			}
			return do("copyProjectV2", "CopyProjectV2Input", M{"projectId": p["id"], "ownerId": i, "title": title, "includeDraftIssues": drafts}, "Made the project %q")
		}, fmtd, func(c *cobra.Command) {
			c.Flags().StringVar(&src, "source-owner", "", "`login` of the owner; @me is you")
			c.Flags().StringVar(&dst, "target-owner", "", "`login` of who gets the copy; @me is you")
			c.Flags().StringVar(&title, "title", "", "`name` of the copy")
			c.Flags().BoolVar(&drafts, "drafts", false, "drafts too")
		}),
		cmd("mark-template [<number>]", "Let others start with a project", func(_ *cobra.Command, args []string) error {
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			m, in := "markProjectV2AsTemplate", "MarkProjectV2AsTemplateInput"
			if undo {
				m, in = "unmarkProjectV2AsTemplate", "UnmarkProjectV2AsTemplateInput"
			}
			return do(m, in, M{"projectId": p["id"]}, "Changed the project %q")
		}, one, fmtd, func(c *cobra.Command) { c.Flags().BoolVar(&undo, "undo", false, "stop that") }),
	)
	for _, on := range []bool{true, false} {
		name := map[bool]string{true: "link", false: "unlink"}[on]
		x := cmd(name+" [<number>]", map[bool]string{true: "Show a project in a repository or team", false: "Stop showing it there"}[on], func(_ *cobra.Command, args []string) error {
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			o, err := who()
			if err != nil {
				return err
			}
			m, in := name+"ProjectV2ToRepository", M{"projectId": p["id"]}
			if !on {
				m = "unlinkProjectV2FromRepository"
			}
			if team != "" {
				var t M
				if err := a.get("orgs/"+esc(o)+"/teams/"+esc(team), &t); err != nil {
					return err
				}
				m, in["teamId"] = strings.Replace(m, "Repository", "Team", 1), t["node_id"]
			} else {
				r := link
				if r == "" {
					if r, err = a.base(); err != nil {
						return err
					}
				} else if !strings.Contains(r, "/") {
					r = o + "/" + r
				}
				if r, err = repoName(r); err != nil {
					return err
				}
				var x M
				if err := a.get("repos/"+r, &x); err != nil {
					return err
				}
				in["repositoryId"] = x["node_id"]
			}
			if err := a.graphql("mutation($in:"+strings.ToUpper(m[:1])+m[1:]+"Input!){"+m+"(input:$in){clientMutationId}}", M{"in": in}, nil); err != nil {
				return err
			}
			a.note("Done")
			return nil
		}, one, func(c *cobra.Command) {
			c.Flags().StringVarP(&link, "repo", "R", "", "the `repository`")
			c.Flags().StringVarP(&team, "team", "T", "", "the `team`")
		})
		c.AddCommand(x)
	}
	c.AddCommand(
		cmd("field-list [<number>]", "List the fields of a project", func(_ *cobra.Command, args []string) error {
			p, err := find(args, "fields(first:100){totalCount,nodes{__typename,...on ProjectV2FieldCommon{id,name,dataType},...on ProjectV2SingleSelectField{options{id,name}},...on ProjectV2IterationField{configuration{iterations{id,title,startDate,duration}}}}}")
			if err != nil {
				return err
			}
			l := objs(p, "fields", "nodes")
			l = l[:min(len(l), limit)]
			var js []any
			for _, f := range l {
				x := M{"id": f["id"], "name": f["name"], "type": f["__typename"]}
				if o := f["options"]; o != nil {
					x["options"] = o
				}
				if o := f["configuration"]; o != nil {
					x["configuration"] = o
				}
				js = append(js, x)
			}
			if done, err := out(M{"fields": js, "totalCount": at(p, "fields", "totalCount")}); done {
				return err
			}
			t := a.table("name", "data type", "id")
			for _, f := range l {
				t.row(str(f, "name"), str(f, "__typename"), str(f, "id"))
			}
			t.print()
			return nil
		}, one, fmtd, lim),
		cmd("field-create [<number>]", "Add a field", func(_ *cobra.Command, args []string) error {
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			in := M{"projectId": p["id"], "dataType": strings.ToUpper(kind), "name": title}
			if len(options) > 0 {
				var l []M
				for _, o := range options {
					l = append(l, M{"name": o, "color": "GRAY", "description": ""})
				}
				in["singleSelectOptions"] = l
			}
			var v M
			if err := a.graphql("mutation($in:CreateProjectV2FieldInput!){createProjectV2Field(input:$in){projectV2Field{__typename,...on ProjectV2FieldCommon{id,name}}}}", M{"in": in}, &v); err != nil {
				return err
			}
			f := at(v, "createProjectV2Field", "projectV2Field")
			if done, err := out(M{"id": str(f, "id"), "name": str(f, "name"), "type": str(f, "__typename")}); done {
				return err
			}
			a.note("Made the field %q", title)
			return nil
		}, one, fmtd, func(c *cobra.Command) {
			c.Flags().StringVar(&title, "name", "", "its `name`")
			c.Flags().StringVar(&kind, "data-type", "", "TEXT, SINGLE_SELECT, DATE or NUMBER")
			c.Flags().StringSliceVar(&options, "single-select-options", nil, "the `choices`")
		}),
		cmd("field-delete", "Delete a field", func(*cobra.Command, []string) error {
			var v M
			if err := a.graphql("mutation($f:ID!){deleteProjectV2Field(input:{fieldId:$f}){projectV2Field{...on ProjectV2FieldCommon{id,name}}}}", M{"f": id}, &v); err != nil {
				return err
			}
			if done, err := out(at(v, "deleteProjectV2Field", "projectV2Field")); done {
				return err
			}
			a.note("Deleted the field")
			return nil
		}, fmtd, func(c *cobra.Command) { c.Flags().StringVar(&id, "id", "", "`ID` of the field") }),
		cmd("item-list [<number>]", "List what is in a project", func(_ *cobra.Command, args []string) error {
			p, l, err := items(args)
			if err != nil {
				return err
			}
			js := []M{}
			for _, i := range l {
				js = append(js, itemJSON(i))
			}
			if done, err := out(M{"items": js, "totalCount": p["total"]}); done {
				return err
			}
			if len(l) == 0 {
				return a.nothing("The project is empty")
			}
			t := a.table("type", "title", "number", "repository", "id")
			for _, i := range l {
				t.row(str(i, "content", "__typename"), str(i, "content", "title"), str(i, "content", "number"), str(i, "content", "repository", "nameWithOwner"), paintCell("", str(i, "id")))
			}
			t.print()
			return nil
		}, one, fmtd, lim, func(c *cobra.Command) {
			c.Flags().StringVar(&query, "query", "", "only what this `filter` finds, such as \"status:Todo assignee:@me\"")
		}),
		cmd("item-add [<number>]", "Put an issue or pull request into a project", func(_ *cobra.Command, args []string) error {
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			m := reThing.FindStringSubmatch(link)
			if m == nil {
				return bad("--url is the address of an issue or pull request")
			}
			ow, r, _ := strings.Cut(m[2], "/")
			n, _ := strconv.Atoi(m[3])
			var x M
			if err := a.graphql("query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){issueOrPullRequest(number:$n){...on Issue{id},...on PullRequest{id}}}}", M{"o": ow, "r": r, "n": n}, &x); err != nil {
				return err
			}
			var v M
			if err := a.graphql("mutation($p:ID!,$c:ID!){addProjectV2ItemById(input:{projectId:$p,contentId:$c}){item{id,content{__typename,...on Issue{title,body,url},...on PullRequest{title,body,url}}}}}", M{"p": p["id"], "c": str(x, "repository", "issueOrPullRequest", "id")}, &v); err != nil {
				return err
			}
			i := at(v, "addProjectV2ItemById", "item")
			if done, err := out(M{"id": str(i, "id"), "title": str(i, "content", "title"), "body": str(i, "content", "body"), "url": str(i, "content", "url"), "type": str(i, "content", "__typename")}); done {
				return err
			}
			a.note("Added %q", str(i, "content", "title"))
			return nil
		}, one, fmtd, func(c *cobra.Command) {
			c.Flags().StringVar(&link, "url", "", "`address` of the issue or pull request")
		}),
		cmd("item-create [<number>]", "Write a draft into a project", func(_ *cobra.Command, args []string) error {
			p, err := find(args, "id")
			if err != nil {
				return err
			}
			if title == "" {
				return bad("--title is needed")
			}
			var v M
			if err := a.graphql("mutation($p:ID!,$t:String!,$b:String){addProjectV2DraftIssue(input:{projectId:$p,title:$t,body:$b}){projectItem{id}}}", M{"p": p["id"], "t": title, "b": body}, &v); err != nil {
				return err
			}
			if done, err := out(M{"id": str(v, "addProjectV2DraftIssue", "projectItem", "id"), "title": title, "body": body, "type": "DraftIssue"}); done {
				return err
			}
			a.note("Added %q", title)
			return nil
		}, one, fmtd, func(c *cobra.Command) {
			c.Flags().StringVar(&title, "title", "", "its `title`")
			c.Flags().StringVar(&body, "body", "", "its `text`")
		}),
		cmd("item-edit", "Set a field of something in a project", func(c *cobra.Command, _ []string) error {
			f := c.Flags()
			if item == "" {
				return bad("--id is needed")
			}
			if f.Changed("title") || f.Changed("body") {
				in := M{"draftIssueId": item}
				if strings.HasPrefix(item, "PVTI_") {
					var x M
					if err := a.graphql("query($i:ID!){node(id:$i){...on ProjectV2Item{content{...on DraftIssue{id}}}}}", M{"i": item}, &x); err != nil {
						return err
					}
					in["draftIssueId"] = str(x, "node", "content", "id")
				}
				if f.Changed("title") {
					in["title"] = title
				}
				if f.Changed("body") {
					in["body"] = body
				}
				if err := a.graphql("mutation($in:UpdateProjectV2DraftIssueInput!){updateProjectV2DraftIssue(input:$in){draftIssue{id}}}", M{"in": in}, nil); err != nil {
					return err
				}
			}
			var v M
			switch {
			case f.Changed("text"):
				v = M{"text": desc}
			case f.Changed("number"):
				v = M{"number": number}
			case date != "":
				v = M{"date": date}
			case choice != "":
				v = M{"singleSelectOptionId": choice}
			case iteration != "":
				v = M{"iterationId": iteration}
			}
			if v != nil || wipe {
				if project == "" || field == "" {
					return bad("--project-id and --field-id are needed")
				}
				m, in, x := "updateProjectV2ItemFieldValue", "UpdateProjectV2ItemFieldValueInput", M{"projectId": project, "itemId": item, "fieldId": field}
				if wipe {
					m, in = "clearProjectV2ItemFieldValue", "ClearProjectV2ItemFieldValueInput"
				} else {
					x["value"] = v
				}
				if err := a.graphql("mutation($in:"+in+"!){"+m+"(input:$in){projectV2Item{id}}}", M{"in": x}, nil); err != nil {
					return err
				}
			} else if !f.Changed("title") && !f.Changed("body") {
				return bad("say what to set with a flag")
			}
			if done, err := out(M{"id": item}); done {
				return err
			}
			a.note("Changed")
			return nil
		}, fmtd, func(c *cobra.Command) {
			f := c.Flags()
			f.StringVar(&item, "id", "", "`ID` of the item")
			f.StringVar(&project, "project-id", "", "`ID` of the project")
			f.StringVar(&field, "field-id", "", "`ID` of the field")
			f.StringVar(&desc, "text", "", "set this `text`")
			f.Float64Var(&number, "number", 0, "set this `number`")
			f.StringVar(&date, "date", "", "set this `date`, as 2026-12-24")
			f.StringVar(&choice, "single-select-option-id", "", "set the choice with this `ID`")
			f.StringVar(&iteration, "iteration-id", "", "set the iteration with this `ID`")
			f.BoolVar(&wipe, "clear", false, "empty the field")
			f.StringVar(&title, "title", "", "for a draft, its `title`")
			f.StringVar(&body, "body", "", "for a draft, its `text`")
		}),
		cmd("item-archive [<number>]", "Put something in a project away", func(_ *cobra.Command, args []string) error {
			if undo {
				return onItem("unarchiveProjectV2Item", "UnarchiveProjectV2ItemInput", "item{id}", args, nil)
			}
			return onItem("archiveProjectV2Item", "ArchiveProjectV2ItemInput", "item{id}", args, nil)
		}, one, fmtd, func(c *cobra.Command) {
			c.Flags().StringVar(&item, "id", "", "`ID` of the item")
			c.Flags().BoolVar(&undo, "undo", false, "bring it back")
		}),
		cmd("item-delete [<number>]", "Take something out of a project", func(_ *cobra.Command, args []string) error {
			return onItem("deleteProjectV2Item", "DeleteProjectV2ItemInput", "deletedItemId", args, nil)
		}, one, fmtd, func(c *cobra.Command) { c.Flags().StringVar(&item, "id", "", "`ID` of the item") }),
	)
	return c
}
