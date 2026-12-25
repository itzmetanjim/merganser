package oid

import "testing"

func TestKnownIDs(t *testing.T) {
	if got := SHA1.EmptyTree(); got != "4b825dc642cb6eb9a060e54bf8d69288fbee4904" {
		t.Error(got)
	}
	if got := SHA256.EmptyTree(); got != "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321" {
		t.Error(got)
	}
	for _, f := range Formats {
		if !f.Valid(f.Zero()) || !IsZero(f.Zero()) || !IsFull(f.EmptyTree()) || IsZero(f.EmptyTree()) {
			t.Error(f)
		}
	}
	if SHA1.Valid(SHA256.Zero()) || IsFull("abc") || !IsAbbrev("abcd") || IsAbbrev("xyzw") {
		t.Error("lengths")
	}
}
