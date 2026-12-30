package ctl

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	validGitHubSlugSegmentRE   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	validStateDirNameRE        = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	validBranchPrefixRE        = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	validReviewerMarkerPrefixRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

const (
	DefaultMinQuota5H               = 0.25
	DefaultMinQuotaWeekly           = 0.20
	DefaultNeedsHumanMinQuota5H     = 0.10
	DefaultNeedsHumanMinQuotaWeekly = 0.10
	DefaultNeedsHumanCooldown       = "1h"
	DefaultParkedAuditSchedule      = "0 9 * * 1"
	DefaultParkedAuditStaleDays     = 14
	DefaultMaxReviewRounds          = 10
	DefaultMaxPendingReviews     = 0
	DefaultMaxOpenAgentPRs       = 8
	DefaultReviewMode            = "artifact"
	DefaultGHBin                 = "/opt/homebrew/bin/gh"
	DefaultModel                 = "gemini-pro-orchestrator-neon"
	DefaultStateDir              = ".review-panel-ctl"
	DefaultBranchPrefix          = "auto/"
	DefaultCronTZ                = "America/Denver"
	DefaultCronSchedule          = "*/15 * * * *"
	DefaultBlackoutWindowHours   = 12
	DefaultLabelApproved         = "agent:approved"
	DefaultLabelInProgress       = "agent:in-progress"
	DefaultLabelPRReady          = "agent:pr-ready"
	DefaultLabelNeedsHuman       = "agent:needs-human"
	DefaultLabelReviewInProgress = "agent:review-in-progress"
	DefaultLabelNeedsHumanReview = "needs-human-review"
	DefaultLabelSpecReady        = "agent:spec-ready"
	DefaultLabelParked           = "parked"
	DefaultAgentMarker           = "<!-- review-panel-ctl-agent -->"
	DefaultReviewerMarkerPrefix  = "review-panel-ctl-reviewer"
	PinnedConfigFilename         = "config.env"
	maxPinnedConfigBytes         = 256 * 1024
)

// LabelsConfig holds the configurable GitHub label names used across roles.
type LabelsConfig struct {
	Approved         string `json:"approved,omitempty"`
	InProgress       string `json:"in_progress,omitempty"`
	PRReady          string `json:"pr_ready,omitempty"`
	NeedsHuman       string `json:"needs_human,omitempty"`
	ReviewInProgress string `json:"review_in_progress,omitempty"`
	NeedsHumanReview string `json:"needs_human_review,omitempty"`
	SpecReady        string `json:"spec_ready,omitempty"`
	Parked           string `json:"parked,omitempty"`
}

// WithDefaults returns a copy of c with any empty label fields filled from defaults.
func (c LabelsConfig) WithDefaults() LabelsConfig {
	out := c
	if strings.TrimSpace(out.Approved) == "" {
		out.Approved = DefaultLabelApproved
	}
	if strings.TrimSpace(out.InProgress) == "" {
		out.InProgress = DefaultLabelInProgress
	}
	if strings.TrimSpace(out.PRReady) == "" {
		out.PRReady = DefaultLabelPRReady
	}
	if strings.TrimSpace(out.NeedsHuman) == "" {
		out.NeedsHuman = DefaultLabelNeedsHuman
	}
	if strings.TrimSpace(out.ReviewInProgress) == "" {
		out.ReviewInProgress = DefaultLabelReviewInProgress
	}
	if strings.TrimSpace(out.NeedsHumanReview) == "" {
		out.NeedsHumanReview = DefaultLabelNeedsHumanReview
	}
	if strings.TrimSpace(out.SpecReady) == "" {
		out.SpecReady = DefaultLabelSpecReady
	}
	if strings.TrimSpace(out.Parked) == "" {
		out.Parked = DefaultLabelParked
	}
	return out
}

// PinnedConfig represents an optional sidecar-local config.env installed next
// to the review-panel-ctl binary, outside agent-writable repository paths.
type PinnedConfig struct {
	Path   string
	Exists bool
	Vars   map[string]string
}

// readNoFollowOwnerFile opens path with O_NOFOLLOW, rejects symlinks and non-regular
// files, optionally checks current-UID ownership, rejects any permission bit in
// forbiddenPermMask, and reads at most maxBytes.
func readNoFollowOwnerFile(path string, maxBytes int64, forbiddenPermMask os.FileMode, requireOwner bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("refusing symlink file %q", path)
		}
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %q", path)
	}
	if requireOwner {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Getuid()) {
			return nil, fmt.Errorf("file %q is not owned by current user", path)
		}
	}
	if forbiddenPermMask != 0 && info.Mode().Perm()&forbiddenPermMask != 0 {
		return nil, fmt.Errorf("file %q has insecure permissions (mode %04o)", path, info.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds max size of %d bytes", path, maxBytes)
	}
	return data, nil
}

// LoadPinnedConfigNearExecutable loads <dir(exePath)>/config.env when present,
// opening with O_NOFOLLOW and rejecting symlinks, non-regular files, wrong UID
// ownership, group/world-writable modes, and oversized payloads.
func LoadPinnedConfigNearExecutable(exePath string) (*PinnedConfig, error) {
	cfgPath := filepath.Join(filepath.Dir(exePath), PinnedConfigFilename)
	raw, err := readNoFollowOwnerFile(cfgPath, maxPinnedConfigBytes, 0o022, true)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &PinnedConfig{Path: cfgPath, Exists: false, Vars: map[string]string{}}, nil
		}
		return nil, fmt.Errorf("pinned config: %w", err)
	}
	vars, err := parseEnvReader(cfgPath, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return &PinnedConfig{Path: cfgPath, Exists: true, Vars: vars}, nil
}

// ResolveAuthorizedRepoDir enforces pinnedRepoDir when set: any caller-supplied
// requestedRepo must resolve to the exact same path (after symlink resolution).
func ResolveAuthorizedRepoDir(pinnedRepoDir, requestedRepo string) (string, error) {
	pinned := strings.TrimSpace(pinnedRepoDir)
	req := strings.TrimSpace(requestedRepo)
	if pinned == "" {
		if req == "" {
			req = "."
		}
		return filepath.Abs(req)
	}
	absPinned, err := filepath.Abs(pinned)
	if err != nil {
		return "", err
	}
	resolvedPinned, err := resolvePathWithSymlinks(absPinned)
	if err != nil {
		return "", fmt.Errorf("resolve pinned repo %q: %w", pinned, err)
	}
	if req != "" {
		absReq, err := filepath.Abs(req)
		if err != nil {
			return "", err
		}
		resolvedReq, err := resolvePathWithSymlinks(absReq)
		if err != nil {
			return "", fmt.Errorf("resolve requested repo %q: %w", req, err)
		}
		if resolvedReq != resolvedPinned {
			return "", fmt.Errorf("repo %q does not match pinned sidecar repo %q", requestedRepo, absPinned)
		}
	}
	return filepath.Clean(absPinned), nil
}

// ApplyPinnedEnv enforces values for every key in keys, overriding any
// caller-supplied environment variable. Empty or absent keys are unset so
// ambient environment values cannot bypass an explicit pinned config.env.
func ApplyPinnedEnv(values map[string]string, keys []string, set func(string, string) error, unset func(string) error) error {
	for _, k := range keys {
		v := strings.TrimSpace(values[k])
		if v == "" {
			if unset != nil {
				if err := unset(k); err != nil {
					return err
				}
			}
			continue
		}
		if err := set(k, v); err != nil {
			return err
		}
	}
	return nil
}

// LoadNonPrivilegedAutomationEnv loads <repoDir>/local/automation.env directly
// (ignoring caller ENV_FILE) and retains only explicitly allowlisted keys.
func LoadNonPrivilegedAutomationEnv(repoDir string, allowedKeys []string) error {
	envFile := filepath.Join(repoDir, "local", "automation.env")
	values, err := ParseEnvFile(envFile)
	if err != nil {
		return err
	}
	filtered := make(map[string]string, len(allowedKeys))
	for _, k := range allowedKeys {
		if v, ok := values[k]; ok {
			filtered[k] = v
		}
	}
	return ApplyEnvDefaults(filtered, os.LookupEnv, os.Setenv)
}

// ParseEnvFile parses simple KEY=VALUE lines from a shell-style .env file.
// Missing files return an empty map and a nil error.
func ParseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	defer f.Close()
	return parseEnvReader(path, f)
}

func parseEnvReader(path string, r io.Reader) (map[string]string, error) {
	vars := make(map[string]string)
	scanner := bufio.NewScanner(r)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export") && len(line) > len("export") && (line[6] == ' ' || line[6] == '\t') {
			line = strings.TrimSpace(line[6:])
		}
		rawKey, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: missing '='", path, lineNum)
		}
		key := strings.TrimSpace(rawKey)
		if key == "" {
			return nil, fmt.Errorf("%s:%d: empty variable name", path, lineNum)
		}
		val, err := parseEnvValue(rawVal)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, lineNum, err)
		}
		vars[key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return vars, nil
}

func parseEnvValue(raw string) (string, error) {
	v := strings.TrimLeft(raw, " \t")
	if v == "" {
		return "", nil
	}
	switch v[0] {
	case '\'':
		end := strings.IndexByte(v[1:], '\'')
		if end < 0 {
			return "", errors.New("unterminated single-quoted value")
		}
		rest := strings.TrimSpace(v[1+end+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("unexpected trailing characters %q after closing quote", rest)
		}
		return v[1 : 1+end], nil
	case '"':
		var b strings.Builder
		escaped := false
		for i := 1; i < len(v); i++ {
			ch := v[i]
			if escaped {
				switch ch {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte(ch)
				}
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				rest := strings.TrimSpace(v[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return "", fmt.Errorf("unexpected trailing characters %q after closing quote", rest)
				}
				return b.String(), nil
			}
			b.WriteByte(ch)
		}
		return "", errors.New("unterminated double-quoted value")
	default:
		for i := 0; i < len(v); i++ {
			if v[i] == '#' && i > 0 && (v[i-1] == ' ' || v[i-1] == '\t') {
				v = v[:i]
				break
			}
		}
		return strings.TrimSpace(v), nil
	}
}

// ApplyEnvDefaults populates env vars from values only when unset or empty,
// preserving any caller-provided overrides.
func ApplyEnvDefaults(values map[string]string, lookup func(string) (string, bool), set func(string, string) error) error {
	for k, v := range values {
		if cur, ok := lookup(k); ok && cur != "" {
			continue
		}
		if err := set(k, v); err != nil {
			return err
		}
	}
	return nil
}

// AugmentedPath prepends Antigravity, Homebrew, and local bin directories to PATH.
func AugmentedPath(homeDir, currentPath string) string {
	var dirs []string
	homeDir = strings.TrimSpace(homeDir)
	if homeDir != "" {
		dirs = append(dirs, filepath.Join(homeDir, ".gemini", "antigravity", "bin"))
	}
	dirs = append(dirs, "/opt/homebrew/bin")
	if homeDir != "" {
		dirs = append(dirs, filepath.Join(homeDir, ".local", "bin"))
	}
	prefix := strings.Join(dirs, string(os.PathListSeparator))
	if currentPath == "" {
		return prefix
	}
	return prefix + string(os.PathListSeparator) + currentPath
}

// DefaultAgyBin returns the default path to the agy CLI.
func DefaultAgyBin(homeDir string) string {
	return filepath.Join(homeDir, ".local", "bin", "agy")
}

// DefaultAgentAPIBin returns the default path to the agentapi CLI.
func DefaultAgentAPIBin(homeDir string) string {
	return filepath.Join(homeDir, ".gemini", "antigravity", "bin", "agentapi")
}

// ParseFloatEnv parses a float64 environment variable in [0, 1] or returns defaultVal if empty.
func ParseFloatEnv(key string, defaultVal float64) (float64, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return defaultVal, nil
	}
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s=%q: %w", key, raw, err)
	}
	if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > 1 {
		return 0, fmt.Errorf("invalid %s=%q: must be between 0 and 1", key, raw)
	}
	return val, nil
}

// ParsePositiveIntEnv parses a strictly positive integer env var or returns defaultVal if empty.
func ParsePositiveIntEnv(key string, defaultVal int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return defaultVal, nil
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s=%q: %w", key, raw, err)
	}
	if val <= 0 {
		return 0, fmt.Errorf("invalid %s=%q: must be greater than 0", key, raw)
	}
	return val, nil
}

// ParseNonNegativeIntEnv parses a non-negative integer env var (0 disables) or returns defaultVal if empty.
func ParseNonNegativeIntEnv(key string, defaultVal int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return defaultVal, nil
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s=%q: %w", key, raw, err)
	}
	if val < 0 {
		return 0, fmt.Errorf("invalid %s=%q: must be >= 0", key, raw)
	}
	return val, nil
}

// ParseNonNegativeDurationEnv parses a non-negative Go duration env var (0 disables) or returns defaultVal if empty.
func ParseNonNegativeDurationEnv(key string, defaultVal time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return defaultVal, nil
	}
	val, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s=%q: %w", key, raw, err)
	}
	if val < 0 {
		return 0, fmt.Errorf("invalid %s=%q: must be >= 0", key, raw)
	}
	return val, nil
}

// NormalizeStateDirName validates name (or fallback when empty) as a single safe directory segment.
func NormalizeStateDirName(name, fallback string) (string, error) {
	val := strings.TrimSpace(name)
	if val == "" {
		val = strings.TrimSpace(fallback)
	}
	if val == "" {
		val = DefaultStateDir
	}
	if val == "." || val == ".." || strings.ContainsAny(val, `/\`) || !validStateDirNameRE.MatchString(val) {
		return "", fmt.Errorf("invalid state_dir %q: must be a single safe directory name", val)
	}
	return val, nil
}

// ValidateBranchPrefix validates a git branch prefix and guarantees a trailing slash.
func ValidateBranchPrefix(prefix string) (string, error) {
	val := strings.TrimSpace(prefix)
	if val == "" {
		return DefaultBranchPrefix, nil
	}
	if strings.HasPrefix(val, "/") || strings.HasPrefix(val, "-") || strings.HasPrefix(val, ".") ||
		strings.Contains(val, "..") || strings.Contains(val, "//") ||
		strings.Contains(val, "/.") || strings.Contains(val, "./") ||
		strings.Contains(val, `\`) || !validBranchPrefixRE.MatchString(val) {
		return "", fmt.Errorf("invalid branch_prefix %q", prefix)
	}
	if !strings.HasSuffix(val, "/") {
		val += "/"
	}
	return val, nil
}

// ValidateReviewerMarkerPrefix validates the HTML comment prefix used for reviewer deduplication markers.
func ValidateReviewerMarkerPrefix(prefix string) (string, error) {
	val := strings.TrimSpace(prefix)
	if val == "" {
		return DefaultReviewerMarkerPrefix, nil
	}
	if !validReviewerMarkerPrefixRE.MatchString(val) {
		return "", fmt.Errorf("invalid reviewer_marker_prefix %q", prefix)
	}
	return val, nil
}

// ValidateAgentMarker validates a non-empty single-line HTML marker string.
func ValidateAgentMarker(marker string) (string, error) {
	val := strings.TrimSpace(marker)
	if val == "" {
		return DefaultAgentMarker, nil
	}
	if strings.ContainsAny(val, "\r\n") {
		return "", fmt.Errorf("invalid agent_marker %q: must be a single line", marker)
	}
	return val, nil
}

// ValidateLabel validates a GitHub label name so it can be safely interpolated
// into rendered Markdown instructions and CLI commands.
func ValidateLabel(field, raw string) (string, error) {
	val := strings.TrimSpace(raw)
	if val == "" {
		return "", fmt.Errorf("invalid %s: label must not be empty", field)
	}
	if len(val) > 50 {
		return "", fmt.Errorf("invalid %s %q: exceeds 50 characters", field, raw)
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid %s %q: contains control character", field, raw)
		}
	}
	if strings.ContainsAny(val, "\"'`$\\") {
		return "", fmt.Errorf("invalid %s %q: contains forbidden shell metacharacter", field, raw)
	}
	return val, nil
}

// PublishPendingDeprecationWarning is emitted whenever the deprecated
// pr-review-publish command or PublishPendingPRReview helper is invoked.
const PublishPendingDeprecationWarning = `pr-review-publish is deprecated (GitHub App PENDING draft reviews cannot be viewed by humans in the GitHub UI); iterate in review-pr-<N>.md and publish directly with pr-review-submit instead`

// ReviewModeDeprecationWarning returns a deprecation warning message when mode
// is the deprecated "draft" mode, or "" otherwise.
func ReviewModeDeprecationWarning(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "draft") {
		return `PR_REVIEW_MODE=draft is deprecated (GitHub App PENDING draft reviews cannot be viewed by humans in the GitHub UI); use "artifact" (default, iterate in review-pr-<N>.md and publish directly) or "auto" instead`
	}
	return ""
}

// ParseReviewModeEnv parses PR_REVIEW_MODE (artifact, auto, or deprecated draft), defaulting to artifact.
func ParseReviewModeEnv(key string) (string, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return DefaultReviewMode, nil
	}
	mode := strings.ToLower(raw)
	switch mode {
	case "artifact", "draft", "auto":
		return mode, nil
	default:
		return "", fmt.Errorf("invalid %s=%q: must be artifact, draft, or auto", key, raw)
	}
}

// ValidateGitHubRepoSlug rejects empty, traversal, or query/fragment-bearing
// owner and repo segments before interpolating them into GitHub API paths.
func ValidateGitHubRepoSlug(owner, repo string) error {
	for _, item := range []struct {
		name, val string
	}{
		{"owner", owner},
		{"repo", repo},
	} {
		if item.val == "" || item.val == "." || item.val == ".." || !validGitHubSlugSegmentRE.MatchString(item.val) {
			return fmt.Errorf("invalid GitHub %s segment %q", item.name, item.val)
		}
	}
	return nil
}

// ParseGitHubRemoteURL extracts owner and repo from SSH or HTTPS git remote URLs.
func ParseGitHubRemoteURL(rawURL string) (string, string, error) {
	s := strings.TrimSpace(rawURL)
	s = strings.TrimRight(s, "/")
	if s == "" {
		return "", "", errors.New("empty git remote URL")
	}

	var path string
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", "", fmt.Errorf("parse remote URL %q: %w", rawURL, err)
		}
		path = strings.TrimPrefix(u.Path, "/")
	} else if idx := strings.Index(s, ":"); idx > 0 {
		path = strings.TrimPrefix(s[idx+1:], "/")
	} else {
		return "", "", fmt.Errorf("unsupported git remote URL %q", rawURL)
	}

	path = strings.TrimSuffix(path, ".git")
	path = strings.TrimRight(path, "/")
	parts := strings.Split(path, "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("cannot extract owner/repo from %q", rawURL)
	}
	if err := ValidateGitHubRepoSlug(parts[0], parts[1]); err != nil {
		return "", "", fmt.Errorf("cannot extract owner/repo from %q: %w", rawURL, err)
	}
	return parts[0], parts[1], nil
}

// ParseGitHubRepoSlug splits and validates an "owner/repo" GitHub repository slug.
func ParseGitHubRepoSlug(slug string) (string, string, error) {
	s := strings.TrimSpace(slug)
	owner, repo, ok := strings.Cut(s, "/")
	if !ok || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("invalid GitHub repository slug %q (expected owner/repo)", slug)
	}
	if err := ValidateGitHubRepoSlug(owner, repo); err != nil {
		return "", "", fmt.Errorf("invalid GitHub repository slug %q: %w", slug, err)
	}
	return owner, repo, nil
}

// ResolveRepoSlugFromGit resolves owner/repo strictly from repoDir's git origin remote,
// ignoring ambient GITHUB_REPOSITORY so multi-project operations stay isolated.
func ResolveRepoSlugFromGit(ctx context.Context, repoDir string) (string, string, error) {
	subCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(subCtx, "git", "-C", repoDir, "remote", "get-url", "origin")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
				return "", "", fmt.Errorf("git remote get-url origin: %w (%s)", err, stderr)
			}
		}
		return "", "", fmt.Errorf("git remote get-url origin: %w", err)
	}
	return ParseGitHubRemoteURL(string(out))
}

// ResolveRepoSlug resolves the GitHub owner/repo from GITHUB_REPOSITORY or origin remote.
func ResolveRepoSlug(ctx context.Context, repoDir string) (string, string, error) {
	if slug := strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")); slug != "" {
		return ParseGitHubRepoSlug(slug)
	}
	return ResolveRepoSlugFromGit(ctx, repoDir)
}
