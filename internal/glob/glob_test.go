package glob

import "testing"

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		p, s string
		want bool
	}{
		{"release/*", "release/1", true}, {"release/*", "release/1/2", false}, {"release/**", "release/1/2", true},
		{"**/x.go", "x.go", true}, {"**/x.go", "a/b/x.go", true}, {"v[0-9]*", "v12", true}, {"v[!0-9]", "v1", false},
		{"{a,b}/c", "b/c", true}, {"a.b", "axb", false}, {"[", "[", true}, {"a[z-a]", "a", false}, {"*", "main", true}, {"*", "a/b", false},
	} {
		if Match(c.p, c.s) != c.want {
			t.Errorf("Match(%q, %q) should be %v", c.p, c.s, c.want)
		}
	}
	for _, c := range []struct {
		p, s string
		want bool
	}{
		{"*.js", "a/b.js", true}, {"/build/", "build/x/y", true}, {"/build/", "a/build/x", false}, {"docs/*", "docs/a.md", true}, {"docs/*", "docs/a/b.md", false},
		{"apps/", "x/apps/y", true}, {"/docs/", "docs", false}, {"**/logs", "a/logs/x", true}, {"*", "a/b", true}, {"/a/b.c", "a/b.c", true},
	} {
		if Path(c.p, c.s) != c.want {
			t.Errorf("Path(%q, %q) should be %v", c.p, c.s, c.want)
		}
	}
}
