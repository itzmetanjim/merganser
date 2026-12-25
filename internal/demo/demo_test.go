package demo

import (
	"context"
	"testing"

	"github.com/itzmetanjim/merganser/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestFill(t *testing.T) {
	s := testkit.Service(t)
	if _, err := Fill(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := Fill(context.Background(), s); err == nil {
		t.Error("filled an instance twice")
	}
}
