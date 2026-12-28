package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	ReviewStatusLaunched                   = "launched"
	ReviewStatusCompleted                  = "completed"
	ReviewStatusDeferred                   = "deferred"
	ReviewWakeCommentReply                 = "comment-reply"
	ReviewProgressProgressing              = "progressing"
	ReviewProgressStalled                  = "stalled"
	ReviewProgressOscillating              = "oscillating"
	DefaultReviewLaunchCooldown            = 30 * time.Minute
	DefaultMaxReviewAttempts               = 2
	DefaultMaxArchiveAttempts              = 5
	DefaultMaxReReviewsPerTick             = 5
	DefaultBlackoutDeferDuration           = 1 * time.Hour
	MinBlackoutDeferDuration               = 15 * time.Minute
	MaxBlackoutDeferDuration               = 12 * time.Hour
	DefaultMaxConsecutiveBlackoutDeferrals = 12
)

var commitSHARE = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// ReviewsFile matches the persisted <stateDir>/pr-reviews.json schema.
type ReviewsFile struct {
	BlackoutUntil      string                  `json:"blackout_until,omitempty"`
	BlackoutDeferCount int                     `json:"blackout_defer_count,omitempty"`
	Reviews            map[string]*ReviewEntry `json:"reviews"`
}

// ReviewEntry tracks one PR's automated review attempts, completion state,
// conversation IDs, and pending archive retries.
type ReviewEntry struct {
	PR                   int      `json:"pr"`
	HeadSHA              string   `json:"head_sha"`
	ConversationID       string   `json:"conversation_id"`
	PriorConversationIDs []string `json:"prior_conversation_ids,omitempty"`
	Round                int      `json:"round"`
	Status               string   `json:"status,omitempty"`
	Progress             string   `json:"progress,omitempty"`
	ProgressReason       string   `json:"progress_reason,omitempty"`
	StartedAt            string   `json:"started_at,omitempty"`
	CompletedAt          string   `json:"completed_at,omitempty"`
	Attempts             int      `json:"attempts,omitempty"`
	LastCommentID        int64    `json:"last_comment_id,omitempty"`
	LastCommentAt        string   `json:"last_comment_at,omitempty"`
	PendingArchiveIDs    []string `json:"pending_archive_ids,omitempty"`
	ArchiveAttempts      int      `json:"archive_attempts,omitempty"`
	ClosedState          string   `json:"closed_state,omitempty"`
}

// IsCompleted reports whether this entry represents a completed review
// (legacy entries with an empty Status are treated as completed).
func (e *ReviewEntry) IsCompleted() bool {
	return e != nil && (e.Status == "" || e.Status == ReviewStatusCompleted)
}

// HasCompletedPriorReview reports whether at least one review round has
// completed for this PR. Round > 1 implies round 1 already completed even
// while the current round's Status is "launched" or "deferred" (matching
// prreview.go's lifecycle assumption).
func (e *ReviewEntry) HasCompletedPriorReview() bool {
	return e != nil && (e.IsCompleted() || e.Round > 1)
}

// AllConversationIDs returns deduplicated non-empty conversation IDs across
// PriorConversationIDs and ConversationID (in chronological order).
func (e *ReviewEntry) AllConversationIDs() []string {
	if e == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(e.PriorConversationIDs)+1)
	var ids []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, id := range e.PriorConversationIDs {
		add(id)
	}
	add(e.ConversationID)
	return ids
}

// LatestConversationID returns the most recent non-empty conversation ID for this PR,
// preferring ConversationID and falling back to the last entry in PriorConversationIDs.
func (e *ReviewEntry) LatestConversationID() string {
	if e == nil {
		return ""
	}
	if id := strings.TrimSpace(e.ConversationID); id != "" {
		return id
	}
	for i := len(e.PriorConversationIDs) - 1; i >= 0; i-- {
		if id := strings.TrimSpace(e.PriorConversationIDs[i]); id != "" {
			return id
		}
	}
	return ""
}

// LoadReviews reads reviewsPath. When the file is missing, it returns an empty
// ReviewsFile, exists=false, and a nil error.
func LoadReviews(reviewsPath string) (*ReviewsFile, bool, error) {
	var rf ReviewsFile
	exists, err := loadJSONState(reviewsPath, &rf)
	if rf.Reviews == nil {
		rf.Reviews = make(map[string]*ReviewEntry)
	}
	return &rf, exists, err
}

// SaveReviewsAtomic writes rf as indented JSON atomically via temp file + rename.
func SaveReviewsAtomic(reviewsPath string, rf *ReviewsFile) error {
	if rf == nil {
		rf = &ReviewsFile{}
	}
	if rf.Reviews == nil {
		rf.Reviews = make(map[string]*ReviewEntry)
	}
	return saveJSONStateAtomic(reviewsPath, ".pr-reviews.*", rf)
}

// WithReviewsLock holds an exclusive advisory flock on a sibling .pr-reviews.lock
// file for the duration of fn.
func WithReviewsLock(reviewsPath string, fn func() error) error {
	return withFileLock(filepath.Join(filepath.Dir(reviewsPath), ".pr-reviews.lock"), fn)
}

func collectPriorConversationIDs(existing *ReviewEntry, currentConvID string) []string {
	if existing == nil {
		return nil
	}
	var priors []string
	seen := make(map[string]struct{})
	if currentConvID != "" {
		seen[currentConvID] = struct{}{}
	}
	for _, id := range existing.AllConversationIDs() {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		priors = append(priors, id)
	}
	return priors
}

// RecordReviewLaunch records an in-flight review launch attempt atomically under lock
// so gate ticks enforce cooldown/attempt caps even in artifact mode or if registration fails.
// When the same headSHA was already completed concurrently, it leaves the completed entry
// intact and returns alreadyCompleted=true.
func RecordReviewLaunch(reviewsPath string, pr int, headSHA string, round int, now time.Time) (*ReviewEntry, bool, error) {
	return RecordReviewLaunchWithConversation(reviewsPath, pr, headSHA, round, "", now)
}

// RecordReviewLaunchWithConversation records an in-flight review launch attempt atomically
// under lock while preserving an active conversation ID when reusing an existing PR thread.
func RecordReviewLaunchWithConversation(reviewsPath string, pr int, headSHA string, round int, convID string, now time.Time) (*ReviewEntry, bool, error) {
	if pr <= 0 {
		return nil, false, fmt.Errorf("invalid pr number: %d", pr)
	}
	headSHA = strings.TrimSpace(headSHA)
	if headSHA == "" {
		return nil, false, errors.New("head-sha is required")
	}
	if round < 1 {
		return nil, false, fmt.Errorf("invalid review round: %d (must be >= 1)", round)
	}
	convID = strings.TrimSpace(convID)
	if convID != "" {
		if err := validateConversationID(convID); err != nil {
			return nil, false, err
		}
	}
	if now.IsZero() {
		now = time.Now()
	}

	var entry *ReviewEntry
	var alreadyCompleted bool
	err := WithReviewsLock(reviewsPath, func() error {
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			return err
		}
		key := strconv.Itoa(pr)
		existing := rf.Reviews[key]
		if existing != nil && existing.IsCompleted() && strings.EqualFold(strings.TrimSpace(existing.HeadSHA), headSHA) {
			cp := *existing
			entry = &cp
			alreadyCompleted = true
			return nil
		}
		attempts := 1
		if existing != nil &&
			(existing.Status == ReviewStatusLaunched || existing.Status == ReviewStatusDeferred) &&
			strings.EqualFold(strings.TrimSpace(existing.HeadSHA), headSHA) {
			attempts = existing.Attempts + 1
		}
		var lastCommentID int64
		var lastCommentAt string
		if existing != nil {
			lastCommentID = existing.LastCommentID
			lastCommentAt = existing.LastCommentAt
		}
		entry = &ReviewEntry{
			PR:                   pr,
			HeadSHA:              headSHA,
			ConversationID:       convID,
			PriorConversationIDs: collectPriorConversationIDs(existing, convID),
			Round:                round,
			Status:               ReviewStatusLaunched,
			StartedAt:            now.UTC().Format(time.RFC3339),
			Attempts:             attempts,
			LastCommentID:        lastCommentID,
			LastCommentAt:        lastCommentAt,
		}
		rf.Reviews[key] = entry
		return SaveReviewsAtomic(reviewsPath, rf)
	})
	if err != nil {
		return nil, false, err
	}
	return entry, alreadyCompleted, nil
}

// DeferReviewBlackout records a clamped global blackout_until cooldown and rolls back
// an in-flight launch attempt on pr (when pr > 0 and headSHA matches a valid SHA)
// so normal show-day blackouts never count toward MAX_REVIEW_ATTEMPTS.
// Consecutive deferrals are bounded by DefaultMaxConsecutiveBlackoutDeferrals.
func DeferReviewBlackout(reviewsPath string, pr int, headSHA string, until time.Time, now time.Time) (time.Time, bool, int, error) {
	if pr > 0 && !commitSHARE.MatchString(strings.TrimSpace(headSHA)) {
		return time.Time{}, false, 0, fmt.Errorf("invalid head-sha %q (required 7-40 hex chars when --pr > 0)", headSHA)
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowUTC := now.UTC()
	effective := until.UTC()
	if until.IsZero() || !effective.After(nowUTC) {
		effective = nowUTC.Add(DefaultBlackoutDeferDuration)
	}
	minUntil := nowUTC.Add(MinBlackoutDeferDuration)
	maxUntil := nowUTC.Add(MaxBlackoutDeferDuration)
	if effective.Before(minUntil) {
		effective = minUntil
	}
	if effective.After(maxUntil) {
		effective = maxUntil
	}

	var rolledBack bool
	var deferCount int
	err := WithReviewsLock(reviewsPath, func() error {
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			return err
		}
		if rf.BlackoutDeferCount >= DefaultMaxConsecutiveBlackoutDeferrals {
			deferCount = rf.BlackoutDeferCount
			return fmt.Errorf("consecutive blackout deferrals reached cap (%d); refusing further deferral", DefaultMaxConsecutiveBlackoutDeferrals)
		}
		rf.BlackoutDeferCount++
		deferCount = rf.BlackoutDeferCount
		rf.BlackoutUntil = effective.Format(time.RFC3339)
		if pr > 0 {
			key := strconv.Itoa(pr)
			trimmedSHA := strings.TrimSpace(headSHA)
			if existing := rf.Reviews[key]; existing != nil &&
				existing.Status == ReviewStatusLaunched &&
				strings.EqualFold(strings.TrimSpace(existing.HeadSHA), trimmedSHA) {
				if existing.Attempts > 0 {
					existing.Attempts--
				}
				existing.Status = ReviewStatusDeferred
				existing.StartedAt = ""
				rolledBack = true
			}
		}
		return SaveReviewsAtomic(reviewsPath, rf)
	})
	if err != nil {
		return time.Time{}, false, deferCount, err
	}
	return effective, rolledBack, deferCount, nil
}

// NormalizeReviewProgress validates and normalizes progress and progressReason.
// Empty progress defaults to "progressing". "stalled" and "oscillating" require a
// non-empty reason; "progressing" rejects a non-empty reason.
func NormalizeReviewProgress(progress, reason string) (string, string, error) {
	p := strings.ToLower(strings.TrimSpace(progress))
	if p == "" {
		p = ReviewProgressProgressing
	}
	r := strings.TrimSpace(reason)
	switch p {
	case ReviewProgressProgressing:
		if r != "" {
			return "", "", errors.New("progress-reason is not allowed when progress is progressing")
		}
		return p, "", nil
	case ReviewProgressStalled, ReviewProgressOscillating:
		if r == "" {
			return "", "", fmt.Errorf("progress-reason is required when progress is %s", p)
		}
		return p, r, nil
	default:
		return "", "", fmt.Errorf("invalid progress %q (expected progressing, stalled, or oscillating)", progress)
	}
}

// IsReviewStalled reports whether progress indicates a stalled or oscillating review loop.
func IsReviewStalled(progress string) bool {
	return progress == ReviewProgressStalled || progress == ReviewProgressOscillating
}

// RegisterReview records a completed PR review entry atomically under lock,
// preserving earlier conversation IDs in PriorConversationIDs so close/merge
// cleanup archives every review round for the PR. convID may be empty when the
// runtime did not inject CONVERSATION_ID/ANTIGRAVITY_CONVERSATION_ID.
func RegisterReview(reviewsPath string, pr int, headSHA string, round int, convID string) (*ReviewEntry, error) {
	return RegisterReviewWithProgress(reviewsPath, pr, headSHA, round, convID, ReviewProgressProgressing, "")
}

// RegisterReviewWithProgress records a completed PR review entry with a validated
// convergence assessment (progressing, stalled, or oscillating) and optional reason.
func RegisterReviewWithProgress(reviewsPath string, pr int, headSHA string, round int, convID, progress, progressReason string) (*ReviewEntry, error) {
	if pr <= 0 {
		return nil, fmt.Errorf("invalid pr number: %d", pr)
	}
	headSHA = strings.TrimSpace(headSHA)
	if headSHA == "" {
		return nil, errors.New("head-sha is required")
	}
	if round < 1 {
		return nil, fmt.Errorf("invalid review round: %d (must be >= 1)", round)
	}
	normProgress, normReason, err := NormalizeReviewProgress(progress, progressReason)
	if err != nil {
		return nil, err
	}
	convID = strings.TrimSpace(convID)

	var entry *ReviewEntry
	err = WithReviewsLock(reviewsPath, func() error {
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			return err
		}
		key := strconv.Itoa(pr)
		existing := rf.Reviews[key]
		var lastCommentID int64
		var lastCommentAt string
		if existing != nil {
			lastCommentID = existing.LastCommentID
			lastCommentAt = existing.LastCommentAt
		}
		entry = &ReviewEntry{
			PR:                   pr,
			HeadSHA:              headSHA,
			ConversationID:       convID,
			PriorConversationIDs: collectPriorConversationIDs(existing, convID),
			Round:                round,
			Status:               ReviewStatusCompleted,
			Progress:             normProgress,
			ProgressReason:       normReason,
			CompletedAt:          time.Now().UTC().Format(time.RFC3339),
			LastCommentID:        lastCommentID,
			LastCommentAt:        lastCommentAt,
		}
		rf.Reviews[key] = entry
		rf.BlackoutDeferCount = 0
		return SaveReviewsAtomic(reviewsPath, rf)
	})
	if err != nil {
		return nil, err
	}
	return entry, nil
}

// RecordCommentReplyWake atomically records the latest handled trusted reply comment ID
// and timestamp on a completed review entry for headSHA without modifying Status or Round.
// It returns alreadyHandled=true when the entry was concurrently updated or already
// recorded a comment ID >= commentID.
func RecordCommentReplyWake(reviewsPath string, pr int, headSHA string, commentID int64, commentAt string) (*ReviewEntry, bool, error) {
	entry, _, _, alreadyHandled, err := recordCommentReplyWakeWithPrev(reviewsPath, pr, headSHA, commentID, commentAt)
	return entry, alreadyHandled, err
}

func recordCommentReplyWakeWithPrev(reviewsPath string, pr int, headSHA string, commentID int64, commentAt string) (*ReviewEntry, int64, string, bool, error) {
	if pr <= 0 {
		return nil, 0, "", false, fmt.Errorf("invalid pr number: %d", pr)
	}
	headSHA = strings.TrimSpace(headSHA)
	if headSHA == "" {
		return nil, 0, "", false, errors.New("head-sha is required")
	}
	if commentID <= 0 {
		return nil, 0, "", false, fmt.Errorf("invalid comment id: %d", commentID)
	}
	commentAt = strings.TrimSpace(commentAt)

	var entry *ReviewEntry
	var prevID int64
	var prevAt string
	var alreadyHandled bool
	err := WithReviewsLock(reviewsPath, func() error {
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			return err
		}
		key := strconv.Itoa(pr)
		existing := rf.Reviews[key]
		if existing == nil || !existing.IsCompleted() || !strings.EqualFold(strings.TrimSpace(existing.HeadSHA), headSHA) {
			alreadyHandled = true
			return nil
		}
		if existing.LastCommentID >= commentID {
			cp := *existing
			entry = &cp
			alreadyHandled = true
			return nil
		}
		prevID = existing.LastCommentID
		prevAt = existing.LastCommentAt
		existing.LastCommentID = commentID
		if commentAt != "" {
			existing.LastCommentAt = commentAt
		}
		cp := *existing
		entry = &cp
		return SaveReviewsAtomic(reviewsPath, rf)
	})
	if err != nil {
		return nil, 0, "", false, err
	}
	return entry, prevID, prevAt, alreadyHandled, nil
}

// RollbackCommentReplyWake restores prevCommentID/prevCommentAt on a completed
// review entry when a comment-reply wakeup delivery fails transiently, only if
// the entry still matches headSHA and recordedCommentID.
func RollbackCommentReplyWake(reviewsPath string, pr int, headSHA string, recordedCommentID int64, prevCommentID int64, prevCommentAt string) error {
	if pr <= 0 {
		return fmt.Errorf("invalid pr number: %d", pr)
	}
	headSHA = strings.TrimSpace(headSHA)
	if headSHA == "" {
		return errors.New("head-sha is required")
	}
	if recordedCommentID <= 0 {
		return fmt.Errorf("invalid recorded comment id: %d", recordedCommentID)
	}
	return WithReviewsLock(reviewsPath, func() error {
		rf, _, err := LoadReviews(reviewsPath)
		if err != nil {
			return err
		}
		key := strconv.Itoa(pr)
		existing := rf.Reviews[key]
		if existing == nil || !existing.IsCompleted() || !strings.EqualFold(strings.TrimSpace(existing.HeadSHA), headSHA) {
			return nil
		}
		if existing.LastCommentID != recordedCommentID {
			return nil
		}
		existing.LastCommentID = prevCommentID
		existing.LastCommentAt = strings.TrimSpace(prevCommentAt)
		return SaveReviewsAtomic(reviewsPath, rf)
	})
}

// AttachReviewConversation records convID on an in-flight launched review entry
// when its ConversationID is still empty (e.g., during pr-review-claim) so
// fleet status/broadcast can reach active reviewers before pr-review-register runs.
func AttachReviewConversation(reviewsPath string, pr int, convID string) error {
	if pr <= 0 {
		return fmt.Errorf("invalid pr number: %d", pr)
	}
	convID = strings.TrimSpace(convID)
	if err := validateConversationID(convID); err != nil {
		return err
	}
	return WithReviewsLock(reviewsPath, func() error {
		rf, exists, err := LoadReviews(reviewsPath)
		if err != nil {
			return err
		}
		if !exists {
			return nil
		}
		key := strconv.Itoa(pr)
		entry := rf.Reviews[key]
		if entry == nil || entry.Status != ReviewStatusLaunched || strings.TrimSpace(entry.ConversationID) != "" {
			return nil
		}
		entry.ConversationID = convID
		return SaveReviewsAtomic(reviewsPath, rf)
	})
}

// ReviewWorktreeBaseDir returns the user-private directory holding detached PR review worktrees.
func ReviewWorktreeBaseDir(repoDir, stateDir string) (string, error) {
	dirName, err := NormalizeStateDirName(stateDir, DefaultStateDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(repoDir, dirName, "review-worktrees"), nil
}

// ReviewWorktreePath returns the isolated detached review worktree path for prNum.
func ReviewWorktreePath(repoDir, stateDir string, prNum int) (string, error) {
	baseDir, err := ReviewWorktreeBaseDir(repoDir, stateDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(baseDir, fmt.Sprintf("pr-%d", prNum)), nil
}

func verifyNonSymlinkOwnedDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink directory %q", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("expected directory at %q", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("directory %q is not owned by current user", path)
	}
	return nil
}

// ValidateReviewWorktreePath verifies that worktree equals
// <repoDir>/<stateDir>/review-worktrees/pr-<prNum> after symlink resolution and that
// neither the worktree nor its <stateDir>/review-worktrees parent dirs are symlinks.
func ValidateReviewWorktreePath(repoDir, stateDir string, prNum int, worktree string) (string, error) {
	repoDir = strings.TrimSpace(repoDir)
	if repoDir == "" {
		return "", errors.New("repo directory is required")
	}
	dirName, err := NormalizeStateDirName(stateDir, DefaultStateDir)
	if err != nil {
		return "", err
	}
	if prNum <= 0 {
		return "", fmt.Errorf("invalid pr number: %d", prNum)
	}
	wt := strings.TrimSpace(worktree)
	if wt == "" {
		return "", errors.New("review worktree path is required")
	}

	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		return "", err
	}
	if err := verifyNonSymlinkOwnedDir(filepath.Join(absRepo, dirName)); err != nil {
		return "", err
	}
	baseDir, err := ReviewWorktreeBaseDir(absRepo, dirName)
	if err != nil {
		return "", err
	}
	if err := verifyNonSymlinkOwnedDir(baseDir); err != nil {
		return "", err
	}
	if !filepath.IsAbs(wt) {
		wt = filepath.Join(absRepo, wt)
	}
	wt = filepath.Clean(wt)
	if info, err := os.Lstat(wt); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing symlink review worktree %q", wt)
	}

	expected, err := ReviewWorktreePath(absRepo, dirName, prNum)
	if err != nil {
		return "", err
	}
	resolvedExpected, err := resolvePathWithSymlinks(expected)
	if err != nil {
		return "", fmt.Errorf("resolve expected review worktree %q: %w", expected, err)
	}
	resolvedWT, err := resolvePathWithSymlinks(wt)
	if err != nil {
		return "", fmt.Errorf("resolve review worktree %q: %w", wt, err)
	}
	if resolvedWT != resolvedExpected {
		return "", fmt.Errorf("review worktree %q must equal %s", worktree, expected)
	}
	return wt, nil
}

func readGitDirPointer(dotGitPath, baseDir string) (string, error) {
	info, err := os.Lstat(dotGitPath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected regular .git file at %s", dotGitPath)
	}
	raw, err := os.ReadFile(dotGitPath)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", fmt.Errorf("unexpected .git file format in %s", dotGitPath)
	}
	target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if target == "" {
		return "", fmt.Errorf("empty gitdir pointer in %s", dotGitPath)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(baseDir, target)
	}
	return filepath.Clean(target), nil
}

func resolveRepoGitCommonDir(repoDir string) (string, error) {
	dotGit := filepath.Join(repoDir, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return "", err
	}
	gitDir := dotGit
	if !info.IsDir() {
		gitDir, err = readGitDirPointer(dotGit, repoDir)
		if err != nil {
			return "", err
		}
	}
	commonDir := gitDir
	if rawCommon, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		rel := strings.TrimSpace(string(rawCommon))
		if rel != "" {
			if !filepath.IsAbs(rel) {
				commonDir = filepath.Join(gitDir, rel)
			} else {
				commonDir = rel
			}
		}
	}
	return resolvePathWithSymlinks(commonDir)
}

func isLinkedReviewWorktree(repoDir, validWT string) bool {
	if err := verifyNonSymlinkOwnedDir(validWT); err != nil {
		return false
	}
	target, err := readGitDirPointer(filepath.Join(validWT, ".git"), validWT)
	if err != nil {
		return false
	}
	resolvedTarget, err := resolvePathWithSymlinks(target)
	if err != nil {
		return false
	}
	commonDir, err := resolveRepoGitCommonDir(repoDir)
	if err != nil {
		return false
	}
	worktreesRoot := filepath.Join(commonDir, "worktrees")
	rel, err := filepath.Rel(worktreesRoot, resolvedTarget)
	if err != nil || rel == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// CleanupReviewWorktree removes an isolated detached PR review worktree under
// <repoDir>/<stateDir>/review-worktrees/pr-<prNum> and prunes stale git worktree metadata.
// If `git worktree remove` fails, fallback deletion only runs when ownership and
// `.git` linkage back to repoDir's worktrees directory are verified.
func CleanupReviewWorktree(ctx context.Context, repoDir, stateDir string, prNum int, stderr io.Writer) {
	if stderr == nil {
		stderr = io.Discard
	}
	dirName, err := NormalizeStateDirName(stateDir, DefaultStateDir)
	if err != nil {
		fmt.Fprintf(stderr, "warn: invalid state dir %q: %v\n", stateDir, err)
		return
	}
	wt, err := ReviewWorktreePath(repoDir, dirName, prNum)
	if err != nil {
		fmt.Fprintf(stderr, "warn: invalid review worktree path: %v\n", err)
		return
	}
	validWT, err := ValidateReviewWorktreePath(repoDir, dirName, prNum, wt)
	if err != nil {
		fmt.Fprintf(stderr, "warn: refusing to remove review worktree %q: %v\n", wt, err)
	} else if info, statErr := os.Lstat(validWT); statErr == nil && info.IsDir() {
		rmCtx, rmCancel := context.WithTimeout(ctx, 30*time.Second)
		rmCmd := exec.CommandContext(rmCtx, "git", "-C", repoDir, "worktree", "remove", "--force", "--", validWT)
		out, rmErr := rmCmd.CombinedOutput()
		rmCancel()
		if rmErr != nil {
			if _, postErr := os.Lstat(validWT); postErr == nil {
				if isLinkedReviewWorktree(repoDir, validWT) {
					if removeErr := os.RemoveAll(validWT); removeErr != nil {
						fmt.Fprintf(stderr, "warn: cleanup review worktree %s failed (git: %s; rm: %v)\n", validWT, strings.TrimSpace(string(out)), removeErr)
					}
				} else {
					fmt.Fprintf(stderr, "warn: refusing fallback deletion of unlinked directory %s (git: %s)\n", validWT, strings.TrimSpace(string(out)))
				}
			}
		}
	}

	pruneCtx, pruneCancel := context.WithTimeout(ctx, 30*time.Second)
	defer pruneCancel()
	pruneCmd := exec.CommandContext(pruneCtx, "git", "-C", repoDir, "worktree", "prune")
	_ = pruneCmd.Run()
}

// CheckoutReviewWorktree fetches pull/<prNum>/head and checks out headSHA in a
// clean detached worktree under <repoDir>/<stateDir>/review-worktrees/pr-<prNum>.
func CheckoutReviewWorktree(ctx context.Context, repoDir, stateDir string, prNum int, headSHA string, stderr io.Writer) (string, error) {
	if prNum <= 0 {
		return "", fmt.Errorf("invalid pr number: %d", prNum)
	}
	dirName, err := NormalizeStateDirName(stateDir, DefaultStateDir)
	if err != nil {
		return "", err
	}
	headSHA = strings.TrimSpace(headSHA)
	if !commitSHARE.MatchString(headSHA) {
		return "", fmt.Errorf("invalid head-sha %q (expected 7-40 hex chars)", headSHA)
	}

	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		return "", err
	}
	statePath := filepath.Join(absRepo, dirName)
	if err := verifyNonSymlinkOwnedDir(statePath); err != nil {
		return "", err
	}
	baseDir, err := ReviewWorktreeBaseDir(absRepo, dirName)
	if err != nil {
		return "", err
	}
	if err := verifyNonSymlinkOwnedDir(baseDir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", fmt.Errorf("create review worktree dir %s: %w", baseDir, err)
	}
	if err := verifyNonSymlinkOwnedDir(baseDir); err != nil {
		return "", err
	}
	if err := os.Chmod(baseDir, 0o700); err != nil {
		return "", fmt.Errorf("chmod review worktree dir %s: %w", baseDir, err)
	}

	expectedWT, err := ReviewWorktreePath(absRepo, dirName, prNum)
	if err != nil {
		return "", err
	}
	wtPath, err := ValidateReviewWorktreePath(absRepo, dirName, prNum, expectedWT)
	if err != nil {
		return "", err
	}

	// Always clear any stale worktree left behind by an earlier interrupted run.
	CleanupReviewWorktree(ctx, absRepo, dirName, prNum, stderr)

	fetchCtx, fetchCancel := context.WithTimeout(ctx, 60*time.Second)
	defer fetchCancel()
	fetchRef := fmt.Sprintf("pull/%d/head", prNum)
	fetchCmd := exec.CommandContext(fetchCtx, "git", "-C", absRepo, "fetch", "--no-tags", "origin", fetchRef)
	if out, err := fetchCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git fetch origin %s: %w (%s)", fetchRef, err, strings.TrimSpace(string(out)))
	}

	addCtx, addCancel := context.WithTimeout(ctx, 30*time.Second)
	defer addCancel()
	addCmd := exec.CommandContext(addCtx, "git", "-C", absRepo, "worktree", "add", "--detach", "--", wtPath, headSHA)
	if out, err := addCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git worktree add %s: %w (%s)", wtPath, err, strings.TrimSpace(string(out)))
	}
	return wtPath, nil
}
