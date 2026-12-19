package autoworker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakePRReviewGH struct {
	openPRs     []PullRequestInfo
	openPRErr   error
	prsByNum    map[int]*PullRequestInfo
	prErrs      map[int]error
	reviews     map[int][]Review
	comments    map[int][]Comment
	addedLabels map[int][]string
	onListRev   func(prNum int)
	onGetPR     func(prNum int)
}

func (f *fakePRReviewGH) ListOpenPullRequests(context.Context) ([]PullRequestInfo, error) {
	if f.openPRErr != nil {
		return nil, f.openPRErr
	}
	return f.openPRs, nil
}

func (f *fakePRReviewGH) GetPullRequest(_ context.Context, prNum int) (*PullRequestInfo, error) {
	if f.onGetPR != nil {
		f.onGetPR(prNum)
	}
	if err, ok := f.prErrs[prNum]; ok {
		return nil, err
	}
	pr, ok := f.prsByNum[prNum]
	if !ok {
		return nil, errors.New("not found")
	}
	return pr, nil
}

func (f *fakePRReviewGH) ListPullReviews(_ context.Context, prNum int) ([]Review, error) {
	if f.onListRev != nil {
		f.onListRev(prNum)
	}
	if f.prErrs[prNum] != nil {
		return nil, f.prErrs[prNum]
	}
	return f.reviews[prNum], nil
}

func (f *fakePRReviewGH) ListIssueComments(_ context.Context, prNum int) ([]Comment, error) {
	return f.comments[prNum], nil
}

func (f *fakePRReviewGH) AddLabels(_ context.Context, issueNum int, labels []string) error {
	if f.addedLabels == nil {
		f.addedLabels = make(map[int][]string)
	}
	f.addedLabels[issueNum] = append(f.addedLabels[issueNum], labels...)
	return nil
}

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

func TestParseAndFormatReviewerMarkers(t *testing.T) {
	formatted := FormatReviewerMarker("abc123def", 2)
	if formatted != "<!-- review-panel-reviewer head=abc123def round=2 -->" {
		t.Fatalf("FormatReviewerMarker = %q", formatted)
	}
	body := "Summary\n" + formatted + "\n<!-- review-panel-reviewer head=deadbeef round=0 -->\n<!-- review-panel-reviewer head=999aaa round=1 -->"
	got := ParseReviewerMarkers(body)
	want := []ReviewerMarker{
		{HeadSHA: "abc123def", Round: 2},
		{HeadSHA: "999aaa", Round: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseReviewerMarkers = %+v, want %+v", got, want)
	}
}

func TestInjectReviewLaunchArgs(t *testing.T) {
	orig := []string{"/bin/agentapi", "new-conversation", "--model=gemini-pro-orchestrator-neon", "--", "Review prompt"}
	sel := &SelectedPR{
		Number:         35,
		FormattedTitle: "Add reviewer",
		HTMLURL:        "https://github.com/o/r/pull/35",
		HeadSHA:        "abc1234",
		Author:         "neonstalwart",
		Round:          1,
		MaxRounds:      2,
		Mode:           "artifact",
	}
	got := InjectReviewLaunchArgs(orig, sel)
	if got[2] != "--title=Review PR #35: Add reviewer" {
		t.Fatalf("unexpected title arg: %#v", got)
	}
	if !strings.Contains(got[5], "PR #35 (head=abc1234, author=neonstalwart, round=1/2, mode=artifact, url=https://github.com/o/r/pull/35)") {
		t.Fatalf("unexpected prompt arg: %q", got[5])
	}
	if orig[2] != "--model=gemini-pro-orchestrator-neon" || orig[4] != "Review prompt" {
		t.Fatalf("original slice mutated: %#v", orig)
	}

	other := []string{"echo", "new-conversation", "hi"}
	if gotOther := InjectReviewLaunchArgs(other, sel); !reflect.DeepEqual(gotOther, other) {
		t.Fatalf("non-agentapi modified: %#v", gotOther)
	}

	// Reusing an existing PR conversation rewrites to agentapi send-message and preserves --model.
	reuseSel := *sel
	reuseSel.Round = 2
	reuseSel.ExistingConversationID = "conv-35"

	gotEq := InjectReviewLaunchArgs(orig, &reuseSel)
	wantPrefixEq := []string{"/bin/agentapi", "send-message", "--as-user", "--model=gemini-pro-orchestrator-neon", "--", "conv-35"}
	if len(gotEq) != 7 || !reflect.DeepEqual(gotEq[:6], wantPrefixEq) {
		t.Fatalf("unexpected send-message args (--model=): %#v", gotEq)
	}
	if !strings.Contains(gotEq[6], "PR #35 (head=abc1234, author=neonstalwart, round=2/2, mode=artifact, url=https://github.com/o/r/pull/35)") ||
		!strings.Contains(gotEq[6], "update the existing review-pr-35.md artifact in place") {
		t.Fatalf("unexpected reuse prompt: %q", gotEq[6])
	}
	if orig[1] != "new-conversation" || orig[4] != "Review prompt" {
		t.Fatalf("original slice mutated on reuse: %#v", orig)
	}

	splitModel := []string{"agentapi", "new-conversation", "--model", "flash", "--", "Review prompt"}
	gotSplit := InjectReviewLaunchArgs(splitModel, &reuseSel)
	wantPrefixSplit := []string{"agentapi", "send-message", "--as-user", "--model=flash", "--", "conv-35"}
	if len(gotSplit) != 7 || !reflect.DeepEqual(gotSplit[:6], wantPrefixSplit) {
		t.Fatalf("unexpected send-message args (--model val): %#v", gotSplit)
	}

	noModel := []string{"agentapi", "new-conversation", "--", "Review prompt"}
	gotNoModel := InjectReviewLaunchArgs(noModel, &reuseSel)
	wantPrefixNoModel := []string{"agentapi", "send-message", "--as-user", "--", "conv-35"}
	if len(gotNoModel) != 6 || !reflect.DeepEqual(gotNoModel[:5], wantPrefixNoModel) {
		t.Fatalf("unexpected send-message args (no model): %#v", gotNoModel)
	}
}

func TestRunPRReviewGateAuthorAllowlistDraftAndLabelSkipping(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 1, State: "open", Draft: true, CreatedAt: "2026-12-18T01:00:00Z", Title: "Draft", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "s1"}},
			{Number: 2, State: "open", CreatedAt: "2026-12-18T02:00:00Z", Title: "Untrusted", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE", Head: PullRequestHead{SHA: "s2"}},
			{Number: 3, State: "open", CreatedAt: "2026-12-18T03:00:00Z", Title: "In progress", User: GitHubUser{Login: "owner"}, Labels: []Label{{Name: LabelReviewInProgress}}, Head: PullRequestHead{SHA: "s3"}},
			{Number: 4, State: "open", CreatedAt: "2026-12-18T04:00:00Z", Title: "Needs human", User: GitHubUser{Login: "owner"}, Labels: []Label{{Name: LabelNeedsHumanReview}}, Head: PullRequestHead{SHA: "s4"}},
			{Number: 6, State: "open", CreatedAt: "2026-12-18T06:00:00Z", Title: "Newer allowed", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "s6"}},
			{Number: 5, State: "open", CreatedAt: "2026-12-18T05:00:00Z", Title: "Older allowlisted bot", User: GitHubUser{Login: "TrustedBot"}, AuthorAssociation: "NONE", Head: PullRequestHead{SHA: "s5"}},
		},
	}

	launchArgs, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:    reviewsPath,
		RepoDir:        dir,
		RepoOwner:      "owner",
		AllowedAuthors: ParseAllowedAuthorsEnv("trustedbot"),
		GitHubFactory:  func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true, Summary: "5h=90.0% (min 25%), weekly=90.0% (min 20%)"}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--model=m", "--", "Review"},
	})
	if err != nil {
		t.Fatalf("RunPRReviewGate: %v", err)
	}
	if !shouldLaunch {
		t.Fatal("expected shouldLaunch=true")
	}
	if launchArgs[2] != "--title=Review PR #5: Older allowlisted bot" {
		t.Fatalf("expected PR #5 selected oldest-first, got %#v", launchArgs)
	}
}

func TestRunPRReviewGateHeadSHADedupIssueCommentsAndForgedMarkers(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 10, "sha10", 1, "conv-10"); err != nil {
		t.Fatal(err)
	}

	listedRev10 := false
	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			// Local state matches sha10 -> skip without fetching reviews/comments.
			{Number: 10, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Local dedup", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha10"}},
			// Trusted review marker matches sha11 -> skip.
			{Number: 11, State: "open", CreatedAt: "2026-12-18T02:00:00Z", Title: "Review marker dedup", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha11"}},
			// Trusted issue comment marker matches sha12 -> skip.
			{Number: 12, State: "open", CreatedAt: "2026-12-18T03:00:00Z", Title: "Comment marker dedup", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha12"}},
			// Untrusted forged marker in issue comments must be ignored; selects PR #13 round 1.
			{Number: 13, State: "open", CreatedAt: "2026-12-18T04:00:00Z", Title: "Forged comment marker", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha13"}},
		},
		reviews: map[int][]Review{
			11: {{ID: 1, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("sha11", 1)}},
		},
		comments: map[int][]Comment{
			12: {{ID: 2, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("sha12", 1)}},
			13: {{ID: 3, User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE", Body: FormatReviewerMarker("sha13", 5)}},
		},
		onListRev: func(prNum int) {
			if prNum == 10 {
				listedRev10 = true
			}
		},
	}

	launchArgs, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		MaxRounds:     2,
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil {
		t.Fatalf("RunPRReviewGate: %v", err)
	}
	if listedRev10 {
		t.Fatal("expected PR #10 local dedup to skip ListPullReviews")
	}
	if !shouldLaunch || launchArgs[2] != "--title=Review PR #13: Forged comment marker" || !strings.Contains(launchArgs[4], "round=1/2") {
		t.Fatalf("unexpected launchArgs: %#v (shouldLaunch=%v)", launchArgs, shouldLaunch)
	}

	// New head SHA on PR #10 advances to round 2 and reuses conv-10 via send-message.
	gh.openPRs = []PullRequestInfo{
		{Number: 10, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Updated head", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha10-new"}},
	}
	launchArgs, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		MaxRounds:     2,
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || !shouldLaunch ||
		len(launchArgs) != 6 ||
		launchArgs[1] != "send-message" ||
		launchArgs[4] != "conv-10" ||
		!strings.Contains(launchArgs[5], "round=2/2") {
		t.Fatalf("expected round 2/2 reusing conv-10 via send-message, got shouldLaunch=%v args=%#v err=%v", shouldLaunch, launchArgs, err)
	}
}

func TestRunPRReviewGateReusesExistingConversationAndHandlesLSStates(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)
	quotaOK := func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil }
	baseCmd := []string{"agentapi", "new-conversation", "--model=gemini-pro-orchestrator-neon", "--", "Review"}

	t.Run("idle conversation reused and preserved", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-1"); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Idle reuse", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
			},
		}
		var stdout bytes.Buffer
		args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
			ReviewsPath:   reviewsPath,
			RepoDir:       dir,
			RepoOwner:     "owner",
			MaxRounds:     2,
			Now:           func() time.Time { return t0 },
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
			CheckQuota:    quotaOK,
			InspectConversation: func(_ context.Context, convID string) (*ConversationInfo, error) {
				if convID != "conv-1" {
					t.Fatalf("unexpected inspect convID %q", convID)
				}
				return &ConversationInfo{ID: convID, State: ConversationState{RunState: "RUN_STATE_IDLE"}}, nil
			},
			CmdArgs: baseCmd,
			Stdout:  &stdout,
		})
		if err != nil || !shouldLaunch {
			t.Fatalf("RunPRReviewGate = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
		}
		wantPrefix := []string{"agentapi", "send-message", "--as-user", "--model=gemini-pro-orchestrator-neon", "--", "conv-1"}
		if len(args) != 7 || !reflect.DeepEqual(args[:6], wantPrefix) {
			t.Fatalf("unexpected args: %#v", args)
		}
		if !strings.Contains(stdout.String(), "waking existing reviewer conversation conv-1 for PR #1") {
			t.Fatalf("expected wake log, got %q", stdout.String())
		}
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			t.Fatal(err)
		}
		e := rf.Reviews["1"]
		if e == nil || e.ConversationID != "conv-1" || len(e.PriorConversationIDs) != 0 || e.Status != ReviewStatusLaunched {
			t.Fatalf("unexpected persisted entry: %+v", e)
		}
	})

	t.Run("busy conversation skipped for next PR", func(t *testing.T) {
		for _, state := range []string{"RUN_STATE_RUNNING", "RUN_STATE_CANCELLING"} {
			dir := t.TempDir()
			reviewsPath := filepath.Join(dir, "pr-reviews.json")
			if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-1"); err != nil {
				t.Fatal(err)
			}
			gh := &fakePRReviewGH{
				openPRs: []PullRequestInfo{
					{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Busy PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
					{Number: 2, State: "open", CreatedAt: "2026-12-18T02:00:00Z", Title: "Next PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha2-r1"}},
				},
			}
			var stdout bytes.Buffer
			args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
				ReviewsPath:   reviewsPath,
				RepoDir:       dir,
				RepoOwner:     "owner",
				MaxRounds:     2,
				GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
				CheckQuota:    quotaOK,
				InspectConversation: func(_ context.Context, _ string) (*ConversationInfo, error) {
					return &ConversationInfo{State: ConversationState{RunState: state}}, nil
				},
				CmdArgs: baseCmd,
				Stdout:  &stdout,
			})
			if err != nil || !shouldLaunch {
				t.Fatalf("state=%s: RunPRReviewGate = (shouldLaunch=%v, err=%v)", state, shouldLaunch, err)
			}
			if args[1] != "new-conversation" || args[2] != "--title=Review PR #2: Next PR" {
				t.Fatalf("state=%s: expected fallback to PR #2, got %#v", state, args)
			}
			if !strings.Contains(stdout.String(), "is "+state+"; skipping") {
				t.Fatalf("state=%s: expected busy skip log, got %q", state, stdout.String())
			}
		}
	})

	t.Run("archived conversation falls back to new-conversation", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-archived"); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Archived PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
			},
		}
		args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
			ReviewsPath:   reviewsPath,
			RepoDir:       dir,
			RepoOwner:     "owner",
			MaxRounds:     2,
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
			CheckQuota:    quotaOK,
			InspectConversation: func(_ context.Context, _ string) (*ConversationInfo, error) {
				return &ConversationInfo{Annotations: ConversationAnnotations{Archived: true}, State: ConversationState{RunState: "RUN_STATE_IDLE"}}, nil
			},
			CmdArgs: baseCmd,
		})
		if err != nil || !shouldLaunch || args[1] != "new-conversation" {
			t.Fatalf("expected new-conversation for archived conv, got shouldLaunch=%v args=%#v err=%v", shouldLaunch, args, err)
		}
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			t.Fatal(err)
		}
		e := rf.Reviews["1"]
		if e == nil || e.ConversationID != "" || !reflect.DeepEqual(e.PriorConversationIDs, []string{"conv-archived"}) {
			t.Fatalf("expected old conv moved to priors, got %+v", e)
		}
	})

	t.Run("not found conversation falls back to new-conversation", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-gone"); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Missing conv PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
			},
		}
		args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
			ReviewsPath:   reviewsPath,
			RepoDir:       dir,
			RepoOwner:     "owner",
			MaxRounds:     2,
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
			CheckQuota:    quotaOK,
			InspectConversation: func(_ context.Context, _ string) (*ConversationInfo, error) {
				return nil, &lsHTTPError{StatusCode: 404, Body: "not_found"}
			},
			CmdArgs: baseCmd,
		})
		if err != nil || !shouldLaunch || args[1] != "new-conversation" {
			t.Fatalf("expected new-conversation for 404 conv, got shouldLaunch=%v args=%#v err=%v", shouldLaunch, args, err)
		}
	})

	t.Run("transient LS error still reuses conversation", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-1"); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Transient error PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
			},
		}
		var stderr bytes.Buffer
		args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
			ReviewsPath:   reviewsPath,
			RepoDir:       dir,
			RepoOwner:     "owner",
			MaxRounds:     2,
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
			CheckQuota:    quotaOK,
			InspectConversation: func(_ context.Context, _ string) (*ConversationInfo, error) {
				return nil, errors.New("connection refused")
			},
			CmdArgs: baseCmd,
			Stderr:  &stderr,
		})
		if err != nil || !shouldLaunch || args[1] != "send-message" || args[5] != "conv-1" {
			t.Fatalf("expected send-message reuse on transient error, got shouldLaunch=%v args=%#v err=%v", shouldLaunch, args, err)
		}
		if !strings.Contains(stderr.String(), "reusing via send-message") {
			t.Fatalf("expected warning on stderr, got %q", stderr.String())
		}
	})

	t.Run("reuses latest prior conversation when active ID empty", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-prior"); err != nil {
			t.Fatal(err)
		}
		// Simulate an earlier launch that cleared ConversationID and moved conv-prior into PriorConversationIDs.
		if _, _, err := RecordReviewLaunch(reviewsPath, 1, "sha1-r2", 2, t0.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Prior reuse PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
			},
		}
		args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
			ReviewsPath:   reviewsPath,
			RepoDir:       dir,
			RepoOwner:     "owner",
			MaxRounds:     2,
			Now:           func() time.Time { return t0 },
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
			CheckQuota:    quotaOK,
			CmdArgs:       baseCmd,
		})
		if err != nil || !shouldLaunch || args[1] != "send-message" || args[5] != "conv-prior" {
			t.Fatalf("expected send-message reuse of conv-prior, got shouldLaunch=%v args=%#v err=%v", shouldLaunch, args, err)
		}
	})
}

func TestRunPRReviewGateLaunchTrackingCooldownAndAttemptCap(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	t0 := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 15, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Artifact PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha15"}},
		},
	}

	// Tick 1: launches and persists status=launched, attempts=1.
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		RepoOwner:         "owner",
		LaunchCooldown:    30 * time.Minute,
		MaxLaunchAttempts: 2,
		Now:               func() time.Time { return t0 },
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:        func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:           []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || !shouldLaunch {
		t.Fatalf("tick 1 = (%v, %v)", shouldLaunch, err)
	}
	rf1, _, _ := LoadReviews(reviewsPath)
	if rf1.Reviews["15"].Status != ReviewStatusLaunched || rf1.Reviews["15"].Attempts != 1 {
		t.Fatalf("unexpected launch state after tick 1: %+v", rf1.Reviews["15"])
	}

	// Tick 2 (15m later): inside cooldown -> skipped.
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		RepoOwner:         "owner",
		LaunchCooldown:    30 * time.Minute,
		MaxLaunchAttempts: 2,
		Now:               func() time.Time { return t0.Add(15 * time.Minute) },
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			t.Fatal("quota must not run during cooldown")
			return nil, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || shouldLaunch {
		t.Fatalf("tick 2 during cooldown = (%v, %v)", shouldLaunch, err)
	}

	// Tick 3 (45m later): cooldown expired -> retries at round 1, attempts=2.
	launchArgs, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		RepoOwner:         "owner",
		LaunchCooldown:    30 * time.Minute,
		MaxLaunchAttempts: 2,
		Now:               func() time.Time { return t0.Add(45 * time.Minute) },
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:        func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:           []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || !shouldLaunch || !strings.Contains(launchArgs[4], "round=1/2") {
		t.Fatalf("tick 3 retry = (shouldLaunch=%v, args=%#v, err=%v)", shouldLaunch, launchArgs, err)
	}

	// Tick 4 (90m later): attempt cap reached -> labels needs-human-review and stops.
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		RepoOwner:         "owner",
		LaunchCooldown:    30 * time.Minute,
		MaxLaunchAttempts: 2,
		Now:               func() time.Time { return t0.Add(90 * time.Minute) },
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			t.Fatal("quota must not run at attempt cap")
			return nil, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || shouldLaunch {
		t.Fatalf("tick 4 at attempt cap = (%v, %v)", shouldLaunch, err)
	}
	if !reflect.DeepEqual(gh.addedLabels[15], []string{LabelNeedsHumanReview}) {
		t.Fatalf("expected needs-human-review after max launch attempts, got %v", gh.addedLabels[15])
	}
}

func TestRunPRReviewGatePartialNonAuthErrorsAndTracked404(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 100, "sha100", 1, "conv-100"); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 101, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Broken 500 PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha101"}},
			{Number: 102, State: "open", CreatedAt: "2026-12-18T02:00:00Z", Title: "Healthy PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha102"}},
		},
		prErrs: map[int]error{
			100: &GitHubHTTPError{StatusCode: http.StatusNotFound, Body: "Not Found"},
			101: &GitHubHTTPError{StatusCode: http.StatusInternalServerError, Body: "boom"},
		},
	}

	var stderr bytes.Buffer
	var archived []string
	var cleaned []int
	launchArgs, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		Archive:       func(_ context.Context, id string) error { archived = append(archived, id); return nil },
		CleanupWT:     func(_ context.Context, _ string, prNum int, _ io.Writer) { cleaned = append(cleaned, prNum) },
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "Prompt"},
		Stderr:        &stderr,
	})
	if err != nil {
		t.Fatalf("partial non-auth errors must not return fatal err, got %v", err)
	}
	if !shouldLaunch || launchArgs[2] != "--title=Review PR #102: Healthy PR" {
		t.Fatalf("expected PR #102 launched despite 404/500 on other PRs, got shouldLaunch=%v args=%#v", shouldLaunch, launchArgs)
	}
	if !reflect.DeepEqual(archived, []string{"conv-100"}) || !reflect.DeepEqual(cleaned, []int{100}) {
		t.Fatalf("expected 404 tracked PR #100 cleaned/archived, got archived=%v cleaned=%v", archived, cleaned)
	}
	if !strings.Contains(stderr.String(), "warn: list reviews for PR #101") {
		t.Fatalf("expected warning for PR #101 500, got %q", stderr.String())
	}
}

func TestRunPRReviewGateRoundCapAndPendingDraftDeferral(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 20, "sha20-r2", 2, "conv-20"); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterReview(reviewsPath, 21, "sha21-old", 2, "conv-21"); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			// Already reviewed at round 2 -> do NOT label needs-human-review.
			{Number: 20, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Done at cap", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha20-r2"}},
			// Draft mode with unsubmitted PENDING review -> defer without launching or advancing round.
			{Number: 23, State: "open", CreatedAt: "2026-12-18T01:30:00Z", Title: "Pending draft", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha23"}},
			// New head after round 2 -> MUST add needs-human-review and skip to #22.
			{Number: 21, State: "open", CreatedAt: "2026-12-18T02:00:00Z", Title: "Exceeded cap", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha21-new"}},
			{Number: 22, State: "open", CreatedAt: "2026-12-18T03:00:00Z", Title: "Eligible", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha22"}},
		},
		reviews: map[int][]Review{
			23: {{ID: 9, State: "PENDING", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "old draft"}},
		},
	}

	var stdout bytes.Buffer
	launchArgs, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		MaxRounds:     2,
		Mode:          "draft",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "Prompt"},
		Stdout:        &stdout,
	})
	if err != nil {
		t.Fatalf("RunPRReviewGate: %v", err)
	}
	if len(gh.addedLabels[20]) != 0 {
		t.Fatalf("PR #20 should not be labeled when head already reviewed: %v", gh.addedLabels[20])
	}
	if !reflect.DeepEqual(gh.addedLabels[21], []string{LabelNeedsHumanReview}) {
		t.Fatalf("expected needs-human-review on PR #21, got %v", gh.addedLabels[21])
	}
	if !strings.Contains(stdout.String(), "PR #23 has an unsubmitted PENDING draft review") {
		t.Fatalf("expected PENDING draft deferral log, got:\n%s", stdout.String())
	}
	if !shouldLaunch || launchArgs[2] != "--title=Review PR #22: Eligible" {
		t.Fatalf("expected PR #22 selected, got shouldLaunch=%v args=%#v", shouldLaunch, launchArgs)
	}
}

func TestRunPRReviewGateQuotaDeferralAndIdleZeroQuotaCalls(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	quotaCalls := 0

	var stdout bytes.Buffer
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return &fakePRReviewGH{}, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
		Stdout:  &stdout,
	})
	if err != nil || shouldLaunch || quotaCalls != 0 {
		t.Fatalf("idle gate = (shouldLaunch=%v, quotaCalls=%d, err=%v)", shouldLaunch, quotaCalls, err)
	}

	stdout.Reset()
	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 30, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Needs review", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha30"}},
		},
	}
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: false, Summary: "5h=10.0% (min 25%), weekly=80.0% (min 20%)"}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
		Stdout:  &stdout,
	})
	if err != nil || shouldLaunch || quotaCalls != 1 {
		t.Fatalf("low-quota gate = (shouldLaunch=%v, quotaCalls=%d, err=%v)", shouldLaunch, quotaCalls, err)
	}
	if !strings.Contains(stdout.String(), "quota below low-water mark") {
		t.Fatalf("expected low-quota log, got %q", stdout.String())
	}
}

func TestRunPRReviewGateMergedClosedArchivingRetryAndReloadMerge(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 40, "sha40-r1", 1, "conv-40-r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterReview(reviewsPath, 40, "sha40-r2", 2, "conv-40-r2"); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterReview(reviewsPath, 41, "sha41", 1, "conv-41"); err != nil {
		t.Fatal(err)
	}

	concurrentAdded := false
	failConv41 := true
	gh := &fakePRReviewGH{
		prsByNum: map[int]*PullRequestInfo{
			40: {Number: 40, State: "closed", Merged: true},
			41: {Number: 41, State: "closed", Merged: false},
		},
		onGetPR: func(int) {
			if !concurrentAdded {
				concurrentAdded = true
				if _, err := RegisterReview(reviewsPath, 99, "sha99", 1, "conv-99"); err != nil {
					t.Errorf("concurrent RegisterReview: %v", err)
				}
			}
		},
	}

	var archived, cleaned []any
	var stderr bytes.Buffer
	opts := PRReviewGateOptions{
		ReviewsPath:        reviewsPath,
		RepoDir:            dir,
		RepoOwner:          "owner",
		MaxArchiveAttempts: 2,
		GitHubFactory:      func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			t.Fatal("quota should not be called when idle")
			return nil, nil
		},
		Archive: func(_ context.Context, convID string) error {
			if convID == "conv-41" && failConv41 {
				return errors.New("transient LS error")
			}
			archived = append(archived, convID)
			return nil
		},
		CleanupWT: func(_ context.Context, _ string, prNum int, _ io.Writer) {
			cleaned = append(cleaned, prNum)
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
		Stderr:  &stderr,
	}

	// Pass 1: PR #40 archives completely; PR #41 retains pending_archive_ids=["conv-41"].
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), opts)
	if err != nil || shouldLaunch {
		t.Fatalf("pass 1 = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
	}
	if !reflect.DeepEqual(archived, []any{"conv-40-r1", "conv-40-r2"}) {
		t.Fatalf("archived = %v, want [conv-40-r1 conv-40-r2]", archived)
	}
	if !reflect.DeepEqual(cleaned, []any{40, 41}) {
		t.Fatalf("cleaned = %v, want [40 41]", cleaned)
	}
	rfAfter1, _, err := LoadReviews(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	if rfAfter1.Reviews["40"] != nil {
		t.Fatalf("merged PR #40 not removed: %+v", rfAfter1.Reviews)
	}
	if rfAfter1.Reviews["41"] == nil || !reflect.DeepEqual(rfAfter1.Reviews["41"].PendingArchiveIDs, []string{"conv-41"}) || rfAfter1.Reviews["41"].ArchiveAttempts != 1 {
		t.Fatalf("expected PR #41 pending_archive_ids retained: %+v", rfAfter1.Reviews["41"])
	}
	if rfAfter1.Reviews["99"] == nil || rfAfter1.Reviews["99"].ConversationID != "conv-99" {
		t.Fatalf("concurrent RegisterReview entry was lost: %+v", rfAfter1.Reviews)
	}

	// Pass 2: LS recovers -> conv-41 archived and entry removed without re-cleaning worktree.
	failConv41 = false
	cleaned = nil
	delete(gh.prsByNum, 41) // Ensure pending_archive path does not require GetPullRequest.
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), opts)
	if err != nil || shouldLaunch {
		t.Fatalf("pass 2 = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
	}
	if len(cleaned) != 0 {
		t.Fatalf("pending archive retry must not re-clean worktree, got %v", cleaned)
	}
	rfAfter2, _, _ := LoadReviews(reviewsPath)
	if rfAfter2.Reviews["41"] != nil {
		t.Fatalf("PR #41 should be deleted after successful archive retry: %+v", rfAfter2.Reviews["41"])
	}
}

func TestRunPRReviewGateDryRunAndAuthErrorAbort(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 50, "sha50", 1, "conv-50"); err != nil {
		t.Fatal(err)
	}

	ghDry := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 51, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Dry run PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha51"}},
		},
		prsByNum: map[int]*PullRequestInfo{
			50: {Number: 50, State: "closed", Merged: true},
		},
	}
	var dryOut bytes.Buffer
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		DryRun:        true,
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return ghDry, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		Archive:       func(context.Context, string) error { t.Fatal("Archive must not run in DryRun"); return nil },
		CleanupWT:     func(context.Context, string, int, io.Writer) { t.Fatal("CleanupWT must not run in DryRun") },
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "Prompt"},
		Stdout:        &dryOut,
	})
	if err != nil || shouldLaunch {
		t.Fatalf("DryRun = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
	}
	if !strings.Contains(dryOut.String(), "DRY_RUN: tracked PR #50 is MERGED") || !strings.Contains(dryOut.String(), "DRY_RUN: quota ok") {
		t.Fatalf("unexpected DryRun stdout:\n%s", dryOut.String())
	}

	ghAuth := &fakePRReviewGH{
		prsByNum: map[int]*PullRequestInfo{},
		prErrs:   map[int]error{50: &GitHubHTTPError{StatusCode: http.StatusForbidden, Body: "bad token"}},
	}
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return ghAuth, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			t.Fatal("CheckQuota must not run after 403")
			return nil, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if shouldLaunch || !IsGlobalGitHubAuthError(err) {
		t.Fatalf("expected global auth error abort, got shouldLaunch=%v err=%v", shouldLaunch, err)
	}
}

func TestPRReviewActionsClaimReleaseAndSubmitModes(t *testing.T) {
	ctx := context.Background()

	// Claim rejection branches.
	if err := ClaimPRReview(ctx, &fakePRReviewActionGH{}, 0, "owner", nil); err == nil {
		t.Fatal("expected pr<=0 error")
	}
	for _, tc := range []struct {
		name string
		pr   PullRequestInfo
	}{
		{"closed", PullRequestInfo{Number: 36, State: "closed", User: GitHubUser{Login: "neonstalwart"}}},
		{"draft", PullRequestInfo{Number: 36, State: "open", Draft: true, User: GitHubUser{Login: "neonstalwart"}}},
		{"untrusted", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE"}},
		{"already claimed", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: LabelReviewInProgress}}}},
		{"needs human", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: LabelNeedsHumanReview}}}},
	} {
		if err := ClaimPRReview(ctx, &fakePRReviewActionGH{pr: &tc.pr}, 36, "neonstalwart", nil); err == nil {
			t.Errorf("ClaimPRReview(%s) expected error", tc.name)
		}
	}

	// Claim and release enforce label scoping.
	gh := &fakePRReviewActionGH{
		pr:        &PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}},
		authLogin: "neonstalwart",
	}
	if err := ClaimPRReview(ctx, gh, 36, "neonstalwart", nil); err != nil {
		t.Fatalf("ClaimPRReview: %v", err)
	}
	if !reflect.DeepEqual(gh.added, []string{LabelReviewInProgress}) {
		t.Fatalf("added = %v", gh.added)
	}
	if err := ReleasePRReview(ctx, gh, 36); err != nil {
		t.Fatalf("ReleasePRReview: %v", err)
	}
	if !reflect.DeepEqual(gh.removed, []string{LabelReviewInProgress}) {
		t.Fatalf("removed = %v", gh.removed)
	}

	// artifact mode and invalid SHA refuse posting.
	if _, err := SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 1, Mode: "artifact", Verdict: "comment", Body: "hi",
	}); err == nil || !strings.Contains(err.Error(), "artifact") {
		t.Fatalf("expected artifact mode refusal, got %v", err)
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
		{"needs human", PullRequestInfo{Number: 36, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: LabelNeedsHumanReview}}}},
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
	if err != nil || res.Posted || res.DeferredPendingID != 88 || len(gh.createdReqs) != 0 {
		t.Fatalf("expected PENDING draft deferral, got res=%+v err=%v created=%d", res, err, len(gh.createdReqs))
	}

	// draft mode strips nested AgentMarker (body + inline comments) and duplicate reviewer markers without extra blank lines.
	gh.reviews = nil
	nestedMarker := "<!-- review-panel-" + AgentMarker + "agent -->"
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum:     36,
		HeadSHA:   "abc1234",
		Round:     2,
		Mode:      "draft",
		Verdict:   "request-changes",
		Body:      "Fix bug\n" + nestedMarker + "\n<!-- review-panel-reviewer head=old1234 round=1 -->",
		Comments:  []PullReviewCommentInput{{Path: "a.go", Line: 1, Body: "Note " + nestedMarker}},
		RepoOwner: "neonstalwart",
	})
	if err != nil || !res.Posted || res.Event != "PENDING" {
		t.Fatalf("draft post = (%+v, %v)", res, err)
	}
	req := gh.createdReqs[0]
	if req.Event != "" || req.CommitID != "abc1234" ||
		strings.Contains(req.Body, AgentMarker) ||
		strings.Contains(req.Body, "old1234") ||
		strings.Contains(req.Body, "\n\n\n") ||
		strings.Contains(req.Comments[0].Body, AgentMarker) ||
		req.Body != "Fix bug\n\n<!-- review-panel-reviewer head=abc1234 round=2 -->" {
		t.Fatalf("unexpected sanitized draft payload: %+v", req)
	}

	// auto mode on self-authored PR downgrades REQUEST_CHANGES/APPROVE to COMMENT and sets AgentMarker only on approve.
	res, err = SubmitPRReview(ctx, gh, SubmitPRReviewOptions{
		PRNum: 36, HeadSHA: "abc1234", Round: 2, Mode: "auto", Verdict: "approve", Body: "Clean!", RepoOwner: "neonstalwart",
	})
	if err != nil || !res.Posted || res.Event != "COMMENT" {
		t.Fatalf("self-authored auto approve = (%+v, %v)", res, err)
	}
	req = gh.createdReqs[1]
	if req.Event != "COMMENT" || !strings.Contains(req.Body, AgentMarker) {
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
		Body:    "Old draft\n\n<!-- review-panel-reviewer head=abc1234 round=1 -->",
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
		{"needs human", PullRequestInfo{Number: 18, State: "open", User: GitHubUser{Login: "neonstalwart"}, Labels: []Label{{Name: LabelNeedsHumanReview}}}},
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

	// Self-authored publish downgrades request-changes to COMMENT and strips AgentMarker; preserves draft marker.
	pubRes, err := PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, Mode: "draft", Verdict: "request-changes", RepoOwner: "neonstalwart",
	})
	if err != nil || pubRes.ReviewID != 88 || pubRes.Event != "COMMENT" || pubRes.State != "COMMENTED" ||
		pubRes.HTMLURL != "https://github.com/o/r/pull/18#pullrequestreview-88" {
		t.Fatalf("self-authored publish request-changes = (%+v, %v)", pubRes, err)
	}
	ev := gh.submittedEvents[0]
	if ev.Event != "COMMENT" || strings.Contains(ev.Body, AgentMarker) || ev.Body != "Old draft\n\n<!-- review-panel-reviewer head=abc1234 round=1 -->" {
		t.Fatalf("unexpected self-authored publish body/event: %+v", ev)
	}

	// Self-authored approve downgrades to COMMENT and appends AgentMarker.
	pubRes, err = PublishPendingPRReview(ctx, gh, PublishPRReviewOptions{
		PRNum: 18, ReviewID: 88, Mode: "draft", Verdict: "approve", Body: "Looks great!", RepoOwner: "neonstalwart",
	})
	if err != nil || pubRes.Event != "COMMENT" || !strings.Contains(gh.submittedEvents[1].Body, AgentMarker) {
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
	if err != nil || pubRes.Event != "APPROVE" || !strings.Contains(gh.submittedEvents[3].Body, AgentMarker) {
		t.Fatalf("non-self publish approve = (%+v, %v)", pubRes, err)
	}
}

func TestRunPRReviewGateBlackoutFlushIdentityAndArchiveExhaustion(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	t0 := time.Date(2026, 12, 18, 19, 0, 0, 0, time.UTC)

	// 1. Blackout deferral blocks launch/quota without counting toward attempts or labeling needs-human-review.
	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 60, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Blackout PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1111"}},
		},
	}
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		RepoOwner:         "owner",
		MaxLaunchAttempts: 2,
		Now:               func() time.Time { return t0 },
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:        func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:           []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || !shouldLaunch {
		t.Fatalf("initial launch = (%v, %v)", shouldLaunch, err)
	}
	if _, _, _, err := DeferReviewBlackout(reviewsPath, 60, "aaa1111", t0.Add(2*time.Hour), t0); err != nil {
		t.Fatal(err)
	}
	// During blackout: 0 quota calls, 0 launches.
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		Now:           func() time.Time { return t0.Add(time.Hour) },
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			t.Fatal("quota must not run during blackout")
			return nil, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || shouldLaunch {
		t.Fatalf("during blackout = (%v, %v)", shouldLaunch, err)
	}
	// After blackout expires: launches again cleanly at round 1 without needs-human-review.
	args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		RepoOwner:         "owner",
		MaxLaunchAttempts: 2,
		Now:               func() time.Time { return t0.Add(3 * time.Hour) },
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:        func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:           []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil || !shouldLaunch || !strings.Contains(args[4], "round=1/2") || len(gh.addedLabels[60]) != 0 {
		t.Fatalf("after blackout = (shouldLaunch=%v args=%#v labels=%v err=%v)", shouldLaunch, args, gh.addedLabels[60], err)
	}

	// 1b. Malformed blackout_until is ignored cleanly.
	malformedPath := filepath.Join(dir, "malformed-blackout.json")
	if err := SaveReviewsAtomic(malformedPath, &ReviewsFile{BlackoutUntil: "not-rfc3339"}); err != nil {
		t.Fatal(err)
	}
	if _, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   malformedPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		Now:           func() time.Time { return t0 },
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "Prompt"},
	}); err != nil || !shouldLaunch {
		t.Fatalf("malformed blackout_until should be ignored, got shouldLaunch=%v err=%v", shouldLaunch, err)
	}

	// 2. flush() matches full entry identity so empty ConversationID cannot delete a concurrently updated entry.
	emptyPath := filepath.Join(dir, "empty-conv.json")
	if _, err := RegisterReview(emptyPath, 70, "sha70-old", 1, ""); err != nil {
		t.Fatal(err)
	}
	ghIdentity := &fakePRReviewGH{
		prsByNum: map[int]*PullRequestInfo{70: {Number: 70, State: "closed", Merged: true}},
		onGetPR: func(prNum int) {
			if prNum == 70 {
				if _, err := RegisterReview(emptyPath, 70, "sha70-new", 2, ""); err != nil {
					t.Errorf("concurrent RegisterReview: %v", err)
				}
			}
		},
	}
	if _, _, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   emptyPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return ghIdentity, nil },
		CleanupWT:     func(context.Context, string, int, io.Writer) {},
	}); err != nil {
		t.Fatal(err)
	}
	rfID, _, _ := LoadReviews(emptyPath)
	if rfID.Reviews["70"] == nil || rfID.Reviews["70"].HeadSHA != "sha70-new" || rfID.Reviews["70"].Round != 2 {
		t.Fatalf("concurrent update with empty convID was clobbered: %+v", rfID.Reviews["70"])
	}

	// 3. MaxArchiveAttempts exhaustion drops entry with warning.
	dropPath := filepath.Join(dir, "drop.json")
	if _, err := RegisterReview(dropPath, 80, "sha80", 1, "conv-80"); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	ghDrop := &fakePRReviewGH{
		prsByNum: map[int]*PullRequestInfo{80: {Number: 80, State: "closed", Merged: true}},
	}
	if _, _, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:        dropPath,
		RepoDir:            dir,
		RepoOwner:          "owner",
		MaxArchiveAttempts: 1,
		GitHubFactory:      func(context.Context) (PRReviewGitHubClient, error) { return ghDrop, nil },
		Archive:            func(context.Context, string) error { return errors.New("persistent LS error") },
		CleanupWT:          func(context.Context, string, int, io.Writer) {},
		Stderr:             &stderr,
	}); err != nil {
		t.Fatal(err)
	}
	rfDrop, _, _ := LoadReviews(dropPath)
	if rfDrop.Reviews["80"] != nil || !strings.Contains(stderr.String(), "dropping 1 unarchived conversation ID") {
		t.Fatalf("expected entry dropped after MaxArchiveAttempts=1, got state=%+v stderr=%q", rfDrop.Reviews, stderr.String())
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

	// Symlinked scratch root, symlinked .review-panel ancestor, and symlinked intermediate subdir must be refused.
	symRoot := filepath.Join(t.TempDir(), "sym-root")
	if err := os.Symlink(outside, symRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{symRoot}, filepath.Join(symRoot, "secret.txt"), 100); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlinked scratch root rejection, got %v", err)
	}
	fakeRepo := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(fakeRepo, ".review-panel")); err != nil {
		t.Fatal(err)
	}
	repoScratch := filepath.Join(fakeRepo, ".review-panel", "review-scratch")
	if err := os.MkdirAll(filepath.Join(outside, "review-scratch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "review-scratch", "body.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedScratchFile([]string{repoScratch}, filepath.Join(repoScratch, "body.md"), 100); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlinked .review-panel ancestor rejection, got %v", err)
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
