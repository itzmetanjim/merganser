package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every icon that a page or a menu names has to exist, as a missing one leaves
// a hole that nobody notices.
func TestIcons(t *testing.T) {
	b, err := os.ReadFile("assets/vendor/icons.svg")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?:\bicon |"Icon" |Icon: +)"([a-z0-9-]+)"`)
	err = filepath.WalkDir("..", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".html") && !strings.HasSuffix(p, ".go") {
			return err
		}
		s, err := os.ReadFile(p)
		for _, m := range re.FindAllSubmatch(s, -1) {
			if !strings.Contains(string(b), `id="`+string(m[1])+`"`) {
				t.Errorf("%s uses the icon %s, which doesn't exist", p, m[1])
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
