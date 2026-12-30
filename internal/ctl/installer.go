package ctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	reviewpanel "review-panel"
)

const (
	RoleIssueWorker = "issue-worker"
	RolePRWatcher   = "pr-watcher"
	RolePRReviewer  = "pr-reviewer"
	RoleNeedsHuman  = "needs-human"
	RoleParkedAudit = "parked-audit"

	SidecarBinaryName           = "review-panel-ctl"
	LegacySidecarBinaryName     = "autoworker"
	IssueWorkerDocFilename      = "issue-worker.md"
	ParkedAuditDocFilename      = "parked-audit.md"
	ManagedMarkerFilename       = ".review-panel-ctl-managed"
	LegacyManagedMarkerFilename = ".autoworker-managed"
)

// AllRoles lists all supported sidecar roles in installation order.
var AllRoles = []string{RoleIssueWorker, RolePRWatcher, RolePRReviewer, RoleNeedsHuman, RoleParkedAudit}

// SidecarID returns <project>-<role>.
func SidecarID(projectName, role string) string {
	return projectName + "-" + role
}

func (p *ResolvedProject) roleConfig(role string) (ResolvedRole, error) {
	switch role {
	case RoleIssueWorker:
		return p.IssueWorker, nil
	case RolePRWatcher:
		return p.PRWatcher, nil
	case RolePRReviewer:
		return p.PRReviewer, nil
	case RoleNeedsHuman:
		return p.NeedsHuman, nil
	case RoleParkedAudit:
		return p.ParkedAudit, nil
	default:
		return ResolvedRole{}, fmt.Errorf("unknown role %q", role)
	}
}

type sidecarPermissions struct {
	WorkspaceURIs []string `json:"workspace_uris,omitempty"`
	AccessGrants  []string `json:"access_grants,omitempty"`
}

type sidecarConfig struct {
	Builtin          string              `json:"builtin"`
	Args             []string            `json:"args"`
	RestartPolicy    string              `json:"restart_policy"`
	DisplayName      string              `json:"display_name"`
	Description      string              `json:"description"`
	AgentPermissions *sidecarPermissions `json:"agent_permissions,omitempty"`
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func buildBlackoutPromptClause(b ResolvedBlackout, ctlBin string) string {
	if !b.Enabled {
		return ""
	}
	cal := b.CalendarID
	if cal == "" {
		cal = "primary"
	} else if b.IncludePrimary {
		cal = cal + " + primary"
	}
	cmdNote := ""
	if b.CalendarCommand != "" {
		cmdNote = fmt.Sprintf(" via `%s`", b.CalendarCommand)
	}
	lifecycleNote := ""
	if strings.TrimSpace(ctlBin) != "" {
		lifecycleNote = fmt.Sprintf(" (for scheduled/automated sidecar runs, call `%s lifecycle --state done --origin auto` as a standalone final tool call)", strings.TrimSpace(ctlBin))
	}
	return fmt.Sprintf("Before starting work, check calendar blackout (%s, next %dh%s) and defer cleanly if active%s.\n", cal, b.WindowHours, cmdNote, lifecycleNote)
}

// RenderIssueWorkerDoc renders the canonical shared/issue-worker.md template
// with project-specific parameters so sandboxed issue-worker runs can read it
// directly from their sidecar directory.
func RenderIssueWorkerDoc(p *ResolvedProject, binDest string) ([]byte, error) {
	if p == nil {
		return nil, errors.New("project is required")
	}
	ghBin := strings.TrimSpace(p.GHBin)
	if ghBin == "" {
		ghBin = DefaultGHBin
	}
	ctlBin := strings.TrimSpace(binDest)
	if ctlBin == "" {
		ctlBin = SidecarBinaryName
	}
	stateDir := strings.TrimSpace(p.StateDir)
	if stateDir == "" {
		stateDir = DefaultStateDir
	}
	branchPrefix := strings.TrimSpace(p.BranchPrefix)
	if branchPrefix == "" {
		branchPrefix = DefaultBranchPrefix
	}
	agentMarker := strings.TrimSpace(p.AgentMarker)
	if agentMarker == "" {
		agentMarker = DefaultAgentMarker
	}
	labels := p.Labels.WithDefaults()
	verifyCmd := strings.TrimSpace(p.VerifyCmd)
	if verifyCmd == "" {
		verifyCmd = "run the project's test suite"
	}
	blackoutClause := strings.TrimSpace(buildBlackoutPromptClause(p.Blackout, ctlBin))
	if blackoutClause == "" {
		blackoutClause = "None (calendar blackout disabled for this project)."
	}
	workerSkillRef := "None (follow repository `AGENTS.md` and `README.md`)."
	if strings.TrimSpace(p.WorkerSkillPath) != "" {
		workerSkillRef = fmt.Sprintf("`%s/%s`", p.RepoDir, p.WorkerSkillPath)
	}

	replacer := strings.NewReplacer(
		"{{PROJECT_NAME}}", p.Name,
		"{{REPO_DIR}}", p.RepoDir,
		"{{GH_BIN}}", ghBin,
		"{{CTL_BIN}}", ctlBin,
		"{{STATE_DIR}}", stateDir,
		"{{BRANCH_PREFIX}}", branchPrefix,
		"{{AGENT_MARKER}}", agentMarker,
		"{{LABEL_APPROVED}}", labels.Approved,
		"{{LABEL_IN_PROGRESS}}", labels.InProgress,
		"{{LABEL_PR_READY}}", labels.PRReady,
		"{{LABEL_NEEDS_HUMAN}}", labels.NeedsHuman,
		"{{LABEL_NEEDS_HUMAN_REVIEW}}", labels.NeedsHumanReview,
		"{{MIN_QUOTA_5H}}", strconv.FormatFloat(p.MinQuota5H, 'f', -1, 64),
		"{{MIN_QUOTA_WEEKLY}}", strconv.FormatFloat(p.MinQuotaWeekly, 'f', -1, 64),
		"{{VERIFY_CMD}}", verifyCmd,
		"{{BLACKOUT_CLAUSE}}", blackoutClause,
		"{{WORKER_SKILL_REF}}", workerSkillRef,
	)
	return []byte(replacer.Replace(reviewpanel.IssueWorkerTemplate)), nil
}

// RenderParkedAuditDoc renders the canonical shared/parked-audit.md template
// with project-specific parameters so sandboxed parked-audit runs can read it
// directly from their sidecar directory.
func RenderParkedAuditDoc(p *ResolvedProject, binDest string) ([]byte, error) {
	if p == nil {
		return nil, errors.New("project is required")
	}
	ghBin := strings.TrimSpace(p.GHBin)
	if ghBin == "" {
		ghBin = DefaultGHBin
	}
	ctlBin := strings.TrimSpace(binDest)
	if ctlBin == "" {
		ctlBin = SidecarBinaryName
	}
	cronTZ := strings.TrimSpace(p.CronTZ)
	if cronTZ == "" {
		cronTZ = DefaultCronTZ
	}
	staleDays := p.ParkedAuditStaleDays
	if staleDays <= 0 {
		staleDays = DefaultParkedAuditStaleDays
	}
	labels := p.Labels.WithDefaults()

	replacer := strings.NewReplacer(
		"{{PROJECT_NAME}}", p.Name,
		"{{REPO_DIR}}", p.RepoDir,
		"{{GH_BIN}}", ghBin,
		"{{CTL_BIN}}", ctlBin,
		"{{CRON_TZ}}", cronTZ,
		"{{STALE_DAYS}}", strconv.Itoa(staleDays),
		"{{LABEL_APPROVED}}", labels.Approved,
		"{{LABEL_PR_READY}}", labels.PRReady,
		"{{LABEL_SPEC_READY}}", labels.SpecReady,
		"{{LABEL_PARKED}}", labels.Parked,
	)
	return []byte(replacer.Replace(reviewpanel.ParkedAuditTemplate)), nil
}

func buildParkedAuditPrompt(p *ResolvedProject, binDest string) string {
	var b strings.Builder
	auditDocPath := filepath.Join(filepath.Dir(binDest), ParkedAuditDocFilename)
	staleDays := p.ParkedAuditStaleDays
	if staleDays <= 0 {
		staleDays = DefaultParkedAuditStaleDays
	}
	labels := p.Labels.WithDefaults()
	fmt.Fprintf(&b, "Run the strictly read-only `%s` parked-issues audit in `%s` (stale threshold: %d days, parked label: `%s`, spec-ready label: `%s`).\n\n", p.Name, p.RepoDir, staleDays, labels.Parked, labels.SpecReady)
	fmt.Fprintf(&b, "1. Read and follow the shared parked-issues audit procedure (`%s`) end to end.\n", auditDocPath)
	fmt.Fprintf(&b, "2. Strictly read-only: NEVER approve, close, comment on, edit, create, or relabel any GitHub issue or PR. Always invoke `%s` directly as the first token.\n", p.GHBin)
	fmt.Fprintf(&b, "3. Emit a compact 60-second digest (newly unblocked, parked with met triggers, top 3-5 stale unblocked `%s` issues, and potentially drifted/superseded specs) exclusively in this run transcript — or `Nothing to revisit.` if nothing is actionable.\n", labels.SpecReady)
	fmt.Fprintf(&b, "4. Call `%s lifecycle --state done --origin auto` as a standalone final tool call before exiting.\n\n", binDest)
	b.WriteString("Note: This is an unattended scheduled read-only audit—do not wait for interactive input.")
	return b.String()
}

func buildWorkerPrompt(p *ResolvedProject, binDest string) string {
	var b strings.Builder
	skillDesc := p.WorkerSkill
	if skillDesc == "" {
		skillDesc = "autonomous issue worker"
	}
	workerDocPath := filepath.Join(filepath.Dir(binDest), IssueWorkerDocFilename)
	if p.WorkerSkillPath != "" {
		fmt.Fprintf(&b, "Run the `%s` skill (`%s/%s`) in `%s`. (Quota, WIP cap, and queue gating already ran via `review-panel-ctl gate`; still confirm queue/blocker before claiming.)\n\n", skillDesc, p.RepoDir, p.WorkerSkillPath, p.RepoDir)
		fmt.Fprintf(&b, "1. Read the shared issue-worker procedure (`%s`) and project overrides (`%s/%s`), and follow them end to end.\n", workerDocPath, p.RepoDir, p.WorkerSkillPath)
	} else {
		fmt.Fprintf(&b, "Execute the `%s` issue-worker run in `%s`. (Quota, WIP cap, and queue gating already ran via `review-panel-ctl gate`; still confirm queue/blocker before claiming.)\n\n", p.Name, p.RepoDir)
		fmt.Fprintf(&b, "1. Read the shared issue-worker procedure (`%s`) and follow it alongside the repository's AGENTS.md and README.md conventions; never push directly to `main`.\n", workerDocPath)
	}
	if clause := buildBlackoutPromptClause(p.Blackout, binDest); clause != "" {
		b.WriteString("   " + clause)
	}
	fmt.Fprintf(&b, "2. Command hygiene: always invoke `%s` directly as the first token (never bare `gh` or `cd <worktree> && %s ...`), and always pass `--body-file <scratch-path>` for PR/issue/comment bodies (never inline `--body \"...\"`).\n", p.GHBin, p.GHBin)
	fmt.Fprintf(&b, "3. Isolate all edits, tests, commits, and pushes in `%s/worktrees/issue-<N>` (branch `%sissue-<N>` off `origin/main`; never push to `main` or install sidecars/plugins from an unmerged branch).", p.StateDir, p.BranchPrefix)
	if p.VerifyCmd != "" {
		fmt.Fprintf(&b, " Verify with `%s`.", p.VerifyCmd)
	}
	b.WriteString("\n")
	handoffState := "waiting"
	if p.NeedsHuman.Enabled {
		handoffState = "done"
	}
	fmt.Fprintf(&b, "4. On completion, open the PR (`Closes #<N>`, ending with `%s`), swap `%s` to `%s`, and run `%s pr-watch register --repo %s --pr <PR_NUM> --issue <N> --worktree %s/worktrees/issue-<N>`.", p.AgentMarker, p.Labels.InProgress, p.Labels.PRReady, binDest, p.RepoDir, p.StateDir)
	fmt.Fprintf(&b, " If no-op/blocked, do NOT close `#<N>`—comment via `--body-file`, remove `%s` and `%s` first then add `%s` in a separate call, and run `%s lifecycle --state %s --origin auto` as a standalone final tool call.", p.Labels.InProgress, p.Labels.Approved, p.Labels.NeedsHuman, binDest, handoffState)
	fmt.Fprintf(&b, " On empty-queue exit or transient quota/rate-limit deferral, run `%s lifecycle --state done --origin auto` as a standalone final tool call.\n\n", binDest)
	b.WriteString("Note: This is an unattended scheduled run for a pre-approved issue—do not wait for interactive plan approval. End with a concise status summary.")
	return b.String()
}

func buildReviewerPrompt(p *ResolvedProject, binDest string) string {
	var b strings.Builder
	skillDesc := p.ReviewerSkill
	if skillDesc == "" {
		skillDesc = "autonomous PR reviewer"
	}
	allowedCmds := "{pr-review-{claim,checkout,register,cleanup,release},lifecycle}"
	switch p.PRReviewMode {
	case "auto":
		allowedCmds = "{pr-review-{claim,checkout,submit,merge,register,cleanup,release},lifecycle}"
	case "draft":
		allowedCmds = "{pr-review-{claim,checkout,submit,publish,merge,register,cleanup,release},lifecycle}"
	}
	if p.ReviewerSkillPath != "" {
		fmt.Fprintf(&b, "Run the `%s` skill (`%s/%s`) in `%s` with `CRON_TZ=%s`, `REVIEW_PANEL_CTL_BIN=%s`.\n\n", skillDesc, p.RepoDir, p.ReviewerSkillPath, p.RepoDir, p.CronTZ, binDest)
		fmt.Fprintf(&b, "1. Read and follow `%s/%s` end to end using only `%s` (read-only) and `%s %s` for all state/worktree/review/lifecycle mutations.", p.RepoDir, p.ReviewerSkillPath, p.GHBin, binDest, allowedCmds)
	} else {
		fmt.Fprintf(&b, "Run the centralized `pr-reviewer` plugin skill in `%s` with `CRON_TZ=%s`, `REVIEW_PANEL_CTL_BIN=%s`, `STATE_DIR=%s`, `REVIEWER_MARKER_PREFIX=%s`, `AGENT_MARKER=%q`, `LABELS={review_in_progress=%s, needs_human=%s, needs_human_review=%s}`.\n\n", p.RepoDir, p.CronTZ, binDest, p.StateDir, p.ReviewerMarkerPrefix, p.AgentMarker, p.Labels.ReviewInProgress, p.Labels.NeedsHuman, p.Labels.NeedsHumanReview)
		fmt.Fprintf(&b, "1. Follow the `pr-reviewer` skill end to end using only `%s` (read-only) and `%s %s` for all state/worktree/review/lifecycle mutations.", p.GHBin, binDest, allowedCmds)
	}
	switch p.PRReviewMode {
	case "auto":
		b.WriteString(" NEVER call `pr-review-merge` during unattended runs.")
	case "draft":
		b.WriteString(" NEVER call `pr-review-publish` or `pr-review-merge` during unattended runs.")
	}
	b.WriteString("\n")
	if clause := buildBlackoutPromptClause(p.Blackout, ""); clause != "" {
		fmt.Fprintf(&b, "   %s   If active, call `%s pr-review-defer-blackout --repo %s --pr <N> --head-sha <sha>` and exit.\n", clause, binDest, p.RepoDir)
	}
	fmt.Fprintf(&b, "2. Run `review-panel` (`doc-review` for docs-only PRs, otherwise `code-review`, fast mode per `shared/orchestrator.md`) strictly read-only in `%s/%s/review-worktrees/pr-<N>` and write `review-pr-<N>.md` (mode=%s, max_rounds=%d).\n", p.RepoDir, p.StateDir, p.PRReviewMode, p.MaxReviewRounds)
	fmt.Fprintf(&b, "   For deferred-work requests, verify an open `%s` tracking issue read-only via `%s issue view <new> --json number,state,labels,url`: non-blocking items may be marked `Dismissed` (\"Deferred to #<new>\") once tracked, while blocking (`REQUEST_CHANGES`) items stay `Deferred` and pause in `approval` (`✋`).\n", p.Labels.NeedsHuman, p.GHBin)
	fmt.Fprintf(&b, "3. Always run `%s pr-review-cleanup` and `%s pr-review-release` as separate unconditional steps before exiting (never chained with `&&`).\n\n", binDest, binDest)
	b.WriteString("Note: This is an unattended scheduled run—do not wait for interactive approval. End with a concise status summary.")
	return b.String()
}

// RenderSidecarJSON renders least-privilege sidecar.json bytes for one project role.
func RenderSidecarJSON(p *ResolvedProject, role, binDest string) ([]byte, error) {
	rc, err := p.roleConfig(role)
	if err != nil {
		return nil, err
	}
	handlerArgs, err := RoleHandlerCommand(p, role, binDest)
	if err != nil {
		return nil, err
	}
	cronExpr := fmt.Sprintf("CRON_TZ=%s %s", p.CronTZ, rc.Schedule)
	scheduleArgs := append([]string{cronExpr}, handlerArgs...)

	var cfg sidecarConfig
	switch role {
	case RoleIssueWorker:
		grants := []string{
			fmt.Sprintf("command(%s pr-watch register)", binDest),
			fmt.Sprintf("command(%s lifecycle)", binDest),
			fmt.Sprintf("command(%s issue list)", p.GHBin),
			fmt.Sprintf("command(%s issue view)", p.GHBin),
			fmt.Sprintf("command(%s issue create)", p.GHBin),
			fmt.Sprintf("command(%s issue edit)", p.GHBin),
			fmt.Sprintf("command(%s issue comment)", p.GHBin),
			fmt.Sprintf("command(%s pr list)", p.GHBin),
			fmt.Sprintf("command(%s pr view)", p.GHBin),
			fmt.Sprintf("command(%s pr create)", p.GHBin),
			fmt.Sprintf("command(%s pr comment)", p.GHBin),
			fmt.Sprintf("command(%s pr checks)", p.GHBin),
			fmt.Sprintf("command(%s api repos/)", p.GHBin),
			"command(git status)",
			"command(git fetch)",
			"command(git ls-remote)",
			"command(git rev-parse)",
			"command(git worktree)",
			"command(git branch)",
			"command(git -C)",
			"command(git checkout)",
			"command(git diff)",
			"command(git add)",
			"command(git commit)",
			"command(git rebase)",
			"command(git push)",
		}
		grants = append(grants, p.VerifyAccessGrants...)
		grants = append(grants, rc.ExtraAccessGrants...)
		cfg = sidecarConfig{
			Builtin:       "schedule",
			Args:          scheduleArgs,
			RestartPolicy: "always",
			DisplayName:   fmt.Sprintf("%s Issue Worker", p.Name),
			Description:   fmt.Sprintf("Scheduled (%s), gated by review-panel-ctl gate (WIP cap, queue, quota), runs %s issue worker in an isolated %s/worktrees/issue-<N> worktree.", p.CronTZ, p.Name, p.StateDir),
			AgentPermissions: &sidecarPermissions{
				WorkspaceURIs: []string{"file://" + p.RepoDir},
				AccessGrants:  dedupeStrings(grants),
			},
		}

	case RolePRWatcher:
		cfg = sidecarConfig{
			Builtin:       "schedule",
			Args:          scheduleArgs,
			RestartPolicy: "always",
			DisplayName:   fmt.Sprintf("%s PR Watcher", p.Name),
			Description:   fmt.Sprintf("Scheduled (%s), checks watched %s* PRs for new feedback or failing checks and wakes the originating worker conversation.", p.CronTZ, p.BranchPrefix),
		}

	case RolePRReviewer:
		grants := []string{
			fmt.Sprintf("command(%s pr-review-claim)", binDest),
			fmt.Sprintf("command(%s pr-review-release)", binDest),
			fmt.Sprintf("command(%s pr-review-checkout)", binDest),
			fmt.Sprintf("command(%s pr-review-cleanup)", binDest),
			fmt.Sprintf("command(%s pr-review-register)", binDest),
			fmt.Sprintf("command(%s issue view)", p.GHBin),
			fmt.Sprintf("command(%s pr list)", p.GHBin),
			fmt.Sprintf("command(%s pr view)", p.GHBin),
			fmt.Sprintf("command(%s pr diff)", p.GHBin),
			fmt.Sprintf("command(%s pr checks)", p.GHBin),
			"command(git status)",
			"command(git diff)",
			"command(git log)",
			"command(git show)",
			"command(git rev-parse)",
		}
		if p.PRReviewMode == "auto" || p.PRReviewMode == "draft" {
			grants = append(grants,
				fmt.Sprintf("command(%s pr-review-submit)", binDest),
				fmt.Sprintf("command(%s pr-review-merge)", binDest),
			)
		}
		if p.PRReviewMode == "draft" {
			grants = append(grants, fmt.Sprintf("command(%s pr-review-publish)", binDest))
		}
		if p.Blackout.Enabled {
			grants = append(grants, fmt.Sprintf("command(%s pr-review-defer-blackout)", binDest))
		}
		grants = append(grants, fmt.Sprintf("command(%s lifecycle)", binDest))
		grants = append(grants, rc.ExtraAccessGrants...)
		cfg = sidecarConfig{
			Builtin:       "schedule",
			Args:          scheduleArgs,
			RestartPolicy: "always",
			DisplayName:   fmt.Sprintf("%s PR Reviewer", p.Name),
			Description:   fmt.Sprintf("Scheduled (%s), gated by review-panel-ctl pr-review-gate (dedup, round/attempt caps, archiving, quota), runs review-panel read-only in %s/review-worktrees/pr-<N>.", p.CronTZ, p.StateDir),
			AgentPermissions: &sidecarPermissions{
				WorkspaceURIs: []string{"file://" + p.RepoDir},
				AccessGrants:  dedupeStrings(grants),
			},
		}

	case RoleNeedsHuman:
		grants := []string{
			fmt.Sprintf("command(%s lifecycle)", binDest),
			fmt.Sprintf("command(%s issue list)", p.GHBin),
			fmt.Sprintf("command(%s issue view)", p.GHBin),
			fmt.Sprintf("command(%s pr list)", p.GHBin),
			fmt.Sprintf("command(%s pr view)", p.GHBin),
			"command(git status)",
			"command(git diff)",
			"command(git log)",
			"command(git show)",
		}
		grants = append(grants, rc.ExtraAccessGrants...)
		cfg = sidecarConfig{
			Builtin:       "schedule",
			Args:          scheduleArgs,
			RestartPolicy: "always",
			DisplayName:   fmt.Sprintf("%s Needs Human", p.Name),
			Description:   fmt.Sprintf("Scheduled (%s), monitors open issues labeled %s, launches or wakes a dedicated Antigravity conversation per issue (with cooldown and quota gating), and archives conversations when resolved.", p.CronTZ, p.Labels.NeedsHuman),
			AgentPermissions: &sidecarPermissions{
				WorkspaceURIs: []string{"file://" + p.RepoDir},
				AccessGrants:  dedupeStrings(grants),
			},
		}

	case RoleParkedAudit:
		grants := []string{
			fmt.Sprintf("command(%s lifecycle)", binDest),
			fmt.Sprintf("command(%s issue list)", p.GHBin),
			fmt.Sprintf("command(%s issue view)", p.GHBin),
			fmt.Sprintf("command(%s pr list)", p.GHBin),
			fmt.Sprintf("command(%s pr view)", p.GHBin),
			fmt.Sprintf("command(%s api repos/)", p.GHBin),
			"command(git status)",
			"command(git log)",
			"command(git show)",
		}
		grants = append(grants, rc.ExtraAccessGrants...)
		cfg = sidecarConfig{
			Builtin:       "schedule",
			Args:          scheduleArgs,
			RestartPolicy: "always",
			DisplayName:   fmt.Sprintf("%s Parked Audit", p.Name),
			Description:   fmt.Sprintf("Scheduled (%s), gated by review-panel-ctl parked-audit-gate (open unapproved issue scan, quota), runs a strictly read-only parked/unblocked/stale/drifted issues digest.", p.CronTZ),
			AgentPermissions: &sidecarPermissions{
				WorkspaceURIs: []string{"file://" + p.RepoDir},
				AccessGrants:  dedupeStrings(grants),
			},
		}
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func quotePinnedEnv(val string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`)
	return `"` + r.Replace(val) + `"`
}

func boolEnvStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

var commonPinnedEnvKeys = []string{
	"REVIEW_PANEL_CTL_STATE_DIR",
	"GITHUB_REPOSITORY",
	"GH_BIN",
	"MIN_QUOTA_5H",
	"MIN_QUOTA_WEEKLY",
	"GITHUB_APP_CLIENT_ID",
	"GITHUB_APP_INSTALLATION_ID",
	"GITHUB_APP_PRIVATE_KEY_PATH",
	"GITHUB_TOKEN_ENV",
	"GITHUB_BOT_LOGIN",
}

// PrivilegedEnvKeys returns the canonical list of pinned config.env keys applied
// for role (excluding PINNED_REPO_DIR, which is validated via ResolveAuthorizedRepoDir).
func PrivilegedEnvKeys(role string) []string {
	keys := make([]string, 0, len(commonPinnedEnvKeys)+12)
	keys = append(keys, commonPinnedEnvKeys...)
	switch role {
	case RoleIssueWorker:
		keys = append(keys,
			"ALLOWED_AUTHORS",
			"BRANCH_PREFIX",
			"LABEL_APPROVED",
			"LABEL_IN_PROGRESS",
			"LABEL_PR_READY",
			"LABEL_NEEDS_HUMAN",
			"MAX_OPEN_AGENT_PRS",
			"WATCHES_FILE",
		)
	case RolePRWatcher:
		keys = append(keys,
			"MODEL",
			"BRANCH_PREFIX",
			"AGENT_MARKER",
			"LABEL_NEEDS_HUMAN_REVIEW",
			"PR_WATCH_ALLOWED_AUTHORS",
			"WATCHES_FILE",
			"REVIEWS_FILE",
			"WORKER_SKILL",
			"VERIFY_CMD",
		)
	case RolePRReviewer:
		keys = append(keys,
			"AGENT_MARKER",
			"REVIEWER_MARKER_PREFIX",
			"LABEL_REVIEW_IN_PROGRESS",
			"LABEL_NEEDS_HUMAN_REVIEW",
			"PR_REVIEW_ALLOWED_AUTHORS",
			"MAX_PENDING_REVIEWS",
			"PR_REVIEW_MODE",
			"MAX_REVIEW_ROUNDS",
			"MAX_REVIEW_ATTEMPTS",
			"REVIEWS_FILE",
			"PR_REVIEW_SCRATCH_DIR",
			"BLACKOUT_ENABLED",
		)
	case RoleNeedsHuman:
		keys = append(keys,
			"MODEL",
			"ALLOWED_AUTHORS",
			"LABEL_APPROVED",
			"LABEL_NEEDS_HUMAN",
			"NEEDS_HUMAN_FILE",
			"NEEDS_HUMAN_COOLDOWN",
		)
	case RoleParkedAudit:
		keys = append(keys,
			"LABEL_APPROVED",
			"LABEL_PR_READY",
			"LABEL_SPEC_READY",
			"LABEL_PARKED",
			"PARKED_AUDIT_STALE_DAYS",
		)
	}
	return keys
}

// RenderPinnedConfigEnv renders the role-scoped 0600 sidecar-local config.env for a project role.
func RenderPinnedConfigEnv(p *ResolvedProject, role string) ([]byte, error) {
	rc, err := p.roleConfig(role)
	if err != nil {
		return nil, err
	}
	allowedCSV := strings.Join(p.AllowedAuthors, ",")
	var id GitHubIdentityConfig
	if role == RolePRReviewer {
		id = p.Identities.Reviewer
	} else {
		id = p.Identities.Builder
	}
	minQuota5H := p.MinQuota5H
	minQuotaWeekly := p.MinQuotaWeekly
	if role == RoleNeedsHuman {
		minQuota5H = p.NeedsHumanMinQuota5H
		minQuotaWeekly = p.NeedsHumanMinQuotaWeekly
	}
	needsHumanCooldown := strings.TrimSpace(p.NeedsHumanCooldown)
	if needsHumanCooldown == "" {
		needsHumanCooldown = DefaultNeedsHumanCooldown
	}
	values := map[string]string{
		"PINNED_REPO_DIR":             p.RepoDir,
		"REVIEW_PANEL_CTL_STATE_DIR":  p.StateDir,
		"GITHUB_REPOSITORY":           p.GitHubRepo,
		"GH_BIN":                      p.GHBin,
		"MIN_QUOTA_5H":                strconv.FormatFloat(minQuota5H, 'f', -1, 64),
		"MIN_QUOTA_WEEKLY":            strconv.FormatFloat(minQuotaWeekly, 'f', -1, 64),
		"GITHUB_APP_CLIENT_ID":        strings.TrimSpace(id.ClientID),
		"GITHUB_APP_INSTALLATION_ID":  strings.TrimSpace(id.InstallationID),
		"GITHUB_APP_PRIVATE_KEY_PATH": strings.TrimSpace(id.PrivateKeyPath),
		"GITHUB_TOKEN_ENV":            strings.TrimSpace(id.TokenEnv),
		"GITHUB_BOT_LOGIN":            strings.TrimSpace(id.BotLogin),
		"ALLOWED_AUTHORS":             allowedCSV,
		"PR_WATCH_ALLOWED_AUTHORS":    allowedCSV,
		"PR_REVIEW_ALLOWED_AUTHORS":   allowedCSV,
		"MODEL":                       rc.Model,
		"BRANCH_PREFIX":               p.BranchPrefix,
		"AGENT_MARKER":                p.AgentMarker,
		"REVIEWER_MARKER_PREFIX":      p.ReviewerMarkerPrefix,
		"LABEL_APPROVED":              p.Labels.Approved,
		"LABEL_IN_PROGRESS":           p.Labels.InProgress,
		"LABEL_PR_READY":              p.Labels.PRReady,
		"LABEL_NEEDS_HUMAN":           p.Labels.NeedsHuman,
		"LABEL_REVIEW_IN_PROGRESS":    p.Labels.ReviewInProgress,
		"LABEL_NEEDS_HUMAN_REVIEW":    p.Labels.NeedsHumanReview,
		"LABEL_SPEC_READY":            p.Labels.SpecReady,
		"LABEL_PARKED":                p.Labels.Parked,
		"PARKED_AUDIT_STALE_DAYS":     strconv.Itoa(p.ParkedAuditStaleDays),
		"MAX_OPEN_AGENT_PRS":          strconv.Itoa(p.MaxOpenAgentPRs),
		"MAX_PENDING_REVIEWS":         strconv.Itoa(p.MaxPendingReviews),
		"PR_REVIEW_MODE":              p.PRReviewMode,
		"MAX_REVIEW_ROUNDS":           strconv.Itoa(p.MaxReviewRounds),
		"MAX_REVIEW_ATTEMPTS":         strconv.Itoa(p.MaxReviewAttempts),
		"REVIEWS_FILE":                filepath.Join(p.RepoDir, p.StateDir, "pr-reviews.json"),
		"WATCHES_FILE":                filepath.Join(p.RepoDir, p.StateDir, "pr-watches.json"),
		"NEEDS_HUMAN_FILE":            filepath.Join(p.RepoDir, p.StateDir, "needs-human.json"),
		"NEEDS_HUMAN_COOLDOWN":        needsHumanCooldown,
		"PR_REVIEW_SCRATCH_DIR":       filepath.Join(p.RepoDir, p.StateDir, "review-scratch"),
		"WORKER_SKILL":                p.WorkerSkill,
		"VERIFY_CMD":                  p.VerifyCmd,
		"BLACKOUT_ENABLED":            boolEnvStr(p.Blackout.Enabled),
	}

	var b strings.Builder
	b.WriteString("# Installed by review-panel-ctl install (pinned outside repo)\n")
	fmt.Fprintf(&b, "PINNED_REPO_DIR=%s\n", quotePinnedEnv(values["PINNED_REPO_DIR"]))
	for _, k := range PrivilegedEnvKeys(role) {
		fmt.Fprintf(&b, "%s=%s\n", k, quotePinnedEnv(values[k]))
	}
	return []byte(b.String()), nil
}

func writeStreamAtomic(dest string, perm os.FileMode, write func(io.Writer) error) error {
	if info, err := os.Lstat(dest); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink %q", dest)
	}
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dest)+".*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeFileAtomic(dest string, data []byte, perm os.FileMode) error {
	return writeStreamAtomic(dest, perm, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func copyFileAtomic(src, dest string, perm os.FileMode) error {
	if info, err := os.Lstat(dest); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink %q", dest)
	}
	if srcInfo, err := os.Stat(src); err == nil {
		if dstInfo, derr := os.Stat(dest); derr == nil && os.SameFile(srcInfo, dstInfo) {
			return os.Chmod(dest, perm)
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeStreamAtomic(dest, perm, func(w io.Writer) error {
		_, err := io.Copy(w, in)
		return err
	})
}

// LabelLister returns the list of label names currently configured on a project's GitHub repository.
type LabelLister func(ctx context.Context, p *ResolvedProject) ([]string, error)

// RequiredLabels returns the deduplicated GitHub labels required by p's enabled roles in stable order.
func RequiredLabels(p *ResolvedProject) []string {
	if p == nil {
		return nil
	}
	var required []string
	if p.IssueWorker.Enabled {
		required = append(required,
			p.Labels.Approved,
			p.Labels.InProgress,
			p.Labels.PRReady,
			p.Labels.NeedsHuman,
			p.Labels.NeedsHumanReview,
		)
	}
	if p.PRWatcher.Enabled {
		required = append(required, p.Labels.NeedsHumanReview)
	}
	if p.PRReviewer.Enabled {
		required = append(required,
			p.Labels.ReviewInProgress,
			p.Labels.NeedsHumanReview,
		)
	}
	if p.NeedsHuman.Enabled {
		required = append(required, p.Labels.NeedsHuman)
	}
	if p.ParkedAudit.Enabled {
		required = append(required, p.Labels.Parked)
	}
	return dedupeStrings(required)
}

// CheckProjectLabels compares RequiredLabels(p) against existing repository labels
// returned by listLabels (case-insensitive, matching GitHub semantics) and returns
// any missing labels in stable order.
func CheckProjectLabels(ctx context.Context, p *ResolvedProject, listLabels LabelLister) ([]string, error) {
	required := RequiredLabels(p)
	if len(required) == 0 || listLabels == nil {
		return nil, nil
	}
	existing, err := listLabels(ctx, p)
	if err != nil {
		return nil, err
	}
	present := make(map[string]struct{}, len(existing))
	for _, name := range existing {
		if norm := strings.ToLower(strings.TrimSpace(name)); norm != "" {
			present[norm] = struct{}{}
		}
	}
	var missing []string
	for _, lbl := range required {
		if _, ok := present[strings.ToLower(lbl)]; !ok {
			missing = append(missing, lbl)
		}
	}
	return missing, nil
}

func resolveProjectGitHubSlug(ctx context.Context, p *ResolvedProject) (string, string, error) {
	if slug := strings.TrimSpace(p.GitHubRepo); slug != "" {
		return ParseGitHubRepoSlug(slug)
	}
	return ResolveRepoSlugFromGit(ctx, p.RepoDir)
}

func listProjectGitHubLabelsWithClient(ctx context.Context, p *ResolvedProject, baseURL string, httpClient *http.Client) ([]string, error) {
	if p == nil {
		return nil, errors.New("project is required")
	}
	owner, repo, err := resolveProjectGitHubSlug(ctx, p)
	if err != nil {
		return nil, err
	}
	identity := p.Identities.Builder
	if !identity.IsAppConfigured() && strings.TrimSpace(identity.TokenEnv) == "" {
		identity = p.Identities.Reviewer
	}
	creds, err := ResolveGitHubCredentials(ctx, GitHubCredentialOptions{
		Identity: identity,
		GHBin:    p.GHBin,
	})
	if err != nil {
		return nil, err
	}
	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      owner,
		Repo:       repo,
		Token:      creds.Token,
		HTTPClient: httpClient,
	}
	labels, err := client.ListRepoLabels(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(labels))
	for _, lbl := range labels {
		names = append(names, lbl.Name)
	}
	return names, nil
}

// ListProjectGitHubLabels resolves the project's GitHub repository slug and credentials,
// then lists all labels configured on the repository.
func ListProjectGitHubLabels(ctx context.Context, p *ResolvedProject) ([]string, error) {
	return listProjectGitHubLabelsWithClient(ctx, p, "", nil)
}

// InstallOptions configures InstallProject.
type InstallOptions struct {
	Context      context.Context
	Project      *ResolvedProject
	SidecarsDir  string
	BinaryPath   string
	DryRun       bool
	LabelChecker LabelLister
	Stdout       io.Writer
	Stderr       io.Writer
}

// InstalledSidecar describes one installed (or dry-run previewed) sidecar directory.
type InstalledSidecar struct {
	ID            string
	Role          string
	Dir           string
	ConfigPath    string
	Sidecar       string
	BinaryPath    string
	WorkerDocPath string
	AuditDocPath  string
}

func warnMissingProjectLabels(parentCtx context.Context, p *ResolvedProject, checker LabelLister, stderr io.Writer) {
	if checker == nil {
		return
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	checkCtx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
	defer cancel()

	missing, err := CheckProjectLabels(checkCtx, p, checker)
	if err != nil {
		fmt.Fprintf(stderr, "warn: project %q: skipping GitHub label check (%v)\n", p.Name, err)
		return
	}
	if len(missing) == 0 {
		return
	}
	ghBin := p.GHBin
	if strings.TrimSpace(ghBin) == "" {
		ghBin = DefaultGHBin
	}
	repoArg := ""
	if owner, repo, serr := resolveProjectGitHubSlug(checkCtx, p); serr == nil {
		repoArg = fmt.Sprintf(" --repo %s/%s", owner, repo)
	}
	fmt.Fprintf(stderr, "warn: project %q: missing required GitHub label(s): %s (create via: %s label create \"<label>\"%s --force)\n", p.Name, strings.Join(missing, ", "), ghBin, repoArg)
}

// InstallProject atomically installs all enabled roles for proj under sidecarsDir/<project>-<role>/.
func InstallProject(opts InstallOptions) ([]InstalledSidecar, error) {
	if opts.Project == nil {
		return nil, errors.New("project is required")
	}
	sidecarsDir := strings.TrimSpace(opts.SidecarsDir)
	if sidecarsDir == "" {
		return nil, errors.New("sidecars directory is required")
	}
	binSrc := strings.TrimSpace(opts.BinaryPath)
	if !opts.DryRun && binSrc == "" {
		return nil, errors.New("binary path is required")
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	if warn := ReviewModeDeprecationWarning(opts.Project.PRReviewMode); warn != "" {
		fmt.Fprintf(stderr, "warn: project %q: %s\n", opts.Project.Name, warn)
	}
	warnMissingProjectLabels(opts.Context, opts.Project, opts.LabelChecker, stderr)

	var results []InstalledSidecar
	for _, role := range AllRoles {
		rc, err := opts.Project.roleConfig(role)
		if err != nil {
			return nil, err
		}
		id := SidecarID(opts.Project.Name, role)
		dir := filepath.Join(sidecarsDir, id)
		if !rc.Enabled {
			if _, err := removeManagedSidecarDir(dir, opts.Project.Name, id, opts.DryRun, stdout); err != nil {
				return results, err
			}
			continue
		}
		binDest, err := SidecarBinaryPath(sidecarsDir, opts.Project.Name, role)
		if err != nil {
			return nil, err
		}
		sidecarDest := filepath.Join(dir, "sidecar.json")
		cfgDest := filepath.Join(dir, PinnedConfigFilename)

		sidecarBytes, err := RenderSidecarJSON(opts.Project, role, binDest)
		if err != nil {
			return nil, fmt.Errorf("render %s sidecar.json: %w", id, err)
		}
		cfgBytes, err := RenderPinnedConfigEnv(opts.Project, role)
		if err != nil {
			return nil, fmt.Errorf("render %s config.env: %w", id, err)
		}
		var workerDocDest string
		var workerDocBytes []byte
		if role == RoleIssueWorker {
			workerDocDest = filepath.Join(dir, IssueWorkerDocFilename)
			workerDocBytes, err = RenderIssueWorkerDoc(opts.Project, binDest)
			if err != nil {
				return nil, fmt.Errorf("render %s %s: %w", id, IssueWorkerDocFilename, err)
			}
		}
		var auditDocDest string
		var auditDocBytes []byte
		if role == RoleParkedAudit {
			auditDocDest = filepath.Join(dir, ParkedAuditDocFilename)
			auditDocBytes, err = RenderParkedAuditDoc(opts.Project, binDest)
			if err != nil {
				return nil, fmt.Errorf("render %s %s: %w", id, ParkedAuditDocFilename, err)
			}
		}

		res := InstalledSidecar{
			ID:            id,
			Role:          role,
			Dir:           dir,
			ConfigPath:    cfgDest,
			Sidecar:       sidecarDest,
			BinaryPath:    binDest,
			WorkerDocPath: workerDocDest,
			AuditDocPath:  auditDocDest,
		}
		if opts.DryRun {
			if workerDocDest != "" {
				fmt.Fprintf(stdout, "DRY_RUN: would install %s -> %s (mode=0700 dir, 0600 sidecar.json/config.env/%s)\n", id, dir, IssueWorkerDocFilename)
			} else if auditDocDest != "" {
				fmt.Fprintf(stdout, "DRY_RUN: would install %s -> %s (mode=0700 dir, 0600 sidecar.json/config.env/%s)\n", id, dir, ParkedAuditDocFilename)
			} else {
				fmt.Fprintf(stdout, "DRY_RUN: would install %s -> %s (mode=0700 dir, 0600 sidecar.json/config.env)\n", id, dir)
			}
			results = append(results, res)
			continue
		}

		if err := os.MkdirAll(sidecarsDir, 0o755); err != nil {
			return nil, err
		}
		if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing symlink sidecar directory %q", dir)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, err
		}
		if err := copyFileAtomic(binSrc, binDest, 0o755); err != nil {
			return nil, fmt.Errorf("install %s binary: %w", id, err)
		}
		if err := writeFileAtomic(sidecarDest, sidecarBytes, 0o600); err != nil {
			return nil, fmt.Errorf("install %s sidecar.json: %w", id, err)
		}
		if err := writeFileAtomic(cfgDest, cfgBytes, 0o600); err != nil {
			return nil, fmt.Errorf("install %s config.env: %w", id, err)
		}
		if workerDocDest != "" {
			if err := writeFileAtomic(workerDocDest, workerDocBytes, 0o600); err != nil {
				return nil, fmt.Errorf("install %s %s: %w", id, IssueWorkerDocFilename, err)
			}
		}
		if auditDocDest != "" {
			if err := writeFileAtomic(auditDocDest, auditDocBytes, 0o600); err != nil {
				return nil, fmt.Errorf("install %s %s: %w", id, ParkedAuditDocFilename, err)
			}
		}
		marker := fmt.Sprintf("project=%s\nrole=%s\n", opts.Project.Name, role)
		if err := writeFileAtomic(filepath.Join(dir, ManagedMarkerFilename), []byte(marker), 0o600); err != nil {
			return nil, fmt.Errorf("install %s marker: %w", id, err)
		}
		// Clean up legacy autoworker binary and marker if migrating an existing sidecar directory.
		for _, legacy := range []string{LegacySidecarBinaryName, LegacyManagedMarkerFilename} {
			lp := filepath.Join(dir, legacy)
			if info, err := os.Lstat(lp); err == nil && info.Mode().IsRegular() {
				_ = os.Remove(lp)
			}
		}
		fmt.Fprintf(stdout, "Installed %s (%s)\n", id, dir)
		results = append(results, res)
	}
	return results, nil
}

// InstallAllOptions configures InstallAllProjects.
type InstallAllOptions struct {
	Context      context.Context
	Registry     *ProjectRegistry
	HomeDir      string
	SidecarsDir  string
	BinaryPath   string
	DryRun       bool
	LabelChecker LabelLister
	Stdout       io.Writer
	Stderr       io.Writer
}

// InstallAllProjects pre-resolves every project in opts.Registry before mutating
// any sidecar directory, then installs all projects.
func InstallAllProjects(opts InstallAllOptions) ([]InstalledSidecar, error) {
	if opts.Registry == nil {
		return nil, errors.New("registry is required")
	}
	names := SortedProjectNames(opts.Registry)
	resolved := make([]*ResolvedProject, 0, len(names))
	for _, name := range names {
		proj, err := ResolveProject(opts.Registry, name, opts.HomeDir)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, proj)
	}
	var all []InstalledSidecar
	for _, proj := range resolved {
		installed, err := InstallProject(InstallOptions{
			Context:      opts.Context,
			Project:      proj,
			SidecarsDir:  opts.SidecarsDir,
			BinaryPath:   opts.BinaryPath,
			DryRun:       opts.DryRun,
			LabelChecker: opts.LabelChecker,
			Stdout:       opts.Stdout,
			Stderr:       opts.Stderr,
		})
		if err != nil {
			return nil, err
		}
		all = append(all, installed...)
	}
	return all, nil
}

func removeManagedSidecarDir(dir, projectName, id string, dryRun bool, stdout io.Writer) (bool, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("refusing to remove symlink sidecar directory %q", dir)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("refusing to remove non-directory %q", dir)
	}
	markerPath := filepath.Join(dir, ManagedMarkerFilename)
	raw, err := readNoFollowOwnerFile(markerPath, 4096, 0o022, true)
	if err != nil && errors.Is(err, os.ErrNotExist) {
		legacyMarkerPath := filepath.Join(dir, LegacyManagedMarkerFilename)
		raw, err = readNoFollowOwnerFile(legacyMarkerPath, 4096, 0o022, true)
	}
	if err != nil {
		return false, fmt.Errorf("refusing to remove unmanaged sidecar directory %q: %w", dir, err)
	}
	if !strings.Contains(string(raw), "project="+projectName+"\n") {
		return false, fmt.Errorf("sidecar directory %q does not belong to project %q", dir, projectName)
	}
	if dryRun {
		fmt.Fprintf(stdout, "DRY_RUN: would remove %s (%s)\n", id, dir)
	} else {
		if err := os.RemoveAll(dir); err != nil {
			return false, err
		}
		fmt.Fprintf(stdout, "Removed %s (%s)\n", id, dir)
	}
	return true, nil
}

// UninstallProject removes only review-panel-ctl-managed (or legacy autoworker-managed) sidecar directories belonging to projectName.
func UninstallProject(sidecarsDir, projectName string, dryRun bool, stdout io.Writer) ([]string, error) {
	if !validProjectNameRE.MatchString(strings.TrimSpace(projectName)) {
		return nil, fmt.Errorf("invalid project name %q", projectName)
	}
	if stdout == nil {
		stdout = io.Discard
	}
	var removed []string
	for _, role := range AllRoles {
		id := SidecarID(projectName, role)
		dir := filepath.Join(sidecarsDir, id)
		ok, err := removeManagedSidecarDir(dir, projectName, id, dryRun, stdout)
		if err != nil {
			return removed, err
		}
		if ok {
			removed = append(removed, dir)
		}
	}
	return removed, nil
}
