package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PRWatchGitHubClient is the GitHub subset required by PR watch polling.
type PRWatchGitHubClient interface {
	GetPullRequest(ctx context.Context, prNum int) (*PullRequestInfo, error)
	ListIssueComments(ctx context.Context, prNum int) ([]Comment, error)
	ListPullReviews(ctx context.Context, prNum int) ([]Review, error)
	ListPullReviewComments(ctx context.Context, prNum int) ([]Comment, error)
	ListFailedChecks(ctx context.Context, sha string) ([]string, error)
}

// ParseAllowedAuthorsEnv splits a comma-separated list of GitHub logins.
func ParseAllowedAuthorsEnv(raw string) []string {
	var authors []string
	for _, part := range strings.Split(raw, ",") {
		login := strings.TrimSpace(part)
		if login != "" {
			authors = append(authors, login)
		}
	}
	return authors
}

func buildAllowedAuthorSet(authors []string) map[string]struct{} {
	allowed := make(map[string]struct{}, len(authors))
	for _, a := range authors {
		login := strings.ToLower(strings.TrimSpace(a))
		if login != "" {
			allowed[login] = struct{}{}
		}
	}
	return allowed
}

func isTrustedAuthor(login, association string, allowed map[string]struct{}) bool {
	if _, ok := allowed[strings.ToLower(strings.TrimSpace(login))]; ok {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(association)) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}

// ErrArchiveSkipped is returned (wrapped) by ArchiveConversation when a
// conversation is intentionally left unarchived (for example, pinned or starred).
var ErrArchiveSkipped = errors.New("archive skipped")

// ArchiveSkippedError describes why ArchiveConversation skipped archiving.
type ArchiveSkippedError struct {
	Reason string
}

func (e *ArchiveSkippedError) Error() string {
	if e == nil || strings.TrimSpace(e.Reason) == "" {
		return ErrArchiveSkipped.Error()
	}
	return fmt.Sprintf("archive skipped: %s", e.Reason)
}

func (e *ArchiveSkippedError) Unwrap() error {
	return ErrArchiveSkipped
}

func archiveConversationUnchecked(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, convID string) error {
	convID = strings.TrimSpace(convID)
	if err := validateConversationID(convID); err != nil {
		return fmt.Errorf("archive unavailable: %w", err)
	}
	archived := true
	err := updateConversationAnnotationsRaw(ctx, httpClient, lsAddr, csrfToken, convID, ConversationAnnotationsUpdate{
		Archived: &archived,
	})
	return wrapLSUnavailable("archive unavailable", err)
}

// ArchiveConversation archives an Antigravity conversation via ConversationService,
// skipping conversations that are pinned, starred, or already archived.
func ArchiveConversation(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, convID string) error {
	convID = strings.TrimSpace(convID)
	if err := validateConversationID(convID); err != nil {
		return fmt.Errorf("archive unavailable: %w", err)
	}
	if httpClient == nil {
		httpClient = newDefaultLSHTTPClient(defaultLSHTTPTimeout)
	}
	info, err := getConversationRaw(ctx, httpClient, lsAddr, csrfToken, convID)
	if err != nil {
		return wrapLSUnavailable("archive unavailable", err)
	}
	if info != nil {
		if info.Annotations.Archived {
			return nil
		}
		var reasons []string
		if info.Annotations.Pinned {
			reasons = append(reasons, "pinned")
		}
		if info.Annotations.Starred {
			reasons = append(reasons, "starred")
		}
		if len(reasons) > 0 {
			return &ArchiveSkippedError{Reason: strings.Join(reasons, " and ")}
		}
	}
	return archiveConversationUnchecked(ctx, httpClient, lsAddr, csrfToken, convID)
}

// CleanupWorktree removes an isolated git worktree contained under
// <repoDir>/<stateDir>/worktrees/ and prunes stale worktree entries.
func CleanupWorktree(ctx context.Context, repoDir, stateDir, worktree string, stderr io.Writer) {
	if stderr == nil {
		stderr = io.Discard
	}
	dirName, err := NormalizeStateDirName(stateDir, DefaultStateDir)
	if err != nil {
		fmt.Fprintf(stderr, "warn: invalid state dir %q: %v\n", stateDir, err)
		return
	}
	if strings.TrimSpace(worktree) != "" {
		validWT, err := ValidateWorktreePath(repoDir, dirName, worktree)
		if err != nil {
			fmt.Fprintf(stderr, "warn: refusing to remove worktree %q outside %s/%s/worktrees: %v\n", worktree, repoDir, dirName, err)
		} else if info, statErr := os.Stat(validWT); statErr == nil && info.IsDir() {
			rmCtx, rmCancel := context.WithTimeout(ctx, 30*time.Second)
			rmCmd := exec.CommandContext(rmCtx, "git", "-C", repoDir, "worktree", "remove", "--force", "--", validWT)
			out, rmErr := rmCmd.CombinedOutput()
			rmCancel()
			if rmErr != nil {
				fmt.Fprintf(stderr, "warn: git worktree remove failed for %s: %s\n", validWT, strings.TrimSpace(string(out)))
			}
		}
	}
	pruneCtx, pruneCancel := context.WithTimeout(ctx, 30*time.Second)
	defer pruneCancel()
	pruneCmd := exec.CommandContext(pruneCtx, "git", "-C", repoDir, "worktree", "prune")
	_ = pruneCmd.Run()
}

// SendAgentMessage delivers a follow-up prompt to convID via `agentapi send-message`.
func SendAgentMessage(ctx context.Context, repoDir, agentAPIBin, model, convID, prompt string) error {
	if model == "" {
		model = DefaultModel
	}
	subCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(subCtx, agentAPIBin, "send-message", "--as-user", "--model="+model, convID, prompt)
	cmd.Dir = repoDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// PollOptions configures PollWatches execution.
type PollOptions struct {
	WatchesPath           string
	ReviewsPath           string
	RepoDir               string
	StateDir              string
	AgentMarker           string
	LabelNeedsHumanReview string
	WorkerSkill           string
	VerifyCmd             string
	GHBin                 string
	DryRun                bool
	AllowedAuthors        []string
	GitHubFactory   func(context.Context) (PRWatchGitHubClient, error)
	CheckQuota      func(context.Context) (*QuotaResult, error)
	Archive         func(ctx context.Context, convID string) error
	CleanupWorktree func(ctx context.Context, repoDir, worktree string, stderr io.Writer)
	SendMessage     func(ctx context.Context, convID, prompt string) error
	Stdout          io.Writer
	Stderr          io.Writer
}

// PollWatches checks registered PRs for closure/merge cleanup or new trusted feedback.
func PollWatches(ctx context.Context, opts PollOptions) error {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	stateDir, err := NormalizeStateDirName(opts.StateDir, DefaultStateDir)
	if err != nil {
		return err
	}

	if opts.DryRun {
		return pollWatchesUnlocked(ctx, opts, stateDir, stdout, stderr)
	}

	lockDir := ""
	if watchesPath := strings.TrimSpace(opts.WatchesPath); watchesPath != "" {
		lockDir = filepath.Dir(watchesPath)
	} else if repoDir := strings.TrimSpace(opts.RepoDir); repoDir != "" {
		lockDir = filepath.Join(repoDir, stateDir)
	}
	if lockDir == "" {
		return pollWatchesUnlocked(ctx, opts, stateDir, stdout, stderr)
	}

	err = WithRoleRunLock(lockDir, RolePRWatcher, func() error {
		return pollWatchesUnlocked(ctx, opts, stateDir, stdout, stderr)
	})
	if errors.Is(err, ErrLockBusy) {
		fmt.Fprintln(stdout, "pr-watch: another poll is already running; skipping.")
		return nil
	}
	return err
}

func pollWatchesUnlocked(ctx context.Context, opts PollOptions, stateDir string, stdout, stderr io.Writer) (retErr error) {
	wf, exists, err := LoadWatches(opts.WatchesPath)
	if err != nil {
		return err
	}
	if !exists || len(wf.Watches) == 0 {
		fmt.Fprintln(stdout, "pr-watch: no watched PRs; skipping.")
		return nil
	}

	var reviewsByPR map[string]*ReviewEntry
	if strings.TrimSpace(opts.ReviewsPath) != "" {
		rf, _, err := LoadReviews(opts.ReviewsPath)
		if err != nil {
			fmt.Fprintf(stderr, "warn: pr-watch: load reviews %s: %v\n", opts.ReviewsPath, err)
		} else {
			reviewsByPR = rf.Reviews
		}
	}

	gh, err := opts.GitHubFactory(ctx)
	if err != nil {
		return err
	}

	agentMarker := strings.TrimSpace(opts.AgentMarker)
	if agentMarker == "" {
		agentMarker = DefaultAgentMarker
	}
	needsHumanLabel := strings.TrimSpace(opts.LabelNeedsHumanReview)
	if needsHumanLabel == "" {
		needsHumanLabel = DefaultLabelNeedsHumanReview
	}
	workerSkill := strings.TrimSpace(opts.WorkerSkill)
	verifyCmd := strings.TrimSpace(opts.VerifyCmd)
	ghBin := strings.TrimSpace(opts.GHBin)
	if ghBin == "" {
		ghBin = DefaultGHBin
	}

	cleanupFn := opts.CleanupWorktree
	if cleanupFn == nil {
		cleanupFn = func(ctx context.Context, repoDir, worktree string, stderr io.Writer) {
			CleanupWorktree(ctx, repoDir, stateDir, worktree, stderr)
		}
	}
	allowedAuthors := buildAllowedAuthorSet(opts.AllowedAuthors)

	keys := sortedNumericKeys(wf.Watches)

	type watchReviewSnapshot struct {
		LastReviewID     int64
		PendingReviewIDs []int64
	}
	origReviewState := make(map[string]watchReviewSnapshot, len(wf.Watches))
	for k, w := range wf.Watches {
		if w != nil {
			origReviewState[k] = watchReviewSnapshot{
				LastReviewID:     w.LastReviewID,
				PendingReviewIDs: append([]int64(nil), w.PendingReviewIDs...),
			}
		}
	}

	removedKeys := make(map[string]string)
	updatedEntries := make(map[string]*WatchEntry)

	flushChanges := func() error {
		if opts.DryRun || (len(removedKeys) == 0 && len(updatedEntries) == 0) {
			return nil
		}
		return WithWatchesLock(opts.WatchesPath, func() error {
			cur, _, err := LoadWatches(opts.WatchesPath)
			if err != nil {
				return err
			}
			for k, origConv := range removedKeys {
				if curEntry, ok := cur.Watches[k]; ok && curEntry != nil && curEntry.ConversationID == origConv {
					delete(cur.Watches, k)
				}
			}
			for k, upd := range updatedEntries {
				curEntry, ok := cur.Watches[k]
				if !ok || curEntry == nil || curEntry.ConversationID != upd.ConversationID {
					continue
				}
				if upd.LastIssueCommentID > curEntry.LastIssueCommentID {
					curEntry.LastIssueCommentID = upd.LastIssueCommentID
				}
				if snap, ok := origReviewState[k]; ok &&
					curEntry.LastReviewID == snap.LastReviewID &&
					slices.Equal(curEntry.PendingReviewIDs, snap.PendingReviewIDs) {
					curEntry.PendingReviewIDs = append([]int64(nil), upd.PendingReviewIDs...)
				}
				if upd.LastReviewID > curEntry.LastReviewID {
					curEntry.LastReviewID = upd.LastReviewID
				}
				if upd.LastReviewCommentID > curEntry.LastReviewCommentID {
					curEntry.LastReviewCommentID = upd.LastReviewCommentID
				}
				curEntry.LastFailedCheckKey = upd.LastFailedCheckKey
				if upd.LastConflictKey != "" {
					curEntry.LastConflictKey = upd.LastConflictKey
				}
			}
			return SaveWatchesAtomic(opts.WatchesPath, cur)
		})
	}
	defer func() {
		if err := flushChanges(); err != nil {
			fmt.Fprintf(stderr, "error: save watches %s: %v\n", opts.WatchesPath, err)
			retErr = errors.Join(retErr, fmt.Errorf("save watches: %w", err))
		}
	}()

	var (
		pollErrs     []error
		quotaChecked bool
		quotaRes     *QuotaResult
		quotaErr     error
	)
	recordPRError := func(pr int, action string, err error) bool {
		wrapped := fmt.Errorf("%s for PR #%d: %w", action, pr, err)
		fmt.Fprintf(stderr, "error: %v\n", wrapped)
		pollErrs = append(pollErrs, wrapped)
		return IsGlobalGitHubAuthError(err)
	}
	recordUpdate := func(key string, w *WatchEntry) {
		cp := *w
		updatedEntries[key] = &cp
	}

	for _, key := range keys {
		w := wf.Watches[key]
		if w == nil {
			continue
		}
		prInfo, err := gh.GetPullRequest(ctx, w.PR)
		if err != nil {
			if recordPRError(w.PR, "fetch PR", err) {
				break
			}
			continue
		}

		state := prInfo.NormalizedState()
		if state == "MERGED" || state == "CLOSED" {
			if opts.DryRun {
				fmt.Fprintf(stdout, "DRY_RUN: PR #%d is %s; would archive %s, remove watch, and clean up worktree.\n", w.PR, state, w.ConversationID)
				continue
			}
			archived := false
			if opts.Archive != nil {
				if err := opts.Archive(ctx, w.ConversationID); err != nil {
					if errors.Is(err, ErrArchiveSkipped) {
						fmt.Fprintf(stdout, "pr-watch: skipping archive for %s (%v).\n", w.ConversationID, err)
					} else {
						fmt.Fprintf(stderr, "warn: cannot archive %s: %v\n", w.ConversationID, err)
					}
				} else {
					archived = true
				}
			}
			cleanupFn(ctx, opts.RepoDir, w.Worktree, stderr)
			removedKeys[key] = w.ConversationID
			delete(updatedEntries, key)
			fmt.Fprintf(stdout, "pr-watch: PR #%d is %s; removed watch, cleaned up worktree, archived=%t.\n", w.PR, state, archived)
			continue
		}
		if prInfo.HasLabel(needsHumanLabel) {
			fmt.Fprintf(stdout, "pr-watch: PR #%d is labeled %s; skipping wakeup.\n", w.PR, needsHumanLabel)
			continue
		}

		icAll, err := gh.ListIssueComments(ctx, w.PR)
		if err != nil {
			if recordPRError(w.PR, "list issue comments", err) {
				break
			}
			continue
		}
		rvAll, err := gh.ListPullReviews(ctx, w.PR)
		if err != nil {
			if recordPRError(w.PR, "list reviews", err) {
				break
			}
			continue
		}
		rcAll, err := gh.ListPullReviewComments(ctx, w.PR)
		if err != nil {
			if recordPRError(w.PR, "list review comments", err) {
				break
			}
			continue
		}
		failedNames, err := gh.ListFailedChecks(ctx, prInfo.Head.SHA)
		if err != nil {
			if recordPRError(w.PR, "list failed checks", err) {
				break
			}
			continue
		}

		hasTrustedFeedback := false
		newICMax := w.LastIssueCommentID
		var newIC []Comment
		for _, c := range icAll {
			if c.ID > newICMax {
				newICMax = c.ID
			}
			isTrustedNonAgent := !strings.Contains(c.Body, agentMarker) &&
				isTrustedAuthor(c.User.Login, c.AuthorAssociation, allowedAuthors)
			if isTrustedNonAgent {
				hasTrustedFeedback = true
			}
			if c.ID > w.LastIssueCommentID && isTrustedNonAgent {
				newIC = append(newIC, c)
			}
		}

		prevPending := make(map[int64]struct{}, len(w.PendingReviewIDs))
		for _, id := range w.PendingReviewIDs {
			prevPending[id] = struct{}{}
		}
		var nextPending []int64
		newRVMax := w.LastReviewID
		var newRV []Review
		for _, r := range rvAll {
			// Track unsubmitted draft reviews separately instead of advancing newRVMax,
			// because GitHub preserves the review ID on submission even if higher review
			// IDs arrived while the draft was still PENDING.
			if strings.EqualFold(r.State, "PENDING") {
				nextPending = append(nextPending, r.ID)
				continue
			}
			_, wasPending := prevPending[r.ID]
			if r.ID > newRVMax {
				newRVMax = r.ID
			}
			isTrustedNonAgent := !strings.Contains(r.Body, agentMarker) &&
				isTrustedAuthor(r.User.Login, r.AuthorAssociation, allowedAuthors)
			if isTrustedNonAgent {
				hasTrustedFeedback = true
			}
			if (r.ID > w.LastReviewID || wasPending) &&
				isTrustedNonAgent &&
				!strings.EqualFold(r.State, "APPROVED") &&
				!strings.EqualFold(r.State, "DISMISSED") &&
				(strings.EqualFold(r.State, "CHANGES_REQUESTED") || strings.TrimSpace(r.Body) != "") {
				newRV = append(newRV, r)
			}
		}
		slices.Sort(nextPending)
		nextPending = slices.Compact(nextPending)

		newRCMax := w.LastReviewCommentID
		var newRC []Comment
		for _, c := range rcAll {
			if c.ID > newRCMax {
				newRCMax = c.ID
			}
			isTrustedNonAgent := !strings.Contains(c.Body, agentMarker) &&
				isTrustedAuthor(c.User.Login, c.AuthorAssociation, allowedAuthors)
			if isTrustedNonAgent {
				hasTrustedFeedback = true
			}
			if c.ID > w.LastReviewCommentID && isTrustedNonAgent {
				newRC = append(newRC, c)
			}
		}

		sortedFailed := append([]string(nil), failedNames...)
		sort.Strings(sortedFailed)
		failedKey := ""
		if len(sortedFailed) > 0 {
			failedKey = prInfo.Head.SHA + ":" + strings.Join(sortedFailed, ",")
		}
		newFailure := failedKey != "" && failedKey != w.LastFailedCheckKey

		// Defer merge-conflict-only wakeups on already-reviewed PRs (every
		// feedback/check wakeup already rebases onto origin/main in step 2).
		// Exception: wake once per head SHA for unreviewed conflicted PRs with
		// no feedback yet so pr-review-gate and pr-watch do not deadlock.
		headSHA := strings.TrimSpace(prInfo.Head.SHA)
		// Intentionally do not compare reviewEntry.HeadSHA to headSHA: once a PR
		// has completed a review (even in artifact mode with no GitHub comments),
		// conflict-only wakeups are deferred across head SHAs just like
		// hasTrustedFeedback in Poll 6.
		hasArtifactReview := reviewsByPR[strconv.Itoa(w.PR)].HasCompletedPriorReview()
		hasNoFeedbackYet := !hasTrustedFeedback &&
			!hasArtifactReview &&
			len(nextPending) == 0 &&
			len(w.PendingReviewIDs) == 0
		unreviewedConflict := prInfo.HasMergeConflicts() &&
			hasNoFeedbackYet &&
			headSHA != "" &&
			w.LastConflictKey != headSHA

		if len(newIC) == 0 && len(newRV) == 0 && len(newRC) == 0 && !newFailure && !unreviewedConflict {
			if newICMax != w.LastIssueCommentID ||
				newRVMax != w.LastReviewID ||
				!slices.Equal(nextPending, w.PendingReviewIDs) ||
				newRCMax != w.LastReviewCommentID ||
				failedKey != w.LastFailedCheckKey {
				w.LastIssueCommentID = newICMax
				w.LastReviewID = newRVMax
				w.PendingReviewIDs = nextPending
				w.LastReviewCommentID = newRCMax
				w.LastFailedCheckKey = failedKey
				recordUpdate(key, w)
			}
			if prInfo.HasMergeConflicts() {
				fmt.Fprintf(stdout, "pr-watch: PR #%d has merge conflicts; deferring rebase until next feedback/check event.\n", w.PR)
			} else {
				fmt.Fprintf(stdout, "pr-watch: PR #%d has no new feedback.\n", w.PR)
			}
			continue
		}

		if !quotaChecked {
			quotaChecked = true
			quotaRes, quotaErr = opts.CheckQuota(ctx)
			if quotaErr != nil {
				fmt.Fprintf(stderr, "error: %v\n", quotaErr)
				pollErrs = append(pollErrs, quotaErr)
			}
		}
		if quotaErr != nil {
			fmt.Fprintf(stdout, "pr-watch: quota check failed; deferring PR #%d wakeup.\n", w.PR)
			continue
		}
		if !quotaRes.OK {
			fmt.Fprintf(stdout, "pr-watch: quota below low-water mark (%s); deferring PR #%d wakeup.\n", quotaRes.Summary, w.PR)
			continue
		}

		summary := buildFeedbackSummary(newRV, newIC, newRC, newFailure, prInfo.Head.SHA, sortedFailed, prInfo.HasMergeConflicts())
		prURL := prInfo.HTMLURL
		if prURL == "" {
			prURL = fmt.Sprintf("PR #%d", w.PR)
		}
		prompt := buildWakeupPrompt(w.PR, prURL, w.Issue, summary, w.Worktree, workerSkill, verifyCmd, agentMarker, ghBin)

		if opts.DryRun {
			fmt.Fprintf(stdout, "DRY_RUN: would wake %s for PR #%d: %s\n", w.ConversationID, w.PR, summary)
			continue
		}

		if err := opts.SendMessage(ctx, w.ConversationID, prompt); err != nil {
			fmt.Fprintf(stderr, "error: agentapi send-message failed for PR #%d (%s): %v\n", w.PR, w.ConversationID, err)
			continue
		}

		w.LastIssueCommentID = newICMax
		w.LastReviewID = newRVMax
		w.PendingReviewIDs = nextPending
		w.LastReviewCommentID = newRCMax
		w.LastFailedCheckKey = failedKey
		if unreviewedConflict {
			w.LastConflictKey = headSHA
		}
		recordUpdate(key, w)
		fmt.Fprintf(stdout, "pr-watch: woke %s for PR #%d (%s); quota %s.\n", w.ConversationID, w.PR, summary, quotaRes.Summary)
	}

	return errors.Join(pollErrs...)
}

func buildFeedbackSummary(newRV []Review, newIC, newRC []Comment, newFailure bool, headSHA string, failedNames []string, hasConflicts bool) string {
	var parts []string
	if len(newRV) > 0 {
		stateSet := make(map[string]struct{})
		for _, r := range newRV {
			st := strings.TrimSpace(r.State)
			if st == "" {
				st = "REVIEW"
			}
			stateSet[st] = struct{}{}
		}
		states := make([]string, 0, len(stateSet))
		for st := range stateSet {
			states = append(states, st)
		}
		sort.Strings(states)
		parts = append(parts, fmt.Sprintf("%d review(s) (%s)", len(newRV), strings.Join(states, ", ")))
	}
	if len(newIC) > 0 {
		parts = append(parts, fmt.Sprintf("%d PR comment(s)", len(newIC)))
	}
	if len(newRC) > 0 {
		parts = append(parts, fmt.Sprintf("%d inline review comment(s)", len(newRC)))
	}
	if newFailure {
		shortSHA := headSHA
		if len(shortSHA) > 7 {
			shortSHA = shortSHA[:7]
		}
		parts = append(parts, fmt.Sprintf("failing checks on %s: %s", shortSHA, strings.Join(failedNames, ", ")))
	}
	if hasConflicts {
		parts = append(parts, "merge conflicts with base branch")
	}
	return strings.Join(parts, "; ")
}

func quoteShellArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Keep rebase-conflict instructions in sync with shared/issue-worker.md Section 5.
func buildWakeupPrompt(pr int, prURL string, issue int, summary, worktree, workerSkill, verifyCmd, agentMarker, ghBin string) string {
	var b strings.Builder
	qwt := quoteShellArg(worktree)
	gh := strings.TrimSpace(ghBin)
	if gh == "" {
		gh = DefaultGHBin
	}
	if issue > 0 {
		fmt.Fprintf(&b, "New feedback on PR #%d (%s, issue #%d): %s.\n\n", pr, prURL, issue, summary)
	} else {
		fmt.Fprintf(&b, "New feedback on PR #%d (%s): %s.\n\n", pr, prURL, summary)
	}
	if workerSkill != "" {
		fmt.Fprintf(&b, "Follow `issue-worker.md` Section 5 (Addressing PR Feedback) alongside `%s` overrides:\n", workerSkill)
	} else {
		b.WriteString("Follow `issue-worker.md` Section 5 (Addressing PR Feedback):\n")
	}
	fmt.Fprintf(&b, "1. Work inside the isolated worktree `%s` (recreate with `git worktree add` if missing).\n", worktree)
	fmt.Fprintf(&b, "2. Rebase onto `origin/main` using standalone commands (`git -C %s fetch origin main`, then `git -C %s rebase origin/main`). If conflicts occur, resolve them and continue with standalone commands staging only the resolved files: `git -C %s add -- <resolved-files>`, `git -C %s commit --no-edit`, and `git -C %s rebase --continue` (avoid `git add -A`, and never use `GIT_EDITOR=...`, `-c core.editor=...`, or shell-chaining with env-var prefixes). If conflict resolution leaves an empty commit, run `git -C %s rebase --skip`; if conflicts cannot be resolved cleanly, run `git -C %s rebase --abort`, post a blocker comment via `%s pr comment %d --body-file <path>`, and add the `needs-human-review` label via `%s issue edit %d --add-label \"needs-human-review\"`.\n", qwt, qwt, qwt, qwt, qwt, qwt, qwt, gh, pr, gh, pr)
	if verifyCmd != "" {
		fmt.Fprintf(&b, "3. Inspect the new comments/reviews and any failing checks, make targeted fixes, run `%s`, commit, and push with `git -C %s push --force-with-lease`.\n", verifyCmd, qwt)
	} else {
		fmt.Fprintf(&b, "3. Inspect the new comments/reviews and any failing checks, make targeted fixes, run the project's test suite, commit, and push with `git -C %s push --force-with-lease`.\n", qwt)
	}
	fmt.Fprintf(&b, "4. Write a concise summary reply ending with `%s` to a scratch file and post it on PR #%d via `%s pr comment %d --body-file <path>` (invoke `%s` directly as the first token with no `cd ... &&` or inline `--body`) so the watcher ignores it.", agentMarker, pr, gh, pr, gh)
	return b.String()
}
