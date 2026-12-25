package core

import (
	"fmt"
	"testing"
)

func TestFindRefs(t *testing.T) {
	for in, want := range map[string]string{
		"Fixes #12":                      "[{  12 true}]",
		"closes: #3, see #4":             "[{  3 true} {  4 false}]",
		"resolved ada/tool#7":            "[{ada tool 7 true}]",
		"see `#5` and ```\n#6\n```":      "[]",
		"color#123 and a#1":              "[]",
		"(#9)":                           "[{  9 false}]",
		"fix https://x.test/a/b/pull/8.": "[{a b 8 true}]",
		"GH-44":                          "[{  44 false}]",
		"prefixes #1":                    "[{  1 false}]",
		"#1 #1 fixes #1":                 "[{  1 true}]",
	} {
		if got := fmt.Sprint(FindRefs(in)); got != want {
			t.Errorf("%q gave %s, want %s", in, got, want)
		}
	}
}

func TestFindMentions(t *testing.T) {
	got := fmt.Sprint(FindMentions("Hi @Ada and @org/core-team, mail me@example.org or `@code`\n> @quoted\n@ada again, @ci[bot]"))
	if got != "[ada org/core-team ci[bot]]" {
		t.Error(got)
	}
}
