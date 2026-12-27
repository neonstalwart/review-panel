package ctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// WatchesFile matches the persisted <stateDir>/pr-watches.json schema.
type WatchesFile struct {
	Watches map[string]*WatchEntry `json:"watches"`
}

// WatchEntry tracks one PR watch and its feedback watermarks.
type WatchEntry struct {
	PR                  int     `json:"pr"`
	Issue               int     `json:"issue,omitempty"`
	Branch              string  `json:"branch"`
	Worktree            string  `json:"worktree"`
	ConversationID      string  `json:"conversation_id"`
	LastIssueCommentID  int64   `json:"last_issue_comment_id"`
	LastReviewID        int64   `json:"last_review_id"`
	PendingReviewIDs    []int64 `json:"pending_review_ids,omitempty"`
	LastReviewCommentID int64   `json:"last_review_comment_id"`
	LastFailedCheckKey  string  `json:"last_failed_check_key"`
	// LastConflictKey is deprecated and no longer read or updated by pr-watch;
	// retained for schema compatibility with existing pr-watches.json files.
	LastConflictKey string `json:"last_conflict_key,omitempty"`
}

// LoadWatches reads watchesPath. When the file is missing, it returns an empty
// WatchesFile, exists=false, and a nil error.
func LoadWatches(watchesPath string) (*WatchesFile, bool, error) {
	var wf WatchesFile
	exists, err := loadJSONState(watchesPath, &wf)
	if wf.Watches == nil {
		wf.Watches = make(map[string]*WatchEntry)
	}
	return &wf, exists, err
}

// SaveWatchesAtomic writes wf as indented JSON atomically via temp file + rename.
func SaveWatchesAtomic(watchesPath string, wf *WatchesFile) error {
	if wf == nil {
		wf = &WatchesFile{}
	}
	if wf.Watches == nil {
		wf.Watches = make(map[string]*WatchEntry)
	}
	return saveJSONStateAtomic(watchesPath, ".pr-watches.*", wf)
}

// WithWatchesLock holds an exclusive advisory flock on a sibling .pr-watches.lock
// file for the duration of fn.
func WithWatchesLock(watchesPath string, fn func() error) error {
	return withFileLock(filepath.Join(filepath.Dir(watchesPath), ".pr-watches.lock"), fn)
}

func resolvePathWithSymlinks(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	cur := filepath.Clean(abs)
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if info, lerr := os.Lstat(cur); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("unresolved symlink %q", cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// ValidateWorktreePath verifies that worktree is a strict descendant of
// <repoDir>/<stateDir>/worktrees/ (after resolving symlinks) and returns its
// cleaned absolute path.
func ValidateWorktreePath(repoDir, stateDir, worktree string) (string, error) {
	repoDir = strings.TrimSpace(repoDir)
	if repoDir == "" {
		return "", errors.New("repo directory is required")
	}
	dirName, err := NormalizeStateDirName(stateDir, DefaultStateDir)
	if err != nil {
		return "", err
	}
	wt := strings.TrimSpace(worktree)
	if wt == "" {
		return "", errors.New("worktree path is required")
	}

	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		return "", err
	}
	baseDir := filepath.Join(absRepo, dirName, "worktrees")
	if !filepath.IsAbs(wt) {
		wt = filepath.Join(absRepo, wt)
	}
	wt = filepath.Clean(wt)

	resolvedBase, err := resolvePathWithSymlinks(baseDir)
	if err != nil {
		return "", fmt.Errorf("resolve worktrees root %q: %w", baseDir, err)
	}
	resolvedWT, err := resolvePathWithSymlinks(wt)
	if err != nil {
		return "", fmt.Errorf("resolve worktree %q: %w", wt, err)
	}

	rel, err := filepath.Rel(resolvedBase, resolvedWT)
	if err != nil || rel == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("worktree %q must be inside %s", worktree, baseDir)
	}
	return wt, nil
}

// RegisterWatch adds or updates a PR watch entry in watchesPath atomically under lock.
func RegisterWatch(watchesPath, repoDir, stateDir string, pr, issue int, worktree, branch, branchPrefix, convID string) (*WatchEntry, error) {
	if pr <= 0 {
		return nil, fmt.Errorf("invalid pr number: %d", pr)
	}
	if issue < 0 {
		return nil, fmt.Errorf("invalid issue number: %d", issue)
	}
	validWT, err := ValidateWorktreePath(repoDir, stateDir, worktree)
	if err != nil {
		return nil, err
	}
	convID = strings.TrimSpace(convID)
	if convID == "" {
		return nil, errors.New("CONVERSATION_ID or ANTIGRAVITY_CONVERSATION_ID is required")
	}
	prefix, err := ValidateBranchPrefix(branchPrefix)
	if err != nil {
		return nil, err
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		if issue > 0 {
			branch = fmt.Sprintf("%sissue-%d", prefix, issue)
		} else {
			branch = fmt.Sprintf("%spr-%d", prefix, pr)
		}
	}

	entry := &WatchEntry{
		PR:             pr,
		Issue:          issue,
		Branch:         branch,
		Worktree:       validWT,
		ConversationID: convID,
	}
	err = WithWatchesLock(watchesPath, func() error {
		wf, _, err := LoadWatches(watchesPath)
		if err != nil {
			return err
		}
		wf.Watches[strconv.Itoa(pr)] = entry
		return SaveWatchesAtomic(watchesPath, wf)
	})
	if err != nil {
		return nil, err
	}
	return entry, nil
}
