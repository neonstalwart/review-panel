package ctl

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeNeedsHumanGH struct {
	openIssues  []Issue
	issuesByNum map[int]*Issue
	comments    map[int][]Comment
	listErr     error
	getErr      map[int]error
	commentErr  map[int]error
}

func (f *fakeNeedsHumanGH) ListIssuesByLabel(_ context.Context, label string) ([]Issue, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []Issue
	for _, iss := range f.openIssues {
		if iss.HasLabel(label) {
			out = append(out, iss)
		}
	}
	return out, nil
}

func (f *fakeNeedsHumanGH) GetIssue(_ context.Context, issueNum int) (*Issue, error) {
	if err := f.getErr[issueNum]; err != nil {
		return nil, err
	}
	if iss, ok := f.issuesByNum[issueNum]; ok {
		return iss, nil
	}
	return nil, &GitHubHTTPError{Method: http.MethodGet, StatusCode: http.StatusNotFound, Body: "not found"}
}

func (f *fakeNeedsHumanGH) ListIssueComments(_ context.Context, issueNum int) ([]Comment, error) {
	if err := f.commentErr[issueNum]; err != nil {
		return nil, err
	}
	return f.comments[issueNum], nil
}

func TestPollNeedsHumanLaunchDedupAndPrompt(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), ".review-panel", "needs-human.json")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	gh := &fakeNeedsHumanGH{
		openIssues: []Issue{
			{
				Number:  67,
				Title:   "Clarify API retry policy",
				State:   "open",
				Body:    "Should we retry HTTP 429 with jitter?",
				HTMLURL: "https://github.com/o/r/issues/67",
				Labels:  []Label{{Name: "agent:needs-human"}},
			},
			{
				// Bare "needs-human" must NOT match when configured label is "agent:needs-human".
				Number: 68,
				Title:  "Wrong label",
				State:  "open",
				Labels: []Label{{Name: "needs-human"}},
			},
		},
		comments: map[int][]Comment{
			67: {
				{ID: 101, Body: "Initial triage note", User: GitHubUser{Login: "bot"}, CreatedAt: "2026-06-01T11:00:00Z"},
				{ID: 102, Body: "Blocked on deciding max backoff cap", User: GitHubUser{Login: "worker"}, CreatedAt: "2026-06-01T11:30:00Z"},
			},
		},
	}

	var createdReqs []CreateConversationRequest
	quotaCalls := 0
	var out bytes.Buffer

	err := PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		RepoSlug:  "o/r",
		Labels:    LabelsConfig{}.WithDefaults(),
		GHBin:     "/opt/homebrew/bin/gh",
		CTLBin:    "/sidecars/demo-needs-human/review-panel-ctl",
		Model:     "flash",
		ProjectID: "proj-1",
		Cooldown:  time.Hour,
		Now:       func() time.Time { return now },
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "5h=80% weekly=90%"}, nil
		},
		CreateConversation: func(_ context.Context, req CreateConversationRequest) (*ConversationInfo, error) {
			createdReqs = append(createdReqs, req)
			return &ConversationInfo{ID: "conv-67"}, nil
		},
		Stdout: &out,
	})
	if err != nil {
		t.Fatalf("PollNeedsHuman: %v", err)
	}
	if len(createdReqs) != 1 || quotaCalls != 1 {
		t.Fatalf("created=%d quotaCalls=%d, want 1, 1", len(createdReqs), quotaCalls)
	}
	req := createdReqs[0]
	if req.Title != "❓ Issue #67: Clarify API retry policy" {
		t.Errorf("Title = %q", req.Title)
	}
	if req.Model != "flash" || req.ProjectID != "proj-1" {
		t.Errorf("Model/ProjectID = (%q, %q)", req.Model, req.ProjectID)
	}
	if strings.Join(req.Tags, ",") != "review-panel,review-panel:auto,needs-human" {
		t.Errorf("Tags = %v", req.Tags)
	}
	if len(req.Prompt) != 1 {
		t.Fatalf("expected 1 prompt item, got %d", len(req.Prompt))
	}
	prompt := req.Prompt[0].Text
	for _, want := range []string{
		"Issue #67",
		"Clarify API retry policy",
		"https://github.com/o/r/issues/67",
		"Should we retry HTTP 429 with jitter?",
		"Blocked on deciding max backoff cap",
		"/opt/homebrew/bin/gh issue comment 67 --body-file",
		"/opt/homebrew/bin/gh issue edit 67 --remove-label \"agent:needs-human\" --add-label \"agent:approved\"",
		"/sidecars/demo-needs-human/review-panel-ctl lifecycle --state clarify --origin auto",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}

	nf, exists, err := LoadNeedsHuman(statePath)
	if err != nil || !exists {
		t.Fatalf("LoadNeedsHuman = (%v, %v)", exists, err)
	}
	e := nf.Issues["67"]
	if e == nil || !e.Active || e.ConversationID != "conv-67" || e.LastCommentID != 102 {
		t.Fatalf("unexpected persisted entry: %+v", e)
	}

	// Second poll with same open labeled issue must deduplicate without calling quota or CreateConversation.
	out.Reset()
	err = PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		Labels:    LabelsConfig{}.WithDefaults(),
		Cooldown:  time.Hour,
		Now:       func() time.Time { return now.Add(15 * time.Minute) },
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true}, nil
		},
		CreateConversation: func(_ context.Context, req CreateConversationRequest) (*ConversationInfo, error) {
			createdReqs = append(createdReqs, req)
			return &ConversationInfo{ID: "conv-dup"}, nil
		},
		Stdout: &out,
	})
	if err != nil {
		t.Fatalf("second PollNeedsHuman: %v", err)
	}
	if len(createdReqs) != 1 || quotaCalls != 1 {
		t.Fatalf("expected deduplication, got created=%d quotaCalls=%d", len(createdReqs), quotaCalls)
	}
	if !strings.Contains(out.String(), "already tracked (conv-67)") {
		t.Errorf("unexpected dedup output: %q", out.String())
	}
}

func TestPollNeedsHumanArchiveCooldownAndRelaunchOrWake(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), ".review-panel", "needs-human.json")
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Seed two active issues: #10 (normal, will be archived) and #11 (pinned, archive skipped).
	if err := SaveNeedsHumanAtomic(statePath, &NeedsHumanFile{
		Issues: map[string]*NeedsHumanEntry{
			"10": {Issue: 10, ConversationID: "conv-10", Active: true, LastNotifiedAt: t0.Format(time.RFC3339)},
			"11": {Issue: 11, ConversationID: "conv-11", Active: true, LastNotifiedAt: t0.Format(time.RFC3339)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Poll 1 (t0 + 10m): #10 closed, #11 label removed. #10 archives; #11 skips archive (pinned).
	var archivedIDs []string
	gh1 := &fakeNeedsHumanGH{
		openIssues: nil,
		issuesByNum: map[int]*Issue{
			10: {Number: 10, State: "closed", Labels: []Label{{Name: "agent:needs-human"}}},
			11: {Number: 11, State: "open", Labels: nil},
		},
	}
	var out bytes.Buffer
	err := PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		Cooldown:  time.Hour,
		Now:       func() time.Time { return t0.Add(10 * time.Minute) },
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return gh1, nil
		},
		Archive: func(_ context.Context, convID string) error {
			if convID == "conv-11" {
				return &ArchiveSkippedError{Reason: "pinned"}
			}
			archivedIDs = append(archivedIDs, convID)
			return nil
		},
		Stdout: &out,
	})
	if err != nil {
		t.Fatalf("Poll 1: %v", err)
	}
	if len(archivedIDs) != 1 || archivedIDs[0] != "conv-10" {
		t.Fatalf("archivedIDs = %v, want [conv-10]", archivedIDs)
	}
	nf, _, err := LoadNeedsHuman(statePath)
	if err != nil {
		t.Fatal(err)
	}
	// Both entries retained during cooldown with Active=false.
	if nf.Issues["10"] == nil || nf.Issues["10"].Active || nf.Issues["10"].ArchivedAt == "" {
		t.Fatalf("expected #10 archived & inactive during cooldown: %+v", nf.Issues["10"])
	}
	if nf.Issues["11"] == nil || nf.Issues["11"].Active || nf.Issues["11"].ArchivedAt != "" || nf.Issues["11"].ConversationID != "conv-11" {
		t.Fatalf("expected #11 inactive with preserved conv-11: %+v", nf.Issues["11"])
	}

	// Poll 2 (t0 + 30m): Both #10 and #11 are re-labeled during 1h cooldown -> both deferred!
	gh2 := &fakeNeedsHumanGH{
		openIssues: []Issue{
			{Number: 10, Title: "Reopened 10", State: "open", Labels: []Label{{Name: "agent:needs-human"}}},
			{Number: 11, Title: "Relabeled 11", State: "open", Labels: []Label{{Name: "agent:needs-human"}}},
		},
	}
	out.Reset()
	quotaCalled := false
	err = PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		Cooldown:  time.Hour,
		Now:       func() time.Time { return t0.Add(30 * time.Minute) },
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return gh2, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalled = true
			return &QuotaResult{OK: true}, nil
		},
		Stdout: &out,
	})
	if err != nil {
		t.Fatalf("Poll 2: %v", err)
	}
	if quotaCalled {
		t.Fatal("expected cooldown deferral before quota check")
	}
	if !strings.Contains(out.String(), "issue #10 re-labeled during cooldown") || !strings.Contains(out.String(), "issue #11 re-labeled during cooldown") {
		t.Fatalf("unexpected cooldown output:\n%s", out.String())
	}

	// Poll 3 (t0 + 65m): Cooldown expired!
	// #10 previous conversation is archived -> starts NEW conversation "conv-10-v2".
	// #11 previous conversation is still open (pinned, !Archived) -> WAKES "conv-11" via SendMessage.
	var createdIDs []string
	var wokenIDs []string
	var wokenPrompt string
	out.Reset()
	err = PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		Cooldown:  time.Hour,
		Now:       func() time.Time { return t0.Add(65 * time.Minute) },
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return gh2, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true, Summary: "5h=50% weekly=50%"}, nil
		},
		GetConversation: func(_ context.Context, convID string) (*ConversationInfo, error) {
			if convID == "conv-10" {
				return &ConversationInfo{ID: convID, Annotations: ConversationAnnotations{Archived: true}}, nil
			}
			return &ConversationInfo{ID: convID, Annotations: ConversationAnnotations{Archived: false, Pinned: true}}, nil
		},
		CreateConversation: func(_ context.Context, req CreateConversationRequest) (*ConversationInfo, error) {
			createdIDs = append(createdIDs, req.Title)
			return &ConversationInfo{ID: "conv-10-v2"}, nil
		},
		SendMessage: func(_ context.Context, convID, prompt string) error {
			wokenIDs = append(wokenIDs, convID)
			wokenPrompt = prompt
			return nil
		},
		Stdout: &out,
	})
	if err != nil {
		t.Fatalf("Poll 3: %v", err)
	}
	if len(createdIDs) != 1 || !strings.Contains(createdIDs[0], "Issue #10") {
		t.Fatalf("createdIDs = %v, want new conversation for #10", createdIDs)
	}
	if len(wokenIDs) != 1 || wokenIDs[0] != "conv-11" {
		t.Fatalf("wokenIDs = %v, want [conv-11]", wokenIDs)
	}
	if !strings.Contains(wokenPrompt, "re-labeled `agent:needs-human`") {
		t.Errorf("expected re-labeled wake prompt, got:\n%s", wokenPrompt)
	}

	nf, _, err = LoadNeedsHuman(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if nf.Issues["10"].ConversationID != "conv-10-v2" || !nf.Issues["10"].Active || nf.Issues["10"].ArchivedAt != "" {
		t.Fatalf("unexpected #10 post-relaunch state: %+v", nf.Issues["10"])
	}
	if nf.Issues["11"].ConversationID != "conv-11" || !nf.Issues["11"].Active {
		t.Fatalf("unexpected #11 post-wake state: %+v", nf.Issues["11"])
	}
}

func TestPollNeedsHumanQuotaDeferAndDryRun(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), ".review-panel", "needs-human.json")
	gh := &fakeNeedsHumanGH{
		openIssues: []Issue{
			{Number: 5, Title: "Needs decision", State: "open", Labels: []Label{{Name: "agent:needs-human"}}},
		},
	}

	// Below quota floor defers launch.
	var out bytes.Buffer
	created := false
	err := PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		Cooldown:  time.Hour,
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: false, Summary: "5h=5.0% (min 10%)"}, nil
		},
		CreateConversation: func(context.Context, CreateConversationRequest) (*ConversationInfo, error) {
			created = true
			return &ConversationInfo{ID: "conv-5"}, nil
		},
		Stdout: &out,
	})
	if err != nil || created {
		t.Fatalf("quota defer failed: err=%v created=%v", err, created)
	}
	if !strings.Contains(out.String(), "quota below low-water mark") {
		t.Errorf("unexpected output: %q", out.String())
	}

	// DryRun does not create conversation or write state file.
	out.Reset()
	err = PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		Cooldown:  time.Hour,
		DryRun:    true,
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return gh, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true}, nil
		},
		CreateConversation: func(context.Context, CreateConversationRequest) (*ConversationInfo, error) {
			created = true
			return &ConversationInfo{ID: "conv-5"}, nil
		},
		Stdout: &out,
	})
	if err != nil || created {
		t.Fatalf("dry-run failed: err=%v created=%v", err, created)
	}
	if !strings.Contains(out.String(), "DRY_RUN: needs-human: would start conversation for issue #5") {
		t.Errorf("unexpected dry-run output: %q", out.String())
	}
	if _, exists, _ := LoadNeedsHuman(statePath); exists {
		t.Fatal("dry-run must not write state file")
	}

	// Transient Archive error preserves Active=true so next poll retries.
	if err := SaveNeedsHumanAtomic(statePath, &NeedsHumanFile{
		Issues: map[string]*NeedsHumanEntry{
			"9": {Issue: 9, ConversationID: "conv-9", Active: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	var errBuf bytes.Buffer
	err = PollNeedsHuman(ctx, NeedsHumanPollOptions{
		StatePath: statePath,
		RepoDir:   "/tmp/repo",
		StateDir:  ".review-panel",
		GitHubFactory: func(context.Context) (NeedsHumanGitHubClient, error) {
			return &fakeNeedsHumanGH{
				issuesByNum: map[int]*Issue{9: {Number: 9, State: "closed"}},
			}, nil
		},
		Archive: func(context.Context, string) error {
			return errors.New("connection refused")
		},
		Stderr: &errBuf,
	})
	if err != nil {
		t.Fatalf("transient archive error should warn without failing poll, got %v", err)
	}
	nf, _, _ := LoadNeedsHuman(statePath)
	if nf.Issues["9"] == nil || !nf.Issues["9"].Active {
		t.Fatalf("expected #9 to remain Active=true after transient archive error: %+v", nf.Issues["9"])
	}
}
