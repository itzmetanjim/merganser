package core

import (
	"context"

	"github.com/itzmetanjim/merganser/internal/db"
)

// Migrate brings an empty database up to the current schema. It exists for
// merganser db copy, which needs to set up the other side before it copies
// the records over.
func Migrate(ctx context.Context, d *db.DB) error {
	return d.Migrate(ctx, schema)
}
