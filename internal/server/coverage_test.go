package server

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
)

// TestCoverage counts how much of a published description of the API is served.
// FORGE_OPENAPI names the file. The table is for docs/feature-map.md, and
// FORGE_MISSING=1 lists what isn't there.
func TestCoverage(t *testing.T) {
	b, err := os.ReadFile(os.Getenv("FORGE_OPENAPI"))
	if err != nil {
		t.Skip("FORGE_OPENAPI names no file")
	}
	var d struct {
		Paths map[string]map[string]struct{ Tags []string }
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	f := plant(t, func(c *config.Config) { open(c); c.Pages.Listen = "127.0.0.1:0" })
	hole := regexp.MustCompile(`\{[^}]*\}`)
	have := map[string]bool{}
	for _, r := range f.x.API.Routes() {
		have[hole.ReplaceAllString(r, "{}")] = true
	}
	all, got, missing := map[string]int{}, map[string]int{}, map[string][]string{}
	n, sum := 0, 0
	for p, ms := range d.Paths {
		for m, o := range ms {
			// The key for sealing secrets is found under the name of a secret.
			if !slices.Contains([]string{"get", "post", "put", "patch", "delete"}, m) {
				continue
			}
			k := o.Tags[0]
			all[k]++
			sum++
			if op := strings.ToUpper(m) + " " + p; have[hole.ReplaceAllString(strings.Replace(op, "secrets/public-key", "secrets/{name}", 1), "{}")] {
				got[k]++
				n++
			} else {
				missing[k] = append(missing[k], op)
			}
		}
	}
	var ks []string
	for k := range all {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	fmt.Printf("%d of %d\n", n, sum)
	for _, k := range ks {
		fmt.Printf("| %s | %d of %d |\n", k, got[k], all[k])
		if os.Getenv("FORGE_MISSING") != "" {
			sort.Strings(missing[k])
			for _, x := range missing[k] {
				fmt.Println("   ", x)
			}
		}
	}
}
