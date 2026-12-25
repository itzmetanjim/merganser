package graphql

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/node"
)

func (e *E) rollup(r *core.Repo, id string) any {
	if r == nil || id == "" {
		return nil
	}
	k := "roll:" + itoa(r.ID) + id
	if x, ok := e.memo[k].(*rollup); ok {
		if len(x.l) == 0 {
			return nil
		}
		return x
	}
	l, err := e.S.Checks(e.ctx, r.ID, id)
	if err != nil {
		return err
	}
	x := &rollup{r, id, l}
	e.memo[k] = x
	if len(l) == 0 {
		return nil
	}
	return x
}

func (e *E) contexts(r *core.Repo, l []*core.Check) *Conn {
	runs, sts := map[string]int{}, map[string]int{}
	nr, ns := 0, 0
	for _, c := range l {
		if c.Run != nil {
			nr++
			runs[runState(c.Run)]++
		} else {
			ns++
			sts[strings.ToUpper(c.State)]++
		}
	}
	counts := func(m map[string]int) []F {
		out := []F{}
		for k, n := range m {
			out = append(out, F{"state": k, "count": n})
		}
		slices.SortFunc(out, func(a, b F) int { return strings.Compare(a["state"].(string), b["state"].(string)) })
		return out
	}
	return mem(wrap(l, func(c *core.Check) any {
		if c.Run != nil {
			return &checkRun{r, c.Run}
		}
		return &status{r, c.Status}
	})).with(F{"checkRunCount": nr, "statusContextCount": ns, "checkRunCountsByState": counts(runs), "statusContextCountsByState": counts(sts)})
}

func runState(c *core.CheckRun) string {
	if c.Status != "completed" {
		return strings.ToUpper(c.Status)
	}
	return strings.ToUpper(oneOf(c.Conclusion, "completed"))
}

// required says whether the rules of the target branch ask for a check.
func (e *E) required(r *core.Repo, name string, a A) any {
	var p *core.Pull
	if a.has("pullRequestId") {
		p, _ = e.node(a.str("pullRequestId")).(*core.Pull)
	} else if a.has("pullRequestNumber") {
		p, _ = e.numbered(r, a.int("pullRequestNumber")).(*core.Pull)
	}
	if p == nil {
		return false
	}
	for _, c := range e.requirements(p).Checks {
		if c.Required && c.Name == name {
			return true
		}
	}
	return false
}

func (e *E) checkApp(name string, id int64) *checkApp {
	x := &checkApp{name: oneOf(name, "ci")}
	if id != 0 {
		if a, err := db.ByID[core.App](e.ctx, e.S.DB, id); err == nil {
			x.app, x.name = a, a.Slug
		}
	}
	return x
}

type (
	run struct {
		r *core.Repo
		x *core.Run
	}
	workflow struct {
		r *core.Repo
		x *core.Workflow
	}
)

// valueTypes names the type of a value by the field it is in.
var valueTypes = map[string]string{"TITLE": "ProjectV2ItemFieldTextValue", "TEXT": "ProjectV2ItemFieldTextValue", "NUMBER": "ProjectV2ItemFieldNumberValue", "DATE": "ProjectV2ItemFieldDateValue", "SINGLE_SELECT": "ProjectV2ItemFieldSingleSelectValue", "ITERATION": "ProjectV2ItemFieldIterationValue",
	"ASSIGNEES": "ProjectV2ItemFieldUserValue", "LABELS": "ProjectV2ItemFieldLabelValue", "MILESTONE": "ProjectV2ItemFieldMilestoneValue", "REPOSITORY": "ProjectV2ItemFieldRepositoryValue", "LINKED_PULL_REQUESTS": "ProjectV2ItemFieldPullRequestValue", "REVIEWERS": "ProjectV2ItemFieldReviewerValue"}

func (e *E) fields(p *core.Project) []*core.ProjectField {
	k := "fields:" + itoa(p.ID)
	if l, ok := e.memo[k].([]*core.ProjectField); ok {
		return l
	}
	l, _ := e.S.ProjectFields(e.ctx, p.ID)
	e.memo[k] = l
	return l
}

func (e *E) itemIssue(x *item) *core.Issue {
	if x.x.IssueID == 0 {
		return nil
	}
	return e.issueRow(x.x.IssueID)
}

// value gives the value of a field on a row, or nil when it has none.
func (e *E) value(x *item, f *core.ProjectField) any {
	v := &value{x, f}
	i := e.itemIssue(x)
	has := false
	switch f.DataType {
	case "TITLE":
		has = true
	case "TEXT", "NUMBER", "DATE", "SINGLE_SELECT", "ITERATION":
		has = x.x.Value(f) != ""
	case "REPOSITORY":
		has = i != nil
	case "MILESTONE":
		has = i != nil && i.MilestoneID != 0
	case "ASSIGNEES":
		has = i != nil && e.S.DB.Has(e.ctx, "SELECT 1 FROM issue_assignees WHERE issue_id=?", i.ID)
	case "LABELS":
		has = i != nil && e.S.DB.Has(e.ctx, "SELECT 1 FROM issue_labels WHERE issue_id=?", i.ID)
	case "REVIEWERS":
		has = i != nil && i.IsPull && e.S.DB.Has(e.ctx, "SELECT 1 FROM review_requests WHERE issue_id=?", i.ID)
	}
	if !has {
		return nil
	}
	return v
}

func option(v *value) core.Option {
	raw := v.it.x.Data.V[itoa(v.f.ID)]
	for _, o := range v.f.Options.V {
		if o.ID == raw {
			return o
		}
	}
	return core.Option{}
}

func projectPath(e *E, p *core.Project) string {
	return projectsPath(e.user(p.OwnerID)) + "/" + itoa(p.Number)
}

func iteration(o core.Option) F {
	return F{"id": o.ID, "title": o.Name, "titleHTML": o.Name, "startDate": o.StartDate, "duration": o.Duration}
}

func init() {
	// Checks.
	def[*rollup]("StatusCheckRollup", map[string]any{
		"id": func(x *rollup) any { return node.Of("SCR", itoa(x.r.ID), x.id) }, "state": func(x *rollup) any { return core.Rollup(x.l) }, "commit": func(e *E, x *rollup) any { return e.commit(x.r, x.id) },
		"contexts": func(e *E, x *rollup) any { return e.contexts(x.r, x.l) },
	})
	made("CheckRunStateCount", "state count")
	made("StatusContextStateCount", "state count")
	def[*status]("StatusContext", map[string]any{
		"id": func(x *status) any { return node.ID("SC", x.s.ID) }, "context": func(x *status) any { return x.s.Context }, "state": func(x *status) any { return x.s.State }, "description": func(x *status) any { return x.s.Desc }, "targetUrl": func(x *status) any { return x.s.TargetURL },
		"createdAt": func(x *status) any { return x.s.CreatedAt }, "updatedAt": func(x *status) any { return x.s.UpdatedAt }, "creator": func(e *E, x *status) any { return e.user(x.s.CreatorID) }, "commit": func(e *E, x *status) any { return e.commit(x.r, x.s.CommitID) },
		"avatarUrl": func(e *E, x *status) any { return e.R.AvatarURL(e.S.UserByID(e.ctx, x.s.CreatorID)) }, "isRequired": func(e *E, x *status, a A) any { return e.required(x.r, x.s.Context, a) },
	})
	def[*statuses]("Status", map[string]any{
		"id": func(x *statuses) any { return node.Of("ST", itoa(x.r.ID), x.id) }, "commit": func(e *E, x *statuses) any { return e.commit(x.r, x.id) }, "state": func(x *statuses) any { return core.CombinedState(x.l) },
		"contexts": func(x *statuses) any { return wrap(x.l, func(s *core.Status) *status { return &status{x.r, s} }) },
		"context": func(_ *E, x *statuses, a A) any {
			for _, s := range x.l {
				if s.Context == a.str("name") {
					return &status{x.r, s}
				}
			}
			return nil
		},
		"combinedContexts": func(e *E, x *statuses) any {
			l, err := e.S.Checks(e.ctx, x.r.ID, x.id)
			if err != nil {
				return err
			}
			return e.contexts(x.r, l)
		},
	})
	def[*checkRun]("CheckRun", links(map[string]any{
		"id": func(x *checkRun) any { return node.ID("CR", x.c.ID) }, "databaseId": func(x *checkRun) any { return x.c.ID }, "name": func(x *checkRun) any { return x.c.Name }, "externalId": func(x *checkRun) any { return x.c.ExternalID },
		"status": func(x *checkRun) any { return x.c.Status }, "conclusion": func(x *checkRun) any { return x.c.Conclusion }, "startedAt": func(x *checkRun) any { return x.c.StartedAt }, "completedAt": func(x *checkRun) any { return x.c.CompletedAt },
		"title": func(x *checkRun) any { return x.c.Title }, "summary": func(x *checkRun) any { return x.c.Summary }, "text": func(x *checkRun) any { return x.c.Text }, "repository": func(x *checkRun) any { return x.r },
		"detailsUrl": func(e *E, x *checkRun) any { return oneOf(x.c.DetailsURL, e.web("/%s/runs/%d", x.r.Full(), x.c.ID)) }, "permalink": func(e *E, x *checkRun) any { return e.web("/%s/runs/%d", x.r.Full(), x.c.ID) },
		"isRequired": func(e *E, x *checkRun, a A) any { return e.required(x.r, x.c.Name, a) },
		"checkSuite": func(e *E, x *checkRun) any {
			s, err := db.ByID[core.CheckSuite](e.ctx, e.S.DB, x.c.SuiteID)
			if err != nil {
				return nil
			}
			return &suite{x.r, s}
		},
		"annotations": func(e *E, x *checkRun) any {
			return mem(wrap(x.c.Annotations.V, func(n core.Annotation) F {
				at := func(line, col int64) F {
					return F{"line": line, "column": map[bool]any{true: col, false: nil}[col > 0]}
				}
				return F{"annotationLevel": n.Level, "blobUrl": e.web("%s", e.blobPath(x.r, x.c.HeadID, n.Path)), "path": n.Path, "message": n.Message, "title": n.Title, "rawDetails": n.Raw, "fullDatabaseId": nil, "location": F{"start": at(n.StartLine, n.StartCol), "end": at(n.EndLine, n.EndCol)}}
			}))
		},
		"steps": func(e *E, x *checkRun, a A) any {
			if x.c.JobID == 0 {
				return nil
			}
			j, err := db.ByID[core.Job](e.ctx, e.S.DB, x.c.JobID)
			if err != nil {
				return nil
			}
			var l []F
			for _, s := range j.Steps.V {
				if n := a.int("number"); n != 0 && n != int64(s.Number) {
					continue
				}
				var sec any
				if s.CompletedAt > 0 {
					sec = s.CompletedAt - s.StartedAt
				}
				l = append(l, F{"number": s.Number, "name": s.Name, "status": s.Status, "conclusion": s.Conclusion, "startedAt": s.StartedAt, "completedAt": s.CompletedAt, "secondsToCompletion": sec, "externalId": nil})
			}
			return mem(l)
		},
	}, func(e *E, x *checkRun) string { return "/" + x.r.Full() + "/runs/" + itoa(x.c.ID) }))
	made("CheckAnnotation", "annotationLevel blobUrl path message title rawDetails fullDatabaseId location")
	made("CheckAnnotationSpan", "start end")
	made("CheckAnnotationPosition", "line column")
	made("CheckStep", "number name status conclusion startedAt completedAt secondsToCompletion externalId")
	def[*suite]("CheckSuite", links(map[string]any{
		"id": func(x *suite) any { return node.ID("CS", x.s.ID) }, "databaseId": func(x *suite) any { return x.s.ID }, "status": func(x *suite) any { return x.s.Status }, "conclusion": func(x *suite) any { return x.s.Conclusion }, "createdAt": func(x *suite) any { return x.s.CreatedAt }, "updatedAt": func(x *suite) any { return x.s.UpdatedAt },
		"app": func(e *E, x *suite) any { return e.checkApp(x.s.App, x.s.AppID) }, "repository": func(x *suite) any { return x.r }, "commit": func(e *E, x *suite) any { return e.commit(x.r, x.s.HeadID) }, "branch": func(e *E, x *suite) any { return e.branch(x.r, x.s.HeadBranch) }, "creator": nil,
		"checkRuns": func(e *E, x *suite, a A) any {
			q, args := "WHERE t.suite_id=?", []any{x.s.ID}
			if n := a.in("filterBy").str("checkName"); n != "" {
				q, args = q+" AND t.name=?", append(args, n)
			}
			return rows(e, q, "t.id", args, func(c *core.CheckRun) *checkRun { return &checkRun{x.r, c} })
		},
		"matchingPullRequests": func(e *E, x *suite, a A) any {
			return e.issueList(core.IssueFilter{Where: "t.id IN (SELECT issue_id FROM pulls WHERE head_repo_id=? AND head_ref=?)", Args: []any{x.r.ID, x.s.HeadBranch}}, a, true)
		},
		"workflowRun": func(e *E, x *suite) any {
			if x.s.RunID == 0 {
				return nil
			}
			v, err := db.ByID[core.Run](e.ctx, e.S.DB, x.s.RunID)
			if err != nil {
				return nil
			}
			return &run{x.r, v}
		},
	}, func(e *E, x *suite) string { return "/" + x.r.Full() + "/suites/" + itoa(x.s.ID) }))
	def[*run]("WorkflowRun", links(map[string]any{
		"id": func(x *run) any { return node.ID("WFR", x.x.ID) }, "databaseId": func(x *run) any { return x.x.ID }, "event": func(x *run) any { return x.x.Event }, "runNumber": func(x *run) any { return x.x.Number }, "runAttempt": func(x *run) any { return x.x.Attempt }, "displayTitle": func(x *run) any { return x.x.Title },
		"createdAt": func(x *run) any { return x.x.CreatedAt }, "updatedAt": func(x *run) any { return x.x.UpdatedAt },
		"checkSuite": func(e *E, x *run) any {
			s, err := db.ByID[core.CheckSuite](e.ctx, e.S.DB, x.x.SuiteID)
			if err != nil {
				return nil
			}
			return &suite{x.r, s}
		},
		"workflow": func(e *E, x *run) any {
			w, err := db.ByID[core.Workflow](e.ctx, e.S.DB, x.x.WorkflowID)
			if err != nil {
				w = &core.Workflow{ID: x.x.WorkflowID, Name: x.x.Path, Path: x.x.Path, State: "deleted"}
			}
			return &workflow{x.r, w}
		},
	}, func(e *E, x *run) string { return "/" + x.r.Full() + "/actions/runs/" + itoa(x.x.ID) }))
	def[*workflow]("Workflow", links(map[string]any{
		"id": func(x *workflow) any { return node.ID("W", x.x.ID) }, "databaseId": func(x *workflow) any { return x.x.ID }, "name": func(x *workflow) any { return x.x.Name }, "state": func(x *workflow) any { return x.x.State }, "createdAt": func(x *workflow) any { return x.x.CreatedAt }, "updatedAt": func(x *workflow) any { return x.x.UpdatedAt },
		"runs": func(e *E, x *workflow, a A) any {
			dir := map[bool]string{true: "ASC", false: "DESC"}[a.in("orderBy").str("direction") == "ASC"]
			return rows(e, "WHERE t.workflow_id=?", "t.id "+dir, []any{x.x.ID}, func(v *core.Run) *run { return &run{x.r, v} })
		},
	}, func(e *E, x *workflow) string {
		return "/" + x.r.Full() + "/actions/workflows/" + x.x.Path[strings.LastIndex(x.x.Path, "/")+1:]
	}))
	def[*deployment]("Deployment", map[string]any{
		"id": func(x *deployment) any { return node.ID("DE", x.d.ID) }, "databaseId": func(x *deployment) any { return x.d.ID }, "commitOid": func(x *deployment) any { return x.d.CommitID }, "commit": func(e *E, x *deployment) any { return e.commit(x.r, x.d.CommitID) }, "createdAt": func(x *deployment) any { return x.d.CreatedAt }, "updatedAt": func(x *deployment) any { return x.d.UpdatedAt },
		"creator": func(e *E, x *deployment) any { return e.S.UserByID(e.ctx, x.d.CreatorID) }, "description": func(x *deployment) any { return x.d.Desc }, "environment": func(x *deployment) any { return x.d.Environment }, "originalEnvironment": func(x *deployment) any { return x.d.Environment }, "latestEnvironment": func(x *deployment) any { return x.d.Environment }, "task": func(x *deployment) any { return x.d.Task }, "repository": func(x *deployment) any { return x.r },
		"ref": func(e *E, x *deployment) any { return e.branch(x.r, x.d.Ref) },
		"state": func(e *E, x *deployment) any {
			s, err := e.S.LastDeploymentStatus(e.ctx, x.d.ID)
			if err != nil || s == nil {
				return "PENDING"
			}
			return map[bool]string{true: "ACTIVE", false: s.State}[s.State == "success"]
		},
		"latestStatus": func(e *E, x *deployment) any {
			s, err := e.S.LastDeploymentStatus(e.ctx, x.d.ID)
			if err != nil || s == nil {
				return nil
			}
			return &deployStatus{x.r, s}
		},
		"statuses": func(e *E, x *deployment) any {
			l, err := e.S.DeploymentStatuses(e.ctx, x.d.ID)
			return memOr(wrap(l, func(s *core.DeploymentStatus) *deployStatus { return &deployStatus{x.r, s} }), err)
		},
	})
	def[*deployStatus]("DeploymentStatus", map[string]any{
		"id": func(x *deployStatus) any { return node.ID("DES", x.s.ID) }, "state": func(x *deployStatus) any { return x.s.State }, "description": func(x *deployStatus) any { return x.s.Desc }, "environment": func(x *deployStatus) any { return x.s.Environment }, "environmentUrl": func(x *deployStatus) any { return x.s.EnvURL }, "logUrl": func(x *deployStatus) any { return x.s.LogURL },
		"createdAt": func(x *deployStatus) any { return x.s.CreatedAt }, "updatedAt": func(x *deployStatus) any { return x.s.UpdatedAt }, "creator": func(e *E, x *deployStatus) any { return e.S.UserByID(e.ctx, x.s.CreatorID) },
		"deployment": func(e *E, x *deployStatus) any {
			d, err := db.ByID[core.Deployment](e.ctx, e.S.DB, x.s.DeploymentID)
			if err != nil {
				return nil
			}
			return &deployment{x.r, d}
		},
	})

	// Merge queue.
	def[*queue]("MergeQueue", links(map[string]any{
		"id": func(x *queue) any { return node.Of("MQ", itoa(x.r.ID), x.base) }, "repository": func(x *queue) any { return x.r }, "nextEntryEstimatedTimeToMerge": nil,
		"entries": func(e *E, x *queue) any {
			l, err := e.S.Queue(e.ctx, x.r.ID, x.base)
			return memOr(wrap(l, func(q *core.QueueEntry) *entry { return &entry{x.r, nil, q} }), err)
		},
		"configuration": func(e *E, x *queue) any {
			l, _ := e.S.RulesFor(e.ctx, x.r, "refs/heads/"+x.base)
			for _, u := range l {
				if u.Type == "merge_queue" {
					return F{"checkResponseTimeout": u.Num("check_response_timeout_minutes"), "maximumEntriesToBuild": u.Num("max_entries_to_build"), "maximumEntriesToMerge": u.Num("max_entries_to_merge"), "minimumEntriesToMerge": u.Num("min_entries_to_merge"), "minimumEntriesToMergeWaitTime": u.Num("min_entries_to_merge_wait_minutes"),
						"mergeMethod": oneOf(u.Str("merge_method"), "MERGE"), "mergingStrategy": oneOf(u.Str("grouping_strategy"), "ALLGREEN")}
				}
			}
			return nil
		},
	}, func(e *E, x *queue) string { return "/" + x.r.Full() + "/queue/" + esc(x.base) }))
	made("MergeQueueConfiguration", "checkResponseTimeout maximumEntriesToBuild maximumEntriesToMerge minimumEntriesToMerge minimumEntriesToMergeWaitTime mergeMethod mergingStrategy")
	def[*entry]("MergeQueueEntry", map[string]any{
		"id": func(x *entry) any { return node.ID("MQE", x.q.ID) }, "enqueuedAt": func(x *entry) any { return x.q.CreatedAt }, "enqueuer": func(e *E, x *entry) any { return e.S.UserByID(e.ctx, x.q.UserID) }, "state": func(x *entry) any { return x.q.State }, "jump": false, "solo": false, "estimatedTimeToMerge": nil,
		"pullRequest": func(e *E, x *entry) any { return e.pull(e.issueRow(x.q.IssueID)) }, "mergeQueue": func(x *entry) any { return &queue{x.r, x.q.BaseRef} },
		"position": func(e *E, x *entry) any {
			n, _ := e.S.DB.Int(e.ctx, "SELECT COUNT(*) FROM merge_queue WHERE repo_id=? AND base_ref=? AND id<=?", x.r.ID, x.q.BaseRef, x.q.ID)
			return n
		},
		"headCommit": func(e *E, x *entry) any { return e.commit(x.r, e.pull(e.issueRow(x.q.IssueID)).HeadID) },
	})

	// Rules.
	cl := func(f func(c *core.ClassicSettings) any) func(x *rule) any {
		return func(x *rule) any { return f(x.s.ClassicSettings()) }
	}
	rv := func(f func(c *core.ClassicReviews) any, none any) func(x *rule) any {
		return func(x *rule) any {
			if r := x.s.ClassicSettings().Reviews; r != nil {
				return f(r)
			}
			return none
		}
	}
	actors := func(kind string, get func(c *core.ClassicSettings) *core.ActorList) func(e *E, x *rule) any {
		return func(e *E, x *rule) any {
			out := []F{}
			if l := get(x.s.ClassicSettings()); l != nil {
				us, _ := e.S.UsersByLogin(e.ctx, l.Users)
				for _, u := range us {
					out = append(out, F{"id": node.Of(kind, itoa(x.s.ID), "u"+itoa(u.ID)), "actor": u, "branchProtectionRule": x})
				}
				for _, t := range l.Teams {
					if t, err := e.S.Team(e.ctx, e.S.Owner(e.ctx, x.r), t); err == nil {
						out = append(out, F{"id": node.Of(kind, itoa(x.s.ID), "t"+itoa(t.ID)), "actor": t, "branchProtectionRule": x})
					}
				}
			}
			return mem(out)
		}
	}
	def[*rule]("BranchProtectionRule", map[string]any{
		"id": func(x *rule) any { return node.ID("BPR", x.s.ID) }, "databaseId": func(x *rule) any { return x.s.ID }, "repository": func(x *rule) any { return x.r }, "pattern": func(x *rule) any { return x.s.Name },
		"allowsDeletions": cl(func(c *core.ClassicSettings) any { return c.Deletions }), "allowsForcePushes": cl(func(c *core.ClassicSettings) any { return c.ForcePushes }), "blocksCreations": cl(func(c *core.ClassicSettings) any { return c.BlockCreate }), "isAdminEnforced": cl(func(c *core.ClassicSettings) any { return c.EnforceAdmins }),
		"lockBranch": cl(func(c *core.ClassicSettings) any { return c.Lock }), "lockAllowsFetchAndMerge": cl(func(c *core.ClassicSettings) any { return c.ForkSync }), "requiresLinearHistory": cl(func(c *core.ClassicSettings) any { return c.Linear }), "requiresCommitSignatures": cl(func(c *core.ClassicSettings) any { return c.Signatures }), "requiresConversationResolution": cl(func(c *core.ClassicSettings) any { return c.Conversation }),
		"requiresStatusChecks": cl(func(c *core.ClassicSettings) any { return c.Checks != nil }), "requiresStrictStatusChecks": cl(func(c *core.ClassicSettings) any { return c.Checks != nil && c.Checks.Strict }), "restrictsPushes": cl(func(c *core.ClassicSettings) any { return c.Restrictions != nil }),
		"requiredStatusCheckContexts": cl(func(c *core.ClassicSettings) any {
			if c.Checks == nil {
				return []string{}
			}
			return c.Checks.Contexts
		}),
		"requiredStatusChecks": func(e *E, x *rule) any {
			out := []F{}
			if c := x.s.ClassicSettings().Checks; c != nil {
				for _, k := range c.Checks {
					var app any
					if k.AppID != nil && *k.AppID > 0 {
						app = e.checkApp("", *k.AppID)
					}
					out = append(out, F{"context": k.Context, "app": app})
				}
			}
			return out
		},
		"requiresApprovingReviews": cl(func(c *core.ClassicSettings) any { return c.Reviews != nil }), "requiredApprovingReviewCount": rv(func(r *core.ClassicReviews) any { return r.Count }, nil), "dismissesStaleReviews": rv(func(r *core.ClassicReviews) any { return r.DismissStale }, false), "requiresCodeOwnerReviews": rv(func(r *core.ClassicReviews) any { return r.CodeOwners }, false),
		"requireLastPushApproval": rv(func(r *core.ClassicReviews) any { return r.LastPush }, false), "restrictsReviewDismissals": rv(func(r *core.ClassicReviews) any { return r.Dismissal != nil }, false), "requiresDeployments": false, "requiredDeploymentEnvironments": func(x *rule) any { return []string{} },
		"pushAllowances": actors("PA", func(c *core.ClassicSettings) *core.ActorList { return c.Restrictions }),
		"reviewDismissalAllowances": actors("RDA", func(c *core.ClassicSettings) *core.ActorList {
			if c.Reviews == nil {
				return nil
			}
			return c.Reviews.Dismissal
		}),
		"bypassPullRequestAllowances": actors("BPA", func(c *core.ClassicSettings) *core.ActorList {
			if c.Reviews == nil {
				return nil
			}
			return c.Reviews.BypassAllowed
		}),
		"matchingRefs": func(e *E, x *rule) any {
			l := e.refs(x.r, "refs/heads/")
			slices.SortFunc(l, func(a, b *ref) int { return strings.Compare(a.name, b.name) })
			return mem(slices.DeleteFunc(l, func(b *ref) bool {
				s, _, err := e.S.ClassicFor(e.ctx, x.r, strings.TrimPrefix(b.name, "refs/heads/"))
				return err != nil || s == nil || s.ID != x.s.ID
			}))
		},
	})
	made("RequiredStatusCheckDescription", "context app")
	made("PushAllowance", "id actor branchProtectionRule")
	made("ReviewDismissalAllowance", "id actor branchProtectionRule")
	made("BypassPullRequestAllowance", "id actor branchProtectionRule")
	def[*rule]("RepositoryRuleset", map[string]any{
		"id": func(x *rule) any { return node.ID("RRS", x.s.ID) }, "databaseId": func(x *rule) any { return x.s.ID }, "name": func(x *rule) any { return x.s.Name }, "target": func(x *rule) any { return x.s.Target }, "createdAt": func(x *rule) any { return x.s.CreatedAt }, "updatedAt": func(x *rule) any { return x.s.UpdatedAt },
		"enforcement": func(x *rule) any { return x.s.Enforcement },
		"source": func(e *E, x *rule) any {
			if x.s.RepoID != 0 {
				return e.repo(x.s.RepoID)
			}
			return e.user(x.s.OwnerID)
		},
		"conditions": func(x *rule) any {
			f := F{}
			if r := x.s.Conditions.V.RefName; r != nil {
				f["refName"] = F{"include": nonNil(r.Include), "exclude": nonNil(r.Exclude)}
			}
			return f
		},
		"rules": func(x *rule) any {
			return mem(wrap(x.s.Rules.V, func(u core.Rule) F {
				return F{"id": node.Of("RRU", itoa(x.s.ID), u.Type), "type": u.Type, "repositoryRuleset": x}
			}))
		},
	})
	made("RepositoryRuleConditions", "refName")
	made("RefNameConditionTarget", "include exclude")
	made("RepositoryRule", "id type repositoryRuleset")

	// Discussions.
	def[*discussion]("Discussion", map[string]any{
		"number": func(x *discussion) any { return x.d.Number }, "title": func(x *discussion) any { return x.d.Title }, "closed": func(x *discussion) any { return x.d.State == "closed" }, "closedAt": func(x *discussion) any { return x.d.ClosedAt }, "stateReason": func(x *discussion) any { return x.d.Reason }, "locked": func(x *discussion) any { return x.d.Locked }, "activeLockReason": func(x *discussion) any { return x.d.LockReason },
		"category": func(e *E, x *discussion) any {
			c, err := db.ByID[core.Category](e.ctx, e.S.DB, x.d.CategoryID)
			if err != nil {
				return nil
			}
			return &category{x.r, c}
		},
		"isAnswered": func(e *E, x *discussion) any {
			if !e.S.DB.Has(e.ctx, "SELECT 1 FROM categories WHERE id=? AND format='answer'", x.d.CategoryID) {
				return nil
			}
			return x.d.AnswerID != 0
		},
		"answer": func(e *E, x *discussion) any {
			if x.d.AnswerID == 0 {
				return nil
			}
			c, err := db.ByID[core.Comment](e.ctx, e.S.DB, x.d.AnswerID)
			if err != nil {
				return nil
			}
			return &comment{x.r, c}
		},
		"answerChosenAt": func(x *discussion) any { return x.d.AnsweredAt }, "answerChosenBy": func(e *E, x *discussion) any { return e.user(x.d.AnsweredBy) },
		"comments": func(e *E, x *discussion) any {
			return rows(e, "WHERE t.kind='discussion' AND t.subject_id=? AND t.reply_to=0", "t.id", []any{x.d.ID}, func(c *core.Comment) *comment { return &comment{x.r, c} })
		},
		"labels": func(e *E, x *discussion) any {
			return mem(wrap(e.S.DiscussionLabels(e.ctx, x.d.ID), func(l *core.Label) *label { return &label{x.r, l} }))
		},
		"poll": func(x *discussion) any {
			if x.d.Poll.V == nil {
				return nil
			}
			return x
		},
		"viewerCanClose": func(e *E, x *discussion) any { return e.mayWrite(e.post(x)) }, "viewerCanReopen": func(e *E, x *discussion) any { return e.mayWrite(e.post(x)) }, "viewerCanLabel": func(e *E, x *discussion) any { return e.can(x.r, core.Triage, "discussions") }, "viewerCanSubscribe": func(e *E, x *discussion) any { return e.me() != 0 },
		"viewerSubscription": func(e *E, x *discussion) any {
			if _, r := e.S.Subscription(e.ctx, e.me(), "discussion", x.d.ID); r != "" {
				return "SUBSCRIBED"
			}
			return "UNSUBSCRIBED"
		},
	})
	votes := func(kind string) map[string]any {
		return map[string]any{
			"upvoteCount":      func(e *E, o any) any { id := e.post(o).id; n, _ := e.S.Votes(e.ctx, kind, id); return n[id] },
			"viewerHasUpvoted": func(e *E, o any) any { id := e.post(o).id; _, m := e.S.Votes(e.ctx, kind, id); return m[id] },
			"viewerCanUpvote":  func(e *E, o any) any { return e.me() != 0 },
		}
	}
	def[any]("Discussion", votes("discussion"))
	def[any]("DiscussionComment", votes("comment"))
	def[*comment]("DiscussionComment", map[string]any{
		"discussion": func(e *E, c *comment) any {
			d, err := db.ByID[core.Discussion](e.ctx, e.S.DB, c.c.SubjectID)
			if err != nil {
				return nil
			}
			return &discussion{c.r, d}
		},
		"isAnswer": func(c *comment) any { return c.c.Answer }, "deletedAt": nil,
		"replyTo": func(e *E, c *comment) any {
			if c.c.ReplyTo == 0 {
				return nil
			}
			x, err := db.ByID[core.Comment](e.ctx, e.S.DB, c.c.ReplyTo)
			if err != nil {
				return nil
			}
			return &comment{c.r, x}
		},
		"replies": func(e *E, c *comment) any {
			return rows(e, "WHERE t.kind='discussion' AND t.reply_to=?", "t.id", []any{c.c.ID}, func(x *core.Comment) *comment { return &comment{c.r, x} })
		},
		"viewerCanMarkAsAnswer": func(e *E, c *comment) any {
			p := e.post(c)
			return !c.c.Answer && c.c.ReplyTo == 0 && (p.discussion.AuthorID == e.me() && e.me() != 0 || e.can(c.r, core.Triage, "discussions"))
		},
		"viewerCanUnmarkAsAnswer": func(e *E, c *comment) any {
			p := e.post(c)
			return c.c.Answer && (p.discussion.AuthorID == e.me() && e.me() != 0 || e.can(c.r, core.Triage, "discussions"))
		},
	})
	def[*category]("DiscussionCategory", map[string]any{
		"id": func(x *category) any { return node.ID("DIC", x.c.ID) }, "name": func(x *category) any { return x.c.Name }, "slug": func(x *category) any { return x.c.Slug }, "emoji": func(x *category) any { return kept(x.c.Emoji) }, "emojiHTML": func(e *E, x *category) any { return kept(e.html(x.r, x.c.Emoji, "line")) }, "description": func(x *category) any { return x.c.Desc },
		"isAnswerable": func(x *category) any { return x.c.Format == "answer" }, "createdAt": func(x *category) any { return x.c.CreatedAt }, "updatedAt": func(x *category) any { return x.c.UpdatedAt }, "repository": func(x *category) any { return x.r },
	})
	def[*discussion]("DiscussionPoll", map[string]any{
		"id": func(x *discussion) any { return node.ID("DP", x.d.ID) }, "question": func(x *discussion) any { return kept(x.d.Poll.V.Question) }, "discussion": func(x *discussion) any { return x }, "totalVoteCount": func(e *E, x *discussion) any {
			m, _ := e.S.PollResult(e.ctx, x.d)
			n := int64(0)
			for _, v := range m {
				n += v
			}
			return n
		},
		"viewerCanVote": func(e *E) any { return e.me() != 0 }, "viewerHasVoted": func(e *E, x *discussion) any { _, m := e.S.PollResult(e.ctx, x.d); return m > 0 },
		"options": func(e *E, x *discussion) any {
			n, mine := e.S.PollResult(e.ctx, x.d)
			out := []F{}
			for i, o := range x.d.Poll.V.Options {
				out = append(out, F{"id": node.Of("DPO", itoa(x.d.ID), strconv.Itoa(i+1)), "option": o, "poll": x, "totalVoteCount": n[int64(i+1)], "viewerHasVoted": mine == int64(i+1)})
			}
			return mem(out)
		},
	})
	made("DiscussionPollOption", "id option poll totalVoteCount viewerHasVoted")

	// Snippets.
	files := func(e *E, s *core.Snippet) []core.SnippetFile {
		l, _ := e.S.SnippetFiles(e.ctx, s, "")
		return l
	}
	def[*core.Snippet]("Gist", links(map[string]any{
		"id": func(s *core.Snippet) any { return node.Of("G", s.UID) }, "name": "UID", "description": "Desc", "isPublic": "Public", "isFork": func(s *core.Snippet) any { return s.ForkOf != 0 }, "createdAt": "CreatedAt", "updatedAt": "UpdatedAt", "pushedAt": "UpdatedAt", "owner": func(e *E, s *core.Snippet) any { return e.user(s.OwnerID) },
		"files": func(e *E, s *core.Snippet, a A) any {
			l := files(e, s)
			if n := int(a.int("limit")); a.has("limit") && n < len(l) {
				l = l[:max(0, n)]
			} else if !a.has("limit") && len(l) > 10 {
				l = l[:10]
			}
			return l
		},
		"comments": func(e *E, s *core.Snippet) any {
			return rows(e, "WHERE t.kind='snippet' AND t.subject_id=?", "t.id", []any{s.ID}, func(c *core.Comment) *comment { return &comment{nil, c} })
		},
		"stargazerCount": func(e *E, s *core.Snippet) any {
			n, _ := e.S.DB.Int(e.ctx, "SELECT COUNT(*) FROM snippet_stars WHERE snippet_id=?", s.ID)
			return n
		},
		"viewerHasStarred": func(e *E, s *core.Snippet) any {
			return e.S.DB.Has(e.ctx, "SELECT 1 FROM snippet_stars WHERE snippet_id=? AND user_id=?", s.ID, e.me())
		},
		"stargazers": func(e *E, s *core.Snippet) any {
			return e.people("WHERE t.id IN (SELECT user_id FROM snippet_stars WHERE snippet_id=?)", "t.id", s.ID)
		},
		"forks": func(e *E, s *core.Snippet) any {
			return rows(e, "WHERE t.fork_of=? AND t.public=1", "t.id", []any{s.ID}, same[*core.Snippet])
		},
	}, func(e *E, s *core.Snippet) string { return "/gist/" + s.UID }))
	txt := func(f core.SnippetFile) string {
		if f.Text == nil {
			return ""
		}
		return *f.Text
	}
	def[core.SnippetFile]("GistFile", map[string]any{
		"name": func(f core.SnippetFile) any { return f.Name }, "encodedName": func(f core.SnippetFile) any { return esc(f.Name) }, "size": func(f core.SnippetFile) any { return f.Size }, "encoding": func(f core.SnippetFile) any { return "UTF-8" }, "extension": func(f core.SnippetFile) any {
			if i := strings.LastIndexByte(f.Name, '.'); i >= 0 {
				return f.Name[i:]
			}
			return nil
		},
		"isImage": func(f core.SnippetFile) any { _, t := core.FileType(f.Name); return strings.HasPrefix(t, "image/") }, "isTruncated": func(f core.SnippetFile) any { return f.Text == nil && f.Size > 0 },
		"language": func(f core.SnippetFile) any {
			if l, _ := core.FileType(f.Name); l != "" {
				return language(l)
			}
			return nil
		},
		"text": func(_ *E, f core.SnippetFile, a A) any {
			s := txt(f)
			if n := int(a.int("truncate")); a.has("truncate") && n < len(s) {
				s = strings.ToValidUTF8(s[:max(0, n)], "")
			}
			return kept(s)
		},
	})

	// Projects.
	def[*core.Project]("ProjectV2", links(map[string]any{
		"id": func(p *core.Project) any { return node.ID("PVT", p.ID) }, "databaseId": "ID", "fullDatabaseId": "ID", "number": "Number", "title": "Title", "shortDescription": "Desc", "readme": "Readme", "public": "Public", "closed": "Closed", "closedAt": "ClosedAt", "template": "Template", "createdAt": "CreatedAt", "updatedAt": "UpdatedAt",
		"creator": func(e *E, p *core.Project) any { return e.user(p.CreatorID) }, "owner": func(e *E, p *core.Project) any { return e.user(p.OwnerID) },
		"viewerCanUpdate": func(e *E, p *core.Project) any { return e.S.ProjectRole(e.ctx, p) >= core.Write }, "viewerCanClose": func(e *E, p *core.Project) any { return e.S.ProjectRole(e.ctx, p) >= core.Admin }, "viewerCanReopen": func(e *E, p *core.Project) any { return e.S.ProjectRole(e.ctx, p) >= core.Admin },
		"fields": func(e *E, p *core.Project) any {
			return mem(wrap(e.fields(p), func(f *core.ProjectField) *field { return &field{p, f} }))
		},
		"field": func(e *E, p *core.Project, a A) any {
			for _, f := range e.fields(p) {
				if strings.EqualFold(f.Name, a.str("name")) {
					return &field{p, f}
				}
			}
			return nil
		},
		"items": func(e *E, p *core.Project, a A) any {
			st := a.strs("archivedStates")
			arch := slices.Contains(st, "ARCHIVED")
			l, err := e.S.ProjectItems(e.ctx, p.ID, arch)
			if err != nil {
				return err
			}
			if arch && !slices.Contains(st, "NOT_ARCHIVED") {
				l = slices.DeleteFunc(l, func(x *core.ProjectItem) bool { return !x.Archived })
			}
			if q := a.str("query"); q != "" {
				if l, err = e.S.FilterItems(e.ctx, p, l, q); err != nil {
					return err
				}
			}
			if a.in("orderBy").str("direction") == "DESC" {
				slices.Reverse(l)
			}
			return mem(wrap(l, func(x *core.ProjectItem) *item { return &item{p, x} }))
		},
		"repositories": func(e *E, p *core.Project, a A) any {
			return e.repoList(core.RepoFilter{Where: "t.id IN (SELECT repo_id FROM project_repos WHERE project_id=?)", Args: []any{p.ID}}, a)
		},
		"views": func(e *E, p *core.Project) any {
			l, err := e.S.ProjectViews(e.ctx, p.ID)
			return memOr(wrap(l, func(v *core.ProjectView) *view { return &view{p, v} }), err)
		},
		"view": func(e *E, p *core.Project, a A) any {
			l, _ := e.S.ProjectViews(e.ctx, p.ID)
			for _, v := range l {
				if v.Number == a.int("number") {
					return &view{p, v}
				}
			}
			return nil
		},
	}, projectPath))
	def[*field]("ProjectV2Field ProjectV2SingleSelectField ProjectV2IterationField", map[string]any{
		"id": func(x *field) any { return node.ID("PVTF", x.f.ID) }, "databaseId": func(x *field) any { return x.f.ID }, "name": func(x *field) any { return x.f.Name }, "dataType": func(x *field) any { return x.f.DataType }, "createdAt": func(x *field) any { return x.f.CreatedAt }, "updatedAt": func(x *field) any { return x.f.UpdatedAt }, "project": func(x *field) any { return x.p }, "isIssueField": false,
	})
	def[*field]("ProjectV2SingleSelectField", map[string]any{"options": func(_ *E, x *field, a A) any {
		out := []F{}
		names := a.strs("names")
		for _, o := range x.f.Options.V {
			if len(names) == 0 || slices.Contains(names, o.Name) {
				out = append(out, F{"id": o.ID, "name": o.Name, "nameHTML": o.Name, "color": oneOf(o.Color, "GRAY"), "description": o.Desc, "descriptionHTML": o.Desc})
			}
		}
		return out
	}})
	made("ProjectV2SingleSelectFieldOption", "id name nameHTML color description descriptionHTML")
	def[*field]("ProjectV2IterationField", map[string]any{"configuration": func(x *field) any {
		d := 14
		var open, done []F
		for _, o := range x.f.Options.V {
			if o.Duration > 0 {
				d = o.Duration
			}
			if t := core.ParseTime(o.StartDate + "T00:00:00Z"); t > 0 && t+int64(o.Duration)*86400 < now() {
				done = append(done, iteration(o))
			} else {
				open = append(open, iteration(o))
			}
		}
		return F{"duration": d, "startDay": 1, "iterations": open, "completedIterations": done}
	}})
	made("ProjectV2IterationFieldConfiguration", "duration startDay iterations completedIterations")
	made("ProjectV2IterationFieldIteration", "id title titleHTML startDate duration")
	def[*item]("ProjectV2Item", map[string]any{
		"id": func(x *item) any { return node.ID("PVTI", x.x.ID) }, "databaseId": func(x *item) any { return x.x.ID }, "fullDatabaseId": func(x *item) any { return x.x.ID }, "type": func(x *item) any { return x.x.Kind }, "isArchived": func(x *item) any { return x.x.Archived }, "createdAt": func(x *item) any { return x.x.CreatedAt }, "updatedAt": func(x *item) any { return x.x.UpdatedAt },
		"creator": func(e *E, x *item) any { return e.user(x.x.CreatorID) }, "project": func(x *item) any { return x.p },
		"content": func(e *E, x *item) any {
			if x.x.IssueID == 0 {
				return &draft{x.p, x.x}
			}
			return e.issue(x.x.IssueID)
		},
		"fieldValues": func(e *E, x *item) any {
			out := []any{}
			for _, f := range e.fields(x.p) {
				if v := e.value(x, f); v != nil {
					out = append(out, v)
				}
			}
			return mem(out)
		},
		"fieldValueByName": func(e *E, x *item, a A) any {
			for _, f := range e.fields(x.p) {
				if strings.EqualFold(f.Name, a.str("name")) {
					return e.value(x, f)
				}
			}
			return nil
		},
	})
	def[*draft]("DraftIssue", map[string]any{
		"id": func(x *draft) any { return node.ID("DI", x.x.ID) }, "title": func(x *draft) any { return x.x.Title }, "body": func(x *draft) any { return kept(x.x.Body) }, "bodyHTML": func(e *E, x *draft) any { return kept(e.html(nil, x.x.Body, "")) }, "bodyText": func(e *E, x *draft) any { return kept(e.text(nil, x.x.Body)) }, "createdAt": func(x *draft) any { return x.x.CreatedAt }, "updatedAt": func(x *draft) any { return x.x.UpdatedAt }, "creator": func(e *E, x *draft) any { return e.user(x.x.CreatorID) },
		"assignees": func(x *draft) any { return mem([]*core.User{}) }, "projectV2Items": func(x *draft) any { return mem([]*item{{x.p, x.x}}) }, "projectsV2": func(x *draft) any { return mem([]*core.Project{x.p}) },
	})
	def[*view]("ProjectV2View", map[string]any{
		"id": func(x *view) any { return node.ID("PVTV", x.v.ID) }, "databaseId": func(x *view) any { return x.v.ID }, "fullDatabaseId": func(x *view) any { return x.v.ID }, "name": func(x *view) any { return x.v.Name }, "number": func(x *view) any { return x.v.Number }, "layout": func(x *view) any { return strings.ToUpper(x.v.Layout) + "_LAYOUT" }, "filter": func(x *view) any { return x.v.Filter }, "createdAt": func(x *view) any { return x.v.CreatedAt }, "updatedAt": func(x *view) any { return x.v.UpdatedAt }, "project": func(x *view) any { return x.p },
		"fields": func(e *E, x *view) any {
			return mem(wrap(e.fields(x.p), func(f *core.ProjectField) *field { return &field{x.p, f} }))
		},
	})
	var vals []string
	for _, t := range valueTypes {
		if !slices.Contains(vals, t) {
			vals = append(vals, t)
		}
	}
	all := strings.Join(vals, " ")
	def[*value](all, map[string]any{"field": func(v *value) any { return &field{v.it.p, v.f} }})
	def[*value]("ProjectV2ItemFieldTextValue ProjectV2ItemFieldNumberValue ProjectV2ItemFieldDateValue ProjectV2ItemFieldSingleSelectValue ProjectV2ItemFieldIterationValue", map[string]any{
		"id": func(v *value) any { return node.Of("PVTFV", itoa(v.it.x.ID), itoa(v.f.ID)) }, "databaseId": func(v *value) any { return (v.it.x.ID<<8 | v.f.ID&255) & math.MaxInt32 }, "createdAt": func(v *value) any { return v.it.x.CreatedAt }, "updatedAt": func(v *value) any { return v.it.x.UpdatedAt }, "creator": func(e *E, v *value) any { return e.user(v.it.x.CreatorID) }, "item": func(v *value) any { return v.it },
	})
	def[*value]("ProjectV2ItemFieldTextValue", map[string]any{"text": func(e *E, v *value) any {
		if v.f.DataType == "TITLE" {
			if i := e.itemIssue(v.it); i != nil {
				return i.Title
			}
			return v.it.x.Title
		}
		return v.it.x.Value(v.f)
	}})
	def[*value]("ProjectV2ItemFieldNumberValue", map[string]any{"number": func(v *value) any { n, _ := strconv.ParseFloat(v.it.x.Value(v.f), 64); return n }})
	def[*value]("ProjectV2ItemFieldDateValue", map[string]any{"date": func(v *value) any { return v.it.x.Value(v.f) }})
	def[*value]("ProjectV2ItemFieldSingleSelectValue", map[string]any{
		"name": func(v *value) any { return option(v).Name }, "nameHTML": func(v *value) any { return option(v).Name }, "optionId": func(v *value) any { return option(v).ID }, "color": func(v *value) any { return oneOf(option(v).Color, "GRAY") }, "description": func(v *value) any { return option(v).Desc }, "descriptionHTML": func(v *value) any { return option(v).Desc },
	})
	def[*value]("ProjectV2ItemFieldIterationValue", map[string]any{
		"title": func(v *value) any { return option(v).Name }, "titleHTML": func(v *value) any { return option(v).Name }, "iterationId": func(v *value) any { return option(v).ID }, "startDate": func(v *value) any { return option(v).StartDate }, "duration": func(v *value) any { return option(v).Duration },
	})
	of := func(f string) func(e *E, v *value, a A) any {
		return func(e *E, v *value, a A) any {
			o := e.asIssue(e.itemIssue(v.it))
			if o == nil {
				return nil
			}
			t, x := e.typeOf(o)
			if fn := lookup(t, f); fn != nil && x != nil {
				return fn(e, x, a)
			}
			return nil
		}
	}
	def[*value]("ProjectV2ItemFieldUserValue", map[string]any{"users": of("assignees")})
	def[*value]("ProjectV2ItemFieldLabelValue", map[string]any{"labels": of("labels")})
	def[*value]("ProjectV2ItemFieldMilestoneValue", map[string]any{"milestone": of("milestone")})
	def[*value]("ProjectV2ItemFieldRepositoryValue", map[string]any{"repository": of("repository")})
	def[*value]("ProjectV2ItemFieldPullRequestValue", map[string]any{"pullRequests": of("closedByPullRequestsReferences")})
	def[*value]("ProjectV2ItemFieldReviewerValue", map[string]any{"reviewers": func(e *E, v *value) any {
		us, ts, _ := e.S.ReviewRequests(e.ctx, v.it.x.IssueID)
		out := []any{}
		for _, u := range us {
			out = append(out, u)
		}
		for _, t := range ts {
			out = append(out, t)
		}
		return mem(out)
	}})

	// Search.
	def[any]("Query", map[string]any{"search": func(e *E, _ any, a A) any {
		q := a.str("query")
		zero := F{"issueCount": 0, "repositoryCount": 0, "userCount": 0, "discussionCount": 0, "codeCount": 0, "wikiCount": 0}
		with := func(c *Conn, k string) any {
			f := F{}
			for n, v := range zero {
				f[n] = v
			}
			f[k] = func() any { return two(c.total()) }
			return c.with(f)
		}
		pq := core.ParseQuery(q)
		srt, asc := "", false
		if s := pq.Get("sort"); s != "" {
			srt, asc = strings.TrimSuffix(strings.TrimSuffix(s, "-desc"), "-asc"), strings.HasSuffix(s, "-asc")
		}
		switch a.str("type") {
		case "ISSUE", "ISSUE_ADVANCED", "ISSUE_HYBRID", "ISSUE_SEMANTIC":
			f, err := e.S.IssueSearch(e.ctx, q, 0)
			if err != nil {
				return err
			}
			return with(paged(func(page, per int) ([]any, int, error) {
				f.Page, f.Per = page, per
				l, n, err := e.S.Issues(e.ctx, f)
				e.fill(l)
				return wrap(l, e.asIssue), n, err
			}), "issueCount")
		case "REPOSITORY":
			return with(paged(func(page, per int) ([]*core.Repo, int, error) { return e.S.SearchRepos(e.ctx, q, srt, asc, page, per) }), "repositoryCount")
		case "USER":
			return with(paged(func(page, per int) ([]*core.User, int, error) { return e.S.SearchUsers(e.ctx, q, srt, asc, page, per) }), "userCount")
		case "DISCUSSION":
			return with(paged(func(page, per int) ([]*discussion, int, error) {
				l, n, err := e.S.SearchDiscussions(e.ctx, q, page, per)
				return wrap(l, func(d *core.Discussion) *discussion { return &discussion{e.repo(d.RepoID), d} }), n, err
			}), "discussionCount")
		}
		return core.Bad(422, "This instance can't search for %s here.", a.str("type"))
	}})
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}
