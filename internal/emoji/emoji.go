// Package emoji knows the :short_names: that people write in comments. The
// list was taken from goldmark-emoji (MIT licence).
package emoji

import (
	_ "embed"
	"slices"
	"strings"
)

//go:embed list.txt
var text string

var (
	byName = map[string]string{}
	names  []string
)

func init() {
	for _, l := range strings.Split(text, "\n") {
		if n, c, ok := strings.Cut(l, " "); ok {
			byName[n] = c
			names = append(names, n)
		}
	}
	slices.Sort(names)
}

// Names lists the short names in order.
func Names() []string { return names }

// Get gives the character for a short name, or nothing.
func Get(name string) string { return byName[name] }
