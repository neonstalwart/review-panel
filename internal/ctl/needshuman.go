package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	TagNeedsHuman = "needs-human"

	maxNeedsHumanTitleRunes       = 120
	maxNeedsHumanBodyRunes        = 2400
	maxNeedsHumanCommentRunes     = 1200
	maxNeedsHumanRecentComments   = 3
)

// NeedsHumanFile matches the persisted <stateDir>/needs-human.json schema.
type NeedsHumanFile struct {
	Issues map[string]*NeedsHumanEntry `json:"issues"`
}

// NeedsHumanEntry tracks one issue's needs-human conversation and cooldown state.
type NeedsHumanEntry struct {
	Issue          int    `json:"issue"`
	ConversationID string `json:"conversation_id,omitempty"`
	Active         bool   `json:"active"`
	LastNotifiedAt string `json:"last_notified_at,omitempty"`
	ArchivedAt     string `json:"archived_at,omitempty"`
	LastCommentID  int64  `json:"last_comment_id,omitempty"`
}

// LoadNeedsHuman reads statePath. Missing files return an empty NeedsHumanFile, exists=false, and nil error.
func LoadNeedsHuman(statePath string) (*NeedsHumanFile, bool, error) {
	var nf NeedsHumanFile
	exists, err := loadJSONState(statePath, &nf)
	if nf.Issues == nil {
		nf.Issues = make(map[string]*NeedsHumanEntry)
	}
	return &nf, exists, err
}

// SaveNeedsHumanAtomic writes nf as indented JSON atomically via temp file + rename.
func SaveNeedsHumanAtomic(statePath string, nf *NeedsHumanFile) error {
	if nf == nil {
		nf = &NeedsHumanFile{}
	}
	if nf.Issues == nil {
		nf.Issues = make(map[string]*NeedsHumanEntry)
	}
	return saveJSONStateAtomic(statePath, ".needs-human.*", nf)
}

// WithNeedsHumanLock holds an exclusive advisory flock on a sibling .needs-human.lock
// file for the duration of fn.
func WithNeedsHumanLock(statePath string, fn func() error) error {
	return withFileLock(filepath.Join(filepath.Dir(statePath), ".needs-human.lock"), fn)
}

// NeedsHumanGitHubClient is the GitHub subset required by needs-human polling.
type NeedsHumanGitHubClient interface {
	ListIssuesByLabel(ctx context.Context, label string) ([]Issue, error)
	GetIssue(ctx context.Context, issueNum int) (*Issue, error)
	ListIssueComments(ctx context.Context, issueNum int) ([]Comment, error)
}

// NeedsHumanPollOptions configures PollNeedsHuman execution.
type NeedsHumanPollOptions struct {
	StatePath          string
	RepoDir            string
	StateDir           string
	RepoSlug           string
	Labels             LabelsConfig
	GHBin              string
	CTLBin             string
	Model              string
	ProjectID          string
	Cooldown           time.Duration
	DryRun             bool
	Now                func() time.Time
	GitHubFactory      func(context.Context) (NeedsHumanGitHubClient, error)
	CheckQuota         func(context.Context) (*QuotaResult, error)
	GetConversation    func(ctx context.Context, convID string) (*ConversationInfo, error)
	CreateConversation func(ctx context.Context, req CreateConversationRequest) (*ConversationInfo, error)
	SendMessage        func(ctx context.Context, convID, prompt string) error
	Archive            func(ctx context.Context, convID string) error
	Stdout             io.Writer
	Stderr             io.Writer
}

func truncateRunes(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= maxRunes {
		return trimmed
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// FormatNeedsHumanTitle formats a lifecycle-prefixed conversation title for a needs-human issue.
func FormatNeedsHumanTitle(issueNum int, rawTitle string) string {
	prefix := FormatLifecyclePrefix("clarify", "auto")
	base := ResolveBaseTitle(rawTitle, "", "")
	if base == "" {
		return fmt.Sprintf("%s Issue #%d", prefix, issueNum)
	}
	full := fmt.Sprintf("%s Issue #%d: %s", prefix, issueNum, base)
	return truncateRunes(full, maxNeedsHumanTitleRunes)
}

func cooldownRemaining(lastNotifiedAt string, now time.Time, cooldown time.Duration) time.Duration {
	if cooldown <= 0 || strings.TrimSpace(lastNotifiedAt) == "" {
		return 0
	}
	lastAt, err := time.Parse(time.RFC3339, strings.TrimSpace(lastNotifiedAt))
	if err != nil {
		return 0
	}
	elapsed := now.Sub(lastAt)
	if elapsed >= cooldown {
		return 0
	}
	return cooldown - elapsed
}

// PollNeedsHuman polls open issues carrying Labels.NeedsHuman, archives conversations
// for issues whose label was removed or that were closed (skipping pinned/starred),
// enforces per-issue re-label cooldown and quota floors, and launches or wakes a
// dedicated Antigravity conversation per matching issue.
func PollNeedsHuman(ctx context.Context, opts NeedsHumanPollOptions) (retErr error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	if opts.Cooldown < 0 {
		return fmt.Errorf("invalid cooldown %v: must be >= 0", opts.Cooldown)
	}
	if opts.GitHubFactory == nil {
		return errors.New("needs-human: GitHubFactory is required")
	}

	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}

	stateDir, err := NormalizeStateDirName(opts.StateDir, DefaultStateDir)
	if err != nil {
		return err
	}
	statePath := strings.TrimSpace(opts.StatePath)
	if statePath == "" {
		statePath = filepath.Join(opts.RepoDir, stateDir, "needs-human.json")
	}

	labels := opts.Labels.WithDefaults()
	needsHumanLabel := labels.NeedsHuman
	ghBin := strings.TrimSpace(opts.GHBin)
	if ghBin == "" {
		ghBin = DefaultGHBin
	}
	ctlBin := strings.TrimSpace(opts.CTLBin)
	if ctlBin == "" {
		ctlBin = SidecarBinaryName
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = DefaultModel
	}

	nf, _, err := LoadNeedsHuman(statePath)
	if err != nil {
		return err
	}

	gh, err := opts.GitHubFactory(ctx)
	if err != nil {
		return err
	}

	rawIssues, err := gh.ListIssuesByLabel(ctx, needsHumanLabel)
	if err != nil {
		return fmt.Errorf("list %s issues: %w", needsHumanLabel, err)
	}

	openLabeledByNum := make(map[int]Issue, len(rawIssues))
	openLabeledNums := make([]int, 0, len(rawIssues))
	for _, iss := range rawIssues {
		if iss.Number <= 0 || iss.PullRequest != nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(iss.State), "closed") {
			continue
		}
		if !iss.HasLabel(needsHumanLabel) {
			continue
		}
		if _, dup := openLabeledByNum[iss.Number]; dup {
			continue
		}
		openLabeledByNum[iss.Number] = iss
		openLabeledNums = append(openLabeledNums, iss.Number)
	}
	sort.Ints(openLabeledNums)

	removedKeys := make(map[string]struct{})
	updatedEntries := make(map[string]*NeedsHumanEntry)
	recordUpdate := func(key string, e *NeedsHumanEntry) {
		cp := *e
		updatedEntries[key] = &cp
		delete(removedKeys, key)
	}
	recordRemove := func(key string) {
		removedKeys[key] = struct{}{}
		delete(updatedEntries, key)
	}

	flushChanges := func() error {
		if opts.DryRun || (len(removedKeys) == 0 && len(updatedEntries) == 0) {
			return nil
		}
		return WithNeedsHumanLock(statePath, func() error {
			cur, _, err := LoadNeedsHuman(statePath)
			if err != nil {
				return err
			}
			for k := range removedKeys {
				delete(cur.Issues, k)
			}
			for k, upd := range updatedEntries {
				cp := *upd
				cur.Issues[k] = &cp
			}
			return SaveNeedsHumanAtomic(statePath, cur)
		})
	}
	defer func() {
		if err := flushChanges(); err != nil {
			fmt.Fprintf(stderr, "error: save needs-human state %s: %v\n", statePath, err)
			retErr = errors.Join(retErr, fmt.Errorf("save needs-human state: %w", err))
		}
	}()

	var (
		pollErrs     []error
		globalAuth   bool
		quotaChecked bool
		quotaRes     *QuotaResult
		quotaErr     error
	)

	// Phase 1: Archive/deactivate tracked issues that are closed or no longer carry needs_human.
	for _, key := range sortedNumericKeys(nf.Issues) {
		entry := nf.Issues[key]
		if entry == nil {
			continue
		}
		if _, stillLabeled := openLabeledByNum[entry.Issue]; stillLabeled {
			continue
		}
		if !entry.Active {
			if entry.ArchivedAt != "" && cooldownRemaining(entry.LastNotifiedAt, now, opts.Cooldown) == 0 {
				recordRemove(key)
			}
			continue
		}
		if globalAuth {
			continue
		}

		reason := fmt.Sprintf("label %s removed", needsHumanLabel)
		issInfo, err := gh.GetIssue(ctx, entry.Issue)
		if err != nil {
			if IsGitHubNotFoundError(err) {
				reason = "not found"
			} else {
				wrapped := fmt.Errorf("fetch issue #%d: %w", entry.Issue, err)
				fmt.Fprintf(stderr, "error: needs-human: %v\n", wrapped)
				pollErrs = append(pollErrs, wrapped)
				if IsGlobalGitHubAuthError(err) {
					globalAuth = true
				}
				continue
			}
		} else if issInfo != nil {
			if !strings.EqualFold(strings.TrimSpace(issInfo.State), "closed") && issInfo.HasLabel(needsHumanLabel) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(issInfo.State), "closed") {
				reason = "closed"
			}
		}

		convID := strings.TrimSpace(entry.ConversationID)
		if opts.DryRun {
			fmt.Fprintf(stdout, "DRY_RUN: needs-human: issue #%d (%s); would archive %s.\n", entry.Issue, reason, convID)
			continue
		}

		if convID != "" && opts.Archive != nil {
			if err := opts.Archive(ctx, convID); err != nil {
				if errors.Is(err, ErrArchiveSkipped) {
					entry.Active = false
					recordUpdate(key, entry)
					fmt.Fprintf(stdout, "needs-human: issue #%d (%s); skipping archive for %s (%v).\n", entry.Issue, reason, convID, err)
					continue
				}
				if IsConversationNotFoundError(err) {
					entry.Active = false
					entry.ConversationID = ""
					entry.ArchivedAt = now.Format(time.RFC3339)
					if cooldownRemaining(entry.LastNotifiedAt, now, opts.Cooldown) == 0 {
						recordRemove(key)
					} else {
						recordUpdate(key, entry)
					}
					fmt.Fprintf(stdout, "needs-human: issue #%d (%s); conversation %s not found; cleared active state.\n", entry.Issue, reason, convID)
					continue
				}
				fmt.Fprintf(stderr, "warn: needs-human: cannot archive %s for issue #%d: %v\n", convID, entry.Issue, err)
				continue
			}
			entry.Active = false
			entry.ArchivedAt = now.Format(time.RFC3339)
			if cooldownRemaining(entry.LastNotifiedAt, now, opts.Cooldown) == 0 {
				recordRemove(key)
			} else {
				recordUpdate(key, entry)
			}
			fmt.Fprintf(stdout, "needs-human: issue #%d (%s); archived %s.\n", entry.Issue, reason, convID)
			continue
		}

		entry.Active = false
		entry.ArchivedAt = now.Format(time.RFC3339)
		if cooldownRemaining(entry.LastNotifiedAt, now, opts.Cooldown) == 0 {
			recordRemove(key)
		} else {
			recordUpdate(key, entry)
		}
		fmt.Fprintf(stdout, "needs-human: issue #%d (%s); cleared active state.\n", entry.Issue, reason)
	}

	if len(openLabeledNums) == 0 {
		if len(nf.Issues) == 0 {
			fmt.Fprintf(stdout, "needs-human: no open %s issues; skipping.\n", needsHumanLabel)
		}
		return errors.Join(pollErrs...)
	}

	// Phase 2: Launch or wake conversations for open labeled issues (oldest/lowest number first).
	for _, num := range openLabeledNums {
		if globalAuth {
			break
		}
		iss := openLabeledByNum[num]
		key := strconv.Itoa(num)
		entry := nf.Issues[key]

		if entry != nil && entry.Active {
			fmt.Fprintf(stdout, "needs-human: issue #%d already tracked (%s); skipping.\n", num, entry.ConversationID)
			continue
		}

		isRelabeled := entry != nil && !entry.Active
		if isRelabeled {
			if rem := cooldownRemaining(entry.LastNotifiedAt, now, opts.Cooldown); rem > 0 {
				fmt.Fprintf(stdout, "needs-human: issue #%d re-labeled during cooldown (%s remaining); deferring.\n", num, rem.Round(time.Second))
				continue
			}
		}

		if opts.CheckQuota != nil {
			if !quotaChecked {
				quotaChecked = true
				quotaRes, quotaErr = opts.CheckQuota(ctx)
				if quotaErr != nil {
					fmt.Fprintf(stderr, "error: needs-human: %v\n", quotaErr)
					pollErrs = append(pollErrs, quotaErr)
				}
			}
			if quotaErr != nil {
				fmt.Fprintf(stdout, "needs-human: quota check failed; deferring issue #%d.\n", num)
				continue
			}
			if quotaRes != nil && !quotaRes.OK {
				fmt.Fprintf(stdout, "needs-human: quota below low-water mark (%s); deferring issue #%d.\n", quotaRes.Summary, num)
				continue
			}
		}

		comments, err := gh.ListIssueComments(ctx, num)
		if err != nil {
			wrapped := fmt.Errorf("list comments for issue #%d: %w", num, err)
			fmt.Fprintf(stderr, "error: needs-human: %v\n", wrapped)
			pollErrs = append(pollErrs, wrapped)
			if IsGlobalGitHubAuthError(err) {
				globalAuth = true
			}
			continue
		}

		var maxCommentID int64
		for _, c := range comments {
			if c.ID > maxCommentID {
				maxCommentID = c.ID
			}
		}

		wakeConvID := ""
		if entry != nil && strings.TrimSpace(entry.ConversationID) != "" && opts.GetConversation != nil {
			prevID := strings.TrimSpace(entry.ConversationID)
			info, err := opts.GetConversation(ctx, prevID)
			if err == nil && info != nil && !info.Annotations.Archived {
				wakeConvID = prevID
			} else if err != nil && !IsConversationNotFoundError(err) {
				wrapped := fmt.Errorf("inspect conversation %s for issue #%d: %w", prevID, num, err)
				fmt.Fprintf(stderr, "error: needs-human: %v\n", wrapped)
				pollErrs = append(pollErrs, wrapped)
				continue
			}
		}

		prompt := buildNeedsHumanPrompt(iss, comments, wakeConvID != "", opts.RepoSlug, opts.RepoDir, labels, ghBin, ctlBin)
		if opts.DryRun {
			if wakeConvID != "" {
				fmt.Fprintf(stdout, "DRY_RUN: needs-human: would wake %s for issue #%d (%s).\n", wakeConvID, num, iss.Title)
			} else {
				fmt.Fprintf(stdout, "DRY_RUN: needs-human: would start conversation for issue #%d (%s).\n", num, iss.Title)
			}
			continue
		}

		if wakeConvID != "" {
			if opts.SendMessage == nil {
				err := fmt.Errorf("cannot wake conversation %s for issue #%d: SendMessage unavailable", wakeConvID, num)
				fmt.Fprintf(stderr, "error: needs-human: %v\n", err)
				pollErrs = append(pollErrs, err)
				continue
			}
			if err := opts.SendMessage(ctx, wakeConvID, prompt); err != nil {
				wrapped := fmt.Errorf("wake conversation %s for issue #%d: %w", wakeConvID, num, err)
				fmt.Fprintf(stderr, "error: needs-human: %v\n", wrapped)
				pollErrs = append(pollErrs, wrapped)
				continue
			}
			nextEntry := &NeedsHumanEntry{
				Issue:          num,
				ConversationID: wakeConvID,
				Active:         true,
				LastNotifiedAt: now.Format(time.RFC3339),
				LastCommentID:  maxCommentID,
			}
			nf.Issues[key] = nextEntry
			recordUpdate(key, nextEntry)
			fmt.Fprintf(stdout, "needs-human: woke %s for issue #%d (%s).\n", wakeConvID, num, iss.Title)
			continue
		}

		if opts.CreateConversation == nil {
			err := fmt.Errorf("cannot create conversation for issue #%d: CreateConversation unavailable", num)
			fmt.Fprintf(stderr, "error: needs-human: %v\n", err)
			pollErrs = append(pollErrs, err)
			continue
		}
		title := FormatNeedsHumanTitle(num, iss.Title)
		created, err := opts.CreateConversation(ctx, CreateConversationRequest{
			ProjectID: strings.TrimSpace(opts.ProjectID),
			Title:     title,
			Tags:      []string{TagReviewPanel, TagReviewPanelAuto, TagNeedsHuman},
			Model:     model,
			Prompt:    []CreateConversationPromptItem{{Text: prompt}},
		})
		if err != nil {
			wrapped := fmt.Errorf("create conversation for issue #%d: %w", num, err)
			fmt.Fprintf(stderr, "error: needs-human: %v\n", wrapped)
			pollErrs = append(pollErrs, wrapped)
			continue
		}
		nextEntry := &NeedsHumanEntry{
			Issue:          num,
			ConversationID: created.ID,
			Active:         true,
			LastNotifiedAt: now.Format(time.RFC3339),
			LastCommentID:  maxCommentID,
		}
		nf.Issues[key] = nextEntry
		recordUpdate(key, nextEntry)
		fmt.Fprintf(stdout, "needs-human: started %s for issue #%d (%s).\n", created.ID, num, iss.Title)
	}

	return errors.Join(pollErrs...)
}

func buildNeedsHumanPrompt(iss Issue, comments []Comment, isWake bool, repoSlug, repoDir string, labels LabelsConfig, ghBin, ctlBin string) string {
	var b strings.Builder
	issueURL := strings.TrimSpace(iss.HTMLURL)
	if issueURL == "" && strings.TrimSpace(repoSlug) != "" {
		issueURL = fmt.Sprintf("https://github.com/%s/issues/%d", strings.TrimSpace(repoSlug), iss.Number)
	}

	if isWake {
		fmt.Fprintf(&b, "Issue #%d was re-labeled `%s` and needs your attention again.\n\n", iss.Number, labels.NeedsHuman)
	} else {
		fmt.Fprintf(&b, "Issue #%d is labeled `%s` and needs human attention.\n\n", iss.Number, labels.NeedsHuman)
	}

	fmt.Fprintf(&b, "- **Issue:** #%d — %s\n", iss.Number, strings.TrimSpace(iss.Title))
	if issueURL != "" {
		fmt.Fprintf(&b, "- **URL:** %s\n", issueURL)
	}
	if strings.TrimSpace(repoDir) != "" {
		fmt.Fprintf(&b, "- **Repository:** `%s`\n", strings.TrimSpace(repoDir))
	}

	if body := truncateRunes(iss.Body, maxNeedsHumanBodyRunes); body != "" {
		b.WriteString("\n### Issue Description\n\n")
		b.WriteString(body)
		b.WriteString("\n")
	}

	if len(comments) > 0 {
		start := 0
		if len(comments) > maxNeedsHumanRecentComments {
			start = len(comments) - maxNeedsHumanRecentComments
		}
		b.WriteString("\n### Latest Comments / Blocker Context\n")
		for _, c := range comments[start:] {
			author := strings.TrimSpace(c.User.Login)
			if author == "" {
				author = "unknown"
			}
			ts := strings.TrimSpace(c.CreatedAt)
			if ts != "" {
				fmt.Fprintf(&b, "\n**@%s** (%s):\n", author, ts)
			} else {
				fmt.Fprintf(&b, "\n**@%s**:\n", author)
			}
			b.WriteString(truncateRunes(c.Body, maxNeedsHumanCommentRunes))
			b.WriteString("\n")
		}
	}

	b.WriteString("\n### How to Handle in This Conversation\n\n")
	b.WriteString("1. Summarize the blocker or open decision clearly for the user and propose concrete options.\n")
	b.WriteString("2. Wait for the user's decision before mutating GitHub issue state.\n")
	fmt.Fprintf(&b, "3. Once the user decides, carry out their chosen action (always invoke `%s` directly as the first token and pass `--body-file <scratch-path>` for comments, never inline `--body`):\n", ghBin)
	fmt.Fprintf(&b, "   - Post decision/clarification: `%s issue comment %d --body-file <scratch-path>`\n", ghBin, iss.Number)
	fmt.Fprintf(&b, "   - Re-queue for autonomous build: `%s issue edit %d --remove-label %q --add-label %q`\n", ghBin, iss.Number, labels.NeedsHuman, labels.Approved)
	fmt.Fprintf(&b, "   - Close if resolved/no-op: `%s issue close %d`\n", ghBin, iss.Number)
	fmt.Fprintf(&b, "4. Sync conversation status via `%s lifecycle --state clarify --origin auto` while waiting for the user (or `--state done --origin auto` once resolved) as a standalone final tool call.", ctlBin)

	return b.String()
}
