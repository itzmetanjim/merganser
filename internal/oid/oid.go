// Package oid holds the only knowledge of git object ID lengths in the code
// base. An object ID is an opaque lower-case hex string. Which hash made it is
// a property of the repository, so nothing else may look at its length.
package oid

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"strings"
)

// Format is a git object format.
type Format string

const (
	SHA1   Format = "sha1"
	SHA256 Format = "sha256"
)

// Formats lists every supported format.
var Formats = []Format{SHA1, SHA256}

// ParseFormat checks a format name. The empty string gives def.
func ParseFormat(s string, def Format) (Format, error) {
	switch Format(strings.ToLower(s)) {
	case "":
		return def, nil
	case SHA1:
		return SHA1, nil
	case SHA256:
		return SHA256, nil
	}
	return "", fmt.Errorf("unknown object format %q", s)
}

// HexLen is the number of hex digits in a full ID.
func (f Format) HexLen() int {
	if f == SHA256 {
		return sha256.Size * 2
	}
	return sha1.Size * 2
}

// New returns the hash function of the format.
func (f Format) New() hash.Hash {
	if f == SHA256 {
		return sha256.New()
	}
	return sha1.New()
}

// Zero is the all-zero ID, which git uses for "no object".
func (f Format) Zero() string { return strings.Repeat("0", f.HexLen()) }

// Hash gives the ID that git would give an object.
func (f Format) Hash(kind string, body []byte) string {
	h := f.New()
	fmt.Fprintf(h, "%s %d\x00", kind, len(body))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// EmptyTree is the ID of the tree with no entries.
func (f Format) EmptyTree() string { return f.Hash("tree", nil) }

// SignatureHeader is the commit header that carries a signature over the
// commit as written in this format.
func (f Format) SignatureHeader() string {
	if f == SHA256 {
		return "gpgsig-sha256"
	}
	return "gpgsig"
}

// Valid reports whether s is a full ID in this format.
func (f Format) Valid(s string) bool { return len(s) == f.HexLen() && IsHex(s) }

// IsFull reports whether s is a full ID in any supported format.
func IsFull(s string) bool {
	for _, f := range Formats {
		if f.Valid(s) {
			return true
		}
	}
	return false
}

// IsZero reports whether s stands for "no object".
func IsZero(s string) bool { return s == "" || strings.Trim(s, "0") == "" }

// IsAbbrev reports whether s could be a shortened or full ID.
func IsAbbrev(s string) bool {
	return len(s) >= 4 && len(s) <= SHA256.HexLen() && IsHex(s)
}

// IsHex reports whether s has only lower-case hex digits.
func IsHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return s != ""
}

// Short is the form shown to people. Links always carry the full ID.
func Short(s string) string {
	if len(s) > 7 && IsHex(s) {
		return s[:7]
	}
	return s
}
