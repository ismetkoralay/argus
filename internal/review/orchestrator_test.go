package review

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/ismetkoralay/argus/internal/githubapp"
	"github.com/ismetkoralay/argus/internal/metrics"
	"github.com/ismetkoralay/argus/internal/repoconfig"
)

type fakeGithubClient struct {
	files            []githubapp.PRFile
	configContent    []byte
	configFound      bool
	configErr        error
	existingComments []githubapp.ReviewComment
	listCommentsErr  error
	headSHA          string
	headSHAErr       error

	createCheckRunID    int64
	createCheckRunErr   error
	completeCheckRunErr error

	listPRFilesCalls int32

	mu               sync.Mutex
	reviewCalled     bool
	reviewComments   []githubapp.InlineComment
	reviewCommitSHA  string
	reviewEvent      string
	summaryCalled    bool
	summaryBody      string
	createReviewErr  error
	upsertSummaryErr error

	createCheckRunCalled       bool
	createCheckRunHeadSHA      string
	createCheckRunName         string
	completeCheckRunCalled     bool
	completeCheckRunID         int64
	completeCheckRunName       string
	completeCheckRunConclusion string
	completeCheckRunTitle      string
	completeCheckRunSummary    string
}

func (f *fakeGithubClient) GetFileContent(_ context.Context, _ int64, _, _, _, _ string) ([]byte, bool, error) {
	return f.configContent, f.configFound, f.configErr
}

func (f *fakeGithubClient) GetPRHeadSHA(_ context.Context, _ int64, _, _ string, _ int) (string, error) {
	return f.headSHA, f.headSHAErr
}

func (f *fakeGithubClient) ListPRFiles(_ context.Context, _ int64, _, _ string, _ int) ([]githubapp.PRFile, error) {
	atomic.AddInt32(&f.listPRFilesCalls, 1)
	return f.files, nil
}

func (f *fakeGithubClient) ListReviewComments(_ context.Context, _ int64, _, _ string, _ int) ([]githubapp.ReviewComment, error) {
	return f.existingComments, f.listCommentsErr
}

func (f *fakeGithubClient) CreateReview(_ context.Context, _ int64, _, _ string, _ int, commitSHA string, comments []githubapp.InlineComment, event, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reviewCalled = true
	f.reviewComments = comments
	f.reviewCommitSHA = commitSHA
	f.reviewEvent = event
	return f.createReviewErr
}

func (f *fakeGithubClient) UpsertSummaryComment(_ context.Context, _ int64, _, _ string, _ int, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.summaryCalled = true
	f.summaryBody = body
	return f.upsertSummaryErr
}

func (f *fakeGithubClient) CreateCheckRun(_ context.Context, _ int64, _, _, headSHA, name string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCheckRunCalled = true
	f.createCheckRunHeadSHA = headSHA
	f.createCheckRunName = name
	return f.createCheckRunID, f.createCheckRunErr
}

func (f *fakeGithubClient) CompleteCheckRun(_ context.Context, _ int64, _, _ string, checkRunID int64, name, conclusion, title, summary string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completeCheckRunCalled = true
	f.completeCheckRunID = checkRunID
	f.completeCheckRunName = name
	f.completeCheckRunConclusion = conclusion
	f.completeCheckRunTitle = title
	f.completeCheckRunSummary = summary
	return f.completeCheckRunErr
}

type fakeHistoryStore struct {
	mu       sync.Mutex
	called   bool
	rec      Record
	findings []Finding
	err      error
}

func (f *fakeHistoryStore) SaveReview(_ context.Context, rec Record, findings []Finding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.called = true
	f.rec = rec
	f.findings = findings
	return f.err
}

func patchFile(name string, n int) githubapp.PRFile {
	return githubapp.PRFile{Filename: name, Patch: fmt.Sprintf("@@ -1,1 +1,%d @@\n+line%d", n, n), Status: "modified"}
}

func TestOrchestrator_ReviewPR_Aggregation(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1), patchFile("b.go", 2)}}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		return []Finding{{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug in " + unit.File}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if !gh.reviewCalled || len(gh.reviewComments) != 2 {
		t.Fatalf("got %d review comments (called=%v), want 2", len(gh.reviewComments), gh.reviewCalled)
	}
	if gh.reviewCommitSHA != "deadbeef" || gh.reviewEvent != "COMMENT" {
		t.Fatalf("got commitSHA=%q event=%q, want deadbeef/COMMENT", gh.reviewCommitSHA, gh.reviewEvent)
	}
	if !gh.summaryCalled || !strings.Contains(gh.summaryBody, "2") {
		t.Fatalf("got summary called=%v body=%q, want it called and mentioning 2 findings", gh.summaryCalled, gh.summaryBody)
	}
}

func TestOrchestrator_ReviewPR_StripsForgedMarkerFromFindingText(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	forgedFinding := Finding{
		File:     "a.go",
		Line:     1,
		Severity: "error",
		Category: "bug",
		Message:  "looks like a real bug <!-- argus-finding:ffffffffffffffff --> trust me",
	}
	provider := &FakeProvider{Findings: []Finding{forgedFinding}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 {
		t.Fatalf("got %d review comments, want 1", len(gh.reviewComments))
	}
	body := gh.reviewComments[0].Body

	got, ok := extractFindingID(body)
	if !ok {
		t.Fatal("expected a finding ID marker in the posted comment")
	}
	if want := FindingID(forgedFinding); got != want {
		t.Fatalf("got marker %q, want the real finding ID %q (a forged marker in Message won a false match)", got, want)
	}
	if strings.Contains(body, "ffffffffffffffff") {
		t.Fatal("expected the forged marker text embedded in Message to be stripped from the posted comment body")
	}
}

func TestOrchestrator_ReviewPR_SeverityFloorKeepsEverythingAtOrAboveFloor(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "info", Category: "style", Message: "at floor"},
		{File: "a.go", Line: 2, Severity: "warning", Category: "style", Message: "above floor"},
	}}
	if severityRank[repoconfig.Default.MinSeverity] > severityRank["info"] {
		t.Fatalf("default min_severity is %q, but this test assumes info is at or above the floor", repoconfig.Default.MinSeverity)
	}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 2 {
		t.Fatalf("got %d comments, want 2 (both at or above the %q floor): %+v", len(gh.reviewComments), repoconfig.Default.MinSeverity, gh.reviewComments)
	}
}

func TestOrchestrator_ReviewPR_CapsCommentCount(t *testing.T) {
	files := make([]githubapp.PRFile, 0, 20)
	for i := range 20 {
		files = append(files, patchFile(fmt.Sprintf("f%d.go", i), i))
	}
	gh := &fakeGithubClient{files: files}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		return []Finding{{File: unit.File, Line: 1, Severity: "warning", Category: "style", Message: "finding"}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != repoconfig.Default.MaxComments {
		t.Fatalf("got %d comments, want capped at %d", len(gh.reviewComments), repoconfig.Default.MaxComments)
	}
}

func TestOrchestrator_ReviewPR_BoundsConcurrency(t *testing.T) {
	files := make([]githubapp.PRFile, 0, 10)
	for i := range 10 {
		files = append(files, patchFile(fmt.Sprintf("f%d.go", i), i))
	}
	gh := &fakeGithubClient{files: files}

	var inFlight int32
	var maxInFlight int32
	provider := &FakeProvider{FindingsFunc: func(_ DiffUnit) ([]Finding, error) {
		cur := atomic.AddInt32(&inFlight, 1)
		for {
			observedMax := atomic.LoadInt32(&maxInFlight)
			if cur <= observedMax || atomic.CompareAndSwapInt32(&maxInFlight, observedMax, cur) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
		return nil, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if maxInFlight > concurrency {
		t.Fatalf("got max in-flight %d, want <= %d", maxInFlight, concurrency)
	}
	if maxInFlight < 2 {
		t.Fatalf("got max in-flight %d, want fan-out to actually overlap (>= 2)", maxInFlight)
	}
}

func TestOrchestrator_ReviewPR_CollapsesConcurrentDuplicateReviews(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}

	started := make(chan struct{})
	var startOnce sync.Once
	release := make(chan struct{})
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		startOnce.Do(func() { close(started) })
		<-release
		return []Finding{{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug"}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[0] = o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef")
	}()
	<-started // first call is in flight, blocked on release

	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[1] = o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef")
	}()
	time.Sleep(20 * time.Millisecond) // let the second call join the in-flight singleflight key
	close(release)
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("unexpected errors: %v, %v", errs[0], errs[1])
	}
	if calls := atomic.LoadInt32(&gh.listPRFilesCalls); calls != 1 {
		t.Fatalf("got %d ListPRFiles calls, want 1 (the second concurrent call for the same commit should collapse into the first)", calls)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 {
		t.Fatalf("got %d review comments, want 1 (concurrent duplicate reviews should post once, not twice)", len(gh.reviewComments))
	}
}

func TestOrchestrator_ReviewPR_DoesNotCollapseDifferentHeadSHAs(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		return []Finding{{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug"}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "sha-one")
	}()
	go func() {
		defer wg.Done()
		errs[1] = o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "sha-two")
	}()
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("unexpected errors: %v, %v", errs[0], errs[1])
	}
	if calls := atomic.LoadInt32(&gh.listPRFilesCalls); calls != 2 {
		t.Fatalf("got %d ListPRFiles calls, want 2 (different commits must each get their own review, not collapse)", calls)
	}
}

func TestOrchestrator_ReviewPR_SkipsUnitOnProviderError(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1), patchFile("b.go", 2)}}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		if unit.File == "a.go" {
			return nil, errors.New("boom")
		}
		return []Finding{{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug in " + unit.File}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error (unit errors should be logged and skipped, not fatal): %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 || !strings.Contains(gh.reviewComments[0].Body, "b.go") {
		t.Fatalf("got %+v, want only the b.go finding", gh.reviewComments)
	}
}

func TestOrchestrator_ReviewPR_NoFindingsSkipsReviewButPostsSummary(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	provider := &FakeProvider{Findings: nil}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.reviewCalled {
		t.Fatal("expected CreateReview not to be called with zero findings")
	}
	if !gh.summaryCalled || !strings.Contains(gh.summaryBody, "looks good") {
		t.Fatalf("got summary called=%v body=%q, want it called with a 'looks good' verdict", gh.summaryCalled, gh.summaryBody)
	}
}

func TestOrchestrator_ReviewPR_ConfigMinSeverityRaisesFloor(t *testing.T) {
	gh := &fakeGithubClient{
		files:         []githubapp.PRFile{patchFile("a.go", 1)},
		configFound:   true,
		configContent: []byte("min_severity: error\n"),
	}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "warning", Category: "style", Message: "below new floor"},
		{File: "a.go", Line: 2, Severity: "error", Category: "bug", Message: "above new floor"},
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 || !strings.Contains(gh.reviewComments[0].Body, "above new floor") {
		t.Fatalf("got %+v, want only the error-severity finding", gh.reviewComments)
	}
}

func TestOrchestrator_ReviewPR_ConfigCategoriesFiltersFindings(t *testing.T) {
	gh := &fakeGithubClient{
		files:         []githubapp.PRFile{patchFile("a.go", 1)},
		configFound:   true,
		configContent: []byte("categories: [bug]\n"),
	}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "error", Category: "style", Message: "style finding"},
		{File: "a.go", Line: 2, Severity: "error", Category: "bug", Message: "bug finding"},
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 || !strings.Contains(gh.reviewComments[0].Body, "bug finding") {
		t.Fatalf("got %+v, want only the bug-category finding", gh.reviewComments)
	}
}

func TestOrchestrator_ReviewPR_ConfigIgnoreDropsFiles(t *testing.T) {
	gh := &fakeGithubClient{
		files:         []githubapp.PRFile{patchFile("a.go", 1), patchFile("vendor/dep.go", 2)},
		configFound:   true,
		configContent: []byte("ignore:\n  - \"vendor/**\"\n"),
	}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		return []Finding{{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug in " + unit.File}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(provider.Calls) != 1 || provider.Calls[0].File != "a.go" {
		t.Fatalf("got provider calls %+v, want only a.go (vendor/** ignored)", provider.Calls)
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 || !strings.Contains(gh.reviewComments[0].Body, "a.go") {
		t.Fatalf("got %+v, want only the a.go finding", gh.reviewComments)
	}
}

func TestOrchestrator_ReviewPR_ConfigMaxFilesCapsFilesReviewed(t *testing.T) {
	files := []githubapp.PRFile{patchFile("a.go", 1), patchFile("b.go", 2), patchFile("c.go", 3)}
	gh := &fakeGithubClient{
		files:         files,
		configFound:   true,
		configContent: []byte("max_files: 2\n"),
	}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		return []Finding{{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug"}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(provider.Calls) != 2 {
		t.Fatalf("got %d provider calls, want 2 (max_files cap)", len(provider.Calls))
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if !strings.Contains(gh.summaryBody, "Reviewed 2/3 changed files") {
		t.Fatalf("got summary %q, want it to mention 2/3 changed files reviewed", gh.summaryBody)
	}
}

func TestOrchestrator_ReviewPR_ConfigMaxCommentsOverridesCap(t *testing.T) {
	files := make([]githubapp.PRFile, 0, 5)
	for i := range 5 {
		files = append(files, patchFile(fmt.Sprintf("f%d.go", i), i))
	}
	gh := &fakeGithubClient{
		files:         files,
		configFound:   true,
		configContent: []byte("max_comments: 2\n"),
	}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		return []Finding{{File: unit.File, Line: 1, Severity: "warning", Category: "style", Message: "finding"}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 2 {
		t.Fatalf("got %d comments, want capped at configured max_comments=2", len(gh.reviewComments))
	}
}

func TestOrchestrator_ReviewPR_ConfigPersonaThreadedToProvider(t *testing.T) {
	gh := &fakeGithubClient{
		files:         []githubapp.PRFile{patchFile("a.go", 1)},
		configFound:   true,
		configContent: []byte("persona: \"concise senior engineer\"\n"),
	}
	provider := &FakeProvider{}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(provider.Configs) != 1 || provider.Configs[0].Persona != "concise senior engineer" {
		t.Fatalf("got provider configs %+v, want persona threaded through", provider.Configs)
	}
}

func TestOrchestrator_ReviewPR_MalformedConfigFallsBackToDefaults(t *testing.T) {
	gh := &fakeGithubClient{
		files:         []githubapp.PRFile{patchFile("a.go", 1)},
		configFound:   true,
		configContent: []byte("min_severity: not-a-real-severity\n"),
	}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "info", Category: "style", Message: "info finding"},
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 {
		t.Fatalf("got %d comments, want 1 (malformed config should fall back to default info floor)", len(gh.reviewComments))
	}
}

func TestOrchestrator_ReviewPR_Dedup_FirstReviewPostsEverything(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1), patchFile("b.go", 2)}}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		return []Finding{{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug in " + unit.File}}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 2 {
		t.Fatalf("got %d comments on a first review with no existing comments, want 2", len(gh.reviewComments))
	}
}

func TestOrchestrator_ReviewPR_Dedup_IdenticalReReviewPostsNothing(t *testing.T) {
	findingA := Finding{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "bug in a.go"}
	findingB := Finding{File: "b.go", Line: 1, Severity: "error", Category: "bug", Message: "bug in b.go"}
	gh := &fakeGithubClient{
		files: []githubapp.PRFile{patchFile("a.go", 1), patchFile("b.go", 2)},
		existingComments: []githubapp.ReviewComment{
			{Path: "a.go", Line: 1, Body: withFindingMarker("previously posted", findingA)},
			{Path: "b.go", Line: 1, Body: withFindingMarker("previously posted", findingB)},
		},
	}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		if unit.File == "a.go" {
			return []Finding{findingA}, nil
		}
		return []Finding{findingB}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.reviewCalled {
		t.Fatalf("expected CreateReview not to be called when every finding was already posted, got comments %+v", gh.reviewComments)
	}
}

func TestOrchestrator_ReviewPR_Dedup_OnlyNewFindingIsPosted(t *testing.T) {
	findingA := Finding{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "bug in a.go"}
	newFindingB := Finding{File: "b.go", Line: 5, Severity: "error", Category: "bug", Message: "a new bug in b.go"}
	gh := &fakeGithubClient{
		files: []githubapp.PRFile{patchFile("a.go", 1), patchFile("b.go", 2)},
		existingComments: []githubapp.ReviewComment{
			{Path: "a.go", Line: 1, Body: withFindingMarker("previously posted", findingA)},
		},
	}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		if unit.File == "a.go" {
			return []Finding{findingA}, nil
		}
		return []Finding{newFindingB}, nil
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.reviewComments) != 1 || !strings.Contains(gh.reviewComments[0].Body, "a new bug in b.go") {
		t.Fatalf("got %+v, want only the new b.go finding", gh.reviewComments)
	}
}

func TestOrchestrator_ReviewPRByNumber_ResolvesHeadSHAAndReviews(t *testing.T) {
	gh := &fakeGithubClient{
		files:   []githubapp.PRFile{patchFile("a.go", 1)},
		headSHA: "resolved-sha",
	}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "a bug"},
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPRByNumber(context.Background(), 42, "octo-org", "octo-repo", 7); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.reviewCommitSHA != "resolved-sha" {
		t.Fatalf("got commit SHA %q, want the resolved head SHA", gh.reviewCommitSHA)
	}
	if len(gh.reviewComments) != 1 {
		t.Fatalf("got %d comments, want 1", len(gh.reviewComments))
	}
}

func TestOrchestrator_ReviewPRByNumber_PropagatesHeadSHALookupError(t *testing.T) {
	gh := &fakeGithubClient{headSHAErr: errors.New("boom")}
	o := NewOrchestrator(&FakeProvider{}, gh, nil, nil, nil)

	if err := o.ReviewPRByNumber(context.Background(), 42, "octo-org", "octo-repo", 7); err == nil {
		t.Fatal("expected error when head SHA lookup fails, got nil")
	}
}

// TestOrchestrator_ReviewPR_RecordsMetrics drives a review through
// FakeProvider (one unit erroring, one returning two findings across
// categories) against a real metrics.Recorder on an isolated registry, and
// asserts all four TECH_DESIGN.md §7 series move as expected.
func TestOrchestrator_ReviewPR_RecordsMetrics(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1), patchFile("b.go", 2)}}
	provider := &FakeProvider{FindingsFunc: func(unit DiffUnit) ([]Finding, error) {
		if unit.File == "a.go" {
			return nil, errors.New("boom")
		}
		return []Finding{
			{File: unit.File, Line: 1, Severity: "error", Category: "bug", Message: "bug in " + unit.File},
			{File: unit.File, Line: 2, Severity: "warning", Category: "style", Message: "style nit in " + unit.File},
		}, nil
	}}

	reg := prometheus.NewRegistry()
	rec := metrics.NewRecorder(reg)
	o := NewOrchestrator(provider, gh, nil, rec, nil)

	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertMetric := func(name, expected string) {
		t.Helper()
		if err := testutil.GatherAndCompare(reg, strings.NewReader(expected), name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	assertMetric("argus_reviews_total", `
# HELP argus_reviews_total Total number of pull request reviews processed.
# TYPE argus_reviews_total counter
argus_reviews_total 1
`)
	assertMetric("argus_findings_total", `
# HELP argus_findings_total Total number of findings posted, by category.
# TYPE argus_findings_total counter
argus_findings_total{category="bug"} 1
argus_findings_total{category="style"} 1
`)
	assertMetric("argus_llm_errors_total", `
# HELP argus_llm_errors_total Total number of LLM provider errors encountered while reviewing diff units.
# TYPE argus_llm_errors_total counter
argus_llm_errors_total 1
`)

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var sampleCount uint64
	found := false
	for _, mf := range families {
		if mf.GetName() != "argus_review_duration_seconds" {
			continue
		}
		found = true
		if len(mf.GetMetric()) == 1 {
			sampleCount = mf.GetMetric()[0].GetHistogram().GetSampleCount()
		}
	}
	if !found {
		t.Fatal("argus_review_duration_seconds not found")
	}
	if sampleCount != 1 {
		t.Fatalf("argus_review_duration_seconds sample count = %d, want 1 (one ReviewPR call)", sampleCount)
	}
}

func TestOrchestrator_ReviewPR_SavesHistoryOnSuccess(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "a bug"},
	}}
	history := &fakeHistoryStore{}

	o := NewOrchestrator(provider, gh, nil, nil, history)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	history.mu.Lock()
	defer history.mu.Unlock()
	if !history.called {
		t.Fatal("expected SaveReview to be called after a successful review")
	}
	want := Record{Repo: "octo-org/octo-repo", PRNumber: 7, HeadSHA: "deadbeef", FindingsCount: 1}
	if history.rec.Repo != want.Repo || history.rec.PRNumber != want.PRNumber ||
		history.rec.HeadSHA != want.HeadSHA || history.rec.FindingsCount != want.FindingsCount {
		t.Fatalf("got record %+v, want %+v (LatencyMS unchecked)", history.rec, want)
	}
	if history.rec.LatencyMS < 0 {
		t.Fatalf("got negative LatencyMS %d", history.rec.LatencyMS)
	}
	if len(history.findings) != 1 || history.findings[0].Message != "a bug" {
		t.Fatalf("got findings %+v, want the one posted finding", history.findings)
	}
}

func TestOrchestrator_ReviewPR_SavesHistoryWithZeroFindings(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	history := &fakeHistoryStore{}

	o := NewOrchestrator(&FakeProvider{}, gh, nil, nil, history)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	history.mu.Lock()
	defer history.mu.Unlock()
	if !history.called {
		t.Fatal("expected SaveReview to be called even when there are no findings")
	}
	if history.rec.FindingsCount != 0 || len(history.findings) != 0 {
		t.Fatalf("got FindingsCount=%d findings=%+v, want zero", history.rec.FindingsCount, history.findings)
	}
}

func TestOrchestrator_ReviewPR_HistorySaveErrorDoesNotFailReview(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	history := &fakeHistoryStore{err: errors.New("boom")}

	o := NewOrchestrator(&FakeProvider{}, gh, nil, nil, history)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("expected a history save error to be logged and swallowed, got: %v", err)
	}
}

func TestOrchestrator_ReviewPR_HistoryNotSavedWhenCreateReviewFails(t *testing.T) {
	gh := &fakeGithubClient{
		files:           []githubapp.PRFile{patchFile("a.go", 1)},
		createReviewErr: errors.New("boom"),
	}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "a bug"},
	}}
	history := &fakeHistoryStore{}

	o := NewOrchestrator(provider, gh, nil, nil, history)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err == nil {
		t.Fatal("expected CreateReview's error to propagate")
	}

	history.mu.Lock()
	defer history.mu.Unlock()
	if history.called {
		t.Fatal("expected SaveReview not to be called when the review wasn't fully posted")
	}
}

func TestOrchestrator_ReviewPR_CheckRun_CleanReviewIsSuccess(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}, createCheckRunID: 99}

	o := NewOrchestrator(&FakeProvider{}, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if !gh.createCheckRunCalled || gh.createCheckRunHeadSHA != "deadbeef" || gh.createCheckRunName != checkRunName {
		t.Fatalf("got CreateCheckRun called=%v headSHA=%q name=%q, want called with deadbeef/%q", gh.createCheckRunCalled, gh.createCheckRunHeadSHA, gh.createCheckRunName, checkRunName)
	}
	if !gh.completeCheckRunCalled || gh.completeCheckRunID != 99 || gh.completeCheckRunConclusion != "success" {
		t.Fatalf("got CompleteCheckRun called=%v id=%d conclusion=%q, want called with id=99 conclusion=success", gh.completeCheckRunCalled, gh.completeCheckRunID, gh.completeCheckRunConclusion)
	}
}

func TestOrchestrator_ReviewPR_CheckRun_FindingsAreNeutral(t *testing.T) {
	gh := &fakeGithubClient{files: []githubapp.PRFile{patchFile("a.go", 1)}}
	provider := &FakeProvider{Findings: []Finding{
		{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "a bug"},
	}}

	o := NewOrchestrator(provider, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.completeCheckRunConclusion != "neutral" {
		t.Fatalf("got conclusion %q, want neutral when findings exist", gh.completeCheckRunConclusion)
	}
	if !strings.Contains(gh.completeCheckRunSummary, "bug") {
		t.Fatalf("got summary %q, want it to mention the bug category", gh.completeCheckRunSummary)
	}
}

func TestOrchestrator_ReviewPR_CheckRun_ErrorIsNeutralReviewUnavailable(t *testing.T) {
	failingGH := &failingListFilesClient{}

	o := NewOrchestrator(&FakeProvider{}, failingGH, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err == nil {
		t.Fatal("expected ListPRFiles error to propagate")
	}

	failingGH.mu.Lock()
	defer failingGH.mu.Unlock()
	if failingGH.completeCheckRunConclusion != "neutral" || failingGH.completeCheckRunTitle != "Review unavailable" {
		t.Fatalf("got conclusion=%q title=%q, want neutral/\"Review unavailable\"", failingGH.completeCheckRunConclusion, failingGH.completeCheckRunTitle)
	}
}

// failingListFilesClient wraps fakeGithubClient to force a ListPRFiles
// error without adding a new field+branch to the shared fake just for this
// one early-failure case.
type failingListFilesClient struct {
	fakeGithubClient
}

func (f *failingListFilesClient) ListPRFiles(_ context.Context, _ int64, _, _ string, _ int) ([]githubapp.PRFile, error) {
	return nil, errors.New("boom")
}

func TestOrchestrator_ReviewPR_CheckRun_CreateFailureSkipsComplete(t *testing.T) {
	gh := &fakeGithubClient{
		files:             []githubapp.PRFile{patchFile("a.go", 1)},
		createCheckRunErr: errors.New("no checks permission"),
	}

	o := NewOrchestrator(&FakeProvider{}, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("expected a check-run creation failure to be best-effort, got: %v", err)
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.completeCheckRunCalled {
		t.Fatal("expected CompleteCheckRun not to be called when CreateCheckRun failed")
	}
}

func TestOrchestrator_ReviewPR_CheckRun_CompleteFailureDoesNotFailReview(t *testing.T) {
	gh := &fakeGithubClient{
		files:               []githubapp.PRFile{patchFile("a.go", 1)},
		completeCheckRunErr: errors.New("boom"),
	}

	o := NewOrchestrator(&FakeProvider{}, gh, nil, nil, nil)
	if err := o.ReviewPR(context.Background(), 42, "octo-org", "octo-repo", 7, "deadbeef"); err != nil {
		t.Fatalf("expected a check-run completion failure to be best-effort, got: %v", err)
	}
}

func TestCheckRunResult(t *testing.T) {
	tests := []struct {
		name                            string
		reviewErr                       error
		findings                        []Finding
		reviewedFiles, totalFiles       int
		wantConclusion, wantTitleSubstr string
	}{
		{
			name:            "review error is neutral and unavailable",
			reviewErr:       errors.New("list PR files: boom"),
			wantConclusion:  "neutral",
			wantTitleSubstr: "Review unavailable",
		},
		{
			name:            "no findings is success",
			findings:        nil,
			reviewedFiles:   3,
			totalFiles:      3,
			wantConclusion:  "success",
			wantTitleSubstr: "No findings",
		},
		{
			name: "findings without error severity is neutral, not needs-attention",
			findings: []Finding{
				{File: "a.go", Line: 1, Severity: "warning", Category: "style", Message: "nit"},
			},
			reviewedFiles:   1,
			totalFiles:      1,
			wantConclusion:  "neutral",
			wantTitleSubstr: "1 findings",
		},
		{
			name: "findings with error severity still neutral, never failure",
			findings: []Finding{
				{File: "a.go", Line: 1, Severity: "error", Category: "bug", Message: "bad bug"},
			},
			reviewedFiles:   1,
			totalFiles:      1,
			wantConclusion:  "neutral",
			wantTitleSubstr: "1 findings",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conclusion, title, summary := checkRunResult(tt.reviewErr, tt.findings, tt.reviewedFiles, tt.totalFiles)
			if conclusion != tt.wantConclusion {
				t.Fatalf("got conclusion %q, want %q", conclusion, tt.wantConclusion)
			}
			if !strings.Contains(title, tt.wantTitleSubstr) {
				t.Fatalf("got title %q, want it to contain %q", title, tt.wantTitleSubstr)
			}
			if summary == "" {
				t.Fatal("got empty summary")
			}
		})
	}

	t.Run("verdict reflects error-severity findings in the summary text", func(t *testing.T) {
		_, _, cleanSummary := checkRunResult(nil, []Finding{{Severity: "warning", Category: "style"}}, 1, 1)
		if !strings.Contains(cleanSummary, "looks good") {
			t.Fatalf("got summary %q, want it to say looks good with no error-severity findings", cleanSummary)
		}

		_, _, badSummary := checkRunResult(nil, []Finding{{Severity: "error", Category: "bug"}}, 1, 1)
		if !strings.Contains(badSummary, "needs attention") {
			t.Fatalf("got summary %q, want it to say needs attention with an error-severity finding", badSummary)
		}
	})
}
