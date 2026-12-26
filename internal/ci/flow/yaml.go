package flow

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Keys gives the names of an object in order.
func Keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// value turns YAML into what JSON has: names are texts, dates too.
func value(n *yaml.Node, depth *int) (any, error) {
	if *depth++; *depth > 200000 {
		return nil, errors.New("the file is too big")
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return value(n.Content[0], depth)
	case yaml.AliasNode:
		return value(n.Alias, depth)
	case yaml.MappingNode:
		m := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := value(n.Content[i+1], depth)
			if err != nil {
				return nil, err
			}
			if n.Content[i].Tag == "!!merge" {
				l, ok := v.([]any)
				if !ok {
					l = []any{v}
				}
				for _, x := range l {
					if o, ok := x.(map[string]any); ok {
						for k, y := range o {
							if _, has := m[k]; !has {
								m[k] = y
							}
						}
					}
				}
				continue
			}
			m[n.Content[i].Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		l := []any{}
		for _, c := range n.Content {
			v, err := value(c, depth)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		return l, nil
	}
	switch n.ShortTag() {
	case "!!null":
		return nil, nil
	case "!!bool":
		// YAML 1.1 words such as yes and on stay texts.
		switch n.Value {
		case "true", "True", "TRUE":
			return true, nil
		case "false", "False", "FALSE":
			return false, nil
		}
	case "!!int":
		if i, err := strconv.ParseInt(strings.ReplaceAll(n.Value, "_", ""), 0, 64); err == nil {
			return float64(i), nil
		}
	case "!!float":
		var f float64
		if n.Decode(&f) == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, nil
		}
	}
	return n.Value, nil
}

func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && (n.Kind == yaml.AliasNode || n.Kind == yaml.DocumentNode && len(n.Content) > 0) {
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		} else {
			n = n.Content[0]
		}
	}
	return n
}

// Problem is something wrong with a file, and where.
type Problem struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

func (p *Problem) Error() string {
	if p.Line == 0 {
		return p.Message
	}
	return fmt.Sprintf("line %d: %s", p.Line, p.Message)
}

func wrong(n *yaml.Node, f string, args ...any) error {
	l := 0
	if n != nil {
		l = n.Line
	}
	return &Problem{l, fmt.Sprintf(f, args...)}
}

// Trigger is an event that starts a workflow, with its filters.
type Trigger struct {
	Event                          string
	Types                          []string
	Branches, NotBranches          []string
	Tags, NotTags                  []string
	Paths, NotPaths                []string
	Workflows                      []string
	Crons                          []Cron
	hasBranches, hasTags, hasPaths bool
}

// Cron is a line of a schedule.
type Cron struct{ Expr, Zone string }

// Input is something a workflow can be given by hand or by another workflow.
type Input struct {
	Name     string
	Desc     string
	Type     string // string, boolean, number, choice, environment
	Required bool
	Default  any
	Options  []string
}

// Concurrency keeps runs of the same group from overlapping.
type Concurrency struct {
	Group  string `json:"group"`
	Cancel any    `json:"cancel,omitempty"`
	Queue  string `json:"queue,omitempty"` // single or max
}

// Defaults are settings for all run steps.
type Defaults struct {
	Shell string `json:"shell,omitempty"`
	Dir   string `json:"dir,omitempty"`
}

// Strategy makes many jobs out of one.
type Strategy struct {
	Matrix      any      `json:"matrix,omitempty"`
	FailFast    any      `json:"fail_fast,omitempty"`
	MaxParallel any      `json:"max_parallel,omitempty"`
	Order       []string `json:"order,omitempty"` // names in the matrix, as the file has them
}

// Step is one thing that a job does.
type Step struct {
	ID              string         `json:"id,omitempty"`
	Name            string         `json:"name,omitempty"`
	If              string         `json:"if,omitempty"`
	Uses            string         `json:"uses,omitempty"`
	With            map[string]any `json:"with,omitempty"`
	Run             string         `json:"run,omitempty"`
	Shell           string         `json:"shell,omitempty"`
	Dir             string         `json:"dir,omitempty"`
	Env             any            `json:"env,omitempty"`
	ContinueOnError any            `json:"continue_on_error,omitempty"`
	Timeout         any            `json:"timeout,omitempty"`
	Background      bool           `json:"background,omitempty"`
	Wait            []string       `json:"wait,omitempty"`
	WaitAll         bool           `json:"wait_all,omitempty"`
	Cancel          string         `json:"cancel,omitempty"`
}

// Job is a job as the file has it.
type Job struct {
	ID              string            `json:"id"`
	Name            string            `json:"name,omitempty"`
	Needs           []string          `json:"needs,omitempty"`
	If              string            `json:"if,omitempty"`
	RunsOn          any               `json:"runs_on,omitempty"`
	Environment     any               `json:"environment,omitempty"`
	Concurrency     *Concurrency      `json:"concurrency,omitempty"`
	Env             any               `json:"env,omitempty"`
	Defaults        Defaults          `json:"defaults"`
	Steps           []*Step           `json:"steps,omitempty"`
	Timeout         any               `json:"timeout,omitempty"`
	ContinueOnError any               `json:"continue_on_error,omitempty"`
	Strategy        *Strategy         `json:"strategy,omitempty"`
	Container       any               `json:"container,omitempty"`
	Services        any               `json:"services,omitempty"`
	Outputs         map[string]string `json:"outputs,omitempty"`
	Permissions     map[string]string `json:"permissions,omitempty"`
	CacheMode       string            `json:"cache_mode,omitempty"`
	Uses            string            `json:"uses,omitempty"`
	With            map[string]any    `json:"with,omitempty"`
	Secrets         any               `json:"secrets,omitempty"` // "inherit" or an object
	Line            int               `json:"line"`
}

// CallSpec is what a workflow takes and gives when another one uses it.
type CallSpec struct {
	Inputs  []Input
	Secrets map[string]bool // name to required
	Outputs map[string]string
}

// Workflow is a workflow file.
type Workflow struct {
	Name        string
	RunName     string
	On          []*Trigger
	Inputs      []Input // of workflow_dispatch
	Call        *CallSpec
	Permissions map[string]string
	Env         any
	Defaults    Defaults
	Concurrency *Concurrency
	CacheMode   string
	Jobs        []*Job
}

// AllPerms are the names under permissions:.
var AllPerms = []string{"actions", "artifact-metadata", "attestations", "checks", "code-quality", "contents", "deployments", "discussions", "id-token", "issues", "models", "packages", "pages", "pull-requests", "repository-projects", "security-events", "statuses", "vulnerability-alerts"}

type object struct {
	n    *yaml.Node
	keys []string
	m    map[string]*yaml.Node
	at   map[string]*yaml.Node
}

func fields(n *yaml.Node, what string) (*object, error) {
	r := resolve(n)
	if r == nil || r.Kind != yaml.MappingNode {
		return nil, wrong(n, "%s has to be an object", what)
	}
	o := &object{n: r, m: map[string]*yaml.Node{}, at: map[string]*yaml.Node{}}
	var add func(r *yaml.Node, merged bool) error
	add = func(r *yaml.Node, merged bool) error {
		for i := 0; i+1 < len(r.Content); i += 2 {
			k := r.Content[i]
			if k.Tag == "!!merge" {
				v := resolve(r.Content[i+1])
				l := []*yaml.Node{v}
				if v.Kind == yaml.SequenceNode {
					l = v.Content
				}
				for _, x := range l {
					if x = resolve(x); x.Kind == yaml.MappingNode {
						if err := add(x, true); err != nil {
							return err
						}
					}
				}
				continue
			}
			if _, dup := o.m[k.Value]; dup {
				if merged {
					continue
				}
				if o.at[k.Value].Line >= r.Line {
					return wrong(k, "%q is there twice", k.Value)
				}
			} else {
				o.keys = append(o.keys, k.Value)
			}
			o.m[k.Value], o.at[k.Value] = r.Content[i+1], k
		}
		return nil
	}
	return o, add(r, false)
}

func (o *object) only(what string, allowed ...string) error {
	for _, k := range o.keys {
		if !slices.Contains(allowed, k) {
			return wrong(o.at[k], "%s can't have %q", what, k)
		}
	}
	return nil
}

func val(n *yaml.Node) (any, error) {
	if n == nil {
		return nil, nil
	}
	d := 0
	return value(n, &d)
}

func (o *object) val(k string) (any, error) { return val(o.m[k]) }

func (o *object) text(k string) (string, error) {
	n := resolve(o.m[k])
	if n == nil {
		return "", nil
	}
	if n.Kind != yaml.ScalarNode {
		return "", wrong(n, "%s has to be a text", k)
	}
	if n.ShortTag() == "!!null" {
		return "", nil
	}
	return n.Value, nil
}

func texts(n *yaml.Node) ([]string, error) {
	r := resolve(n)
	if r == nil || r.Kind == yaml.ScalarNode && r.ShortTag() == "!!null" {
		return nil, nil
	}
	if r.Kind == yaml.ScalarNode {
		return []string{r.Value}, nil
	}
	if r.Kind != yaml.SequenceNode {
		return nil, wrong(n, "a list of texts is needed here")
	}
	out := []string{}
	for _, c := range r.Content {
		if c = resolve(c); c.Kind != yaml.ScalarNode {
			return nil, wrong(c, "a text is needed here")
		}
		out = append(out, c.Value)
	}
	return out, nil
}

// checkAll reads every expression below a node.
func checkAll(n *yaml.Node, seen map[*yaml.Node]bool) error {
	if n == nil || seen[n] {
		return nil
	}
	seen[n] = true
	if n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "${{") {
		if err := Check(n.Value, false); err != nil {
			return wrong(n, "%v", err)
		}
	}
	if n.Kind == yaml.AliasNode {
		return checkAll(n.Alias, seen)
	}
	for _, c := range n.Content {
		if err := checkAll(c, seen); err != nil {
			return err
		}
	}
	return nil
}

// Read reads a workflow file and checks it.
func Read(src []byte) (*Workflow, error) {
	if len(src) > 1<<20 {
		return nil, &Problem{0, "a workflow file can have 1 MB at most"}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, yamlError(err)
	}
	if doc.Kind == 0 {
		return nil, &Problem{0, "the file is empty"}
	}
	o, err := fields(&doc, "a workflow")
	if err != nil {
		return nil, err
	}
	if err := o.only("a workflow", "name", "run-name", "on", "permissions", "env", "defaults", "concurrency", "jobs", "cache-mode"); err != nil {
		return nil, err
	}
	if err := checkAll(&doc, map[*yaml.Node]bool{}); err != nil {
		return nil, err
	}
	w := &Workflow{}
	if w.Name, err = o.text("name"); err != nil {
		return nil, err
	}
	if w.RunName, err = o.text("run-name"); err != nil {
		return nil, err
	}
	if o.m["on"] == nil {
		return nil, wrong(o.n, "the file doesn't say when to run; add \"on\"")
	}
	if err := w.on(o.m["on"]); err != nil {
		return nil, err
	}
	if w.Permissions, err = perms(o.m["permissions"]); err != nil {
		return nil, err
	}
	if w.Env, err = envOf(o.m["env"]); err != nil {
		return nil, err
	}
	if w.Defaults, err = defaults(o.m["defaults"]); err != nil {
		return nil, err
	}
	if w.Concurrency, err = concurrency(o.m["concurrency"]); err != nil {
		return nil, err
	}
	if w.CacheMode, err = cacheMode(o); err != nil {
		return nil, err
	}
	if o.m["jobs"] == nil {
		return nil, wrong(o.n, "the file has no jobs")
	}
	js, err := fields(o.m["jobs"], "jobs")
	if err != nil {
		return nil, err
	}
	if len(js.keys) == 0 {
		return nil, wrong(o.m["jobs"], "the file has no jobs")
	}
	for _, k := range js.keys {
		if !isID(k) {
			return nil, wrong(js.at[k], "%q can't be the ID of a job; use letters, digits, - and _", k)
		}
		j, err := readJob(k, js.m[k])
		if err != nil {
			return nil, err
		}
		j.Line = js.at[k].Line
		w.Jobs = append(w.Jobs, j)
	}
	return w, w.checkNeeds()
}

func yamlError(err error) error {
	s := strings.TrimPrefix(err.Error(), "yaml: ")
	p := &Problem{0, s}
	if r, ok := strings.CutPrefix(s, "line "); ok {
		if n, m, ok := strings.Cut(r, ": "); ok {
			p.Line, _ = strconv.Atoi(n)
			p.Message = m
		}
	}
	p.Message = "this isn't valid YAML: " + p.Message
	return p
}

func isID(s string) bool {
	for i := range len(s) {
		if !isWord(s[i]) && (s[i] != '-' || i == 0) || i == 0 && s[i] >= '0' && s[i] <= '9' {
			return false
		}
	}
	return s != "" && len(s) <= 100
}

func (w *Workflow) checkNeeds() error {
	by := map[string]*Job{}
	for _, j := range w.Jobs {
		by[j.ID] = j
	}
	state := map[string]int{}
	var visit func(j *Job) error
	visit = func(j *Job) error {
		switch state[j.ID] {
		case 1:
			return &Problem{j.Line, fmt.Sprintf("the job %q waits for itself", j.ID)}
		case 2:
			return nil
		}
		state[j.ID] = 1
		for _, n := range j.Needs {
			if by[n] == nil {
				return &Problem{j.Line, fmt.Sprintf("the job %q needs %q, which isn't there", j.ID, n)}
			}
			if err := visit(by[n]); err != nil {
				return err
			}
		}
		state[j.ID] = 2
		return nil
	}
	for _, j := range w.Jobs {
		if err := visit(j); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workflow) on(n *yaml.Node) error {
	r := resolve(n)
	if r.Kind != yaml.MappingNode {
		l, err := texts(n)
		if err != nil {
			return err
		}
		for _, e := range l {
			if err := w.trigger(e, nil, r); err != nil {
				return err
			}
		}
		return nil
	}
	o, err := fields(n, "on")
	if err != nil {
		return err
	}
	for _, k := range o.keys {
		if err := w.trigger(k, o.m[k], o.at[k]); err != nil {
			return err
		}
	}
	return nil
}

// Events are the names that can stand under on:.
var Events = []string{"branch_protection_rule", "check_run", "check_suite", "create", "delete", "deployment", "deployment_status", "discussion", "discussion_comment", "fork", "gollum", "image_version", "issue_comment", "issues", "label", "merge_group", "milestone", "page_build", "public", "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_target", "push", "registry_package", "release", "repository_dispatch", "schedule", "status", "watch", "workflow_call", "workflow_dispatch", "workflow_run", "project", "project_card", "project_column", "sub_issues", "issue_dependencies"}

func (w *Workflow) trigger(event string, n, key *yaml.Node) error {
	if !slices.Contains(Events, event) {
		return wrong(key, "there is no event %q", event)
	}
	t := &Trigger{Event: event}
	w.On = append(w.On, t)
	r := resolve(n)
	if r == nil || r.Kind == yaml.ScalarNode && r.ShortTag() == "!!null" {
		if event == "schedule" {
			return wrong(key, "a schedule needs a list of cron lines")
		}
		if event == "workflow_call" {
			w.Call = &CallSpec{}
		}
		return nil
	}
	if event == "schedule" {
		if r.Kind != yaml.SequenceNode {
			return wrong(n, "a schedule needs a list of cron lines")
		}
		for _, c := range r.Content {
			o, err := fields(c, "a line of a schedule")
			if err != nil {
				return err
			}
			if err := o.only("a line of a schedule", "cron", "timezone"); err != nil {
				return err
			}
			var x Cron
			x.Expr, _ = o.text("cron")
			x.Zone, _ = o.text("timezone")
			if _, err := x.Next(time.Now()); err != nil {
				return wrong(c, "%v", err)
			}
			t.Crons = append(t.Crons, x)
		}
		return nil
	}
	o, err := fields(n, event)
	if err != nil {
		return err
	}
	switch event {
	case "workflow_dispatch":
		if err := o.only(event, "inputs"); err != nil {
			return err
		}
		w.Inputs, err = inputs(o.m["inputs"])
		return err
	case "workflow_call":
		w.Call = &CallSpec{Secrets: map[string]bool{}, Outputs: map[string]string{}}
		if err := o.only(event, "inputs", "secrets", "outputs"); err != nil {
			return err
		}
		if w.Call.Inputs, err = inputs(o.m["inputs"]); err != nil {
			return err
		}
		if s := o.m["secrets"]; s != nil && !isNull(s) {
			x, err := fields(s, "secrets")
			if err != nil {
				return err
			}
			for _, k := range x.keys {
				v, _ := x.val(k)
				m, _ := v.(map[string]any)
				w.Call.Secrets[k] = m["required"] == true
			}
		}
		if s := o.m["outputs"]; s != nil && !isNull(s) {
			x, err := fields(s, "outputs")
			if err != nil {
				return err
			}
			for _, k := range x.keys {
				y, err := fields(x.m[k], "an output")
				if err != nil {
					return err
				}
				if w.Call.Outputs[k], err = y.text("value"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	allowed := []string{"types"}
	switch event {
	case "push":
		allowed = []string{"branches", "branches-ignore", "tags", "tags-ignore", "paths", "paths-ignore"}
	case "pull_request", "pull_request_target":
		allowed = append(allowed, "branches", "branches-ignore", "paths", "paths-ignore")
	case "workflow_run":
		allowed = append(allowed, "branches", "branches-ignore", "workflows")
	case "merge_group":
		allowed = append(allowed, "branches", "branches-ignore")
	case "image_version":
		allowed = append(allowed, "names", "versions")
	}
	if err := o.only(event, allowed...); err != nil {
		return err
	}
	for k, to := range map[string]*[]string{"types": &t.Types, "branches": &t.Branches, "branches-ignore": &t.NotBranches, "tags": &t.Tags, "tags-ignore": &t.NotTags, "paths": &t.Paths, "paths-ignore": &t.NotPaths, "workflows": &t.Workflows} {
		if *to, err = texts(o.m[k]); err != nil {
			return err
		}
	}
	for _, k := range []string{"branches", "tags", "paths"} {
		if o.m[k] != nil && o.m[k+"-ignore"] != nil {
			return wrong(o.at[k+"-ignore"], "%s and %s-ignore can't both be there; write !pattern under %s instead", k, k, k)
		}
	}
	if event == "workflow_run" && len(t.Workflows) == 0 {
		return wrong(key, "workflow_run needs the names of workflows")
	}
	t.hasBranches, t.hasTags, t.hasPaths = o.m["branches"] != nil || o.m["branches-ignore"] != nil, o.m["tags"] != nil || o.m["tags-ignore"] != nil, o.m["paths"] != nil || o.m["paths-ignore"] != nil
	return nil
}

// names lists what a matrix varies, in the order of the file.
func names(n *yaml.Node) []string {
	r := resolve(n)
	if r == nil || r.Kind != yaml.MappingNode {
		return nil
	}
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for i := 0; i+1 < len(r.Content); i += 2 {
		if k := r.Content[i].Value; k != "include" && k != "exclude" {
			add(k)
		}
	}
	for i := 0; i+1 < len(r.Content); i += 2 {
		if l := resolve(r.Content[i+1]); r.Content[i].Value == "include" && l.Kind == yaml.SequenceNode {
			for _, x := range l.Content {
				if x = resolve(x); x.Kind == yaml.MappingNode {
					for k := 0; k+1 < len(x.Content); k += 2 {
						add(x.Content[k].Value)
					}
				}
			}
		}
	}
	return out
}

func isNull(n *yaml.Node) bool {
	r := resolve(n)
	return r == nil || r.Kind == yaml.ScalarNode && r.ShortTag() == "!!null"
}

func inputs(n *yaml.Node) ([]Input, error) {
	if n == nil || isNull(n) {
		return nil, nil
	}
	o, err := fields(n, "inputs")
	if err != nil {
		return nil, err
	}
	var out []Input
	for _, k := range o.keys {
		i := Input{Name: k, Type: "string"}
		if !isNull(o.m[k]) {
			x, err := fields(o.m[k], "an input")
			if err != nil {
				return nil, err
			}
			if err := x.only("an input", "description", "deprecationMessage", "required", "default", "type", "options"); err != nil {
				return nil, err
			}
			i.Desc, _ = x.text("description")
			if t, _ := x.text("type"); t != "" {
				i.Type = t
			}
			if !slices.Contains([]string{"string", "boolean", "number", "choice", "environment"}, i.Type) {
				return nil, wrong(x.m["type"], "an input can't be a %q", i.Type)
			}
			r, _ := x.val("required")
			i.Required = r == true
			i.Default, _ = x.val("default")
			if i.Options, err = texts(x.m["options"]); err != nil {
				return nil, err
			}
			if i.Type == "choice" && len(i.Options) == 0 {
				return nil, wrong(o.at[k], "a choice needs options")
			}
		}
		out = append(out, i)
	}
	return out, nil
}

func perms(n *yaml.Node) (map[string]string, error) {
	if n == nil {
		return nil, nil
	}
	r := resolve(n)
	out := map[string]string{}
	if r.Kind == yaml.ScalarNode {
		switch r.Value {
		case "read-all", "write-all":
			for _, p := range AllPerms {
				if p != "id-token" || r.Value == "write-all" {
					out[p] = strings.TrimSuffix(r.Value, "-all")
				}
			}
			return out, nil
		}
		return nil, wrong(n, "permissions are read-all, write-all or an object")
	}
	o, err := fields(n, "permissions")
	if err != nil {
		return nil, err
	}
	for _, k := range o.keys {
		v, err := o.text(k)
		if err != nil {
			return nil, err
		}
		if !slices.Contains([]string{"read", "write", "none"}, v) {
			return nil, wrong(o.m[k], "a permission is read, write or none")
		}
		if slices.Contains(AllPerms, k) { // others belong to other hosts
			out[k] = v
		}
	}
	return out, nil
}

func envOf(n *yaml.Node) (any, error) {
	v, err := val(n)
	if err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		if strings.Contains(x, "${{") {
			return v, nil
		}
	case map[string]any:
		for k, y := range x {
			switch y.(type) {
			case map[string]any, []any:
				return nil, wrong(n, "the variable %s has to be a text", k)
			}
		}
		return v, nil
	}
	return nil, wrong(n, "env has to be an object")
}

func defaults(n *yaml.Node) (Defaults, error) {
	var d Defaults
	if n == nil {
		return d, nil
	}
	o, err := fields(n, "defaults")
	if err != nil || o.m["run"] == nil {
		return d, err
	}
	r, err := fields(o.m["run"], "run")
	if err != nil {
		return d, err
	}
	if d.Shell, err = r.text("shell"); err != nil {
		return d, err
	}
	d.Dir, err = r.text("working-directory")
	return d, err
}

func concurrency(n *yaml.Node) (*Concurrency, error) {
	if n == nil {
		return nil, nil
	}
	if r := resolve(n); r.Kind == yaml.ScalarNode {
		return &Concurrency{Group: r.Value}, nil
	}
	o, err := fields(n, "concurrency")
	if err != nil {
		return nil, err
	}
	if err := o.only("concurrency", "group", "cancel-in-progress", "queue"); err != nil {
		return nil, err
	}
	c := &Concurrency{}
	if c.Group, err = o.text("group"); err != nil {
		return nil, err
	}
	if c.Group == "" {
		return nil, wrong(n, "concurrency needs a group")
	}
	if c.Queue, err = o.text("queue"); err != nil {
		return nil, err
	}
	c.Cancel, err = o.val("cancel-in-progress")
	return c, err
}

func cacheMode(o *object) (string, error) {
	s, err := o.text("cache-mode")
	if err == nil && !slices.Contains([]string{"", "read", "write", "write-only", "none"}, s) {
		err = wrong(o.m["cache-mode"], "cache-mode is read, write, write-only or none")
	}
	return s, err
}

func readJob(id string, n *yaml.Node) (*Job, error) {
	o, err := fields(n, "the job "+id)
	if err != nil {
		return nil, err
	}
	if err := o.only("a job", "name", "needs", "if", "runs-on", "environment", "concurrency", "env", "defaults", "steps", "timeout-minutes", "continue-on-error", "strategy", "container", "services", "outputs", "permissions", "uses", "with", "secrets", "cache-mode", "snapshot"); err != nil {
		return nil, err
	}
	j := &Job{ID: id}
	get := func(k string, to *any) {
		if err == nil {
			*to, err = o.val(k)
		}
	}
	str := func(k string, to *string) {
		if err == nil {
			*to, err = o.text(k)
		}
	}
	str("name", &j.Name)
	str("if", &j.If)
	str("uses", &j.Uses)
	get("runs-on", &j.RunsOn)
	get("environment", &j.Environment)
	get("timeout-minutes", &j.Timeout)
	get("continue-on-error", &j.ContinueOnError)
	get("container", &j.Container)
	get("services", &j.Services)
	get("secrets", &j.Secrets)
	if err != nil {
		return nil, err
	}
	if err := Check(j.If, true); err != nil {
		return nil, wrong(o.m["if"], "%v", err)
	}
	if j.Needs, err = texts(o.m["needs"]); err != nil {
		return nil, err
	}
	if j.Env, err = envOf(o.m["env"]); err != nil {
		return nil, err
	}
	if j.Defaults, err = defaults(o.m["defaults"]); err != nil {
		return nil, err
	}
	if j.Concurrency, err = concurrency(o.m["concurrency"]); err != nil {
		return nil, err
	}
	if j.Permissions, err = perms(o.m["permissions"]); err != nil {
		return nil, err
	}
	if j.CacheMode, err = cacheMode(o); err != nil {
		return nil, err
	}
	if w, err := o.val("with"); err != nil {
		return nil, err
	} else if w != nil {
		if j.With, _ = w.(map[string]any); j.With == nil {
			return nil, wrong(o.m["with"], "with has to be an object")
		}
	}
	if x := o.m["outputs"]; x != nil && !isNull(x) {
		f, err := fields(x, "outputs")
		if err != nil {
			return nil, err
		}
		j.Outputs = map[string]string{}
		for _, k := range f.keys {
			if j.Outputs[k], err = f.text(k); err != nil {
				return nil, err
			}
		}
	}
	if x := o.m["strategy"]; x != nil && !isNull(x) {
		f, err := fields(x, "strategy")
		if err != nil {
			return nil, err
		}
		if err := f.only("strategy", "matrix", "fail-fast", "max-parallel"); err != nil {
			return nil, err
		}
		j.Strategy = &Strategy{}
		j.Strategy.Matrix, _ = f.val("matrix")
		j.Strategy.Order = names(f.m["matrix"])
		j.Strategy.FailFast, _ = f.val("fail-fast")
		j.Strategy.MaxParallel, _ = f.val("max-parallel")
	}
	if j.Uses != "" {
		if o.m["steps"] != nil || o.m["runs-on"] != nil {
			return nil, wrong(o.at["uses"], "a job that uses a workflow can't have steps or runs-on")
		}
		return j, nil
	}
	if j.RunsOn == nil {
		return nil, wrong(o.n, "the job %q doesn't say where it runs; add runs-on", id)
	}
	r := resolve(o.m["steps"])
	if r == nil || r.Kind != yaml.SequenceNode || len(r.Content) == 0 {
		return nil, wrong(o.n, "the job %q has no steps", id)
	}
	ids := map[string]bool{}
	for _, c := range r.Content {
		l, err := readStep(c, true)
		if err != nil {
			return nil, err
		}
		for _, s := range l {
			if s.ID != "" {
				if ids[strings.ToLower(s.ID)] {
					return nil, wrong(c, "two steps have the ID %q", s.ID)
				}
				ids[strings.ToLower(s.ID)] = true
			}
			j.Steps = append(j.Steps, s)
		}
	}
	return j, nil
}

// readStep reads a step. A group of parallel steps gives several.
func readStep(n *yaml.Node, top bool) ([]*Step, error) {
	o, err := fields(n, "a step")
	if err != nil {
		return nil, err
	}
	if err := o.only("a step", "id", "name", "if", "uses", "with", "run", "shell", "working-directory", "env", "continue-on-error", "timeout-minutes", "background", "wait", "wait-all", "cancel", "parallel"); err != nil {
		return nil, err
	}
	s := &Step{}
	str := func(k string, to *string) {
		if err == nil {
			*to, err = o.text(k)
		}
	}
	str("id", &s.ID)
	str("name", &s.Name)
	str("if", &s.If)
	str("uses", &s.Uses)
	str("run", &s.Run)
	str("shell", &s.Shell)
	str("working-directory", &s.Dir)
	str("cancel", &s.Cancel)
	if err != nil {
		return nil, err
	}
	if s.ID != "" && !isID(s.ID) {
		return nil, wrong(o.m["id"], "%q can't be the ID of a step", s.ID)
	}
	if err := Check(s.If, true); err != nil {
		return nil, wrong(o.m["if"], "%v", err)
	}
	if s.Env, err = envOf(o.m["env"]); err != nil {
		return nil, err
	}
	s.ContinueOnError, _ = o.val("continue-on-error")
	s.Timeout, _ = o.val("timeout-minutes")
	if w, err := o.val("with"); err != nil {
		return nil, err
	} else if w != nil {
		if s.With, _ = w.(map[string]any); s.With == nil {
			return nil, wrong(o.m["with"], "with has to be an object")
		}
	}
	b, _ := o.val("background")
	s.Background = b == true
	kinds := 0
	for _, k := range []string{"uses", "run", "wait", "wait-all", "cancel", "parallel"} {
		if o.m[k] != nil {
			kinds++
		}
	}
	if kinds != 1 {
		return nil, wrong(n, "a step has to have one of run and uses")
	}
	if !top && (s.Background || s.Uses == "" && s.Run == "") {
		return nil, wrong(n, "that can't be used here")
	}
	if s.Wait, err = texts(o.m["wait"]); err != nil {
		return nil, err
	}
	s.WaitAll = o.m["wait-all"] != nil
	if p := resolve(o.m["parallel"]); p != nil {
		if p.Kind != yaml.SequenceNode {
			return nil, wrong(p, "parallel needs a list of steps")
		}
		var out []*Step
		w := &Step{Name: "Wait for the steps above"}
		for i, c := range p.Content {
			l, err := readStep(c, false)
			if err != nil {
				return nil, err
			}
			x := l[0]
			x.Background = true
			if x.ID == "" {
				x.ID = fmt.Sprintf("__parallel_%d_%d", o.n.Line, i)
			}
			w.Wait = append(w.Wait, x.ID)
			out = append(out, x)
		}
		return append(out, w), nil
	}
	return []*Step{s}, nil
}

// Steps reads the steps of a composite action.
func Steps(n *yaml.Node) ([]*Step, error) {
	r := resolve(n)
	if r == nil || r.Kind != yaml.SequenceNode {
		return nil, wrong(n, "steps have to be a list")
	}
	var out []*Step
	for _, c := range r.Content {
		l, err := readStep(c, false)
		if err != nil {
			return nil, err
		}
		out = append(out, l...)
	}
	return out, nil
}
