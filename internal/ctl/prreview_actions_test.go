package ctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type fakePRReviewActionGH struct {
	pr              *PullRequestInfo
	authLogin       string
	reviews         []Review
	reviewComments  []ReviewComment
	listCommentsErr error
	deleteErr       error
	submitErr       error
	added           []string
	removed         []string
	deletedIDs      []int64
	createdReqs     []CreatePullReviewRequest
	submittedEvents []SubmitPullReviewEventRequest
	submittedIDs    []int64
}

func (f *fakePRReviewActionGH) GetPullRequest(context.Context, int) (*PullRequestInfo, error) {
	return f.pr, nil
}

func (f *fakePRReviewActionGH) GetAuthenticatedUser(context.Context) (string, error) {
	return f.authLogin, nil
}

func (f *fakePRReviewActionGH) ListPullReviews(context.Context, int) ([]Review, error) {
	return f.reviews, nil
}

func (f *fakePRReviewActionGH) ListReviewComments(context.Context, int, int64) ([]ReviewComment, error) {
	if f.listCommentsErr != nil {
		return nil, f.listCommentsErr
	}
	return f.reviewComments, nil
}

func (f *fakePRReviewActionGH) AddLabels(_ context.Context, _ int, labels []string) error {
	f.added = append(f.added, labels...)
	return nil
}

func (f *fakePRReviewActionGH) RemoveLabel(_ context.Context, _ int, label string) error {
	f.removed = append(f.removed, label)
	return nil
}

func (f *fakePRReviewActionGH) CreatePullReview(_ context.Context, prNum int, req CreatePullReviewRequest) (*Review, error) {
	f.createdReqs = append(f.createdReqs, req)
	state := req.Event
	if state == "" {
		state = "PENDING"
	}
	return &Review{
		ID:      123,
		State:   state,
		Body:    req.Body,
		HTMLURL: fmt.Sprintf("https://github.com/o/r/pull/%d#pullrequestreview-123", prNum),
	}, nil
}

func (f *fakePRReviewActionGH) DeletePendingPullReview(_ context.Context, _ int, reviewID int64) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deletedIDs = append(f.deletedIDs, reviewID)
	return nil
}

func (f *fakePRReviewActionGH) SubmitPendingPullReview(_ context.Context, prNum int, reviewID int64, req SubmitPullReviewEventRequest) (*Review, error) {
	if f.submitErr != nil {
		return nil, f.submitErr
	}
	f.submittedIDs = append(f.submittedIDs, reviewID)
	f.submittedEvents = append(f.submittedEvents, req)
	state := "COMMENTED"
	switch req.Event {
	case "APPROVE":
		state = "APPROVED"
	case "REQUEST_CHANGES":
		state = "CHANGES_REQUESTED"
	}
	return &Review{
		ID:      reviewID,
		State:   state,
		Body:    req.Body,
		HTMLURL: fmt.Sprintf("https://github.com/o/r/pull/%d#pullrequestreview-%d", prNum, reviewID),
	}, nil
}

func TestPRReviewActionsClaimReleaseAndSubmitModes(t *testing.T) {
	ctx := context.Background()
	defaultLabels := LabelsConfig{}.WithDefaults()

	// Claim rejection branches.
	if err := ClaimPRReview(ctx, &fakePRReviewActionGH{}, 0, "owner", nil, defaultLabels); err == nil {
		t.Fatal("expected pr<=0 error")
	}
	for _, tc := range []struct {
		name string
		pr   PullRequestInfo
	}{
		{"closed", PullRequestInfo{Number: 36, State: "closed", User: GitHubUser{Login: "neonstalwart"}}},
		{"draft", PullRequestInfo{Number: 36, State: "open", Draft: true, User: GitHubUser{Login: "neonstalwart"}}},
		{"untrusted", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE"}},
		{"already claimed", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: DefaultLabelReviewInProgress}}}},
		{"needs human", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: DefaultLabelNeedsHumanReview}}}},
	} {
		if err := ClaimPRReview(ctx, &fakePRReviewActionGH{pr: &tc.pr}, 36, "neonstalwart", nil, defaultLabels); err == nil {
			t.Errorf("ClaimPRReview(%s) expected error", tc.name)
		}
	}

	// Claim and release enforce label scoping (including custom labels).
	gh := &fakePRReviewActionGH{
		pr:        &PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}},
		authLogin: "neonstalwart",
	}
	if err := ClaimPRReview(ctx, gh, 36, "neonstalwart", nil, defaultLabels); err != nil {
		t.Fatalf("ClaimPRReview: %v", err)
	}
	if !reflect.DeepEqual(gh.added, []string{DefaultLabelReviewInProgress}) {
		t.Fatalf("added = %v", gh.added)
	}
	if err := ReleasePRReview(ctx, gh, 36, defaultLabels); err != nil {
		t.Fatalf("ReleasePRReview: %v", err)
	}
	if !reflect.DeepEqual(gh.removed, []string{DefaultLabelReviewInProgress}) {
		t.Fatalf("removed = %v", gh.removed)
	}
	customLabels := LabelsConfig{ReviewInProgress: "rev:active", NeedsHumanReview: "rev:human"}
	gh.added = nil
	gh.removed = nil
	if err := ClaimPRReview(ctx, gh, 36, "neonstalwart", nil, customLabels); err != nil {
		t.Fatalf("ClaimPRReview custom: %v", err)
	}
	if err := ReleasePRReview(ctx, gh, 36, customLabels); err != nil {
		t.Fatalf("ReleasePRReview custom: %v", err)
	}
	if !reflect.DeepEqual(gh.added, []string{"rev:active"}) || !reflect.DeepEqual(gh.removed, []string{"rev:active"}) {
		t.Fatalf("custom claim/release labels = added:%v removed:%v", gh.added, gh.removed)
	}

	// artifact mode, invalid SHA, and approve with inline comments refuse posting.
	if _, err := SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 1, Mode: "artifact", Verdict: "comment", Body: "hi",
	}); err == nil || !strings.Contains(err.Error(), "artifact") {
		t.Fatalf("expected artifact mode refusal, got %v", err)
	}
	if _, err := SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 1, Mode: "draft", Verdict: "approve", Body: "LGTM",
		Comments: []PullReviewCommentInput{{Path: "a.go", Line: 1, Side: "RIGHT", Body: "nit"}},
	}); err == nil || !strings.Contains(err.Error(), "approve") || !strings.Contains(err.Error(), "inline comments") {
		t.Fatalf("expected approve-with-comments refusal, got %v", err)
	}
	if len(gh.createdReqs) != 0 {
		t.Fatalf("expected no reviews created on refused submit, got %d", len(gh.createdReqs))
	}
	if _, err := SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "not-hex!", Round: 1, Mode: "draft", Verdict: "comment", Body: "hi",
	}); err == nil || !strings.Contains(err.Error(), "head-sha") {
		t.Fatalf("expected invalid head-sha error, got %v", err)
	}
	// Closed/draft/needs-human/untrusted PR rejected in SubmitPRReview.
	for _, tc := range []struct {
		name string
		pr   PullRequestInfo
	}{
		{"closed", PullRequestInfo{Number: 36, State: "closed", User: GitHubUser{Login: "neonstalwart"}}},
		{"draft", PullRequestInfo{Number: 36, State: "open", Draft: true, User: GitHubUser{Login: "neonstalwart"}}},
		{"needs human", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: DefaultLabelNeedsHumanReview}}}},
		{"untrusted", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE"}},
	} {
		if _, err := SubmitPRReview(ctx, &fakePRReviewActionGH{pr: &tc.pr, authLogin: "neonstalwart"}, SubmitPRReviewOptions{
			PRNum: 36, HeadSHA: "abc1234", Round: 1, Mode: "draft", Verdict: "comment", Body: "hi", RepoOwner: "neonstalwart",
		}); err == nil {
			t.Errorf("SubmitPRReview(%s) expected error", tc.name)
		}
	}

	// draft mode defers when an unsubmitted PENDING draft already exists for auth user.
	gh.reviews = []Review{{ID: 88, State: "PENDING", User: GitHubUser{Login: "neonstalwart"}}}
	res, err := SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 2, Mode: "draft", Verdict: "request-changes", Body: "Fix bug", RepoOwner: "neonstalwart",
	})
	if err != nil || res.Posted || res.DeferredPendingID != 88 || len(gh.createdReqs) != 0 || res.DeprecationWarning == "" {
		t.Fatalf("expected PENDING draft deferral with deprecation warning, got res=%+v err=%v created=%d", res, err, len(gh.createdReqs))
	}

	// draft mode strips nested DefaultAgentMarker (body + inline comments) and duplicate reviewer markers without extra blank lines.
	gh.reviews = nil
	nestedMarker := "<!-- review-panel-ctl-" + DefaultAgentMarker + "agent -->"
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum:     36,
		HeadSHA:   "abc1234",
		Round:     2,
		Mode:      "draft",
		Verdict:   "request-changes",
		Body:      "Fix bug\n" + nestedMarker + "\n<!-- review-panel-ctl-reviewer head=old1234 round=1 -->",
		Comments:  []PullReviewCommentInput{{Path: "a.go", Line: 1, Body: "Note " + nestedMarker}},
		RepoOwner: "neonstalwart",
	})
	if err != nil || !res.Posted || res.Event != "PENDING" || res.DeprecationWarning == "" {
		t.Fatalf("draft post = (%+v, %v)", res, err)
	}
	req := gh.createdReqs[0]
	if req.Event != "" || req.CommitID != "abc1234" ||
		strings.Contains(req.Body, DefaultAgentMarker) ||
		strings.Contains(req.Body, "old1234") ||
		strings.Contains(req.Body, "\n\n\n") ||
		strings.Contains(req.Comments[0].Body, DefaultAgentMarker) ||
		req.Body != "Fix bug\n\n<!-- review-panel-ctl-reviewer head=abc1234 round=2 -->" {
		t.Fatalf("unexpected sanitized draft payload: %+v", req)
	}

	// auto mode on self-authored PR downgrades REQUEST_CHANGES/APPROVE to COMMENT and sets DefaultAgentMarker only on approve.
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 2, Mode: "auto", Verdict: "approve", Body: "Clean!", RepoOwner: "neonstalwart",
	})
	if err != nil || !res.Posted || res.Event != "COMMENT" || res.DeprecationWarning != "" {
		t.Fatalf("self-authored auto approve = (%+v, %v)", res, err)
	}
	req = gh.createdReqs[1]
	if req.Event != "COMMENT" || !strings.Contains(req.Body, DefaultAgentMarker) {
		t.Fatalf("unexpected self-authored approve payload: %+v", req)
	}

	// auto mode on another author's PR preserves REQUEST_CHANGES.
	gh.pr.User.Login = "teammate"
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 1, Mode: "auto", Verdict: "request-changes", Body: "Needs test",
	})
	if err != nil || !res.Posted || res.Event != "REQUEST_CHANGES" {
		t.Fatalf("non-self auto request-changes = (%+v, %v)", res, err)
	}

	// artifact mode with ConfirmInteractive=true posts directly with reviewer/agent markers.
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 1, Mode: "artifact", ConfirmInteractive: true, Verdict: "approve", Body: "Looks good",
	})
	if err != nil || !res.Posted || res.Event != "APPROVE" || res.DeprecationWarning != "" {
		t.Fatalf("interactive artifact approve = (%+v, %v)", res, err)
	}
	req = gh.createdReqs[len(gh.createdReqs)-1]
	if req.Event != "APPROVE" || !strings.Contains(req.Body, DefaultAgentMarker) || !strings.Contains(req.Body, "head=abc1234 round=1") {
		t.Fatalf("unexpected interactive artifact payload: %+v", req)
	}

	// deprecated draft mode with ConfirmInteractive=true skips PENDING handling and posts a live event with the deprecation warning.
	gh.reviews = []Review{{ID: 99, State: "PENDING", User: GitHubUser{Login: "neonstalwart"}}}
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 2, Mode: "draft", ConfirmInteractive: true, Verdict: "approve", Body: "Ship it",
	})
	if err != nil || !res.Posted || res.Event != "APPROVE" || res.DeferredPendingID != 0 || res.ReplacedPendingID != 0 || res.DeprecationWarning == "" {
		t.Fatalf("interactive draft approve = (%+v, %v)", res, err)
	}
	req = gh.createdReqs[len(gh.createdReqs)-1]
	if req.Event != "APPROVE" || !strings.Contains(req.Body, DefaultAgentMarker) || !strings.Contains(req.Body, "head=abc1234 round=2") || len(gh.deletedIDs) != 0 {
		t.Fatalf("unexpected interactive draft payload: %+v deleted=%v", req, gh.deletedIDs)
	}
	gh.reviews = nil
}

func TestPRReviewSubmitCommentURLsReplaceDraftAndPublish(t *testing.T) {
	ctx := context.Background()

	// Draft mode returns review HTMLURL + inline comment URLs.
	gh := &fakePRReviewActionGH{
		pr:        &PullRequestInfo{Number: 18, State: "open", User: GitHubUser{Login: "neonstalwart"}, Head: PullRequestHead{SHA: "abc1234"}},
		authLogin: "neonstalwart",
		reviewComments: []ReviewComment{
			{ID: 901, Path: "internal/daemon/notes.go", Line: 80, HTMLURL: "https://github.com/o/r/pull/18#discussion_r901"},
		},
	}
	res, err := SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 18, HeadSHA: "abc1234", Round: 1, Mode: "draft", Verdict: "request-changes",
		Body:      "Summary",
		Comments:  []PullReviewCommentInput{{Path: "internal/daemon/notes.go", Line: 80, Side: "RIGHT", Body: "Cap notes"}},
		RepoOwner: "neonstalwart",
	})
	if err != nil || !res.Posted || res.HTMLURL != "https://github.com/o/r/pull/18#pullrequestreview-123" ||
		len(res.Comments) != 1 || res.Comments[0].HTMLURL != "https://github.com/o/r/pull/18#discussion_r901" {
		t.Fatalf("draft with comment URLs = (%+v, %v)", res, err)
	}

	// Comment list failure populates CommentsWarning without failing the already-created review.
	gh.listCommentsErr = errors.New("temporary 502")
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 18, HeadSHA: "abc1234", Round: 1, Mode: "draft", Verdict: "comment",
		Body:      "Summary",
		Comments:  []PullReviewCommentInput{{Path: "a.go", Line: 1, Body: "Note"}},
		RepoOwner: "neonstalwart",
	})
	if err != nil || !res.Posted || res.ReviewID != 123 || !strings.Contains(res.CommentsWarning, "temporary 502") {
		t.Fatalf("expected graceful CommentsWarning, got (%+v, %v)", res, err)
	}
	gh.listCommentsErr = nil

	// ReplaceDraft=false defers and includes existing draft HTMLURL; ReplaceDraft=true deletes and recreates.
	gh.reviews = []Review{{
		ID:      88,
		State:   "PENDING",
		Body:    "Old draft\n\n<!-- review-panel-ctl-reviewer head=abc1234 round=1 -->",
		HTMLURL: "https://github.com/o/r/pull/18#pullrequestreview-88",
		User:    GitHubUser{Login: "neonstalwart"},
	}}
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 18, HeadSHA: "abc1234", Round: 1, Mode: "draft", Verdict: "comment", Body: "New", RepoOwner: "neonstalwart",
	})
	if err != nil || res.Posted || res.DeferredPendingID != 88 || res.HTMLURL != "https://github.com/o/r/pull/18#pullrequestreview-88" || len(gh.deletedIDs) != 0 {
		t.Fatalf("expected deferral with HTMLURL, got (%+v, %v) deleted=%v", res, err, gh.deletedIDs)
	}
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 18, HeadSHA: "abc1234", Round: 1, Mode: "draft", Verdict: "comment", Body: "New", ReplaceDraft: true, RepoOwner: "neonstalwart",
	})
	if err != nil || !res.Posted || res.ReplacedPendingID != 88 || !reflect.DeepEqual(gh.deletedIDs, []int64{88}) {
		t.Fatalf("expected replace-draft delete+recreate, got (%+v, %v) deleted=%v", res, err, gh.deletedIDs)
	}

	// PublishPendingPRReview rejects artifact mode and missing/non-pending/foreign-owned reviews.
	if _, err := PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, Mode: "artifact", Verdict: "comment",
	}); err == nil || !strings.Contains(err.Error(), "artifact") {
		t.Fatalf("expected artifact refusal, got %v", err)
	}
	for _, tc := range []struct {
		name string
		pr   PullRequestInfo
	}{
		{"closed", PullRequestInfo{Number: 18, State: "closed", User: GitHubUser{Login: "neonstalwart"}}},
		{"draft", PullRequestInfo{Number: 18, State: "open", Draft: true, User: GitHubUser{Login: "neonstalwart"}}},
		{"needs human", PullRequestInfo{Number: 18, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: DefaultLabelNeedsHumanReview}}}},
		{"untrusted", PullRequestInfo{Number: 18, State: "open", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE"}},
	} {
		if _, err := PublishPendingPRReview(ctx, &fakePRReviewActionGH{pr: &tc.pr, authLogin: "neonstalwart"}, PublishPRReviewOptions{
			PRNum: 18, Mode: "draft", Verdict: "comment", RepoOwner: "neonstalwart",
		}); err == nil {
			t.Errorf("PublishPendingPRReview(%s) expected error", tc.name)
		}
	}
	if _, err := PublishPendingPRReview(ctx, &fakePRReviewActionGH{pr: gh.pr, authLogin: "neonstalwart"}, PublishPRReviewOptions{
		PRNum: 18, Mode: "draft", Verdict: "comment",
	}); err == nil || !strings.Contains(err.Error(), "no PENDING draft") {
		t.Fatalf("expected missing draft error, got %v", err)
	}
	foreignGH := &fakePRReviewActionGH{
		pr:        gh.pr,
		authLogin: "neonstalwart",
		reviews: []Review{
			{ID: 71, State: "COMMENTED", User: GitHubUser{Login: "neonstalwart"}},
			{ID: 72, State: "PENDING", User: GitHubUser{Login: "other"}},
		},
	}
	if _, err := PublishPendingPRReview(ctx, foreignGH, PublishPRReviewOptions{
		PRNum: 18, ReviewID: 71, Mode: "draft", Verdict: "comment",
	}); err == nil || !strings.Contains(err.Error(), "not PENDING") {
		t.Fatalf("expected non-PENDING error, got %v", err)
	}
	if _, err := PublishPendingPRReview(ctx, foreignGH, PublishPRReviewOptions{
		PRNum: 18, ReviewID: 72, Mode: "draft", Verdict: "comment",
	}); err == nil || !strings.Contains(err.Error(), "owned by") {
		t.Fatalf("expected foreign-owner error, got %v", err)
	}

	// Self-authored publish downgrades request-changes to COMMENT and strips DefaultAgentMarker; preserves draft marker.
	pubRes, err := PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, Mode: "draft", Verdict: "request-changes", RepoOwner: "neonstalwart",
	})
	if err != nil || pubRes.ReviewID != 88 || pubRes.Event != "COMMENT" || pubRes.State != "COMMENTED" ||
		pubRes.HTMLURL != "https://github.com/o/r/pull/18#pullrequestreview-88" || pubRes.DeprecationWarning != PublishPendingDeprecationWarning {
		t.Fatalf("self-authored publish request-changes = (%+v, %v)", pubRes, err)
	}
	ev := gh.submittedEvents[0]
	if ev.Event != "COMMENT" || strings.Contains(ev.Body, DefaultAgentMarker) || ev.Body != "Old draft\n\n<!-- review-panel-ctl-reviewer head=abc1234 round=1 -->" {
		t.Fatalf("unexpected self-authored publish body/event: %+v", ev)
	}

	// Publishing as approve fails when pending draft has inline comments, and fails closed if listing comments errors.
	if _, err := PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, ReviewID: 88, Mode: "draft", Verdict: "approve", Body: "Looks great!", RepoOwner: "neonstalwart",
	}); err == nil || !strings.Contains(err.Error(), "inline comment") {
		t.Fatalf("expected approve-with-comments publish refusal, got %v", err)
	}
	gh.listCommentsErr = errors.New("boom")
	if _, err := PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, ReviewID: 88, Mode: "draft", Verdict: "approve", Body: "Looks great!", RepoOwner: "neonstalwart",
	}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected fail-closed comment check error on approve, got %v", err)
	}
	gh.listCommentsErr = nil
	gh.reviewComments = nil

	// Self-authored approve downgrades to COMMENT and appends DefaultAgentMarker.
	pubRes, err = PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, ReviewID: 88, Mode: "draft", Verdict: "approve", Body: "Looks great!", RepoOwner: "neonstalwart",
	})
	if err != nil || pubRes.Event != "COMMENT" || !strings.Contains(gh.submittedEvents[1].Body, DefaultAgentMarker) {
		t.Fatalf("self-authored publish approve = (%+v, %v) event=%+v", pubRes, err, gh.submittedEvents[1])
	}

	// Non-self publish preserves REQUEST_CHANGES and APPROVE.
	gh.pr.User.Login = "teammate"
	pubRes, err = PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, Mode: "draft", Verdict: "request-changes",
	})
	if err != nil || pubRes.Event != "REQUEST_CHANGES" || gh.submittedEvents[2].Event != "REQUEST_CHANGES" {
		t.Fatalf("non-self publish request-changes = (%+v, %v)", pubRes, err)
	}
	pubRes, err = PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, Mode: "draft", Verdict: "approve", Body: "LGTM",
	})
	if err != nil || pubRes.Event != "APPROVE" || !strings.Contains(gh.submittedEvents[3].Body, DefaultAgentMarker) {
		t.Fatalf("non-self publish approve = (%+v, %v)", pubRes, err)
	}

	// PublishPendingPRReview emits deprecation warning in auto mode as well.
	pubAutoRes, err := PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, Mode: "auto", Verdict: "comment",
	})
	if err != nil || pubAutoRes.DeprecationWarning != PublishPendingDeprecationWarning {
		t.Fatalf("auto-mode publish deprecation = (%+v, %v)", pubAutoRes, err)
	}
}

func TestReadBoundedScratchFile(t *testing.T) {
	scratchRoot := t.TempDir()
	outside := t.TempDir()

	valid := filepath.Join(scratchRoot, "body.md")
	if err := os.WriteFile(valid, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadBoundedScratchFile([]string{scratchRoot}, valid, 10)
	if err != nil || string(got) != "hello" {
		t.Fatalf("valid read = (%q, %v)", got, err)
	}

	big := filepath.Join(scratchRoot, "big.md")
	if err := os.WriteFile(big, []byte("0123456789ABCDEF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{scratchRoot}, big, 10); err == nil || !strings.Contains(err.Error(), "exceeds max size") {
		t.Fatalf("expected size cap error, got %v", err)
	}

	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{scratchRoot}, outsideFile, 100); err == nil {
		t.Fatal("expected outside file rejection")
	}

	sym := filepath.Join(scratchRoot, "link.md")
	if err := os.Symlink(outsideFile, sym); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{scratchRoot}, sym, 100); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink rejection, got %v", err)
	}

	// Symlinked scratch root, symlinked state-dir ancestor, and symlinked intermediate subdir must be refused.
	symRoot := filepath.Join(t.TempDir(), "sym-root")
	if err := os.Symlink(outside, symRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{symRoot}, filepath.Join(symRoot, "secret.txt"), 100); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlinked scratch root rejection, got %v", err)
	}
	fakeRepo := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(fakeRepo, ".autoworker")); err != nil {
		t.Fatal(err)
	}
	repoScratch := filepath.Join(fakeRepo, ".autoworker", "review-scratch")
	if err := os.MkdirAll(filepath.Join(outside, "review-scratch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "review-scratch", "body.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{repoScratch}, filepath.Join(repoScratch, "body.md"), 100); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlinked .autoworker ancestor rejection, got %v", err)
	}
	symSub := filepath.Join(scratchRoot, "sub")
	if err := os.Symlink(outside, symSub); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{scratchRoot}, filepath.Join(symSub, "secret.txt"), 100); err == nil || (!strings.Contains(err.Error(), "symlink") && !strings.Contains(err.Error(), "must reside inside an allowed scratch directory")) {
		t.Fatalf("expected symlinked intermediate subdir rejection, got %v", err)
	}

	// Earlier invalid/symlinked root must not block a valid subsequent root.
	if got, err := ReadBoundedScratchFile([]string{symRoot, scratchRoot}, valid, 10); err != nil || string(got) != "hello" {
		t.Fatalf("expected valid second root to succeed after invalid first root, got (%q, %v)", got, err)
	}

	// Resolved root mixed with symlink-aliased file path (like /private/var vs /var) succeeds via os.SameFile.
	resolvedRoot, err := filepath.EvalSymlinks(scratchRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ReadBoundedScratchFile([]string{resolvedRoot}, valid, 10); err != nil || string(got) != "hello" {
		t.Fatalf("expected SameFile walk to accept resolved root + un-eval'd path, got (%q, %v)", got, err)
	}

	// SubmitPRReview enforces body size cap directly.
	oversized := strings.Repeat("a", DefaultMaxReviewPayloadBytes+1)
	if _, err := SubmitPRReview(context.Background(), &fakePRReviewActionGH{}, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 1, Mode: "draft", Verdict: "comment", Body: oversized,
	}); err == nil || !strings.Contains(err.Error(), "exceeds max size") {
		t.Fatalf("expected oversized body rejection, got %v", err)
	}
}

func TestSubmitPRReviewWithBotActorLoginAndCustomMarkers(t *testing.T) {
	gh := &fakePRReviewActionGH{
		pr: &PullRequestInfo{
			Number: 7,
			State:  "open",
			User:   GitHubUser{Login: "builder[bot]"},
			Head:   PullRequestHead{SHA: "abc1234"},
		},
		authLogin: "should-not-matter",
	}
	res, err := SubmitPRReview(context.Background(), gh, SubmitPRReviewOptions{
		PRNum:                 7,
		HeadSHA:               "abc1234",
		Round:                 1,
		Mode:                  "auto",
		Verdict:               "request-changes",
		Body:                  "Please fix <!-- custom-agent --> <!-- old-rev head=aaa1111 round=1 -->",
		Comments:              []PullReviewCommentInput{{Path: "a.go", Line: 1, Body: "Fix <!-- custom-agent -->"}},
		RepoOwner:             "owner",
		AllowedAuthors:        []string{"builder[bot]"},
		ActorLogin:            "reviewer[bot]",
		AgentMarker:           "<!-- custom-agent -->",
		ReviewerMarkerPrefix:  "old-rev",
		LabelNeedsHumanReview: "custom:human",
	})
	if err != nil {
		t.Fatalf("SubmitPRReview bot: %v", err)
	}
	if res.Event != "REQUEST_CHANGES" {
		t.Fatalf("event = %q, want REQUEST_CHANGES for distinct bot actor", res.Event)
	}
	if len(gh.createdReqs) != 1 {
		t.Fatalf("expected 1 review request, got %d", len(gh.createdReqs))
	}
	req := gh.createdReqs[0]
	if strings.Contains(req.Body, "<!-- custom-agent -->") || !strings.Contains(req.Body, "<!-- old-rev head=abc1234 round=1 -->") {
		t.Fatalf("unexpected review body: %q", req.Body)
	}
	if strings.Contains(req.Comments[0].Body, "<!-- custom-agent -->") {
		t.Fatalf("expected custom agent marker stripped from inline comment: %q", req.Comments[0].Body)
	}
}

type fakePRMergeGH struct {
	pr            *PullRequestInfo
	authLogin     string
	reviews       []Review
	checks        *CommitCheckSummary
	files         []PullRequestFile
	listFilesErr  error
	mergeResp     *MergePullRequestResponse
	mergeErr      error
	deleteErr     error
	mergeReqs     []MergePullRequestRequest
	deletedBranch []string
	removedLabels []string
}

func (f *fakePRMergeGH) GetPullRequest(context.Context, int) (*PullRequestInfo, error) {
	return f.pr, nil
}

func (f *fakePRMergeGH) GetAuthenticatedUser(context.Context) (string, error) {
	return f.authLogin, nil
}

func (f *fakePRMergeGH) ListPullReviews(context.Context, int) ([]Review, error) {
	return f.reviews, nil
}

func (f *fakePRMergeGH) InspectCommitChecks(context.Context, string) (*CommitCheckSummary, error) {
	if f.checks == nil {
		return &CommitCheckSummary{}, nil
	}
	return f.checks, nil
}

func (f *fakePRMergeGH) ListPullFiles(context.Context, int) ([]PullRequestFile, error) {
	if f.listFilesErr != nil {
		return nil, f.listFilesErr
	}
	return f.files, nil
}

func (f *fakePRMergeGH) MergePullRequest(_ context.Context, _ int, req MergePullRequestRequest) (*MergePullRequestResponse, error) {
	f.mergeReqs = append(f.mergeReqs, req)
	if f.mergeErr != nil {
		return nil, f.mergeErr
	}
	if f.mergeResp != nil {
		return f.mergeResp, nil
	}
	return &MergePullRequestResponse{SHA: "deadbeef1234", Merged: true, Message: "Pull Request successfully merged"}, nil
}

func (f *fakePRMergeGH) DeleteBranch(_ context.Context, branch string) error {
	f.deletedBranch = append(f.deletedBranch, branch)
	return f.deleteErr
}

func (f *fakePRMergeGH) RemoveLabel(_ context.Context, _ int, label string) error {
	f.removedLabels = append(f.removedLabels, label)
	return nil
}

func TestMergePR(t *testing.T) {
	ctx := context.Background()
	mergeableTrue := true
	mergeableFalse := false
	basePR := func() *PullRequestInfo {
		return &PullRequestInfo{
			Number:            18,
			State:             "open",
			HTMLURL:           "https://github.com/neonstalwart/review-panel/pull/18",
			User:              GitHubUser{Login: "neonstalwart"},
			AuthorAssociation: "OWNER",
			Head: PullRequestHead{
				SHA:  "abc1234",
				Ref:  "auto/issue-18",
				Repo: &PullRequestRepo{FullName: "neonstalwart/review-panel"},
			},
			Base: PullRequestBase{
				SHA:  "0001112",
				Ref:  "main",
				Repo: &PullRequestRepo{FullName: "neonstalwart/review-panel"},
			},
			Mergeable:      &mergeableTrue,
			MergeableState: "clean",
		}
	}

	// Input validation.
	for _, tc := range []struct {
		name string
		opts MergePROptions
	}{
		{"invalid pr", MergePROptions{PRNum: 0, HeadSHA: "abc1234"}},
		{"missing sha", MergePROptions{PRNum: 18}},
		{"invalid sha", MergePROptions{PRNum: 18, HeadSHA: "not-a-sha"}},
		{"invalid method", MergePROptions{PRNum: 18, HeadSHA: "abc1234", Method: "fast-forward"}},
	} {
		if _, err := MergePR(ctx, &fakePRMergeGH{pr: basePR(), authLogin: "neonstalwart"}, tc.opts); err == nil {
			t.Errorf("MergePR(%s) expected error", tc.name)
		}
	}

	// PR eligibility rejections.
	closed := basePR()
	closed.State = "closed"
	merged := basePR()
	merged.State = "closed"
	merged.Merged = true
	draft := basePR()
	draft.Draft = true
	untrusted := basePR()
	untrusted.User.Login = "stranger"
	untrusted.AuthorAssociation = "NONE"
	conflictBool := basePR()
	conflictBool.Mergeable = &mergeableFalse
	conflictDirty := basePR()
	conflictDirty.MergeableState = "dirty"
	for _, tc := range []struct {
		name string
		pr   *PullRequestInfo
		sha  string
	}{
		{"closed", closed, "abc1234"},
		{"merged", merged, "abc1234"},
		{"draft", draft, "abc1234"},
		{"untrusted", untrusted, "abc1234"},
		{"sha mismatch", basePR(), "def5678"},
		{"mergeable false", conflictBool, "abc1234"},
		{"mergeable dirty", conflictDirty, "abc1234"},
	} {
		gh := &fakePRMergeGH{pr: tc.pr, authLogin: "neonstalwart"}
		if _, err := MergePR(ctx, gh, MergePROptions{PRNum: 18, HeadSHA: tc.sha, RepoOwner: "neonstalwart"}); err == nil {
			t.Errorf("MergePR(%s) expected error", tc.name)
		}
		if len(gh.mergeReqs) != 0 {
			t.Errorf("MergePR(%s) unexpectedly called MergePullRequest", tc.name)
		}
	}

	// Unpublished owned PENDING draft review blocks merge; foreign PENDING draft does not.
	ghOwnedDraft := &fakePRMergeGH{
		pr:        basePR(),
		authLogin: "neonstalwart",
		reviews:   []Review{{ID: 91, State: "PENDING", User: GitHubUser{Login: "neonstalwart"}}},
	}
	if _, err := MergePR(ctx, ghOwnedDraft, MergePROptions{PRNum: 18, HeadSHA: "abc1234", RepoOwner: "neonstalwart"}); err == nil || !strings.Contains(err.Error(), "#91") {
		t.Fatalf("expected owned PENDING draft rejection naming #91, got %v", err)
	}
	ghForeignDraft := &fakePRMergeGH{
		pr:        basePR(),
		authLogin: "neonstalwart",
		reviews:   []Review{{ID: 92, State: "PENDING", User: GitHubUser{Login: "other"}}},
	}
	if res, err := MergePR(ctx, ghForeignDraft, MergePROptions{PRNum: 18, HeadSHA: "abc1234", RepoOwner: "neonstalwart"}); err != nil || !res.Merged {
		t.Fatalf("expected foreign PENDING draft ignored, got (%+v, %v)", res, err)
	}

	// Failing checks block merge; pending checks block unless AllowPending=true.
	ghFail := &fakePRMergeGH{pr: basePR(), authLogin: "neonstalwart", checks: &CommitCheckSummary{Failed: []string{"unit"}}}
	if _, err := MergePR(ctx, ghFail, MergePROptions{PRNum: 18, HeadSHA: "abc1234", AllowPending: true, RepoOwner: "neonstalwart"}); err == nil || !strings.Contains(err.Error(), "unit") {
		t.Fatalf("expected failing check rejection, got %v", err)
	}
	ghPending := &fakePRMergeGH{pr: basePR(), authLogin: "neonstalwart", checks: &CommitCheckSummary{Pending: []string{"ci/build"}}}
	if _, err := MergePR(ctx, ghPending, MergePROptions{PRNum: 18, HeadSHA: "abc1234", RepoOwner: "neonstalwart"}); err == nil || !strings.Contains(err.Error(), "allow-pending") {
		t.Fatalf("expected pending check rejection mentioning allow-pending, got %v", err)
	}
	if res, err := MergePR(ctx, ghPending, MergePROptions{PRNum: 18, HeadSHA: "abc1234", AllowPending: true, RepoOwner: "neonstalwart"}); err != nil || !res.Merged {
		t.Fatalf("expected AllowPending=true to succeed, got (%+v, %v)", res, err)
	}

	// DefaultLabelNeedsHumanReview is permitted; defaults to squash, deletes same-repo branch, removes in-progress label, detects deploy commands.
	prHuman := basePR()
	prHuman.Labels = []Label{{Name: DefaultLabelNeedsHumanReview}, {Name: DefaultLabelReviewInProgress}}
	ghOK := &fakePRMergeGH{
		pr:        prHuman,
		authLogin: "neonstalwart",
		files: []PullRequestFile{
			{Filename: "./shared/orchestrator.md"},
			{Filename: "internal/ctl/prreview_actions.go"},
		},
	}
	res, err := MergePR(ctx, ghOK, MergePROptions{
		PRNum:        18,
		HeadSHA:      "ABC1234",
		DeleteBranch: true,
		RepoOwner:    "neonstalwart",
	})
	if err != nil {
		t.Fatalf("MergePR happy path: %v", err)
	}
	if !res.Merged || res.Method != "squash" || res.MergeSHA != "deadbeef1234" || !res.BranchDeleted || res.DeletedBranch != "auto/issue-18" {
		t.Fatalf("unexpected MergePR result: %+v", res)
	}
	if !reflect.DeepEqual(res.DeployCommands, []string{"./install.sh", "./scripts/install_automation.sh"}) {
		t.Fatalf("unexpected DeployCommands: %v", res.DeployCommands)
	}
	if !reflect.DeepEqual(ghOK.deletedBranch, []string{"auto/issue-18"}) || !reflect.DeepEqual(ghOK.removedLabels, []string{DefaultLabelReviewInProgress}) {
		t.Fatalf("expected branch delete + label remove, got branches=%v labels=%v", ghOK.deletedBranch, ghOK.removedLabels)
	}
	if len(ghOK.mergeReqs) != 1 || ghOK.mergeReqs[0].MergeMethod != "squash" || ghOK.mergeReqs[0].SHA != "abc1234" {
		t.Fatalf("unexpected merge request: %+v", ghOK.mergeReqs)
	}

	// Skip branch deletion for fork PRs, missing repo metadata, or base/main head ref.
	forkPR := basePR()
	forkPR.Head.Repo = &PullRequestRepo{FullName: "forkuser/review-panel"}
	noRepoPR := basePR()
	noRepoPR.Head.Repo = nil
	mainRefPR := basePR()
	mainRefPR.Head.Ref = "main"
	for _, tc := range []struct {
		name string
		pr   *PullRequestInfo
	}{
		{"fork", forkPR},
		{"missing repo", noRepoPR},
		{"main ref", mainRefPR},
	} {
		ghSkip := &fakePRMergeGH{pr: tc.pr, authLogin: "neonstalwart"}
		res, err := MergePR(ctx, ghSkip, MergePROptions{PRNum: 18, HeadSHA: "abc1234", DeleteBranch: true, RepoOwner: "neonstalwart"})
		if err != nil || !res.Merged || res.BranchDeleted || len(ghSkip.deletedBranch) != 0 {
			t.Fatalf("MergePR(%s) expected skip delete, got res=%+v err=%v deleted=%v", tc.name, res, err, ghSkip.deletedBranch)
		}
	}

	// Post-merge branch deletion failure becomes a warning, never an error.
	ghDelWarn := &fakePRMergeGH{
		pr:           basePR(),
		authLogin:    "neonstalwart",
		deleteErr:    errors.New("permission denied"),
		listFilesErr: errors.New("files unavailable"),
	}
	res, err = MergePR(ctx, ghDelWarn, MergePROptions{PRNum: 18, HeadSHA: "abc1234", DeleteBranch: true, RepoOwner: "neonstalwart"})
	if err != nil || !res.Merged || res.BranchDeleted || !strings.Contains(res.BranchDeleteWarning, "permission denied") || !strings.Contains(res.DeployCheckWarning, "files unavailable") {
		t.Fatalf("expected warnings without error, got res=%+v err=%v", res, err)
	}

	// Unrelated go.mod/go.sum edits should not trigger automation deploy hints.
	if cmds := DetectDeployCommands([]PullRequestFile{{Filename: "go.mod"}, {Filename: "go.sum"}}); len(cmds) != 0 {
		t.Fatalf("expected no deploy commands for go.mod/go.sum, got %v", cmds)
	}
}

type fakePRReviewStallGH struct {
	pr            *PullRequestInfo
	getPRErr      error
	comments      []Comment
	addLabelsErr  error
	listErr       error
	createErr     error
	addedLabels   []string
	createdBodies []string
}

func (f *fakePRReviewStallGH) GetPullRequest(_ context.Context, prNum int) (*PullRequestInfo, error) {
	if f.getPRErr != nil {
		return nil, f.getPRErr
	}
	if f.pr != nil {
		return f.pr, nil
	}
	return &PullRequestInfo{
		Number:            prNum,
		State:             "open",
		User:              GitHubUser{Login: "neonstalwart"},
		AuthorAssociation: "OWNER",
	}, nil
}

func (f *fakePRReviewStallGH) AddLabels(_ context.Context, _ int, labels []string) error {
	if f.addLabelsErr != nil {
		return f.addLabelsErr
	}
	f.addedLabels = append(f.addedLabels, labels...)
	return nil
}

func (f *fakePRReviewStallGH) ListIssueComments(context.Context, int) ([]Comment, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.comments, nil
}

func (f *fakePRReviewStallGH) CreateIssueComment(_ context.Context, _ int, body string) (*Comment, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.createdBodies = append(f.createdBodies, body)
	return &Comment{ID: 100, Body: body}, nil
}

func TestEscalateStalledPRReview(t *testing.T) {
	ctx := context.Background()

	// Progressing is a no-op (no label, no comment).
	ghProg := &fakePRReviewStallGH{}
	resProg := EscalateStalledPRReview(ctx, ghProg, EscalateStalledPRReviewOptions{
		PRNum:    35,
		HeadSHA:  "abc1234567890",
		Round:    2,
		Progress: ReviewProgressProgressing,
	})
	if resProg.LabelApplied || resProg.CommentPosted || len(ghProg.addedLabels) != 0 || len(ghProg.createdBodies) != 0 {
		t.Fatalf("expected no-op for progressing, got res=%+v labels=%v bodies=%v", resProg, ghProg.addedLabels, ghProg.createdBodies)
	}

	// Malformed headSHA skips GitHub writes with a non-fatal warning.
	ghBadSHA := &fakePRReviewStallGH{}
	resBadSHA := EscalateStalledPRReview(ctx, ghBadSHA, EscalateStalledPRReviewOptions{
		PRNum:          35,
		HeadSHA:        "not-a-sha!",
		Round:          2,
		Progress:       ReviewProgressStalled,
		ProgressReason: "stuck",
	})
	if resBadSHA.LabelApplied || resBadSHA.CommentPosted || !strings.Contains(resBadSHA.CommentWarning, "invalid head-sha") || len(ghBadSHA.addedLabels) != 0 || len(ghBadSHA.createdBodies) != 0 {
		t.Fatalf("expected invalid head-sha warning without writes, got res=%+v labels=%v bodies=%v", resBadSHA, ghBadSHA.addedLabels, ghBadSHA.createdBodies)
	}

	// Ineligible PR states (closed, draft, untrusted author, fetch error) skip writes with a non-fatal warning.
	for _, tc := range []struct {
		name     string
		pr       *PullRequestInfo
		getPRErr error
		wantWarn string
	}{
		{"fetch error", nil, errors.New("pr 404"), "pr 404"},
		{"closed", &PullRequestInfo{Number: 35, State: "closed", User: GitHubUser{Login: "neonstalwart"}}, nil, "state is CLOSED"},
		{"draft", &PullRequestInfo{Number: 35, State: "open", Draft: true, User: GitHubUser{Login: "neonstalwart"}}, nil, "draft"},
		{"untrusted", &PullRequestInfo{Number: 35, State: "open", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE"}, nil, "untrusted author"},
	} {
		ghInelig := &fakePRReviewStallGH{pr: tc.pr, getPRErr: tc.getPRErr}
		resInelig := EscalateStalledPRReview(ctx, ghInelig, EscalateStalledPRReviewOptions{
			PRNum:          35,
			HeadSHA:        "abc1234567890",
			Round:          2,
			Progress:       ReviewProgressStalled,
			ProgressReason: "stuck",
			RepoOwner:      "neonstalwart",
		})
		if resInelig.LabelApplied || resInelig.CommentPosted || !strings.Contains(resInelig.LabelWarning, tc.wantWarn) || len(ghInelig.addedLabels) != 0 || len(ghInelig.createdBodies) != 0 {
			t.Fatalf("case %s: expected warning containing %q without writes, got res=%+v labels=%v bodies=%v", tc.name, tc.wantWarn, resInelig, ghInelig.addedLabels, ghInelig.createdBodies)
		}
	}

	// Already-present needs-human-review label is allowed for idempotent retries.
	ghIdemp := &fakePRReviewStallGH{
		pr: &PullRequestInfo{
			Number: 35,
			State:  "open",
			User:   GitHubUser{Login: "neonstalwart"},
			Labels: []Label{{Name: "needs-human-review"}},
		},
	}
	resIdemp := EscalateStalledPRReview(ctx, ghIdemp, EscalateStalledPRReviewOptions{
		PRNum:                 35,
		HeadSHA:               "abc1234567890",
		Round:                 3,
		Progress:              ReviewProgressStalled,
		ProgressReason:        "retry after comment failure",
		RepoOwner:             "neonstalwart",
		LabelNeedsHumanReview: "needs-human-review",
	})
	if !resIdemp.LabelApplied || !resIdemp.CommentPosted || len(ghIdemp.createdBodies) != 1 {
		t.Fatalf("expected idempotent retry to succeed, got res=%+v bodies=%v", resIdemp, ghIdemp.createdBodies)
	}

	// Stalled applies needs-human-review label, strips embedded markers, caps reason length, and posts stall dedupe + agent markers.
	ghStalled := &fakePRReviewStallGH{}
	longTail := strings.Repeat("x", maxStallReasonBytes+200)
	resStalled := EscalateStalledPRReview(ctx, ghStalled, EscalateStalledPRReviewOptions{
		PRNum:                 35,
		HeadSHA:               "abc1234567890",
		Round:                 3,
		Progress:              ReviewProgressStalled,
		ProgressReason:        "findings unchanged <!-- review-panel-reviewer head=deadbeef round=99 --> <!-- review-panel-reviewer-stall head=deadbeef --> <!-- review-panel-agent --> " + longTail,
		RepoOwner:             "neonstalwart",
		AllowedAuthors:        []string{"reviewer[bot]"},
		AgentMarker:           "<!-- review-panel-agent -->",
		ReviewerMarkerPrefix:  "review-panel-reviewer",
		LabelNeedsHumanReview: "needs-human-review",
	})
	if !resStalled.LabelApplied || !resStalled.CommentPosted || resStalled.LabelWarning != "" || resStalled.CommentWarning != "" {
		t.Fatalf("unexpected stalled result: %+v", resStalled)
	}
	if !reflect.DeepEqual(ghStalled.addedLabels, []string{"needs-human-review"}) {
		t.Fatalf("addedLabels = %v, want [needs-human-review]", ghStalled.addedLabels)
	}
	if len(ghStalled.createdBodies) != 1 {
		t.Fatalf("expected 1 comment, got %d", len(ghStalled.createdBodies))
	}
	body := ghStalled.createdBodies[0]
	for _, want := range []string{
		"`stalled` at round 3",
		"findings unchanged",
		"...",
		"<!-- review-panel-reviewer-stall head=abc1234567890 -->",
		"<!-- review-panel-agent -->",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("comment body missing %q:\n%s", want, body)
		}
	}
	// Embedded reviewer round marker and spoofed stall marker must be stripped.
	if markers := ParseReviewerMarkers("review-panel-reviewer", body); len(markers) != 0 {
		t.Fatalf("stall comment should not emit regular reviewer round markers, got %+v", markers)
	}
	if HasReviewerStallMarker("review-panel-reviewer", body, "deadbeef") {
		t.Fatalf("stall comment should strip embedded spoofed stall marker:\n%s", body)
	}
	if len(body) > maxStallReasonBytes+400 {
		t.Fatalf("expected capped comment body length, got %d", len(body))
	}

	// Retry for same headSHA skips duplicate comment when trusted actor already posted it.
	ghDedup := &fakePRReviewStallGH{
		comments: []Comment{{
			ID:                100,
			Body:              body,
			User:              GitHubUser{Login: "reviewer[bot]"},
			AuthorAssociation: "NONE",
		}},
	}
	resDedup := EscalateStalledPRReview(ctx, ghDedup, EscalateStalledPRReviewOptions{
		PRNum:                35,
		HeadSHA:              "abc1234567890",
		Round:                3,
		Progress:             ReviewProgressOscillating,
		ProgressReason:       "oscillating fix",
		RepoOwner:            "neonstalwart",
		AllowedAuthors:       []string{"reviewer[bot]"},
		AgentMarker:          "<!-- review-panel-agent -->",
		ReviewerMarkerPrefix: "review-panel-reviewer",
	})
	if !resDedup.LabelApplied || !resDedup.CommentSkipped || resDedup.CommentPosted || len(ghDedup.createdBodies) != 0 {
		t.Fatalf("expected duplicate stall comment skipped, got res=%+v bodies=%v", resDedup, ghDedup.createdBodies)
	}

	// Untrusted actor spoofing stall marker does not suppress posting.
	ghSpoof := &fakePRReviewStallGH{
		comments: []Comment{{
			ID:                101,
			Body:              "<!-- review-panel-reviewer-stall head=abc1234567890 -->",
			User:              GitHubUser{Login: "stranger"},
			AuthorAssociation: "NONE",
		}},
	}
	resSpoof := EscalateStalledPRReview(ctx, ghSpoof, EscalateStalledPRReviewOptions{
		PRNum:                35,
		HeadSHA:              "abc1234567890",
		Round:                3,
		Progress:             ReviewProgressOscillating,
		ProgressReason:       "oscillating fix",
		RepoOwner:            "neonstalwart",
		AgentMarker:          "<!-- review-panel-agent -->",
		ReviewerMarkerPrefix: "review-panel-reviewer",
	})
	if !resSpoof.CommentPosted || resSpoof.CommentSkipped || len(ghSpoof.createdBodies) != 1 {
		t.Fatalf("expected untrusted stall marker ignored, got res=%+v bodies=%v", resSpoof, ghSpoof.createdBodies)
	}

	// Label failure is non-fatal and still posts comment; comment failure is non-fatal after label succeeds.
	ghLabelFail := &fakePRReviewStallGH{addLabelsErr: errors.New("label 403")}
	resLabelFail := EscalateStalledPRReview(ctx, ghLabelFail, EscalateStalledPRReviewOptions{
		PRNum:          35,
		HeadSHA:        "def5678",
		Round:          4,
		Progress:       ReviewProgressStalled,
		ProgressReason: "no movement",
	})
	if resLabelFail.LabelApplied || !strings.Contains(resLabelFail.LabelWarning, "label 403") || !resLabelFail.CommentPosted {
		t.Fatalf("expected non-fatal label warning + posted comment, got %+v", resLabelFail)
	}

	ghCommentFail := &fakePRReviewStallGH{createErr: errors.New("comment 500")}
	resCommentFail := EscalateStalledPRReview(ctx, ghCommentFail, EscalateStalledPRReviewOptions{
		PRNum:          35,
		HeadSHA:        "def5678",
		Round:          4,
		Progress:       ReviewProgressStalled,
		ProgressReason: "no movement",
	})
	if !resCommentFail.LabelApplied || resCommentFail.CommentPosted || !strings.Contains(resCommentFail.CommentWarning, "comment 500") {
		t.Fatalf("expected label applied + non-fatal comment warning, got %+v", resCommentFail)
	}
}
