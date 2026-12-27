package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// DeployCmdInstallPlugin is the pinned plugin copy-install script.
	DeployCmdInstallPlugin = "./install.sh"
	// DeployCmdInstallAutomation is the pinned automation sidecar install script.
	DeployCmdInstallAutomation = "./scripts/install_automation.sh"
	// DeployTestScript is the pinned pre-deploy verification script.
	DeployTestScript = "./scripts/test.sh"
	// PluginInstallMarkerName matches install.sh's ownership marker file.
	PluginInstallMarkerName = ".review-panel-installed-from"
)

// DefaultPluginInstallDir returns the default installed review-panel plugin directory.
func DefaultPluginInstallDir(homeDir string) string {
	return filepath.Join(homeDir, ".gemini", "config", "plugins", "review-panel")
}

// ValidatePinnedDeployCommands validates that every command is in the pinned
// post-merge deploy allowlist and returns deduplicated commands in canonical order.
func ValidatePinnedDeployCommands(cmds []string) ([]string, error) {
	needPlugin := false
	needAutomation := false
	for _, raw := range cmds {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		switch c {
		case DeployCmdInstallPlugin:
			needPlugin = true
		case DeployCmdInstallAutomation:
			needAutomation = true
		default:
			return nil, fmt.Errorf("unsupported deploy command %q (allowed: %s, %s)", c, DeployCmdInstallPlugin, DeployCmdInstallAutomation)
		}
	}
	var out []string
	if needPlugin {
		out = append(out, DeployCmdInstallPlugin)
	}
	if needAutomation {
		out = append(out, DeployCmdInstallAutomation)
	}
	return out, nil
}

// VerifyPluginInstallOwnership verifies that targetDir is either absent or
// owned by repoDir via install.sh's .review-panel-installed-from marker (or an
// owned legacy symlink matching install.sh migration rules).
func VerifyPluginInstallOwnership(repoDir, targetDir string) error {
	canonRepo, err := resolvePathWithSymlinks(repoDir)
	if err != nil {
		return fmt.Errorf("resolve repo path %q: %w", repoDir, err)
	}
	targetDir = strings.TrimSpace(targetDir)
	if targetDir == "" {
		return errors.New("plugin install target directory is required")
	}
	linfo, err := os.Lstat(targetDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat plugin target %s: %w", targetDir, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		dest, rerr := os.Readlink(targetDir)
		if rerr != nil {
			return fmt.Errorf("readlink %s: %w", targetDir, rerr)
		}
		if !filepath.IsAbs(dest) {
			return fmt.Errorf("refusing to deploy: %s is a symlink with non-absolute target %q (not %q)", targetDir, dest, canonRepo)
		}
		canonDest, cerr := resolvePathWithSymlinks(dest)
		if cerr != nil {
			canonDest = filepath.Clean(dest)
		}
		if canonDest != canonRepo {
			return fmt.Errorf("refusing to deploy: %s is a symlink pointing to %q (not %q)", targetDir, dest, canonRepo)
		}
		return nil
	}
	if !linfo.IsDir() {
		return fmt.Errorf("refusing to deploy: %s exists and is not a directory", targetDir)
	}
	markerPath := filepath.Join(targetDir, PluginInstallMarkerName)
	minfo, err := os.Lstat(markerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("refusing to deploy: %s exists without %s ownership marker", targetDir, PluginInstallMarkerName)
		}
		return fmt.Errorf("stat ownership marker %s: %w", markerPath, err)
	}
	if minfo.Mode()&os.ModeSymlink != 0 || !minfo.Mode().IsRegular() {
		return fmt.Errorf("refusing to deploy: %s must be a regular non-symlink file", markerPath)
	}
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return fmt.Errorf("read ownership marker %s: %w", markerPath, err)
	}
	owner := strings.TrimSpace(string(raw))
	if owner == "" {
		return fmt.Errorf("refusing to deploy: %s is empty", markerPath)
	}
	canonOwner, cerr := resolvePathWithSymlinks(owner)
	if cerr != nil {
		canonOwner = filepath.Clean(owner)
	}
	if canonOwner != canonRepo {
		return fmt.Errorf("refusing to deploy: %s is owned by %q (not %q)", targetDir, owner, canonRepo)
	}
	return nil
}

// DeployMainOptions configures DeployMain.
type DeployMainOptions struct {
	RepoDir   string
	TargetDir string
	Remote    string
	Branch    string
	Commands  []string
	All       bool
	SkipTests bool
	DryRun    bool
	Stdout    io.Writer
	Stderr    io.Writer
}

// DeployMainResult reports the outcome of a local sync and deploy from main.
type DeployMainResult struct {
	RepoDir        string   `json:"repo_dir"`
	Branch         string   `json:"branch"`
	OldHead        string   `json:"old_head"`
	NewHead        string   `json:"new_head"`
	Updated        bool     `json:"updated"`
	ChangedFiles   []string `json:"changed_files,omitempty"`
	TestsRan       bool     `json:"tests_ran"`
	DeployCommands []string `json:"deploy_commands,omitempty"`
	Executed       []string `json:"executed,omitempty"`
	DryRun         bool     `json:"dry_run,omitempty"`
}

func runGitCapture(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

func buildPinnedScriptEnv(base []string, repoDir string) []string {
	env := make([]string, 0, len(base)+1)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "REPO_DIR", "ENV_FILE", "PROJECT_NAME", "REGISTRY_FILE", "SIDECARS_DIR":
			continue
		}
		env = append(env, entry)
	}
	return append(env, "REPO_DIR="+repoDir)
}

func runPinnedScript(ctx context.Context, repoDir, relScript string, stdout, stderr io.Writer) error {
	scriptPath := filepath.Join(repoDir, filepath.FromSlash(strings.TrimPrefix(relScript, "./")))
	info, err := os.Lstat(scriptPath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", relScript, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular script %s", relScript)
	}
	cmd := exec.CommandContext(ctx, scriptPath)
	cmd.Dir = repoDir
	cmd.Env = buildPinnedScriptEnv(os.Environ(), repoDir)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", relScript, err)
	}
	return nil
}

func formatPostPullFailure(oldHead, newHead string, executed, remaining []string, cause error) error {
	var details []string
	if newHead != oldHead {
		details = append(details, fmt.Sprintf("HEAD already advanced %s..%s", oldHead, newHead))
	}
	if len(executed) > 0 {
		details = append(details, fmt.Sprintf("executed: %s", strings.Join(executed, ", ")))
	}
	if len(remaining) > 0 {
		details = append(details, fmt.Sprintf("re-run with: --commands %s", strings.Join(remaining, ",")))
	}
	if len(details) == 0 {
		return cause
	}
	return fmt.Errorf("%w (%s)", cause, strings.Join(details, "; "))
}

// DeployMain verifies that opts.RepoDir is a clean root checkout on main
// matching install.sh's ownership marker, fast-forwards main from origin,
// optionally runs ./scripts/test.sh, and executes the pinned deploy commands.
func DeployMain(ctx context.Context, opts DeployMainOptions) (*DeployMainResult, error) {
	if opts.All && len(opts.Commands) > 0 {
		return nil, errors.New("--all and --commands are mutually exclusive")
	}
	explicitCmds, err := ValidatePinnedDeployCommands(opts.Commands)
	if err != nil {
		return nil, err
	}
	if opts.All {
		explicitCmds = []string{DeployCmdInstallPlugin, DeployCmdInstallAutomation}
	}

	rawRepo := strings.TrimSpace(opts.RepoDir)
	if rawRepo == "" {
		return nil, errors.New("repository root directory is required")
	}
	canonRepo, err := resolvePathWithSymlinks(rawRepo)
	if err != nil {
		return nil, fmt.Errorf("resolve repo path %q: %w", rawRepo, err)
	}

	// Verify root checkout (not a subdirectory and not a linked git worktree).
	topLevel, err := runGitCapture(ctx, canonRepo, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("verify git repository root: %w", err)
	}
	canonTop, err := resolvePathWithSymlinks(topLevel)
	if err != nil {
		return nil, fmt.Errorf("resolve git toplevel %q: %w", topLevel, err)
	}
	if canonTop != canonRepo {
		return nil, fmt.Errorf("refusing to deploy: %s is not the repository root (%s)", canonRepo, canonTop)
	}
	gitEntry, err := os.Lstat(filepath.Join(canonRepo, ".git"))
	if err != nil {
		return nil, fmt.Errorf("stat .git in %s: %w", canonRepo, err)
	}
	if !gitEntry.IsDir() {
		return nil, fmt.Errorf("refusing to deploy from a linked git worktree (%s/.git is not a directory); run from the root main checkout", canonRepo)
	}

	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = "main"
	}
	remote := strings.TrimSpace(opts.Remote)
	if remote == "" {
		remote = "origin"
	}

	// Verify current branch is main (fail closed on detached HEAD or any other branch).
	curBranch, err := runGitCapture(ctx, canonRepo, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("refusing to deploy: checkout %s is not on branch %q (detached HEAD or unborn branch)", canonRepo, branch)
	}
	if curBranch != branch {
		return nil, fmt.Errorf("refusing to deploy: checkout %s is on branch %q, expected %q", canonRepo, curBranch, branch)
	}

	// Verify clean working tree.
	statusOut, err := runGitCapture(ctx, canonRepo, "status", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("check working tree cleanliness: %w", err)
	}
	if statusOut != "" {
		return nil, fmt.Errorf("refusing to deploy: checkout %s has uncommitted or untracked changes", canonRepo)
	}

	// Verify install.sh ownership marker before mutating local main.
	targetDir := strings.TrimSpace(opts.TargetDir)
	if targetDir == "" {
		homeDir, herr := os.UserHomeDir()
		if herr != nil {
			return nil, fmt.Errorf("resolve home directory for plugin ownership check: %w", herr)
		}
		if strings.TrimSpace(homeDir) == "" {
			return nil, errors.New("resolve home directory for plugin ownership check: empty home directory")
		}
		targetDir = DefaultPluginInstallDir(homeDir)
	}
	if err := VerifyPluginInstallOwnership(canonRepo, targetDir); err != nil {
		return nil, err
	}

	oldHead, err := runGitCapture(ctx, canonRepo, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("read HEAD commit: %w", err)
	}

	res := &DeployMainResult{
		RepoDir:        canonRepo,
		Branch:         curBranch,
		OldHead:        oldHead,
		NewHead:        oldHead,
		DeployCommands: explicitCmds,
		DryRun:         opts.DryRun,
	}
	if opts.DryRun {
		return res, nil
	}

	// Fast-forward local main from remote.
	if _, err := runGitCapture(ctx, canonRepo, "pull", "--ff-only", remote, branch); err != nil {
		return nil, fmt.Errorf("fast-forward %s/%s failed: %w", remote, branch, err)
	}
	newHead, err := runGitCapture(ctx, canonRepo, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("read updated HEAD commit: %w", err)
	}
	res.NewHead = newHead
	res.Updated = newHead != oldHead

	if res.Updated {
		diffOut, err := runGitCapture(ctx, canonRepo, "diff", "--name-only", "--no-renames", oldHead+".."+newHead)
		if err != nil {
			return res, formatPostPullFailure(oldHead, newHead, nil, explicitCmds, fmt.Errorf("inspect pulled changes (%s..%s): %w", oldHead, newHead, err))
		}
		for _, line := range strings.Split(diffOut, "\n") {
			name := strings.TrimSpace(line)
			if name == "" {
				continue
			}
			res.ChangedFiles = append(res.ChangedFiles, name)
		}
		if len(explicitCmds) == 0 {
			res.DeployCommands = DetectDeployCommandsForPaths(res.ChangedFiles)
		}
	}

	if len(res.DeployCommands) == 0 {
		return res, nil
	}

	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}

	if !opts.SkipTests {
		if err := runPinnedScript(ctx, canonRepo, DeployTestScript, stdout, stderr); err != nil {
			return res, formatPostPullFailure(oldHead, newHead, res.Executed, res.DeployCommands, err)
		}
		res.TestsRan = true
	}

	for i, cmdStr := range res.DeployCommands {
		if err := runPinnedScript(ctx, canonRepo, cmdStr, stdout, stderr); err != nil {
			return res, formatPostPullFailure(oldHead, newHead, res.Executed, res.DeployCommands[i:], err)
		}
		res.Executed = append(res.Executed, cmdStr)
	}
	return res, nil
}
