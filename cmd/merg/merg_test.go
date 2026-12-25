package main

import (
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"
)

func TestFieldsOfARequest(t *testing.T) {
	for _, x := range []struct {
		in   [][2]any
		want string
	}{
		{[][2]any{{"a", "1"}, {"b", true}}, `{"a":"1","b":true}`},
		{[][2]any{{"labels[]", "bug"}, {"labels[]", "sea"}}, `{"labels":["bug","sea"]}`},
		{[][2]any{{"labels[]", nil}}, `{"labels":[]}`},
		{[][2]any{{"a[b][c]", "x"}, {"a[b][d]", "y"}}, `{"a":{"b":{"c":"x","d":"y"}}}`},
		{[][2]any{{"p[][name]", "x"}, {"p[][value]", "1"}, {"p[][name]", "y"}}, `{"p":[{"name":"x","value":"1"},{"name":"y"}]}`},
	} {
		m := M{}
		for _, f := range x.in {
			if err := put(m, f[0].(string), f[1]); err != nil {
				t.Fatal(err)
			}
		}
		if b, _ := json.Marshal(m); string(b) != x.want {
			t.Errorf("%v gave %s, not %s", x.in, b, x.want)
		}
	}
	if put(M{"a": "x"}, "a[b]", "y") == nil {
		t.Error("a text was used as an object")
	}
}

func TestDotenv(t *testing.T) {
	got := dotenv("# note\nA=1\nexport B=\"two\\nlines\"\nC='as \\n is'\n\nD = x y \n")
	want := [][2]string{{"A", "1"}, {"B", "two\nlines"}, {"C", `as \n is`}, {"D", "x y"}}
	if len(got) != len(want) {
		t.Fatalf("%q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%q is not %q", got[i], want[i])
		}
	}
}

func TestArgumentsFromTheUseLine(t *testing.T) {
	for use, n := range map[string][2]int{"list": {0, 0}, "view [<number> | <url> | <branch>]": {0, 1}, "edit <id> [<filename>]": {1, 2}, "create [<files>...]": {0, 9}} {
		c := cmd(use, "", func(*cobra.Command, []string) error { return nil })
		for i := range 10 {
			ok := c.Args(c, make([]string, i)) == nil
			if want := i >= n[0] && i <= n[1]; ok != want {
				t.Errorf("%q with %d arguments: %v", use, i, ok)
			}
		}
	}
}
