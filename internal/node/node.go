// Package node makes the global IDs that REST and GraphQL share.
package node

import (
	"encoding/base64"
	"strconv"
	"strings"
)

// ID gives the global ID of a record.
func ID(kind string, id int64) string {
	return kind + "_" + base64.RawURLEncoding.EncodeToString([]byte("f"+strconv.FormatInt(id, 10)))
}

// Of gives the global ID of something named by text, such as a commit.
func Of(kind string, parts ...string) string {
	return kind + "_" + base64.RawURLEncoding.EncodeToString([]byte("f"+strings.Join(parts, ":")))
}

// Parse splits a global ID into its kind and what it names.
func Parse(s string) (kind, name string, ok bool) {
	i := strings.LastIndex(s, "_")
	// The encoded part can hold underscores itself, but it always starts
	// with Zg, Zj or similar for the letter f.
	if j := strings.Index(s, "_"); j > 0 {
		i = j
	}
	if i <= 0 {
		return "", "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(s[i+1:])
	if err != nil || len(b) < 2 || b[0] != 'f' {
		return "", "", false
	}
	return s[:i], string(b[1:]), true
}

// Int parses an ID of one of the given kinds.
func Int(s string, kinds ...string) (int64, bool) {
	k, v, ok := Parse(s)
	if !ok {
		return 0, false
	}
	for _, x := range kinds {
		if x == k {
			n, err := strconv.ParseInt(v, 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}
