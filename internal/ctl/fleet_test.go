package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestInferRepoDirPrecedenceAndWorktree(t *testing.T) {
	ctx := context.Background()
	flagDir := t.TempDir()
	pinnedDir := t.TempDir()
	envDir := t.TempDir()

	got, err := InferRepoDir(ctx, flagDir, pinnedDir, envDir, "")
	if err != nil || got != filepath.Clean(flagDir) {
		t.Fatalf("flag precedence = (%q, %v), want %q", got, err, flagDir)
	}
	got, err = InferRepoDir(ctx, "", pinnedDir, envDir, "")
	if err != nil || got != filepath.Clean(pinnedDir) {
		t.Fatalf("pinned precedence = (%q, %v), want %q", got, err, pinnedDir)
	}
	got, err = InferRepoDir(ctx, "", "", envDir, "")
	if err != nil || got != filepath.Clean(envDir) {
		t.Fatalf("env precedence = (%q, %v), want %q", got, err, envDir)
	}

	// Git inference from subdir and linked worktree resolves to main repo root.
	repo := t.TempDir()
	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %s (%v)", args, out, err)
		}
	}
	runGit(repo, "init")
	runGit(repo, "config", "user.email", "test@example.com")
	runGit(repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "init")

	sub := filepath.Join(repo, "internal", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err = InferRepoDir(ctx, "", "", "", sub)
	if err != nil || got != resolvedRepo {
		t.Fatalf("subdir infer = (%q, %v), want %q", got, err, resolvedRepo)
	}

	wt := filepath.Join(t.TempDir(), "wt")
	runGit(repo, "worktree", "add", "-b", "feat", wt, "HEAD")
	got, err = InferRepoDir(ctx, "", "", "", wt)
	if err != nil || got != resolvedRepo {
		t.Fatalf("worktree infer = (%q, %v), want %q", got, err, resolvedRepo)
	}
}

func TestPauseStateLifecycleAndNotice(t *testing.T) {
	dir := t.TempDir()
	if _, err := PausePath(dir, "../escape"); err == nil {
		t.Fatal("expected invalid stateDir error from PausePath")
	}
	pausePath, err := PausePath(dir, ".custom")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	paused, st, err := IsPaused(pausePath, t0)
	if err != nil || paused || st != nil {
		t.Fatalf("missing pause = (%v, %+v, %v)", paused, st, err)
	}

	if _, err := SetPauseState(pausePath, "deploying fix", t0.Add(time.Hour), "conv-1", t0); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	paused, err = CheckPauseNotice(pausePath, "gate", t0.Add(30*time.Minute), &buf)
	if err != nil || !paused || !strings.Contains(buf.String(), "gate: automation paused (deploying fix until 2026-12-19T13:00:00Z); skipping.") {
		t.Fatalf("active CheckPauseNotice = (%v, %v, %q)", paused, err, buf.String())
	}

	// Expired Until is treated as unpaused.
	paused, st, err = IsPaused(pausePath, t0.Add(time.Hour))
	if err != nil || paused || st == nil {
		t.Fatalf("expired pause = (%v, %+v, %v)", paused, st, err)
	}

	wasPaused, err := ClearPauseState(pausePath)
	if err != nil || !wasPaused {
		t.Fatalf("ClearPauseState first = (%v, %v)", wasPaused, err)
	}
	wasPaused, err = ClearPauseState(pausePath)
	if err != nil || wasPaused {
		t.Fatalf("ClearPauseState second (idempotent) = (%v, %v)", wasPaused, err)
	}
}

func TestGetConversationDirectWrappedAndErrors(t *testing.T) {
	ctx := context.Background()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/product.v1.ConversationService/GetConversation" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("Connect-Protocol-Version") != "1" || r.Header.Get("x-antigravity-csrf-token") != "tok" {
			t.Errorf("missing expected headers: %+v", r.Header)
		}
		var req struct {
			ConversationID string `json:"conversationId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode req: %v", err)
		}
		switch req.ConversationID {
		case "c-direct":
			_, _ = w.Write([]byte(`{"id":"c-direct","metadata":{"projectId":"proj-1"},"annotations":{"title":"Direct"},"state":{"runState":"RUN_STATE_RUNNING","updateTime":"2026-12-19T10:00:00Z"}}`))
		case "c-wrap":
			_, _ = w.Write([]byte(`{"conversation":{"id":"c-wrap","metadata":{"projectId":"proj-2"},"annotations":{"archived":true},"state":{"summary":"Wrapped","runState":"RUN_STATE_IDLE"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`not found`))
		}
	})
	client := newTestHTTPClient(handler)

	info, err := GetConversation(ctx, client, "127.0.0.1:1234", "tok", "c-direct")
	if err != nil || info.Metadata.ProjectID != "proj-1" || info.Annotations.Title != "Direct" || info.State.RunState != "RUN_STATE_RUNNING" {
		t.Fatalf("direct = (%+v, %v)", info, err)
	}
	info, err = GetConversation(ctx, client, "http://127.0.0.1:1234", "tok", "c-wrap")
	if err != nil || info.Metadata.ProjectID != "proj-2" || !info.Annotations.Archived || info.State.Summary != "Wrapped" {
		t.Fatalf("wrapped = (%+v, %v)", info, err)
	}
	if _, err := GetConversation(ctx, client, "127.0.0.1:1234", "tok", "missing"); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("expected 404 error, got %v", err)
	}
	if _, err := GetConversation(ctx, client, "", "tok", "c-direct"); err == nil || !strings.Contains(err.Error(), "ANTIGRAVITY_LS_ADDRESS") {
		t.Fatalf("expected missing LS addr error, got %v", err)
	}
}

func TestCollectFleetStatusAndBroadcast(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, "pr-reviews.json")
	watchesPath := filepath.Join(dir, "pr-watches.json")
	pausePath, err := PausePath(dir, DefaultStateDir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	if err := SaveReviewsAtomic(reviewsPath, &ReviewsFile{
		BlackoutUntil: t0.Add(2 * time.Hour).Format(time.RFC3339),
		Reviews: map[string]*ReviewEntry{
			"18": {PR: 18, HeadSHA: "aaa1111", Round: 1, Status: ReviewStatusCompleted, ConversationID: "rev-18"},
			"19": {PR: 19, HeadSHA: "bbb2222", Round: 1, Status: ReviewStatusLaunched, ConversationID: "rev-19"},
			"20": {PR: 20, HeadSHA: "ccc3333", Round: 1, Status: ReviewStatusCompleted, ConversationID: "rev-20"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := SaveWatchesAtomic(watchesPath, &WatchesFile{
		Watches: map[string]*WatchEntry{
			"18": {PR: 18, Issue: 1, Branch: "auto/issue-1", ConversationID: "wrk-18"},
			"21": {PR: 21, Issue: 2, Branch: "auto/issue-2", ConversationID: "rev-18"}, // dup convID test
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := SetPauseState(pausePath, "maintenance", time.Time{}, "coord", t0); err != nil {
		t.Fatal(err)
	}

	// Missing LS env sets LSWarning without failing.
	warnStatus, err := CollectFleetStatus(ctx, FleetStatusOptions{
		RepoDir:         dir,
		ReviewsPath:     reviewsPath,
		WatchesPath:     watchesPath,
		PausePath:       pausePath,
		CallerProjectID: "caller-proj",
		Now:             func() time.Time { return t0 },
	})
	if err != nil || !warnStatus.Paused || warnStatus.BlackoutUntil == "" || !strings.Contains(warnStatus.LSWarning, "ANTIGRAVITY_LS_ADDRESS") || len(warnStatus.Members) != 5 {
		t.Fatalf("warnStatus = (%+v, %v)", warnStatus, err)
	}

	// Live inspect enriches members and isolates per-member LookupError.
	status, err := CollectFleetStatus(ctx, FleetStatusOptions{
		RepoDir:     dir,
		ReviewsPath: reviewsPath,
		WatchesPath: watchesPath,
		PausePath:   pausePath,
		Now:         func() time.Time { return t0 },
		InspectConversation: func(_ context.Context, convID string) (*ConversationInfo, error) {
			switch convID {
			case "rev-18":
				return &ConversationInfo{ID: convID, Metadata: ConversationMetadata{ProjectID: "sidecar"}, State: ConversationState{RunState: "RUN_STATE_IDLE"}}, nil
			case "rev-19":
				return &ConversationInfo{ID: convID, State: ConversationState{RunState: "RUN_STATE_RUNNING", Summary: "PR 19"}}, nil
			case "rev-20":
				return &ConversationInfo{ID: convID, Annotations: ConversationAnnotations{Archived: true}, State: ConversationState{RunState: "RUN_STATE_IDLE"}}, nil
			default:
				return nil, errors.New("boom")
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.Members[0].ProjectID != "sidecar" || status.Members[1].Title != "PR 19" || !status.Members[2].Archived || status.Members[3].LookupError != "boom" {
		t.Fatalf("unexpected enriched members: %+v", status.Members)
	}

	// Group filter restricts to reviewers only.
	revOnly, err := CollectFleetStatus(ctx, FleetStatusOptions{
		RepoDir: dir, ReviewsPath: reviewsPath, WatchesPath: watchesPath, PausePath: pausePath, Group: "reviewers", SkipLS: true,
	})
	if err != nil || len(revOnly.Members) != 3 {
		t.Fatalf("reviewers filter = (%+v, %v)", revOnly, err)
	}

	// Dry-run broadcast filters archived, excludes caller, deduplicates convID, and supports status/PR filters.
	dry, err := BroadcastFleet(ctx, FleetBroadcastOptions{
		Members:        status.Members,
		Group:          "all",
		ExcludeConvIDs: []string{"wrk-18"},
		Message:        "stop",
		DryRun:         true,
	})
	if err != nil || !dry.DryRun || len(dry.Targets) != 2 {
		t.Fatalf("dry broadcast = (%+v, %v)", dry, err)
	}
	var gotIDs []string
	for _, tgt := range dry.Targets {
		gotIDs = append(gotIDs, tgt.ConversationID)
	}
	if !reflect.DeepEqual(gotIDs, []string{"rev-18", "rev-19"}) {
		t.Fatalf("dry target IDs = %v, want [rev-18 rev-19]", gotIDs)
	}

	// Running filter matches only rev-19; partial send failure is captured.
	var sentTo []string
	live, err := BroadcastFleet(ctx, FleetBroadcastOptions{
		Members:      status.Members,
		StatusFilter: "running",
		PRFilter:     []int{18, 19},
		Title:        "Heads up",
		Message:      "Pause now",
		Send: func(_ context.Context, convID, title, msg string) error {
			sentTo = append(sentTo, convID+":"+title+":"+msg)
			return errors.New("rpc unavailable")
		},
	})
	if err != nil || live.Sent != 0 || live.Failed != 1 || len(live.Targets) != 1 || live.Targets[0].Status != "failed" {
		t.Fatalf("live broadcast = (%+v, %v)", live, err)
	}
	if !reflect.DeepEqual(sentTo, []string{"rev-19:Heads up:Pause now"}) {
		t.Fatalf("sentTo = %v", sentTo)
	}

	// Active needs-human conversations appear in CollectFleetStatus and --group needs-human.
	nhPath := filepath.Join(dir, ".review-panel", "needs-human.json")
	if err := SaveNeedsHumanAtomic(nhPath, &NeedsHumanFile{
		Issues: map[string]*NeedsHumanEntry{
			"67": {Issue: 67, ConversationID: "conv-nh-67", Active: true},
			"68": {Issue: 68, ConversationID: "conv-nh-68", Active: false},
		},
	}); err != nil {
		t.Fatal(err)
	}
	nhStatus, err := CollectFleetStatus(ctx, FleetStatusOptions{
		RepoDir:  dir,
		StateDir: ".review-panel",
		Group:    "needs-human",
		SkipLS:   true,
	})
	if err != nil {
		t.Fatalf("CollectFleetStatus needs-human: %v", err)
	}
	if len(nhStatus.Members) != 1 || nhStatus.Members[0].Group != "needs-human" || nhStatus.Members[0].Issue != 67 || nhStatus.Members[0].ConversationID != "conv-nh-67" {
		t.Fatalf("unexpected needs-human fleet members: %+v", nhStatus.Members)
	}
	nhBroadcast, err := BroadcastFleet(ctx, FleetBroadcastOptions{
		Members: nhStatus.Members,
		Group:   "needs-human",
		Message: "ping",
		DryRun:  true,
	})
	if err != nil || len(nhBroadcast.Targets) != 1 || nhBroadcast.Targets[0].Issue != 67 || nhBroadcast.Targets[0].ConversationID != "conv-nh-67" {
		t.Fatalf("unexpected needs-human broadcast result: (%+v, %v)", nhBroadcast, err)
	}
}
