package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ReviewerMarker represents a parsed <!-- <prefix> head=<sha> round=<k> --> comment marker.
type ReviewerMarker struct {
	HeadSHA string
	Round   int
}

func reviewerMarkerRegexForPrefix(prefix string) *regexp.Regexp {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = DefaultReviewerMarkerPrefix
	}
	return regexp.MustCompile(`<!--\s*` + regexp.QuoteMeta(p) + `\s+head=([A-Za-z0-9._-]+)\s+round=(\d+)\s*-->`)
}

// FormatReviewerMarker emits a reviewer deduplication marker using prefix (or DefaultReviewerMarkerPrefix).
func FormatReviewerMarker(prefix, headSHA string, round int) string {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = DefaultReviewerMarkerPrefix
	}
	return fmt.Sprintf("<!-- %s head=%s round=%d -->", p, strings.TrimSpace(headSHA), round)
}

// ParseReviewerMarkers extracts all valid reviewer markers matching prefix (or DefaultReviewerMarkerPrefix) from body.
func ParseReviewerMarkers(prefix, body string) []ReviewerMarker {
	re := reviewerMarkerRegexForPrefix(prefix)
	matches := re.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	var markers []ReviewerMarker
	for _, m := range matches {
		round, err := strconv.Atoi(m[2])
		if err != nil || round <= 0 {
			continue
		}
		markers = append(markers, ReviewerMarker{
			HeadSHA: m[1],
			Round:   round,
		})
	}
	return markers
}

// PRReviewGitHubClient is the GitHub subset required by pr-review-gate.
type PRReviewGitHubClient interface {
	ListOpenPullRequests(ctx context.Context) ([]PullRequestInfo, error)
	GetPullRequest(ctx context.Context, prNum int) (*PullRequestInfo, error)
	ListPullReviews(ctx context.Context, prNum int) ([]Review, error)
	ListIssueComments(ctx context.Context, prNum int) ([]Comment, error)
	AddLabels(ctx context.Context, issueNum int, labels []string) error
}

// SelectedPR describes a pull request chosen for review on a gate tick.
type SelectedPR struct {
	Number                 int
	FormattedTitle         string
	HTMLURL                string
	HeadSHA                string
	Author                 string
	Round                  int
	MaxRounds              int
	Mode                   string
	ExistingConversationID string
	WakeReason             string
	ReplyCommentID         int64
	ReplyCommentAt         string
	ReplyCommentAuthor     string
	ReplyCommentCount      int
}

func formatReviewTargetSuffix(sel *SelectedPR) string {
	target := fmt.Sprintf(
		"\n\nGate-selected target: PR #%d (head=%s, author=%s, round=%d/%d, mode=%s",
		sel.Number, sel.HeadSHA, sel.Author, sel.Round, sel.MaxRounds, sel.Mode,
	)
	if sel.WakeReason != "" {
		target += ", wake=" + sel.WakeReason
	}
	if sel.ReplyCommentID > 0 {
		target += fmt.Sprintf(", comment_id=%d", sel.ReplyCommentID)
	}
	if sel.HTMLURL != "" {
		target += ", url=" + sel.HTMLURL
	}
	target += ")."
	return target
}

// InjectReviewLaunchArgs rewrites `agentapi new-conversation` into either:
//   - `agentapi send-message --as-user [--model=<m>] -- <convID> <prompt>` when sel.ExistingConversationID is set
//   - `agentapi new-conversation --title=Review PR #<N>[: <title>] ...` otherwise.
func InjectReviewLaunchArgs(args []string, sel *SelectedPR) []string {
	out := make([]string, len(args))
	copy(out, args)
	if sel == nil || sel.Number <= 0 || len(args) < 2 {
		return out
	}
	if filepath.Base(args[0]) != "agentapi" || args[1] != "new-conversation" {
		return out
	}

	if convID := strings.TrimSpace(sel.ExistingConversationID); convID != "" && validateConversationID(convID) == nil {
		model := ""
		sepIdx := -1
		for i := 2; i < len(args); i++ {
			if args[i] == "--" {
				sepIdx = i
				break
			}
			if strings.HasPrefix(args[i], "--model=") {
				model = strings.TrimSpace(strings.TrimPrefix(args[i], "--model="))
			} else if args[i] == "--model" && i+1 < len(args) && args[i+1] != "--" {
				model = strings.TrimSpace(args[i+1])
				i++
			}
		}

		basePrompt := ""
		if sepIdx >= 2 && sepIdx+1 < len(args) {
			basePrompt = args[sepIdx+1]
		}
		var reuseNote string
		if sel.WakeReason == ReviewWakeCommentReply {
			authorLabel := strings.TrimSpace(sel.ReplyCommentAuthor)
			if authorLabel == "" {
				authorLabel = sel.Author
			}
			count := sel.ReplyCommentCount
			if count < 1 {
				count = 1
			}
			reuseNote = fmt.Sprintf(
				"\nComment-reply wakeup in the existing PR conversation (no new commits pushed; do NOT increment the review round or re-run a full code review): %d new trusted top-level PR comment(s) posted (latest #%d by @%s) after your published review on %s. Inspect the new PR comments, update review-pr-%d.md in place if needed to reflect the reply, and transition the conversation lifecycle state out of waiting (💤) to the appropriate state (approval ✋ if a reply appears to resolve a prior REQUEST_CHANGES review without a new commit or if awaiting confirmation to publish/approve, clarify ❓ for open questions, clean 🟢 only after an APPROVE is actually submitted, or waiting 💤 only if still awaiting further author action) via lifecycle --state <state> --origin auto --archive-sweep as a standalone final tool call.",
				count, sel.ReplyCommentID, authorLabel, sel.HeadSHA, sel.Number,
			)
		} else {
			reuseNote = fmt.Sprintf(
				"\nRe-reviewing in the existing PR conversation: update the existing review-pr-%d.md artifact in place (bump Rev, verify prior findings against the new head, and move resolved items to the Audit Trail ledger).",
				sel.Number,
			)
		}
		fullPrompt := basePrompt + formatReviewTargetSuffix(sel) + reuseNote
		if basePrompt == "" {
			fullPrompt = strings.TrimLeft(fullPrompt, "\n")
		}

		result := []string{args[0], "send-message", "--as-user"}
		if model != "" {
			result = append(result, "--model="+model)
		}
		return append(result, "--", convID, fullPrompt)
	}

	titleArg := fmt.Sprintf("--title=Review PR #%d", sel.Number)
	if sel.FormattedTitle != "" {
		titleArg = fmt.Sprintf("--title=Review PR #%d: %s", sel.Number, sel.FormattedTitle)
	}

	result := make([]string, 0, len(args)+1)
	result = append(result, args[0], args[1], titleArg)
	result = append(result, args[2:]...)

	for i := 3; i < len(result); i++ {
		if result[i] == "--" {
			if i+1 < len(result) {
				result[i+1] += formatReviewTargetSuffix(sel)
			}
			break
		}
	}
	return result
}

func isTrustedRepoActor(login, association, repoOwner string, allowed map[string]struct{}) bool {
	trimmed := strings.TrimSpace(login)
	if trimmed == "" {
		return false
	}
	if repoOwner != "" && strings.EqualFold(trimmed, strings.TrimSpace(repoOwner)) {
		return true
	}
	return isTrustedAuthor(trimmed, association, allowed)
}

func sortPRsOldestFirst(prs []PullRequestInfo) {
	sort.Slice(prs, func(i, j int) bool {
		ti, erri := time.Parse(time.RFC3339, strings.TrimSpace(prs[i].CreatedAt))
		tj, errj := time.Parse(time.RFC3339, strings.TrimSpace(prs[j].CreatedAt))
		if erri == nil && errj == nil && !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return prs[i].Number < prs[j].Number
	})
}

// PRReviewGateOptions configures RunPRReviewGate execution.
type PRReviewGateOptions struct {
	ReviewsPath          string
	RepoDir              string
	StateDir             string
	RepoOwner            string
	AllowedAuthors       []string
	Labels               LabelsConfig
	AgentMarker          string
	ReviewerMarkerPrefix string
	ReviewerLogin        string
	MaxRounds            int
	MaxPendingReviews    int
	Mode                 string
	DryRun               bool
	LaunchCooldown       time.Duration
	MaxLaunchAttempts    int
	MaxArchiveAttempts   int
	MaxReReviewsPerTick  int
	Now                  func() time.Time
	GitHubFactory        func(context.Context) (PRReviewGitHubClient, error)
	CheckQuota           func(context.Context) (*QuotaResult, error)
	Archive              func(ctx context.Context, convID string) error
	ArchiveSweep         func(ctx context.Context) (*ArchiveSweepResult, error)
	InspectConversation  func(ctx context.Context, convID string) (*ConversationInfo, error)
	CleanupWT            func(ctx context.Context, repoDir string, prNum int, stderr io.Writer)
	CmdArgs              []string
	Stdout               io.Writer
	Stderr               io.Writer
}

// CountPendingHumanReviews counts open non-draft PRs waiting on human action:
// either labeled needsHumanLabel or having a completed review entry matching
// the PR's current head SHA (without double-counting).
func CountPendingHumanReviews(openPRs []PullRequestInfo, rf *ReviewsFile, needsHumanLabel string) int {
	label := strings.TrimSpace(needsHumanLabel)
	if label == "" {
		label = DefaultLabelNeedsHumanReview
	}
	count := 0
	for _, pr := range openPRs {
		if pr.Draft {
			continue
		}
		if pr.HasLabel(label) {
			count++
			continue
		}
		if rf == nil {
			continue
		}
		headSHA := strings.TrimSpace(pr.Head.SHA)
		if headSHA == "" {
			continue
		}
		entry := rf.Reviews[strconv.Itoa(pr.Number)]
		if entry != nil && entry.IsCompleted() && strings.EqualFold(strings.TrimSpace(entry.HeadSHA), headSHA) {
			count++
		}
	}
	return count
}

type reviewEntryIdentity struct {
	ConversationID string
	HeadSHA        string
	Round          int
	Status         string
}

func entryIdentity(e *ReviewEntry) reviewEntryIdentity {
	if e == nil {
		return reviewEntryIdentity{}
	}
	return reviewEntryIdentity{
		ConversationID: e.ConversationID,
		HeadSHA:        e.HeadSHA,
		Round:          e.Round,
		Status:         e.Status,
	}
}

type archiveUpdate struct {
	expected reviewEntryIdentity
	entry    *ReviewEntry
}

type prReviewGateState struct {
	opts                 PRReviewGateOptions
	gh                   PRReviewGitHubClient
	allowedAuthors       map[string]struct{}
	labels               LabelsConfig
	agentMarker          string
	reviewerMarkerPrefix string
	reviewerLogin        string
	maxRounds            int
	mode                 string
	launchCooldown       time.Duration
	maxLaunchAttempts    int
	maxArchiveAttempts   int
	maxReReviewsPerTick  int
	now                  time.Time
	cleanupFn            func(ctx context.Context, repoDir string, prNum int, stderr io.Writer)
	stdout               io.Writer
	stderr               io.Writer
	removedKeys          map[string]reviewEntryIdentity
	archiveUpdates       map[string]archiveUpdate
}

func (s *prReviewGateState) handleError(pr int, action string, err error) bool {
	if IsGlobalGitHubAuthError(err) {
		fmt.Fprintf(s.stderr, "error: %s for PR #%d: %v\n", action, pr, err)
		return true
	}
	fmt.Fprintf(s.stderr, "warn: %s for PR #%d: %v\n", action, pr, err)
	return false
}

func (s *prReviewGateState) flush(rfPath string) error {
	if s.opts.DryRun || (len(s.removedKeys) == 0 && len(s.archiveUpdates) == 0) {
		return nil
	}
	return WithReviewsLock(rfPath, func() error {
		cur, _, err := LoadReviews(rfPath)
		if err != nil {
			return err
		}
		for k, expected := range s.removedKeys {
			if curEntry, ok := cur.Reviews[k]; ok && curEntry != nil && entryIdentity(curEntry) == expected {
				delete(cur.Reviews, k)
			}
		}
		for k, upd := range s.archiveUpdates {
			curEntry, ok := cur.Reviews[k]
			if !ok || curEntry == nil || entryIdentity(curEntry) != upd.expected {
				continue
			}
			curEntry.ClosedState = upd.entry.ClosedState
			curEntry.PendingArchiveIDs = upd.entry.PendingArchiveIDs
			curEntry.ArchiveAttempts = upd.entry.ArchiveAttempts
		}
		return SaveReviewsAtomic(rfPath, cur)
	})
}

func (s *prReviewGateState) archiveClosedReviews(ctx context.Context, rf *ReviewsFile, openByNum map[int]PullRequestInfo) error {
	for _, key := range sortedNumericKeys(rf.Reviews) {
		entry := rf.Reviews[key]
		if entry == nil {
			continue
		}
		if _, stillOpen := openByNum[entry.PR]; stillOpen {
			continue
		}

		state := strings.TrimSpace(entry.ClosedState)
		pendingIDs := entry.PendingArchiveIDs
		alreadyClosed := state != "" && len(pendingIDs) > 0
		if !alreadyClosed {
			prInfo, err := s.gh.GetPullRequest(ctx, entry.PR)
			if err != nil {
				if IsGitHubNotFoundError(err) {
					state = "NOT_FOUND"
				} else {
					if s.handleError(entry.PR, "fetch tracked PR", err) {
						return fmt.Errorf("fetch tracked PR #%d: %w", entry.PR, err)
					}
					continue
				}
			} else {
				state = prInfo.NormalizedState()
				if state != "MERGED" && state != "CLOSED" {
					continue
				}
			}
			pendingIDs = entry.AllConversationIDs()
		}

		if s.opts.DryRun {
			fmt.Fprintf(s.stdout, "DRY_RUN: tracked PR #%d is %s; would archive %v, clean up review worktree, and remove state.\n", entry.PR, state, pendingIDs)
			continue
		}

		var failedIDs []string
		archivedCount := 0
		if s.opts.Archive != nil {
			for _, convID := range pendingIDs {
				if err := s.opts.Archive(ctx, convID); err != nil {
					if errors.Is(err, ErrArchiveSkipped) {
						fmt.Fprintf(s.stdout, "pr-review-gate: skipping archive for review conversation %s for PR #%d (%v).\n", convID, entry.PR, err)
						continue
					}
					fmt.Fprintf(s.stderr, "warn: cannot archive review conversation %s for PR #%d: %v\n", convID, entry.PR, err)
					failedIDs = append(failedIDs, convID)
				} else {
					archivedCount++
				}
			}
		}

		worktreeCleaned := false
		if !alreadyClosed {
			s.cleanupFn(ctx, s.opts.RepoDir, entry.PR, s.stderr)
			worktreeCleaned = true
		}

		expectedID := entryIdentity(entry)
		if len(failedIDs) > 0 {
			nextAttempts := entry.ArchiveAttempts + 1
			if nextAttempts < s.maxArchiveAttempts {
				cp := *entry
				cp.ClosedState = state
				cp.PendingArchiveIDs = failedIDs
				cp.ArchiveAttempts = nextAttempts
				s.archiveUpdates[key] = archiveUpdate{expected: expectedID, entry: &cp}
				fmt.Fprintf(s.stdout, "pr-review-gate: tracked PR #%d is %s; retained %d pending archive ID(s) (attempt %d/%d, worktree_cleaned=%t).\n", entry.PR, state, len(failedIDs), nextAttempts, s.maxArchiveAttempts, worktreeCleaned)
				continue
			}
			fmt.Fprintf(s.stderr, "warn: dropping %d unarchived conversation ID(s) for PR #%d after %d attempts: %v\n", len(failedIDs), entry.PR, nextAttempts, failedIDs)
		}

		s.removedKeys[key] = expectedID
		fmt.Fprintf(s.stdout, "pr-review-gate: tracked PR #%d is %s; removed state, worktree_cleaned=%t, archived=%d.\n", entry.PR, state, worktreeCleaned, archivedCount)
	}
	return nil
}

type prMarkerStatus struct {
	alreadyReviewed bool
	completedRounds int
	hasPendingDraft bool
	skip            bool
	authErr         error
}

func (s *prReviewGateState) inspectPRReviewMarkers(ctx context.Context, pr PullRequestInfo, headSHA string, entry *ReviewEntry) prMarkerStatus {
	st := prMarkerStatus{}
	if entry != nil {
		if entry.IsCompleted() {
			if entry.Round > st.completedRounds {
				st.completedRounds = entry.Round
			}
			if strings.EqualFold(strings.TrimSpace(entry.HeadSHA), headSHA) {
				st.alreadyReviewed = true
			}
		} else if entry.Round > 1 && entry.Round-1 > st.completedRounds {
			st.completedRounds = entry.Round - 1
		}
	}

	if st.alreadyReviewed {
		return st
	}

	reviews, err := s.gh.ListPullReviews(ctx, pr.Number)
	if err != nil {
		if s.handleError(pr.Number, "list reviews", err) {
			st.authErr = fmt.Errorf("list reviews for PR #%d: %w", pr.Number, err)
		}
		st.skip = true
		return st
	}
	comments, err := s.gh.ListIssueComments(ctx, pr.Number)
	if err != nil {
		if s.handleError(pr.Number, "list issue comments", err) {
			st.authErr = fmt.Errorf("list issue comments for PR #%d: %w", pr.Number, err)
		}
		st.skip = true
		return st
	}

	inspect := func(login, assoc, body string) {
		if !isTrustedRepoActor(login, assoc, s.opts.RepoOwner, s.allowedAuthors) {
			return
		}
		for _, m := range ParseReviewerMarkers(s.reviewerMarkerPrefix, body) {
			if m.Round > st.completedRounds {
				st.completedRounds = m.Round
			}
			if strings.EqualFold(m.HeadSHA, headSHA) {
				st.alreadyReviewed = true
			}
		}
	}
	for _, r := range reviews {
		if s.mode == "draft" &&
			strings.EqualFold(r.State, "PENDING") &&
			isTrustedRepoActor(r.User.Login, r.AuthorAssociation, s.opts.RepoOwner, s.allowedAuthors) {
			st.hasPendingDraft = true
		}
		inspect(r.User.Login, r.AuthorAssociation, r.Body)
	}
	for _, c := range comments {
		inspect(c.User.Login, c.AuthorAssociation, c.Body)
	}
	return st
}

func (s *prReviewGateState) inspectReviewerConversation(ctx context.Context, prNum int, convID string, allowFreshFallback, skipCleanDone bool, reasonSuffix string) (string, bool) {
	if convID == "" || s.opts.InspectConversation == nil {
		return convID, true
	}
	info, err := s.opts.InspectConversation(ctx, convID)
	if err == nil && info != nil {
		runState := strings.ToUpper(strings.TrimSpace(info.State.RunState))
		if runState == "RUN_STATE_RUNNING" || runState == "RUN_STATE_CANCELLING" {
			fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d reviewer conversation %s is %s; skipping%s.\n", prNum, convID, runState, reasonSuffix)
			return "", false
		}
		if info.Annotations.Archived {
			if allowFreshFallback {
				fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d tracked reviewer conversation %s is archived; starting a fresh conversation.\n", prNum, convID)
				return "", true
			}
			fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d tracked reviewer conversation %s is archived; skipping%s.\n", prNum, convID, reasonSuffix)
			return "", false
		}
		switch ExtractLeadingLifecycleState(info.Annotations.Title) {
		case "clarify":
			fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d reviewer conversation %s is awaiting clarification (❓); skipping%s.\n", prNum, convID, reasonSuffix)
			return "", false
		case "clean", "done":
			if skipCleanDone {
				fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d reviewer conversation %s is already clean/done; skipping%s.\n", prNum, convID, reasonSuffix)
				return "", false
			}
		}
		return convID, true
	}
	if err != nil {
		if IsConversationNotFoundError(err) {
			if allowFreshFallback {
				fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d tracked reviewer conversation %s not found; starting a fresh conversation.\n", prNum, convID)
				return "", true
			}
			fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d tracked reviewer conversation %s not found; skipping%s.\n", prNum, convID, reasonSuffix)
			return "", false
		}
		fmt.Fprintf(s.stderr, "warn: inspect reviewer conversation %s for PR #%d%s: %v (reusing via send-message)\n", convID, prNum, reasonSuffix, err)
	}
	return convID, true
}

func (s *prReviewGateState) labelNeedsHuman(ctx context.Context, prNum int, reason string) error {
	if s.opts.DryRun {
		fmt.Fprintf(s.stdout, "DRY_RUN: PR #%d %s; would add %s label.\n", prNum, reason, s.labels.NeedsHumanReview)
		return nil
	}
	if err := s.gh.AddLabels(ctx, prNum, []string{s.labels.NeedsHumanReview}); err != nil {
		if s.handleError(prNum, "add "+s.labels.NeedsHumanReview+" label", err) {
			return fmt.Errorf("add %s label for PR #%d: %w", s.labels.NeedsHumanReview, prNum, err)
		}
		return nil
	}
	fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d %s; added %s label.\n", prNum, reason, s.labels.NeedsHumanReview)
	return nil
}

func (s *prReviewGateState) selectEligiblePRs(ctx context.Context, rf *ReviewsFile, openPRs []PullRequestInfo, skipRound1 bool, batch bool) ([]*SelectedPR, bool, error) {
	candidates := make([]PullRequestInfo, len(openPRs))
	copy(candidates, openPRs)
	sortPRsOldestFirst(candidates)

	var reReviews []*SelectedPR
	var round1 *SelectedPR
	deferredRound1 := false
	for _, pr := range candidates {
		if pr.Draft {
			continue
		}
		if !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, s.opts.RepoOwner, s.allowedAuthors) {
			continue
		}
		if pr.HasLabel(s.labels.ReviewInProgress) || pr.HasLabel(s.labels.NeedsHumanReview) {
			continue
		}

		headSHA := strings.TrimSpace(pr.Head.SHA)
		if headSHA == "" {
			continue
		}

		entry := rf.Reviews[strconv.Itoa(pr.Number)]
		ms := s.inspectPRReviewMarkers(ctx, pr, headSHA, entry)
		if ms.authErr != nil {
			return nil, deferredRound1, ms.authErr
		}
		if ms.skip {
			continue
		}
		if ms.alreadyReviewed {
			if !batch || len(reReviews) < s.maxReReviewsPerTick {
				replySel, err := s.findCommentReplyWake(ctx, pr, headSHA, entry)
				if err != nil {
					return nil, deferredRound1, err
				}
				if replySel != nil {
					if !batch {
						return []*SelectedPR{replySel}, deferredRound1, nil
					}
					reReviews = append(reReviews, replySel)
				}
			}
			continue
		}
		if ms.hasPendingDraft {
			fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d has an unsubmitted PENDING draft review; deferring until submitted or dismissed.\n", pr.Number)
			continue
		}

		round := ms.completedRounds + 1
		isLaunchedSameSHA := entry != nil && entry.Status == ReviewStatusLaunched && strings.EqualFold(strings.TrimSpace(entry.HeadSHA), headSHA)
		if isLaunchedSameSHA {
			if startedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(entry.StartedAt)); err == nil {
				if s.now.Sub(startedAt) < s.launchCooldown {
					fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d review launch still in cooldown (%s elapsed < %s); skipping.\n", pr.Number, s.now.Sub(startedAt).Round(time.Second), s.launchCooldown)
					continue
				}
			}
			round = entry.Round
			if round < 1 {
				round = ms.completedRounds + 1
			}
		} else if ms.completedRounds >= s.maxRounds {
			reason := fmt.Sprintf("reached max review rounds (%d/%d)", ms.completedRounds, s.maxRounds)
			if err := s.labelNeedsHuman(ctx, pr.Number, reason); err != nil {
				return nil, deferredRound1, err
			}
			continue
		}

		// Optional MaxPendingReviews only gates initial (round 1) reviews so
		// round > 1 re-reviews can always drain in-flight PRs.
		if round <= 1 {
			if skipRound1 {
				deferredRound1 = true
				continue
			}
			// Per-tick throttling caps only round 1 reviews (at most 1 per tick).
			if batch && round1 != nil {
				continue
			}
		} else if batch && len(reReviews) >= s.maxReReviewsPerTick {
			fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d deferred (reached max re-reviews per tick %d/%d).\n", pr.Number, len(reReviews), s.maxReReviewsPerTick)
			continue
		}

		existingConvID := ""
		if cand := entry.LatestConversationID(); cand != "" && validateConversationID(cand) == nil {
			existingConvID = cand
		}
		var convOK bool
		existingConvID, convOK = s.inspectReviewerConversation(ctx, pr.Number, existingConvID, true, false, "")
		if !convOK {
			continue
		}

		// ListOpenPullRequests omits mergeable/mergeable_state, so check the
		// individual PR before dispatching review quota onto a conflicted branch.
		// Checked after InspectConversation so active/clarify conversations are
		// skipped first, and intentionally left label-free: pr-watch wakes
		// unreviewed conflicted PRs once per head SHA and otherwise waits for
		// real feedback/CI failures before rebasing.
		if detail, err := s.gh.GetPullRequest(ctx, pr.Number); err != nil {
			if s.handleError(pr.Number, "fetch PR mergeability", err) {
				return nil, deferredRound1, fmt.Errorf("fetch PR #%d mergeability: %w", pr.Number, err)
			}
		} else if detail != nil && detail.HasMergeConflicts() {
			fmt.Fprintf(s.stdout, "pr-review-gate: PR #%d has merge conflicts (mergeable_state=%q); skipping until rebased.\n", pr.Number, detail.MergeableState)
			continue
		}

		if isLaunchedSameSHA && entry.Attempts >= s.maxLaunchAttempts {
			reason := fmt.Sprintf("reached max launch attempts (%d/%d) on %s", entry.Attempts, s.maxLaunchAttempts, headSHA)
			if err := s.labelNeedsHuman(ctx, pr.Number, reason); err != nil {
				return nil, deferredRound1, err
			}
			continue
		}

		sel := &SelectedPR{
			Number:                 pr.Number,
			FormattedTitle:         FormatIssueTitle(pr.Title),
			HTMLURL:                pr.HTMLURL,
			HeadSHA:                headSHA,
			Author:                 pr.User.Login,
			Round:                  round,
			MaxRounds:              s.maxRounds,
			Mode:                   s.mode,
			ExistingConversationID: existingConvID,
		}
		if !batch {
			return []*SelectedPR{sel}, deferredRound1, nil
		}
		if round <= 1 {
			round1 = sel
		} else {
			reReviews = append(reReviews, sel)
		}
	}
	if round1 != nil {
		reReviews = append(reReviews, round1)
	}
	return reReviews, deferredRound1, nil
}

// ReviewLaunchPlan represents a prepared reviewer launch command paired with
// an optional rollback callback invoked if command delivery fails transiently.
type ReviewLaunchPlan struct {
	Args     []string
	Rollback func() error
}

func extractLaunchArgs(plans []ReviewLaunchPlan) [][]string {
	if len(plans) == 0 {
		return nil
	}
	launches := make([][]string, len(plans))
	for i, p := range plans {
		launches[i] = p.Args
	}
	return launches
}

// RunPRReviewGate archives conversations and cleans up worktrees for closed/merged
// tracked PRs, selects at most one eligible open PR, enforces launch cooldowns,
// attempt/round caps, and live Gemini quota, records the launch attempt before
// spawning, and returns launch args if a reviewer conversation should start.
//
// Retained for single-launch compatibility; production callers use RunPRReviewGateBatchPlan.
func RunPRReviewGate(ctx context.Context, opts PRReviewGateOptions) (launchArgs []string, shouldLaunch bool, retErr error) {
	plans, err := runPRReviewGate(ctx, opts, false)
	if len(plans) > 0 {
		return plans[0].Args, true, err
	}
	return nil, false, err
}

// RunPRReviewGateBatch behaves like RunPRReviewGate except that per-tick throttling
// applies primarily to round 1 reviews: it selects up to MaxReReviewsPerTick
// (default DefaultMaxReReviewsPerTick) eligible round > 1 re-reviews (oldest first)
// plus at most one eligible round 1 review (appended last).
func RunPRReviewGateBatch(ctx context.Context, opts PRReviewGateOptions) ([][]string, error) {
	plans, err := runPRReviewGate(ctx, opts, true)
	return extractLaunchArgs(plans), err
}

// RunPRReviewGateBatchPlan behaves like RunPRReviewGateBatch and also returns
// rollback hooks for launches (such as comment-reply wakeups) so callers can
// restore state when delivery fails transiently.
func RunPRReviewGateBatchPlan(ctx context.Context, opts PRReviewGateOptions) ([]ReviewLaunchPlan, error) {
	return runPRReviewGate(ctx, opts, true)
}

func runPRReviewGate(ctx context.Context, opts PRReviewGateOptions, batch bool) ([]ReviewLaunchPlan, error) {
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
		return nil, err
	}

	if opts.DryRun {
		return runPRReviewGateUnlocked(ctx, opts, stateDir, batch, stdout, stderr)
	}

	lockDir := ""
	if reviewsPath := strings.TrimSpace(opts.ReviewsPath); reviewsPath != "" {
		lockDir = filepath.Dir(reviewsPath)
	} else if repoDir := strings.TrimSpace(opts.RepoDir); repoDir != "" {
		lockDir = filepath.Join(repoDir, stateDir)
	}
	if lockDir == "" {
		return runPRReviewGateUnlocked(ctx, opts, stateDir, batch, stdout, stderr)
	}

	var launches []ReviewLaunchPlan
	err = WithRoleRunLock(lockDir, RolePRReviewer, func() error {
		var runErr error
		launches, runErr = runPRReviewGateUnlocked(ctx, opts, stateDir, batch, stdout, stderr)
		return runErr
	})
	if errors.Is(err, ErrLockBusy) {
		fmt.Fprintln(stdout, "pr-review-gate: another run is already in progress; skipping.")
		return nil, nil
	}
	return launches, err
}

func runPRReviewGateUnlocked(ctx context.Context, opts PRReviewGateOptions, stateDir string, batch bool, stdout, stderr io.Writer) (launches []ReviewLaunchPlan, retErr error) {
	maxRounds := opts.MaxRounds
	if maxRounds <= 0 {
		maxRounds = DefaultMaxReviewRounds
	}
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = DefaultReviewMode
	}
	launchCooldown := opts.LaunchCooldown
	if launchCooldown <= 0 {
		launchCooldown = DefaultReviewLaunchCooldown
	}
	maxLaunchAttempts := opts.MaxLaunchAttempts
	if maxLaunchAttempts <= 0 {
		maxLaunchAttempts = DefaultMaxReviewAttempts
	}
	maxReReviews := opts.MaxReReviewsPerTick
	if maxReReviews <= 0 {
		maxReReviews = DefaultMaxReReviewsPerTick
	}
	maxArchiveAttempts := opts.MaxArchiveAttempts
	if maxArchiveAttempts <= 0 {
		maxArchiveAttempts = DefaultMaxArchiveAttempts
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	labels := opts.Labels.WithDefaults()
	agentMarker := strings.TrimSpace(opts.AgentMarker)
	if agentMarker == "" {
		agentMarker = DefaultAgentMarker
	}
	markerPrefix := strings.TrimSpace(opts.ReviewerMarkerPrefix)
	if markerPrefix == "" {
		markerPrefix = DefaultReviewerMarkerPrefix
	}
	cleanupFn := opts.CleanupWT
	if cleanupFn == nil {
		cleanupFn = func(ctx context.Context, repoDir string, prNum int, stderr io.Writer) {
			CleanupReviewWorktree(ctx, repoDir, stateDir, prNum, stderr)
		}
	}

	rf, _, err := LoadReviews(opts.ReviewsPath)
	if err != nil {
		return nil, err
	}

	gh, err := opts.GitHubFactory(ctx)
	if err != nil {
		return nil, err
	}

	openPRs, err := gh.ListOpenPullRequests(ctx)
	if err != nil {
		return nil, err
	}
	openByNum := make(map[int]PullRequestInfo, len(openPRs))
	for _, pr := range openPRs {
		openByNum[pr.Number] = pr
	}

	st := &prReviewGateState{
		opts:                 opts,
		gh:                   gh,
		allowedAuthors:       buildAllowedAuthorSet(opts.AllowedAuthors),
		labels:               labels,
		agentMarker:          agentMarker,
		reviewerMarkerPrefix: markerPrefix,
		reviewerLogin:        strings.TrimSpace(opts.ReviewerLogin),
		maxRounds:            maxRounds,
		mode:                 mode,
		launchCooldown:       launchCooldown,
		maxLaunchAttempts:    maxLaunchAttempts,
		maxArchiveAttempts:   maxArchiveAttempts,
		maxReReviewsPerTick:  maxReReviews,
		now:                  nowFn(),
		cleanupFn:            cleanupFn,
		stdout:               stdout,
		stderr:               stderr,
		removedKeys:          make(map[string]reviewEntryIdentity),
		archiveUpdates:       make(map[string]archiveUpdate),
	}
	defer func() {
		if err := st.flush(opts.ReviewsPath); err != nil {
			fmt.Fprintf(stderr, "error: save reviews %s: %v\n", opts.ReviewsPath, err)
			retErr = errors.Join(retErr, fmt.Errorf("save reviews: %w", err))
		}
	}()

	if err := st.archiveClosedReviews(ctx, rf, openByNum); err != nil {
		return nil, err
	}
	if opts.ArchiveSweep != nil {
		sweepRes, sweepErr := opts.ArchiveSweep(ctx)
		if sweepErr != nil {
			fmt.Fprintf(stderr, "warn: pr-review-gate: archive sweep failed: %v\n", sweepErr)
		}
		if sweepRes != nil {
			for _, msg := range sweepRes.Errors {
				fmt.Fprintf(stderr, "warn: pr-review-gate: archive sweep: %s\n", msg)
			}
			if len(sweepRes.Swept) > 0 {
				if opts.DryRun {
					fmt.Fprintf(stdout, "DRY_RUN: archive sweep would archive %d finished auto conversation(s): %s\n", len(sweepRes.Swept), strings.Join(sweepRes.Swept, ", "))
				} else {
					fmt.Fprintf(stdout, "pr-review-gate: archive sweep archived %d finished auto conversation(s).\n", len(sweepRes.Swept))
				}
			}
		}
	}

	if untilStr := strings.TrimSpace(rf.BlackoutUntil); untilStr != "" {
		if until, parseErr := time.Parse(time.RFC3339, untilStr); parseErr == nil && st.now.Before(until) {
			fmt.Fprintf(stdout, "pr-review-gate: show-day blackout active until %s; skipping.\n", until.UTC().Format(time.RFC3339))
			return nil, nil
		}
	}

	pending := 0
	skipRound1 := false
	if opts.MaxPendingReviews > 0 {
		pending = CountPendingHumanReviews(openPRs, rf, labels.NeedsHumanReview)
		skipRound1 = pending >= opts.MaxPendingReviews
	}

	selectedPRs, deferredRound1, err := st.selectEligiblePRs(ctx, rf, openPRs, skipRound1, batch)
	if err != nil {
		return nil, err
	}
	if len(selectedPRs) == 0 {
		if skipRound1 && deferredRound1 {
			fmt.Fprintf(stdout, "pr-review-gate: %d/%d pending reviews waiting on human; skipping new (round 1) reviews.\n", pending, opts.MaxPendingReviews)
		} else {
			fmt.Fprintln(stdout, "pr-review-gate: no eligible PRs to review; skipping.")
		}
		return nil, nil
	}

	for _, selected := range selectedPRs {
		wakeSuffix := ""
		if selected.WakeReason != "" {
			wakeSuffix = fmt.Sprintf(", wake=%s", selected.WakeReason)
		}
		if selected.FormattedTitle != "" {
			fmt.Fprintf(stdout, "pr-review-gate: selected PR #%d (round %d/%d, mode=%s%s): %s\n", selected.Number, selected.Round, selected.MaxRounds, selected.Mode, wakeSuffix, selected.FormattedTitle)
		} else {
			fmt.Fprintf(stdout, "pr-review-gate: selected PR #%d (round %d/%d, mode=%s%s)\n", selected.Number, selected.Round, selected.MaxRounds, selected.Mode, wakeSuffix)
		}
	}

	quota, err := opts.CheckQuota(ctx)
	if err != nil {
		return nil, err
	}
	if !quota.OK {
		fmt.Fprintf(stdout, "pr-review-gate: quota below low-water mark (%s); skipping.\n", quota.Summary)
		return nil, nil
	}

	if opts.DryRun {
		for _, selected := range selectedPRs {
			if selected.WakeReason == ReviewWakeCommentReply {
				fmt.Fprintf(stdout, "DRY_RUN: quota ok (%s); would wake existing reviewer conversation %s for PR #%d (comment-reply #%d).\n", quota.Summary, selected.ExistingConversationID, selected.Number, selected.ReplyCommentID)
			} else if selected.ExistingConversationID != "" {
				fmt.Fprintf(stdout, "DRY_RUN: quota ok (%s); would wake existing reviewer conversation %s for PR #%d.\n", quota.Summary, selected.ExistingConversationID, selected.Number)
			} else {
				fmt.Fprintf(stdout, "DRY_RUN: quota ok (%s); would launch reviewer for PR #%d.\n", quota.Summary, selected.Number)
			}
		}
		return nil, nil
	}

	for _, selected := range selectedPRs {
		if selected.WakeReason == ReviewWakeCommentReply {
			_, prevID, prevAt, alreadyHandled, err := recordCommentReplyWakeWithPrev(opts.ReviewsPath, selected.Number, selected.HeadSHA, selected.ReplyCommentID, selected.ReplyCommentAt)
			if err != nil {
				return launches, fmt.Errorf("record comment-reply wake for PR #%d: %w", selected.Number, err)
			}
			if alreadyHandled {
				fmt.Fprintf(stdout, "pr-review-gate: PR #%d comment #%d already handled concurrently; skipping.\n", selected.Number, selected.ReplyCommentID)
				continue
			}
			fmt.Fprintf(stdout, "pr-review-gate: quota ok (%s); waking existing reviewer conversation %s for PR #%d (comment-reply #%d).\n", quota.Summary, selected.ExistingConversationID, selected.Number, selected.ReplyCommentID)
			reviewsPath := opts.ReviewsPath
			prNum := selected.Number
			headSHA := selected.HeadSHA
			recordedID := selected.ReplyCommentID
			launches = append(launches, ReviewLaunchPlan{
				Args: InjectReviewLaunchArgs(opts.CmdArgs, selected),
				Rollback: func() error {
					return RollbackCommentReplyWake(reviewsPath, prNum, headSHA, recordedID, prevID, prevAt)
				},
			})
			continue
		}

		_, alreadyCompleted, err := RecordReviewLaunchWithConversation(opts.ReviewsPath, selected.Number, selected.HeadSHA, selected.Round, selected.ExistingConversationID, st.now)
		if err != nil {
			return launches, fmt.Errorf("record review launch for PR #%d: %w", selected.Number, err)
		}
		if alreadyCompleted {
			fmt.Fprintf(stdout, "pr-review-gate: PR #%d head %s already completed concurrently; skipping.\n", selected.Number, selected.HeadSHA)
			continue
		}

		if selected.ExistingConversationID != "" {
			fmt.Fprintf(stdout, "pr-review-gate: quota ok (%s); waking existing reviewer conversation %s for PR #%d.\n", quota.Summary, selected.ExistingConversationID, selected.Number)
		} else {
			fmt.Fprintf(stdout, "pr-review-gate: quota ok (%s); launching reviewer for PR #%d.\n", quota.Summary, selected.Number)
		}
		launches = append(launches, ReviewLaunchPlan{Args: InjectReviewLaunchArgs(opts.CmdArgs, selected)})
	}
	return launches, nil
}
