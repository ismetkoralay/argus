// Package history implements review.HistoryStore against Postgres,
// persisting each completed review and its findings per TECH_DESIGN.md §4.
// It is only ever constructed when an operator has explicitly configured
// DATABASE_URL — see internal/config and cmd/service/main.go; every other
// code path runs against internal/review's own no-op HistoryStore.
package history

import (
	"context"
	"database/sql"
	"fmt"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver

	"github.com/ismetkoralay/argus/internal/review"
)

// Store persists review history to Postgres. It implements
// review.HistoryStore.
type Store struct {
	db *sql.DB
}

var _ review.HistoryStore = (*Store)(nil)

// New opens a connection pool to databaseURL, verifies connectivity, and
// applies any pending migrations. Both are treated as fatal: New is only
// called when an operator has explicitly opted into persistence via
// DATABASE_URL, so a broken connection or a bad migration is a real
// configuration error the caller should fail fast on at startup, not
// silently degrade from mid-review.
func New(ctx context.Context, databaseURL string) (*Store, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	return &Store{db: db}, nil
}

// Close releases the underlying connection pool.
func (s *Store) Close() error {
	return s.db.Close()
}

// SaveReview implements review.HistoryStore: it inserts rec and findings in
// a single transaction so a review is never recorded without the findings
// posted alongside it (or vice versa).
func (s *Store) SaveReview(ctx context.Context, rec review.Record, findings []review.Finding) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var reviewID int64
	err = tx.QueryRowContext(ctx,
		`INSERT INTO reviews (repo, pr_number, head_sha, findings_count, latency_ms)
		 VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		rec.Repo, rec.PRNumber, rec.HeadSHA, rec.FindingsCount, rec.LatencyMS,
	).Scan(&reviewID)
	if err != nil {
		return fmt.Errorf("insert review: %w", err)
	}

	for _, f := range findings {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO findings (review_id, file, line, severity, category, message, finding_hash)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			reviewID, f.File, f.Line, f.Severity, f.Category, f.Message, review.FindingID(f),
		); err != nil {
			return fmt.Errorf("insert finding: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

var _ review.FeedbackStore = (*Store)(nil)

// RecordFeedback implements review.FeedbackStore: it attributes feedback
// ("up" or "down") to the most recent finding matching
// (repo, prNumber, findingHash). Existing dedup guarantees at most one such
// finding per PR in the common case; ORDER BY ... LIMIT 1 is a defensive
// tie-breaker, not something normal operation relies on. Returns an error
// if no matching finding is found (e.g. persistence was disabled during
// the original review, or the reply is stale).
func (s *Store) RecordFeedback(ctx context.Context, repo string, prNumber int, findingHash, feedback string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE findings SET feedback = $1
		WHERE id = (
			SELECT f.id FROM findings f
			JOIN reviews r ON r.id = f.review_id
			WHERE r.repo = $2 AND r.pr_number = $3 AND f.finding_hash = $4
			ORDER BY r.created_at DESC
			LIMIT 1
		)`, feedback, repo, prNumber, findingHash)
	if err != nil {
		return fmt.Errorf("record feedback: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record feedback: rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("record feedback: no matching finding for repo=%s pr=%d", repo, prNumber)
	}
	return nil
}

// CategoryStat summarizes findings and feedback for one category, the
// false-positive metric from PRD.md §7.
type CategoryStat struct {
	Category      string
	FindingsCount int
	Up            int
	Down          int
}

// CategoryStats returns findings count and up/down feedback counts grouped
// by category, ordered by category name.
func (s *Store) CategoryStats(ctx context.Context) ([]CategoryStat, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT category,
		       count(*) AS findings_count,
		       count(*) FILTER (WHERE feedback = 'up') AS up_count,
		       count(*) FILTER (WHERE feedback = 'down') AS down_count
		FROM findings
		GROUP BY category
		ORDER BY category`)
	if err != nil {
		return nil, fmt.Errorf("category stats: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var stats []CategoryStat
	for rows.Next() {
		var stat CategoryStat
		if err := rows.Scan(&stat.Category, &stat.FindingsCount, &stat.Up, &stat.Down); err != nil {
			return nil, fmt.Errorf("category stats: scan: %w", err)
		}
		stats = append(stats, stat)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("category stats: %w", err)
	}
	return stats, nil
}
