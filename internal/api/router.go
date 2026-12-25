// Package api serves the REST API under /api/v3. Paths, parameters and
// answers follow the API that existing clients are written for.
package api

// Handler answers one operation.
type Handler func(c *Ctx) error

// Routes lists what is served, as "GET /path".
func (a *API) Routes() []string { return a.root.All() }

func (a *API) handle(method, pattern string, h Handler) { a.root.Add(method, pattern, h) }
