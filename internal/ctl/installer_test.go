package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRenderSidecarAndPinnedConfigLeastPrivilege(t *testing.T) {
	disabled := false
	proj := &ResolvedProject{
		Name:                 "demo",
		RepoDir:              "/tmp/demo",
		GitHubRepo:           "owner/demo",
		AllowedAuthors:       []string{"owner"},
		CronTZ:               "America/Denver",
		GHBin:                "/opt/homebrew/bin/gh",
		MinQuota5H:               0.25,
		MinQuotaWeekly:           0.20,
		NeedsHumanMinQuota5H:     0.10,
		NeedsHumanMinQuotaWeekly: 0.12,
		NeedsHumanCooldown:       "45m",
		MaxPendingReviews:        DefaultMaxPendingReviews,
		MaxOpenAgentPRs:      8,
		MaxReviewRounds:      2,
		MaxReviewAttempts:    2,
		PRReviewMode:         "artifact",
		StateDir:             ".demo",
		BranchPrefix:         "auto/",
		AgentMarker:          "<!-- demo-agent -->",
		ReviewerMarkerPrefix: "demo-reviewer",
		Labels:               LabelsConfig{}.WithDefaults(),
		Blackout:             ResolvedBlackout{Enabled: false, WindowHours: 12, IncludePrimary: true},
		VerifyCmd:            "go test ./...",
		VerifyAccessGrants:   []string{"command(go test)"},
		WorkerSkill:          "demo-worker",
		WorkerSkillPath:      ".agents/skills/demo-worker/SKILL.md",
		ReviewerSkill:        "demo-reviewer",
		ReviewerSkillPath:    ".agents/skills/demo-reviewer/SKILL.md",
		IssueWorker:              ResolvedRole{Enabled: true, Schedule: "*/15 * * * *", Model: DefaultModel},
		PRWatcher:                ResolvedRole{Enabled: true, Schedule: "*/15 * * * *", Model: DefaultModel},
		PRReviewer:               ResolvedRole{Enabled: true, Schedule: "*/15 * * * *", Model: DefaultModel},
		NeedsHuman:               ResolvedRole{Enabled: false, Schedule: "*/15 * * * *", Model: DefaultModel},
		Identities: IdentitiesConfig{
			Builder:  GitHubIdentityConfig{TokenEnv: "BUILDER_TOKEN", BotLogin: "demo-builder[bot]"},
			Reviewer: GitHubIdentityConfig{TokenEnv: "REVIEWER_TOKEN", BotLogin: "demo-reviewer[bot]"},
		},
	}

	// Issue worker sidecar renders Args, prompt substitutions, VerifyAccessGrants, and ExtraAccessGrants.
	proj.IssueWorker.ExtraAccessGrants = []string{"command(make lint)"}
	workerBytes, err := RenderSidecarJSON(proj, RoleIssueWorker, "/sidecars/demo-issue-worker/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	var workerCfg sidecarConfig
	if err := json.Unmarshal(workerBytes, &workerCfg); err != nil {
		t.Fatalf("invalid worker JSON: %v", err)
	}
	if len(workerCfg.Args) < 10 || workerCfg.Args[1] != "/sidecars/demo-issue-worker/autoworker" || workerCfg.Args[2] != "gate" {
		t.Fatalf("unexpected worker args: %#v", workerCfg.Args)
	}
	workerPrompt := workerCfg.Args[len(workerCfg.Args)-1]
	if !strings.Contains(workerPrompt, "1. Read the shared issue-worker procedure (`/sidecars/demo-issue-worker/issue-worker.md`) and project overrides (`/tmp/demo/.agents/skills/demo-worker/SKILL.md`)") || !strings.Contains(workerPrompt, "go test ./...") {
		t.Fatalf("unexpected worker prompt: %q", workerPrompt)
	}
	for _, tok := range []string{
		"always invoke `/opt/homebrew/bin/gh` directly as the first token (never bare `gh` or `cd <worktree> && /opt/homebrew/bin/gh ...`)",
		"always pass `--body-file <scratch-path>` for PR/issue/comment bodies (never inline `--body \"...\"`)",
		"do NOT close `#<N>`",
		"remove `agent:in-progress` and `agent:approved` first then add `agent:needs-human` in a separate call",
		"run `/sidecars/demo-issue-worker/autoworker lifecycle --state done --origin auto` as a standalone final tool call",
	} {
		if !strings.Contains(workerPrompt, tok) {
			t.Errorf("worker prompt missing %q:\n%s", tok, workerPrompt)
		}
	}
	joinedGrants := strings.Join(workerCfg.AgentPermissions.AccessGrants, "\n")
	if !strings.Contains(joinedGrants, "command(go test)") || !strings.Contains(joinedGrants, "command(make lint)") || !strings.Contains(joinedGrants, "command(/sidecars/demo-issue-worker/autoworker lifecycle)") || !strings.Contains(joinedGrants, "command(/opt/homebrew/bin/gh issue create)") {
		t.Fatalf("missing verify/extra/lifecycle/issue-create grants in worker sidecar: %q", joinedGrants)
	}
	// Without WorkerSkillPath, worker prompt still starts numbering at step 1 and references sidecar issue-worker.md.
	savedSkillPath := proj.WorkerSkillPath
	proj.WorkerSkillPath = ""
	fallbackBytes, err := RenderSidecarJSON(proj, RoleIssueWorker, "/sidecars/demo-issue-worker/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	var fallbackCfg sidecarConfig
	if err := json.Unmarshal(fallbackBytes, &fallbackCfg); err != nil {
		t.Fatal(err)
	}
	fallbackPrompt := fallbackCfg.Args[len(fallbackCfg.Args)-1]
	if !strings.Contains(fallbackPrompt, "\n1. Read the shared issue-worker procedure (`/sidecars/demo-issue-worker/issue-worker.md`) and follow it alongside the repository's AGENTS.md") || !strings.Contains(fallbackPrompt, "\n2. Command hygiene:") {
		t.Fatalf("expected step 1. numbering with shared doc without WorkerSkillPath: %q", fallbackPrompt)
	}
	proj.WorkerSkillPath = savedSkillPath

	// Exact key-set parity between RenderPinnedConfigEnv and PINNED_REPO_DIR + PrivilegedEnvKeys(role).
	for _, role := range AllRoles {
		raw, err := RenderPinnedConfigEnv(proj, role)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parseEnvReader(role, strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		expected := map[string]bool{"PINNED_REPO_DIR": true}
		for _, k := range PrivilegedEnvKeys(role) {
			expected[k] = true
		}
		if len(parsed) != len(expected) {
			t.Fatalf("%s key count mismatch: got=%v want=%v", role, parsed, expected)
		}
		for k := range expected {
			if _, ok := parsed[k]; !ok {
				t.Errorf("%s missing expected pinned key %q", role, k)
			}
		}
	}

	// Reviewer must be strictly read-only, omit pr-review-defer-blackout when blackout disabled,
	// and grant narrow access to `<binDest> lifecycle` instead of Python scripts.
	revBin := "/tmp/custom/demo-pr-reviewer/review-panel-ctl"
	revBytes, err := RenderSidecarJSON(proj, RolePRReviewer, revBin)
	if err != nil {
		t.Fatal(err)
	}
	revStr := string(revBytes)
	var revCfg sidecarConfig
	if err := json.Unmarshal(revBytes, &revCfg); err != nil {
		t.Fatalf("invalid reviewer JSON: %v", err)
	}
	for _, forbidden := range []string{"git add", "git commit", "git push", "go test", "gh pr edit", "gh issue create", "gh issue edit", "gh issue comment", "gh issue close", "gh api", "pr-review-defer-blackout", "pr-review-submit", "pr-review-publish", "pr-review-merge", "deploy-main", "conversation-lifecycle.py", "LIFECYCLE_SCRIPT="} {
		if strings.Contains(revStr, forbidden) {
			t.Errorf("artifact-mode reviewer sidecar unexpectedly contains %q", forbidden)
		}
	}
	if !strings.Contains(revStr, "command(/opt/homebrew/bin/gh issue view)") {
		t.Fatalf("expected read-only gh issue view grant in reviewer sidecar:\n%s", revStr)
	}
	revPrompt := revCfg.Args[len(revCfg.Args)-1]
	if !strings.Contains(revPrompt, "agent:needs-human") || !strings.Contains(revPrompt, "gh issue view <new>") {
		t.Fatalf("expected deferred-work verification rule in reviewer prompt:\n%s", revPrompt)
	}
	if !strings.Contains(revStr, "command("+revBin+" lifecycle)") || !strings.Contains(revStr, "REVIEW_PANEL_CTL_BIN="+revBin) {
		t.Fatalf("expected narrow lifecycle subcommand grant and REVIEW_PANEL_CTL_BIN prompt var in reviewer sidecar:\n%s", revStr)
	}
	if strings.Contains(revStr, "`flash` subagents") || !strings.Contains(revStr, "fast mode per `shared/orchestrator.md`") {
		t.Fatalf("expected reviewer sidecar prompt to delegate fast-mode model selection to shared/orchestrator.md:\n%s", revStr)
	}

	// Without ReviewerSkillPath, reviewer prompt delegates to the centralized pr-reviewer plugin skill.
	savedReviewerSkillPath := proj.ReviewerSkillPath
	proj.ReviewerSkillPath = ""
	revFallbackBytes, err := RenderSidecarJSON(proj, RolePRReviewer, revBin)
	if err != nil {
		t.Fatal(err)
	}
	var revFallbackCfg sidecarConfig
	if err := json.Unmarshal(revFallbackBytes, &revFallbackCfg); err != nil {
		t.Fatalf("invalid reviewer fallback JSON: %v", err)
	}
	revFallbackPrompt := revFallbackCfg.Args[len(revFallbackCfg.Args)-1]
	for _, want := range []string{
		"Run the centralized `pr-reviewer` plugin skill",
		"1. Follow the `pr-reviewer` skill end to end",
		"STATE_DIR=" + proj.StateDir,
		"REVIEWER_MARKER_PREFIX=" + proj.ReviewerMarkerPrefix,
		"AGENT_MARKER=" + `"` + proj.AgentMarker + `"`,
		"LABELS={review_in_progress=" + proj.Labels.ReviewInProgress + ", needs_human=" + proj.Labels.NeedsHuman + ", needs_human_review=" + proj.Labels.NeedsHumanReview + "}",
	} {
		if !strings.Contains(revFallbackPrompt, want) {
			t.Fatalf("expected centralized pr-reviewer prompt to contain %q when ReviewerSkillPath is empty: %q", want, revFallbackPrompt)
		}
	}
	proj.ReviewerSkillPath = savedReviewerSkillPath

	// Auto mode includes pr-review-submit and pr-review-merge, but omits deprecated pr-review-publish.
	proj.PRReviewMode = "auto"
	revAutoBytes, err := RenderSidecarJSON(proj, RolePRReviewer, "/sidecars/demo-pr-reviewer/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(revAutoBytes), "pr-review-submit") || !strings.Contains(string(revAutoBytes), "pr-review-merge") {
		t.Fatalf("expected auto-mode reviewer to include submit/merge grants:\n%s", revAutoBytes)
	}
	if strings.Contains(string(revAutoBytes), "pr-review-publish") {
		t.Fatalf("expected auto-mode reviewer to omit deprecated pr-review-publish grant:\n%s", revAutoBytes)
	}

	// Draft mode includes pr-review-submit, pr-review-publish, and pr-review-merge grants.
	proj.PRReviewMode = "draft"
	revDraftBytes, err := RenderSidecarJSON(proj, RolePRReviewer, "/sidecars/demo-pr-reviewer/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(revDraftBytes), "pr-review-submit") || !strings.Contains(string(revDraftBytes), "pr-review-publish") || !strings.Contains(string(revDraftBytes), "pr-review-merge") {
		t.Fatalf("expected draft-mode reviewer to include submit/publish/merge grants:\n%s", revDraftBytes)
	}
	if strings.Contains(string(revDraftBytes), "deploy-main") {
		t.Fatalf("draft-mode reviewer sidecar must never grant deploy-main:\n%s", revDraftBytes)
	}
	workerDeployBytes, err := RenderSidecarJSON(proj, RoleIssueWorker, "/sidecars/demo-issue-worker/review-panel-ctl")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(workerDeployBytes), "deploy-main") {
		t.Fatalf("issue-worker sidecar must never grant deploy-main:\n%s", workerDeployBytes)
	}
	proj.PRReviewMode = "artifact"

	// Enabling blackout adds pr-review-defer-blackout and calendar clause.
	proj.Blackout.Enabled = true
	proj.Blackout.CalendarID = "shows@example.com"
	revBOBytes, err := RenderSidecarJSON(proj, RolePRReviewer, "/sidecars/demo-pr-reviewer/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(revBOBytes), "pr-review-defer-blackout") || !strings.Contains(string(revBOBytes), "shows@example.com") {
		t.Fatalf("expected blackout grant and prompt clause when enabled:\n%s", revBOBytes)
	}
	if strings.Contains(string(revBOBytes), "lifecycle --state done") {
		t.Fatalf("expected reviewer blackout clause to omit lifecycle --state done:\n%s", revBOBytes)
	}

	// Enabling blackout on issue-worker includes lifecycle --state done --origin auto in the blackout clause,
	// and enabling needs_human switches the no-op/blocked handoff state from waiting to done.
	workerBOBytes, err := RenderSidecarJSON(proj, RoleIssueWorker, "/sidecars/demo-issue-worker/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	wantWorkerBO := "check calendar blackout (shows@example.com + primary, next 12h) and defer cleanly if active (for scheduled/automated sidecar runs, call `/sidecars/demo-issue-worker/autoworker lifecycle --state done --origin auto` as a standalone final tool call)."
	if !strings.Contains(string(workerBOBytes), wantWorkerBO) {
		t.Fatalf("expected issue-worker blackout clause %q in:\n%s", wantWorkerBO, workerBOBytes)
	}
	if !strings.Contains(string(workerBOBytes), "add `agent:needs-human` in a separate call, and run `/sidecars/demo-issue-worker/autoworker lifecycle --state waiting --origin auto`") {
		t.Fatalf("expected waiting handoff when needs_human is disabled:\n%s", workerBOBytes)
	}
	proj.NeedsHuman.Enabled = true
	workerNHBytes, err := RenderSidecarJSON(proj, RoleIssueWorker, "/sidecars/demo-issue-worker/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(workerNHBytes), "add `agent:needs-human` in a separate call, and run `/sidecars/demo-issue-worker/autoworker lifecycle --state done --origin auto`") {
		t.Fatalf("expected done handoff when needs_human is enabled:\n%s", workerNHBytes)
	}
	proj.NeedsHuman.Enabled = false

	// Watcher has no agent_permissions.
	watchBytes, err := RenderSidecarJSON(proj, RolePRWatcher, "/sidecars/demo-pr-watcher/autoworker")
	if err != nil {
		t.Fatal(err)
	}
	var watchCfg sidecarConfig
	if err := json.Unmarshal(watchBytes, &watchCfg); err != nil {
		t.Fatal(err)
	}
	if watchCfg.AgentPermissions != nil {
		t.Fatalf("expected watcher to have nil agent_permissions, got %+v", watchCfg.AgentPermissions)
	}

	// Pinned config uses role-scoped keys and drops unread PROJECT_NAME/SHOW_CALENDAR_ID/BLACKOUT_WINDOW_HOURS.
	workerEnv, err := RenderPinnedConfigEnv(proj, RoleIssueWorker)
	if err != nil {
		t.Fatal(err)
	}
	workerEnvStr := string(workerEnv)
	if !strings.Contains(workerEnvStr, `GITHUB_TOKEN_ENV="BUILDER_TOKEN"`) || !strings.Contains(workerEnvStr, `MAX_OPEN_AGENT_PRS="8"`) || !strings.Contains(workerEnvStr, `ALLOWED_AUTHORS="owner"`) {
		t.Fatalf("unexpected worker config.env:\n%s", workerEnvStr)
	}
	for _, unwanted := range []string{"PROJECT_NAME=", "SHOW_CALENDAR_ID=", "BLACKOUT_WINDOW_HOURS=", "BLACKOUT_INCLUDE_PRIMARY=", "BLACKOUT_COMMAND=", "PR_REVIEW_MODE=", "MAX_PENDING_REVIEWS="} {
		if strings.Contains(workerEnvStr, unwanted) {
			t.Errorf("worker config.env unexpectedly contains %q", unwanted)
		}
	}
	revEnv, err := RenderPinnedConfigEnv(proj, RolePRReviewer)
	if err != nil {
		t.Fatal(err)
	}
	revEnvStr := string(revEnv)
	if !strings.Contains(revEnvStr, `GITHUB_TOKEN_ENV="REVIEWER_TOKEN"`) || !strings.Contains(revEnvStr, `MAX_PENDING_REVIEWS="0"`) || !strings.Contains(revEnvStr, `BLACKOUT_ENABLED="1"`) {
		t.Fatalf("unexpected reviewer config.env:\n%s", revEnvStr)
	}
	for _, unwanted := range []string{"PROJECT_NAME=", "SHOW_CALENDAR_ID=", "MAX_OPEN_AGENT_PRS=", "WATCHES_FILE=", "VERIFY_CMD="} {
		if strings.Contains(revEnvStr, unwanted) {
			t.Errorf("reviewer config.env unexpectedly contains %q", unwanted)
		}
	}
	watchEnv, err := RenderPinnedConfigEnv(proj, RolePRWatcher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(watchEnv), `VERIFY_CMD="go test ./..."`) || !strings.Contains(string(watchEnv), `REVIEWS_FILE=`) || strings.Contains(string(watchEnv), "PR_REVIEW_MODE=") || strings.Contains(string(watchEnv), "MAX_OPEN_AGENT_PRS=") {
		t.Fatalf("unexpected watcher config.env:\n%s", watchEnv)
	}

	// Needs-human sidecar renders least-privilege grants, poll args, dedicated lower quota floors, and cooldown.
	nhBytes, err := RenderSidecarJSON(proj, RoleNeedsHuman, "/sidecars/demo-needs-human/review-panel-ctl")
	if err != nil {
		t.Fatal(err)
	}
	nhStr := string(nhBytes)
	var nhCfg sidecarConfig
	if err := json.Unmarshal(nhBytes, &nhCfg); err != nil {
		t.Fatalf("invalid needs-human JSON: %v", err)
	}
	if len(nhCfg.Args) != 6 || nhCfg.Args[2] != "needs-human" || nhCfg.Args[3] != "poll" {
		t.Fatalf("unexpected needs-human args: %#v", nhCfg.Args)
	}
	if nhCfg.AgentPermissions == nil || !strings.Contains(nhStr, "command(/sidecars/demo-needs-human/review-panel-ctl lifecycle)") || !strings.Contains(nhStr, "command(/opt/homebrew/bin/gh issue view)") {
		t.Fatalf("missing expected needs-human grants:\n%s", nhStr)
	}
	for _, forbidden := range []string{"gh issue edit", "gh issue comment", "gh issue close", "git add", "git commit", "git push", "pr create", "deploy-main"} {
		if strings.Contains(nhStr, forbidden) {
			t.Errorf("needs-human sidecar unexpectedly contains %q", forbidden)
		}
	}
	nhEnv, err := RenderPinnedConfigEnv(proj, RoleNeedsHuman)
	if err != nil {
		t.Fatal(err)
	}
	nhEnvStr := string(nhEnv)
	for _, want := range []string{`MIN_QUOTA_5H="0.1"`, `MIN_QUOTA_WEEKLY="0.12"`, `ALLOWED_AUTHORS="owner"`, `NEEDS_HUMAN_COOLDOWN="45m"`, `NEEDS_HUMAN_FILE="/tmp/demo/.demo/needs-human.json"`, `GITHUB_TOKEN_ENV="BUILDER_TOKEN"`, `LABEL_NEEDS_HUMAN="agent:needs-human"`} {
		if !strings.Contains(nhEnvStr, want) {
			t.Errorf("needs-human config.env missing %q:\n%s", want, nhEnvStr)
		}
	}
	if strings.Contains(nhEnvStr, "LABEL_IN_PROGRESS=") {
		t.Errorf("needs-human config.env unexpectedly contains unused LABEL_IN_PROGRESS:\n%s", nhEnvStr)
	}

	// RenderPinnedConfigEnv writes GITHUB_APP_CLIENT_ID and omits deprecated GITHUB_APP_ID.
	projWithApp := *proj
	projWithApp.Identities.Reviewer = GitHubIdentityConfig{
		ClientID:       "Iv23liDemoReviewer",
		InstallationID: "67890",
		PrivateKeyPath: "/tmp/reviewer.pem",
		BotLogin:       "demo-reviewer[bot]",
	}
	appRevEnv, err := RenderPinnedConfigEnv(&projWithApp, RolePRReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(appRevEnv), `GITHUB_APP_CLIENT_ID="Iv23liDemoReviewer"`) {
		t.Fatalf("expected GITHUB_APP_CLIENT_ID in reviewer config.env:\n%s", appRevEnv)
	}
	if strings.Contains(string(appRevEnv), "GITHUB_APP_ID=") {
		t.Fatalf("unexpected deprecated GITHUB_APP_ID in reviewer config.env:\n%s", appRevEnv)
	}

	// Disabled role skipped on install.
	proj.PRWatcher.Enabled = disabled
	sidecarsDir := filepath.Join(t.TempDir(), "sidecars")
	binSrc := filepath.Join(t.TempDir(), "autoworker")
	if err := os.WriteFile(binSrc, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	installed, err := InstallProject(InstallOptions{
		Project:     proj,
		SidecarsDir: sidecarsDir,
		BinaryPath:  binSrc,
		DryRun:      true,
		Stdout:      &out,
	})
	if err != nil || len(installed) != 2 {
		t.Fatalf("dry-run install = (%d, %v)", len(installed), err)
	}
	if !strings.Contains(out.String(), IssueWorkerDocFilename) || installed[0].WorkerDocPath == "" {
		t.Fatalf("expected dry-run install to preview %s and set WorkerDocPath, got out=%q installed=%+v", IssueWorkerDocFilename, out.String(), installed[0])
	}
	if _, err := os.Stat(sidecarsDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create sidecarsDir")
	}

	installed, err = InstallProject(InstallOptions{
		Project:     proj,
		SidecarsDir: sidecarsDir,
		BinaryPath:  binSrc,
		Stdout:      &out,
	})
	if err != nil || len(installed) != 2 {
		t.Fatalf("install = (%d, %v)", len(installed), err)
	}
	for _, s := range installed {
		dInfo, err := os.Stat(s.Dir)
		if err != nil || dInfo.Mode().Perm() != 0o700 {
			t.Fatalf("%s dir mode = %v err=%v, want 0700", s.ID, dInfo.Mode().Perm(), err)
		}
		for _, f := range []string{s.ConfigPath, s.Sidecar} {
			fInfo, err := os.Stat(f)
			if err != nil || fInfo.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %v err=%v, want 0600", f, fInfo.Mode().Perm(), err)
			}
		}
		bInfo, err := os.Stat(s.BinaryPath)
		if err != nil || bInfo.Mode().Perm() != 0o755 {
			t.Fatalf("%s mode = %v err=%v, want 0755", s.BinaryPath, bInfo.Mode().Perm(), err)
		}
		if s.Role == RoleIssueWorker {
			if s.WorkerDocPath == "" {
				t.Fatalf("%s missing WorkerDocPath", s.ID)
			}
			wInfo, err := os.Stat(s.WorkerDocPath)
			if err != nil || wInfo.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %v err=%v, want 0600", s.WorkerDocPath, wInfo.Mode().Perm(), err)
			}
			rawDoc, err := os.ReadFile(s.WorkerDocPath)
			if err != nil {
				t.Fatalf("read %s: %v", s.WorkerDocPath, err)
			}
			if strings.Contains(string(rawDoc), "{{") {
				t.Fatalf("rendered %s still contains unexpanded template placeholder", s.WorkerDocPath)
			}
			if !strings.Contains(string(rawDoc), "/tmp/demo") || !strings.Contains(string(rawDoc), "<!-- demo-agent -->") {
				t.Fatalf("rendered %s missing project parameters", s.WorkerDocPath)
			}
		} else {
			if s.WorkerDocPath != "" {
				t.Fatalf("%s unexpectedly set WorkerDocPath = %q", s.ID, s.WorkerDocPath)
			}
			if _, err := os.Stat(filepath.Join(s.Dir, IssueWorkerDocFilename)); !os.IsNotExist(err) {
				t.Fatalf("%s unexpectedly installed %s", s.ID, IssueWorkerDocFilename)
			}
		}
		loaded, err := LoadPinnedConfigNearExecutable(s.BinaryPath)
		if err != nil || !loaded.Exists || loaded.Vars["PINNED_REPO_DIR"] != "/tmp/demo" {
			t.Fatalf("LoadPinnedConfigNearExecutable(%s) = (%+v, %v)", s.BinaryPath, loaded, err)
		}
	}

	// Disabling a previously installed managed role removes its sidecar directory (previewed in dry-run).
	proj.PRWatcher.Enabled = true
	if _, err := InstallProject(InstallOptions{Project: proj, SidecarsDir: sidecarsDir, BinaryPath: binSrc, Stdout: &out}); err != nil {
		t.Fatalf("install with watcher enabled: %v", err)
	}
	watcherDir := filepath.Join(sidecarsDir, "demo-pr-watcher")
	if _, err := os.Stat(watcherDir); err != nil {
		t.Fatalf("expected watcherDir installed: %v", err)
	}
	proj.PRWatcher.Enabled = false
	out.Reset()
	if _, err := InstallProject(InstallOptions{Project: proj, SidecarsDir: sidecarsDir, BinaryPath: binSrc, DryRun: true, Stdout: &out}); err != nil {
		t.Fatalf("dry-run disable watcher: %v", err)
	}
	if !strings.Contains(out.String(), "DRY_RUN: would remove demo-pr-watcher") {
		t.Fatalf("expected dry-run removal preview, got %q", out.String())
	}
	if _, err := os.Stat(watcherDir); err != nil {
		t.Fatalf("dry-run must not delete watcherDir: %v", err)
	}
	if _, err := InstallProject(InstallOptions{Project: proj, SidecarsDir: sidecarsDir, BinaryPath: binSrc, Stdout: &out}); err != nil {
		t.Fatalf("disable watcher: %v", err)
	}
	if _, err := os.Stat(watcherDir); !os.IsNotExist(err) {
		t.Fatalf("expected disabled managed watcherDir removed, err=%v", err)
	}

	// Uninstall removes only managed dirs belonging to demo.
	if _, err := UninstallProject(sidecarsDir, "demo", false, &out); err != nil {
		t.Fatalf("UninstallProject: %v", err)
	}
	for _, s := range installed {
		if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed", s.Dir)
		}
	}

	// InstallAllProjects pre-resolves all projects before mutating sidecarsDir.
	preResolveDir := filepath.Join(t.TempDir(), "sidecars")
	badAllReg := &ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"aaa-valid": {RepoDir: t.TempDir()},
			"zzz-bad":   {RepoDir: t.TempDir(), PRReviewMode: "invalid-mode"},
		},
	}
	if _, err := InstallAllProjects(InstallAllOptions{
		Registry:    badAllReg,
		HomeDir:     t.TempDir(),
		SidecarsDir: preResolveDir,
		BinaryPath:  binSrc,
	}); err == nil {
		t.Fatal("expected InstallAllProjects error for invalid second project")
	}
	if _, err := os.Stat(preResolveDir); !os.IsNotExist(err) {
		t.Fatal("InstallAllProjects must not mutate sidecarsDir when a later project fails validation")
	}

	// Refuse uninstalling unmanaged directory.
	unmanaged := filepath.Join(sidecarsDir, "demo-pr-watcher")
	if err := os.MkdirAll(unmanaged, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallProject(sidecarsDir, "demo", false, &out); err == nil {
		t.Fatal("expected refusal removing unmanaged sidecar directory")
	}

	// Legacy autoworker binary and marker are cleaned up on install, and legacy marker is accepted by uninstall.
	legacySidecarsDir := filepath.Join(t.TempDir(), "legacy-sidecars")
	legacyDir := filepath.Join(legacySidecarsDir, SidecarID(proj.Name, RolePRReviewer))
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyBin := filepath.Join(legacyDir, LegacySidecarBinaryName)
	legacyMarker := filepath.Join(legacyDir, LegacyManagedMarkerFilename)
	if err := os.WriteFile(legacyBin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyMarker, []byte("project="+proj.Name+"\nrole="+RolePRReviewer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallProject(InstallOptions{
		Project:     proj,
		SidecarsDir: legacySidecarsDir,
		BinaryPath:  binSrc,
	}); err != nil {
		t.Fatalf("migrate legacy sidecar install: %v", err)
	}
	if _, err := os.Stat(legacyBin); !os.IsNotExist(err) {
		t.Fatalf("expected legacy autoworker binary removed on migrate")
	}
	if _, err := os.Stat(legacyMarker); !os.IsNotExist(err) {
		t.Fatalf("expected legacy .autoworker-managed marker removed on migrate")
	}
	if _, err := os.Stat(filepath.Join(legacyDir, SidecarBinaryName)); err != nil {
		t.Fatalf("expected review-panel-ctl binary installed: %v", err)
	}

	legacyOnlyDir := filepath.Join(t.TempDir(), "legacy-only-sidecars")
	legacyOnlyRole := filepath.Join(legacyOnlyDir, SidecarID(proj.Name, RoleIssueWorker))
	if err := os.MkdirAll(legacyOnlyRole, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyOnlyRole, LegacyManagedMarkerFilename), []byte("project="+proj.Name+"\nrole="+RoleIssueWorker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	removedLegacy, err := UninstallProject(legacyOnlyDir, proj.Name, false, nil)
	if err != nil || len(removedLegacy) != 1 {
		t.Fatalf("UninstallProject(legacy) = (%v, %v), want 1 removed", removedLegacy, err)
	}
}

func TestRequiredLabelsAndInstallLabelPreflight(t *testing.T) {
	baseProj := func() *ResolvedProject {
		return &ResolvedProject{
			Name:                 "demo",
			RepoDir:              t.TempDir(),
			GitHubRepo:           "owner/demo",
			AllowedAuthors:       []string{"owner"},
			CronTZ:               DefaultCronTZ,
			GHBin:                DefaultGHBin,
			MinQuota5H:           DefaultMinQuota5H,
			MinQuotaWeekly:       DefaultMinQuotaWeekly,
			MaxOpenAgentPRs:      DefaultMaxOpenAgentPRs,
			MaxReviewRounds:      DefaultMaxReviewRounds,
			MaxReviewAttempts:    2,
			PRReviewMode:         DefaultReviewMode,
			StateDir:             DefaultStateDir,
			BranchPrefix:         DefaultBranchPrefix,
			AgentMarker:          DefaultAgentMarker,
			ReviewerMarkerPrefix: DefaultReviewerMarkerPrefix,
			Labels:               LabelsConfig{}.WithDefaults(),
			IssueWorker:          ResolvedRole{Enabled: true, Schedule: DefaultCronSchedule, Model: DefaultModel},
			PRWatcher:            ResolvedRole{Enabled: false, Schedule: DefaultCronSchedule, Model: DefaultModel},
			PRReviewer:           ResolvedRole{Enabled: false, Schedule: DefaultCronSchedule, Model: DefaultModel},
		}
	}

	// RequiredLabels reflects enabled roles in stable, deduplicated order.
	workerOnly := baseProj()
	wantWorker := []string{"agent:approved", "agent:in-progress", "agent:pr-ready", "agent:needs-human", "needs-human-review"}
	if got := RequiredLabels(workerOnly); !reflect.DeepEqual(got, wantWorker) {
		t.Fatalf("RequiredLabels(workerOnly) = %v, want %v", got, wantWorker)
	}

	allEnabled := baseProj()
	allEnabled.PRWatcher.Enabled = true
	allEnabled.PRReviewer.Enabled = true
	wantAll := []string{"agent:approved", "agent:in-progress", "agent:pr-ready", "agent:needs-human", "needs-human-review", "agent:review-in-progress"}
	if got := RequiredLabels(allEnabled); !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("RequiredLabels(allEnabled) = %v, want %v", got, wantAll)
	}

	noneEnabled := baseProj()
	noneEnabled.IssueWorker.Enabled = false
	if got := RequiredLabels(noneEnabled); len(got) != 0 {
		t.Fatalf("RequiredLabels(noneEnabled) = %v, want empty", got)
	}

	// CheckProjectLabels matches case-insensitively and returns missing labels in stable order.
	missing, err := CheckProjectLabels(context.Background(), workerOnly, func(context.Context, *ResolvedProject) ([]string, error) {
		return []string{"Agent:Approved", "agent:in-progress", "AGENT:PR-READY", "agent:needs-human", "needs-human-review"}, nil
	})
	if err != nil || len(missing) != 0 {
		t.Fatalf("CheckProjectLabels(all present) = (%v, %v), want empty/nil", missing, err)
	}

	missing, err = CheckProjectLabels(context.Background(), workerOnly, func(context.Context, *ResolvedProject) ([]string, error) {
		return []string{"agent:approved", "agent:in-progress", "agent:pr-ready"}, nil
	})
	if err != nil || !reflect.DeepEqual(missing, []string{"agent:needs-human", "needs-human-review"}) {
		t.Fatalf("CheckProjectLabels(partial) = (%v, %v), want [agent:needs-human needs-human-review]", missing, err)
	}

	if _, err := CheckProjectLabels(context.Background(), workerOnly, func(context.Context, *ResolvedProject) ([]string, error) {
		return nil, errors.New("offline")
	}); err == nil {
		t.Fatal("CheckProjectLabels expected error when lister fails")
	}

	// InstallProject emits clear stderr warnings for missing labels without failing install (including dry-run).
	binSrc := filepath.Join(t.TempDir(), "review-panel-ctl")
	if err := os.WriteFile(binSrc, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sidecarsDir := filepath.Join(t.TempDir(), "sidecars")

	var stdout, stderr bytes.Buffer
	if _, err := InstallProject(InstallOptions{
		Project:     workerOnly,
		SidecarsDir: sidecarsDir,
		BinaryPath:  binSrc,
		DryRun:      true,
		LabelChecker: func(context.Context, *ResolvedProject) ([]string, error) {
			return []string{"agent:approved", "agent:in-progress", "agent:pr-ready"}, nil
		},
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		t.Fatalf("InstallProject(missing labels, dry-run) unexpected err: %v", err)
	}
	if !strings.Contains(stderr.String(), `missing required GitHub label(s): agent:needs-human, needs-human-review (create via: /opt/homebrew/bin/gh label create "<label>" --repo owner/demo --force)`) {
		t.Fatalf("expected missing label warning with --repo on stderr, got %q", stderr.String())
	}
	if strings.Contains(stdout.String(), "missing required GitHub label") {
		t.Fatalf("expected label warning only on stderr, got stdout=%q", stdout.String())
	}

	// No label warning when all required labels are present.
	stdout.Reset()
	stderr.Reset()
	if _, err := InstallProject(InstallOptions{
		Project:     workerOnly,
		SidecarsDir: sidecarsDir,
		BinaryPath:  binSrc,
		LabelChecker: func(context.Context, *ResolvedProject) ([]string, error) {
			return wantWorker, nil
		},
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		t.Fatalf("InstallProject(all labels present) unexpected err: %v", err)
	}
	if strings.Contains(stderr.String(), "label") {
		t.Fatalf("expected no label warning when all labels exist, got stderr=%q", stderr.String())
	}

	// Network/auth failure during label check emits a non-fatal warning on stderr.
	stdout.Reset()
	stderr.Reset()
	if _, err := InstallProject(InstallOptions{
		Project:     workerOnly,
		SidecarsDir: sidecarsDir,
		BinaryPath:  binSrc,
		DryRun:      true,
		LabelChecker: func(context.Context, *ResolvedProject) ([]string, error) {
			return nil, errors.New("network unreachable")
		},
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		t.Fatalf("InstallProject(label check error) should be non-fatal, got err: %v", err)
	}
	if !strings.Contains(stderr.String(), "skipping GitHub label check (network unreachable)") {
		t.Fatalf("expected skip warning on stderr, got %q", stderr.String())
	}

	// InstallAllProjects forwards LabelChecker to each resolved project.
	stdout.Reset()
	stderr.Reset()
	reg := &ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"alpha": {RepoDir: t.TempDir(), GitHubRepo: "owner/alpha"},
			"beta":  {RepoDir: t.TempDir(), GitHubRepo: "owner/beta"},
		},
	}
	checked := make(map[string]bool)
	if _, err := InstallAllProjects(InstallAllOptions{
		Registry:    reg,
		HomeDir:     t.TempDir(),
		SidecarsDir: filepath.Join(t.TempDir(), "all-sidecars"),
		BinaryPath:  binSrc,
		DryRun:      true,
		LabelChecker: func(_ context.Context, p *ResolvedProject) ([]string, error) {
			checked[p.Name] = true
			return []string{"agent:approved"}, nil
		},
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		t.Fatalf("InstallAllProjects(label check) unexpected err: %v", err)
	}
	if !checked["alpha"] || !checked["beta"] {
		t.Fatalf("expected LabelChecker invoked for alpha and beta, got %v", checked)
	}
	if !strings.Contains(stderr.String(), `project "alpha": missing required GitHub label(s):`) ||
		!strings.Contains(stderr.String(), `project "beta": missing required GitHub label(s):`) {
		t.Fatalf("expected missing label warnings for both projects, got stderr=%q", stderr.String())
	}

	// Caller context cancellation is forwarded to LabelChecker.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	stderr.Reset()
	var sawCanceled bool
	if _, err := InstallProject(InstallOptions{
		Context:     canceledCtx,
		Project:     workerOnly,
		SidecarsDir: sidecarsDir,
		BinaryPath:  binSrc,
		DryRun:      true,
		LabelChecker: func(ctx context.Context, _ *ResolvedProject) ([]string, error) {
			sawCanceled = errors.Is(ctx.Err(), context.Canceled)
			return nil, ctx.Err()
		},
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		t.Fatalf("InstallProject(canceled ctx) should be non-fatal, got err: %v", err)
	}
	if !sawCanceled {
		t.Fatal("expected canceled caller context to be forwarded to LabelChecker")
	}
}

func TestListProjectGitHubLabelsUsesRepoSlugAndGitOrigin(t *testing.T) {
	t.Setenv("TEST_LABEL_TOKEN", "tok-test")
	t.Setenv("GITHUB_REPOSITORY", "ambient/wrong-repo")

	// Create a local git repo with origin pointing to gitowner/gitrepo.
	repoDir := t.TempDir()
	for _, args := range [][]string{
		{"init", repoDir},
		{"-C", repoDir, "remote", "add", "origin", "https://github.com/gitowner/gitrepo.git"},
	} {
		cmd := exec.Command("git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	const baseURL = "http://github.test"
	var requestedPaths []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPaths = append(requestedPaths, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer tok-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"name":"agent:approved"},{"name":"needs-human-review"}]`))
	})
	httpClient := newTestHTTPClient(handler)

	// Explicit GitHubRepo overrides ambient GITHUB_REPOSITORY and git origin.
	projExplicit := &ResolvedProject{
		Name:       "explicit",
		RepoDir:    repoDir,
		GitHubRepo: "cfgowner/cfgrepo",
		Identities: IdentitiesConfig{Builder: GitHubIdentityConfig{TokenEnv: "TEST_LABEL_TOKEN"}},
	}
	labels, err := listProjectGitHubLabelsWithClient(context.Background(), projExplicit, baseURL, httpClient)
	if err != nil {
		t.Fatalf("listProjectGitHubLabelsWithClient(explicit): %v", err)
	}
	if !reflect.DeepEqual(labels, []string{"agent:approved", "needs-human-review"}) {
		t.Fatalf("unexpected labels: %v", labels)
	}
	if len(requestedPaths) != 1 || requestedPaths[0] != "/repos/cfgowner/cfgrepo/labels" {
		t.Fatalf("unexpected explicit request paths: %v", requestedPaths)
	}

	// Empty GitHubRepo ignores ambient GITHUB_REPOSITORY and uses git origin remote.
	requestedPaths = nil
	projGit := &ResolvedProject{
		Name:    "from-git",
		RepoDir: repoDir,
		Identities: IdentitiesConfig{
			Builder: GitHubIdentityConfig{TokenEnv: "TEST_LABEL_TOKEN"},
		},
	}
	labels, err = listProjectGitHubLabelsWithClient(context.Background(), projGit, baseURL, httpClient)
	if err != nil {
		t.Fatalf("listProjectGitHubLabelsWithClient(git origin): %v", err)
	}
	if !reflect.DeepEqual(labels, []string{"agent:approved", "needs-human-review"}) {
		t.Fatalf("unexpected labels from git origin: %v", labels)
	}
	if len(requestedPaths) != 1 || requestedPaths[0] != "/repos/gitowner/gitrepo/labels" {
		t.Fatalf("expected git origin path /repos/gitowner/gitrepo/labels, got %v", requestedPaths)
	}
}

func TestRenderIssueWorkerDoc(t *testing.T) {
	if _, err := RenderIssueWorkerDoc(nil, "/bin/ctl"); err == nil {
		t.Fatal("expected error for nil project")
	}

	proj := &ResolvedProject{
		Name:           "example-app",
		RepoDir:        "/Users/dev/code/example-app",
		GHBin:          "/opt/homebrew/bin/gh",
		MinQuota5H:     0.3,
		MinQuotaWeekly: 0.25,
		StateDir:       ".example-app",
		BranchPrefix:   "auto/",
		AgentMarker:    "<!-- example-app-agent -->",
		Labels: LabelsConfig{
			Approved:         "bot:ready",
			InProgress:       "bot:working",
			PRReady:          "bot:pr-open",
			NeedsHuman:       "bot:triage",
			ReviewInProgress: "bot:reviewing",
			NeedsHumanReview: "bot:needs-review",
		},
		VerifyCmd:       "go test ./... && go vet ./...",
		WorkerSkillPath: ".agents/skills/example-app-issue-worker/SKILL.md",
		Blackout: ResolvedBlackout{
			Enabled:         true,
			CalendarID:      "shows@example.com",
			WindowHours:     12,
			IncludePrimary:  true,
			CalendarCommand: "gcal-check",
		},
	}

	raw, err := RenderIssueWorkerDoc(proj, "/Users/dev/.gemini/config/sidecars/example-app-issue-worker/review-panel-ctl")
	if err != nil {
		t.Fatalf("RenderIssueWorkerDoc: %v", err)
	}
	doc := string(raw)
	if strings.Contains(doc, "{{") || strings.Contains(doc, "}}") {
		t.Fatalf("rendered issue-worker.md contains unexpanded placeholders:\n%s", doc)
	}
	for _, want := range []string{
		"`example-app`",
		"`/Users/dev/code/example-app`",
		"`/opt/homebrew/bin/gh`",
		"`/Users/dev/.gemini/config/sidecars/example-app-issue-worker/review-panel-ctl`",
		".example-app/worktrees/issue-<N>",
		"auto/issue-<N>",
		"<!-- example-app-agent -->",
		"bot:ready",
		"bot:working",
		"bot:pr-open",
		"bot:triage",
		"bot:needs-review",
		"go test ./... && go vet ./...",
		"shows@example.com + primary, next 12h via `gcal-check`) and defer cleanly if active (for scheduled/automated sidecar runs, call `/Users/dev/.gemini/config/sidecars/example-app-issue-worker/review-panel-ctl lifecycle --state done --origin auto` as a standalone final tool call).",
		"`/Users/dev/code/example-app/.agents/skills/example-app-issue-worker/SKILL.md`",
		"Always invoke `/opt/homebrew/bin/gh` directly as the first token",
		"/opt/homebrew/bin/gh issue edit <PR_NUM> --add-label \"bot:needs-review\"",
		"--body-file",
		"lifecycle --state done --origin auto",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("rendered issue-worker.md missing %q", want)
		}
	}
	if strings.Contains(doc, "pr edit <PR_NUM>") {
		t.Errorf("rendered issue-worker.md should use `issue edit <PR_NUM>` instead of `pr edit <PR_NUM>`")
	}

	// Defaults when optional fields (Blackout, VerifyCmd, WorkerSkillPath) are omitted.
	minimal := &ResolvedProject{
		Name:    "minimal",
		RepoDir: "/tmp/minimal",
		Labels:  LabelsConfig{}.WithDefaults(),
	}
	minRaw, err := RenderIssueWorkerDoc(minimal, "")
	if err != nil {
		t.Fatalf("RenderIssueWorkerDoc(minimal): %v", err)
	}
	minDoc := string(minRaw)
	if strings.Contains(minDoc, "{{") || strings.Contains(minDoc, "}}") {
		t.Fatalf("minimal rendered issue-worker.md contains unexpanded placeholders")
	}
	for _, want := range []string{
		"None (calendar blackout disabled for this project).",
		"run the project's test suite",
		"project-local worker skill overrides: None (follow repository `AGENTS.md` and `README.md`).",
	} {
		if !strings.Contains(minDoc, want) {
			t.Errorf("minimal rendered issue-worker.md missing %q", want)
		}
	}
}
