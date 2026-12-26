package flow

import (
	"fmt"
	"slices"
	"strings"
)

// Inputs checks what was given and adds what is left out.
func Inputs(want []Input, have map[string]any, strict bool) (map[string]any, error) {
	out := map[string]any{}
	for _, i := range want {
		v, ok := Get(have, i.Name)
		if !ok || v == nil || v == "" && i.Type != "string" {
			if i.Required && i.Default == nil && strict {
				return nil, fmt.Errorf("Required input '%s' not provided", i.Name)
			}
			v = i.Default
		}
		switch i.Type {
		case "boolean":
			v = v == true || strings.EqualFold(Text(v), "true")
		case "number":
			v = Number(v)
			if v != v {
				return nil, fmt.Errorf("The input '%s' has to be a number", i.Name)
			}
		case "choice":
			v = Text(v)
			if v == "" && len(i.Options) > 0 {
				v = i.Options[0]
			}
			if !slices.Contains(i.Options, v.(string)) {
				return nil, fmt.Errorf("Provided value '%s' for input '%s' not in the list of allowed values", v, i.Name)
			}
		default:
			v = Text(v)
		}
		out[i.Name] = v
	}
	if strict {
		for k := range have {
			if _, ok := Get(out, k); !ok {
				return nil, fmt.Errorf("Unexpected inputs provided: [%q]", k)
			}
		}
	}
	return out, nil
}
