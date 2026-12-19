package autoworker

import (
	"bufio"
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

var validGitHubSlugSegmentRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

const (
	DefaultMinQuota5H      = 0.25
	DefaultMinQuotaWeekly  = 0.20
	DefaultMaxReviewRounds = 2
	DefaultReviewMode      = "artifact"
	DefaultGHBin           = "/opt/homebrew/bin/gh"
	DefaultModel           = "gemini-pro-orchestrator-neon"
	AgentMarker            = "<!-- review-panel-agent -->"
	LabelReviewInProgress  = "agent:review-in-progress"
	LabelNeedsHumanReview  = "needs-human-review"
	PinnedConfigFilename   = "config.env"
)

// PinnedConfig represents an optional sidecar-local config.env installed next
// to the autoworker binary, outside agent-writable repository paths.
type PinnedConfig struct {
	Path   string
	Exists bool
	Vars   map[string]string
}

// LoadPinnedConfigNearExecutable loads <dir(exePath)>/config.env when present,
// opening with O_NOFOLLOW and rejecting symlinks, non-regular files, wrong UID
// ownership, and group/world-writable modes.
func LoadPinnedConfigNearExecutable(exePath string) (*PinnedConfig, error) {
	cfgPath := filepath.Join(filepath.Dir(exePath), PinnedConfigFilename)
	f, err := os.OpenFile(cfgPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &PinnedConfig{Path: cfgPath, Exists: false, Vars: map[string]string{}}, nil
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("refusing symlink pinned config %q", cfgPath)
		}
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular pinned config %q", cfgPath)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Getuid()) {
		return nil, fmt.Errorf("pinned config %q is not owned by current user", cfgPath)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("pinned config %q must not be group- or world-writable (mode %04o)", cfgPath, info.Mode().Perm())
	}
	vars, err := parseEnvReader(cfgPath, f)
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

// LoadAutomationEnv loads optional ENV_FILE or <repoDir>/local/automation.env
// without overwriting non-empty caller-supplied environment variables.
func LoadAutomationEnv(repoDir string) error {
	envFile := os.Getenv("ENV_FILE")
	if envFile == "" {
		envFile = filepath.Join(repoDir, "local", "automation.env")
	}
	values, err := ParseEnvFile(envFile)
	if err != nil {
		return err
	}
	return ApplyEnvDefaults(values, os.LookupEnv, os.Setenv)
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

// ParseReviewModeEnv parses PR_REVIEW_MODE (artifact, draft, or auto), defaulting to artifact.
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

// ResolveRepoSlug resolves the GitHub owner/repo from GITHUB_REPOSITORY or origin remote.
func ResolveRepoSlug(ctx context.Context, repoDir string) (string, string, error) {
	if slug := strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")); slug != "" {
		parts := strings.Split(slug, "/")
		if len(parts) != 2 {
			return "", "", fmt.Errorf("invalid GITHUB_REPOSITORY=%q", slug)
		}
		if err := ValidateGitHubRepoSlug(parts[0], parts[1]); err != nil {
			return "", "", fmt.Errorf("invalid GITHUB_REPOSITORY=%q: %w", slug, err)
		}
		return parts[0], parts[1], nil
	}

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
