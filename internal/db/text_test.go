package db_test

import (
	"context"
	"testing"

	"github.com/itzmetanjim/merganser/internal/db"
	"github.com/itzmetanjim/merganser/internal/db/dbtest"
)

func TestOddText(t *testing.T) {
	u := dbtest.URL(t)
	if u == "" {
		u = "sqlite:" + t.TempDir() + "/x.db"
	}
	d, err := db.Open(u)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := context.Background()
	if _, err := d.Exec(ctx, "CREATE TABLE odd (s TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a\x00b", "caf\xe9"} {
		if _, err := d.Exec(ctx, "INSERT INTO odd (s) VALUES (?)", s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
		if !d.Has(ctx, "SELECT 1 FROM odd WHERE s=?", s) {
			t.Errorf("%q isn't found again", s)
		}
	}
}
