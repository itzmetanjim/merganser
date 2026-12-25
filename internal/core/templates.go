package core

import (
	"embed"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed data
var dataFS embed.FS

// License is a licence that can be put into a new repository and recognised in
// existing ones.
type License struct {
	Key, Name, SPDX string
	Desc            string
	Permissions     []string
	Conditions      []string
	Limitations     []string
	Common          bool
	words           map[string]bool
}

var (
	permAll  = []string{"commercial-use", "modifications", "distribution", "private-use"}
	permPat  = []string{"commercial-use", "modifications", "distribution", "patent-use", "private-use"}
	limits   = []string{"liability", "warranty"}
	copyleft = []string{"include-copyright", "document-changes", "disclose-source", "same-license"}
)

// Licenses lists the known licences.
var Licenses = []*License{
	{Key: "mit", Name: "MIT License", SPDX: "MIT", Common: true, Desc: "Short and permissive. Others may do almost anything as long as they keep your copyright and the licence text.", Permissions: permAll, Conditions: []string{"include-copyright"}, Limitations: limits},
	{Key: "apache-2.0", Name: "Apache License 2.0", SPDX: "Apache-2.0", Common: true, Desc: "Permissive, with an explicit grant of patent rights and a duty to state changes.", Permissions: permPat, Conditions: []string{"include-copyright", "document-changes"}, Limitations: []string{"trademark-use", "liability", "warranty"}},
	{Key: "gpl-3.0", Name: "GNU General Public License v3.0", SPDX: "GPL-3.0", Common: true, Desc: "Whoever distributes the work or changes to it has to offer the source under the same licence.", Permissions: permPat, Conditions: copyleft, Limitations: limits},
	{Key: "agpl-3.0", Name: "GNU Affero General Public License v3.0", SPDX: "AGPL-3.0", Common: true, Desc: "Like the GPL, and it also covers use over a network.", Permissions: permPat, Conditions: append(slices.Clone(copyleft), "network-use-disclose"), Limitations: limits},
	{Key: "lgpl-3.0", Name: "GNU Lesser General Public License v3.0", SPDX: "LGPL-3.0", Desc: "Changes to the library stay under this licence, programs that use it don't have to.", Permissions: permPat, Conditions: copyleft, Limitations: limits},
	{Key: "mpl-2.0", Name: "Mozilla Public License 2.0", SPDX: "MPL-2.0", Common: true, Desc: "Changes to its files stay open, and they can be combined with closed ones.", Permissions: permPat, Conditions: []string{"disclose-source", "include-copyright", "same-license--file"}, Limitations: []string{"liability", "trademark-use", "warranty"}},
	{Key: "bsd-3-clause", Name: `BSD 3-Clause "New" or "Revised" License`, SPDX: "BSD-3-Clause", Common: true, Desc: "Permissive, and nobody may use your name to promote what they make from it.", Permissions: permAll, Conditions: []string{"include-copyright"}, Limitations: limits},
	{Key: "bsd-2-clause", Name: `BSD 2-Clause "Simplified" License`, SPDX: "BSD-2-Clause", Common: true, Desc: "Permissive. Copyright and licence text have to be kept.", Permissions: permAll, Conditions: []string{"include-copyright"}, Limitations: limits},
	{Key: "isc", Name: "ISC License", SPDX: "ISC", Desc: "Permissive and even shorter than MIT.", Permissions: permAll, Conditions: []string{"include-copyright"}, Limitations: limits},
	{Key: "0bsd", Name: "BSD Zero Clause License", SPDX: "0BSD", Desc: "Permissive without any condition.", Permissions: permAll, Conditions: []string{}, Limitations: limits},
	{Key: "bsl-1.0", Name: "Boost Software License 1.0", SPDX: "BSL-1.0", Common: true, Desc: "Permissive, and compiled programs don't have to carry the licence.", Permissions: permAll, Conditions: []string{"include-copyright--source"}, Limitations: limits},
	{Key: "cc0-1.0", Name: "Creative Commons Zero v1.0 Universal", SPDX: "CC0-1.0", Common: true, Desc: "Gives up all rights, as far as the law allows.", Permissions: permAll, Conditions: []string{}, Limitations: []string{"liability", "trademark-use", "patent-use", "warranty"}},
	{Key: "unlicense", Name: "The Unlicense", SPDX: "Unlicense", Common: true, Desc: "Puts the work into the public domain.", Permissions: permAll, Conditions: []string{}, Limitations: limits},
	{Key: "gpl-2.0", Name: "GNU General Public License v2.0", SPDX: "GPL-2.0", Common: true, Desc: "The older GPL, as used by the Linux kernel.", Permissions: permAll, Conditions: copyleft, Limitations: limits},
	{Key: "lgpl-2.1", Name: "GNU Lesser General Public License v2.1", SPDX: "LGPL-2.1", Common: true, Desc: "The older LGPL.", Permissions: permAll, Conditions: copyleft, Limitations: limits},
}

// LicenseByKey finds a licence by its key or SPDX name.
func LicenseByKey(k string) *License {
	for _, l := range Licenses {
		if strings.EqualFold(l.Key, k) || strings.EqualFold(l.SPDX, k) {
			return l
		}
	}
	return nil
}

// Text is the licence with placeholders.
func (l *License) Text() string {
	b, _ := dataFS.ReadFile("data/licenses/" + l.Key + ".txt")
	return string(b)
}

// Fill puts a year and a name into the text.
func (l *License) Fill(name string) string {
	return strings.NewReplacer("<year>", strconv.Itoa(time.Now().Year()), "<copyright holders>", name, "[yyyy]", strconv.Itoa(time.Now().Year()), "[name of copyright owner]", name).Replace(l.Text())
}

var reWord = regexp.MustCompile(`[a-z]{3,}`)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	w := reWord.FindAllString(strings.ToLower(s), -1)
	for i := 0; i+2 < len(w); i++ {
		m[w[i]+" "+w[i+1]+" "+w[i+2]] = true
	}
	return m
}

func init() {
	for _, l := range Licenses {
		l.words = wordSet(l.Text())
	}
}

// DetectLicense recognises a licence text. The key is "other" for a file that
// holds some other licence.
func DetectLicense(text string) string {
	have := wordSet(text)
	best, score := "other", 0.0
	for _, l := range Licenses {
		n := 0
		for w := range l.words {
			if have[w] {
				n++
			}
		}
		// How much of either text is in the other.
		s := 2 * float64(n) / float64(len(l.words)+len(have)+1)
		if s > score {
			best, score = l.Key, s
		}
	}
	if score < 0.85 {
		return "other"
	}
	return best
}

// GitignoreNames lists the ignore templates.
func GitignoreNames() []string {
	es, _ := dataFS.ReadDir("data/gitignore")
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// GitignoreTemplate gives an ignore template, or nothing.
func GitignoreTemplate(name string) string {
	for _, n := range GitignoreNames() {
		if strings.EqualFold(n, name) {
			b, _ := dataFS.ReadFile(path.Join("data/gitignore", n))
			return string(b)
		}
	}
	return ""
}
