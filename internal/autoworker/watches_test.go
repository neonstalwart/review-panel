package autoworker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchesLoadSaveCompatibility(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, ".review-panel", "pr-watches.json")
	if err := os.MkdirAll(filepath.Dir(watchesPath), 0o755); err != nil {
		t.Fatal(err)
	}

	legacyJSON := `{
  "watches": {
    "18": {
      "pr": 18,
      "issue": 1,
      "branch": "auto/issue-1",
      "worktree": "/repo/.review-panel/worktrees/issue-1",
      "conversation_id": "conv-1",
      "last_issue_comment_id": 100,
      "last_review_id": 200,
      "last_review_comment_id": 300,
      "last_failed_check_key": "deadbee:test"
    }
  }
}
`
	if err := os.WriteFile(watchesPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	wf, exists, err := LoadWatches(watchesPath)
	if err != nil || !exists {
		t.Fatalf("LoadWatches: exists=%v err=%v", exists, err)
	}
	w18 := wf.Watches["18"]
	if w18 == nil || w18.PR != 18 || w18.Issue != 1 || w18.LastFailedCheckKey != "deadbee:test" || w18.LastReviewCommentID != 300 {
		t.Fatalf("unexpected loaded entry: %+v", w18)
	}

	// Register a second PR with relative worktree, custom stateDir, and custom branchPrefix.
	entry, err := RegisterWatch(watchesPath, dir, ".review-panel", 26, 26, ".review-panel/worktrees/issue-26", "", "bot/", "conv-26")
	if err != nil {
		t.Fatalf("RegisterWatch: %v", err)
	}
	wantWT := filepath.Join(dir, ".review-panel", "worktrees", "issue-26")
	if entry.Branch != "bot/issue-26" {
		t.Fatalf("Branch = %q, want bot/issue-26", entry.Branch)
	}
	if entry.Worktree != wantWT {
		t.Fatalf("Worktree = %q, want %q", entry.Worktree, wantWT)
	}

	// Reload and confirm both entries exist intact.
	wf2, _, err := LoadWatches(watchesPath)
	if err != nil {
		t.Fatalf("reload LoadWatches: %v", err)
	}
	if len(wf2.Watches) != 2 || wf2.Watches["18"].LastIssueCommentID != 100 || wf2.Watches["26"].ConversationID != "conv-26" {
		t.Fatalf("reloaded watches mismatch: %+v", wf2.Watches)
	}

	// Missing conversation ID returns error.
	if _, err := RegisterWatch(watchesPath, dir, ".review-panel", 27, 27, ".review-panel/worktrees/issue-27", "", DefaultBranchPrefix, ""); err == nil {
		t.Fatal("expected error when conversation ID is empty")
	}

	// Worktree outside stateDir/worktrees is rejected.
	if _, err := RegisterWatch(watchesPath, dir, ".review-panel", 28, 28, "../outside", "", DefaultBranchPrefix, "conv-28"); err == nil {
		t.Fatal("expected error for escaping worktree path")
	}
	// Custom stateDir isolates worktrees.
	if _, err := RegisterWatch(watchesPath, dir, ".custom", 29, 29, ".review-panel/worktrees/issue-29", "", DefaultBranchPrefix, "conv-29"); err == nil {
		t.Fatal("expected error for worktree outside custom stateDir")
	}
}

func TestRegisterWatchStandalonePR(t *testing.T) {
	dir := t.TempDir()
	watchesPath := filepath.Join(dir, ".review-panel", "pr-watches.json")

	// Standalone PR (issue == 0) with empty branch defaults to <prefix>pr-<pr>.
	entry, err := RegisterWatch(watchesPath, dir, ".review-panel", 74, 0, ".review-panel/worktrees/pr-74", "", "bot/", "conv-74")
	if err != nil {
		t.Fatalf("RegisterWatch standalone default branch: %v", err)
	}
	if entry.Issue != 0 {
		t.Fatalf("Issue = %d, want 0", entry.Issue)
	}
	if entry.Branch != "bot/pr-74" {
		t.Fatalf("Branch = %q, want bot/pr-74", entry.Branch)
	}

	// Standalone PR with explicit branch preserves it.
	entryExplicit, err := RegisterWatch(watchesPath, dir, ".review-panel", 75, 0, ".review-panel/worktrees/eval", "feat/eval-harness", DefaultBranchPrefix, "conv-75")
	if err != nil {
		t.Fatalf("RegisterWatch standalone explicit branch: %v", err)
	}
	if entryExplicit.Branch != "feat/eval-harness" {
		t.Fatalf("Branch = %q, want feat/eval-harness", entryExplicit.Branch)
	}

	// Persisted JSON must omit "issue" when issue == 0.
	raw, err := os.ReadFile(watchesPath)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Watches map[string]map[string]any `json:"watches"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal watches json: %v", err)
	}
	for _, key := range []string{"74", "75"} {
		if _, hasIssue := decoded.Watches[key]["issue"]; hasIssue {
			t.Fatalf("expected issue key omitted from JSON for standalone PR %s, got %+v", key, decoded.Watches[key])
		}
	}

	// Negative issue number is rejected.
	if _, err := RegisterWatch(watchesPath, dir, ".review-panel", 76, -1, ".review-panel/worktrees/pr-76", "", DefaultBranchPrefix, "conv-76"); err == nil || !strings.Contains(err.Error(), "invalid issue number") {
		t.Fatalf("expected invalid issue number error for negative issue, got %v", err)
	}
}

func TestValidateWorktreePath(t *testing.T) {
	repoDir := t.TempDir()
	wtRoot := filepath.Join(repoDir, ".custom", "worktrees")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	escapeLink := filepath.Join(wtRoot, "escape-link")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(wtRoot, "dangling-link")
	if err := os.Symlink(filepath.Join(outside, "missing"), danglingLink); err != nil {
		t.Fatal(err)
	}

	got, err := ValidateWorktreePath(repoDir, ".custom", ".custom/worktrees/issue-26")
	if err != nil {
		t.Fatalf("valid relative worktree rejected: %v", err)
	}
	if got != filepath.Join(wtRoot, "issue-26") {
		t.Fatalf("got %q", got)
	}
	if _, err := ValidateWorktreePath(repoDir, "../escape", "x"); err == nil {
		t.Fatal("expected invalid stateDir error")
	}

	bad := []string{
		".",
		"..",
		".custom/worktrees",
		".custom/worktrees/..",
		".custom/worktrees/../../sibling",
		filepath.Join(repoDir, "other"),
		outside,
		escapeLink,
		danglingLink,
	}
	for _, candidate := range bad {
		if _, err := ValidateWorktreePath(repoDir, ".custom", candidate); err == nil || !strings.Contains(err.Error(), "must be inside") && !strings.Contains(err.Error(), "unresolved symlink") {
			t.Errorf("ValidateWorktreePath(%q) expected containment error, got %v", candidate, err)
		}
	}
}
