package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type fakePRWatchGH struct {
	prs            map[int]*PullRequestInfo
	prErrs         map[int]error
	issueComments  map[int][]Comment
	reviews        map[int][]Review
	reviewComments map[int][]Comment
	failedChecks   map[string][]string
	onGetPR        func(prNum int)
}

func (f *fakePRWatchGH) GetPullRequest(_ context.Context, prNum int) (*PullRequestInfo, error) {
	if f.onGetPR != nil {
		f.onGetPR(prNum)
	}
	if err, ok := f.prErrs[prNum]; ok {
		return nil, err
	}
	pr, ok := f.prs[prNum]
	if !ok {
		return nil, errors.New("not found")
	}
	return pr, nil
}

func (f *fakePRWatchGH) ListIssueComments(_ context.Context, prNum int) ([]Comment, error) {
	return f.issueComments[prNum], nil
}

func (f *fakePRWatchGH) ListPullReviews(_ context.Context, prNum int) ([]Review, error) {
	return f.reviews[prNum], nil
}

func (f *fakePRWatchGH) ListPullReviewComments(_ context.Context, prNum int) ([]Comment, error) {
	return f.reviewComments[prNum], nil
}

func (f *fakePRWatchGH) ListFailedChecks(_ context.Context, sha string) ([]string, error) {
	return f.failedChecks[sha], nil
}

func TestPollWatchesMissingOrEmptySkipsEverything(t *testing.T) {
	dir := t.TempDir()
	missingPath := filepath.Join(dir, "missing.json")
	ghCalled := false
	quotaCalled := false

	var stdout bytes.Buffer
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: missingPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			ghCalled = true
			return nil, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalled = true
			return nil, nil
		},
		Stdout: &stdout,
	})
	if err != nil {
		t.Fatalf("PollWatches missing: %v", err)
	}
	if ghCalled || quotaCalled {
		t.Fatalf("expected 0 GitHub/agy calls, got gh=%v quota=%v", ghCalled, quotaCalled)
	}
	if !strings.Contains(stdout.String(), "no watched PRs") {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}

	emptyPath := filepath.Join(dir, "empty.json")
	if err := SaveWatchesAtomic(emptyPath, &WatchesFile{}); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	err = PollWatches(context.Background(), PollOptions{
		WatchesPath: emptyPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			ghCalled = true
			return nil, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalled = true
			return nil, nil
		},
		Stdout: &stdout,
	})
	if err != nil || ghCalled || quotaCalled {
		t.Fatalf("empty watches failed: err=%v gh=%v quota=%v", err, ghCalled, quotaCalled)
	}
}

func TestArchiveConversationRequest(t *testing.T) {
	var seenPaths []string
	var gotHeader, gotProto, gotCT string
	var gotUpdateBody map[string]any

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		gotHeader = r.Header.Get("x-antigravity-csrf-token")
		gotProto = r.Header.Get("Connect-Protocol-Version")
		gotCT = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"conversation":{"id":"conv-123","annotations":{"pinned":false,"starred":false,"archived":false}}}`))
		case "/product.v1.ConversationService/UpdateConversation":
			_ = json.Unmarshal(b, &gotUpdateBody)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	if err := ArchiveConversation(context.Background(), newTestHTTPClient(handler), "127.0.0.1:8080", "csrf-xyz", "conv-123"); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	wantPaths := []string{
		"/product.v1.ConversationService/GetConversation",
		"/product.v1.ConversationService/UpdateConversation",
	}
	if !reflect.DeepEqual(seenPaths, wantPaths) {
		t.Fatalf("paths = %v, want %v", seenPaths, wantPaths)
	}
	if gotHeader != "csrf-xyz" || gotProto != "1" || gotCT != "application/json" {
		t.Fatalf("unexpected headers: csrf=%q proto=%q ct=%q", gotHeader, gotProto, gotCT)
	}
	if gotUpdateBody["conversationId"] != "conv-123" {
		t.Fatalf("unexpected body: %+v", gotUpdateBody)
	}
	anns, _ := gotUpdateBody["annotations"].(map[string]any)
	if anns["archived"] != true {
		t.Fatalf("expected annotations.archived=true, got %+v", gotUpdateBody)
	}
}

func TestArchiveConversationSkipsPinnedStarredAndArchived(t *testing.T) {
	cases := []struct {
		name         string
		getResp      string
		wantSkipped  bool
		wantReason   string
		wantUpdated  bool
	}{
		{
			name:        "pinned",
			getResp:     `{"conversation":{"id":"conv-pin","annotations":{"pinned":true,"starred":false,"archived":false}}}`,
			wantSkipped: true,
			wantReason:  "pinned",
			wantUpdated: false,
		},
		{
			name:        "starred",
			getResp:     `{"conversation":{"id":"conv-star","annotations":{"pinned":false,"starred":true,"archived":false}}}`,
			wantSkipped: true,
			wantReason:  "starred",
			wantUpdated: false,
		},
		{
			name:        "pinned and starred",
			getResp:     `{"conversation":{"id":"conv-both","annotations":{"pinned":true,"starred":true,"archived":false}}}`,
			wantSkipped: true,
			wantReason:  "pinned and starred",
			wantUpdated: false,
		},
		{
			name:        "already archived",
			getResp:     `{"conversation":{"id":"conv-arch","annotations":{"pinned":false,"starred":false,"archived":true}}}`,
			wantSkipped: false,
			wantUpdated: false,
		},
		{
			name:        "normal unpinned unstarred",
			getResp:     `{"conversation":{"id":"conv-norm","annotations":{"pinned":false,"starred":false,"archived":false}}}`,
			wantSkipped: false,
			wantUpdated: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			updateCalled := false
			client := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/product.v1.ConversationService/GetConversation":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tc.getResp))
				case "/product.v1.ConversationService/UpdateConversation":
					updateCalled = true
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))

			err := ArchiveConversation(context.Background(), client, "127.0.0.1:8080", "csrf-xyz", "conv-test")
			if tc.wantSkipped {
				if !errors.Is(err, ErrArchiveSkipped) {
					t.Fatalf("ArchiveConversation err = %v, want ErrArchiveSkipped", err)
				}
				var skippedErr *ArchiveSkippedError
				if !errors.As(err, &skippedErr) || skippedErr.Reason != tc.wantReason {
					t.Fatalf("ArchiveSkippedError = (%+v, %v), want reason %q", skippedErr, err, tc.wantReason)
				}
			} else if err != nil {
				t.Fatalf("ArchiveConversation unexpected err: %v", err)
			}
			if updateCalled != tc.wantUpdated {
				t.Fatalf("updateCalled = %v, want %v", updateCalled, tc.wantUpdated)
			}
		})
	}
}

func TestMissingLSEnvVarsAndArchiveConversationErrors(t *testing.T) {
	if got := MissingLSEnvVars("", ""); len(got) != 2 || got[0] != "ANTIGRAVITY_LS_ADDRESS" || got[1] != "ANTIGRAVITY_CSRF_TOKEN" {
		t.Fatalf("both missing = %v", got)
	}
	if got := MissingLSEnvVars("127.0.0.1:9999", " "); len(got) != 1 || got[0] != "ANTIGRAVITY_CSRF_TOKEN" {
		t.Fatalf("csrf missing = %v", got)
	}
	if got := MissingLSEnvVars("127.0.0.1:9999", "secret"); len(got) != 0 {
		t.Fatalf("none missing = %v", got)
	}

	if err := ArchiveConversation(context.Background(), nil, "127.0.0.1:9999", "secret-tok", " "); err == nil || !strings.Contains(err.Error(), "empty conversation ID") {
		t.Fatalf("expected empty convID error, got %v", err)
	}
	err := ArchiveConversation(context.Background(), nil, "", "secret-tok", "conv-1")
	if err == nil || !strings.Contains(err.Error(), "ANTIGRAVITY_LS_ADDRESS") || strings.Contains(err.Error(), "secret-tok") {
		t.Fatalf("unexpected missing env error: %v", err)
	}

	var gotURL string
	client := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("backend unavailable"))
	}))
	err = ArchiveConversation(context.Background(), client, "https://127.0.0.1:8443/", "secret-tok", "conv-1")
	if gotURL != "https://127.0.0.1:8443/product.v1.ConversationService/GetConversation" {
		t.Fatalf("unexpected endpoint URL %q", gotURL)
	}
	if err == nil || !strings.Contains(err.Error(), "HTTP 500: backend unavailable") {
		t.Fatalf("expected HTTP 500 snippet from GetConversation, got %v", err)
	}

	updateFailClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"conversation":{"id":"conv-1","annotations":{"pinned":false,"starred":false,"archived":false}}}`))
		case "/product.v1.ConversationService/UpdateConversation":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("update unavailable"))
		}
	}))
	err = ArchiveConversation(context.Background(), updateFailClient, "https://127.0.0.1:8443/", "secret-tok", "conv-1")
	if gotURL != "https://127.0.0.1:8443/product.v1.ConversationService/UpdateConversation" {
		t.Fatalf("unexpected update endpoint URL %q", gotURL)
	}
	if err == nil || !strings.Contains(err.Error(), "HTTP 500: update unavailable") {
		t.Fatalf("expected HTTP 500 snippet from UpdateConversation, got %v", err)
	}
}

func TestPollWatchesSkipsArchivingPinnedOrStarredConversations(t *testing.T) {
	dir := t.TempDir()
	wt := func(name string) string { return filepath.Join(dir, ".review-panel", "worktrees", name) }
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"20": {PR: 20, Issue: 20, Branch: "auto/issue-20", Worktree: wt("issue-20"), ConversationID: "conv-pinned"},
			"21": {PR: 21, Issue: 21, Branch: "auto/issue-21", Worktree: wt("issue-21"), ConversationID: "conv-starred"},
			"22": {PR: 22, Issue: 22, Branch: "auto/issue-22", Worktree: wt("issue-22"), ConversationID: "conv-archived"},
			"23": {PR: 23, Issue: 23, Branch: "auto/issue-23", Worktree: wt("issue-23"), ConversationID: "conv-normal"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			20: {Number: 20, State: "closed", Merged: true},
			21: {Number: 21, State: "closed", Merged: false},
			22: {Number: 22, State: "closed", Merged: true},
			23: {Number: 23, State: "closed", Merged: true},
		},
	}

	var updatedIDs []string
	lsClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ConversationID string `json:"conversationId"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			w.WriteHeader(http.StatusOK)
			switch req.ConversationID {
			case "conv-pinned":
				_, _ = w.Write([]byte(`{"conversation":{"id":"conv-pinned","annotations":{"pinned":true}}}`))
			case "conv-starred":
				_, _ = w.Write([]byte(`{"conversation":{"id":"conv-starred","annotations":{"starred":true}}}`))
			case "conv-archived":
				_, _ = w.Write([]byte(`{"conversation":{"id":"conv-archived","annotations":{"archived":true}}}`))
			case "conv-normal":
				_, _ = w.Write([]byte(`{"conversation":{"id":"conv-normal","annotations":{"pinned":false,"starred":false,"archived":false}}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/product.v1.ConversationService/UpdateConversation":
			updatedIDs = append(updatedIDs, req.ConversationID)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	var cleaned []string
	var stdout, stderr bytes.Buffer
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			t.Fatal("CheckQuota should not run for closed/merged PRs")
			return nil, nil
		},
		Archive: func(ctx context.Context, convID string) error {
			return ArchiveConversation(ctx, lsClient, "127.0.0.1:8080", "csrf-tok", convID)
		},
		CleanupWorktree: func(_ context.Context, _ string, worktree string, _ io.Writer) {
			cleaned = append(cleaned, worktree)
		},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("PollWatches: %v", err)
	}
	if !reflect.DeepEqual(updatedIDs, []string{"conv-normal"}) {
		t.Fatalf("UpdateConversation called for %v, want only [conv-normal]", updatedIDs)
	}
	wantCleaned := []string{wt("issue-20"), wt("issue-21"), wt("issue-22"), wt("issue-23")}
	if !reflect.DeepEqual(cleaned, wantCleaned) {
		t.Fatalf("cleaned = %v, want %v", cleaned, wantCleaned)
	}
	wfAfter, _, err := LoadWatches(watchesPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(wfAfter.Watches) != 0 {
		t.Fatalf("expected all 4 watches removed, got %+v", wfAfter.Watches)
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr for skipped archives, got %q", stderr.String())
	}
	out := stdout.String()
	for _, wantSub := range []string{
		"pr-watch: skipping archive for conv-pinned (archive skipped: pinned).",
		"pr-watch: PR #20 is MERGED; removed watch, cleaned up worktree, archived=false.",
		"pr-watch: skipping archive for conv-starred (archive skipped: starred).",
		"pr-watch: PR #21 is CLOSED; removed watch, cleaned up worktree, archived=false.",
		"pr-watch: PR #22 is MERGED; removed watch, cleaned up worktree, archived=true.",
		"pr-watch: PR #23 is MERGED; removed watch, cleaned up worktree, archived=true.",
	} {
		if !strings.Contains(out, wantSub) {
			t.Fatalf("stdout missing %q:\n%s", wantSub, out)
		}
	}
}

func TestPollWatchesMergedClosedFilteringAndDryRun(t *testing.T) {
	dir := t.TempDir()
	wt := func(name string) string { return filepath.Join(dir, ".review-panel", "worktrees", name) }
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"10": {PR: 10, Issue: 1, Branch: "auto/issue-1", Worktree: wt("issue-1"), ConversationID: "conv-10"},
			"11": {PR: 11, Issue: 2, Branch: "auto/issue-2", Worktree: wt("issue-2"), ConversationID: "conv-11"},
			"12": {PR: 12, Issue: 3, Branch: "auto/issue-3", Worktree: wt("issue-3"), ConversationID: "conv-12", LastIssueCommentID: 5},
			"13": {PR: 13, Issue: 4, Branch: "auto/issue-4", Worktree: wt("issue-4"), ConversationID: "conv-13"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			10: {Number: 10, State: "closed", Merged: true},
			11: {Number: 11, State: "closed", Merged: false},
			12: {Number: 12, State: "open", HTMLURL: "https://github.com/o/r/pull/12", Head: PullRequestHead{SHA: "sha12"}},
			13: {Number: 13, State: "open", HTMLURL: "https://github.com/o/r/pull/13", Head: PullRequestHead{SHA: "sha13abcdef"}},
		},
		issueComments: map[int][]Comment{
			12: {{ID: 6, Body: "Bot update\n\n<!-- review-panel-ctl-agent -->", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
			13: {{ID: 20, Body: "Please fix lint", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
		},
		reviews: map[int][]Review{
			12: {{ID: 7, State: "APPROVED", Body: "LGTM!", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
			13: {{ID: 30, State: "CHANGES_REQUESTED", Body: "", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
		},
		reviewComments: map[int][]Comment{
			12: {{ID: 8, Body: "Self reply <!-- review-panel-ctl-agent -->", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
			13: {{ID: 40, Body: "Rename variable", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
		},
		failedChecks: map[string][]string{
			"sha13abcdef": {"go-test", "go-vet"},
		},
	}

	var dryOut bytes.Buffer
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		DryRun:      true,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true, Summary: "5h=90.0% (min 25%), weekly=90.0% (min 20%)"}, nil
		},
		Archive: func(context.Context, string) error {
			t.Fatal("Archive should not run in dry-run")
			return nil
		},
		CleanupWorktree: func(context.Context, string, string, io.Writer) {
			t.Fatal("CleanupWorktree should not run in dry-run")
		},
		SendMessage: func(context.Context, string, string) error {
			t.Fatal("SendMessage should not run in dry-run")
			return nil
		},
		Stdout: &dryOut,
	})
	if err != nil {
		t.Fatalf("dry-run PollWatches: %v", err)
	}
	if !strings.Contains(dryOut.String(), "DRY_RUN: PR #10 is MERGED") ||
		!strings.Contains(dryOut.String(), "DRY_RUN: PR #11 is CLOSED") ||
		!strings.Contains(dryOut.String(), "PR #12 has no new feedback") ||
		!strings.Contains(dryOut.String(), "DRY_RUN: would wake conv-13 for PR #13") {
		t.Fatalf("unexpected dry-run stdout:\n%s", dryOut.String())
	}
	wfDry, _, _ := LoadWatches(watchesPath)
	if len(wfDry.Watches) != 4 || wfDry.Watches["12"].LastIssueCommentID != 5 || wfDry.Watches["13"].LastIssueCommentID != 0 {
		t.Fatalf("dry-run mutated watches file: %+v", wfDry.Watches)
	}

	var archivedIDs, cleanedWorktrees []string
	var sentConv, sentPrompt string
	quotaCalls := 0
	var out, errBuf bytes.Buffer

	err = PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		DryRun:      false,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "5h=80.0% (min 25%), weekly=75.0% (min 20%)"}, nil
		},
		Archive: func(_ context.Context, convID string) error {
			if convID == "conv-11" {
				return errors.New("env unset")
			}
			archivedIDs = append(archivedIDs, convID)
			return nil
		},
		CleanupWorktree: func(_ context.Context, _, wt string, _ io.Writer) {
			cleanedWorktrees = append(cleanedWorktrees, wt)
		},
		SendMessage: func(_ context.Context, convID, prompt string) error {
			sentConv = convID
			sentPrompt = prompt
			return nil
		},
		Stdout: &out,
		Stderr: &errBuf,
	})
	if err != nil {
		t.Fatalf("live PollWatches: %v", err)
	}
	if quotaCalls != 1 {
		t.Fatalf("quotaCalls = %d, want 1", quotaCalls)
	}
	if len(archivedIDs) != 1 || archivedIDs[0] != "conv-10" {
		t.Fatalf("archivedIDs = %v", archivedIDs)
	}
	if !strings.Contains(errBuf.String(), "warn: cannot archive conv-11") {
		t.Fatalf("expected archive warning on stderr, got %q", errBuf.String())
	}
	if len(cleanedWorktrees) != 2 || cleanedWorktrees[0] != wt("issue-1") || cleanedWorktrees[1] != wt("issue-2") {
		t.Fatalf("cleanedWorktrees = %v", cleanedWorktrees)
	}
	if sentConv != "conv-13" || !strings.Contains(sentPrompt, "1 review(s) (CHANGES_REQUESTED); 1 PR comment(s); 1 inline review comment(s); failing checks on sha13ab: go-test, go-vet") {
		t.Fatalf("unexpected wakeup conv=%q prompt=%q", sentConv, sentPrompt)
	}
	// Empty WorkerSkill/VerifyCmd omit review-panel-specific fallbacks.
	if strings.Contains(sentPrompt, "review-panel-issue-worker") || strings.Contains(sentPrompt, "./scripts/test.sh") {
		t.Fatalf("unexpected hardcoded review-panel fallback in wakeup prompt: %q", sentPrompt)
	}
	if !strings.Contains(sentPrompt, "run the project's test suite") || !strings.Contains(sentPrompt, DefaultAgentMarker) {
		t.Fatalf("expected generic wakeup prompt, got %q", sentPrompt)
	}

	wfAfter, _, err := LoadWatches(watchesPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(wfAfter.Watches) != 2 || wfAfter.Watches["10"] != nil || wfAfter.Watches["11"] != nil {
		t.Fatalf("merged/closed watches not deleted: %+v", wfAfter.Watches)
	}
	if wfAfter.Watches["12"].LastIssueCommentID != 6 || wfAfter.Watches["12"].LastReviewID != 7 || wfAfter.Watches["12"].LastReviewCommentID != 8 {
		t.Fatalf("PR #12 watermarks did not advance past ignored items: %+v", wfAfter.Watches["12"])
	}
	w13 := wfAfter.Watches["13"]
	if w13.LastIssueCommentID != 20 || w13.LastReviewID != 30 || w13.LastReviewCommentID != 40 || w13.LastFailedCheckKey != "sha13abcdef:go-test,go-vet" {
		t.Fatalf("PR #13 watermarks incorrect: %+v", w13)
	}
}

func TestPollWatchesSendFailureDoesNotAdvanceWatermarksAndQuotaCached(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"20": {PR: 20, Issue: 1, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-1"), ConversationID: "conv-20"},
			"21": {PR: 21, Issue: 2, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-2"), ConversationID: "conv-21"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			20: {Number: 20, State: "open", Head: PullRequestHead{SHA: "aaa111"}},
			21: {Number: 21, State: "open", Head: PullRequestHead{SHA: "bbb222"}},
		},
		issueComments: map[int][]Comment{
			20: {{ID: 10, Body: "Comment 1", User: GitHubUser{Login: "alice"}, AuthorAssociation: "OWNER"}},
			21: {{ID: 11, Body: "Comment 2", User: GitHubUser{Login: "bob"}, AuthorAssociation: "COLLABORATOR"}},
		},
	}

	quotaCalls := 0
	var errBuf bytes.Buffer
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "5h=80.0% (min 25%), weekly=75.0% (min 20%)"}, nil
		},
		SendMessage: func(_ context.Context, convID, _ string) error {
			if convID == "conv-20" {
				return errors.New("send failed")
			}
			return nil
		},
		Stderr: &errBuf,
	})
	if err != nil {
		t.Fatalf("PollWatches: %v", err)
	}
	if quotaCalls != 1 {
		t.Fatalf("expected quota check cached (1 call), got %d", quotaCalls)
	}
	if !strings.Contains(errBuf.String(), "agentapi send-message failed for PR #20") {
		t.Fatalf("expected send-message error on stderr, got %q", errBuf.String())
	}

	wfAfter, _, _ := LoadWatches(watchesPath)
	if wfAfter.Watches["20"].LastIssueCommentID != 0 {
		t.Fatalf("PR #20 watermark advanced despite send failure: %+v", wfAfter.Watches["20"])
	}
	if wfAfter.Watches["21"].LastIssueCommentID != 11 {
		t.Fatalf("PR #21 watermark did not advance on success: %+v", wfAfter.Watches["21"])
	}
}

func TestPollWatchesAuthorAllowlistAndApprovedSuppression(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"30": {PR: 30, Issue: 3, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-3"), ConversationID: "conv-30"},
			"31": {PR: 31, Issue: 4, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-4"), ConversationID: "conv-31"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			30: {Number: 30, State: "open", Head: PullRequestHead{SHA: "aaa"}},
			31: {Number: 31, State: "open", Head: PullRequestHead{SHA: "bbb"}},
		},
		issueComments: map[int][]Comment{
			30: {{ID: 1, Body: "drive-by", User: GitHubUser{Login: "stranger"}, AuthorAssociation: "NONE"}},
			31: {{ID: 2, Body: "allowed bot", User: GitHubUser{Login: "TrustedBot"}, AuthorAssociation: "NONE"}},
		},
		reviews: map[int][]Review{
			30: {{ID: 3, State: "APPROVED", Body: "Looks great!", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
		},
	}

	var woke []string
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath:    watchesPath,
		RepoDir:        dir,
		AllowedAuthors: ParseAllowedAuthorsEnv(" trustedbot , other "),
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		SendMessage: func(_ context.Context, convID, _ string) error {
			woke = append(woke, convID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("PollWatches: %v", err)
	}
	if len(woke) != 1 || woke[0] != "conv-31" {
		t.Fatalf("woke = %v, want [conv-31]", woke)
	}

	wfAfter, _, _ := LoadWatches(watchesPath)
	if wfAfter.Watches["30"].LastIssueCommentID != 1 || wfAfter.Watches["30"].LastReviewID != 3 {
		t.Fatalf("PR #30 watermarks did not advance past ignored comment/approval: %+v", wfAfter.Watches["30"])
	}
}

func TestPollWatchesLowQuotaContinuesCleanupAndErrorResilience(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"1": {PR: 1, Issue: 1, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-1"), ConversationID: "conv-1"},
			"2": {PR: 2, Issue: 2, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-2"), ConversationID: "conv-2"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	// Low quota on PR #1 must NOT prevent PR #2 MERGED cleanup.
	ghLow := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			1: {Number: 1, State: "open", Head: PullRequestHead{SHA: "aaa"}},
			2: {Number: 2, State: "closed", Merged: true},
		},
		issueComments: map[int][]Comment{
			1: {{ID: 10, Body: "Fix", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
		},
	}
	var cleaned []string
	var stdout bytes.Buffer
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return ghLow, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: false, Summary: "5h=5.0% (min 25%)"}, nil
		},
		Archive: func(context.Context, string) error { return nil },
		CleanupWorktree: func(_ context.Context, _, wt string, _ io.Writer) {
			cleaned = append(cleaned, wt)
		},
		SendMessage: func(context.Context, string, string) error {
			t.Fatal("should not send message on low quota")
			return nil
		},
		Stdout: &stdout,
	})
	if err != nil {
		t.Fatalf("low-quota PollWatches: %v", err)
	}
	if len(cleaned) != 1 || !strings.Contains(stdout.String(), "deferring PR #1") {
		t.Fatalf("expected PR #2 cleanup despite low quota on PR #1: cleaned=%v stdout=%q", cleaned, stdout.String())
	}
	wfAfter, _, _ := LoadWatches(watchesPath)
	if wfAfter.Watches["1"] == nil || wfAfter.Watches["1"].LastIssueCommentID != 0 || wfAfter.Watches["2"] != nil {
		t.Fatalf("unexpected state after low quota: %+v", wfAfter.Watches)
	}

	// Per-PR HTTP 500 continues to PR #4 cleanup and returns joined error.
	wfErr := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"3": {PR: 3, Issue: 3, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-3"), ConversationID: "conv-3"},
			"4": {PR: 4, Issue: 4, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-4"), ConversationID: "conv-4"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wfErr); err != nil {
		t.Fatal(err)
	}
	ghErr := &fakePRWatchGH{
		prErrs: map[int]error{3: &GitHubHTTPError{StatusCode: http.StatusInternalServerError, Body: "boom"}},
		prs:    map[int]*PullRequestInfo{4: {Number: 4, State: "closed", Merged: true}},
	}
	err = PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return ghErr, nil
		},
		Archive:         func(context.Context, string) error { return nil },
		CleanupWorktree: func(context.Context, string, string, io.Writer) {},
	})
	if err == nil || !strings.Contains(err.Error(), "PR #3") {
		t.Fatalf("expected joined PR #3 error, got %v", err)
	}
	wfErrAfter, _, _ := LoadWatches(watchesPath)
	if wfErrAfter.Watches["3"] == nil || wfErrAfter.Watches["4"] != nil {
		t.Fatalf("expected PR #4 removed despite PR #3 500: %+v", wfErrAfter.Watches)
	}

	// Global HTTP 403 aborts remaining PRs while flushing earlier cleanup.
	wfAuth := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"5": {PR: 5, Issue: 5, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-5"), ConversationID: "conv-5"},
			"6": {PR: 6, Issue: 6, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-6"), ConversationID: "conv-6"},
			"7": {PR: 7, Issue: 7, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-7"), ConversationID: "conv-7"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wfAuth); err != nil {
		t.Fatal(err)
	}
	visited7 := false
	ghAuth := &fakePRWatchGH{
		prs:    map[int]*PullRequestInfo{5: {Number: 5, State: "closed", Merged: true}, 7: {Number: 7, State: "closed", Merged: true}},
		prErrs: map[int]error{6: &GitHubHTTPError{StatusCode: http.StatusForbidden, Body: "bad token"}},
		onGetPR: func(prNum int) {
			if prNum == 7 {
				visited7 = true
			}
		},
	}
	err = PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return ghAuth, nil
		},
		Archive:         func(context.Context, string) error { return nil },
		CleanupWorktree: func(context.Context, string, string, io.Writer) {},
	})
	if err == nil || !IsGlobalGitHubAuthError(err) {
		t.Fatalf("expected global auth error, got %v", err)
	}
	if visited7 {
		t.Fatal("expected PR #7 to be skipped after global 403")
	}
	wfAuthAfter, _, _ := LoadWatches(watchesPath)
	if wfAuthAfter.Watches["5"] != nil || wfAuthAfter.Watches["6"] == nil || wfAuthAfter.Watches["7"] == nil {
		t.Fatalf("expected PR #5 cleanup flushed on 403 abort: %+v", wfAuthAfter.Watches)
	}
}

func TestPollWatchesReloadMergePreservesConcurrentRegisterWatch(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"10": {PR: 10, Issue: 1, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-1"), ConversationID: "conv-10"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	registered := false
	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{10: {Number: 10, State: "closed", Merged: true}},
		onGetPR: func(int) {
			if !registered {
				registered = true
				if _, err := RegisterWatch(watchesPath, dir, ".review-panel", 99, 99, ".review-panel/worktrees/issue-99", "", DefaultBranchPrefix, "conv-99"); err != nil {
					t.Errorf("concurrent RegisterWatch: %v", err)
				}
			}
		},
	}

	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		Archive:         func(context.Context, string) error { return nil },
		CleanupWorktree: func(context.Context, string, string, io.Writer) {},
	})
	if err != nil {
		t.Fatalf("PollWatches: %v", err)
	}

	wfAfter, _, err := LoadWatches(watchesPath)
	if err != nil {
		t.Fatal(err)
	}
	if wfAfter.Watches["10"] != nil {
		t.Fatalf("expected merged PR #10 deleted: %+v", wfAfter.Watches)
	}
	if wfAfter.Watches["99"] == nil || wfAfter.Watches["99"].ConversationID != "conv-99" {
		t.Fatalf("concurrently registered PR #99 was lost: %+v", wfAfter.Watches)
	}
}

func TestCleanupWorktreeRefusesOutsidePath(t *testing.T) {
	repoDir := t.TempDir()
	outside := t.TempDir()
	marker := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	CleanupWorktree(context.Background(), repoDir, ".custom", outside, &stderr)
	if !strings.Contains(stderr.String(), "refusing to remove worktree") {
		t.Fatalf("expected refusal warning on stderr, got %q", stderr.String())
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("outside directory marker missing: %v", err)
	}
}

func TestBuildWakeupPrompt(t *testing.T) {
	// Custom AgentMarker, WorkerSkill, VerifyCmd, GHBin, and StateDir propagate into wakeup prompt.
	prompt := buildWakeupPrompt(9, "https://github.com/o/r/pull/9", 4, "1 PR comment(s)", "/path with spaces/wt", "custom-worker", "make test", "<!-- custom-agent -->", "/custom/bin/gh")
	for _, want := range []string{
		"New feedback on PR #9 (https://github.com/o/r/pull/9, issue #4): 1 PR comment(s).",
		"Follow `issue-worker.md` Section 5 (Addressing PR Feedback) alongside `custom-worker` overrides:",
		"`make test`",
		"<!-- custom-agent -->",
		"git -C '/path with spaces/wt' fetch origin main",
		"git -C '/path with spaces/wt' rebase origin/main",
		"git -C '/path with spaces/wt' add -- <resolved-files>",
		"git -C '/path with spaces/wt' commit --no-edit",
		"git -C '/path with spaces/wt' rebase --continue",
		"git -C '/path with spaces/wt' rebase --skip",
		"git -C '/path with spaces/wt' rebase --abort",
		"git -C '/path with spaces/wt' push --force-with-lease",
		"avoid `git add -A`",
		"needs-human-review",
		"/custom/bin/gh pr comment 9 --body-file <path>",
		"/custom/bin/gh issue edit 9 --add-label \"needs-human-review\"",
		"never use `GIT_EDITOR=...`, `-c core.editor=...`",
		"--body-file <path>",
		"no `cd ... &&` or inline `--body`",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("custom wakeup prompt missing %q: %q", want, prompt)
		}
	}
	if strings.Contains(prompt, "SKILL.md") {
		t.Fatalf("custom wakeup prompt should reference issue-worker.md instead of SKILL.md: %q", prompt)
	}
	if strings.Contains(prompt, "git -C '/path with spaces/wt' add -A") {
		t.Fatalf("custom wakeup prompt should not recommend `git -C ... add -A`: %q", prompt)
	}
	generic := buildWakeupPrompt(9, "https://github.com/o/r/pull/9", 4, "1 PR comment(s)", "/wt", "", "", DefaultAgentMarker, "")
	if !strings.Contains(generic, "Follow `issue-worker.md` Section 5") || !strings.Contains(generic, "run the project's test suite") || !strings.Contains(generic, "git -C '/wt' push --force-with-lease") || !strings.Contains(generic, DefaultGHBin+" pr comment 9 --body-file <path>") {
		t.Fatalf("unexpected generic wakeup prompt: %q", generic)
	}
	standalone := buildWakeupPrompt(74, "https://github.com/o/r/pull/74", 0, "1 review(s) (COMMENTED)", "/wt", "", "", DefaultAgentMarker, DefaultGHBin)
	if !strings.Contains(standalone, "New feedback on PR #74 (https://github.com/o/r/pull/74): 1 review(s) (COMMENTED).") || strings.Contains(standalone, "issue #") {
		t.Fatalf("unexpected standalone wakeup prompt: %q", standalone)
	}
}

func TestPollWatchesSkipsPendingAndDismissedReviews(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"36": {PR: 36, Issue: 34, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-34"), ConversationID: "conv-36"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			36: {Number: 36, State: "open", HTMLURL: "https://github.com/o/r/pull/36", Head: PullRequestHead{SHA: "aaa"}},
		},
		reviews: map[int][]Review{
			36: {
				{ID: 9, State: "DISMISSED", Body: "Old dismissed note", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"},
				{ID: 10, State: "PENDING", Body: "Draft review not submitted", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"},
			},
		},
	}

	var woke []string
	opts := PollOptions{
		WatchesPath:   watchesPath,
		RepoDir:       dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		SendMessage: func(_ context.Context, convID, _ string) error {
			woke = append(woke, convID)
			return nil
		},
	}

	// Poll 1: DISMISSED advances watermark to 9; PENDING does not wake or advance to 10.
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	if len(woke) != 0 {
		t.Fatalf("expected no wakeup for DISMISSED/PENDING reviews, got %v", woke)
	}
	wfAfter1, _, _ := LoadWatches(watchesPath)
	if wfAfter1.Watches["36"].LastReviewID != 9 {
		t.Fatalf("LastReviewID = %d, want 9 (must not advance past PENDING review 10)", wfAfter1.Watches["36"].LastReviewID)
	}

	// Poll 2: once review 10 is submitted as COMMENTED, watcher wakes and advances to 10.
	gh.reviews[36][1].State = "COMMENTED"
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	if len(woke) != 1 || woke[0] != "conv-36" {
		t.Fatalf("expected wakeup once PENDING draft was submitted, got %v", woke)
	}
	wfAfter2, _, _ := LoadWatches(watchesPath)
	if wfAfter2.Watches["36"].LastReviewID != 10 {
		t.Fatalf("LastReviewID = %d, want 10", wfAfter2.Watches["36"].LastReviewID)
	}
}

func TestPollWatchesInterleavedPendingDraftReview(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"36": {PR: 36, Issue: 34, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-34"), ConversationID: "conv-36"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}

	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			36: {Number: 36, State: "open", HTMLURL: "https://github.com/o/r/pull/36", Head: PullRequestHead{SHA: "aaa"}},
		},
		reviews: map[int][]Review{
			36: {
				{ID: 10, State: "PENDING", Body: "Draft review", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"},
				{ID: 12, State: "APPROVED", Body: "LGTM", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"},
			},
		},
	}
	var woke []string
	opts := PollOptions{
		WatchesPath:   watchesPath,
		RepoDir:       dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) { return gh, nil },
		CheckQuota:    func(context.Context) (*QuotaResult, error) { return &QuotaResult{OK: true, Summary: "ok"}, nil },
		SendMessage: func(_ context.Context, convID, _ string) error {
			woke = append(woke, convID)
			return nil
		},
	}

	// Poll 1: review 12 advances LastReviewID to 12 while review 10 stays in PendingReviewIDs.
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	if len(woke) != 0 {
		t.Fatalf("expected 0 wakeups in poll 1, got %v", woke)
	}
	wf1, _, _ := LoadWatches(watchesPath)
	if wf1.Watches["36"].LastReviewID != 12 || !reflect.DeepEqual(wf1.Watches["36"].PendingReviewIDs, []int64{10}) {
		t.Fatalf("poll 1 state = %+v, want LastReviewID=12 PendingReviewIDs=[10]", wf1.Watches["36"])
	}

	// Poll 2: review 10 submitted as COMMENTED despite LastReviewID=12 -> MUST wake.
	gh.reviews[36][0].State = "COMMENTED"
	gh.reviews[36][0].Body = "Fix issue"
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	if !reflect.DeepEqual(woke, []string{"conv-36"}) {
		t.Fatalf("expected wakeup for interleaved submitted draft 10, got %v", woke)
	}
	wf2, _, _ := LoadWatches(watchesPath)
	if wf2.Watches["36"].LastReviewID != 12 || len(wf2.Watches["36"].PendingReviewIDs) != 0 {
		t.Fatalf("poll 2 state = %+v, want LastReviewID=12 PendingReviewIDs=[]", wf2.Watches["36"])
	}

	// Poll 3: review 15 appears as PENDING then disappears (deleted draft) -> pruned with 0 wakeups.
	woke = nil
	gh.reviews[36] = append(gh.reviews[36], Review{ID: 15, State: "PENDING", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"})
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 3a: %v", err)
	}
	wf3a, _, _ := LoadWatches(watchesPath)
	if !reflect.DeepEqual(wf3a.Watches["36"].PendingReviewIDs, []int64{15}) {
		t.Fatalf("poll 3a state = %+v, want PendingReviewIDs=[15]", wf3a.Watches["36"])
	}
	gh.reviews[36] = gh.reviews[36][:2]
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 3b: %v", err)
	}
	wf3b, _, _ := LoadWatches(watchesPath)
	if len(woke) != 0 || len(wf3b.Watches["36"].PendingReviewIDs) != 0 {
		t.Fatalf("poll 3b woke=%v state=%+v", woke, wf3b.Watches["36"])
	}

	// Poll 4: concurrent update to PendingReviewIDs must not be clobbered by stale flush.
	woke = nil
	gh.reviews[36] = append(gh.reviews[36], Review{ID: 20, State: "PENDING", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"})
	mutated := false
	gh.onGetPR = func(prNum int) {
		if prNum == 36 && !mutated {
			mutated = true
			if err := WithWatchesLock(watchesPath, func() error {
				cur, _, err := LoadWatches(watchesPath)
				if err != nil {
					return err
				}
				cur.Watches["36"].PendingReviewIDs = []int64{99}
				return SaveWatchesAtomic(watchesPath, cur)
			}); err != nil {
				t.Errorf("concurrent pending update: %v", err)
			}
		}
	}
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 4: %v", err)
	}
	wf4, _, _ := LoadWatches(watchesPath)
	if !reflect.DeepEqual(wf4.Watches["36"].PendingReviewIDs, []int64{99}) {
		t.Fatalf("concurrent PendingReviewIDs overwritten: got %v, want [99]", wf4.Watches["36"].PendingReviewIDs)
	}
}

func TestPollWatchesMergeConflictDetection(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, ".autoworker", "pr-watches.json")
	if err := SaveWatchesAtomic(watchesPath, &WatchesFile{
		Watches: map[string]*WatchEntry{
			"41": {
				PR:             41,
				Issue:          31,
				Branch:         "auto/issue-31",
				Worktree:       filepath.Join(dir, ".autoworker", "worktrees", "issue-31"),
				ConversationID: "conv-41",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mergeableFalse := false
	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			41: {
				Number:         41,
				State:          "open",
				HTMLURL:        "https://github.com/o/r/pull/41",
				Base:           PullRequestBase{SHA: "base111"},
				Head:           PullRequestHead{SHA: "head111"},
				Mergeable:      &mergeableFalse,
				MergeableState: "dirty",
			},
		},
	}

	var stdout bytes.Buffer
	var woke []string
	quotaCalls := 0
	opts := PollOptions{
		WatchesPath:   watchesPath,
		RepoDir:       dir,
		StateDir:      ".autoworker",
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) { return gh, nil },
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		SendMessage: func(_ context.Context, convID, prompt string) error {
			woke = append(woke, convID+":"+prompt)
			return nil
		},
		Stdout: &stdout,
	}

	// Poll 1: untrusted bot comment does not suppress unreviewed conflict wakeup;
	// wakes once for head111 and records LastConflictKey.
	gh.issueComments = map[int][]Comment{
		41: {{
			ID:                50,
			User:              GitHubUser{Login: "random-bot[bot]"},
			AuthorAssociation: "NONE",
			Body:              "automated status notice",
		}},
	}
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	if len(woke) != 1 || quotaCalls != 1 {
		t.Fatalf("poll 1 should wake unreviewed conflicted PR once, woke=%v quotaCalls=%d", woke, quotaCalls)
	}
	if !strings.Contains(woke[0], "merge conflicts with base branch") {
		t.Fatalf("poll 1 expected conflict note in wakeup prompt, got %q", woke[0])
	}
	wf, _, err := LoadWatches(watchesPath)
	if err != nil {
		t.Fatalf("load watches after poll 1: %v", err)
	}
	if wf.Watches["41"].LastConflictKey != "head111" {
		t.Fatalf("poll 1 expected LastConflictKey=head111, got %q", wf.Watches["41"].LastConflictKey)
	}

	// Poll 2: repeat poll on the same conflicted head SHA defers without checking quota.
	stdout.Reset()
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	if len(woke) != 1 || quotaCalls != 1 {
		t.Fatalf("poll 2 should defer repeat conflict on same head SHA, woke=%v quotaCalls=%d", woke, quotaCalls)
	}
	if !strings.Contains(stdout.String(), "deferring rebase until next feedback/check event") {
		t.Fatalf("poll 2 expected deferral log, got %q", stdout.String())
	}

	// Poll 3: new conflicted head SHA after worker's agentMarker reply still wakes once.
	gh.prs[41].Head.SHA = "head222"
	gh.issueComments[41] = append(gh.issueComments[41], Comment{
		ID:                75,
		User:              GitHubUser{Login: "worker-bot[bot]"},
		AuthorAssociation: "MEMBER",
		Body:              "rebased onto main\n\n<!-- autoworker-agent -->",
	})
	opts.AgentMarker = "<!-- autoworker-agent -->"
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 3: %v", err)
	}
	if len(woke) != 2 || quotaCalls != 2 {
		t.Fatalf("poll 3 should wake once on new conflicted head SHA after agentMarker reply, woke=%v quotaCalls=%d", woke, quotaCalls)
	}
	if !strings.Contains(woke[1], "merge conflicts with base branch") {
		t.Fatalf("poll 3 expected conflict note in wakeup prompt, got %q", woke[1])
	}
	wf, _, err = LoadWatches(watchesPath)
	if err != nil {
		t.Fatalf("load watches after poll 3: %v", err)
	}
	if wf.Watches["41"].LastConflictKey != "head222" {
		t.Fatalf("poll 3 expected LastConflictKey=head222, got %q", wf.Watches["41"].LastConflictKey)
	}

	// Poll 4: UNKNOWN mergeability on a new head SHA does not wake.
	gh.prs[41].Head.SHA = "head333"
	gh.prs[41].Mergeable = nil
	gh.prs[41].MergeableState = "unknown"
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 4: %v", err)
	}
	if len(woke) != 2 || quotaCalls != 2 {
		t.Fatalf("poll 4 woke=%v quotaCalls=%d", woke, quotaCalls)
	}

	// Poll 5: once a PR has trusted feedback/reviews, conflict wakes with that feedback.
	gh.prs[41].Mergeable = &mergeableFalse
	gh.prs[41].MergeableState = "dirty"
	gh.issueComments[41] = append(gh.issueComments[41], Comment{
		ID:                101,
		User:              GitHubUser{Login: "reviewer"},
		AuthorAssociation: "MEMBER",
		Body:              "please update this line",
	})
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 5: %v", err)
	}
	if len(woke) != 3 || quotaCalls != 3 {
		t.Fatalf("poll 5 woke=%v quotaCalls=%d", woke, quotaCalls)
	}
	if !strings.Contains(woke[2], "merge conflicts with base branch") {
		t.Fatalf("poll 5 expected conflict note in wakeup prompt, got %q", woke[2])
	}

	// Poll 6: new head SHA with conflict on already-reviewed PR defers without waking.
	gh.prs[41].Head.SHA = "head444"
	stdout.Reset()
	if err := PollWatches(context.Background(), opts); err != nil {
		t.Fatalf("poll 6: %v", err)
	}
	if len(woke) != 3 || quotaCalls != 3 {
		t.Fatalf("poll 6 should defer conflict on already-reviewed PR, woke=%v quotaCalls=%d", woke, quotaCalls)
	}
	if !strings.Contains(stdout.String(), "deferring rebase until next feedback/check event") {
		t.Fatalf("poll 6 expected deferral log, got %q", stdout.String())
	}
}

func TestPollWatchesSkipsNeedsHumanReviewLabel(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, ".review-panel", "pr-watches.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"36": {PR: 36, Issue: 35, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-35"), ConversationID: "conv-36"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}
	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			36: {
				Number: 36,
				State:  "open",
				Head:   PullRequestHead{SHA: "abc1234"},
				Labels: []Label{{Name: DefaultLabelNeedsHumanReview}},
			},
		},
		reviews: map[int][]Review{
			36: {{ID: 10, State: "CHANGES_REQUESTED", Body: "still blocked", User: GitHubUser{Login: "owner"}, AuthorAssociation: "OWNER"}},
		},
	}
	var woke []string
	var stdout bytes.Buffer
	quotaCalled := false
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalled = true
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		SendMessage: func(_ context.Context, convID, _ string) error {
			woke = append(woke, convID)
			return nil
		},
		Stdout: &stdout,
	})
	if err != nil {
		t.Fatalf("PollWatches: %v", err)
	}
	if len(woke) != 0 || quotaCalled || !strings.Contains(stdout.String(), "labeled "+DefaultLabelNeedsHumanReview) {
		t.Fatalf("expected wakeup and quota skipped for needs-human-review PR, got woke=%v quotaCalled=%v stdout=%q", woke, quotaCalled, stdout.String())
	}
}

func TestPollWatchesSkipsConflictOnArtifactReviewedPR(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, ".review-panel", "pr-watches.json")
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	wf := &WatchesFile{
		Watches: map[string]*WatchEntry{
			"20": {PR: 20, Issue: 5, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-5"), ConversationID: "conv-20"},
			"21": {PR: 21, Issue: 6, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-6"), ConversationID: "conv-21"},
			"22": {PR: 22, Issue: 7, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-7"), ConversationID: "conv-22"},
			"23": {PR: 23, Issue: 8, Worktree: filepath.Join(dir, ".review-panel", "worktrees", "issue-8"), ConversationID: "conv-23"},
		},
	}
	if err := SaveWatchesAtomic(watchesPath, wf); err != nil {
		t.Fatal(err)
	}
	rf := &ReviewsFile{
		Reviews: map[string]*ReviewEntry{
			"20": {PR: 20, HeadSHA: "aaa1111", ConversationID: "rev-20", Round: 1, Status: ReviewStatusCompleted},
			"21": {PR: 21, HeadSHA: "bbb2222", ConversationID: "rev-21", Round: 1, Status: ReviewStatusLaunched},
			"23": {PR: 23, HeadSHA: "ddd4444", ConversationID: "rev-23", Round: 2, Status: ReviewStatusLaunched},
		},
	}
	if err := SaveReviewsAtomic(reviewsPath, rf); err != nil {
		t.Fatal(err)
	}
	mergeableFalse := false
	gh := &fakePRWatchGH{
		prs: map[int]*PullRequestInfo{
			20: {Number: 20, State: "open", Head: PullRequestHead{SHA: "aaa1111"}, Mergeable: &mergeableFalse, MergeableState: "dirty"},
			21: {Number: 21, State: "open", Head: PullRequestHead{SHA: "bbb2222"}, Mergeable: &mergeableFalse, MergeableState: "dirty"},
			22: {Number: 22, State: "open", Head: PullRequestHead{SHA: "ccc3333"}, Mergeable: &mergeableFalse, MergeableState: "dirty"},
			23: {Number: 23, State: "open", Head: PullRequestHead{SHA: "ddd4444"}, Mergeable: &mergeableFalse, MergeableState: "dirty"},
		},
	}
	var woke []string
	var stdout bytes.Buffer
	err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		ReviewsPath: reviewsPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		SendMessage: func(_ context.Context, convID, _ string) error {
			woke = append(woke, convID)
			return nil
		},
		Stdout: &stdout,
	})
	if err != nil {
		t.Fatalf("PollWatches: %v", err)
	}
	if !reflect.DeepEqual(woke, []string{"conv-21", "conv-22"}) {
		t.Fatalf("expected only unreviewed conflicted PRs [conv-21 conv-22] woken, got %v (stdout=%q)", woke, stdout.String())
	}
	if !strings.Contains(stdout.String(), "PR #20 has merge conflicts") || !strings.Contains(stdout.String(), "PR #23 has merge conflicts") {
		t.Fatalf("expected deferral logs for artifact-reviewed PRs #20 and #23, got %q", stdout.String())
	}

	// Malformed pr-reviews.json logs a warning to stderr and polling continues.
	if err := os.WriteFile(reviewsPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	woke = nil
	stdout.Reset()
	var stderr bytes.Buffer
	if err := PollWatches(context.Background(), PollOptions{
		WatchesPath: watchesPath,
		ReviewsPath: reviewsPath,
		RepoDir:     dir,
		GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		SendMessage: func(_ context.Context, convID, _ string) error {
			woke = append(woke, convID)
			return nil
		},
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		t.Fatalf("PollWatches malformed reviews: %v", err)
	}
	if !strings.Contains(stderr.String(), "warn: pr-watch: load reviews") {
		t.Fatalf("expected stderr warning for malformed pr-reviews.json, got %q", stderr.String())
	}
	if !reflect.DeepEqual(woke, []string{"conv-20", "conv-23"}) {
		t.Fatalf("expected continued polling to wake [conv-20 conv-23] after warning, got %v", woke)
	}
}

func TestPollWatchesRunLockSkipsWhenBusy(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, DefaultStateDir, "pr-watches.json")
	if err := SaveWatchesAtomic(watchesPath, &WatchesFile{
		Watches: map[string]*WatchEntry{
			"10": {
				PR:             10,
				Branch:         "auto/issue-10",
				Worktree:       filepath.Join(dir, DefaultStateDir, "worktrees", "issue-10"),
				ConversationID: "conv-10",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	err := WithRoleRunLock(filepath.Dir(watchesPath), RolePRWatcher, func() error {
		pollErr := PollWatches(context.Background(), PollOptions{
			WatchesPath: watchesPath,
			RepoDir:     dir,
			StateDir:    DefaultStateDir,
			GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
				t.Fatal("GitHubFactory must not be called while run lock is held")
				return nil, nil
			},
			CheckQuota: func(context.Context) (*QuotaResult, error) {
				t.Fatal("CheckQuota must not be called while run lock is held")
				return nil, nil
			},
			Stdout: &stdout,
		})
		if pollErr != nil {
			t.Fatalf("PollWatches while locked: %v", pollErr)
		}
		if !strings.Contains(stdout.String(), "another poll is already running") {
			t.Fatalf("expected busy status line, got %q", stdout.String())
		}

		// DryRun bypasses the run lock so read-only checks do not conflict with live polls.
		dryCalled := false
		gh := &fakePRWatchGH{
			prs: map[int]*PullRequestInfo{
				10: {Number: 10, State: "open", Head: PullRequestHead{SHA: "abc1234"}},
			},
		}
		var dryOut bytes.Buffer
		if dryErr := PollWatches(context.Background(), PollOptions{
			WatchesPath: watchesPath,
			RepoDir:     dir,
			StateDir:    DefaultStateDir,
			DryRun:      true,
			GitHubFactory: func(context.Context) (PRWatchGitHubClient, error) {
				dryCalled = true
				return gh, nil
			},
			Stdout: &dryOut,
		}); dryErr != nil {
			t.Fatalf("PollWatches DryRun while locked: %v", dryErr)
		}
		if !dryCalled {
			t.Fatal("expected DryRun PollWatches to proceed while run lock is held")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithRoleRunLock: %v", err)
	}
}
