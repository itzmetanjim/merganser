package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// AI lets repositories ask an existing coding agent for a review. It is off
// unless somebody turns it on, and Enabled switches all of it.
type AI struct {
	Enabled bool    `toml:"enabled"`
	Minutes int     `toml:"minutes"` // how long an agent may take
	AtOnce  int     `toml:"at_once"`
	PerDay  int     `toml:"runs_per_day"`   // for each repository
	DiffKB  int     `toml:"diff_kilobytes"` // bigger changes aren't sent
	CodeMB  int     `toml:"code_megabytes"` // bigger repositories give the agent only the diff
	Agents  []Agent `toml:"agents,omitempty"`
}

// Agent is a coding agent that is installed here or in a container image.
type Agent struct {
	ID   string `toml:"id"`
	Name string `toml:"name"`
	// Uses names an agent whose command line is known: claude, codex, gemini
	// or opencode. Others need Command.
	Uses    string   `toml:"uses"`
	Command []string `toml:"command"` // reads the task from its input, or in place of {task}, and prints its answer
	Args    []string `toml:"args"`    // added to the command, to pick a model for example
	// Image is a container image with the agent in it. OnServer runs the agent
	// on this machine instead, where it can read what the server can read.
	Image    string            `toml:"image"`
	OnServer bool              `toml:"on_server"`
	Network  string            `toml:"network"`  // container network, to limit what the agent reaches
	Env      map[string]string `toml:"env"`      // the only variables that it gets
	SendsTo  string            `toml:"sends_to"` // who gets to see the code, in words that people understand
}

// Known has the command lines of agents, set to read and answer only.
var Known = map[string][]string{
	"claude":   {"claude", "--print", "--bare", "--restricted", "--strict-mcp-config", "--no-session-persistence", "--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob"},
	"codex":    {"codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--color", "never", "-"},
	"gemini":   {"gemini", "--approval-mode", "plan", "--skip-trust", "--extensions", "none", "--prompt", "Do what the text above asks for."},
	"opencode": {"opencode", "run", "--pure", "--agent", "plan", "{task}"},
}

var reAgent = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func (a *AI) check() error {
	if !a.Enabled {
		return nil
	}
	if len(a.Agents) == 0 {
		return errors.New("ai.enabled is on, but no [[ai.agents]] is set up")
	}
	seen := map[string]bool{}
	for i := range a.Agents {
		g := &a.Agents[i]
		if !reAgent.MatchString(g.ID) || g.ID == "ci" || seen[g.ID] {
			return fmt.Errorf("ai.agents: id has to be a short name of its own in lower case, not %q", g.ID)
		}
		seen[g.ID] = true
		if g.Name == "" {
			g.Name = g.ID
		}
		if len(g.Command) == 0 {
			k, ok := Known[g.Uses]
			if !ok {
				return fmt.Errorf("ai.agents %s: set uses to claude, codex, gemini or opencode, or give a command", g.ID)
			}
			g.Command = slices.Clone(k)
			if i := slices.Index(g.Command, "read-only"); i >= 0 && !g.OnServer {
				// Codex can't build its own sandbox inside of a container that
				// has no rights to spare, and then it can't read files either.
				// The container is the sandbox there.
				g.Command[i] = "danger-full-access"
			}
		}
		if (g.Image == "") != g.OnServer {
			return fmt.Errorf("ai.agents %s: give an image to run it in a container, or set on_server and read the warning in docs/ai.md", g.ID)
		}
		if g.SendsTo == "" {
			return fmt.Errorf("ai.agents %s: sends_to has to say who gets the code, because people are shown it before they turn it on", g.ID)
		}
	}
	return nil
}
