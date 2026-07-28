package review

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ismetkoralay/argus/internal/githubapp"
	"github.com/ismetkoralay/argus/internal/logging"
)

// FeedbackGithubClient is the minimal GitHub surface FeedbackHandler needs
// — just enough to resolve a reply's parent comment, not the full
// GithubClient interface Orchestrator uses.
type FeedbackGithubClient interface {
	GetReviewComment(ctx context.Context, installationID int64, owner, repo string, commentID int64) (githubapp.ReviewComment, error)
}

// FeedbackStore persists an up/down signal against a specific finding,
// identified by the same hash embedded in its posted comment marker (see
// FindingID in dedup.go).
type FeedbackStore interface {
	RecordFeedback(ctx context.Context, repo string, prNumber int, findingHash, feedback string) error
}

// FeedbackHandler attributes a reply on one of Argus's inline comments
// (e.g. "/argus good") back to the finding it's about and records it.
// Unlike Orchestrator's HistoryStore (which defaults to a silent no-op),
// FeedbackHandler's store is left nilable and checked directly: "ignore
// feedback, log" is an explicit requirement here, and losing feedback is
// worth a log line every time it happens, not just once at startup.
type FeedbackHandler struct {
	github FeedbackGithubClient
	store  FeedbackStore
	logger *slog.Logger
}

// NewFeedbackHandler builds a FeedbackHandler. logger defaults to
// slog.Default() when nil. store may be nil, meaning persistence is
// disabled — RecordFeedback logs and no-ops in that case.
func NewFeedbackHandler(github FeedbackGithubClient, store FeedbackStore, logger *slog.Logger) *FeedbackHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &FeedbackHandler{github: github, store: store, logger: logger}
}

// RecordFeedback resolves inReplyToCommentID's body to a finding identity
// and records feedback ("up" or "down") against it. It returns nil (not an
// error) both when persistence is disabled and when the parent comment
// isn't one of Argus's findings — neither is a failure, just nothing to
// attribute.
func (h *FeedbackHandler) RecordFeedback(ctx context.Context, installationID int64, owner, repo string, prNumber int, inReplyToCommentID int64, feedback string) error {
	logger := logging.FromContext(ctx, h.logger)

	if h.store == nil {
		logger.Info("ignoring feedback: review history persistence is disabled")
		return nil
	}

	parent, err := h.github.GetReviewComment(ctx, installationID, owner, repo, inReplyToCommentID)
	if err != nil {
		return fmt.Errorf("get parent review comment: %w", err)
	}

	hash, ok := extractFindingID(parent.Body)
	if !ok {
		logger.Info("ignoring feedback: reply is not attached to one of Argus's findings", "comment_id", inReplyToCommentID)
		return nil
	}

	if err := h.store.RecordFeedback(ctx, owner+"/"+repo, prNumber, hash, feedback); err != nil {
		return fmt.Errorf("record feedback: %w", err)
	}
	return nil
}
