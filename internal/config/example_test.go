package config

import (
	"reflect"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestExample(t *testing.T) {
	c := &Config{}
	md, err := toml.Decode(Example, c)
	if err != nil {
		t.Fatal(err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		t.Fatalf("unknown settings %v", u)
	}
	d := Default()
	a, b := reflect.ValueOf(*c), reflect.ValueOf(*d)
	for i := 0; i < a.NumField(); i++ {
		f := a.Type().Field(i)
		if !f.IsExported() || f.Name == "OIDC" {
			continue
		}
		for j := 0; j < a.Field(i).NumField(); j++ {
			x, y := a.Field(i).Field(j), b.Field(i).Field(j)
			name := f.Name + "." + f.Type.Field(j).Name
			if name == "AI.Agents" {
				continue // only shown in a comment
			}
			if !md.IsDefined(f.Tag.Get("toml"), f.Type.Field(j).Tag.Get("toml")) {
				t.Errorf("%s is missing", name)
			}
			if x.Kind() == reflect.Slice && x.Len() == 0 && y.Len() == 0 {
				continue
			}
			if !reflect.DeepEqual(x.Interface(), y.Interface()) {
				t.Errorf("%s: example says %v, default is %v", name, x, y)
			}
		}
	}
}
