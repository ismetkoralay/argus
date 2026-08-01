package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v88/github"

	"github.com/ismetkoralay/argus/internal/logging"
)

const testSecret = "test-secret"

const openedPRPayload = `{
  "action": "opened",
  "number": 7,
  "pull_request": {"number": 7, "head": {"sha": "deadbeef"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const synchronizePRPayload = `{
  "action": "synchronize",
  "number": 7,
  "pull_request": {"number": 7, "head": {"sha": "cafef00d"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const closedPRPayload = `{
  "action": "closed",
  "number": 7,
  "pull_request": {"number": 7, "head": {"sha": "deadbeef"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusReviewCommandOnPRPayload = `{
  "action": "created",
  "issue": {"number": 7, "pull_request": {"url": "https://api.example.com/repos/octo-org/octo-repo/pulls/7"}},
  "comment": {"body": "/argus review", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusReviewCommandOnPlainIssuePayload = `{
  "action": "created",
  "issue": {"number": 9},
  "comment": {"body": "/argus review", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusReviewCommandFromBotPayload = `{
  "action": "created",
  "issue": {"number": 7, "pull_request": {"url": "https://api.example.com/repos/octo-org/octo-repo/pulls/7"}},
  "comment": {"body": "/argus review", "user": {"login": "argus[bot]", "type": "Bot"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const unrelatedCommentOnPRPayload = `{
  "action": "created",
  "issue": {"number": 7, "pull_request": {"url": "https://api.example.com/repos/octo-org/octo-repo/pulls/7"}},
  "comment": {"body": "nice work on this PR", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusReviewCommandEditedPayload = `{
  "action": "edited",
  "issue": {"number": 7, "pull_request": {"url": "https://api.example.com/repos/octo-org/octo-repo/pulls/7"}},
  "comment": {"body": "/argus review", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusGoodReplyPayload = `{
  "action": "created",
  "pull_request": {"number": 7},
  "comment": {"id": 555, "in_reply_to_id": 123, "body": "/argus good", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusBadReplyPayload = `{
  "action": "created",
  "pull_request": {"number": 7},
  "comment": {"id": 556, "in_reply_to_id": 123, "body": "/argus bad", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusGoodNotAReplyPayload = `{
  "action": "created",
  "pull_request": {"number": 7},
  "comment": {"id": 557, "body": "/argus good", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusGoodReplyFromBotPayload = `{
  "action": "created",
  "pull_request": {"number": 7},
  "comment": {"id": 558, "in_reply_to_id": 123, "body": "/argus good", "user": {"login": "argus[bot]", "type": "Bot"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const unrelatedReplyPayload = `{
  "action": "created",
  "pull_request": {"number": 7},
  "comment": {"id": 559, "in_reply_to_id": 123, "body": "thanks, fixed!", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

const argusGoodReplyEditedPayload = `{
  "action": "edited",
  "pull_request": {"number": 7},
  "comment": {"id": 555, "in_reply_to_id": 123, "body": "/argus good", "user": {"login": "octocat", "type": "User"}},
  "repository": {"name": "octo-repo", "owner": {"login": "octo-org"}},
  "installation": {"id": 42}
}`

type fakeReviewer struct {
	called          chan struct{}
	err             error
	gotInstallation int64
	gotOwner        string
	gotRepo         string
	gotPRNumber     int
	gotHeadSHA      string
	gotByNumber     bool
}

func newFakeReviewer() *fakeReviewer {
	return &fakeReviewer{called: make(chan struct{}, 1)}
}

func (f *fakeReviewer) ReviewPR(_ context.Context, installationID int64, owner, repo string, prNumber int, headSHA string) error {
	f.gotInstallation = installationID
	f.gotOwner = owner
	f.gotRepo = repo
	f.gotPRNumber = prNumber
	f.gotHeadSHA = headSHA
	f.called <- struct{}{}
	return f.err
}

func (f *fakeReviewer) ReviewPRByNumber(_ context.Context, installationID int64, owner, repo string, prNumber int) error {
	f.gotInstallation = installationID
	f.gotOwner = owner
	f.gotRepo = repo
	f.gotPRNumber = prNumber
	f.gotByNumber = true
	f.called <- struct{}{}
	return f.err
}

type fakeFeedback struct {
	called              chan struct{}
	err                 error
	gotInstallation     int64
	gotOwner            string
	gotRepo             string
	gotPRNumber         int
	gotInReplyToComment int64
	gotFeedback         string
}

func newFakeFeedback() *fakeFeedback {
	return &fakeFeedback{called: make(chan struct{}, 1)}
}

func (f *fakeFeedback) RecordFeedback(_ context.Context, installationID int64, owner, repo string, prNumber int, inReplyToCommentID int64, feedback string) error {
	f.gotInstallation = installationID
	f.gotOwner = owner
	f.gotRepo = repo
	f.gotPRNumber = prNumber
	f.gotInReplyToComment = inReplyToCommentID
	f.gotFeedback = feedback
	f.called <- struct{}{}
	return f.err
}

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func doRequest(t *testing.T, secret, body, signature, eventType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if signature != "" {
		req.Header.Set(github.SHA256SignatureHeader, signature)
	}
	if eventType != "" {
		req.Header.Set(github.EventTypeHeader, eventType)
	}

	reviewer := newFakeReviewer()
	h := NewHandler([]byte(secret), reviewer, nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandler_SignatureVerification(t *testing.T) {
	tests := []struct {
		name       string
		signature  string
		wantStatus int
	}{
		{
			name:       "valid signature",
			signature:  sign(testSecret, openedPRPayload),
			wantStatus: http.StatusOK,
		},
		{
			name:       "invalid signature",
			signature:  sign("wrong-secret", openedPRPayload),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "missing signature",
			signature:  "",
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := doRequest(t, testSecret, openedPRPayload, tt.signature, "pull_request")
			if rec.Code != tt.wantStatus {
				t.Fatalf("got status %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

func TestHandler_OversizedBodyIsReportedDistinctlyFromABadSignature(t *testing.T) {
	oversized := strings.Repeat("a", maxPayloadBytes+1)

	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(github.SHA256SignatureHeader, sign(testSecret, oversized))
	req.Header.Set(github.EventTypeHeader, "pull_request")

	h := NewHandler([]byte(testSecret), newFakeReviewer(), nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got status %d, want %d (an oversized body should not be reported as a signature failure)", rec.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestHandler_EventRouting(t *testing.T) {
	tests := []struct {
		name       string
		eventType  string
		payload    string
		wantCalled bool
		wantSHA    string
	}{
		{
			name:       "pull_request opened triggers a review",
			eventType:  "pull_request",
			payload:    openedPRPayload,
			wantCalled: true,
			wantSHA:    "deadbeef",
		},
		{
			name:       "pull_request synchronize triggers a review",
			eventType:  "pull_request",
			payload:    synchronizePRPayload,
			wantCalled: true,
			wantSHA:    "cafef00d",
		},
		{
			name:       "pull_request closed is a no-op",
			eventType:  "pull_request",
			payload:    closedPRPayload,
			wantCalled: false,
		},
		{
			name:       "unrelated event type is acked and ignored",
			eventType:  "ping",
			payload:    `{"zen": "hello"}`,
			wantCalled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(tt.payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(github.SHA256SignatureHeader, sign(testSecret, tt.payload))
			req.Header.Set(github.EventTypeHeader, tt.eventType)

			reviewer := newFakeReviewer()
			h := NewHandler([]byte(testSecret), reviewer, nil, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d, want 200", rec.Code)
			}

			select {
			case <-reviewer.called:
				if !tt.wantCalled {
					t.Fatal("reviewer was called but should not have been")
				}
				if reviewer.gotInstallation != 42 || reviewer.gotOwner != "octo-org" ||
					reviewer.gotRepo != "octo-repo" || reviewer.gotPRNumber != 7 || reviewer.gotHeadSHA != tt.wantSHA {
					t.Fatalf("reviewer got unexpected args: %+v", reviewer)
				}
			case <-time.After(200 * time.Millisecond):
				if tt.wantCalled {
					t.Fatal("expected reviewer to be called, timed out waiting")
				}
			}
		})
	}
}

func TestHandler_IssueCommentRouting(t *testing.T) {
	tests := []struct {
		name       string
		payload    string
		wantCalled bool
	}{
		{
			name:       "/argus review on a PR triggers a review",
			payload:    argusReviewCommandOnPRPayload,
			wantCalled: true,
		},
		{
			name:       "/argus review on a plain issue is a no-op",
			payload:    argusReviewCommandOnPlainIssuePayload,
			wantCalled: false,
		},
		{
			name:       "/argus review from a bot is a no-op",
			payload:    argusReviewCommandFromBotPayload,
			wantCalled: false,
		},
		{
			name:       "a comment without the command is a no-op",
			payload:    unrelatedCommentOnPRPayload,
			wantCalled: false,
		},
		{
			name:       "an edited comment does not trigger (only created)",
			payload:    argusReviewCommandEditedPayload,
			wantCalled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(tt.payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(github.SHA256SignatureHeader, sign(testSecret, tt.payload))
			req.Header.Set(github.EventTypeHeader, "issue_comment")

			reviewer := newFakeReviewer()
			h := NewHandler([]byte(testSecret), reviewer, nil, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d, want 200", rec.Code)
			}

			select {
			case <-reviewer.called:
				if !tt.wantCalled {
					t.Fatal("reviewer was called but should not have been")
				}
				if !reviewer.gotByNumber || reviewer.gotInstallation != 42 ||
					reviewer.gotOwner != "octo-org" || reviewer.gotRepo != "octo-repo" || reviewer.gotPRNumber != 7 {
					t.Fatalf("reviewer got unexpected args: %+v", reviewer)
				}
			case <-time.After(200 * time.Millisecond):
				if tt.wantCalled {
					t.Fatal("expected reviewer to be called, timed out waiting")
				}
			}
		})
	}
}

func TestHandler_ReviewCommentRouting(t *testing.T) {
	tests := []struct {
		name            string
		payload         string
		wantCalled      bool
		wantFeedback    string
		wantInReplyToID int64
	}{
		{
			name:            "/argus good reply maps to up",
			payload:         argusGoodReplyPayload,
			wantCalled:      true,
			wantFeedback:    "up",
			wantInReplyToID: 123,
		},
		{
			name:            "/argus bad reply maps to down",
			payload:         argusBadReplyPayload,
			wantCalled:      true,
			wantFeedback:    "down",
			wantInReplyToID: 123,
		},
		{
			name:       "/argus good on a fresh (non-reply) comment is a no-op",
			payload:    argusGoodNotAReplyPayload,
			wantCalled: false,
		},
		{
			name:       "/argus good reply from a bot is a no-op",
			payload:    argusGoodReplyFromBotPayload,
			wantCalled: false,
		},
		{
			name:       "a reply without the command is a no-op",
			payload:    unrelatedReplyPayload,
			wantCalled: false,
		},
		{
			name:       "an edited reply does not trigger (only created)",
			payload:    argusGoodReplyEditedPayload,
			wantCalled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(tt.payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(github.SHA256SignatureHeader, sign(testSecret, tt.payload))
			req.Header.Set(github.EventTypeHeader, "pull_request_review_comment")

			feedback := newFakeFeedback()
			h := NewHandler([]byte(testSecret), newFakeReviewer(), feedback, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d, want 200", rec.Code)
			}

			select {
			case <-feedback.called:
				if !tt.wantCalled {
					t.Fatal("feedback handler was called but should not have been")
				}
				if feedback.gotInstallation != 42 || feedback.gotOwner != "octo-org" ||
					feedback.gotRepo != "octo-repo" || feedback.gotPRNumber != 7 ||
					feedback.gotInReplyToComment != tt.wantInReplyToID || feedback.gotFeedback != tt.wantFeedback {
					t.Fatalf("feedback handler got unexpected args: %+v", feedback)
				}
			case <-time.After(200 * time.Millisecond):
				if tt.wantCalled {
					t.Fatal("expected feedback handler to be called, timed out waiting")
				}
			}
		})
	}
}

// logCapturingFeedback logs one line through the context logger it's given,
// so TestHandler_ReviewCommentTask_LoggerCarriesRepoAndPR can inspect what
// correlation fields actually reached a log line on the feedback path.
type logCapturingFeedback struct {
	called chan struct{}
}

func (f *logCapturingFeedback) RecordFeedback(ctx context.Context, _ int64, _, _ string, _ int, _ int64, _ string) error {
	logging.FromContext(ctx).Info("feedback recorded")
	close(f.called)
	return nil
}

func TestHandler_ReviewCommentTask_LoggerCarriesRepoAndPR(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	feedback := &logCapturingFeedback{called: make(chan struct{})}

	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(argusGoodReplyPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(github.SHA256SignatureHeader, sign(testSecret, argusGoodReplyPayload))
	req.Header.Set(github.EventTypeHeader, "pull_request_review_comment")

	h := NewHandler([]byte(testSecret), newFakeReviewer(), feedback, logger)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	select {
	case <-feedback.called:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected feedback handler to be called, timed out waiting")
	}

	var logLine struct {
		Repo string `json:"repo"`
		PR   int    `json:"pr"`
	}
	if err := json.Unmarshal(buf.Bytes(), &logLine); err != nil {
		t.Fatalf("failed to parse log line: %v (raw: %s)", err, buf.String())
	}
	if logLine.Repo != "octo-org/octo-repo" || logLine.PR != 7 {
		t.Fatalf("got repo=%q pr=%d, want repo=octo-org/octo-repo pr=7 — feedback-path log lines should carry repo/pr correlation like the review path does", logLine.Repo, logLine.PR)
	}
}
