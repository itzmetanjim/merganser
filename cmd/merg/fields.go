package main

import (
	"maps"
	"slices"
	"strings"
)

// Fields that --json offers for issues and pull requests, with the query that
// gives each of them. A field without an entry is asked for by its name.

const (
	person   = "login,...on User{id,name}"
	comments = "comments(first:100){nodes{id,author{" + person + "},authorAssociation,body,createdAt,includesCreatedEdit,isMinimized,minimizedReason,reactionGroups{content,users{totalCount}},url,viewerDidAuthor}}"
	reviewed = "{nodes{id,author{" + person + "},authorAssociation,submittedAt,body,state,includesCreatedEdit,reactionGroups{content,users{totalCount}},commit{oid}}}"
	pullRefs = "(first:50){nodes{id,number,url,repository{id,name,owner{id,login}}}}"
)

var issueFields = map[string]string{
	"assignees":                      "assignees(first:100){nodes{id,login,name,databaseId}}",
	"author":                         "author{" + person + "}",
	"body":                           "",
	"closed":                         "",
	"closedAt":                       "",
	"closedByPullRequestsReferences": "closedByPullRequestsReferences" + pullRefs,
	"comments":                       comments,
	"createdAt":                      "",
	"id":                             "",
	"isPinned":                       "",
	"labels":                         "labels(first:100){nodes{id,name,description,color}}",
	"milestone":                      "milestone{number,title,description,dueOn}",
	"number":                         "",
	"parent":                         "parent{number,title,url}",
	"projectItems":                   "projectItems(first:100){nodes{id,project{id,title},fieldValueByName(name:\"Status\"){...on ProjectV2ItemFieldSingleSelectValue{optionId,name}}}}",
	"reactionGroups":                 "reactionGroups{content,users{totalCount}}",
	"state":                          "",
	"stateReason":                    "",
	"subIssues":                      "subIssues(first:100){nodes{number,title,state,url}}",
	"title":                          "",
	"updatedAt":                      "",
	"url":                            "",
}

var pullFields = func() map[string]string {
	m := maps.Clone(issueFields)
	for _, k := range []string{"closedByPullRequestsReferences", "isPinned", "stateReason", "parent", "subIssues"} {
		delete(m, k)
	}
	for _, k := range strings.Fields("additions baseRefName baseRefOid changedFiles deletions fullDatabaseId headRefName headRefOid isCrossRepository isDraft maintainerCanModify mergeStateStatus mergeable mergedAt reviewDecision") {
		m[k] = ""
	}
	maps.Copy(m, map[string]string{
		"autoMergeRequest":        "autoMergeRequest{authorEmail,commitBody,commitHeadline,mergeMethod,enabledAt,enabledBy{" + person + "}}",
		"closingIssuesReferences": "closingIssuesReferences" + pullRefs,
		"commits":                 "commits(first:100){nodes{commit{oid,messageHeadline,messageBody,committedDate,authoredDate,authors(first:100){nodes{name,email,user{id,login}}}}}}",
		"files":                   "files(first:100){nodes{path,additions,deletions,changeType}}",
		"headRepository":          "headRepository{id,name,nameWithOwner}",
		"headRepositoryOwner":     "headRepositoryOwner{id,login,...on User{name}}",
		"latestReviews":           "latestReviews(first:100)" + reviewed,
		"mergeCommit":             "mergeCommit{oid}",
		"mergedBy":                "mergedBy{" + person + "}",
		"potentialMergeCommit":    "potentialMergeCommit{oid}",
		"reviewRequests":          "reviewRequests(first:100){nodes{requestedReviewer{__typename,...on User{login},...on Bot{login},...on Team{name,slug,organization{login}}}}}",
		"reviews":                 "reviews(first:100)" + reviewed,
		"statusCheckRollup":       "statusCheckRollup:commits(last:1){nodes{commit{statusCheckRollup{contexts(first:100){nodes{__typename,...on StatusContext{context,state,targetUrl,createdAt,description},...on CheckRun{name,checkSuite{workflowRun{event,workflow{name}}},status,conclusion,startedAt,completedAt,detailsUrl,title}}}}}}}",
	})
	return m
}()

func names(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }

// ask builds the selection for some fields.
func ask(m map[string]string, fields []string) string {
	var out []string
	for _, f := range fields {
		out = append(out, or(m[f], f))
	}
	return "{" + strings.Join(slices.Compact(out), ",") + "}"
}

// shape turns connections into plain lists and gives some fields the form
// that scripts know.
func shape(m M) M {
	for k, v := range m {
		m[k] = flat(v)
	}
	if l, ok := m["commits"].([]any); ok {
		for i, x := range l {
			c, _ := at(x, "commit").(map[string]any)
			if c == nil {
				continue
			}
			if au, ok := c["authors"].([]any); ok {
				for _, y := range au {
					if p, ok := y.(map[string]any); ok {
						p["login"], p["id"] = str(p, "user", "login"), str(p, "user", "id")
						delete(p, "user")
					}
				}
			}
			l[i] = c
		}
	}
	if l, ok := m["statusCheckRollup"].([]any); ok {
		out := []any{}
		for _, c := range l {
			for _, x := range list(c, "commit", "statusCheckRollup", "contexts") {
				if y, ok := x.(map[string]any); ok && y["__typename"] == "CheckRun" {
					y["workflowName"], y["event"] = str(y, "checkSuite", "workflowRun", "workflow", "name"), str(y, "checkSuite", "workflowRun", "event")
					delete(y, "checkSuite")
				} else if ok {
					y["startedAt"] = y["createdAt"]
					delete(y, "createdAt")
				}
				out = append(out, x)
			}
		}
		m["statusCheckRollup"] = out
	}
	if l, ok := m["reviewRequests"].([]any); ok {
		out := []any{}
		for _, x := range l {
			r, _ := at(x, "requestedReviewer").(map[string]any)
			if r == nil {
				continue
			}
			if r["__typename"] == "Team" {
				r["slug"] = str(r, "organization", "login") + "/" + str(r, "slug")
				delete(r, "organization")
			}
			out = append(out, r)
		}
		m["reviewRequests"] = out
	}
	if l, ok := m["projectItems"].([]any); ok {
		out := []any{}
		for _, x := range l {
			out = append(out, M{"status": M{"optionId": str(x, "fieldValueByName", "optionId"), "name": str(x, "fieldValueByName", "name")}, "title": str(x, "project", "title")})
		}
		m["projectItems"] = out
	}
	return m
}

func flat(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if n, ok := x["nodes"]; ok && len(x) == 1 {
			return flat(n)
		}
		for k, y := range x {
			x[k] = flat(y)
		}
	case []any:
		for i, y := range x {
			x[i] = flat(y)
		}
	}
	return v
}

// found runs a search and gives the fields of what it finds.
func (a *app) found(kind, q, sel string, limit int) ([]M, int64, error) {
	out := []M{}
	var total int64
	after := any(nil)
	for len(out) < limit {
		var r struct {
			Search struct {
				IssueCount int64
				Nodes      []M
				PageInfo   struct {
					HasNextPage bool
					EndCursor   string
				}
			}
		}
		err := a.graphql("query($q:String!,$n:Int!,$after:String){search(type:ISSUE,query:$q,first:$n,after:$after){issueCount,nodes{...on "+kind+sel+"},pageInfo{hasNextPage,endCursor}}}", M{"q": q, "n": min(100, limit-len(out)), "after": after}, &r)
		if err != nil {
			return nil, 0, err
		}
		total = r.Search.IssueCount
		for _, m := range r.Search.Nodes {
			out = append(out, shape(m))
		}
		if !r.Search.PageInfo.HasNextPage {
			break
		}
		after = r.Search.PageInfo.EndCursor
	}
	return out, total, nil
}

// one gives the fields of an issue or a pull request.
func (a *app) one(repo, kind string, n int64, sel string) (M, error) {
	o, r, _ := strings.Cut(repo, "/")
	field := map[string]string{"Issue": "issue", "PullRequest": "pullRequest"}[kind]
	var v struct{ Repository map[string]M }
	err := a.graphql("query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){"+field+"(number:$n)"+sel+"}}", M{"o": o, "r": r, "n": n}, &v)
	if err != nil {
		return nil, err
	}
	m := v.Repository[field]
	if m == nil {
		return nil, &failure{Code: 404, URL: repo, Msg: "not found"}
	}
	return shape(m), nil
}

func logins(l []M, key string) string {
	var out []string
	for _, x := range l {
		out = append(out, str(x, key))
	}
	return strings.Join(out, ", ")
}

// qualify writes a part of a search.
func qualify(k, v string) string {
	if v == "" {
		return ""
	}
	if strings.ContainsAny(v, " \"") && !strings.HasPrefix(v, `"`) {
		v = `"` + strings.ReplaceAll(v, `"`, "") + `"`
	}
	return " " + k + ":" + v
}
