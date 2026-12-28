package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestReviewsLoadSaveRegisterLaunchAndBlackoutDefer(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")

	// Missing file returns empty ReviewsFile with exists=false.
	rf, exists, err := LoadReviews(reviewsPath)
	if err != nil || exists || len(rf.Reviews) != 0 {
		t.Fatalf("missing LoadReviews = (%+v, %v, %v)", rf, exists, err)
	}

	// Launch tracking increments attempts on same SHA and resets on new SHA.
	t0 := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	l1, completed, err := RecordReviewLaunch(reviewsPath, 42, "sha111", 1, t0)
	if err != nil || completed {
		t.Fatalf("RecordReviewLaunch 1 = (%+v, %v, %v)", l1, completed, err)
	}
	if l1.Status != ReviewStatusLaunched || l1.Attempts != 1 || l1.IsCompleted() {
		t.Fatalf("unexpected launch 1: %+v", l1)
	}
	l2, _, err := RecordReviewLaunch(reviewsPath, 42, "sha111", 1, t0.Add(time.Hour))
	if err != nil || l2.Attempts != 2 {
		t.Fatalf("unexpected launch 2: %+v err=%v", l2, err)
	}

	// DeferReviewBlackout rolls back in-flight launch attempt (attempts 2 -> 1), enforces SHA when pr>0, and clamps blackout_until.
	if _, _, _, err := DeferReviewBlackout(reviewsPath, 42, "", t0.Add(time.Hour), t0); err == nil {
		t.Fatal("expected invalid head-sha error when pr > 0 and headSHA empty")
	}
	_, rolledBackMiss, _, err := DeferReviewBlackout(reviewsPath, 42, "deadbeef", t0.Add(time.Hour), t0)
	if err != nil || rolledBackMiss {
		t.Fatalf("mismatched SHA defer = (rolledBack=%v, err=%v), want (false, nil)", rolledBackMiss, err)
	}
	tooLong, rolledBack, count, err := DeferReviewBlackout(reviewsPath, 42, "abc1111", t0.Add(48*time.Hour), t0)
	if err != nil {
		t.Fatalf("DeferReviewBlackout: %v", err)
	}
	// Previous launch recorded "sha111" (non-hex), so "abc1111" must not roll it back.
	if rolledBack {
		t.Fatalf("did not expect non-matching sha111 to roll back on abc1111")
	}
	if wantMax := t0.Add(MaxBlackoutDeferDuration); !tooLong.Equal(wantMax) || count != 2 {
		t.Fatalf("blackout until = %s (count=%d), want %s (count=2)", tooLong, count, wantMax)
	}
	// Record launch with valid hex SHA and verify attempts 2 -> 1 -> 2 carry-forward.
	if _, _, err := RecordReviewLaunch(reviewsPath, 44, "aaaa111", 1, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordReviewLaunch(reviewsPath, 44, "aaaa111", 1, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, rolledBack44, _, err := DeferReviewBlackout(reviewsPath, 44, "aaaa111", time.Time{}, t0)
	if err != nil || !rolledBack44 {
		t.Fatalf("expected rollback on PR #44, got rolledBack=%v err=%v", rolledBack44, err)
	}
	rfDef, _, _ := LoadReviews(reviewsPath)
	if rfDef.Reviews["44"].Status != ReviewStatusDeferred || rfDef.Reviews["44"].Attempts != 1 || rfDef.Reviews["44"].StartedAt != "" {
		t.Fatalf("unexpected deferred state: %+v", rfDef.Reviews["44"])
	}
	relaunch, _, err := RecordReviewLaunch(reviewsPath, 44, "aaaa111", 1, t0.Add(2*time.Hour))
	if err != nil || relaunch.Attempts != 2 {
		t.Fatalf("expected deferred attempt count carried forward (1 -> 2), got %+v err=%v", relaunch, err)
	}
	tooShort, _, _, err := DeferReviewBlackout(reviewsPath, 0, "", t0.Add(time.Minute), t0)
	if err != nil || !tooShort.Equal(t0.Add(MinBlackoutDeferDuration)) {
		t.Fatalf("expected min clamp %s, got %s err=%v", t0.Add(MinBlackoutDeferDuration), tooShort, err)
	}
	// Consecutive blackout deferrals cap at DefaultMaxConsecutiveBlackoutDeferrals.
	rfCur, _, _ := LoadReviews(reviewsPath)
	for i := rfCur.BlackoutDeferCount; i < DefaultMaxConsecutiveBlackoutDeferrals; i++ {
		if _, _, _, err := DeferReviewBlackout(reviewsPath, 0, "", t0.Add(time.Hour), t0); err != nil {
			t.Fatalf("defer #%d unexpected error: %v", i+1, err)
		}
	}
	if _, _, _, err := DeferReviewBlackout(reviewsPath, 0, "", t0.Add(time.Hour), t0); err == nil {
		t.Fatal("expected consecutive blackout deferral cap error")
	}

	l3, _, err := RecordReviewLaunch(reviewsPath, 42, "sha222", 2, t0.Add(2*time.Hour))
	if err != nil || l3.Attempts != 1 {
		t.Fatalf("expected attempts reset on new SHA: %+v err=%v", l3, err)
	}

	// Round 1 completion writes completed status and preserves schema fields.
	entry1, err := RegisterReview(reviewsPath, 42, "sha111", 1, "conv-r1")
	if err != nil {
		t.Fatalf("RegisterReview round 1: %v", err)
	}
	if !entry1.IsCompleted() || entry1.PR != 42 || entry1.HeadSHA != "sha111" || entry1.Round != 1 || entry1.ConversationID != "conv-r1" {
		t.Fatalf("unexpected round 1 entry: %+v", entry1)
	}
	// RecordReviewLaunch must NOT overwrite a concurrently completed same-headSHA entry.
	kept, alreadyCompleted, err := RecordReviewLaunch(reviewsPath, 42, "sha111", 1, t0.Add(3*time.Hour))
	if err != nil || !alreadyCompleted || !kept.IsCompleted() || kept.ConversationID != "conv-r1" {
		t.Fatalf("expected completed entry preserved: (%+v, %v, %v)", kept, alreadyCompleted, err)
	}

	raw, err := os.ReadFile(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Reviews map[string]map[string]any `json:"reviews"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Reviews["42"]["status"] != ReviewStatusCompleted {
		t.Fatalf("expected status=completed in JSON: %+v", decoded.Reviews["42"])
	}

	// Round 2 preserves conv-r1 in prior_conversation_ids and deduplicates duplicate convID.
	entry2, err := RegisterReview(reviewsPath, 42, "sha222", 2, "conv-r2")
	if err != nil {
		t.Fatalf("RegisterReview round 2: %v", err)
	}
	wantAll := []string{"conv-r1", "conv-r2"}
	if !reflect.DeepEqual(entry2.AllConversationIDs(), wantAll) {
		t.Fatalf("AllConversationIDs = %v, want %v", entry2.AllConversationIDs(), wantAll)
	}
	entry2Dup, err := RegisterReview(reviewsPath, 42, "sha222", 2, "conv-r2")
	if err != nil {
		t.Fatalf("RegisterReview round 2 dup: %v", err)
	}
	if !reflect.DeepEqual(entry2Dup.PriorConversationIDs, []string{"conv-r1"}) {
		t.Fatalf("dup PriorConversationIDs = %v, want [conv-r1]", entry2Dup.PriorConversationIDs)
	}
	if !reflect.DeepEqual(entry2Dup.AllConversationIDs(), wantAll) {
		t.Fatalf("dup AllConversationIDs = %v, want %v", entry2Dup.AllConversationIDs(), wantAll)
	}

	// Empty convID is allowed so artifact-mode state still advances without LS env vars.
	entryNoConv, err := RegisterReview(reviewsPath, 43, "sha43", 1, " ")
	if err != nil || !entryNoConv.IsCompleted() || entryNoConv.ConversationID != "" {
		t.Fatalf("expected empty convID allowed: %+v err=%v", entryNoConv, err)
	}

	// Validation errors.
	if _, err := RegisterReview(reviewsPath, 0, "sha", 1, "c"); err == nil {
		t.Fatal("expected error for pr <= 0")
	}
	if _, err := RegisterReview(reviewsPath, 1, " ", 1, "c"); err == nil {
		t.Fatal("expected error for empty head-sha")
	}
	if _, err := RegisterReview(reviewsPath, 1, "sha", 0, "c"); err == nil {
		t.Fatal("expected error for round < 1")
	}
}

func TestNormalizeReviewProgressAndPersistence(t *testing.T) {
	if DefaultMaxReviewRounds != 10 {
		t.Fatalf("DefaultMaxReviewRounds = %d, want 10", DefaultMaxReviewRounds)
	}

	// Valid combinations.
	for _, tc := range []struct {
		inProg, inReason     string
		wantProg, wantReason string
	}{
		{"", "", ReviewProgressProgressing, ""},
		{"progressing", "", ReviewProgressProgressing, ""},
		{" PROGRESSING ", "  ", ReviewProgressProgressing, ""},
		{"stalled", "same nil check unresolved for 2 rounds", ReviewProgressStalled, "same nil check unresolved for 2 rounds"},
		{"Oscillating", "  fixes alternate between breaking A and B  ", ReviewProgressOscillating, "fixes alternate between breaking A and B"},
	} {
		p, r, err := NormalizeReviewProgress(tc.inProg, tc.inReason)
		if err != nil || p != tc.wantProg || r != tc.wantReason {
			t.Fatalf("NormalizeReviewProgress(%q, %q) = (%q, %q, %v), want (%q, %q, nil)", tc.inProg, tc.inReason, p, r, err, tc.wantProg, tc.wantReason)
		}
	}

	// Invalid combinations.
	for _, tc := range []struct {
		inProg, inReason string
	}{
		{"stalled", ""},
		{"oscillating", "   "},
		{"progressing", "unexpected reason"},
		{"", "unexpected reason"},
		{"unknown", "some reason"},
	} {
		if _, _, err := NormalizeReviewProgress(tc.inProg, tc.inReason); err == nil {
			t.Fatalf("expected error for NormalizeReviewProgress(%q, %q)", tc.inProg, tc.inReason)
		}
	}

	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")

	entryProg, err := RegisterReviewWithProgress(reviewsPath, 10, "aaa1111", 2, "conv-10", ReviewProgressProgressing, "")
	if err != nil || entryProg.Progress != ReviewProgressProgressing || entryProg.ProgressReason != "" {
		t.Fatalf("RegisterReviewWithProgress(progressing) = (%+v, %v)", entryProg, err)
	}

	entryStalled, err := RegisterReviewWithProgress(reviewsPath, 11, "bbb2222", 3, "conv-11", ReviewProgressStalled, "repeated unresolved error handling")
	if err != nil || entryStalled.Progress != ReviewProgressStalled || entryStalled.ProgressReason != "repeated unresolved error handling" {
		t.Fatalf("RegisterReviewWithProgress(stalled) = (%+v, %v)", entryStalled, err)
	}

	raw, err := os.ReadFile(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Reviews map[string]map[string]any `json:"reviews"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Reviews["10"]["progress"] != ReviewProgressProgressing {
		t.Fatalf("expected progress=progressing for PR #10: %+v", decoded.Reviews["10"])
	}
	if _, hasReason := decoded.Reviews["10"]["progress_reason"]; hasReason {
		t.Fatalf("expected progress_reason omitted for progressing PR #10: %+v", decoded.Reviews["10"])
	}
	if decoded.Reviews["11"]["progress"] != ReviewProgressStalled || decoded.Reviews["11"]["progress_reason"] != "repeated unresolved error handling" {
		t.Fatalf("unexpected persisted stalled entry for PR #11: %+v", decoded.Reviews["11"])
	}

	// Reject invalid progress without mutating persisted state.
	if _, err := RegisterReviewWithProgress(reviewsPath, 12, "ccc3333", 2, "conv-12", ReviewProgressOscillating, ""); err == nil {
		t.Fatal("expected error for oscillating without reason")
	}
	rf, _, err := LoadReviews(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	if rf.Reviews["12"] != nil {
		t.Fatalf("expected PR #12 not saved on validation error, got %+v", rf.Reviews["12"])
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func TestValidateAndCleanupReviewWorktreeRealGit(t *testing.T) {
	repoDir := t.TempDir()
	runGit(t, repoDir, "init", "-b", "main")
	runGit(t, repoDir, "config", "user.email", "test@example.com")
	runGit(t, repoDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repoDir, "add", "README.md")
	runGit(t, repoDir, "commit", "-m", "Initial commit")
	headSHA := runGit(t, repoDir, "rev-parse", "HEAD")

	workerWT := filepath.Join(repoDir, ".custom", "worktrees", "issue-42")
	if err := os.MkdirAll(workerWT, 0o755); err != nil {
		t.Fatal(err)
	}
	workerMarker := filepath.Join(workerWT, "keep.txt")
	if err := os.WriteFile(workerMarker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := ReviewWorktreeBaseDir(repoDir, "../escape"); err == nil {
		t.Fatal("expected invalid stateDir error from ReviewWorktreeBaseDir")
	}
	if _, err := ReviewWorktreePath(repoDir, "../escape", 42); err == nil {
		t.Fatal("expected invalid stateDir error from ReviewWorktreePath")
	}
	baseDir, err := ReviewWorktreeBaseDir(repoDir, ".custom")
	if err != nil {
		t.Fatal(err)
	}
	expected, err := ReviewWorktreePath(repoDir, ".custom", 42)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ValidateReviewWorktreePath(repoDir, ".custom", 42, expected)
	if err != nil || got != expected {
		t.Fatalf("ValidateReviewWorktreePath valid = (%q, %v), want %q", got, err, expected)
	}

	outside := t.TempDir()
	bad := []string{
		"",
		repoDir,
		baseDir,
		filepath.Join(baseDir, "pr-43"),
		filepath.Join(expected, "sub"),
		outside,
		workerWT,
	}
	for _, candidate := range bad {
		if _, err := ValidateReviewWorktreePath(repoDir, ".custom", 42, candidate); err == nil {
			t.Errorf("ValidateReviewWorktreePath(%q) expected error, got nil", candidate)
		}
	}

	// Symlink at exact expected path must be refused.
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, expected); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateReviewWorktreePath(repoDir, ".custom", 42, expected); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink error, got %v", err)
	}
	var stderr bytes.Buffer
	CleanupReviewWorktree(context.Background(), repoDir, ".custom", 42, &stderr)
	if !strings.Contains(stderr.String(), "refusing to remove review worktree") {
		t.Fatalf("expected refusal warning for symlink, got %q", stderr.String())
	}
	if err := os.Remove(expected); err != nil {
		t.Fatal(err)
	}

	// Unlinked plain directory must NOT be deleted blindly by fallback.
	if err := os.MkdirAll(expected, 0o700); err != nil {
		t.Fatal(err)
	}
	unlinkedMarker := filepath.Join(expected, "stray.txt")
	if err := os.WriteFile(unlinkedMarker, []byte("stray"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	CleanupReviewWorktree(context.Background(), repoDir, ".custom", 42, &stderr)
	if !strings.Contains(stderr.String(), "refusing fallback deletion of unlinked directory") {
		t.Fatalf("expected unlinked refusal warning, got %q", stderr.String())
	}
	if _, err := os.Stat(unlinkedMarker); err != nil {
		t.Fatalf("unlinked directory should not have been deleted: %v", err)
	}
	if err := os.RemoveAll(expected); err != nil {
		t.Fatal(err)
	}

	// Real git detached worktree is cleanly removed by CleanupReviewWorktree's primary path.
	runGit(t, repoDir, "worktree", "add", "--detach", "--", expected, headSHA)
	if !isLinkedReviewWorktree(repoDir, expected) {
		t.Fatal("expected real detached worktree to pass isLinkedReviewWorktree")
	}
	stderr.Reset()
	CleanupReviewWorktree(context.Background(), repoDir, ".custom", 42, &stderr)
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr on real worktree removal: %q", stderr.String())
	}
	if _, err := os.Stat(expected); !os.IsNotExist(err) {
		t.Fatalf("expected real detached worktree removed, stat err=%v", err)
	}
	if _, err := os.Stat(workerMarker); err != nil {
		t.Fatalf("worker worktree marker must remain untouched: %v", err)
	}
	if listOut := runGit(t, repoDir, "worktree", "list"); strings.Contains(listOut, "pr-42") {
		t.Fatalf("expected pr-42 removed from git worktree list, got:\n%s", listOut)
	}
}

func TestCheckoutReviewWorktreeAndParentSymlinkGuard(t *testing.T) {
	remoteDir := t.TempDir()
	runGit(t, remoteDir, "init", "--bare", "-b", "main")

	seedDir := t.TempDir()
	runGit(t, seedDir, "init", "-b", "main")
	runGit(t, seedDir, "config", "user.email", "test@example.com")
	runGit(t, seedDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seedDir, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, seedDir, "add", "a.txt")
	runGit(t, seedDir, "commit", "-m", "Base commit")
	runGit(t, seedDir, "remote", "add", "origin", remoteDir)
	runGit(t, seedDir, "push", "origin", "main")

	runGit(t, seedDir, "checkout", "-b", "pr-branch")
	if err := os.WriteFile(filepath.Join(seedDir, "b.txt"), []byte("pr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, seedDir, "add", "b.txt")
	runGit(t, seedDir, "commit", "-m", "PR commit")
	prSHA := runGit(t, seedDir, "rev-parse", "HEAD")
	runGit(t, seedDir, "push", "origin", "HEAD:refs/pull/42/head")

	repoDir := t.TempDir()
	runGit(t, repoDir, "clone", remoteDir, repoDir)

	if _, err := CheckoutReviewWorktree(context.Background(), repoDir, ".custom", 42, "not-a-sha!", nil); err == nil {
		t.Fatal("expected invalid headSHA error")
	}

	var stderr bytes.Buffer
	wtPath, err := CheckoutReviewWorktree(context.Background(), repoDir, ".custom", 42, prSHA, &stderr)
	if err != nil {
		t.Fatalf("CheckoutReviewWorktree: %v (stderr=%q)", err, stderr.String())
	}
	if got := runGit(t, wtPath, "rev-parse", "HEAD"); got != prSHA {
		t.Fatalf("checked out HEAD = %s, want %s", got, prSHA)
	}
	baseDir, err := ReviewWorktreeBaseDir(repoDir, ".custom")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(baseDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("review-worktrees dir perm = %v err=%v, want 0700", info.Mode().Perm(), err)
	}

	// Re-checkout clears prior worktree cleanly.
	if _, err := CheckoutReviewWorktree(context.Background(), repoDir, ".custom", 42, prSHA, &stderr); err != nil {
		t.Fatalf("re-checkout failed: %v", err)
	}
	CleanupReviewWorktree(context.Background(), repoDir, ".custom", 42, &stderr)

	// Symlinked parent directory must be refused before chmod.
	symlinkRepo := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(symlinkRepo, ".custom")); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckoutReviewWorktree(context.Background(), symlinkRepo, ".custom", 42, prSHA, &stderr); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink parent refusal, got %v", err)
	}
}

func TestDeferReviewBlackoutInterleavedWithRelaunchAndResetOnRegister(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	t0 := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)

	for i := 1; i <= DefaultMaxConsecutiveBlackoutDeferrals; i++ {
		if _, _, err := RecordReviewLaunch(reviewsPath, 55, "abc5555", 1, t0.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("launch #%d: %v", i, err)
		}
		_, rolledBack, count, err := DeferReviewBlackout(reviewsPath, 55, "abc5555", t0.Add(time.Duration(i+1)*time.Hour), t0.Add(time.Duration(i)*time.Hour))
		if err != nil {
			t.Fatalf("defer #%d unexpected err: %v", i, err)
		}
		if !rolledBack || count != i {
			t.Fatalf("defer #%d = (rolledBack=%v, count=%d), want (true, %d)", i, rolledBack, count, i)
		}
	}

	if _, _, err := RecordReviewLaunch(reviewsPath, 55, "abc5555", 1, t0.Add(24*time.Hour)); err != nil {
		t.Fatalf("relaunch before cap error: %v", err)
	}
	if _, _, count, err := DeferReviewBlackout(reviewsPath, 55, "abc5555", t0.Add(25*time.Hour), t0.Add(24*time.Hour)); err == nil || count != DefaultMaxConsecutiveBlackoutDeferrals {
		t.Fatalf("expected cap error at %d, got count=%d err=%v", DefaultMaxConsecutiveBlackoutDeferrals, count, err)
	}

	if _, err := RegisterReview(reviewsPath, 55, "abc5555", 1, "conv-55"); err != nil {
		t.Fatalf("RegisterReview: %v", err)
	}
	if _, _, count, err := DeferReviewBlackout(reviewsPath, 0, "", t0.Add(26*time.Hour), t0.Add(25*time.Hour)); err != nil || count != 1 {
		t.Fatalf("expected count reset after RegisterReview, got count=%d err=%v", count, err)
	}
}

func TestLatestConversationIDAndLaunchWithConversation(t *testing.T) {
	var nilEntry *ReviewEntry
	if got := nilEntry.LatestConversationID(); got != "" {
		t.Fatalf("nil LatestConversationID = %q, want empty", got)
	}
	if got := (&ReviewEntry{PriorConversationIDs: []string{"old-1", " ", "old-2", "  "}}).LatestConversationID(); got != "old-2" {
		t.Fatalf("fallback LatestConversationID = %q, want old-2", got)
	}
	if got := (&ReviewEntry{ConversationID: "cur", PriorConversationIDs: []string{"old-1"}}).LatestConversationID(); got != "cur" {
		t.Fatalf("active LatestConversationID = %q, want cur", got)
	}

	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	t0 := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)

	if _, _, err := RecordReviewLaunchWithConversation(reviewsPath, 77, "sha77-r1", 1, "bad/id", t0); err == nil {
		t.Fatal("expected invalid conversation ID error")
	}
	if _, err := RegisterReview(reviewsPath, 77, "sha77-r1", 1, "conv-old"); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterReview(reviewsPath, 77, "sha77-r2", 2, "conv-cur"); err != nil {
		t.Fatal(err)
	}

	// Reusing conv-cur preserves it in ConversationID and keeps conv-old without duplicating conv-cur.
	launched, completed, err := RecordReviewLaunchWithConversation(reviewsPath, 77, "sha77-r3", 3, "conv-cur", t0.Add(time.Hour))
	if err != nil || completed {
		t.Fatalf("RecordReviewLaunchWithConversation = (%+v, %v, %v)", launched, completed, err)
	}
	if launched.ConversationID != "conv-cur" {
		t.Fatalf("ConversationID = %q, want conv-cur", launched.ConversationID)
	}
	if !reflect.DeepEqual(launched.PriorConversationIDs, []string{"conv-old"}) {
		t.Fatalf("PriorConversationIDs = %v, want [conv-old]", launched.PriorConversationIDs)
	}

	// Registering the same conv-cur keeps AllConversationIDs deduplicated.
	reg, err := RegisterReview(reviewsPath, 77, "sha77-r3", 3, "conv-cur")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reg.PriorConversationIDs, []string{"conv-old"}) || !reflect.DeepEqual(reg.AllConversationIDs(), []string{"conv-old", "conv-cur"}) {
		t.Fatalf("unexpected IDs after register: cur=%q prior=%v", reg.ConversationID, reg.PriorConversationIDs)
	}

	// AttachReviewConversation fills empty ConversationID on launched entries only.
	if _, _, err := RecordReviewLaunch(reviewsPath, 78, "sha78-r1", 1, t0); err != nil {
		t.Fatal(err)
	}
	if err := AttachReviewConversation(reviewsPath, 78, "conv-78"); err != nil {
		t.Fatalf("AttachReviewConversation: %v", err)
	}
	// Second attach does not overwrite an existing ConversationID.
	if err := AttachReviewConversation(reviewsPath, 78, "conv-other"); err != nil {
		t.Fatalf("AttachReviewConversation second: %v", err)
	}
	rf, _, err := LoadReviews(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	if rf.Reviews["78"].ConversationID != "conv-78" {
		t.Fatalf("expected conv-78 preserved, got %q", rf.Reviews["78"].ConversationID)
	}
	// Does not overwrite completed entry.
	if err := AttachReviewConversation(reviewsPath, 77, "conv-new"); err != nil {
		t.Fatalf("AttachReviewConversation completed: %v", err)
	}
	rf, _, err = LoadReviews(reviewsPath)
	if err != nil {
		t.Fatal(err)
	}
	if rf.Reviews["77"].ConversationID != "conv-cur" {
		t.Fatalf("expected completed conv-cur untouched, got %q", rf.Reviews["77"].ConversationID)
	}
}

func TestRecordCommentReplyWake(t *testing.T) {
	dir := t.TempDir()
	reviewsPath := filepath.Join(dir, ".review-panel", "pr-reviews.json")
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	if _, err := RegisterReview(reviewsPath, 68, "2b3b88a", 3, "conv-68"); err != nil {
		t.Fatalf("RegisterReview: %v", err)
	}

	// First comment reply updates LastCommentID/LastCommentAt without altering Round/Status.
	entry, alreadyHandled, err := RecordCommentReplyWake(reviewsPath, 68, "2b3b88a", 8163992334, "2026-12-28T10:05:00Z")
	if err != nil || alreadyHandled {
		t.Fatalf("RecordCommentReplyWake 1 = (%+v, %v, %v)", entry, alreadyHandled, err)
	}
	if entry.Status != ReviewStatusCompleted || entry.Round != 3 || entry.LastCommentID != 8163992334 || entry.LastCommentAt != "2026-12-28T10:05:00Z" {
		t.Fatalf("unexpected entry after comment-reply wake: %+v", entry)
	}

	// Duplicate or lower comment ID is skipped.
	_, alreadyHandled, err = RecordCommentReplyWake(reviewsPath, 68, "2b3b88a", 8163992334, "2026-12-28T10:05:00Z")
	if err != nil || !alreadyHandled {
		t.Fatalf("expected duplicate comment ID handled, got alreadyHandled=%v err=%v", alreadyHandled, err)
	}
	_, alreadyHandled, err = RecordCommentReplyWake(reviewsPath, 68, "2b3b88a", 100, "2026-12-28T10:01:00Z")
	if err != nil || !alreadyHandled {
		t.Fatalf("expected older comment ID handled, got alreadyHandled=%v err=%v", alreadyHandled, err)
	}

	// Mismatched head SHA is treated as alreadyHandled (concurrent state change).
	_, alreadyHandled, err = RecordCommentReplyWake(reviewsPath, 68, "deadbeef", 9999999999, "2026-12-28T10:06:00Z")
	if err != nil || !alreadyHandled {
		t.Fatalf("expected mismatched headSHA skipped, got alreadyHandled=%v err=%v", alreadyHandled, err)
	}

	// Launching and registering a new round preserves LastCommentID/LastCommentAt.
	launched, completed, err := RecordReviewLaunchWithConversation(reviewsPath, 68, "newsha4", 4, "conv-68", t0.Add(time.Hour))
	if err != nil || completed {
		t.Fatalf("RecordReviewLaunchWithConversation: %v (completed=%v)", err, completed)
	}
	if launched.LastCommentID != 8163992334 || launched.LastCommentAt != "2026-12-28T10:05:00Z" {
		t.Fatalf("expected LastComment preserved on launch, got %+v", launched)
	}
	// Launched (non-completed) entry rejects comment-reply wake.
	_, alreadyHandled, err = RecordCommentReplyWake(reviewsPath, 68, "newsha4", 9999999999, "2026-12-28T11:05:00Z")
	if err != nil || !alreadyHandled {
		t.Fatalf("expected launched entry skipped, got alreadyHandled=%v err=%v", alreadyHandled, err)
	}
	reg, err := RegisterReview(reviewsPath, 68, "newsha4", 4, "conv-68")
	if err != nil {
		t.Fatalf("RegisterReview round 4: %v", err)
	}
	if reg.LastCommentID != 8163992334 || reg.LastCommentAt != "2026-12-28T10:05:00Z" || reg.CompletedAt == "" {
		t.Fatalf("expected LastComment preserved and CompletedAt set, got %+v", reg)
	}

	// RollbackCommentReplyWake restores previous watermark only when SHA and recordedID match.
	if _, _, err := RecordCommentReplyWake(reviewsPath, 68, "newsha4", 8163999000, "2026-12-28T12:00:00Z"); err != nil {
		t.Fatalf("RecordCommentReplyWake 8163999000: %v", err)
	}
	// Mismatched recordedCommentID is a no-op.
	if err := RollbackCommentReplyWake(reviewsPath, 68, "newsha4", 8163998888, 8163992334, "2026-12-28T10:05:00Z"); err != nil {
		t.Fatalf("RollbackCommentReplyWake mismatch id: %v", err)
	}
	// Mismatched headSHA is a no-op.
	if err := RollbackCommentReplyWake(reviewsPath, 68, "wrongsha", 8163999000, 8163992334, "2026-12-28T10:05:00Z"); err != nil {
		t.Fatalf("RollbackCommentReplyWake mismatch sha: %v", err)
	}
	rfMid, _, _ := LoadReviews(reviewsPath)
	if rfMid.Reviews["68"].LastCommentID != 8163999000 {
		t.Fatalf("expected mismatched rollback no-op, got LastCommentID=%d", rfMid.Reviews["68"].LastCommentID)
	}
	// Matching rollback restores previous watermark.
	if err := RollbackCommentReplyWake(reviewsPath, 68, "newsha4", 8163999000, 8163992334, "2026-12-28T10:05:00Z"); err != nil {
		t.Fatalf("RollbackCommentReplyWake: %v", err)
	}
	rfAfter, _, _ := LoadReviews(reviewsPath)
	if rfAfter.Reviews["68"].LastCommentID != 8163992334 || rfAfter.Reviews["68"].LastCommentAt != "2026-12-28T10:05:00Z" {
		t.Fatalf("expected watermark restored, got %+v", rfAfter.Reviews["68"])
	}
}
