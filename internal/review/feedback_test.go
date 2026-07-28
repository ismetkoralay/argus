package review

import (
	"context"
	"errors"
	"testing"

	"github.com/ismetkoralay/argus/internal/githubapp"
)

type fakeFeedbackGithubClient struct {
	comment githubapp.ReviewComment
	err     error

	gotCommentID int64
}

func (f *fakeFeedbackGithubClient) GetReviewComment(_ context.Context, _ int64, _, _ string, commentID int64) (githubapp.ReviewComment, error) {
	f.gotCommentID = commentID
	return f.comment, f.err
}

type fakeFeedbackStore struct {
	err error

	called      bool
	gotRepo     string
	gotPR       int
	gotHash     string
	gotFeedback string
}

func (f *fakeFeedbackStore) RecordFeedback(_ context.Context, repo string, prNumber int, findingHash, feedback string) error {
	f.called = true
	f.gotRepo = repo
	f.gotPR = prNumber
	f.gotHash = findingHash
	f.gotFeedback = feedback
	return f.err
}

func TestFeedbackHandler_RecordFeedback_AttributesToTheRightFinding(t *testing.T) {
	f := Finding{File: "main.go", Line: 12, Severity: "error", Category: "bug", Message: "nil check missing"}
	gh := &fakeFeedbackGithubClient{comment: githubapp.ReviewComment{Body: withFindingMarker("some finding body", f)}}
	store := &fakeFeedbackStore{}

	h := NewFeedbackHandler(gh, store, nil)
	if err := h.RecordFeedback(context.Background(), 42, "octo-org", "octo-repo", 7, 555, "up"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gh.gotCommentID != 555 {
		t.Fatalf("got parent comment id %d, want 555", gh.gotCommentID)
	}
	if !store.called {
		t.Fatal("expected RecordFeedback to be called")
	}
	if store.gotRepo != "octo-org/octo-repo" || store.gotPR != 7 || store.gotFeedback != "up" {
		t.Fatalf("got repo=%q pr=%d feedback=%q, want octo-org/octo-repo/7/up", store.gotRepo, store.gotPR, store.gotFeedback)
	}
	if store.gotHash != FindingID(f) {
		t.Fatalf("got hash %q, want %q (the marker embedded in the parent comment)", store.gotHash, FindingID(f))
	}
}

func TestFeedbackHandler_RecordFeedback_NoOpsWhenParentHasNoMarker(t *testing.T) {
	gh := &fakeFeedbackGithubClient{comment: githubapp.ReviewComment{Body: "just a regular reply, not attached to a finding"}}
	store := &fakeFeedbackStore{}

	h := NewFeedbackHandler(gh, store, nil)
	if err := h.RecordFeedback(context.Background(), 42, "octo-org", "octo-repo", 7, 555, "up"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if store.called {
		t.Fatal("expected RecordFeedback not to be called when the parent comment has no finding marker")
	}
}

func TestFeedbackHandler_RecordFeedback_NilStoreNoOpsWithoutTouchingGithub(t *testing.T) {
	gh := &fakeFeedbackGithubClient{err: errors.New("should never be called")}

	h := NewFeedbackHandler(gh, nil, nil)
	if err := h.RecordFeedback(context.Background(), 42, "octo-org", "octo-repo", 7, 555, "up"); err != nil {
		t.Fatalf("expected a disabled store to be a silent no-op, got: %v", err)
	}
}

func TestFeedbackHandler_RecordFeedback_PropagatesGetCommentError(t *testing.T) {
	gh := &fakeFeedbackGithubClient{err: errors.New("boom")}
	store := &fakeFeedbackStore{}

	h := NewFeedbackHandler(gh, store, nil)
	if err := h.RecordFeedback(context.Background(), 42, "octo-org", "octo-repo", 7, 555, "up"); err == nil {
		t.Fatal("expected the GetReviewComment error to propagate")
	}
	if store.called {
		t.Fatal("expected RecordFeedback not to be called when fetching the parent comment failed")
	}
}

func TestFeedbackHandler_RecordFeedback_PropagatesStoreError(t *testing.T) {
	f := Finding{File: "main.go", Line: 12, Severity: "error", Category: "bug", Message: "nil check missing"}
	gh := &fakeFeedbackGithubClient{comment: githubapp.ReviewComment{Body: withFindingMarker("some finding body", f)}}
	store := &fakeFeedbackStore{err: errors.New("boom")}

	h := NewFeedbackHandler(gh, store, nil)
	if err := h.RecordFeedback(context.Background(), 42, "octo-org", "octo-repo", 7, 555, "down"); err == nil {
		t.Fatal("expected the store error to propagate")
	}
}
