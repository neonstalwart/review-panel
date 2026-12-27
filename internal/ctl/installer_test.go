package ctl

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
		MinQuota5H:           0.25,
		MinQuotaWeekly:       0.20,
		MaxPendingReviews:    DefaultMaxPendingReviews,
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
		IssueWorker:          ResolvedRole{Enabled: true, Schedule: "*/15 * * * *", Model: DefaultModel},
		PRWatcher:            ResolvedRole{Enabled: true, Schedule: "*/15 * * * *", Model: DefaultModel},
		PRReviewer:           ResolvedRole{Enabled: true, Schedule: "*/15 * * * *", Model: DefaultModel},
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
	if !strings.Contains(workerPrompt, "1. Read `/tmp/demo/.agents/skills/demo-worker/SKILL.md`") || !strings.Contains(workerPrompt, "go test ./...") {
		t.Fatalf("unexpected worker prompt: %q", workerPrompt)
	}
	for _, tok := range []string{
		"skip `agent:in-progress` / `agent:pr-ready` / `agent:needs-human`",
		"do NOT close it",
		"remove `agent:in-progress` and `agent:approved` first, then add `agent:needs-human` in a separate call",
		"set conversation lifecycle to `waiting` as a standalone final tool call via `/sidecars/demo-issue-worker/autoworker lifecycle --state waiting --origin auto`",
	} {
		if !strings.Contains(workerPrompt, tok) {
			t.Errorf("worker prompt missing %q:\n%s", tok, workerPrompt)
		}
	}
	joinedGrants := strings.Join(workerCfg.AgentPermissions.AccessGrants, "\n")
	if !strings.Contains(joinedGrants, "command(go test)") || !strings.Contains(joinedGrants, "command(make lint)") || !strings.Contains(joinedGrants, "command(/sidecars/demo-issue-worker/autoworker lifecycle)") {
		t.Fatalf("missing verify/extra/lifecycle grants in worker sidecar: %q", joinedGrants)
	}
	// Without WorkerSkillPath, worker prompt still starts numbering at step 1.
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
	if !strings.Contains(fallbackPrompt, "\n1. Follow the repository's AGENTS.md") || !strings.Contains(fallbackPrompt, "\n2. Always invoke ") {
		t.Fatalf("expected step 1. numbering without WorkerSkillPath: %q", fallbackPrompt)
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
	for _, forbidden := range []string{"git add", "git commit", "git push", "go test", "gh pr edit", "gh api", "pr-review-defer-blackout", "pr-review-submit", "pr-review-publish", "pr-review-merge", "deploy-main", "conversation-lifecycle.py", "LIFECYCLE_SCRIPT="} {
		if strings.Contains(revStr, forbidden) {
			t.Errorf("artifact-mode reviewer sidecar unexpectedly contains %q", forbidden)
		}
	}
	if !strings.Contains(revStr, "command("+revBin+" lifecycle)") || !strings.Contains(revStr, "REVIEW_PANEL_CTL_BIN="+revBin) {
		t.Fatalf("expected narrow lifecycle subcommand grant and REVIEW_PANEL_CTL_BIN prompt var in reviewer sidecar:\n%s", revStr)
	}
	if strings.Contains(revStr, "`flash` subagents") || !strings.Contains(revStr, "fast mode per `shared/orchestrator.md`") {
		t.Fatalf("expected reviewer sidecar prompt to delegate fast-mode model selection to shared/orchestrator.md:\n%s", revStr)
	}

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
	if !strings.Contains(string(watchEnv), `VERIFY_CMD="go test ./..."`) || strings.Contains(string(watchEnv), "PR_REVIEW_MODE=") || strings.Contains(string(watchEnv), "MAX_OPEN_AGENT_PRS=") {
		t.Fatalf("unexpected watcher config.env:\n%s", watchEnv)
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
