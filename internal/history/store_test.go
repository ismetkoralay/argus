package history

import (
	"context"
	"os"
	"testing"

	"github.com/ismetkoralay/argus/internal/review"
)

// newTestStore skips the calling test unless TEST_DATABASE_URL is set,
// which keeps `go test ./...` (and `make test`) green with no Postgres
// running — the same property the no-DB path relies on in production. CI's
// test job sets TEST_DATABASE_URL against a real Postgres service container
// so these tests actually run there.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping internal/history integration tests")
	}

	ctx := context.Background()
	store, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.db.ExecContext(ctx, "TRUNCATE reviews, findings RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("truncate tables: %v", err)
	}
	return store
}

func TestNew_MigratesAndIsIdempotent(t *testing.T) {
	store := newTestStore(t)

	// newTestStore already ran New once; running it again against the same
	// database must be a no-op, not an error, since main.go calls New on
	// every process startup.
	second, err := New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatalf("second New call: %v", err)
	}
	defer func() { _ = second.Close() }()
	_ = store
}

func TestStore_SaveReview_PersistsReviewAndFindings(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	rec := review.Record{
		Repo: "octo-org/octo-repo", PRNumber: 7, HeadSHA: "deadbeef",
		FindingsCount: 2, LatencyMS: 1234,
	}
	findings := []review.Finding{
		{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "bug in a.go"},
		{File: "b.go", Line: 5, Severity: "warning", Category: "style", Message: "style nit"},
	}

	if err := store.SaveReview(ctx, rec, findings); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	var reviewID int64
	var gotFindingsCount int
	var gotLatencyMS int64
	row := store.db.QueryRowContext(ctx, `SELECT id, findings_count, latency_ms FROM reviews WHERE repo = $1 AND pr_number = $2`, rec.Repo, rec.PRNumber)
	if err := row.Scan(&reviewID, &gotFindingsCount, &gotLatencyMS); err != nil {
		t.Fatalf("query review: %v", err)
	}
	if gotFindingsCount != 2 || gotLatencyMS != 1234 {
		t.Fatalf("got findings_count=%d latency_ms=%d, want 2/1234", gotFindingsCount, gotLatencyMS)
	}

	var findingCount int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM findings WHERE review_id = $1`, reviewID).Scan(&findingCount); err != nil {
		t.Fatalf("query findings: %v", err)
	}
	if findingCount != 2 {
		t.Fatalf("got %d findings rows, want 2", findingCount)
	}
}

func TestStore_SaveReview_ZeroFindingsPersistsReviewOnly(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	rec := review.Record{Repo: "octo-org/octo-repo", PRNumber: 9, HeadSHA: "cafebabe", FindingsCount: 0}
	if err := store.SaveReview(ctx, rec, nil); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	var reviewID int64
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM reviews WHERE repo = $1 AND pr_number = $2`, rec.Repo, rec.PRNumber).Scan(&reviewID); err != nil {
		t.Fatalf("query review: %v", err)
	}

	var findingCount int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM findings WHERE review_id = $1`, reviewID).Scan(&findingCount); err != nil {
		t.Fatalf("query findings: %v", err)
	}
	if findingCount != 0 {
		t.Fatalf("got %d findings rows, want 0", findingCount)
	}
}

func TestStore_SaveReview_PersistsFindingHash(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	f := review.Finding{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "bug in a.go"}
	rec := review.Record{Repo: "octo-org/octo-repo", PRNumber: 11, HeadSHA: "deadbeef", FindingsCount: 1}
	if err := store.SaveReview(ctx, rec, []review.Finding{f}); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	var gotHash string
	err := store.db.QueryRowContext(ctx, `
		SELECT f.finding_hash FROM findings f JOIN reviews r ON r.id = f.review_id
		WHERE r.repo = $1 AND r.pr_number = $2`, rec.Repo, rec.PRNumber).Scan(&gotHash)
	if err != nil {
		t.Fatalf("query finding_hash: %v", err)
	}
	if gotHash != review.FindingID(f) {
		t.Fatalf("got finding_hash %q, want %q", gotHash, review.FindingID(f))
	}
}

func TestStore_RecordFeedback_UpdatesTheMatchingFinding(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	f := review.Finding{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "bug in a.go"}
	rec := review.Record{Repo: "octo-org/octo-repo", PRNumber: 21, HeadSHA: "deadbeef", FindingsCount: 1}
	if err := store.SaveReview(ctx, rec, []review.Finding{f}); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	if err := store.RecordFeedback(ctx, rec.Repo, rec.PRNumber, review.FindingID(f), "up"); err != nil {
		t.Fatalf("RecordFeedback: %v", err)
	}

	var gotFeedback string
	err := store.db.QueryRowContext(ctx, `
		SELECT f.feedback FROM findings f JOIN reviews r ON r.id = f.review_id
		WHERE r.repo = $1 AND r.pr_number = $2`, rec.Repo, rec.PRNumber).Scan(&gotFeedback)
	if err != nil {
		t.Fatalf("query feedback: %v", err)
	}
	if gotFeedback != "up" {
		t.Fatalf("got feedback %q, want up", gotFeedback)
	}
}

func TestStore_RecordFeedback_NoMatchReturnsError(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	err := store.RecordFeedback(ctx, "octo-org/octo-repo", 999, "deadbeefcafe", "up")
	if err == nil {
		t.Fatal("expected an error when no finding matches, got nil")
	}
}

func TestStore_CategoryStats_CountsFindingsAndFeedback(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	bugA := review.Finding{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "bug a"}
	bugB := review.Finding{File: "b.go", Line: 2, Severity: "error", Category: "bug", Message: "bug b"}
	styleA := review.Finding{File: "c.go", Line: 3, Severity: "warning", Category: "style", Message: "style a"}

	rec := review.Record{Repo: "octo-org/octo-repo", PRNumber: 31, HeadSHA: "deadbeef", FindingsCount: 3}
	if err := store.SaveReview(ctx, rec, []review.Finding{bugA, bugB, styleA}); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	if err := store.RecordFeedback(ctx, rec.Repo, rec.PRNumber, review.FindingID(bugA), "up"); err != nil {
		t.Fatalf("RecordFeedback bugA: %v", err)
	}
	if err := store.RecordFeedback(ctx, rec.Repo, rec.PRNumber, review.FindingID(bugB), "down"); err != nil {
		t.Fatalf("RecordFeedback bugB: %v", err)
	}
	// styleA deliberately gets no feedback, to prove up/down default to 0
	// rather than counting unset feedback as either.

	stats, err := store.CategoryStats(ctx)
	if err != nil {
		t.Fatalf("CategoryStats: %v", err)
	}

	byCategory := map[string]CategoryStat{}
	for _, s := range stats {
		byCategory[s.Category] = s
	}

	bug, ok := byCategory["bug"]
	if !ok || bug.FindingsCount != 2 || bug.Up != 1 || bug.Down != 1 {
		t.Fatalf("got bug stats %+v (found=%v), want FindingsCount=2 Up=1 Down=1", bug, ok)
	}
	style, ok := byCategory["style"]
	if !ok || style.FindingsCount != 1 || style.Up != 0 || style.Down != 0 {
		t.Fatalf("got style stats %+v (found=%v), want FindingsCount=1 Up=0 Down=0", style, ok)
	}
}
