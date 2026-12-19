package autoworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// PauseState matches the persisted .review-panel/pause.json schema.
type PauseState struct {
	Paused    bool   `json:"paused"`
	Reason    string `json:"reason,omitempty"`
	PausedAt  string `json:"paused_at,omitempty"`
	Until     string `json:"until,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

// DefaultPausePath returns the default kill-switch file path for repoDir.
func DefaultPausePath(repoDir string) string {
	return filepath.Join(repoDir, ".review-panel", "pause.json")
}

// InferRepoDir resolves the target repository root in priority order:
// flagRepo (--repo) -> pinnedRepo (PINNED_REPO_DIR) -> envRepo (REPO_DIR) ->
// git main repo root inferred from cwd (handling linked worktrees).
func InferRepoDir(ctx context.Context, flagRepo, pinnedRepo, envRepo, cwd string) (string, error) {
	for _, explicit := range []string{flagRepo, pinnedRepo, envRepo} {
		if trimmed := strings.TrimSpace(explicit); trimmed != "" {
			return filepath.Abs(trimmed)
		}
	}
	dir := strings.TrimSpace(cwd)
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("getwd: %w", err)
		}
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}

	subCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// --git-common-dir resolves to <main-repo>/.git even from inside a linked worktree.
	commonCmd := exec.CommandContext(subCtx, "git", "-C", absDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if out, err := commonCmd.Output(); err == nil {
		commonDir := filepath.Clean(strings.TrimSpace(string(out)))
		if filepath.Base(commonDir) == ".git" {
			return filepath.Dir(commonDir), nil
		}
	}

	topCmd := exec.CommandContext(subCtx, "git", "-C", absDir, "rev-parse", "--show-toplevel")
	if out, err := topCmd.Output(); err == nil {
		if top := strings.TrimSpace(string(out)); top != "" {
			return filepath.Clean(top), nil
		}
	}
	return absDir, nil
}

// LoadPauseState reads path. Missing files return nil, exists=false, nil.
func LoadPauseState(path string) (*PauseState, bool, error) {
	var st PauseState
	exists, err := loadJSONState(path, &st)
	if !exists || err != nil {
		return nil, exists, err
	}
	return &st, true, nil
}

// IsPaused reports whether pausePath currently pauses automation at now.
// An expired RFC3339 Until timestamp is treated as unpaused.
func IsPaused(path string, now time.Time) (bool, *PauseState, error) {
	st, exists, err := LoadPauseState(path)
	if err != nil {
		return false, nil, err
	}
	if !exists || st == nil || !st.Paused {
		return false, nil, nil
	}
	if rawUntil := strings.TrimSpace(st.Until); rawUntil != "" {
		if until, parseErr := time.Parse(time.RFC3339, rawUntil); parseErr == nil && !now.Before(until) {
			return false, st, nil
		}
	}
	return true, st, nil
}

// SetPauseState atomically writes an active pause kill-switch file under flock.
func SetPauseState(path, reason string, until time.Time, updatedBy string, now time.Time) (*PauseState, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	st := &PauseState{
		Paused:    true,
		Reason:    strings.TrimSpace(reason),
		PausedAt:  now.Format(time.RFC3339),
		UpdatedBy: strings.TrimSpace(updatedBy),
	}
	if !until.IsZero() {
		st.Until = until.UTC().Format(time.RFC3339)
	}
	lockPath := filepath.Join(filepath.Dir(path), ".pause.lock")
	if err := withFileLock(lockPath, func() error {
		return saveJSONStateAtomic(path, ".pause.*", st)
	}); err != nil {
		return nil, err
	}
	return st, nil
}

// ClearPauseState removes path under flock (idempotent if already absent).
// It returns true when a pause file existed and was removed.
func ClearPauseState(path string) (bool, error) {
	wasPaused := false
	lockPath := filepath.Join(filepath.Dir(path), ".pause.lock")
	err := withFileLock(lockPath, func() error {
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		wasPaused = true
		return nil
	})
	return wasPaused, err
}

// CheckPauseNotice checks pausePath and prints a concise notice to stdout when paused.
func CheckPauseNotice(pausePath, prefix string, now time.Time, stdout io.Writer) (bool, error) {
	paused, st, err := IsPaused(pausePath, now)
	if err != nil {
		return false, err
	}
	if !paused {
		return false, nil
	}
	if stdout == nil {
		stdout = io.Discard
	}
	reason := "manual pause"
	if st != nil && strings.TrimSpace(st.Reason) != "" {
		reason = strings.TrimSpace(st.Reason)
	}
	untilNote := ""
	if st != nil && strings.TrimSpace(st.Until) != "" {
		untilNote = " until " + strings.TrimSpace(st.Until)
	}
	fmt.Fprintf(stdout, "%s: automation paused (%s%s); skipping.\n", prefix, reason, untilNote)
	return true, nil
}

// ConversationMetadata captures immutable creation metadata from GetConversation.
type ConversationMetadata struct {
	CreateTime           string   `json:"createTime,omitempty"`
	ProjectID            string   `json:"projectId,omitempty"`
	EnvironmentID        string   `json:"environmentId,omitempty"`
	ParentConversationID string   `json:"parentConversationId,omitempty"`
	RootConversationID   string   `json:"rootConversationId,omitempty"`
	Tags                 []string `json:"tags,omitempty"`
}

// ConversationAnnotations captures user-editable annotations from GetConversation.
type ConversationAnnotations struct {
	Title    string   `json:"title,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Archived bool     `json:"archived,omitempty"`
	Pinned   bool     `json:"pinned,omitempty"`
	Starred  bool     `json:"starred,omitempty"`
}

// ConversationState captures live runtime state from GetConversation.
type ConversationState struct {
	Summary    string `json:"summary,omitempty"`
	RunState   string `json:"runState,omitempty"`
	UpdateTime string `json:"updateTime,omitempty"`
}

// ConversationInfo represents a response from ConversationService/GetConversation.
type ConversationInfo struct {
	ID          string                  `json:"id"`
	Metadata    ConversationMetadata    `json:"metadata"`
	Annotations ConversationAnnotations `json:"annotations"`
	State       ConversationState       `json:"state"`
}

// GetConversation queries ConversationService/GetConversation on the local Antigravity LS.
func GetConversation(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, convID string) (*ConversationInfo, error) {
	convID = strings.TrimSpace(convID)
	if convID == "" {
		return nil, errors.New("empty conversation ID")
	}
	if missing := MissingArchiveEnvVars(lsAddr, csrfToken); len(missing) > 0 {
		return nil, fmt.Errorf("LS unavailable: missing %s", strings.Join(missing, ", "))
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	bodyBytes, err := json.Marshal(struct {
		ConversationID string `json:"conversationId"`
	}{ConversationID: convID})
	if err != nil {
		return nil, err
	}

	base := strings.TrimRight(strings.TrimSpace(lsAddr), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	endpoint := base + "/product.v1.ConversationService/GetConversation"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", csrfToken)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(respBody))
		if len(snippet) > 512 {
			snippet = snippet[:512] + "..."
		}
		if snippet != "" {
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
		}
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var wrapped struct {
		Conversation *ConversationInfo `json:"conversation"`
	}
	if err := json.Unmarshal(respBody, &wrapped); err == nil && wrapped.Conversation != nil {
		return wrapped.Conversation, nil
	}
	var direct ConversationInfo
	if err := json.Unmarshal(respBody, &direct); err != nil {
		return nil, fmt.Errorf("decode GetConversation response: %w", err)
	}
	return &direct, nil
}

// FleetMember represents one tracked reviewer or worker conversation.
type FleetMember struct {
	Group          string `json:"group"` // "reviewer" | "worker"
	PR             int    `json:"pr"`
	Issue          int    `json:"issue,omitempty"`
	Branch         string `json:"branch,omitempty"`
	HeadSHA        string `json:"head_sha,omitempty"`
	Round          int    `json:"round,omitempty"`
	ReviewStatus   string `json:"review_status,omitempty"`
	ConversationID string `json:"conversation_id"`
	ProjectID      string `json:"project_id,omitempty"`
	Title          string `json:"title,omitempty"`
	RunState       string `json:"run_state,omitempty"`
	Archived       bool   `json:"archived,omitempty"`
	UpdateTime     string `json:"update_time,omitempty"`
	LookupError    string `json:"lookup_error,omitempty"`
}

// FleetStatus aggregates pause state, blackout state, and tracked conversations for a repo.
type FleetStatus struct {
	RepoDir         string        `json:"repo_dir"`
	CallerProjectID string        `json:"caller_project_id,omitempty"`
	Paused          bool          `json:"paused"`
	Pause           *PauseState   `json:"pause,omitempty"`
	BlackoutUntil   string        `json:"blackout_until,omitempty"`
	LSWarning       string        `json:"ls_warning,omitempty"`
	Members         []FleetMember `json:"members"`
}

// FleetStatusOptions configures CollectFleetStatus.
type FleetStatusOptions struct {
	RepoDir             string
	ReviewsPath         string
	WatchesPath         string
	PausePath           string
	CallerProjectID     string
	Group               string // "all" | "reviewers" | "workers"
	SkipLS              bool
	LSAddr              string
	CSRFToken           string
	Now                 func() time.Time
	InspectConversation func(ctx context.Context, convID string) (*ConversationInfo, error)
}

func normalizeFleetGroup(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return "all", nil
	case "reviewer", "reviewers":
		return "reviewers", nil
	case "worker", "workers":
		return "workers", nil
	default:
		return "", fmt.Errorf("invalid group %q (expected all, reviewers, or workers)", raw)
	}
}

// CollectFleetStatus aggregates tracked reviewer/worker conversations and optional live LS state.
func CollectFleetStatus(ctx context.Context, opts FleetStatusOptions) (*FleetStatus, error) {
	group, err := normalizeFleetGroup(opts.Group)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	repoDir := opts.RepoDir
	reviewsPath := opts.ReviewsPath
	if reviewsPath == "" {
		reviewsPath = filepath.Join(repoDir, ".review-panel", "pr-reviews.json")
	}
	watchesPath := opts.WatchesPath
	if watchesPath == "" {
		watchesPath = filepath.Join(repoDir, ".review-panel", "pr-watches.json")
	}
	pausePath := opts.PausePath
	if pausePath == "" {
		pausePath = DefaultPausePath(repoDir)
	}

	paused, pauseState, err := IsPaused(pausePath, now)
	if err != nil {
		return nil, err
	}
	rf, _, err := LoadReviews(reviewsPath)
	if err != nil {
		return nil, err
	}
	wf, _, err := LoadWatches(watchesPath)
	if err != nil {
		return nil, err
	}

	status := &FleetStatus{
		RepoDir:         repoDir,
		CallerProjectID: strings.TrimSpace(opts.CallerProjectID),
		Paused:          paused,
		Pause:           pauseState,
		Members:         []FleetMember{},
	}
	if !paused {
		status.Pause = nil
	}
	if rawBO := strings.TrimSpace(rf.BlackoutUntil); rawBO != "" {
		if boTime, parseErr := time.Parse(time.RFC3339, rawBO); parseErr == nil && now.Before(boTime) {
			status.BlackoutUntil = rawBO
		}
	}

	if group == "all" || group == "reviewers" {
		for _, key := range sortedNumericKeys(rf.Reviews) {
			e := rf.Reviews[key]
			if e == nil {
				continue
			}
			revStatus := strings.TrimSpace(e.Status)
			if revStatus == "" {
				revStatus = ReviewStatusCompleted
			}
			status.Members = append(status.Members, FleetMember{
				Group:          "reviewer",
				PR:             e.PR,
				HeadSHA:        e.HeadSHA,
				Round:          e.Round,
				ReviewStatus:   revStatus,
				ConversationID: strings.TrimSpace(e.ConversationID),
			})
		}
	}
	if group == "all" || group == "workers" {
		for _, key := range sortedNumericKeys(wf.Watches) {
			w := wf.Watches[key]
			if w == nil {
				continue
			}
			status.Members = append(status.Members, FleetMember{
				Group:          "worker",
				PR:             w.PR,
				Issue:          w.Issue,
				Branch:         w.Branch,
				ConversationID: strings.TrimSpace(w.ConversationID),
			})
		}
	}

	sort.SliceStable(status.Members, func(i, j int) bool {
		if status.Members[i].Group != status.Members[j].Group {
			return status.Members[i].Group < status.Members[j].Group
		}
		return status.Members[i].PR < status.Members[j].PR
	})

	inspect := opts.InspectConversation
	if !opts.SkipLS && inspect == nil {
		if missing := MissingArchiveEnvVars(opts.LSAddr, opts.CSRFToken); len(missing) > 0 {
			status.LSWarning = fmt.Sprintf("live LS state unavailable: missing %s", strings.Join(missing, ", "))
		} else {
			lsAddr := opts.LSAddr
			csrfToken := opts.CSRFToken
			inspect = func(ctx context.Context, convID string) (*ConversationInfo, error) {
				return GetConversation(ctx, nil, lsAddr, csrfToken, convID)
			}
		}
	}

	if !opts.SkipLS && inspect != nil {
		for i := range status.Members {
			m := &status.Members[i]
			if m.ConversationID == "" {
				continue
			}
			info, err := inspect(ctx, m.ConversationID)
			if err != nil {
				m.LookupError = err.Error()
				continue
			}
			m.ProjectID = info.Metadata.ProjectID
			m.Title = strings.TrimSpace(info.Annotations.Title)
			if m.Title == "" {
				m.Title = strings.TrimSpace(info.State.Summary)
			}
			m.RunState = info.State.RunState
			m.Archived = info.Annotations.Archived
			m.UpdateTime = info.State.UpdateTime
		}
	}

	return status, nil
}

// SendFleetMessage delivers a message to convID via `agentapi send-message`.
// When asUser is false (default for interactive/terminal coordinators), --as-user
// and --model are omitted because --as-user is sidecar-only.
func SendFleetMessage(ctx context.Context, repoDir, agentAPIBin, title, convID, content string, asUser bool, model string) error {
	args := []string{"send-message"}
	if trimmedTitle := strings.TrimSpace(title); trimmedTitle != "" {
		args = append(args, "--title="+trimmedTitle)
	}
	if asUser {
		args = append(args, "--as-user")
		if trimmedModel := strings.TrimSpace(model); trimmedModel != "" {
			args = append(args, "--model="+trimmedModel)
		}
	}
	args = append(args, convID, content)

	subCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(subCtx, agentAPIBin, args...)
	if strings.TrimSpace(repoDir) != "" {
		cmd.Dir = repoDir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// FleetBroadcastOptions configures BroadcastFleet filtering and delivery.
type FleetBroadcastOptions struct {
	Members         []FleetMember
	Group           string // "all" | "reviewers" | "workers"
	PRFilter        []int
	StatusFilter    string
	ExcludeConvIDs  []string
	IncludeArchived bool
	Title           string
	Message         string
	DryRun          bool
	Send            func(ctx context.Context, convID, title, message string) error
}

// FleetBroadcastTarget reports the outcome for a single broadcast recipient.
type FleetBroadcastTarget struct {
	Group          string `json:"group"`
	PR             int    `json:"pr"`
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"` // "dry-run" | "sent" | "failed"
	Error          string `json:"error,omitempty"`
}

// FleetBroadcastResult summarizes a BroadcastFleet execution.
type FleetBroadcastResult struct {
	DryRun  bool                   `json:"dry_run"`
	Sent    int                    `json:"sent"`
	Failed  int                    `json:"failed"`
	Targets []FleetBroadcastTarget `json:"targets"`
}

func matchesStatusFilter(m FleetMember, filter string) bool {
	f := strings.ToLower(strings.TrimSpace(filter))
	if f == "" {
		return true
	}
	switch f {
	case "running":
		f = "run_state_running"
	case "idle":
		f = "run_state_idle"
	case "cancelling":
		f = "run_state_cancelling"
	}
	return strings.EqualFold(m.RunState, f) || strings.EqualFold(m.ReviewStatus, f)
}

// BroadcastFleet filters members, deduplicates by ConversationID, and sends or previews a message.
func BroadcastFleet(ctx context.Context, opts FleetBroadcastOptions) (*FleetBroadcastResult, error) {
	msg := strings.TrimSpace(opts.Message)
	if msg == "" {
		return nil, errors.New("broadcast message is required")
	}
	group, err := normalizeFleetGroup(opts.Group)
	if err != nil {
		return nil, err
	}
	if !opts.DryRun && opts.Send == nil {
		return nil, errors.New("broadcast send callback is required when dry-run is false")
	}

	prSet := make(map[int]struct{}, len(opts.PRFilter))
	for _, pr := range opts.PRFilter {
		if pr > 0 {
			prSet[pr] = struct{}{}
		}
	}
	excludeSet := make(map[string]struct{}, len(opts.ExcludeConvIDs))
	for _, id := range opts.ExcludeConvIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			excludeSet[trimmed] = struct{}{}
		}
	}

	seen := make(map[string]struct{})
	res := &FleetBroadcastResult{
		DryRun:  opts.DryRun,
		Targets: []FleetBroadcastTarget{},
	}

	for _, m := range opts.Members {
		convID := strings.TrimSpace(m.ConversationID)
		if convID == "" {
			continue
		}
		if group == "reviewers" && m.Group != "reviewer" {
			continue
		}
		if group == "workers" && m.Group != "worker" {
			continue
		}
		if len(prSet) > 0 {
			if _, ok := prSet[m.PR]; !ok {
				continue
			}
		}
		if !opts.IncludeArchived && m.Archived {
			continue
		}
		if !matchesStatusFilter(m, opts.StatusFilter) {
			continue
		}
		if _, excluded := excludeSet[convID]; excluded {
			continue
		}
		if _, dup := seen[convID]; dup {
			continue
		}
		seen[convID] = struct{}{}

		target := FleetBroadcastTarget{
			Group:          m.Group,
			PR:             m.PR,
			ConversationID: convID,
		}
		if opts.DryRun {
			target.Status = "dry-run"
			res.Targets = append(res.Targets, target)
			continue
		}
		if err := opts.Send(ctx, convID, opts.Title, msg); err != nil {
			target.Status = "failed"
			target.Error = err.Error()
			res.Failed++
		} else {
			target.Status = "sent"
			res.Sent++
		}
		res.Targets = append(res.Targets, target)
	}
	return res, nil
}
