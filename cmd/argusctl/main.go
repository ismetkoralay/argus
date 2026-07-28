// Command argusctl is a small operator CLI for internal/history: read-only
// aggregate stats (findings count and up/down feedback rate by category),
// the false-positive metric from PRD.md §7. It connects directly to
// Postgres via DATABASE_URL and is not part of the deployed service image
// — run it locally, or via `docker compose exec`/`kubectl exec` wherever
// DATABASE_URL is reachable.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/ismetkoralay/argus/internal/history"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "stats" {
		fmt.Fprintln(os.Stderr, "usage: argusctl stats")
		os.Exit(1)
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is not set")
		os.Exit(1)
	}

	ctx := context.Background()
	store, err := history.New(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect to database: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = store.Close() }()

	stats, err := store.CategoryStats(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch stats: %v\n", err)
		os.Exit(1)
	}

	printStats(os.Stdout, stats)
}

// printStats renders category stats as a fixed-width table. Kept separate
// from main so the formatting logic is testable without a database.
func printStats(w io.Writer, stats []history.CategoryStat) {
	if len(stats) == 0 {
		_, _ = fmt.Fprintln(w, "no findings recorded yet")
		return
	}

	_, _ = fmt.Fprintf(w, "%-16s %8s %6s %6s %8s\n", "CATEGORY", "FINDINGS", "UP", "DOWN", "UP RATE")
	for _, s := range stats {
		rate := "n/a"
		if total := s.Up + s.Down; total > 0 {
			rate = fmt.Sprintf("%.0f%%", float64(s.Up)/float64(total)*100)
		}
		_, _ = fmt.Fprintf(w, "%-16s %8d %6d %6d %8s\n", s.Category, s.FindingsCount, s.Up, s.Down, rate)
	}
}
