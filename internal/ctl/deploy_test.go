package ctl

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

type deployTestFixture struct {
	remoteDir string
	repoDir   string
	pusherDir string
	targetDir string
	logFile   string
}

func setupDeployFixture(t *testing.T) *deployTestFixture {
	t.Helper()
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "remote.git")
	repoDir := filepath.Join(tmp, "repo")
	pusherDir := filepath.Join(tmp, "pusher")
	targetDir := filepath.Join(tmp, "home", ".gemini", "config", "plugins", "review-panel")
	logFile := filepath.Join(tmp, "deploy.log")

	runGitTest(t, tmp, "init", "--bare", "--initial-branch=main", remoteDir)
	runGitTest(t, tmp, "clone", remoteDir, pusherDir)
	runGitTest(t, pusherDir, "checkout", "-B", "main")

	writeExec := func(rel, body string) {
		p := filepath.Join(pusherDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec("scripts/test.sh", "#!/bin/sh\nprintf 'test\\n' >> '"+logFile+"'\n")
	writeExec("install.sh", "#!/bin/sh\nprintf 'install\\n' >> '"+logFile+"'\n")
	writeExec("scripts/install_automation.sh", "#!/bin/sh\nprintf 'install_automation\\n' >> '"+logFile+"'\n")
	if err := os.WriteFile(filepath.Join(pusherDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, pusherDir, "add", ".")
	runGitTest(t, pusherDir, "commit", "-m", "initial")
	runGitTest(t, pusherDir, "push", "-u", "origin", "main")

	runGitTest(t, tmp, "clone", remoteDir, repoDir)
	runGitTest(t, repoDir, "checkout", "main")

	canonRepo, err := resolvePathWithSymlinks(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, PluginInstallMarkerName), []byte(canonRepo+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	return &deployTestFixture{
		remoteDir: remoteDir,
		repoDir:   repoDir,
		pusherDir: pusherDir,
		targetDir: targetDir,
		logFile:   logFile,
	}
}

func (f *deployTestFixture) pushCommit(t *testing.T, relPath, content, msg string) {
	t.Helper()
	full := filepath.Join(f.pusherDir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, f.pusherDir, "add", relPath)
	runGitTest(t, f.pusherDir, "commit", "-m", msg)
	runGitTest(t, f.pusherDir, "push", "origin", "main")
}

func (f *deployTestFixture) readLog(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(f.logFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func (f *deployTestFixture) resetLog(t *testing.T) {
	t.Helper()
	_ = os.Remove(f.logFile)
}

func TestValidatePinnedDeployCommands(t *testing.T) {
	got, err := ValidatePinnedDeployCommands([]string{"./scripts/install_automation.sh", " ./install.sh ", "./install.sh", ""})
	if err != nil {
		t.Fatalf("ValidatePinnedDeployCommands valid: %v", err)
	}
	want := []string{DeployCmdInstallPlugin, DeployCmdInstallAutomation}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, bad := range []string{"./evil.sh", "rm -rf /", "./install.sh && id", "sh -c ./install.sh"} {
		if _, err := ValidatePinnedDeployCommands([]string{bad}); err == nil {
			t.Errorf("expected error for unsupported command %q", bad)
		}
	}
}

func TestVerifyPluginInstallOwnership(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "repo")
	foreignDir := filepath.Join(tmp, "foreign")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(foreignDir, 0o755); err != nil {
		t.Fatal(err)
	}
	canonRepo, err := resolvePathWithSymlinks(repoDir)
	if err != nil {
		t.Fatal(err)
	}

	// Absent target is allowed (fresh install from clean root main).
	absent := filepath.Join(tmp, "absent")
	if err := VerifyPluginInstallOwnership(repoDir, absent); err != nil {
		t.Fatalf("absent target should pass: %v", err)
	}

	// Owned directory passes.
	owned := filepath.Join(tmp, "owned")
	if err := os.MkdirAll(owned, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(owned, PluginInstallMarkerName), []byte(canonRepo+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPluginInstallOwnership(repoDir, owned); err != nil {
		t.Fatalf("owned target should pass: %v", err)
	}

	// Foreign-owned directory fails closed.
	foreignTarget := filepath.Join(tmp, "foreign-target")
	if err := os.MkdirAll(foreignTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreignTarget, PluginInstallMarkerName), []byte(foreignDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPluginInstallOwnership(repoDir, foreignTarget); err == nil || !strings.Contains(err.Error(), "owned by") {
		t.Fatalf("expected foreign-owned rejection, got %v", err)
	}

	// Unmanaged directory (missing marker) fails closed.
	unmanaged := filepath.Join(tmp, "unmanaged")
	if err := os.MkdirAll(unmanaged, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPluginInstallOwnership(repoDir, unmanaged); err == nil || !strings.Contains(err.Error(), PluginInstallMarkerName) {
		t.Fatalf("expected unmanaged dir rejection, got %v", err)
	}

	// Symlinked marker fails closed.
	symMarkerDir := filepath.Join(tmp, "sym-marker-dir")
	if err := os.MkdirAll(symMarkerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realMarker := filepath.Join(tmp, "real-marker")
	if err := os.WriteFile(realMarker, []byte(canonRepo+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realMarker, filepath.Join(symMarkerDir, PluginInstallMarkerName)); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPluginInstallOwnership(repoDir, symMarkerDir); err == nil || !strings.Contains(err.Error(), "regular non-symlink") {
		t.Fatalf("expected symlink marker rejection, got %v", err)
	}

	// Foreign symlink fails closed; relative symlink fails closed; owned absolute symlink passes.
	foreignLink := filepath.Join(tmp, "foreign-link")
	if err := os.Symlink(foreignDir, foreignLink); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPluginInstallOwnership(repoDir, foreignLink); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected foreign symlink rejection, got %v", err)
	}
	relLink := filepath.Join(tmp, "rel-link")
	if err := os.Symlink("repo", relLink); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPluginInstallOwnership(repoDir, relLink); err == nil || !strings.Contains(err.Error(), "non-absolute") {
		t.Fatalf("expected relative symlink rejection, got %v", err)
	}
	ownedLink := filepath.Join(tmp, "owned-link")
	if err := os.Symlink(repoDir, ownedLink); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPluginInstallOwnership(repoDir, ownedLink); err != nil {
		t.Fatalf("owned symlink should pass: %v", err)
	}
}

func TestDeployMainGuards(t *testing.T) {
	ctx := context.Background()
	f := setupDeployFixture(t)

	// --all and --commands mutually exclusive.
	if _, err := DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
		All:       true,
		Commands:  []string{DeployCmdInstallPlugin},
	}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected --all + --commands error, got %v", err)
	}

	// Subdirectory rejected.
	subDir := filepath.Join(f.repoDir, "scripts")
	if _, err := DeployMain(ctx, DeployMainOptions{RepoDir: subDir, TargetDir: f.targetDir}); err == nil || !strings.Contains(err.Error(), "not the repository root") {
		t.Fatalf("expected subdirectory rejection, got %v", err)
	}

	// Linked git worktree rejected even when clean.
	wtDir := filepath.Join(t.TempDir(), "wt")
	runGitTest(t, f.repoDir, "worktree", "add", "-b", "auto/issue-30", wtDir, "main")
	if _, err := DeployMain(ctx, DeployMainOptions{RepoDir: wtDir, TargetDir: f.targetDir}); err == nil || !strings.Contains(err.Error(), "linked git worktree") {
		t.Fatalf("expected linked worktree rejection, got %v", err)
	}
	runGitTest(t, f.repoDir, "worktree", "remove", wtDir)

	// Non-main branch rejected.
	runGitTest(t, f.repoDir, "checkout", "-b", "feature/test")
	if _, err := DeployMain(ctx, DeployMainOptions{RepoDir: f.repoDir, TargetDir: f.targetDir}); err == nil || !strings.Contains(err.Error(), `expected "main"`) {
		t.Fatalf("expected non-main branch rejection, got %v", err)
	}

	// Detached HEAD rejected.
	headSHA := runGitTest(t, f.repoDir, "rev-parse", "HEAD")
	runGitTest(t, f.repoDir, "checkout", "--detach", headSHA)
	if _, err := DeployMain(ctx, DeployMainOptions{RepoDir: f.repoDir, TargetDir: f.targetDir}); err == nil || !strings.Contains(err.Error(), "detached HEAD") {
		t.Fatalf("expected detached HEAD rejection, got %v", err)
	}
	runGitTest(t, f.repoDir, "checkout", "main")

	// Dirty tracked file rejected.
	readmePath := filepath.Join(f.repoDir, "README.md")
	if err := os.WriteFile(readmePath, []byte("# modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := DeployMain(ctx, DeployMainOptions{RepoDir: f.repoDir, TargetDir: f.targetDir}); err == nil || !strings.Contains(err.Error(), "uncommitted or untracked") {
		t.Fatalf("expected dirty tracked rejection, got %v", err)
	}
	runGitTest(t, f.repoDir, "checkout", "--", "README.md")

	// Untracked file rejected.
	untracked := filepath.Join(f.repoDir, "scratch.txt")
	if err := os.WriteFile(untracked, []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := DeployMain(ctx, DeployMainOptions{RepoDir: f.repoDir, TargetDir: f.targetDir}); err == nil || !strings.Contains(err.Error(), "uncommitted or untracked") {
		t.Fatalf("expected untracked file rejection, got %v", err)
	}
	_ = os.Remove(untracked)

	// Foreign ownership marker rejected before pulling.
	f.pushCommit(t, "skills/code-review/SKILL.md", "updated\n", "update skill")
	beforeHead := runGitTest(t, f.repoDir, "rev-parse", "HEAD")
	foreignTarget := filepath.Join(t.TempDir(), "foreign")
	if err := os.MkdirAll(foreignTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreignTarget, PluginInstallMarkerName), []byte("/some/other/repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := DeployMain(ctx, DeployMainOptions{RepoDir: f.repoDir, TargetDir: foreignTarget}); err == nil || !strings.Contains(err.Error(), "owned by") {
		t.Fatalf("expected ownership failure, got %v", err)
	}
	if afterHead := runGitTest(t, f.repoDir, "rev-parse", "HEAD"); afterHead != beforeHead {
		t.Fatalf("HEAD mutated despite ownership rejection: %s -> %s", beforeHead, afterHead)
	}
	if log := f.readLog(t); len(log) != 0 {
		t.Fatalf("expected no scripts executed on guard failures, got %v", log)
	}
}

func TestDeployMainFFOnlyAndPinnedExecution(t *testing.T) {
	ctx := context.Background()
	f := setupDeployFixture(t)

	// 1. Dry-run validates guards without pulling or executing scripts.
	f.pushCommit(t, "README.md", "# docs only\n", "docs change")
	beforeHead := runGitTest(t, f.repoDir, "rev-parse", "HEAD")
	res, err := DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
		DryRun:    true,
	})
	if err != nil || !res.DryRun || res.Updated || res.OldHead != beforeHead || res.NewHead != beforeHead {
		t.Fatalf("dry-run = (%+v, %v)", res, err)
	}
	if got := runGitTest(t, f.repoDir, "rev-parse", "HEAD"); got != beforeHead {
		t.Fatalf("dry-run mutated HEAD: %s -> %s", beforeHead, got)
	}

	// 2. Docs-only fast-forward updates main and runs zero deploy scripts.
	res, err = DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
	})
	if err != nil || !res.Updated || len(res.DeployCommands) != 0 || len(res.Executed) != 0 || res.TestsRan {
		t.Fatalf("docs-only deploy = (%+v, %v)", res, err)
	}
	if log := f.readLog(t); len(log) != 0 {
		t.Fatalf("expected no scripts for docs-only pull, got %v", log)
	}

	// 3. Plugin-only change runs ./scripts/test.sh and ./install.sh (not install_automation.sh).
	f.pushCommit(t, "skills/code-review/SKILL.md", "v2\n", "update skill")
	res, err = DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
	})
	if err != nil || !res.Updated || !res.TestsRan || !reflect.DeepEqual(res.Executed, []string{DeployCmdInstallPlugin}) {
		t.Fatalf("plugin-only deploy = (%+v, %v)", res, err)
	}
	if got := f.readLog(t); !reflect.DeepEqual(got, []string{"test", "install"}) {
		t.Fatalf("plugin-only script log = %v, want [test install]", got)
	}

	// 4. Go/automation change runs ./scripts/test.sh, ./install.sh, and ./scripts/install_automation.sh.
	f.resetLog(t)
	f.pushCommit(t, "internal/ctl/deploy.go", "package ctl\n", "update ctl")
	res, err = DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
	})
	wantBoth := []string{DeployCmdInstallPlugin, DeployCmdInstallAutomation}
	if err != nil || !res.Updated || !res.TestsRan || !reflect.DeepEqual(res.Executed, wantBoth) {
		t.Fatalf("ctl deploy = (%+v, %v)", res, err)
	}
	if got := f.readLog(t); !reflect.DeepEqual(got, []string{"test", "install", "install_automation"}) {
		t.Fatalf("ctl script log = %v", got)
	}

	// 4b. Moving a file out of skills/ still detects ./install.sh (--no-renames).
	f.resetLog(t)
	if err := os.MkdirAll(filepath.Join(f.pusherDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, f.pusherDir, "mv", "skills/code-review/SKILL.md", "docs/moved-skill.md")
	runGitTest(t, f.pusherDir, "commit", "-m", "move skill to docs")
	runGitTest(t, f.pusherDir, "push", "origin", "main")
	res, err = DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
	})
	if err != nil || !res.Updated || !reflect.DeepEqual(res.Executed, []string{DeployCmdInstallPlugin}) {
		t.Fatalf("rename out of skills/ deploy = (%+v, %v)", res, err)
	}
	if got := f.readLog(t); !reflect.DeepEqual(got, []string{"test", "install"}) {
		t.Fatalf("rename script log = %v, want [test install]", got)
	}

	// 5. Already up-to-date runs nothing by default, and respects All + SkipTests when requested.
	f.resetLog(t)
	res, err = DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
	})
	if err != nil || res.Updated || len(res.Executed) != 0 {
		t.Fatalf("already up-to-date = (%+v, %v)", res, err)
	}
	res, err = DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
		All:       true,
		SkipTests: true,
	})
	if err != nil || res.Updated || res.TestsRan || !reflect.DeepEqual(res.Executed, wantBoth) {
		t.Fatalf("explicit All+SkipTests = (%+v, %v)", res, err)
	}
	if got := f.readLog(t); !reflect.DeepEqual(got, []string{"install", "install_automation"}) {
		t.Fatalf("SkipTests script log = %v", got)
	}

	// 6. Failing ./scripts/test.sh aborts before running install scripts and returns partial result + recovery hint.
	f.resetLog(t)
	testScriptPath := filepath.Join(f.pusherDir, "scripts", "test.sh")
	if err := os.WriteFile(testScriptPath, []byte("#!/bin/sh\nprintf 'test-fail\\n' >> '"+f.logFile+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, f.pusherDir, "add", "scripts/test.sh")
	runGitTest(t, f.pusherDir, "commit", "-m", "break tests")
	runGitTest(t, f.pusherDir, "push", "origin", "main")
	f.pushCommit(t, "plugin.json", "{}\n", "touch plugin")
	var outBuf bytes.Buffer
	partial, err := DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
		Stdout:    &outBuf,
		Stderr:    &outBuf,
	})
	if err == nil || !strings.Contains(err.Error(), "./scripts/test.sh failed") ||
		!strings.Contains(err.Error(), "HEAD already advanced") ||
		!strings.Contains(err.Error(), "--commands ./install.sh") {
		t.Fatalf("expected test.sh failure with recovery hint, got %v", err)
	}
	if partial == nil || !partial.Updated || partial.OldHead == partial.NewHead || partial.TestsRan {
		t.Fatalf("expected partial DeployMainResult on post-pull failure, got %+v", partial)
	}
	if got := f.readLog(t); !reflect.DeepEqual(got, []string{"test-fail"}) {
		t.Fatalf("expected install scripts skipped on test failure, got %v", got)
	}

	// 7. Diverged local main (cannot fast-forward) fails closed without running scripts.
	f.resetLog(t)
	if err := os.WriteFile(filepath.Join(f.repoDir, "local-diverge.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, f.repoDir, "add", "local-diverge.txt")
	runGitTest(t, f.repoDir, "commit", "-m", "local diverged commit")
	f.pushCommit(t, "skills/doc-review/SKILL.md", "remote diverge\n", "remote diverged commit")
	if _, err := DeployMain(ctx, DeployMainOptions{
		RepoDir:   f.repoDir,
		TargetDir: f.targetDir,
	}); err == nil || !strings.Contains(err.Error(), "fast-forward") {
		t.Fatalf("expected ff-only failure on diverged main, got %v", err)
	}
	if log := f.readLog(t); len(log) != 0 {
		t.Fatalf("expected no scripts executed on ff-only failure, got %v", log)
	}
}

func TestBuildPinnedScriptEnv(t *testing.T) {
	got := buildPinnedScriptEnv([]string{
		"PATH=/usr/bin",
		"REPO_DIR=/tmp/worktree",
		"ENV_FILE=/tmp/evil.env",
		"PROJECT_NAME=other",
		"REGISTRY_FILE=/tmp/other.json",
		"SIDECARS_DIR=/tmp/sidecars",
		"HOME=/Users/demo",
	}, "/path/to/main")
	want := []string{"PATH=/usr/bin", "HOME=/Users/demo", "REPO_DIR=/path/to/main"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildPinnedScriptEnv() = %v, want %v", got, want)
	}
}

func TestDetectDeployCommandsForEmbeddedIssueWorker(t *testing.T) {
	if got := DetectDeployCommandsForPaths([]string{"embed.go"}); !reflect.DeepEqual(got, []string{DeployCmdInstallPlugin, DeployCmdInstallAutomation}) {
		t.Fatalf("embed.go deploy cmds = %v", got)
	}
	if got := DetectDeployCommandsForPaths([]string{"shared/issue-worker.md"}); !reflect.DeepEqual(got, []string{DeployCmdInstallPlugin, DeployCmdInstallAutomation}) {
		t.Fatalf("shared/issue-worker.md deploy cmds = %v", got)
	}
}
