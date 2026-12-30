package ctl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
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
	onListIC    func(prNum int)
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
	if f.onListIC != nil {
		f.onListIC(prNum)
	}
	return f.comments[prNum], nil
}

func (f *fakePRReviewGH) AddLabels(_ context.Context, issueNum int, labels []string) error {
	if f.addedLabels == nil {
		f.addedLabels = make(map[int][]string)
	}
	f.addedLabels[issueNum] = append(f.addedLabels[issueNum], labels...)
	return nil
}

func TestParseAndFormatReviewerMarkers(t *testing.T) {
	formatted := FormatReviewerMarker("", "abc123def", 2)
	if formatted != "<!-- review-panel-ctl-reviewer head=abc123def round=2 -->" {
		t.Fatalf("FormatReviewerMarker = %q", formatted)
	}
	body := "Summary\n" + formatted + "\n<!-- review-panel-ctl-reviewer head=deadbeef round=0 -->\n<!-- review-panel-ctl-reviewer head=999aaa round=1 -->"
	got := ParseReviewerMarkers("", body)
	want := []ReviewerMarker{
		{HeadSHA: "abc123def", Round: 2},
		{HeadSHA: "999aaa", Round: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseReviewerMarkers = %+v, want %+v", got, want)
	}
	custom := FormatReviewerMarker("custom-rev", "deadbeef", 3)
	if custom != "<!-- custom-rev head=deadbeef round=3 -->" {
		t.Fatalf("custom FormatReviewerMarker = %q", custom)
	}
	if !reflect.DeepEqual(ParseReviewerMarkers("custom-rev", body+"\n"+custom), []ReviewerMarker{{HeadSHA: "deadbeef", Round: 3}}) {
		t.Fatal("expected custom prefix to ignore default markers and parse custom marker")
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
			{Number: 3, State: "open", CreatedAt: "2026-12-18T03:00:00Z", Title: "In progress", User: GitHubUser{Login: "owner"}, Labels: []Label{{Name: DefaultLabelReviewInProgress}}, Head: PullRequestHead{SHA: "s3"}},
			{Number: 4, State: "open", CreatedAt: "2026-12-18T04:00:00Z", Title: "Needs human", User: GitHubUser{Login: "owner"}, Labels: []Label{{Name: DefaultLabelNeedsHumanReview}}, Head: PullRequestHead{SHA: "s4"}},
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
			11: {{ID: 1, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("", "sha11", 1)}},
		},
		comments: map[int][]Comment{
			12: {{ID: 2, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("", "sha12", 1)}},
			13: {{ID: 3, User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE", Body: FormatReviewerMarker("", "sha13", 5)}},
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

	t.Run("clarify conversation is skipped", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-clarify"); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Clarify PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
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
				return &ConversationInfo{
					Annotations: ConversationAnnotations{Title: "❓ Review PR #1: Clarify PR"},
					State:       ConversationState{RunState: "RUN_STATE_IDLE"},
				}, nil
			},
			CmdArgs: baseCmd,
			Stdout:  &stdout,
		})
		if err != nil || !shouldLaunch {
			t.Fatalf("RunPRReviewGate = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
		}
		if args[1] != "new-conversation" || args[2] != "--title=Review PR #2: Next PR" {
			t.Fatalf("expected fallback to PR #2, got %#v", args)
		}
		if !strings.Contains(stdout.String(), "awaiting clarification") {
			t.Fatalf("expected clarification skip log, got %q", stdout.String())
		}
	})

	t.Run("clarify conversation at max launch attempts is skipped without needs-human-review", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		launchedAt := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC)
		if _, _, err := RecordReviewLaunchWithConversation(reviewsPath, 1, "sha1-r1", 1, "conv-clarify-max", launchedAt); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Clarify PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r1"}},
				{Number: 2, State: "open", CreatedAt: "2026-12-18T02:00:00Z", Title: "Next PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha2-r1"}},
			},
		}
		var stdout bytes.Buffer
		args, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
			ReviewsPath:       reviewsPath,
			RepoDir:           dir,
			RepoOwner:         "owner",
			MaxRounds:         2,
			MaxLaunchAttempts: 1,
			LaunchCooldown:    10 * time.Minute,
			Now:               func() time.Time { return launchedAt.Add(time.Hour) },
			GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
			CheckQuota:        quotaOK,
			InspectConversation: func(_ context.Context, _ string) (*ConversationInfo, error) {
				return &ConversationInfo{
					Annotations: ConversationAnnotations{Title: "❓ Review PR #1: Clarify PR"},
					State:       ConversationState{RunState: "RUN_STATE_IDLE"},
				}, nil
			},
			CmdArgs: baseCmd,
			Stdout:  &stdout,
		})
		if err != nil || !shouldLaunch {
			t.Fatalf("RunPRReviewGate = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
		}
		if args[1] != "new-conversation" || args[2] != "--title=Review PR #2: Next PR" {
			t.Fatalf("expected fallback to PR #2, got %#v", args)
		}
		if len(gh.addedLabels) != 0 {
			t.Fatalf("expected no needs-human-review label, got %v", gh.addedLabels)
		}
		if !strings.Contains(stdout.String(), "awaiting clarification") {
			t.Fatalf("expected clarification skip log, got %q", stdout.String())
		}
	})

	t.Run("archived clarify conversation falls back to new-conversation", func(t *testing.T) {
		dir := t.TempDir()
		reviewsPath := filepath.Join(dir, "pr-reviews.json")
		if _, err := RegisterReview(reviewsPath, 1, "sha1-r1", 1, "conv-archived-clarify"); err != nil {
			t.Fatal(err)
		}
		gh := &fakePRReviewGH{
			openPRs: []PullRequestInfo{
				{Number: 1, State: "open", CreatedAt: "2026-12-18T01:00:00Z", Title: "Clarify PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha1-r2"}},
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
				return &ConversationInfo{
					Annotations: ConversationAnnotations{Title: "❓ Review PR #1: Clarify PR", Archived: true},
					State:       ConversationState{RunState: "RUN_STATE_IDLE"},
				}, nil
			},
			CmdArgs: baseCmd,
			Stdout:  &stdout,
		})
		if err != nil || !shouldLaunch {
			t.Fatalf("RunPRReviewGate = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
		}
		if args[1] != "new-conversation" || args[2] != "--title=Review PR #1: Clarify PR" {
			t.Fatalf("expected new-conversation for archived clarify thread, got %#v", args)
		}
		if !strings.Contains(stdout.String(), "is archived; starting a fresh conversation") {
			t.Fatalf("expected archived fallback log, got %q", stdout.String())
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
	if err != nil || !shouldLaunch || !strings.Contains(launchArgs[4], "round=1/10") {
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
	if !reflect.DeepEqual(gh.addedLabels[15], []string{DefaultLabelNeedsHumanReview}) {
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
	if !reflect.DeepEqual(gh.addedLabels[21], []string{DefaultLabelNeedsHumanReview}) {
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
	if err != nil || !shouldLaunch || !strings.Contains(args[4], "round=1/10") || len(gh.addedLabels[60]) != 0 {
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


func TestRunPRReviewGateWIPCapArchivingAndUpdatedHead(t *testing.T) {
	// 1. Default (DefaultMaxPendingReviews == 0) does not throttle even with pending human reviews.
	defaultDir := t.TempDir()
	defaultReviews := filepath.Join(defaultDir, ".autoworker", "pr-reviews.json")
	if _, err := RegisterReview(defaultReviews, 10, "aaa1111", 1, "conv-10"); err != nil {
		t.Fatal(err)
	}
	defaultGH := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 10, State: "open", CreatedAt: "2026-12-19T01:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1111"}},
			{Number: 14, State: "open", CreatedAt: "2026-12-19T02:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "hhh1414"}, Labels: []Label{{Name: "needs-human-review"}}},
			{Number: 16, State: "open", CreatedAt: "2026-12-19T03:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "rrr1616"}},
		},
	}
	var stdout bytes.Buffer
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       defaultReviews,
		RepoDir:           defaultDir,
		StateDir:          ".autoworker",
		RepoOwner:         "owner",
		MaxPendingReviews: DefaultMaxPendingReviews,
		Mode:              "artifact",
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return defaultGH, nil },
		CheckQuota:        func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CleanupWT:         func(context.Context, string, int, io.Writer) {},
		CmdArgs:           []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:            &stdout,
	})
	if err != nil || !shouldLaunch || !strings.Contains(stdout.String(), "selected PR #16 (round 1/10") {
		t.Fatalf("default cap = (shouldLaunch=%v, stdout=%q, err=%v)", shouldLaunch, stdout.String(), err)
	}

	// 2. Opt-in MaxPendingReviews=2 with only round 1 eligible archives merged #12 and skips #16 with 0 quota calls.
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".autoworker", "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 10, "aaa1111", 1, "conv-10"); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterReview(reviewsPath, 12, "merged12", 1, "conv-12"); err != nil {
		t.Fatal(err)
	}
	// Launched (non-completed) entry must NOT count as human-waiting.
	if _, _, err := RecordReviewLaunch(reviewsPath, 13, "lan1313", 1, time.Now()); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 10, State: "open", CreatedAt: "2026-12-19T01:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1111"}},
			{Number: 13, State: "open", CreatedAt: "2026-12-19T02:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "lan1313"}}, // non-completed, in cooldown
			{Number: 14, State: "open", CreatedAt: "2026-12-19T03:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "hhh1414"}, Labels: []Label{{Name: "needs-human-review"}}},
			{Number: 15, State: "open", CreatedAt: "2026-12-19T04:00:00Z", Draft: true, User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "drf1515"}, Labels: []Label{{Name: "needs-human-review"}}},
			{Number: 16, State: "open", CreatedAt: "2026-12-19T05:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "rrr1616"}},
		},
		prsByNum: map[int]*PullRequestInfo{
			12: {Number: 12, State: "closed", Merged: true, MergedAt: "2026-12-19T00:00:00Z"},
		},
	}

	// CountPendingHumanReviews should be 2: PR #10 (completed same SHA) and PR #14 (needs-human-review).
	var archived []string
	quotaCalls := 0
	stdout.Reset()
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		StateDir:          ".autoworker",
		RepoOwner:         "owner",
		MaxPendingReviews: 2,
		Mode:              "artifact",
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true}, nil
		},
		Archive: func(_ context.Context, convID string) error {
			archived = append(archived, convID)
			return nil
		},
		CleanupWT: func(context.Context, string, int, io.Writer) {},
		CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:    &stdout,
	})
	if err != nil {
		t.Fatalf("RunPRReviewGate at cap: %v", err)
	}
	if shouldLaunch || quotaCalls != 0 {
		t.Fatalf("expected throttled skip with 0 quota calls, got shouldLaunch=%v quotaCalls=%d", shouldLaunch, quotaCalls)
	}
	if !reflect.DeepEqual(archived, []string{"conv-12"}) {
		t.Fatalf("expected merged PR #12 archived even while throttled, got %v", archived)
	}
	if !strings.Contains(stdout.String(), "pr-review-gate: 2/2 pending reviews waiting on human; skipping new (round 1) reviews.") {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}

	// 3. Cap=3 (below cap 2 < 3) allows launching round 1 PR #16.
	stdout.Reset()
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		StateDir:          ".autoworker",
		RepoOwner:         "owner",
		MaxPendingReviews: 3,
		Mode:              "artifact",
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		CleanupWT: func(context.Context, string, int, io.Writer) {},
		CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:    &stdout,
	})
	if err != nil || !shouldLaunch || quotaCalls != 1 {
		t.Fatalf("below cap = (shouldLaunch=%v, quotaCalls=%d, err=%v)", shouldLaunch, quotaCalls, err)
	}
	if !strings.Contains(stdout.String(), "selected PR #16 (round 1/10") {
		t.Fatalf("expected PR #16 selected, got %q", stdout.String())
	}
}

func TestRunPRReviewGatePendingCapNeverGatesReReviews(t *testing.T) {
	// Opt-in MaxPendingReviews=2 skips older round 1 PR #9 but still launches round 2 PR #11 (updated SHA).
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".autoworker", "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 10, "aaa1111", 1, "conv-10"); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterReview(reviewsPath, 11, "old1111", 1, "conv-11"); err != nil {
		t.Fatal(err)
	}
	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 9, State: "open", CreatedAt: "2026-12-19T00:30:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "r1_9999"}},
			{Number: 10, State: "open", CreatedAt: "2026-12-19T01:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1111"}},
			{Number: 11, State: "open", CreatedAt: "2026-12-19T02:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "new1111"}},
			{Number: 14, State: "open", CreatedAt: "2026-12-19T03:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "hhh1414"}, Labels: []Label{{Name: "needs-human-review"}}},
		},
	}
	quotaCalls := 0
	var stdout bytes.Buffer
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		StateDir:          ".autoworker",
		RepoOwner:         "owner",
		MaxPendingReviews: 2,
		Mode:              "artifact",
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		CleanupWT: func(context.Context, string, int, io.Writer) {},
		CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:    &stdout,
	})
	if err != nil || !shouldLaunch || quotaCalls != 1 {
		t.Fatalf("round 2 from state = (shouldLaunch=%v, quotaCalls=%d, err=%v)", shouldLaunch, quotaCalls, err)
	}
	if !strings.Contains(stdout.String(), "selected PR #11 (round 2/10") {
		t.Fatalf("expected PR #11 (round 2/10) selected over round 1 PR #9, got %q", stdout.String())
	}

	// Round 2 inferred purely from trusted GitHub reviewer markers (no local pr-reviews.json entry) is also never gated.
	markerDir := t.TempDir()
	markerReviews := filepath.Join(markerDir, ".autoworker", "pr-reviews.json")
	if _, err := RegisterReview(markerReviews, 10, "aaa1111", 1, "conv-10"); err != nil {
		t.Fatal(err)
	}
	markerGH := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 9, State: "open", CreatedAt: "2026-12-19T00:30:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "r1_9999"}},
			{Number: 10, State: "open", CreatedAt: "2026-12-19T01:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1111"}},
			{Number: 14, State: "open", CreatedAt: "2026-12-19T02:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "hhh1414"}, Labels: []Label{{Name: "needs-human-review"}}},
			{Number: 17, State: "open", CreatedAt: "2026-12-19T03:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "new1717"}},
		},
		comments: map[int][]Comment{
			17: {{ID: 1, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("custom-reviewer", "old1717", 1)}},
		},
	}
	quotaCalls = 0
	stdout.Reset()
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:          markerReviews,
		RepoDir:              markerDir,
		StateDir:             ".autoworker",
		RepoOwner:            "owner",
		ReviewerMarkerPrefix: "custom-reviewer",
		MaxPendingReviews:    2,
		Mode:                 "artifact",
		GitHubFactory:        func(context.Context) (PRReviewGitHubClient, error) { return markerGH, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		CleanupWT: func(context.Context, string, int, io.Writer) {},
		CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:    &stdout,
	})
	if err != nil || !shouldLaunch || quotaCalls != 1 {
		t.Fatalf("round 2 from marker = (shouldLaunch=%v, quotaCalls=%d, err=%v)", shouldLaunch, quotaCalls, err)
	}
	if !strings.Contains(stdout.String(), "selected PR #17 (round 2/10") {
		t.Fatalf("expected PR #17 (round 2/10) selected over round 1 PR #9, got %q", stdout.String())
	}
}

func TestRunPRReviewGateCustomLabelsAndMarkerPrefix(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".custom", "pr-reviews.json")
	customLabels := LabelsConfig{
		ReviewInProgress: "rev:active",
		NeedsHumanReview: "rev:human",
	}
	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 1, State: "open", CreatedAt: "2026-12-19T01:00:00Z", User: GitHubUser{Login: "owner"}, Labels: []Label{{Name: "rev:active"}}, Head: PullRequestHead{SHA: "aaa1111"}},
			{Number: 2, State: "open", CreatedAt: "2026-12-19T02:00:00Z", User: GitHubUser{Login: "owner"}, Labels: []Label{{Name: "rev:human"}}, Head: PullRequestHead{SHA: "bbb2222"}},
			{Number: 3, State: "open", CreatedAt: "2026-12-19T03:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "ccc3333"}},
			{Number: 4, State: "open", CreatedAt: "2026-12-19T04:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "ddd4444"}},
			{Number: 5, State: "open", CreatedAt: "2026-12-19T05:00:00Z", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "eee5555"}},
		},
		reviews: map[int][]Review{
			// Already reviewed with custom marker prefix -> skipped.
			3: {{ID: 1, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("custom-reviewer", "ccc3333", 1)}},
		},
		comments: map[int][]Comment{
			// Round cap (2) already reached via custom marker comment -> labeled rev:human and skipped.
			4: {{ID: 2, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("custom-reviewer", "old4444", 2)}},
			// Default marker prefix must be ignored when custom prefix is configured.
			5: {{ID: 3, User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: FormatReviewerMarker("", "eee5555", 2)}},
		},
	}

	var stdout bytes.Buffer
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:          reviewsPath,
		RepoDir:              dir,
		StateDir:             ".custom",
		RepoOwner:            "owner",
		Labels:               customLabels,
		ReviewerMarkerPrefix: "custom-reviewer",
		MaxRounds:            2,
		Mode:                 "artifact",
		GitHubFactory:        func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:           func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CleanupWT:            func(context.Context, string, int, io.Writer) {},
		CmdArgs:              []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:               &stdout,
	})
	if err != nil || !shouldLaunch {
		t.Fatalf("RunPRReviewGate custom = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
	}
	if !reflect.DeepEqual(gh.addedLabels[4], []string{"rev:human"}) {
		t.Fatalf("expected PR #4 labeled rev:human, got %v", gh.addedLabels[4])
	}
	if !strings.Contains(stdout.String(), "selected PR #5 (round 1/2") {
		t.Fatalf("expected PR #5 selected at round 1/2 (ignoring default marker), got %q", stdout.String())
	}
}

func TestRunPRReviewGateInvokesArchiveSweepNonFatally(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	gh := &fakePRReviewGH{}
	var stdout, stderr bytes.Buffer
	sweepCalled := false

	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		StateDir:      ".review-panel",
		RepoOwner:     "owner",
		Mode:          "artifact",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		ArchiveSweep: func(context.Context) (*ArchiveSweepResult, error) {
			sweepCalled = true
			return &ArchiveSweepResult{Swept: []string{"auto-1"}, Errors: []string{"auto-2: boom"}}, errors.New("partial error")
		},
		CleanupWT: func(context.Context, string, int, io.Writer) {},
		CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:    &stdout,
		Stderr:    &stderr,
	})
	if err != nil || shouldLaunch || !sweepCalled {
		t.Fatalf("RunPRReviewGate sweep = (shouldLaunch=%v, sweepCalled=%v, err=%v)", shouldLaunch, sweepCalled, err)
	}
	if !strings.Contains(stdout.String(), "archive sweep archived 1 finished auto conversation(s)") {
		t.Fatalf("expected archive sweep summary in stdout, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "archive sweep failed: partial error") || !strings.Contains(stderr.String(), "auto-2: boom") {
		t.Fatalf("expected non-fatal sweep warnings in stderr, got %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	_, shouldLaunch, err = RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		StateDir:      ".review-panel",
		RepoOwner:     "owner",
		Mode:          "artifact",
		DryRun:        true,
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		ArchiveSweep: func(context.Context) (*ArchiveSweepResult, error) {
			return &ArchiveSweepResult{Swept: []string{"auto-1", "auto-2"}}, nil
		},
		CleanupWT: func(context.Context, string, int, io.Writer) {},
		CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:    &stdout,
		Stderr:    &stderr,
	})
	if err != nil || shouldLaunch {
		t.Fatalf("RunPRReviewGate dry-run sweep = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
	}
	if !strings.Contains(stdout.String(), "DRY_RUN: archive sweep would archive 2 finished auto conversation(s): auto-1, auto-2") {
		t.Fatalf("expected dry-run archive sweep output, got %q", stdout.String())
	}
}

func TestRunPRReviewGateSkipsConflictedPR(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	mergeableFalse := false
	mergeableTrue := true

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 40, State: "open", CreatedAt: "2026-12-26T21:11:28Z", Title: "Conflicted older PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1111"}},
			{Number: 42, State: "open", CreatedAt: "2026-12-26T22:23:52Z", Title: "Clean newer PR", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "bbb2222"}},
		},
		prsByNum: map[int]*PullRequestInfo{
			40: {Number: 40, State: "open", Mergeable: &mergeableFalse, MergeableState: "dirty"},
			42: {Number: 42, State: "open", Mergeable: &mergeableTrue, MergeableState: "clean"},
		},
	}

	var stdout bytes.Buffer
	_, shouldLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		StateDir:      ".review-panel",
		RepoOwner:     "owner",
		Mode:          "artifact",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CleanupWT:     func(context.Context, string, int, io.Writer) {},
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:        &stdout,
	})
	if err != nil || !shouldLaunch {
		t.Fatalf("RunPRReviewGate = (shouldLaunch=%v, err=%v)", shouldLaunch, err)
	}
	if !strings.Contains(stdout.String(), "PR #40 has merge conflicts") || !strings.Contains(stdout.String(), "selected PR #42") {
		t.Fatalf("expected PR #40 skipped and PR #42 selected, got %q", stdout.String())
	}
	if len(gh.addedLabels[40]) != 0 {
		t.Fatalf("expected no needs-human-review label on conflicted PR #40, got %v", gh.addedLabels[40])
	}

	t.Run("active conversation skipped before GetPullRequest conflict check", func(t *testing.T) {
		subDir := t.TempDir()
		subReviewsPath := filepath.Join(subDir, ".review-panel", "pr-reviews.json")
		if err := SaveReviewsAtomic(subReviewsPath, &ReviewsFile{
			Reviews: map[string]*ReviewEntry{
				"40": {
					PR:             40,
					HeadSHA:        "old0000",
					ConversationID: "40404040-4040-4040-4040-404040404040",
					Round:          1,
					Status:         ReviewStatusCompleted,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		var gotPRs []int
		subGH := &fakePRReviewGH{
			openPRs: gh.openPRs,
			prsByNum: map[int]*PullRequestInfo{
				40: {Number: 40, State: "open", Mergeable: &mergeableFalse, MergeableState: "dirty"},
				42: {Number: 42, State: "open", Mergeable: &mergeableTrue, MergeableState: "clean"},
			},
			onGetPR: func(prNum int) {
				gotPRs = append(gotPRs, prNum)
			},
		}

		var subStdout bytes.Buffer
		_, subLaunch, err := RunPRReviewGate(context.Background(), PRReviewGateOptions{
			ReviewsPath:   subReviewsPath,
			RepoDir:       subDir,
			StateDir:      ".review-panel",
			RepoOwner:     "owner",
			Mode:          "artifact",
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return subGH, nil },
			CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
			InspectConversation: func(_ context.Context, convID string) (*ConversationInfo, error) {
				if convID == "40404040-4040-4040-4040-404040404040" {
					return &ConversationInfo{
						State: ConversationState{RunState: "RUN_STATE_RUNNING"},
					}, nil
				}
				return nil, errors.New("unexpected conversation ID")
			},
			CleanupWT: func(context.Context, string, int, io.Writer) {},
			CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
			Stdout:    &subStdout,
		})
		if err != nil || !subLaunch {
			t.Fatalf("RunPRReviewGate = (shouldLaunch=%v, err=%v)", subLaunch, err)
		}
		for _, n := range gotPRs {
			if n == 40 {
				t.Fatalf("expected GetPullRequest not called for active PR #40, got calls=%v", gotPRs)
			}
		}
		if !strings.Contains(subStdout.String(), "is RUN_STATE_RUNNING; skipping") || !strings.Contains(subStdout.String(), "selected PR #42") {
			t.Fatalf("expected PR #40 skipped as running and PR #42 selected, got %q", subStdout.String())
		}
	})
}

func TestRunPRReviewGateBatchThrottlesOnlyRound1(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	if err := SaveReviewsAtomic(reviewsPath, &ReviewsFile{
		Reviews: map[string]*ReviewEntry{
			"11": {PR: 11, HeadSHA: "old1111", ConversationID: "11111111-1111-1111-1111-111111111111", Round: 1, Status: ReviewStatusCompleted},
			"13": {PR: 13, HeadSHA: "old3333", ConversationID: "33333333-3333-3333-3333-333333333333", Round: 2, Status: ReviewStatusCompleted},
		},
	}); err != nil {
		t.Fatalf("SaveReviewsAtomic: %v", err)
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 10, State: "open", CreatedAt: "2026-12-26T20:00:00Z", Title: "Round 1 oldest", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1010"}},
			{Number: 11, State: "open", CreatedAt: "2026-12-26T20:05:00Z", Title: "Round 2 first", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "bbb1111"}},
			{Number: 12, State: "open", CreatedAt: "2026-12-26T20:10:00Z", Title: "Round 1 newer", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "ccc1212"}},
			{Number: 13, State: "open", CreatedAt: "2026-12-26T20:15:00Z", Title: "Round 3 second", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "ddd1313"}},
		},
	}

	var stdout bytes.Buffer
	launches, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		StateDir:      ".review-panel",
		RepoOwner:     "owner",
		Mode:          "artifact",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CleanupWT:     func(context.Context, string, int, io.Writer) {},
		CmdArgs:       []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:        &stdout,
	})
	if err != nil {
		t.Fatalf("RunPRReviewGateBatch: %v", err)
	}
	if len(launches) != 3 {
		t.Fatalf("got %d launches, want 3 (PR #11, #13, #10); stdout=%q", len(launches), stdout.String())
	}
	// Verify order: round > 1 first (#11 then #13), then single round 1 (#10).
	wantOrder := []string{"PR #11", "PR #13", "PR #10"}
	for i, want := range wantOrder {
		joined := strings.Join(launches[i], " ")
		if !strings.Contains(joined, want) {
			t.Fatalf("launch[%d] = %q, want substring %q", i, joined, want)
		}
	}
	if strings.Contains(stdout.String(), "selected PR #12") {
		t.Fatalf("expected second round-1 PR #12 throttled, got stdout=%q", stdout.String())
	}

	// Verify all three launches were persisted.
	rf, _, err := LoadReviews(reviewsPath)
	if err != nil {
		t.Fatalf("LoadReviews: %v", err)
	}
	for _, key := range []string{"10", "11", "13"} {
		if rf.Reviews[key] == nil || rf.Reviews[key].Status != ReviewStatusLaunched {
			t.Fatalf("expected PR #%s recorded as launched, got %+v", key, rf.Reviews[key])
		}
	}
	if rf.Reviews["12"] != nil {
		t.Fatalf("expected PR #12 not recorded, got %+v", rf.Reviews["12"])
	}
}

func TestRunPRReviewGateBatchPendingCapAndDryRun(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	if err := SaveReviewsAtomic(reviewsPath, &ReviewsFile{
		Reviews: map[string]*ReviewEntry{
			"20": {PR: 20, HeadSHA: "old2020", ConversationID: "20202020-2020-2020-2020-202020202020", Round: 1, Status: ReviewStatusCompleted},
			"21": {PR: 21, HeadSHA: "old2121", ConversationID: "21212121-2121-2121-2121-212121212121", Round: 2, Status: ReviewStatusCompleted},
			"22": {PR: 22, HeadSHA: "done222", ConversationID: "22222222-2222-2222-2222-222222222222", Round: 1, Status: ReviewStatusCompleted},
		},
	}); err != nil {
		t.Fatalf("SaveReviewsAtomic: %v", err)
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 19, State: "open", CreatedAt: "2026-12-26T20:00:00Z", Title: "Round 1 blocked by cap", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "aaa1919"}},
			{Number: 20, State: "open", CreatedAt: "2026-12-26T20:05:00Z", Title: "Round 2 drain", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "bbb2020"}},
			{Number: 21, State: "open", CreatedAt: "2026-12-26T20:10:00Z", Title: "Round 3 drain", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "ccc2121"}},
			{Number: 22, State: "open", CreatedAt: "2026-12-26T20:15:00Z", Title: "Waiting on human", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "done222"}},
		},
	}

	var stdout bytes.Buffer
	launches, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           dir,
		StateDir:          ".review-panel",
		RepoOwner:         "owner",
		Mode:              "artifact",
		MaxPendingReviews: 1,
		DryRun:            true,
		GitHubFactory:     func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:        func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		CleanupWT:         func(context.Context, string, int, io.Writer) {},
		CmdArgs:           []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:            &stdout,
	})
	if err != nil {
		t.Fatalf("RunPRReviewGateBatch dry-run: %v", err)
	}
	if len(launches) != 0 {
		t.Fatalf("expected 0 launches in dry-run, got %d", len(launches))
	}
	out := stdout.String()
	if !strings.Contains(out, "would wake existing reviewer conversation 20202020-2020-2020-2020-202020202020 for PR #20") ||
		!strings.Contains(out, "would wake existing reviewer conversation 21212121-2121-2121-2121-212121212121 for PR #21") ||
		strings.Contains(out, "PR #19") {
		t.Fatalf("unexpected dry-run batch output: %q", out)
	}
}

func TestRunPRReviewGateBatchReReviewCapAndAlreadyCompleted(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	if err := SaveReviewsAtomic(reviewsPath, &ReviewsFile{
		Reviews: map[string]*ReviewEntry{
			"30": {PR: 30, HeadSHA: "old3030", ConversationID: "30303030-3030-3030-3030-303030303030", Round: 1, Status: ReviewStatusCompleted},
			"31": {PR: 31, HeadSHA: "old3131", ConversationID: "31313131-3131-3131-3131-313131313131", Round: 1, Status: ReviewStatusCompleted},
			"32": {PR: 32, HeadSHA: "old3232", ConversationID: "32323232-3232-3232-3232-323232323232", Round: 1, Status: ReviewStatusCompleted},
		},
	}); err != nil {
		t.Fatalf("SaveReviewsAtomic: %v", err)
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 30, State: "open", CreatedAt: "2026-12-26T20:00:00Z", Title: "Re-review 1 (concurrent complete)", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "new3030"}},
			{Number: 31, State: "open", CreatedAt: "2026-12-26T20:05:00Z", Title: "Re-review 2 (launches)", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "new3131"}},
			{Number: 32, State: "open", CreatedAt: "2026-12-26T20:10:00Z", Title: "Re-review 3 (capped)", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "new3232"}},
			{Number: 33, State: "open", CreatedAt: "2026-12-26T20:15:00Z", Title: "Round 1 allowed", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "new3333"}},
		},
	}

	var stdout bytes.Buffer
	launches, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:         reviewsPath,
		RepoDir:             dir,
		StateDir:            ".review-panel",
		RepoOwner:           "owner",
		Mode:                "artifact",
		MaxReReviewsPerTick: 2,
		GitHubFactory:       func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			// Simulate concurrent completion of PR #30 right before recording launches.
			rf, _, loadErr := LoadReviews(reviewsPath)
			if loadErr != nil {
				return nil, loadErr
			}
			rf.Reviews["30"].HeadSHA = "new3030"
			rf.Reviews["30"].Round = 2
			rf.Reviews["30"].Status = ReviewStatusCompleted
			if saveErr := SaveReviewsAtomic(reviewsPath, rf); saveErr != nil {
				return nil, saveErr
			}
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		CleanupWT: func(context.Context, string, int, io.Writer) {},
		CmdArgs:   []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:    &stdout,
	})
	if err != nil {
		t.Fatalf("RunPRReviewGateBatch: %v", err)
	}
	if len(launches) != 2 {
		t.Fatalf("got %d launches, want 2 (PR #31, #33); stdout=%q", len(launches), stdout.String())
	}
	for i, want := range []string{"PR #31", "PR #33"} {
		if joined := strings.Join(launches[i], " "); !strings.Contains(joined, want) {
			t.Fatalf("launch[%d] = %q, want substring %q", i, joined, want)
		}
	}
	if !strings.Contains(stdout.String(), "PR #30 head new3030 already completed concurrently") {
		t.Fatalf("expected concurrent completion skip log, got %q", stdout.String())
	}
	if strings.Contains(stdout.String(), "selected PR #32") {
		t.Fatalf("expected PR #32 capped by MaxReReviewsPerTick=2, got %q", stdout.String())
	}
}

func TestRunPRReviewGateSkipsPinnedOrStarredArchiveWithoutRetrying(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 50, "sha50", 1, "conv-pinned-50"); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRReviewGH{
		prsByNum: map[int]*PullRequestInfo{
			50: {Number: 50, State: "closed", Merged: true},
		},
	}

	var cleaned []int
	var stdout, stderr bytes.Buffer
	launches, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:   reviewsPath,
		RepoDir:       dir,
		RepoOwner:     "owner",
		GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		Archive: func(_ context.Context, convID string) error {
			return &ArchiveSkippedError{Reason: "pinned"}
		},
		CleanupWT: func(_ context.Context, _ string, prNum int, _ io.Writer) {
			cleaned = append(cleaned, prNum)
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	if err != nil {
		t.Fatalf("RunPRReviewGateBatch: %v", err)
	}
	if len(launches) != 0 {
		t.Fatalf("expected 0 launches, got %d", len(launches))
	}
	if !reflect.DeepEqual(cleaned, []int{50}) {
		t.Fatalf("cleaned = %v, want [50]", cleaned)
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr for skipped archive, got %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "pr-review-gate: skipping archive for review conversation conv-pinned-50 for PR #50 (archive skipped: pinned).") {
		t.Fatalf("unexpected stdout:\n%s", stdout.String())
	}
	rf, _, err := LoadReviews(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(rf.Reviews) != 0 {
		t.Fatalf("expected tracked PR #50 removed without pending retries, got %+v", rf.Reviews)
	}
}

func TestRunPRReviewGateCommentReplyWakeAndDedup(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	if _, err := RegisterReview(reviewsPath, 68, "2b3b88a", 3, "conv-68"); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{
				Number:    68,
				State:     "open",
				CreatedAt: "2026-12-28T08:00:00Z",
				Title:     "Fix reviewer handoff",
				HTMLURL:   "https://github.com/owner/repo/pull/68",
				User:      GitHubUser{Login: "owner"},
				Head:      PullRequestHead{SHA: "2b3b88a"},
			},
		},
		reviews: map[int][]Review{
			68: {
				{
					ID:                6536353800,
					State:             "COMMENTED",
					SubmittedAt:       "2026-12-28T10:00:00Z",
					User:              GitHubUser{Login: "review-panel-reviewer[bot]"},
					AuthorAssociation: "NONE",
					Body:              "Non-blocking suggestion.\n\n" + FormatReviewerMarker("", "2b3b88a", 3),
				},
			},
		},
		comments: map[int][]Comment{
			68: {
				{
					ID:                8163992334,
					CreatedAt:         "2026-12-28T10:05:00Z",
					User:              GitHubUser{Login: "owner"},
					AuthorAssociation: "OWNER",
					Body:              "Deferring non-blocking refactors to a follow-up PR; no further commits planned.\n\n" + DefaultAgentMarker,
				},
			},
		},
	}

	inspectWaiting := func(_ context.Context, _ string) (*ConversationInfo, error) {
		return &ConversationInfo{
			State:       ConversationState{RunState: "RUN_STATE_IDLE"},
			Annotations: ConversationAnnotations{Title: "💤 Review PR #68: Fix reviewer handoff"},
		}, nil
	}

	// Dry-run reports wakeup without mutating LastCommentID.
	var dryOut bytes.Buffer
	dryLaunches, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:         reviewsPath,
		RepoDir:             dir,
		RepoOwner:           "owner",
		AllowedAuthors:      []string{"review-panel-reviewer[bot]"},
		ReviewerLogin:       "review-panel-reviewer[bot]",
		MaxRounds:           10,
		Mode:                "auto",
		DryRun:              true,
		GitHubFactory:       func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:          func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		InspectConversation: inspectWaiting,
		CmdArgs:             []string{"agentapi", "new-conversation", "--model=m", "--", "Base prompt"},
		Stdout:              &dryOut,
	})
	if err != nil {
		t.Fatalf("dry-run RunPRReviewGateBatch: %v", err)
	}
	if len(dryLaunches) != 0 {
		t.Fatalf("expected 0 launches on dry-run, got %d", len(dryLaunches))
	}
	if !strings.Contains(dryOut.String(), "would wake existing reviewer conversation conv-68 for PR #68 (comment-reply #8163992334)") {
		t.Fatalf("unexpected dry-run stdout:\n%s", dryOut.String())
	}
	rfDry, _, _ := LoadReviews(reviewsPath)
	if rfDry.Reviews["68"].LastCommentID != 0 {
		t.Fatalf("expected dry-run not to persist LastCommentID, got %d", rfDry.Reviews["68"].LastCommentID)
	}

	// Live tick wakes existing conversation without incrementing round and persists LastCommentID/LastCommentAt.
	var stdout bytes.Buffer
	launches, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:         reviewsPath,
		RepoDir:             dir,
		RepoOwner:           "owner",
		AllowedAuthors:      []string{"review-panel-reviewer[bot]"},
		ReviewerLogin:       "review-panel-reviewer[bot]",
		MaxRounds:           10,
		Mode:                "auto",
		GitHubFactory:       func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:          func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		InspectConversation: inspectWaiting,
		CmdArgs:             []string{"agentapi", "new-conversation", "--model=m", "--", "Base prompt"},
		Stdout:              &stdout,
	})
	if err != nil {
		t.Fatalf("RunPRReviewGateBatch: %v", err)
	}
	if len(launches) != 1 {
		t.Fatalf("expected 1 comment-reply launch, got %d (stdout=%s)", len(launches), stdout.String())
	}
	wantPrefix := []string{"agentapi", "send-message", "--as-user", "--model=m", "--", "conv-68"}
	if len(launches[0]) != 7 || !reflect.DeepEqual(launches[0][:6], wantPrefix) {
		t.Fatalf("unexpected send-message args: %#v", launches[0])
	}
	prompt := launches[0][6]
	for _, want := range []string{
		"PR #68 (head=2b3b88a, author=owner, round=3/10, mode=auto, wake=comment-reply, comment_id=8163992334",
		"Comment-reply wakeup in the existing PR conversation",
		"do NOT increment the review round",
		"approval ✋ if a reply appears to resolve a prior REQUEST_CHANGES review without a new commit",
		"clean 🟢 only after an APPROVE is actually submitted",
		"latest #8163992334 by @owner",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("comment-reply prompt missing %q:\n%s", want, prompt)
		}
	}

	rf, _, err := LoadReviews(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	gotEntry := rf.Reviews["68"]
	if gotEntry == nil || gotEntry.Status != ReviewStatusCompleted || gotEntry.Round != 3 ||
		gotEntry.LastCommentID != 8163992334 || gotEntry.LastCommentAt != "2026-12-28T10:05:00Z" {
		t.Fatalf("unexpected persisted review entry: %+v", gotEntry)
	}

	// Second tick with the same comment must NOT re-trigger.
	launches2, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:         reviewsPath,
		RepoDir:             dir,
		RepoOwner:           "owner",
		AllowedAuthors:      []string{"review-panel-reviewer[bot]"},
		ReviewerLogin:       "review-panel-reviewer[bot]",
		MaxRounds:           10,
		Mode:                "auto",
		GitHubFactory:       func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:          func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		InspectConversation: inspectWaiting,
		CmdArgs:             []string{"agentapi", "new-conversation", "--model=m", "--", "Base prompt"},
	})
	if err != nil {
		t.Fatalf("second RunPRReviewGateBatch: %v", err)
	}
	if len(launches2) != 0 {
		t.Fatalf("expected 0 launches for already-handled comment, got %#v", launches2)
	}

	// A newer trusted reply triggers via RunPRReviewGateBatchPlan; invoking Rollback
	// restores LastCommentID/LastCommentAt so a transient send-message failure retries cleanly.
	gh.comments[68] = append(gh.comments[68], Comment{
		ID:                8163999999,
		CreatedAt:         "2026-12-28T10:15:00Z",
		User:              GitHubUser{Login: "owner"},
		AuthorAssociation: "OWNER",
		Body:              "Updated follow-up issue #71.",
	})
	plans3, err := RunPRReviewGateBatchPlan(context.Background(), PRReviewGateOptions{
		ReviewsPath:         reviewsPath,
		RepoDir:             dir,
		RepoOwner:           "owner",
		AllowedAuthors:      []string{"review-panel-reviewer[bot]"},
		ReviewerLogin:       "review-panel-reviewer[bot]",
		MaxRounds:           10,
		Mode:                "auto",
		GitHubFactory:       func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:          func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		InspectConversation: inspectWaiting,
		CmdArgs:             []string{"agentapi", "new-conversation", "--model=m", "--", "Base prompt"},
	})
	if err != nil {
		t.Fatalf("third RunPRReviewGateBatchPlan: %v", err)
	}
	if len(plans3) != 1 || !strings.Contains(plans3[0].Args[6], "comment_id=8163999999") || plans3[0].Rollback == nil {
		t.Fatalf("expected 1 plan with Rollback for comment #8163999999, got %#v", plans3)
	}
	rf3, _, _ := LoadReviews(reviewsPath)
	if rf3.Reviews["68"].LastCommentID != 8163999999 {
		t.Fatalf("LastCommentID = %d, want 8163999999", rf3.Reviews["68"].LastCommentID)
	}
	if err := plans3[0].Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	rfRolledBack, _, _ := LoadReviews(reviewsPath)
	if rfRolledBack.Reviews["68"].LastCommentID != 8163992334 || rfRolledBack.Reviews["68"].LastCommentAt != "2026-12-28T10:05:00Z" {
		t.Fatalf("expected Rollback to restore 8163992334, got %+v", rfRolledBack.Reviews["68"])
	}
}

func TestRunPRReviewGateCommentReplyGuards(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	for _, pr := range []struct {
		num int
		sha string
		cid string
	}{
		{71, "sha71", "conv-71"}, // bot self-authored comment + stall marker + untrusted + pre-review comment
		{72, "sha72", "conv-72"}, // APPROVED review
		{73, "sha73", "conv-73"}, // self-authored APPROVE downgraded to COMMENTED + agentMarker
		{74, "sha74", "conv-74"}, // artifact mode (no published GitHub review)
		{75, "sha75", "conv-75"}, // conversation in clarify (❓) state
		{76, "sha76", "conv-76"}, // conversation in clean (🟢) state
		{77, "sha77", "conv-77"}, // conversation archived
	} {
		if _, err := RegisterReview(reviewsPath, pr.num, pr.sha, 1, pr.cid); err != nil {
			t.Fatal(err)
		}
	}

	gh := &fakePRReviewGH{
		openPRs: []PullRequestInfo{
			{Number: 71, State: "open", CreatedAt: "2026-12-28T08:00:00Z", Title: "PR 71", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha71"}},
			{Number: 72, State: "open", CreatedAt: "2026-12-28T08:01:00Z", Title: "PR 72", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha72"}},
			{Number: 73, State: "open", CreatedAt: "2026-12-28T08:02:00Z", Title: "PR 73", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha73"}},
			{Number: 74, State: "open", CreatedAt: "2026-12-28T08:03:00Z", Title: "PR 74", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha74"}},
			{Number: 75, State: "open", CreatedAt: "2026-12-28T08:04:00Z", Title: "PR 75", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha75"}},
			{Number: 76, State: "open", CreatedAt: "2026-12-28T08:05:00Z", Title: "PR 76", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha76"}},
			{Number: 77, State: "open", CreatedAt: "2026-12-28T08:06:00Z", Title: "PR 77", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha77"}},
		},
		reviews: map[int][]Review{
			71: {{ID: 1, State: "COMMENTED", SubmittedAt: "2026-12-28T10:00:00Z", User: GitHubUser{Login: "reviewer-bot"}, Body: "nit\n" + FormatReviewerMarker("", "sha71", 1)}},
			72: {{ID: 2, State: "APPROVED", SubmittedAt: "2026-12-28T10:00:00Z", User: GitHubUser{Login: "reviewer-bot"}, Body: "LGTM\n" + FormatReviewerMarker("", "sha72", 1)}},
			73: {{ID: 3, State: "COMMENTED", SubmittedAt: "2026-12-28T10:00:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "LGTM\n" + FormatReviewerMarker("", "sha73", 1) + "\n" + DefaultAgentMarker}},
			75: {{ID: 5, State: "CHANGES_REQUESTED", SubmittedAt: "2026-12-28T10:00:00Z", User: GitHubUser{Login: "reviewer-bot"}, Body: "fix\n" + FormatReviewerMarker("", "sha75", 1)}},
			76: {{ID: 6, State: "COMMENTED", SubmittedAt: "2026-12-28T10:00:00Z", User: GitHubUser{Login: "reviewer-bot"}, Body: "nit\n" + FormatReviewerMarker("", "sha76", 1)}},
			77: {{ID: 7, State: "COMMENTED", SubmittedAt: "2026-12-28T10:00:00Z", User: GitHubUser{Login: "reviewer-bot"}, Body: "nit\n" + FormatReviewerMarker("", "sha77", 1)}},
		},
		comments: map[int][]Comment{
			71: {
				// Pre-review comment (before 10:00:00Z)
				{ID: 10, CreatedAt: "2026-12-28T09:59:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Earlier reply"},
				// Reviewer bot self-authored comment
				{ID: 11, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "reviewer-bot"}, AuthorAssociation: "NONE", Body: "Bot follow-up"},
				// Reviewer stall marker comment
				{ID: 12, CreatedAt: "2026-12-28T10:06:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Paused\n" + FormatReviewerStallMarker("", "sha71")},
				// Untrusted stranger comment
				{ID: 13, CreatedAt: "2026-12-28T10:07:00Z", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE", Body: "Drive-by"},
			},
			72: {{ID: 20, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Thanks!"}},
			73: {{ID: 30, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Thanks!"}},
			74: {{ID: 40, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Any updates?"}},
			75: {{ID: 50, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Reply while clarify"}},
			76: {{ID: 60, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Reply while clean"}},
			77: {{ID: 70, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Reply while archived"}},
		},
	}

	// Clear CompletedAt on PR #78 to verify fail-closed behavior when neither
	// review.SubmittedAt nor entry.CompletedAt parses as RFC3339.
	if _, err := RegisterReview(reviewsPath, 78, "sha78", 1, "conv-78"); err != nil {
		t.Fatal(err)
	}
	if err := WithReviewsLock(reviewsPath, func() error {
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			return err
		}
		rf.Reviews["78"].CompletedAt = ""
		return SaveReviewsAtomic(reviewsPath, rf)
	}); err != nil {
		t.Fatal(err)
	}

	var fetchedIC []int
	var fetchedRev []int
	gh.openPRs = append(gh.openPRs, PullRequestInfo{
		Number: 78, State: "open", CreatedAt: "2026-12-28T08:07:00Z", Title: "PR 78", User: GitHubUser{Login: "owner"}, Head: PullRequestHead{SHA: "sha78"},
	})
	gh.reviews[78] = []Review{{ID: 8, State: "COMMENTED", SubmittedAt: "", User: GitHubUser{Login: "reviewer-bot"}, Body: "nit\n" + FormatReviewerMarker("", "sha78", 1)}}
	gh.comments[78] = []Comment{{ID: 80, CreatedAt: "2026-12-28T10:05:00Z", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER", Body: "Reply with no cutoff"}}
	gh.onListIC = func(prNum int) { fetchedIC = append(fetchedIC, prNum) }
	gh.onListRev = func(prNum int) { fetchedRev = append(fetchedRev, prNum) }

	inspect := func(_ context.Context, convID string) (*ConversationInfo, error) {
		switch convID {
		case "conv-75":
			return &ConversationInfo{Annotations: ConversationAnnotations{Title: "❓ Review PR #75"}}, nil
		case "conv-76":
			return &ConversationInfo{Annotations: ConversationAnnotations{Title: "🟢 Review PR #76"}}, nil
		case "conv-77":
			return &ConversationInfo{Annotations: ConversationAnnotations{Title: "💤 Review PR #77", Archived: true}}, nil
		default:
			return &ConversationInfo{Annotations: ConversationAnnotations{Title: "💤 Review"}}, nil
		}
	}

	launches, err := RunPRReviewGateBatch(context.Background(), PRReviewGateOptions{
		ReviewsPath:         reviewsPath,
		RepoDir:             dir,
		RepoOwner:           "owner",
		AllowedAuthors:      []string{"reviewer-bot"},
		ReviewerLogin:       "reviewer-bot",
		Mode:                "auto",
		GitHubFactory:       func(context.Context) (PRReviewGitHubClient, error) { return gh, nil },
		CheckQuota:          func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		InspectConversation: inspect,
		CmdArgs:             []string{"agentapi", "new-conversation", "--", "Prompt"},
	})
	if err != nil {
		t.Fatalf("RunPRReviewGateBatch: %v", err)
	}
	if len(launches) != 0 {
		t.Fatalf("expected 0 launches when all comment-reply guards filter candidates, got %#v", launches)
	}
	for _, skippedPR := range []int{75, 76, 77} {
		for _, got := range fetchedIC {
			if got == skippedPR {
				t.Errorf("expected PR #%d to short-circuit before ListIssueComments, got calls=%v", skippedPR, fetchedIC)
			}
		}
		for _, got := range fetchedRev {
			if got == skippedPR {
				t.Errorf("expected PR #%d to short-circuit before ListPullReviews, got calls=%v", skippedPR, fetchedRev)
			}
		}
	}
}

func TestRunPRReviewGateBatchPlanRunLockSkipsWhenBusy(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, DefaultStateDir, "pr-reviews.json")

	var stdout bytes.Buffer
	err := WithRoleRunLock(filepath.Dir(reviewsPath), RolePRReviewer, func() error {
		plans, runErr := RunPRReviewGateBatchPlan(context.Background(), PRReviewGateOptions{
			ReviewsPath: reviewsPath,
			RepoDir:     dir,
			StateDir:    DefaultStateDir,
			RepoOwner:   "owner",
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) {
				t.Fatal("GitHubFactory must not be called while run lock is held")
				return nil, nil
			},
			CheckQuota: func(context.Context) (*QuotaResult, error) {
				t.Fatal("CheckQuota must not be called while run lock is held")
				return nil, nil
			},
			ArchiveSweep: func(context.Context) (*ArchiveSweepResult, error) {
				t.Fatal("ArchiveSweep must not be called while run lock is held")
				return nil, nil
			},
			CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
			Stdout:  &stdout,
		})
		if runErr != nil {
			t.Fatalf("RunPRReviewGateBatchPlan while locked: %v", runErr)
		}
		if len(plans) != 0 {
			t.Fatalf("expected 0 plans while locked, got %#v", plans)
		}
		if !strings.Contains(stdout.String(), "another run is already in progress") {
			t.Fatalf("expected busy status line, got %q", stdout.String())
		}

		// DryRun bypasses the run lock so read-only checks do not conflict with live runs.
		dryCalled := false
		var dryOut bytes.Buffer
		if _, dryErr := RunPRReviewGateBatchPlan(context.Background(), PRReviewGateOptions{
			ReviewsPath: reviewsPath,
			RepoDir:     dir,
			StateDir:    DefaultStateDir,
			RepoOwner:   "owner",
			DryRun:      true,
			GitHubFactory: func(context.Context) (PRReviewGitHubClient, error) {
				dryCalled = true
				return &fakePRReviewGH{}, nil
			},
			CmdArgs: []string{"agentapi", "new-conversation", "--", "Prompt"},
			Stdout:  &dryOut,
		}); dryErr != nil {
			t.Fatalf("RunPRReviewGateBatchPlan DryRun while locked: %v", dryErr)
		}
		if !dryCalled {
			t.Fatal("expected DryRun RunPRReviewGateBatchPlan to proceed while run lock is held")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithRoleRunLock: %v", err)
	}
}

