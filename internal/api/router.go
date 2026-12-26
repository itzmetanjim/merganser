// Package api serves the REST API under /api/v3. Paths, parameters and
// answers follow the API that existing clients are written for.
package api

import "github.com/itzmetanjim/merganser/internal/core"

// Handler answers one operation.
type Handler func(c *Ctx) error

// Routes lists what is served, as "GET /path".
func (a *API) Routes() []string { return a.root.All() }

func (a *API) handle(method, pattern string, h Handler) { a.root.Add(method, pattern, h) }

// Handle registers an operation of a component.
func (a *API) Handle(method, pattern string, h Handler) { a.handle(method, pattern, h) }

// OnRepo registers an operation of a component below /repos/{owner}/{repo}.
func (a *API) OnRepo(method, pattern string, need core.Level, perm string, h func(c *Ctx, r *core.Repo) error) {
	a.repo(method, pattern, need, perm, h)
}
