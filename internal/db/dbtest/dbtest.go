// Package dbtest gives tests a database.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"

	"github.com/itzmetanjim/merganser/internal/db"
)

// URL gives a test an empty PostgreSQL schema of its own when
// FORGE_TEST_POSTGRES names a server, and nothing otherwise.
func URL(t interface {
	Fatal(...any)
	Cleanup(func())
}) string {
	u := os.Getenv("FORGE_TEST_POSTGRES")
	if u == "" {
		return ""
	}
	d, err := db.Open(u)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	rand.Read(b)
	name := "t" + hex.EncodeToString(b)
	if _, err := d.Exec(context.Background(), "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE"); d.Close() })
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "search_path=" + name
}
