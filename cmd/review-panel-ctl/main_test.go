package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"review-panel/internal/ctl"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func newTestLSClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Result(), nil
		}),
	}
}

func resolveGoBinary() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	if goroot := runtime.GOROOT(); goroot != "" {
		cand := filepath.Join(goroot, "bin", "go")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "/opt/homebrew/bin/go"
}

func buildTestCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "review-panel-ctl")
	cmd := exec.Command(resolveGoBinary(), "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	return bin
}

func TestCLIProjectInstallUninstallAndBlackoutGuard(t *testing.T) {
	bin := buildTestCLI(t)
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "repo")
	repo2Dir := filepath.Join(tmp, "repo2")
	badRepoDir := filepath.Join(tmp, "bad-repo")
	for _, d := range []string{repoDir, repo2Dir, badRepoDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// repo2 declares custom state_dir in .ctl.json for fleet --repo lookup.
	if err := os.WriteFile(filepath.Join(repo2Dir, ctl.RepoDefaultsFilename), []byte(`{"state_dir":".custom2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo2Dir, ".custom2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo2Dir, ".custom2", "pr-watches.json"), []byte(`{"watches":{"7":{"pr":7,"issue":2,"branch":"auto/issue-2","conversation_id":"conv-repo2"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Malformed .ctl.json must fail closed in fleet commands.
	if err := os.WriteFile(filepath.Join(badRepoDir, ctl.RepoDefaultsFilename), []byte(`{invalid`), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeGH := filepath.Join(tmp, "fake-gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\necho 'no gh auth' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	sidecarsDir := filepath.Join(tmp, "sidecars")
	regPath := filepath.Join(tmp, "projects.json")
	regJSON := `{
  "version": 1,
  "projects": {
    "demo": {
      "repo_dir": "` + repoDir + `",
      "github_repo": "owner/demo",
      "gh_bin": "` + fakeGH + `",
      "state_dir": ".demo",
      "min_quota_5h": 0.90,
      "verify_cmd": "go test ./...",
      "verify_access_grants": ["command(go test)"]
    },
    "shows": {
      "repo_dir": "` + repo2Dir + `",
      "github_repo": "owner/shows",
      "roles": {
        "needs_human": {
          "enabled": true
        }
      },
      "blackout": {
        "enabled": true,
        "calendar_id": "shows@example.com"
      }
    }
  }
}`
	if err := os.WriteFile(regPath, []byte(regJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	runEnv := func(env []string, exe string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(exe, args...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	run := func(args ...string) (string, error) {
		return runEnv(nil, bin, args...)
	}

	if out, err := run("project", "validate", "--registry", regPath); err != nil || !strings.Contains(out, "validated 2 project") {
		t.Fatalf("project validate = (%q, %v)", out, err)
	}
	if out, err := run("project", "list", "--registry", regPath, "--json"); err != nil || !strings.Contains(out, `"pr_review_mode": "artifact"`) || !strings.Contains(out, `"max_pending_reviews": 0`) || !strings.Contains(out, `"max_open_agent_prs": 8`) {
		t.Fatalf("project list = (%q, %v)", out, err)
	}

	// install --dry-run does not create sidecarsDir.
	if out, err := run("install", "--project", "demo", "--registry", regPath, "--sidecars-dir", sidecarsDir, "--dry-run", "--skip-label-check"); err != nil || !strings.Contains(out, "DRY_RUN:") || strings.Contains(out, "label check") {
		t.Fatalf("install --dry-run --skip-label-check = (%q, %v)", out, err)
	}
	if _, err := os.Stat(sidecarsDir); !os.IsNotExist(err) {
		t.Fatal("install --dry-run must not write sidecarsDir")
	}

	// install-all installs both projects; needs-human is opt-in (enabled only for shows).
	if out, err := run("install-all", "--registry", regPath, "--sidecars-dir", sidecarsDir, "--skip-label-check"); err != nil ||
		!strings.Contains(out, "Installed demo-pr-reviewer") || !strings.Contains(out, "Installed shows-pr-reviewer") ||
		strings.Contains(out, "Installed demo-needs-human") || !strings.Contains(out, "Installed shows-needs-human") {
		t.Fatalf("install-all = (%q, %v)", out, err)
	}

	// Blackout disabled refuses even when ambient BLACKOUT_ENABLED=1; blackout enabled succeeds.
	demoRevBin := filepath.Join(sidecarsDir, "demo-pr-reviewer", "review-panel-ctl")
	if boOut, err := runEnv([]string{"BLACKOUT_ENABLED=1"}, demoRevBin, "pr-review-defer-blackout", "--repo", repoDir); err == nil || !strings.Contains(boOut, "calendar blackout is disabled") {
		t.Fatalf("expected blackout refusal for demo despite ambient env, got (%q, %v)", boOut, err)
	}
	showsRevBin := filepath.Join(sidecarsDir, "shows-pr-reviewer", "review-panel-ctl")
	if boOut, err := runEnv(nil, showsRevBin, "pr-review-defer-blackout", "--repo", repo2Dir); err != nil || !strings.Contains(boOut, "deferred for calendar blackout") {
		t.Fatalf("expected blackout deferral success for shows, got (%q, %v)", boOut, err)
	}

	// pr-review-submit refuses artifact mode even if ambient PR_REVIEW_MODE=auto.
	if subOut, err := runEnv([]string{"PR_REVIEW_MODE=auto"}, demoRevBin, "pr-review-submit", "--repo", repoDir, "--pr", "1", "--head-sha", "abc1234", "--round", "1", "--verdict", "comment", "--body", "hi"); err == nil || !strings.Contains(subOut, "PR_REVIEW_MODE=artifact prohibits") {
		t.Fatalf("expected artifact refusal despite ambient auto mode, got (%q, %v)", subOut, err)
	}

	// Pinned gate MIN_QUOTA_5H=0.90 overrides ambient env and local/automation.env (GATE_SKIP_QUEUE passed via process env).
	if err := os.MkdirAll(filepath.Join(repoDir, "local"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "local", "automation.env"), []byte("MIN_QUOTA_5H=0.10\nGATE_SKIP_QUEUE=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(tmp, "fake-agy")
	agyScript := "#!/bin/sh\necho '{\"status\":\"SUCCESS\",\"command\":{\"data\":{\"groups\":[{\"name\":\"Gemini Models\",\"buckets\":[{\"id\":\"gemini-5h\",\"remaining_fraction\":0.5},{\"id\":\"gemini-weekly\",\"remaining_fraction\":0.9}]}]}}}'\n"
	if err := os.WriteFile(fakeAgy, []byte(agyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	demoGateBin := filepath.Join(sidecarsDir, "demo-issue-worker", "review-panel-ctl")
	gateOut, err := runEnv([]string{"MIN_QUOTA_5H=0.05", "GATE_SKIP_QUEUE=1", "AGY_BIN=" + fakeAgy}, demoGateBin, "gate", "--repo", repoDir, "--", "echo", "launched")
	if err != nil || !strings.Contains(gateOut, "5h=50.0% (min 90%)") || strings.Contains(gateOut, "launched") {
		t.Fatalf("expected pinned MIN_QUOTA_5H=0.90 enforced over ambient/repo env, got (%q, %v)", gateOut, err)
	}

	// GATE_SKIP_QUEUE=1 only in repo-writable local/automation.env must NOT bypass queue gating in pinned gate.
	gateQueueOut, err := runEnv([]string{"GATE_SKIP_QUEUE=", "GITHUB_TOKEN=", "GH_TOKEN=", "AGY_BIN=" + fakeAgy}, demoGateBin, "gate", "--repo", repoDir, "--", "echo", "launched")
	if err == nil || strings.Contains(gateQueueOut, "5h=50.0%") || strings.Contains(gateQueueOut, "launched") {
		t.Fatalf("expected local/automation.env GATE_SKIP_QUEUE=1 ignored in pinned mode, got (%q, %v)", gateQueueOut, err)
	}

	// Unpinned gate and pr-watch register fail closed without AUTOWORKER_ALLOW_UNPINNED=1.
	if unpinOut, err := runEnv([]string{"AUTOWORKER_ALLOW_UNPINNED="}, bin, "gate", "--repo", repoDir, "--", "echo", "hi"); err == nil || !strings.Contains(unpinOut, "missing pinned config") {
		t.Fatalf("expected unpinned gate to fail closed, got (%q, %v)", unpinOut, err)
	}
	if unpinOut, err := runEnv([]string{"AUTOWORKER_ALLOW_UNPINNED=", "CONVERSATION_ID=c1"}, bin, "pr-watch", "register", "--repo", repoDir, "--pr", "1", "--issue", "1", "--worktree", ".demo/worktrees/issue-1"); err == nil || !strings.Contains(unpinOut, "missing pinned config") {
		t.Fatalf("expected unpinned pr-watch register to fail closed, got (%q, %v)", unpinOut, err)
	}
	if unpinOut, err := runEnv([]string{"AUTOWORKER_ALLOW_UNPINNED="}, bin, "needs-human", "poll", "--repo", repoDir); err == nil || !strings.Contains(unpinOut, "missing pinned config") {
		t.Fatalf("expected unpinned needs-human poll to fail closed, got (%q, %v)", unpinOut, err)
	}
	if unpinOut, err := runEnv([]string{"REVIEW_PANEL_CTL_ALLOW_UNPINNED=", "AUTOWORKER_ALLOW_UNPINNED="}, bin, "parked-audit-scan", "--repo", repoDir); err == nil || !strings.Contains(unpinOut, "missing pinned config") {
		t.Fatalf("expected unpinned parked-audit-scan to fail closed, got (%q, %v)", unpinOut, err)
	}
	if posOut, err := runEnv([]string{"REVIEW_PANEL_CTL_ALLOW_UNPINNED=1"}, bin, "parked-audit-scan", "--repo", repoDir, "extra-arg"); err == nil || !strings.Contains(posOut, "unexpected positional args") {
		t.Fatalf("expected parked-audit-scan positional arg rejected, got (%q, %v)", posOut, err)
	}
	if staleOut, err := runEnv([]string{"REVIEW_PANEL_CTL_ALLOW_UNPINNED=1", "PARKED_AUDIT_STALE_DAYS=0"}, bin, "parked-audit-scan", "--repo", repoDir); err == nil || !strings.Contains(staleOut, "PARKED_AUDIT_STALE_DAYS") {
		t.Fatalf("expected parked-audit-scan invalid PARKED_AUDIT_STALE_DAYS rejected, got (%q, %v)", staleOut, err)
	}
	if misOut, err := runEnv(nil, demoGateBin, "parked-audit-scan", "--repo", repo2Dir); err == nil || !strings.Contains(misOut, "does not match pinned sidecar repo") {
		t.Fatalf("expected parked-audit-scan --repo mismatch rejected, got (%q, %v)", misOut, err)
	}

	// Unpinned gate with AUTOWORKER_ALLOW_UNPINNED=1 loads MIN_QUOTA_5H from local/automation.env
	// while still refusing GATE_SKIP_QUEUE=1 from local/automation.env.
	unpinnedRepo := filepath.Join(tmp, "unpinned-repo")
	if err := os.MkdirAll(filepath.Join(unpinnedRepo, "local"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unpinnedRepo, "local", "automation.env"), []byte("MIN_QUOTA_5H=0.80\nGATE_SKIP_QUEUE=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	unpinQuotaOut, err := runEnv([]string{"AUTOWORKER_ALLOW_UNPINNED=1", "MIN_QUOTA_5H=", "GATE_SKIP_QUEUE=1", "AGY_BIN=" + fakeAgy}, bin, "gate", "--repo", unpinnedRepo, "--", "echo", "launched")
	if err != nil || !strings.Contains(unpinQuotaOut, "5h=50.0% (min 80%)") || strings.Contains(unpinQuotaOut, "launched") {
		t.Fatalf("expected unpinned gate to load MIN_QUOTA_5H=0.80 from local/automation.env, got (%q, %v)", unpinQuotaOut, err)
	}
	unpinQueueOut, err := runEnv([]string{"AUTOWORKER_ALLOW_UNPINNED=1", "MIN_QUOTA_5H=", "GATE_SKIP_QUEUE=", "GITHUB_REPOSITORY=", "GITHUB_TOKEN=", "GH_TOKEN=", "GH_BIN=" + fakeGH, "AGY_BIN=" + fakeAgy}, bin, "gate", "--repo", unpinnedRepo, "--", "echo", "launched")
	if err == nil || strings.Contains(unpinQueueOut, "5h=50.0%") || strings.Contains(unpinQueueOut, "launched") {
		t.Fatalf("expected local/automation.env GATE_SKIP_QUEUE=1 ignored in unpinned mode, got (%q, %v)", unpinQueueOut, err)
	}

	// Pinned pr-watch register writes to custom state_dir (.demo/pr-watches.json).
	if regOut, err := runEnv([]string{"CONVERSATION_ID=conv-demo-1", "AUTOWORKER_STATE_DIR=.wrong"}, demoGateBin, "pr-watch", "register", "--repo", repoDir, "--pr", "12", "--issue", "4", "--worktree", ".demo/worktrees/issue-4"); err != nil || !strings.Contains(regOut, "registered PR #12 (issue #4) -> conv-demo-1") {
		t.Fatalf("pr-watch register = (%q, %v)", regOut, err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".demo", "pr-watches.json")); err != nil {
		t.Fatalf("expected .demo/pr-watches.json written, err=%v", err)
	}

	// Standalone PR registration (no --issue) omits "issue #0" in output and defaults branch to auto/pr-<N>.
	if regOut, err := runEnv([]string{"CONVERSATION_ID=conv-standalone-74"}, demoGateBin, "pr-watch", "register", "--repo", repoDir, "--pr", "74", "--worktree", ".demo/worktrees/pr-74"); err != nil || !strings.Contains(regOut, "registered PR #74 -> conv-standalone-74") || strings.Contains(regOut, "issue #") {
		t.Fatalf("standalone pr-watch register = (%q, %v)", regOut, err)
	}
	// Standalone PR with explicit --branch preserves branch; negative --issue is rejected.
	if regOut, err := runEnv([]string{"CONVERSATION_ID=conv-standalone-75"}, demoGateBin, "pr-watch", "register", "--repo", repoDir, "--pr", "75", "--worktree", ".demo/worktrees/eval", "--branch", "feat/eval-harness"); err != nil || !strings.Contains(regOut, "registered PR #75 -> conv-standalone-75") {
		t.Fatalf("standalone pr-watch register explicit branch = (%q, %v)", regOut, err)
	}
	if badOut, err := runEnv([]string{"CONVERSATION_ID=conv-bad"}, demoGateBin, "pr-watch", "register", "--repo", repoDir, "--pr", "76", "--issue", "-1", "--worktree", ".demo/worktrees/pr-76"); err == nil || !strings.Contains(badOut, "invalid issue number: -1") {
		t.Fatalf("expected negative --issue rejected, got (%q, %v)", badOut, err)
	}
	wfDemo, _, err := ctl.LoadWatches(filepath.Join(repoDir, ".demo", "pr-watches.json"))
	if err != nil {
		t.Fatalf("LoadWatches demo: %v", err)
	}
	if wfDemo.Watches["74"] == nil || wfDemo.Watches["74"].Issue != 0 || wfDemo.Watches["74"].Branch != "auto/pr-74" {
		t.Fatalf("unexpected standalone PR #74 entry: %+v", wfDemo.Watches["74"])
	}
	if wfDemo.Watches["75"] == nil || wfDemo.Watches["75"].Issue != 0 || wfDemo.Watches["75"].Branch != "feat/eval-harness" {
		t.Fatalf("unexpected standalone PR #75 entry: %+v", wfDemo.Watches["75"])
	}

	// Pinned fleet status targeting its own pinned repo (directly or via symlink) retains pinned AUTOWORKER_STATE_DIR.
	repoLink := filepath.Join(tmp, "repo-link")
	if err := os.Symlink(repoDir, repoLink); err != nil {
		t.Fatal(err)
	}
	if out, err := runEnv([]string{"AUTOWORKER_STATE_DIR=.wrong"}, demoGateBin, "fleet", "status", "--no-ls"); err != nil || !strings.Contains(out, "conv-demo-1") {
		t.Fatalf("fleet status pinned default repo = (%q, %v)", out, err)
	}
	if out, err := runEnv([]string{"AUTOWORKER_STATE_DIR=.wrong"}, demoGateBin, "fleet", "status", "--repo", repoLink, "--no-ls"); err != nil || !strings.Contains(out, "conv-demo-1") {
		t.Fatalf("fleet status pinned symlink alias = (%q, %v)", out, err)
	}

	// Fleet flag validation and malformed .review-panel-ctl.json / .autoworker.json fail-closed behavior.
	if out, err := run("fleet", "status", "--project", "shows", "--repo", repo2Dir, "--no-ls"); err == nil || !strings.Contains(out, "mutually exclusive") {
		t.Fatalf("expected --project + --repo rejected, got (%q, %v)", out, err)
	}
	if out, err := run("fleet", "status", "--registry", regPath, "--repo", repo2Dir, "--no-ls"); err == nil || !strings.Contains(out, "--registry requires --project") {
		t.Fatalf("expected --registry without --project rejected, got (%q, %v)", out, err)
	}
	if out, err := run("fleet", "pause", "--repo", badRepoDir, "--reason", "test"); err == nil || !strings.Contains(out, "parse") {
		t.Fatalf("expected malformed repo defaults rejected by fleet pause, got (%q, %v)", out, err)
	}

	// Ambient REVIEWS_FILE/WATCHES_FILE/AUTOWORKER_STATE_DIR ignored when targeting --project or overriding pinned --repo.
	bogusEnv := []string{"REVIEWS_FILE=" + filepath.Join(tmp, "missing-rev.json"), "WATCHES_FILE=" + filepath.Join(tmp, "missing-watch.json"), "AUTOWORKER_STATE_DIR=.wrong"}
	if out, err := runEnv(bogusEnv, bin, "fleet", "status", "--project", "shows", "--registry", regPath, "--no-ls"); err != nil || !strings.Contains(out, "conv-repo2") {
		t.Fatalf("fleet status --project = (%q, %v)", out, err)
	}
	if out, err := runEnv(bogusEnv, demoGateBin, "fleet", "status", "--repo", repo2Dir, "--no-ls"); err != nil || !strings.Contains(out, "conv-repo2") {
		t.Fatalf("fleet status overriding pinned --repo = (%q, %v)", out, err)
	}

	// Fleet pause, status (paused), broadcast --dry-run, and resume lifecycle.
	if out, err := run("fleet", "pause", "--repo", repo2Dir, "--reason", "maint"); err != nil || !strings.Contains(out, "paused") {
		t.Fatalf("fleet pause = (%q, %v)", out, err)
	}
	if out, err := run("fleet", "status", "--repo", repo2Dir, "--no-ls"); err != nil || !strings.Contains(out, "paused=YES (maint)") || !strings.Contains(out, "conv-repo2") {
		t.Fatalf("fleet status paused = (%q, %v)", out, err)
	}
	if out, err := run("fleet", "broadcast", "--repo", repo2Dir, "--message", "ping", "--dry-run"); err != nil || !strings.Contains(out, "DRY_RUN (1 target(s))") || !strings.Contains(out, "conv-repo2") {
		t.Fatalf("fleet broadcast --dry-run = (%q, %v)", out, err)
	}
	if out, err := run("fleet", "resume", "--repo", repo2Dir); err != nil || !strings.Contains(out, "resumed") {
		t.Fatalf("fleet resume = (%q, %v)", out, err)
	}

	// REVIEW_PANEL_CTL_ALLOW_UNPINNED=1 and REVIEW_PANEL_CTL_STATE_DIR work for unpinned dev runs;
	// ambient AUTOWORKER_STATE_DIR cannot bypass a pinned config.env that omits REVIEW_PANEL_CTL_STATE_DIR.
	if regOut, err := runEnv([]string{"REVIEW_PANEL_CTL_ALLOW_UNPINNED=1", "AUTOWORKER_ALLOW_UNPINNED=", "REVIEW_PANEL_CTL_STATE_DIR=.custom-env", "CONVERSATION_ID=conv-env-1"}, bin, "pr-watch", "register", "--repo", unpinnedRepo, "--pr", "15", "--worktree", ".custom-env/worktrees/pr-15"); err != nil || !strings.Contains(regOut, "registered PR #15") {
		t.Fatalf("unpinned REVIEW_PANEL_CTL_* pr-watch register = (%q, %v)", regOut, err)
	}
	if _, err := os.Stat(filepath.Join(unpinnedRepo, ".custom-env", "pr-watches.json")); err != nil {
		t.Fatalf("expected .custom-env/pr-watches.json written, err=%v", err)
	}
	if regOut, err := runEnv([]string{"CONVERSATION_ID=conv-demo-2", "REVIEW_PANEL_CTL_STATE_DIR=.wrong", "AUTOWORKER_STATE_DIR=.spoof"}, demoGateBin, "pr-watch", "register", "--repo", repoDir, "--pr", "16", "--issue", "6", "--worktree", ".demo/worktrees/issue-6"); err != nil || !strings.Contains(regOut, "registered PR #16") {
		t.Fatalf("pinned pr-watch register ignoring spoofed AUTOWORKER_STATE_DIR = (%q, %v)", regOut, err)
	}

	// uninstall removes managed dirs.
	if out, err := run("uninstall", "--project", "demo", "--sidecars-dir", sidecarsDir); err != nil || !strings.Contains(out, "Removed demo-pr-reviewer") {
		t.Fatalf("uninstall = (%q, %v)", out, err)
	}

	// Deprecated pr_review_mode=draft emits deprecation warning on validate, install --dry-run, and install-all --dry-run.
	draftRegPath := filepath.Join(tmp, "draft-projects.json")
	draftRegJSON := `{
  "version": 1,
  "projects": {
    "legacy": {
      "repo_dir": "` + repoDir + `",
      "github_repo": "owner/legacy",
      "pr_review_mode": "draft"
    }
  }
}`
	if err := os.WriteFile(draftRegPath, []byte(draftRegJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	runSplit := func(env []string, exe string, args ...string) (string, string, error) {
		t.Helper()
		cmd := exec.Command(exe, args...)
		cmd.Env = append(os.Environ(), env...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	if out, errOut, err := runSplit(nil, bin, "project", "validate", "--registry", draftRegPath); err != nil || !strings.Contains(errOut, "PR_REVIEW_MODE=draft is deprecated") || strings.Contains(out, "deprecated") {
		t.Fatalf("expected stderr deprecation warning on project validate, got stdout=%q stderr=%q err=%v", out, errOut, err)
	}
	if out, errOut, err := runSplit(nil, bin, "install", "--project", "legacy", "--registry", draftRegPath, "--sidecars-dir", sidecarsDir, "--dry-run", "--skip-label-check"); err != nil || !strings.Contains(errOut, "PR_REVIEW_MODE=draft is deprecated") || strings.Contains(out, "deprecated") {
		t.Fatalf("expected stderr deprecation warning on install --dry-run, got stdout=%q stderr=%q err=%v", out, errOut, err)
	}
	if out, errOut, err := runSplit(nil, bin, "install-all", "--registry", draftRegPath, "--sidecars-dir", sidecarsDir, "--dry-run", "--skip-label-check"); err != nil || !strings.Contains(errOut, "PR_REVIEW_MODE=draft is deprecated") || strings.Contains(out, "deprecated") {
		t.Fatalf("expected stderr deprecation warning on install-all --dry-run, got stdout=%q stderr=%q err=%v", out, errOut, err)
	}

	// CLI pr-review-{gate,submit,publish} emit deprecation warnings to stderr without polluting stdout (--json).
	draftEnv := []string{
		"AUTOWORKER_ALLOW_UNPINNED=1",
		"PR_REVIEW_MODE=draft",
		"GITHUB_REPOSITORY=owner/legacy",
		"GITHUB_TOKEN=",
		"GH_TOKEN=",
		"GH_BIN=" + fakeGH,
	}
	if out, errOut, err := runSplit(draftEnv, bin, "pr-review-gate", "--repo", repoDir, "--", "echo", "hi"); err == nil || !strings.Contains(errOut, "PR_REVIEW_MODE=draft is deprecated") || strings.Contains(out, "deprecated") {
		t.Fatalf("expected stderr deprecation warning on pr-review-gate, got stdout=%q stderr=%q err=%v", out, errOut, err)
	}
	if out, errOut, err := runSplit(draftEnv, bin, "pr-review-submit", "--repo", repoDir, "--pr", "1", "--head-sha", "abc1234", "--round", "1", "--verdict", "comment", "--body", "hi", "--json"); err == nil || !strings.Contains(errOut, "PR_REVIEW_MODE=draft is deprecated") || out != "" {
		t.Fatalf("expected stderr deprecation warning and clean stdout on pr-review-submit --json, got stdout=%q stderr=%q err=%v", out, errOut, err)
	}
	autoEnv := []string{
		"AUTOWORKER_ALLOW_UNPINNED=1",
		"PR_REVIEW_MODE=auto",
		"GITHUB_REPOSITORY=owner/legacy",
		"GITHUB_TOKEN=",
		"GH_TOKEN=",
		"GH_BIN=" + fakeGH,
	}
	if out, errOut, err := runSplit(autoEnv, bin, "pr-review-publish", "--repo", repoDir, "--pr", "1", "--verdict", "comment", "--json"); err == nil || !strings.Contains(errOut, "pr-review-publish is deprecated") || out != "" {
		t.Fatalf("expected unconditional stderr deprecation warning and clean stdout on pr-review-publish --json, got stdout=%q stderr=%q err=%v", out, errOut, err)
	}
	// Interactive --confirm-interactive in artifact mode passes the artifact mode guard (reaches GitHub auth rather than refusing artifact mode).
	artifactEnv := []string{
		"AUTOWORKER_ALLOW_UNPINNED=1",
		"PR_REVIEW_MODE=artifact",
		"GITHUB_REPOSITORY=owner/legacy",
		"GITHUB_TOKEN=",
		"GH_TOKEN=",
		"GH_BIN=" + fakeGH,
	}
	if _, errOut, err := runSplit(artifactEnv, bin, "pr-review-submit", "--repo", repoDir, "--pr", "1", "--head-sha", "abc1234", "--round", "1", "--verdict", "comment", "--body", "hi", "--confirm-interactive"); err == nil || strings.Contains(errOut, "PR_REVIEW_MODE=artifact prohibits") {
		t.Fatalf("expected --confirm-interactive to pass artifact mode guard, got stderr=%q err=%v", errOut, err)
	}
}

func TestPinnedConfigEnforcesPrivilegedEnvForAllRoles(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, ctl.PinnedConfigFilename)
	content := strings.Join([]string{
		"PINNED_REPO_DIR=" + dir,
		"REVIEW_PANEL_CTL_STATE_DIR=.custom",
		"MIN_QUOTA_5H=0.80",
		"MIN_QUOTA_WEEKLY=0.70",
		"MAX_OPEN_AGENT_PRS=3",
		"LABEL_NEEDS_HUMAN=custom:needs-human",
		"MAX_PENDING_REVIEWS=2",
		"PR_REVIEW_MODE=draft",
		"BLACKOUT_ENABLED=0",
		"VERIFY_CMD=make test",
		"WORKER_SKILL=custom-worker",
		"REVIEWS_FILE=/custom/pr-reviews.json",
		"ALLOWED_AUTHORS=alice",
		"NEEDS_HUMAN_FILE=/custom/needs-human.json",
		"NEEDS_HUMAN_COOLDOWN=30m",
	}, "\n") + "\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ctl.LoadPinnedConfigNearExecutable(filepath.Join(dir, "review-panel-ctl"))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		role   string
		checks map[string]string
	}{
		{
			role: ctl.RoleIssueWorker,
			checks: map[string]string{
				"REVIEW_PANEL_CTL_STATE_DIR": ".custom",
				"MIN_QUOTA_5H":               "0.80",
				"MIN_QUOTA_WEEKLY":           "0.70",
				"MAX_OPEN_AGENT_PRS":         "3",
				"LABEL_NEEDS_HUMAN":          "custom:needs-human",
			},
		},
		{
			role: ctl.RolePRWatcher,
			checks: map[string]string{
				"REVIEW_PANEL_CTL_STATE_DIR": ".custom",
				"MIN_QUOTA_5H":               "0.80",
				"VERIFY_CMD":                 "make test",
				"WORKER_SKILL":               "custom-worker",
				"REVIEWS_FILE":               "/custom/pr-reviews.json",
			},
		},
		{
			role: ctl.RolePRReviewer,
			checks: map[string]string{
				"REVIEW_PANEL_CTL_STATE_DIR": ".custom",
				"MIN_QUOTA_5H":               "0.80",
				"MAX_PENDING_REVIEWS":        "2",
				"PR_REVIEW_MODE":             "draft",
				"BLACKOUT_ENABLED":           "0",
			},
		},
		{
			role: ctl.RoleNeedsHuman,
			checks: map[string]string{
				"REVIEW_PANEL_CTL_STATE_DIR": ".custom",
				"MIN_QUOTA_5H":               "0.80",
				"ALLOWED_AUTHORS":            "alice",
				"LABEL_NEEDS_HUMAN":          "custom:needs-human",
				"NEEDS_HUMAN_FILE":           "/custom/needs-human.json",
				"NEEDS_HUMAN_COOLDOWN":       "30m",
			},
		},
	} {
		for k := range tc.checks {
			t.Setenv(k, "spoofed")
		}
		if err := ctl.ApplyPinnedEnv(cfg.Vars, ctl.PrivilegedEnvKeys(tc.role), os.Setenv, os.Unsetenv); err != nil {
			t.Fatalf("%s ApplyPinnedEnv: %v", tc.role, err)
		}
		for k, want := range tc.checks {
			if got := os.Getenv(k); got != want {
				t.Errorf("%s %s = %q, want %q", tc.role, k, got, want)
			}
		}
	}
}

func TestConfiguredLabelsDefaultsAndOverride(t *testing.T) {
	for _, k := range []string{
		"LABEL_APPROVED",
		"LABEL_IN_PROGRESS",
		"LABEL_PR_READY",
		"LABEL_NEEDS_HUMAN",
		"LABEL_REVIEW_IN_PROGRESS",
		"LABEL_NEEDS_HUMAN_REVIEW",
	} {
		t.Setenv(k, "")
	}
	got := configuredLabels()
	if got.Approved != ctl.DefaultLabelApproved ||
		got.InProgress != ctl.DefaultLabelInProgress ||
		got.PRReady != ctl.DefaultLabelPRReady ||
		got.NeedsHuman != ctl.DefaultLabelNeedsHuman ||
		got.ReviewInProgress != ctl.DefaultLabelReviewInProgress ||
		got.NeedsHumanReview != ctl.DefaultLabelNeedsHumanReview {
		t.Fatalf("unexpected default configuredLabels(): %+v", got)
	}

	t.Setenv("LABEL_NEEDS_HUMAN", "custom:needs-human")
	got = configuredLabels()
	if got.NeedsHuman != "custom:needs-human" || got.NeedsHumanReview != ctl.DefaultLabelNeedsHumanReview {
		t.Fatalf("unexpected overridden configuredLabels(): %+v", got)
	}
}

func newInstallAutomationRunner(t *testing.T, tmp, bin string) func(regFile, sidecarsDir string, args []string, extraEnv ...string) (string, error) {
	t.Helper()
	tmpRepo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(tmpRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGo := filepath.Join(tmp, "fake-go")
	script := "#!/bin/sh\ncp '" + strings.ReplaceAll(bin, "'", "'\\''") + "' \"$3\" && chmod 755 \"$3\"\n"
	if err := os.WriteFile(fakeGo, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGH := filepath.Join(tmp, "fake-gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\necho 'no gh auth' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var baseEnv []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PROJECT_NAME=") ||
			strings.HasPrefix(kv, "GITHUB_TOKEN=") ||
			strings.HasPrefix(kv, "GH_TOKEN=") ||
			strings.HasPrefix(kv, "GH_BIN=") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}

	return func(regFile, sidecarsDir string, args []string, extraEnv ...string) (string, error) {
		t.Helper()
		cmdArgs := append([]string{"../../scripts/install_automation.sh"}, args...)
		cmd := exec.Command("/bin/bash", cmdArgs...)
		cmd.Env = append(append([]string(nil), baseEnv...),
			"REPO_DIR="+tmpRepo,
			"REGISTRY_FILE="+regFile,
			"SIDECARS_DIR="+sidecarsDir,
			"ENV_FILE="+filepath.Join(tmp, "missing.env"),
			"GO_BIN="+fakeGo,
			"GH_BIN="+fakeGH,
			"GITHUB_REPOSITORY=owner/demo",
		)
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

func TestInstallAutomationScriptRequireUint(t *testing.T) {
	bin := buildTestCLI(t)
	tmp := t.TempDir()
	missingReg := filepath.Join(tmp, "missing-projects.json")
	sidecarsDir := filepath.Join(tmp, "sidecars")
	runInstall := newInstallAutomationRunner(t, tmp, bin)

	if out, err := runInstall(missingReg, sidecarsDir, []string{"--dry-run"}, "MAX_REVIEW_ROUNDS=05"); err == nil || !strings.Contains(out, "canonical non-negative integer (no leading zeros)") {
		t.Fatalf("expected leading-zero MAX_REVIEW_ROUNDS=05 rejected, got (%q, %v)", out, err)
	}
	if out, err := runInstall(missingReg, sidecarsDir, []string{"--dry-run"}, "MAX_REVIEW_ROUNDS=abc"); err == nil || !strings.Contains(out, "canonical non-negative integer") {
		t.Fatalf("expected non-integer MAX_REVIEW_ROUNDS=abc rejected, got (%q, %v)", out, err)
	}
	if out, err := runInstall(missingReg, sidecarsDir, []string{"--dry-run"}, "MAX_REVIEW_ROUNDS=5", "MAX_PENDING_REVIEWS=0"); err != nil || !strings.Contains(out, "DRY_RUN:") {
		t.Fatalf("expected valid MAX_REVIEW_ROUNDS=5 and MAX_PENDING_REVIEWS=0 accepted, got (%q, %v)", out, err)
	}
}

func TestInstallAutomationScriptProjectSelection(t *testing.T) {
	bin := buildTestCLI(t)
	tmp := t.TempDir()
	alphaRepo := filepath.Join(tmp, "alpha-repo")
	betaRepo := filepath.Join(tmp, "beta-repo")
	for _, d := range []string{alphaRepo, betaRepo} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fakeGH := filepath.Join(tmp, "fake-gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\necho 'no gh auth' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	regPath := filepath.Join(tmp, "projects.json")
	regJSON := `{
  "version": 1,
  "defaults": {
    "gh_bin": ` + strconv.Quote(fakeGH) + `
  },
  "projects": {
    "alpha": {
      "repo_dir": ` + strconv.Quote(alphaRepo) + `,
      "github_repo": "owner/alpha",
      "blackout": { "enabled": false }
    },
    "beta": {
      "repo_dir": ` + strconv.Quote(betaRepo) + `,
      "github_repo": "owner/beta",
      "blackout": { "enabled": false }
    }
  }
}`
	if err := os.WriteFile(regPath, []byte(regJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	runInstall := newInstallAutomationRunner(t, tmp, bin)

	// 1. Existing registry + unset PROJECT_NAME + --dry-run runs install-all without writing sidecars.
	dryAllDir := filepath.Join(tmp, "sidecars-dry-all")
	out, err := runInstall(regPath, dryAllDir, []string{"--dry-run"})
	if err != nil {
		t.Fatalf("dry-run install-all failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "DRY_RUN:") || !strings.Contains(out, "alpha-issue-worker") || !strings.Contains(out, "beta-issue-worker") {
		t.Fatalf("expected dry-run install-all for alpha and beta, got:\n%s", out)
	}
	if _, err := os.Stat(dryAllDir); !os.IsNotExist(err) {
		t.Fatalf("expected dry-run not to create sidecars dir %s, stat err=%v", dryAllDir, err)
	}

	// 2. Existing registry + unset PROJECT_NAME (non-dry-run) installs all registered projects.
	allDir := filepath.Join(tmp, "sidecars-all")
	out, err = runInstall(regPath, allDir, nil)
	if err != nil {
		t.Fatalf("install-all failed: %v\n%s", err, out)
	}
	for _, want := range []string{"alpha-issue-worker", "beta-issue-worker"} {
		if _, err := os.Stat(filepath.Join(allDir, want)); err != nil {
			t.Fatalf("expected sidecar %s to be installed: %v\n%s", want, err, out)
		}
	}

	// 3. Existing registry + explicit PROJECT_NAME=beta + --dry-run targets only beta.
	drySingleDir := filepath.Join(tmp, "sidecars-dry-single")
	out, err = runInstall(regPath, drySingleDir, []string{"--dry-run"}, "PROJECT_NAME=beta")
	if err != nil {
		t.Fatalf("dry-run single project failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "DRY_RUN:") || !strings.Contains(out, "beta-issue-worker") || strings.Contains(out, "alpha-issue-worker") {
		t.Fatalf("expected dry-run for beta only, got:\n%s", out)
	}
	if !strings.Contains(out, "note: PROJECT_NAME=beta restricts existing-registry run") {
		t.Fatalf("expected notice when PROJECT_NAME restricts existing registry, got:\n%s", out)
	}
	if _, err := os.Stat(drySingleDir); !os.IsNotExist(err) {
		t.Fatalf("expected dry-run not to create sidecars dir %s, stat err=%v", drySingleDir, err)
	}

	// 4. Existing registry + explicit PROJECT_NAME=beta (non-dry-run) installs only beta.
	singleDir := filepath.Join(tmp, "sidecars-single")
	out, err = runInstall(regPath, singleDir, nil, "PROJECT_NAME=beta")
	if err != nil {
		t.Fatalf("single project install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(singleDir, "beta-issue-worker")); err != nil {
		t.Fatalf("expected beta-issue-worker installed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(singleDir, "alpha-issue-worker")); !os.IsNotExist(err) {
		t.Fatalf("expected alpha-issue-worker NOT installed when PROJECT_NAME=beta, stat err=%v", err)
	}

	// 5. Missing registry (synthesized temp registry) + unset PROJECT_NAME defaults to review-panel.
	missingReg := filepath.Join(tmp, "missing-projects.json")
	synthDefaultDir := filepath.Join(tmp, "sidecars-synth-default")
	out, err = runInstall(missingReg, synthDefaultDir, []string{"--dry-run"})
	if err != nil {
		t.Fatalf("synthesized default dry-run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "DRY_RUN:") || !strings.Contains(out, "review-panel-issue-worker") {
		t.Fatalf("expected dry-run for review-panel-issue-worker, got:\n%s", out)
	}

	// 6. Missing registry + explicit PROJECT_NAME=custom installs custom.
	synthCustomDir := filepath.Join(tmp, "sidecars-synth-custom")
	out, err = runInstall(missingReg, synthCustomDir, []string{"--dry-run"}, "PROJECT_NAME=custom")
	if err != nil {
		t.Fatalf("synthesized custom dry-run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "DRY_RUN:") || !strings.Contains(out, "custom-issue-worker") {
		t.Fatalf("expected dry-run for custom-issue-worker, got:\n%s", out)
	}

	// 7. Existing registry + ENV_FILE-sourced PROJECT_NAME=beta overrides to beta only.
	envFile := filepath.Join(tmp, "override.env")
	if err := os.WriteFile(envFile, []byte("PROJECT_NAME=beta\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envOverrideDir := filepath.Join(tmp, "sidecars-env-override")
	out, err = runInstall(regPath, envOverrideDir, []string{"--dry-run"}, "ENV_FILE="+envFile)
	if err != nil {
		t.Fatalf("ENV_FILE override dry-run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "DRY_RUN:") || !strings.Contains(out, "beta-issue-worker") || strings.Contains(out, "alpha-issue-worker") {
		t.Fatalf("expected ENV_FILE PROJECT_NAME=beta dry-run for beta only, got:\n%s", out)
	}

	// 8. Existing registry + explicit empty PROJECT_NAME="" falls back to install-all.
	emptyProjDir := filepath.Join(tmp, "sidecars-empty-proj")
	out, err = runInstall(regPath, emptyProjDir, []string{"--dry-run"}, "PROJECT_NAME=")
	if err != nil {
		t.Fatalf("empty PROJECT_NAME dry-run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "DRY_RUN:") || !strings.Contains(out, "alpha-issue-worker") || !strings.Contains(out, "beta-issue-worker") {
		t.Fatalf("expected empty PROJECT_NAME to fall back to install-all for alpha and beta, got:\n%s", out)
	}
}

func TestPRReviewLSCallbacksAndTagClaimedConversation(t *testing.T) {
	if inspect, sweep := newPRReviewGateLSCallbacks("", "tok", false, nil); inspect != nil || sweep != nil {
		t.Fatal("expected nil callbacks when ANTIGRAVITY_LS_ADDRESS is empty")
	}
	if inspect, sweep := newPRReviewGateLSCallbacks("127.0.0.1:8080", "", false, nil); inspect != nil || sweep != nil {
		t.Fatal("expected nil callbacks when ANTIGRAVITY_CSRF_TOKEN is empty")
	}

	var seenPaths []string
	var seenUpdateBodies []string
	var listDeadlineOK bool
	client := newTestLSClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			_, _ = w.Write([]byte(`{"conversation":{"id":"conv-1","annotations":{"title":"🟢 PR #1","tags":["keep"]}}}`))
		case "/product.v1.ConversationService/ListConversations":
			if deadline, ok := r.Context().Deadline(); ok && time.Until(deadline) <= archiveSweepTimeout+time.Second {
				listDeadlineOK = true
			}
			_, _ = w.Write([]byte(`{"conversations":[{"id":"auto-done","metadata":{"tags":["review-panel:auto"]},"annotations":{"title":"✅ PR #2"}}]}`))
		case "/product.v1.ConversationService/UpdateConversation":
			raw, _ := io.ReadAll(r.Body)
			seenUpdateBodies = append(seenUpdateBodies, string(raw))
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	inspect, sweep := newPRReviewGateLSCallbacks("127.0.0.1:8080", "tok", false, client)
	info, err := inspect(context.Background(), "conv-1")
	if err != nil || info == nil || info.ID != "conv-1" {
		t.Fatalf("inspect = (%+v, %v)", info, err)
	}
	res, err := sweep(context.Background())
	if err != nil || len(res.Swept) != 1 || res.Swept[0] != "auto-done" {
		t.Fatalf("sweep = (%+v, %v)", res, err)
	}
	if !listDeadlineOK {
		t.Fatalf("expected archiveSweep context deadline <= %v", archiveSweepTimeout)
	}

	// Dry-run sweep skips UpdateConversation.
	seenUpdateBodies = nil
	_, drySweep := newPRReviewGateLSCallbacks("127.0.0.1:8080", "tok", true, client)
	dryRes, err := drySweep(context.Background())
	if err != nil || len(dryRes.Swept) != 1 || len(seenUpdateBodies) != 0 {
		t.Fatalf("drySweep = (%+v, updates=%v, err=%v)", dryRes, seenUpdateBodies, err)
	}

	// tagClaimedReviewConversation preserves existing tags and warns non-fatally on LS error.
	seenUpdateBodies = nil
	var stderr bytes.Buffer
	tagClaimedReviewConversation(context.Background(), client, "127.0.0.1:8080", "tok", "conv-1", 42, &stderr)
	if stderr.Len() != 0 || len(seenUpdateBodies) != 1 || !strings.Contains(seenUpdateBodies[0], `"tags":["keep","review-panel","review-panel:auto"]`) {
		t.Fatalf("tagClaimedReviewConversation: bodies=%v stderr=%q", seenUpdateBodies, stderr.String())
	}

	failClient := newTestLSClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("ls down"))
	}))
	stderr.Reset()
	tagClaimedReviewConversation(context.Background(), failClient, "127.0.0.1:8080", "tok", "conv-1", 42, &stderr)
	if !strings.Contains(stderr.String(), "warn: pr-review-claim: tag auto conversation conv-1 for PR #42") {
		t.Fatalf("expected non-fatal tag warning, got %q", stderr.String())
	}
}

func TestConfiguredGitHubIdentity(t *testing.T) {
	t.Setenv("GITHUB_APP_CLIENT_ID", " Iv23liTestClient ")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", " 67890 ")
	t.Setenv("GITHUB_APP_PRIVATE_KEY_PATH", " /tmp/app.pem ")
	t.Setenv("GITHUB_TOKEN_ENV", "")
	t.Setenv("GITHUB_BOT_LOGIN", " demo[bot] ")

	got := configuredGitHubIdentity()
	if got.ClientID != "Iv23liTestClient" || got.InstallationID != "67890" || got.PrivateKeyPath != "/tmp/app.pem" || got.BotLogin != "demo[bot]" {
		t.Fatalf("configuredGitHubIdentity() = %+v", got)
	}

	// Deprecated GITHUB_APP_ID alone is ignored and does not configure a GitHub App identity.
	t.Setenv("GITHUB_APP_CLIENT_ID", "")
	t.Setenv("GITHUB_APP_ID", "12345")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "")
	t.Setenv("GITHUB_APP_PRIVATE_KEY_PATH", "")
	t.Setenv("GITHUB_BOT_LOGIN", "")
	if legacy := configuredGitHubIdentity(); legacy.IsAppConfigured() {
		t.Fatalf("expected deprecated GITHUB_APP_ID to be ignored, got %+v", legacy)
	}
}

func TestPRReviewRegisterProgressFlagsAndModes(t *testing.T) {
	repoDir := t.TempDir()
	reviewsPath := filepath.Join(repoDir, ".review-panel-ctl", "pr-reviews.json")
	t.Setenv("REVIEW_PANEL_CTL_ALLOW_UNPINNED", "1")
	t.Setenv("PR_REVIEW_MODE", "artifact")
	t.Setenv("REVIEWS_FILE", reviewsPath)
	t.Setenv("CONVERSATION_ID", "conv-35")

	// Reject invalid progress flag combinations before mutating state.
	for _, args := range [][]string{
		{"--repo", repoDir, "--pr", "35", "--head-sha", "abc1234", "--round", "2", "--progress", "stalled"},
		{"--repo", repoDir, "--pr", "35", "--head-sha", "abc1234", "--round", "2", "--progress", "oscillating", "--progress-reason", "  "},
		{"--repo", repoDir, "--pr", "35", "--head-sha", "abc1234", "--round", "2", "--progress", "progressing", "--progress-reason", "unexpected"},
		{"--repo", repoDir, "--pr", "35", "--head-sha", "abc1234", "--round", "2", "--progress", "bogus", "--progress-reason", "reason"},
	} {
		if err := runPRReviewRegisterCmd(context.Background(), args); err == nil {
			t.Fatalf("expected error for args %v", args)
		}
	}

	// Artifact mode records stalled progress + reason locally without touching GitHub.
	err := runPRReviewRegisterCmd(context.Background(), []string{
		"--repo", repoDir,
		"--pr", "35",
		"--head-sha", "abc1234",
		"--round", "3",
		"--progress", "stalled",
		"--progress-reason", "same findings repeated",
	})
	if err != nil {
		t.Fatalf("runPRReviewRegisterCmd(stalled, artifact): %v", err)
	}
	rf, exists, err := ctl.LoadReviews(reviewsPath)
	if err != nil || !exists {
		t.Fatalf("LoadReviews = (%+v, %v, %v)", rf, exists, err)
	}
	entry := rf.Reviews["35"]
	if entry == nil || entry.Progress != ctl.ReviewProgressStalled || entry.ProgressReason != "same findings repeated" {
		t.Fatalf("unexpected saved review entry: %+v", entry)
	}

	// Auto mode persists state and treats GitHub client init failure as non-fatal.
	t.Setenv("PR_REVIEW_MODE", "auto")
	t.Setenv("GITHUB_REPOSITORY", "invalid/slug/extra")
	err = runPRReviewRegisterCmd(context.Background(), []string{
		"--repo", repoDir,
		"--pr", "36",
		"--head-sha", "def5678",
		"--round", "4",
		"--progress", "oscillating",
		"--progress-reason", "churning between fixes",
	})
	if err != nil {
		t.Fatalf("runPRReviewRegisterCmd(oscillating, auto, bad repo): expected non-fatal warning, got %v", err)
	}
	rfAuto, _, err := ctl.LoadReviews(reviewsPath)
	if err != nil {
		t.Fatalf("LoadReviews after auto fallback: %v", err)
	}
	entry36 := rfAuto.Reviews["36"]
	if entry36 == nil || entry36.Progress != ctl.ReviewProgressOscillating || entry36.ProgressReason != "churning between fixes" {
		t.Fatalf("unexpected saved review entry for PR #36: %+v", entry36)
	}
}

func TestCLIDeployMain(t *testing.T) {
	bin := buildTestCLI(t)
	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	remoteDir := filepath.Join(tmp, "remote.git")
	repoDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(fakeHome, 0o755); err != nil {
		t.Fatal(err)
	}

	gitRun := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	gitRun(tmp, "init", "--bare", "--initial-branch=main", remoteDir)
	gitRun(tmp, "clone", remoteDir, repoDir)
	gitRun(repoDir, "checkout", "-B", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(repoDir, "add", "README.md")
	gitRun(repoDir, "commit", "-m", "init")
	gitRun(repoDir, "push", "-u", "origin", "main")

	run := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "HOME="+fakeHome)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Clean main checkout passes --dry-run --json.
	if out, err := run("deploy-main", "--repo", repoDir, "--dry-run", "--json"); err != nil || !strings.Contains(out, `"branch": "main"`) || !strings.Contains(out, `"dry_run": true`) {
		t.Fatalf("deploy-main --dry-run --json = (%q, %v)", out, err)
	}

	// Unsupported or empty-token --commands fails closed.
	if out, err := run("deploy-main", "--repo", repoDir, "--commands", "./evil.sh"); err == nil || !strings.Contains(out, "unsupported deploy command") {
		t.Fatalf("expected unsupported command rejection, got (%q, %v)", out, err)
	}
	if out, err := run("deploy-main", "--repo", repoDir, "--commands", " , "); err == nil || !strings.Contains(out, "no commands specified") {
		t.Fatalf("expected empty-token --commands rejection, got (%q, %v)", out, err)
	}

	// Running deploy-main without --repo from a linked worktree fails closed instead of resolving to main.
	wtDir := filepath.Join(tmp, "wt")
	gitRun(repoDir, "worktree", "add", "-b", "auto/issue-wt", wtDir, "main")
	wtCmd := exec.Command(bin, "deploy-main", "--dry-run")
	wtCmd.Dir = wtDir
	wtCmd.Env = append(os.Environ(), "HOME="+fakeHome)
	if out, err := wtCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "linked git worktree") {
		t.Fatalf("expected linked worktree rejection without --repo, got (%q, %v)", string(out), err)
	}
	gitRun(repoDir, "worktree", "remove", wtDir)

	// Dirty checkout fails closed.
	if err := os.WriteFile(filepath.Join(repoDir, "dirty.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run("deploy-main", "--repo", repoDir, "--dry-run"); err == nil || !strings.Contains(out, "uncommitted or untracked") {
		t.Fatalf("expected dirty checkout rejection, got (%q, %v)", out, err)
	}
}

func TestRunBestEffortArchiveSweep(t *testing.T) {
	var seenUpdates []string
	client := newTestLSClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/product.v1.ConversationService/ListConversations":
			_, _ = w.Write([]byte(`{"conversations":[{"id":"auto-done","metadata":{"tags":["review-panel:auto"]},"annotations":{"title":"✅ PR #2"}}]}`))
		case "/product.v1.ConversationService/UpdateConversation":
			raw, _ := io.ReadAll(r.Body)
			seenUpdates = append(seenUpdates, string(raw))
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	var out, errBuf bytes.Buffer
	runBestEffortArchiveSweep(context.Background(), "gate", "", "", false, client, &out, &errBuf)
	if out.Len() != 0 || errBuf.Len() != 0 || len(seenUpdates) != 0 {
		t.Fatalf("expected no-op without LS env: out=%q err=%q updates=%v", out.String(), errBuf.String(), seenUpdates)
	}

	runBestEffortArchiveSweep(context.Background(), "gate", "127.0.0.1:8080", "tok", false, client, &out, &errBuf)
	if errBuf.Len() != 0 || !strings.Contains(out.String(), "gate: auto-archived 1 finished conversation(s): auto-done") || len(seenUpdates) != 1 {
		t.Fatalf("unexpected sweep output: out=%q err=%q updates=%v", out.String(), errBuf.String(), seenUpdates)
	}

	out.Reset()
	seenUpdates = nil
	runBestEffortArchiveSweep(context.Background(), "pr-watch", "127.0.0.1:8080", "tok", true, client, &out, &errBuf)
	if errBuf.Len() != 0 || !strings.Contains(out.String(), "DRY_RUN: pr-watch: would auto-archive 1 finished conversation(s): auto-done") || len(seenUpdates) != 0 {
		t.Fatalf("unexpected dry-run sweep output: out=%q err=%q updates=%v", out.String(), errBuf.String(), seenUpdates)
	}

	// Per-conversation archive error surfaces as a warning on stderr without failing.
	updateErrClient := newTestLSClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/product.v1.ConversationService/ListConversations":
			_, _ = w.Write([]byte(`{"conversations":[{"id":"auto-done","metadata":{"tags":["review-panel:auto"]},"annotations":{"title":"✅ PR #2"}}]}`))
		case "/product.v1.ConversationService/UpdateConversation":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("update boom"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	out.Reset()
	errBuf.Reset()
	runBestEffortArchiveSweep(context.Background(), "gate", "127.0.0.1:8080", "tok", false, updateErrClient, &out, &errBuf)
	if out.Len() != 0 || !strings.Contains(errBuf.String(), "warn: gate: archive-sweep failed for auto-done:") {
		t.Fatalf("expected per-conversation warning: out=%q err=%q", out.String(), errBuf.String())
	}

	// ListConversations error surfaces as a warning on stderr without failing.
	listErrClient := newTestLSClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("list boom"))
	}))
	out.Reset()
	errBuf.Reset()
	runBestEffortArchiveSweep(context.Background(), "pr-watch", "127.0.0.1:8080", "tok", false, listErrClient, &out, &errBuf)
	if out.Len() != 0 || !strings.Contains(errBuf.String(), "warn: pr-watch: archive-sweep failed:") {
		t.Fatalf("expected list failure warning: out=%q err=%q", out.String(), errBuf.String())
	}
}
