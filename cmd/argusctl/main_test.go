package main

import (
	"strings"
	"testing"

	"github.com/ismetkoralay/argus/internal/history"
)

func TestPrintStats_NoFindings(t *testing.T) {
	var b strings.Builder
	printStats(&b, nil)

	if !strings.Contains(b.String(), "no findings recorded yet") {
		t.Fatalf("got %q, want a message about no findings", b.String())
	}
}

func TestPrintStats_ComputesUpRate(t *testing.T) {
	var b strings.Builder
	printStats(&b, []history.CategoryStat{
		{Category: "bug", FindingsCount: 4, Up: 3, Down: 1},
		{Category: "style", FindingsCount: 2, Up: 0, Down: 0},
	})

	out := b.String()
	if !strings.Contains(out, "bug") || !strings.Contains(out, "75%") {
		t.Fatalf("got %q, want a bug row with a 75%% up rate (3 of 4)", out)
	}
	if !strings.Contains(out, "style") || !strings.Contains(out, "n/a") {
		t.Fatalf("got %q, want a style row with n/a rate (no feedback yet)", out)
	}
}
