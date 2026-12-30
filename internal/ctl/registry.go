package ctl

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	RepoDefaultsFilename          = ".review-panel-ctl.json"
	LegacyRepoDefaultsFilename    = ".autoworker.json"
	maxRegistryFileBytes          = 1 << 20
	maxRepoDefaultsBytes          = 256 * 1024
	DefaultRegistryVersion        = 1
	DefaultWebhookListenAddr      = "127.0.0.1:8787"
	DefaultWebhookDebounceSeconds = 5
)

var validProjectNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// DefaultRegistryPath returns the host-level central project registry path.
func DefaultRegistryPath(homeDir string) string {
	return filepath.Join(homeDir, ".config", "review-panel-ctl", "projects.json")
}

// LegacyRegistryPath returns the pre-rename ~/.config/autoworker/projects.json path.
func LegacyRegistryPath(homeDir string) string {
	return filepath.Join(homeDir, ".config", "autoworker", "projects.json")
}

// ResolveDefaultRegistryPath returns DefaultRegistryPath when present, falling back
// to LegacyRegistryPath if the legacy registry exists, and otherwise DefaultRegistryPath.
func ResolveDefaultRegistryPath(homeDir string) string {
	primary := DefaultRegistryPath(homeDir)
	if _, err := os.Lstat(primary); err == nil {
		return primary
	}
	legacy := LegacyRegistryPath(homeDir)
	if _, err := os.Lstat(legacy); err == nil {
		return legacy
	}
	return primary
}

// DefaultSidecarsDir returns Antigravity's sidecars installation root.
func DefaultSidecarsDir(homeDir string) string {
	return filepath.Join(homeDir, ".gemini", "config", "sidecars")
}

// BlackoutConfig configures optional per-project calendar blackout gating (disabled by default).
type BlackoutConfig struct {
	Enabled         bool   `json:"enabled"`
	CalendarID      string `json:"calendar_id,omitempty"`
	WindowHours     int    `json:"window_hours,omitempty"`
	IncludePrimary  *bool  `json:"include_primary,omitempty"`
	CalendarCommand string `json:"calendar_command,omitempty"`
}

// IdentitiesConfig holds optional dedicated GitHub App / token-env identities per role.
type IdentitiesConfig struct {
	Builder  GitHubIdentityConfig `json:"builder,omitempty"`
	Reviewer GitHubIdentityConfig `json:"reviewer,omitempty"`
}

// RoleConfig configures one enabled sidecar role.
type RoleConfig struct {
	Enabled           *bool    `json:"enabled,omitempty"`
	Schedule          string   `json:"schedule,omitempty"`
	Model             string   `json:"model,omitempty"`
	ExtraAccessGrants []string `json:"extra_access_grants,omitempty"`
}

// RolesConfig groups per-role sidecar toggles and schedules.
type RolesConfig struct {
	IssueWorker RoleConfig `json:"issue_worker,omitempty"`
	PRWatcher   RoleConfig `json:"pr_watcher,omitempty"`
	PRReviewer  RoleConfig `json:"pr_reviewer,omitempty"`
	NeedsHuman  RoleConfig `json:"needs_human,omitempty"`
	ParkedAudit RoleConfig `json:"parked_audit,omitempty"`
}

// RegistryDefaults defines host-level defaults inherited by projects unless overridden.
type RegistryDefaults struct {
	CronTZ                   string   `json:"cron_tz,omitempty"`
	Schedule                 string   `json:"schedule,omitempty"`
	Model                    string   `json:"model,omitempty"`
	GHBin                    string   `json:"gh_bin,omitempty"`
	MinQuota5H               *float64 `json:"min_quota_5h,omitempty"`
	MinQuotaWeekly           *float64 `json:"min_quota_weekly,omitempty"`
	NeedsHumanMinQuota5H     *float64 `json:"needs_human_min_quota_5h,omitempty"`
	NeedsHumanMinQuotaWeekly *float64 `json:"needs_human_min_quota_weekly,omitempty"`
	NeedsHumanCooldown       string   `json:"needs_human_cooldown,omitempty"`
	ParkedAuditStaleDays     *int     `json:"parked_audit_stale_days,omitempty"`
	MaxPendingReviews        *int     `json:"max_pending_reviews,omitempty"`
	MaxOpenAgentPRs          *int     `json:"max_open_agent_prs,omitempty"`
	MaxReviewRounds          *int     `json:"max_review_rounds,omitempty"`
	MaxReviewAttempts        *int     `json:"max_review_attempts,omitempty"`
	PRReviewMode             string   `json:"pr_review_mode,omitempty"`
	StateDir                 string   `json:"state_dir,omitempty"`
	BranchPrefix             string   `json:"branch_prefix,omitempty"`
	AgentMarker              string   `json:"agent_marker,omitempty"`
	ReviewerMarkerPrefix     string   `json:"reviewer_marker_prefix,omitempty"`
}

// ProjectConfig defines one opted-in local repository in the central host registry.
type ProjectConfig struct {
	RepoDir                  string           `json:"repo_dir"`
	GitHubRepo               string           `json:"github_repo,omitempty"`
	AllowedAuthors           []string         `json:"allowed_authors,omitempty"`
	Roles                    RolesConfig      `json:"roles,omitempty"`
	CronTZ                   string           `json:"cron_tz,omitempty"`
	Schedule                 string           `json:"schedule,omitempty"`
	Model                    string           `json:"model,omitempty"`
	GHBin                    string           `json:"gh_bin,omitempty"`
	MinQuota5H               *float64         `json:"min_quota_5h,omitempty"`
	MinQuotaWeekly           *float64         `json:"min_quota_weekly,omitempty"`
	NeedsHumanMinQuota5H     *float64         `json:"needs_human_min_quota_5h,omitempty"`
	NeedsHumanMinQuotaWeekly *float64         `json:"needs_human_min_quota_weekly,omitempty"`
	NeedsHumanCooldown       string           `json:"needs_human_cooldown,omitempty"`
	ParkedAuditStaleDays     *int             `json:"parked_audit_stale_days,omitempty"`
	MaxPendingReviews        *int             `json:"max_pending_reviews,omitempty"`
	MaxOpenAgentPRs          *int             `json:"max_open_agent_prs,omitempty"`
	MaxReviewRounds          *int             `json:"max_review_rounds,omitempty"`
	MaxReviewAttempts        *int             `json:"max_review_attempts,omitempty"`
	PRReviewMode             string           `json:"pr_review_mode,omitempty"`
	StateDir                 string           `json:"state_dir,omitempty"`
	BranchPrefix             string           `json:"branch_prefix,omitempty"`
	AgentMarker              string           `json:"agent_marker,omitempty"`
	ReviewerMarkerPrefix     string           `json:"reviewer_marker_prefix,omitempty"`
	Labels                   LabelsConfig     `json:"labels,omitempty"`
	Blackout                 BlackoutConfig   `json:"blackout,omitempty"`
	Identities               IdentitiesConfig `json:"identities,omitempty"`
	VerifyCmd                string           `json:"verify_cmd,omitempty"`
	VerifyAccessGrants       []string         `json:"verify_access_grants,omitempty"`
	WorkerSkill              string           `json:"worker_skill,omitempty"`
	WorkerSkillPath          string           `json:"worker_skill_path,omitempty"`
	ReviewerSkill            string           `json:"reviewer_skill,omitempty"`
	ReviewerSkillPath        string           `json:"reviewer_skill_path,omitempty"`
}

// WebhookConfig configures the optional host-level `review-panel-ctl webhook serve` adapter.
// Host-level only in ~/.config/review-panel-ctl/projects.json (rejected in repo-local .review-panel-ctl.json).
type WebhookConfig struct {
	ListenAddr      string `json:"listen_addr,omitempty"`
	SecretPath      string `json:"secret_path,omitempty"`
	DebounceSeconds *int   `json:"debounce_seconds,omitempty"`
}

// ResolvedWebhookConfig holds validated host-level webhook adapter settings.
type ResolvedWebhookConfig struct {
	ListenAddr      string
	SecretPath      string
	DebounceSeconds int
}

// ProjectRegistry is the host-level ~/.config/review-panel-ctl/projects.json schema.
type ProjectRegistry struct {
	Version  int                      `json:"version,omitempty"`
	Defaults RegistryDefaults         `json:"defaults,omitempty"`
	Webhook  WebhookConfig            `json:"webhook,omitempty"`
	Projects map[string]ProjectConfig `json:"projects"`
}

// RepoDefaults holds strictly non-privileged defaults loaded from <repoDir>/.review-panel-ctl.json
// (with read-through fallback to legacy <repoDir>/.autoworker.json).
// Privileged keys (allowed_authors, pr_review_mode, verify_cmd, verify_access_grants,
// identities, blackout, repo_dir, github_repo, roles, webhook) are rejected via DisallowUnknownFields.
type RepoDefaults struct {
	StateDir                 string       `json:"state_dir,omitempty"`
	BranchPrefix             string       `json:"branch_prefix,omitempty"`
	AgentMarker              string       `json:"agent_marker,omitempty"`
	ReviewerMarkerPrefix     string       `json:"reviewer_marker_prefix,omitempty"`
	Labels                   LabelsConfig `json:"labels,omitempty"`
	MinQuota5H               *float64     `json:"min_quota_5h,omitempty"`
	MinQuotaWeekly           *float64     `json:"min_quota_weekly,omitempty"`
	NeedsHumanMinQuota5H     *float64     `json:"needs_human_min_quota_5h,omitempty"`
	NeedsHumanMinQuotaWeekly *float64     `json:"needs_human_min_quota_weekly,omitempty"`
	NeedsHumanCooldown       string       `json:"needs_human_cooldown,omitempty"`
	ParkedAuditStaleDays     *int         `json:"parked_audit_stale_days,omitempty"`
	MaxPendingReviews        *int         `json:"max_pending_reviews,omitempty"`
	MaxOpenAgentPRs          *int         `json:"max_open_agent_prs,omitempty"`
	MaxReviewRounds          *int         `json:"max_review_rounds,omitempty"`
	MaxReviewAttempts        *int         `json:"max_review_attempts,omitempty"`
	WorkerSkill              string       `json:"worker_skill,omitempty"`
	WorkerSkillPath          string       `json:"worker_skill_path,omitempty"`
	ReviewerSkill            string       `json:"reviewer_skill,omitempty"`
	ReviewerSkillPath        string       `json:"reviewer_skill_path,omitempty"`
}

// ResolvedRole holds resolved scheduling and permission configuration for one sidecar role.
type ResolvedRole struct {
	Enabled           bool
	Schedule          string
	Model             string
	ExtraAccessGrants []string
}

// ResolvedBlackout holds validated optional blackout configuration.
type ResolvedBlackout struct {
	Enabled         bool
	CalendarID      string
	WindowHours     int
	IncludePrimary  bool
	CalendarCommand string
}

// ResolvedProject is the merged, validated project definition ready for rendering/installation.
type ResolvedProject struct {
	Name                     string
	RepoDir                  string
	GitHubRepo               string
	AllowedAuthors           []string
	CronTZ                   string
	GHBin                    string
	MinQuota5H               float64
	MinQuotaWeekly           float64
	NeedsHumanMinQuota5H     float64
	NeedsHumanMinQuotaWeekly float64
	NeedsHumanCooldown       string
	ParkedAuditStaleDays     int
	MaxPendingReviews        int
	MaxOpenAgentPRs          int
	MaxReviewRounds          int
	MaxReviewAttempts        int
	PRReviewMode             string
	StateDir                 string
	BranchPrefix             string
	AgentMarker              string
	ReviewerMarkerPrefix     string
	Labels                   LabelsConfig
	Blackout                 ResolvedBlackout
	Identities               IdentitiesConfig
	VerifyCmd                string
	VerifyAccessGrants       []string
	WorkerSkill              string
	WorkerSkillPath          string
	ReviewerSkill            string
	ReviewerSkillPath        string
	IssueWorker              ResolvedRole
	PRWatcher                ResolvedRole
	PRReviewer               ResolvedRole
	NeedsHuman               ResolvedRole
	ParkedAudit              ResolvedRole
}

func decodeStrictJSON(path string, raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("parse %s: unexpected trailing JSON data", path)
	}
	return nil
}

// LoadProjectRegistry loads and strictly validates a host-level projects.json file.
func LoadProjectRegistry(path string) (*ProjectRegistry, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("registry path is required")
	}
	raw, err := readNoFollowOwnerFile(path, maxRegistryFileBytes, 0o022, true)
	if err != nil {
		return nil, err
	}
	var reg ProjectRegistry
	if err := decodeStrictJSON(path, raw, &reg); err != nil {
		return nil, err
	}
	if reg.Version != 0 && reg.Version != DefaultRegistryVersion {
		return nil, fmt.Errorf("unsupported registry version %d (expected %d)", reg.Version, DefaultRegistryVersion)
	}
	if len(reg.Projects) == 0 {
		return nil, fmt.Errorf("registry %s defines no projects", path)
	}
	return &reg, nil
}

// LoadRepoDefaults reads optional non-privileged defaults from <repoDir>/.review-panel-ctl.json
// (falling back to legacy <repoDir>/.autoworker.json when the primary file is absent).
// Missing files return (nil, nil). Unknown (including privileged) fields are rejected.
func LoadRepoDefaults(repoDir string) (*RepoDefaults, error) {
	path := filepath.Join(repoDir, RepoDefaultsFilename)
	raw, err := readNoFollowOwnerFile(path, maxRepoDefaultsBytes, 0, false)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		legacyPath := filepath.Join(repoDir, LegacyRepoDefaultsFilename)
		raw, err = readNoFollowOwnerFile(legacyPath, maxRepoDefaultsBytes, 0, false)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			return nil, err
		}
		path = legacyPath
	}
	var rd RepoDefaults
	if err := decodeStrictJSON(path, raw, &rd); err != nil {
		return nil, err
	}
	return &rd, nil
}

// SortedProjectNames returns the project keys in reg sorted lexicographically.
func SortedProjectNames(reg *ProjectRegistry) []string {
	if reg == nil {
		return nil
	}
	names := make([]string, 0, len(reg.Projects))
	for name := range reg.Projects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func validateCronSchedule(expr string) error {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return fmt.Errorf("invalid cron schedule %q (expected 5 fields)", expr)
	}
	return nil
}

func validateSkillRelPath(repoDir, raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if filepath.IsAbs(p) {
		return "", fmt.Errorf("skill path %q must be relative to repo_dir", raw)
	}
	clean := filepath.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("skill path %q escapes repo_dir", raw)
	}
	full := filepath.Join(repoDir, clean)
	resolvedRepo, err := resolvePathWithSymlinks(repoDir)
	if err != nil {
		return "", fmt.Errorf("resolve repo_dir %q: %w", repoDir, err)
	}
	resolvedFull, ferr := resolvePathWithSymlinks(full)
	if ferr != nil {
		return "", fmt.Errorf("resolve skill path %q: %w", raw, ferr)
	}
	rel, rerr := filepath.Rel(resolvedRepo, resolvedFull)
	if rerr != nil || rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("skill path %q escapes repo_dir", raw)
	}
	return filepath.ToSlash(clean), nil
}

func expandUserPath(raw, homeDir, label string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if strings.HasPrefix(p, "~/") {
		if strings.TrimSpace(homeDir) == "" {
			return "", fmt.Errorf("%s %q cannot expand '~/' without home directory", label, p)
		}
		p = filepath.Join(homeDir, p[2:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	return filepath.Clean(abs), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func firstFloat(def float64, vals ...*float64) float64 {
	for _, v := range vals {
		if v != nil {
			return *v
		}
	}
	return def
}

func firstInt(def int, vals ...*int) int {
	for _, v := range vals {
		if v != nil {
			return *v
		}
	}
	return def
}

func resolveRole(rc RoleConfig, defEnabled bool, defSchedule, defModel string) (ResolvedRole, error) {
	enabled := defEnabled
	if rc.Enabled != nil {
		enabled = *rc.Enabled
	}
	sched := firstNonEmpty(rc.Schedule, defSchedule, DefaultCronSchedule)
	if err := validateCronSchedule(sched); err != nil {
		return ResolvedRole{}, err
	}
	model := firstNonEmpty(rc.Model, defModel, DefaultModel)
	grants := make([]string, 0, len(rc.ExtraAccessGrants))
	for _, g := range rc.ExtraAccessGrants {
		if t := strings.TrimSpace(g); t != "" {
			grants = append(grants, t)
		}
	}
	return ResolvedRole{
		Enabled:           enabled,
		Schedule:          sched,
		Model:             model,
		ExtraAccessGrants: grants,
	}, nil
}

// ResolveProject merges project > registry defaults > non-privileged .review-panel-ctl.json (or legacy .autoworker.json) > built-in safe defaults
// and validates every resolved field.
func ResolveProject(reg *ProjectRegistry, name, homeDir string) (*ResolvedProject, error) {
	if reg == nil {
		return nil, errors.New("registry is required")
	}
	projectName := strings.TrimSpace(name)
	if !validProjectNameRE.MatchString(projectName) {
		return nil, fmt.Errorf("invalid project name %q (expected lowercase alphanumeric, ., _, or -)", name)
	}
	pc, ok := reg.Projects[projectName]
	if !ok {
		return nil, fmt.Errorf("project %q not found in registry", projectName)
	}

	repoRaw := strings.TrimSpace(pc.RepoDir)
	if repoRaw == "" {
		return nil, fmt.Errorf("project %q: repo_dir is required", projectName)
	}
	repoDir, err := expandUserPath(repoRaw, homeDir, fmt.Sprintf("project %q: repo_dir", projectName))
	if err != nil {
		return nil, err
	}

	repoDefaults, err := LoadRepoDefaults(repoDir)
	if err != nil {
		return nil, fmt.Errorf("project %q: %w", projectName, err)
	}
	if repoDefaults == nil {
		repoDefaults = &RepoDefaults{}
	}

	ghRepo := strings.TrimSpace(pc.GitHubRepo)
	if ghRepo != "" {
		if _, _, err := ParseGitHubRepoSlug(ghRepo); err != nil {
			return nil, fmt.Errorf("project %q: invalid github_repo %q: %w", projectName, ghRepo, err)
		}
	}

	cronTZ := firstNonEmpty(pc.CronTZ, reg.Defaults.CronTZ, DefaultCronTZ)
	if _, err := time.LoadLocation(cronTZ); err != nil {
		return nil, fmt.Errorf("project %q: invalid cron_tz %q: %w", projectName, cronTZ, err)
	}

	min5h := firstFloat(DefaultMinQuota5H, pc.MinQuota5H, reg.Defaults.MinQuota5H, repoDefaults.MinQuota5H)
	if min5h < 0 || min5h > 1 {
		return nil, fmt.Errorf("project %q: min_quota_5h=%v must be in [0, 1]", projectName, min5h)
	}
	minWeekly := firstFloat(DefaultMinQuotaWeekly, pc.MinQuotaWeekly, reg.Defaults.MinQuotaWeekly, repoDefaults.MinQuotaWeekly)
	if minWeekly < 0 || minWeekly > 1 {
		return nil, fmt.Errorf("project %q: min_quota_weekly=%v must be in [0, 1]", projectName, minWeekly)
	}
	nhMin5h := firstFloat(DefaultNeedsHumanMinQuota5H, pc.NeedsHumanMinQuota5H, reg.Defaults.NeedsHumanMinQuota5H, repoDefaults.NeedsHumanMinQuota5H)
	if nhMin5h < 0 || nhMin5h > 1 {
		return nil, fmt.Errorf("project %q: needs_human_min_quota_5h=%v must be in [0, 1]", projectName, nhMin5h)
	}
	nhMinWeekly := firstFloat(DefaultNeedsHumanMinQuotaWeekly, pc.NeedsHumanMinQuotaWeekly, reg.Defaults.NeedsHumanMinQuotaWeekly, repoDefaults.NeedsHumanMinQuotaWeekly)
	if nhMinWeekly < 0 || nhMinWeekly > 1 {
		return nil, fmt.Errorf("project %q: needs_human_min_quota_weekly=%v must be in [0, 1]", projectName, nhMinWeekly)
	}
	nhCooldown := firstNonEmpty(pc.NeedsHumanCooldown, reg.Defaults.NeedsHumanCooldown, repoDefaults.NeedsHumanCooldown, DefaultNeedsHumanCooldown)
	if dur, err := time.ParseDuration(nhCooldown); err != nil {
		return nil, fmt.Errorf("project %q: invalid needs_human_cooldown %q: %w", projectName, nhCooldown, err)
	} else if dur < 0 {
		return nil, fmt.Errorf("project %q: needs_human_cooldown=%q must be >= 0", projectName, nhCooldown)
	}
	parkedStaleDays := firstInt(DefaultParkedAuditStaleDays, pc.ParkedAuditStaleDays, reg.Defaults.ParkedAuditStaleDays, repoDefaults.ParkedAuditStaleDays)
	if parkedStaleDays <= 0 {
		return nil, fmt.Errorf("project %q: parked_audit_stale_days=%d must be > 0", projectName, parkedStaleDays)
	}

	maxPending := firstInt(DefaultMaxPendingReviews, pc.MaxPendingReviews, reg.Defaults.MaxPendingReviews, repoDefaults.MaxPendingReviews)
	if maxPending < 0 {
		return nil, fmt.Errorf("project %q: max_pending_reviews=%d must be >= 0", projectName, maxPending)
	}
	maxOpen := firstInt(DefaultMaxOpenAgentPRs, pc.MaxOpenAgentPRs, reg.Defaults.MaxOpenAgentPRs, repoDefaults.MaxOpenAgentPRs)
	if maxOpen < 0 {
		return nil, fmt.Errorf("project %q: max_open_agent_prs=%d must be >= 0", projectName, maxOpen)
	}
	maxRounds := firstInt(DefaultMaxReviewRounds, pc.MaxReviewRounds, reg.Defaults.MaxReviewRounds, repoDefaults.MaxReviewRounds)
	if maxRounds <= 0 {
		return nil, fmt.Errorf("project %q: max_review_rounds=%d must be > 0", projectName, maxRounds)
	}
	maxAttempts := firstInt(DefaultMaxReviewAttempts, pc.MaxReviewAttempts, reg.Defaults.MaxReviewAttempts, repoDefaults.MaxReviewAttempts)
	if maxAttempts <= 0 {
		return nil, fmt.Errorf("project %q: max_review_attempts=%d must be > 0", projectName, maxAttempts)
	}

	reviewMode := strings.ToLower(firstNonEmpty(pc.PRReviewMode, reg.Defaults.PRReviewMode, DefaultReviewMode))
	switch reviewMode {
	case "artifact", "draft", "auto":
	default:
		return nil, fmt.Errorf("project %q: invalid pr_review_mode %q (expected artifact, draft, or auto)", projectName, reviewMode)
	}

	stateDir, err := NormalizeStateDirName(firstNonEmpty(pc.StateDir, reg.Defaults.StateDir, repoDefaults.StateDir), DefaultStateDir)
	if err != nil {
		return nil, fmt.Errorf("project %q: %w", projectName, err)
	}
	branchPrefix, err := ValidateBranchPrefix(firstNonEmpty(pc.BranchPrefix, reg.Defaults.BranchPrefix, repoDefaults.BranchPrefix, DefaultBranchPrefix))
	if err != nil {
		return nil, fmt.Errorf("project %q: %w", projectName, err)
	}
	agentMarker, err := ValidateAgentMarker(firstNonEmpty(pc.AgentMarker, reg.Defaults.AgentMarker, repoDefaults.AgentMarker, DefaultAgentMarker))
	if err != nil {
		return nil, fmt.Errorf("project %q: %w", projectName, err)
	}
	reviewerPrefix, err := ValidateReviewerMarkerPrefix(firstNonEmpty(pc.ReviewerMarkerPrefix, reg.Defaults.ReviewerMarkerPrefix, repoDefaults.ReviewerMarkerPrefix, DefaultReviewerMarkerPrefix))
	if err != nil {
		return nil, fmt.Errorf("project %q: %w", projectName, err)
	}

	labels := LabelsConfig{
		Approved:         firstNonEmpty(pc.Labels.Approved, repoDefaults.Labels.Approved),
		InProgress:       firstNonEmpty(pc.Labels.InProgress, repoDefaults.Labels.InProgress),
		PRReady:          firstNonEmpty(pc.Labels.PRReady, repoDefaults.Labels.PRReady),
		NeedsHuman:       firstNonEmpty(pc.Labels.NeedsHuman, repoDefaults.Labels.NeedsHuman),
		ReviewInProgress: firstNonEmpty(pc.Labels.ReviewInProgress, repoDefaults.Labels.ReviewInProgress),
		NeedsHumanReview: firstNonEmpty(pc.Labels.NeedsHumanReview, repoDefaults.Labels.NeedsHumanReview),
		SpecReady:        firstNonEmpty(pc.Labels.SpecReady, repoDefaults.Labels.SpecReady),
		Parked:           firstNonEmpty(pc.Labels.Parked, repoDefaults.Labels.Parked),
	}.WithDefaults()
	for _, lf := range []struct {
		name string
		val  *string
	}{
		{"labels.approved", &labels.Approved},
		{"labels.in_progress", &labels.InProgress},
		{"labels.pr_ready", &labels.PRReady},
		{"labels.needs_human", &labels.NeedsHuman},
		{"labels.review_in_progress", &labels.ReviewInProgress},
		{"labels.needs_human_review", &labels.NeedsHumanReview},
		{"labels.spec_ready", &labels.SpecReady},
		{"labels.parked", &labels.Parked},
	} {
		validated, lerr := ValidateLabel(lf.name, *lf.val)
		if lerr != nil {
			return nil, fmt.Errorf("project %q: %w", projectName, lerr)
		}
		*lf.val = validated
	}

	identities := pc.Identities
	expandKeyPath := func(label string, id *GitHubIdentityConfig) error {
		expanded, err := expandUserPath(id.PrivateKeyPath, homeDir, fmt.Sprintf("project %q: %s.private_key_path", projectName, label))
		if err != nil {
			return err
		}
		id.PrivateKeyPath = expanded
		return id.Validate()
	}
	if err := expandKeyPath("identities.builder", &identities.Builder); err != nil {
		return nil, err
	}
	if err := expandKeyPath("identities.reviewer", &identities.Reviewer); err != nil {
		return nil, err
	}

	includePrimary := true
	if pc.Blackout.IncludePrimary != nil {
		includePrimary = *pc.Blackout.IncludePrimary
	}
	windowHours := pc.Blackout.WindowHours
	if windowHours == 0 {
		windowHours = DefaultBlackoutWindowHours
	}
	if windowHours < 1 || windowHours > 24 {
		return nil, fmt.Errorf("project %q: blackout.window_hours=%d must be in [1, 24]", projectName, windowHours)
	}
	blackout := ResolvedBlackout{
		Enabled:         pc.Blackout.Enabled,
		CalendarID:      strings.TrimSpace(pc.Blackout.CalendarID),
		WindowHours:     windowHours,
		IncludePrimary:  includePrimary,
		CalendarCommand: strings.TrimSpace(pc.Blackout.CalendarCommand),
	}

	workerSkillPath, err := validateSkillRelPath(repoDir, firstNonEmpty(pc.WorkerSkillPath, repoDefaults.WorkerSkillPath))
	if err != nil {
		return nil, fmt.Errorf("project %q: worker_skill_path: %w", projectName, err)
	}
	reviewerSkillPath, err := validateSkillRelPath(repoDir, firstNonEmpty(pc.ReviewerSkillPath, repoDefaults.ReviewerSkillPath))
	if err != nil {
		return nil, fmt.Errorf("project %q: reviewer_skill_path: %w", projectName, err)
	}

	defSched := firstNonEmpty(pc.Schedule, reg.Defaults.Schedule, DefaultCronSchedule)
	defModel := firstNonEmpty(pc.Model, reg.Defaults.Model, DefaultModel)

	issueWorker, err := resolveRole(pc.Roles.IssueWorker, true, defSched, defModel)
	if err != nil {
		return nil, fmt.Errorf("project %q: roles.issue_worker: %w", projectName, err)
	}
	prWatcher, err := resolveRole(pc.Roles.PRWatcher, true, defSched, defModel)
	if err != nil {
		return nil, fmt.Errorf("project %q: roles.pr_watcher: %w", projectName, err)
	}
	prReviewer, err := resolveRole(pc.Roles.PRReviewer, true, defSched, defModel)
	if err != nil {
		return nil, fmt.Errorf("project %q: roles.pr_reviewer: %w", projectName, err)
	}
	needsHuman, err := resolveRole(pc.Roles.NeedsHuman, false, defSched, defModel)
	if err != nil {
		return nil, fmt.Errorf("project %q: roles.needs_human: %w", projectName, err)
	}
	parkedAudit, err := resolveRole(pc.Roles.ParkedAudit, false, DefaultParkedAuditSchedule, defModel)
	if err != nil {
		return nil, fmt.Errorf("project %q: roles.parked_audit: %w", projectName, err)
	}

	allowed := make([]string, 0, len(pc.AllowedAuthors)+2)
	seenAllowed := make(map[string]struct{}, len(pc.AllowedAuthors)+2)
	addAllowed := func(raw string) {
		t := strings.TrimSpace(raw)
		if t == "" {
			return
		}
		low := strings.ToLower(t)
		if _, dup := seenAllowed[low]; dup {
			return
		}
		seenAllowed[low] = struct{}{}
		allowed = append(allowed, t)
	}
	for _, a := range pc.AllowedAuthors {
		addAllowed(a)
	}
	// GitHub App bots carry author_association="NONE", so configured bot logins are automatically trusted.
	addAllowed(identities.Builder.BotLogin)
	addAllowed(identities.Reviewer.BotLogin)

	verifyGrants := make([]string, 0, len(pc.VerifyAccessGrants))
	for _, g := range pc.VerifyAccessGrants {
		if t := strings.TrimSpace(g); t != "" {
			verifyGrants = append(verifyGrants, t)
		}
	}

	return &ResolvedProject{
		Name:                 projectName,
		RepoDir:              repoDir,
		GitHubRepo:           ghRepo,
		AllowedAuthors:       allowed,
		CronTZ:               cronTZ,
		GHBin:                firstNonEmpty(pc.GHBin, reg.Defaults.GHBin, DefaultGHBin),
		MinQuota5H:               min5h,
		MinQuotaWeekly:           minWeekly,
		NeedsHumanMinQuota5H:     nhMin5h,
		NeedsHumanMinQuotaWeekly: nhMinWeekly,
		NeedsHumanCooldown:       nhCooldown,
		ParkedAuditStaleDays:     parkedStaleDays,
		MaxPendingReviews:        maxPending,
		MaxOpenAgentPRs:      maxOpen,
		MaxReviewRounds:      maxRounds,
		MaxReviewAttempts:    maxAttempts,
		PRReviewMode:         reviewMode,
		StateDir:             stateDir,
		BranchPrefix:         branchPrefix,
		AgentMarker:          agentMarker,
		ReviewerMarkerPrefix: reviewerPrefix,
		Labels:               labels,
		Blackout:             blackout,
		Identities:           identities,
		VerifyCmd:            strings.TrimSpace(pc.VerifyCmd),
		VerifyAccessGrants:   verifyGrants,
		WorkerSkill:          firstNonEmpty(pc.WorkerSkill, repoDefaults.WorkerSkill),
		WorkerSkillPath:      workerSkillPath,
		ReviewerSkill:        firstNonEmpty(pc.ReviewerSkill, repoDefaults.ReviewerSkill),
		ReviewerSkillPath:    reviewerSkillPath,
		IssueWorker:              issueWorker,
		PRWatcher:                prWatcher,
		PRReviewer:               prReviewer,
		NeedsHuman:               needsHuman,
		ParkedAudit:              parkedAudit,
	}, nil
}

// ValidateWebhookListenAddr checks that addr is a valid host:port with an explicit host
// (preventing accidental wildcard binds like ":8787") and numeric port in [0, 65535].
func ValidateWebhookListenAddr(addr string) (string, error) {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return DefaultWebhookListenAddr, nil
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid webhook listen_addr %q: %w", addr, err)
	}
	if strings.TrimSpace(host) == "" {
		return "", fmt.Errorf("webhook listen_addr %q must specify an explicit host (for example %s)", addr, DefaultWebhookListenAddr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", fmt.Errorf("invalid webhook listen_addr port %q (expected 0-65535)", portStr)
	}
	return trimmed, nil
}

// ResolveWebhookConfig resolves and validates the optional host-level webhook block
// in ~/.config/review-panel-ctl/projects.json.
func ResolveWebhookConfig(reg *ProjectRegistry, homeDir string) (ResolvedWebhookConfig, error) {
	if reg == nil {
		return ResolvedWebhookConfig{}, errors.New("registry is required")
	}
	wc := reg.Webhook
	listenAddr, err := ValidateWebhookListenAddr(wc.ListenAddr)
	if err != nil {
		return ResolvedWebhookConfig{}, err
	}

	debounce := DefaultWebhookDebounceSeconds
	if wc.DebounceSeconds != nil {
		debounce = *wc.DebounceSeconds
	}
	if debounce < 0 {
		return ResolvedWebhookConfig{}, fmt.Errorf("webhook debounce_seconds=%d must be >= 0", debounce)
	}

	secretPath, err := expandUserPath(wc.SecretPath, homeDir, "webhook secret_path")
	if err != nil {
		return ResolvedWebhookConfig{}, err
	}

	return ResolvedWebhookConfig{
		ListenAddr:      listenAddr,
		SecretPath:      secretPath,
		DebounceSeconds: debounce,
	}, nil
}
