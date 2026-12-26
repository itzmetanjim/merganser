package supply

import (
	"math"
	"strings"
)

// cvss works out the base score of a vector of version 3, by the formula of
// the specification. Version 4 has a table instead, and most databases give the
// severity in words with it.
func cvss(s string) (float64, bool) {
	if !strings.HasPrefix(s, "CVSS:3") {
		return 0, false
	}
	m := map[string]string{}
	for _, p := range strings.Split(s, "/")[1:] {
		k, v, _ := strings.Cut(p, ":")
		m[k] = v
	}
	pick := func(k string, v map[string]float64) float64 { return v[m[k]] }
	changed := m["S"] == "C"
	cia := map[string]float64{"H": .56, "L": .22, "N": 0}
	iss := 1 - (1-pick("C", cia))*(1-pick("I", cia))*(1-pick("A", cia))
	impact := 6.42 * iss
	pr := map[string]float64{"N": .85, "L": .62, "H": .27}
	if changed {
		impact = 7.52*(iss-.029) - 3.25*math.Pow(iss-.02, 15)
		pr = map[string]float64{"N": .85, "L": .68, "H": .5}
	}
	ease := 8.22 * pick("AV", map[string]float64{"N": .85, "A": .62, "L": .55, "P": .2}) * pick("AC", map[string]float64{"L": .77, "H": .44}) * pick("PR", pr) * pick("UI", map[string]float64{"N": .85, "R": .62})
	if ease == 0 {
		return 0, false
	}
	if impact <= 0 {
		return 0, true
	}
	n := impact + ease
	if changed {
		n *= 1.08
	}
	// Round up to one digit, the way that the specification does it.
	i := int(math.Round(min(n, 10) * 100000))
	if i%10000 == 0 {
		return float64(i) / 100000, true
	}
	return float64(i/10000+1) / 10, true
}
