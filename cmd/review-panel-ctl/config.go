package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"review-panel/internal/ctl"
)

var nonPrivilegedReviewerGateEnvKeys = []string{
	"PR_REVIEW_DRY_RUN",
}

var nonPrivilegedWatcherEnvKeys = []string{
	"PR_WATCH_DRY_RUN",
}

var nonPrivilegedNeedsHumanEnvKeys = []string{
	"NEEDS_HUMAN_DRY_RUN",
}

var nonPrivilegedParkedAuditEnvKeys = []string{
	"PARKED_AUDIT_DRY_RUN",
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func resolveHomeDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		return "", fmt.Errorf("resolve home directory: empty home path")
	}
	return homeDir, nil
}

func augmentProcessPath() (string, error) {
	homeDir, err := resolveHomeDir()
	if err != nil {
		return "", err
	}
	_ = os.Setenv("PATH", ctl.AugmentedPath(homeDir, os.Getenv("PATH")))
	return homeDir, nil
}

func resolveRegistryPath(flagVal string) (string, error) {
	if s := strings.TrimSpace(flagVal); s != "" {
		return s, nil
	}
	homeDir, err := resolveHomeDir()
	if err != nil {
		return "", err
	}
	return ctl.ResolveDefaultRegistryPath(homeDir), nil
}

func resolveSidecarsDir(flagVal string) (string, error) {
	if s := strings.TrimSpace(flagVal); s != "" {
		return s, nil
	}
	homeDir, err := resolveHomeDir()
	if err != nil {
		return "", err
	}
	return ctl.DefaultSidecarsDir(homeDir), nil
}

func configuredStateDir() (string, error) {
	raw := strings.TrimSpace(os.Getenv("REVIEW_PANEL_CTL_STATE_DIR"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("AUTOWORKER_STATE_DIR"))
	}
	return ctl.NormalizeStateDirName(raw, ctl.DefaultStateDir)
}

func configuredLabels() ctl.LabelsConfig {
	return (ctl.LabelsConfig{
		Approved:         os.Getenv("LABEL_APPROVED"),
		InProgress:       os.Getenv("LABEL_IN_PROGRESS"),
		PRReady:          os.Getenv("LABEL_PR_READY"),
		NeedsHuman:       os.Getenv("LABEL_NEEDS_HUMAN"),
		ReviewInProgress: os.Getenv("LABEL_REVIEW_IN_PROGRESS"),
		NeedsHumanReview: os.Getenv("LABEL_NEEDS_HUMAN_REVIEW"),
		SpecReady:        os.Getenv("LABEL_SPEC_READY"),
		Parked:           os.Getenv("LABEL_PARKED"),
	}).WithDefaults()
}

func configuredAgentMarker() string {
	return envOrDefault("AGENT_MARKER", ctl.DefaultAgentMarker)
}

func configuredReviewerMarkerPrefix() string {
	return envOrDefault("REVIEWER_MARKER_PREFIX", ctl.DefaultReviewerMarkerPrefix)
}

func configuredBranchPrefix() (string, error) {
	return ctl.ValidateBranchPrefix(envOrDefault("BRANCH_PREFIX", ctl.DefaultBranchPrefix))
}

func configuredGitHubIdentity() ctl.GitHubIdentityConfig {
	return ctl.GitHubIdentityConfig{
		ClientID:       strings.TrimSpace(os.Getenv("GITHUB_APP_CLIENT_ID")),
		InstallationID: strings.TrimSpace(os.Getenv("GITHUB_APP_INSTALLATION_ID")),
		PrivateKeyPath: strings.TrimSpace(os.Getenv("GITHUB_APP_PRIVATE_KEY_PATH")),
		TokenEnv:       strings.TrimSpace(os.Getenv("GITHUB_TOKEN_ENV")),
		BotLogin:       strings.TrimSpace(os.Getenv("GITHUB_BOT_LOGIN")),
	}
}

func mergeAllowedAuthors(base []string, extraLogin string) []string {
	extra := strings.TrimSpace(extraLogin)
	if extra == "" {
		return base
	}
	for _, existing := range base {
		if strings.EqualFold(strings.TrimSpace(existing), extra) {
			return base
		}
	}
	out := make([]string, len(base), len(base)+1)
	copy(out, base)
	return append(out, extra)
}

type roleConfigOptions struct {
	nonPrivKeys       []string
	loadUnpinnedQuota bool
	chdir             bool
}

// loadPinnedRoleConfig enforces sibling 0600 config.env fail-closed (requiring
// REVIEW_PANEL_CTL_ALLOW_UNPINNED=1, or legacy AUTOWORKER_ALLOW_UNPINNED=1, when absent) and rejects --repo mismatches.
func loadPinnedRoleConfig(repoFlag string, role string, opts roleConfigOptions) (string, string, error) {
	homeDir, err := augmentProcessPath()
	if err != nil {
		return "", "", err
	}
	exePath, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("resolve executable path: %w", err)
	}
	pinned, err := ctl.LoadPinnedConfigNearExecutable(exePath)
	if err != nil {
		return "", "", err
	}
	allowUnpinned := os.Getenv("REVIEW_PANEL_CTL_ALLOW_UNPINNED") == "1" || os.Getenv("AUTOWORKER_ALLOW_UNPINNED") == "1"
	if !pinned.Exists && !allowUnpinned {
		return "", "", fmt.Errorf("missing pinned config %s (run review-panel-ctl install or ./scripts/install_automation.sh from main, or set REVIEW_PANEL_CTL_ALLOW_UNPINNED=1 for local dev)", pinned.Path)
	}
	if pinned.Exists && strings.TrimSpace(pinned.Vars["PINNED_REPO_DIR"]) == "" {
		return "", "", fmt.Errorf("pinned config %s is missing PINNED_REPO_DIR", pinned.Path)
	}
	requested := strings.TrimSpace(repoFlag)
	if requested == "" {
		requested = strings.TrimSpace(os.Getenv("REPO_DIR"))
	}
	repoDir, err := ctl.ResolveAuthorizedRepoDir(pinned.Vars["PINNED_REPO_DIR"], requested)
	if err != nil {
		return "", "", err
	}
	var allow []string
	if len(opts.nonPrivKeys) > 0 {
		allow = append(allow, opts.nonPrivKeys...)
	}
	if !pinned.Exists && opts.loadUnpinnedQuota {
		// In explicit local-dev unpinned mode, allow quota env defaults too.
		allow = append(allow, "MIN_QUOTA_5H", "MIN_QUOTA_WEEKLY")
	}
	if len(allow) > 0 {
		if err := ctl.LoadNonPrivilegedAutomationEnv(repoDir, allow); err != nil {
			return "", "", err
		}
	}
	if pinned.Exists {
		if strings.TrimSpace(pinned.Vars["REVIEW_PANEL_CTL_STATE_DIR"]) == "" && strings.TrimSpace(pinned.Vars["AUTOWORKER_STATE_DIR"]) != "" {
			pinned.Vars["REVIEW_PANEL_CTL_STATE_DIR"] = pinned.Vars["AUTOWORKER_STATE_DIR"]
		}
		_ = os.Unsetenv("AUTOWORKER_STATE_DIR")
		if err := ctl.ApplyPinnedEnv(pinned.Vars, ctl.PrivilegedEnvKeys(role), os.Setenv, os.Unsetenv); err != nil {
			return "", "", err
		}
	}
	if opts.chdir {
		if err := os.Chdir(repoDir); err != nil {
			return "", "", fmt.Errorf("chdir %s: %w", repoDir, err)
		}
	}
	return homeDir, repoDir, nil
}

func initReviewerActionContext(repoFlag string) (string, error) {
	_, repoDir, err := loadPinnedRoleConfig(repoFlag, ctl.RolePRReviewer, roleConfigOptions{})
	return repoDir, err
}

func allowedReviewScratchRoots(repoDir, stateDir string) []string {
	roots := []string{
		filepath.Join(repoDir, stateDir, "review-scratch"),
	}
	if custom := strings.TrimSpace(os.Getenv("PR_REVIEW_SCRATCH_DIR")); custom != "" {
		if !filepath.IsAbs(custom) {
			custom = filepath.Join(repoDir, custom)
		}
		roots = append(roots, filepath.Clean(custom))
	}
	appData := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR"))
	convID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	if appData != "" && convID != "" && !strings.Contains(convID, string(os.PathSeparator)) && convID != "." && convID != ".." {
		roots = append(roots, filepath.Join(appData, "brain", convID, "scratch"))
	}
	return roots
}

func loadQuotaThresholds() (float64, float64, error) {
	min5h, err := ctl.ParseFloatEnv("MIN_QUOTA_5H", ctl.DefaultMinQuota5H)
	if err != nil {
		return 0, 0, err
	}
	minWeekly, err := ctl.ParseFloatEnv("MIN_QUOTA_WEEKLY", ctl.DefaultMinQuotaWeekly)
	if err != nil {
		return 0, 0, err
	}
	return min5h, minWeekly, nil
}

func loadNeedsHumanQuotaThresholds() (float64, float64, error) {
	min5h, err := ctl.ParseFloatEnv("MIN_QUOTA_5H", ctl.DefaultNeedsHumanMinQuota5H)
	if err != nil {
		return 0, 0, err
	}
	minWeekly, err := ctl.ParseFloatEnv("MIN_QUOTA_WEEKLY", ctl.DefaultNeedsHumanMinQuotaWeekly)
	if err != nil {
		return 0, 0, err
	}
	return min5h, minWeekly, nil
}

func newGitHubClientWithActor(ctx context.Context, owner, repo, ghBin string) (*ctl.GitHubClient, string, error) {
	creds, err := ctl.ResolveGitHubCredentials(ctx, ctl.GitHubCredentialOptions{
		Identity: configuredGitHubIdentity(),
		GHBin:    ghBin,
	})
	if err != nil {
		return nil, "", err
	}
	return &ctl.GitHubClient{
		Owner: owner,
		Repo:  repo,
		Token: creds.Token,
	}, creds.ActorLogin, nil
}

func newGitHubClientForRepo(ctx context.Context, repoDir, ghBin string) (*ctl.GitHubClient, string, error) {
	owner, repo, err := ctl.ResolveRepoSlug(ctx, repoDir)
	if err != nil {
		return nil, "", err
	}
	return newGitHubClientWithActor(ctx, owner, repo, ghBin)
}

func warnMissingLSEnv(stderr io.Writer, prefix, lsAddr, csrfToken, skipped string) {
	if missing := ctl.MissingLSEnvVars(lsAddr, csrfToken); len(missing) > 0 {
		if stderr == nil {
			stderr = os.Stderr
		}
		fmt.Fprintf(stderr, "warn: %s: %s not set in sidecar environment; %s will be skipped.\n", prefix, strings.Join(missing, ", "), skipped)
	}
}

func execCommand(launchArgs []string) error {
	binPath, err := exec.LookPath(launchArgs[0])
	if err != nil {
		return fmt.Errorf("resolve %s: %w", launchArgs[0], err)
	}
	return syscall.Exec(binPath, launchArgs, os.Environ())
}
