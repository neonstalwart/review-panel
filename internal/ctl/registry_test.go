package ctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadProjectRegistrySecurityAndPrecedence(t *testing.T) {
	home := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "my-repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".agents", "skills", "worker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".agents", "skills", "worker", "SKILL.md"), []byte("# skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Non-privileged repo defaults.
	repoDefaults := `{
  "state_dir": ".custom",
  "branch_prefix": "bot/",
  "agent_marker": "<!-- repo-agent -->",
  "reviewer_marker_prefix": "repo-reviewer",
  "labels": {
    "needs_human": "repo:needs-human"
  },
  "min_quota_5h": 0.4,
  "max_pending_reviews": 3,
  "worker_skill": "repo-worker",
  "worker_skill_path": ".agents/skills/worker/SKILL.md"
}`
	if err := os.WriteFile(filepath.Join(repoDir, RepoDefaultsFilename), []byte(repoDefaults), 0o644); err != nil {
		t.Fatal(err)
	}

	regPath := filepath.Join(t.TempDir(), "projects.json")
	regJSON := `{
  "version": 1,
  "defaults": {
    "cron_tz": "America/Denver",
    "min_quota_5h": 0.3,
    "pr_review_mode": "draft"
  },
  "projects": {
    "alpha": {
      "repo_dir": "` + repoDir + `",
      "github_repo": "neonstalwart/alpha",
      "allowed_authors": ["alice"],
      "max_pending_reviews": 7,
      "identities": {
        "builder": {
          "client_id": "Iv23liAlphaBuilder",
          "installation_id": "202",
          "private_key_path": "~/keys/builder.pem",
          "bot_login": "alpha-builder[bot]"
        },
        "reviewer": {
          "token_env": "ALPHA_REV_TOKEN",
          "bot_login": "alpha-reviewer[bot]"
        }
      },
      "verify_cmd": "go test ./...",
      "verify_access_grants": ["command(go test)"]
    }
  }
}`
	if err := os.WriteFile(regPath, []byte(regJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := LoadProjectRegistry(regPath)
	if err != nil {
		t.Fatalf("LoadProjectRegistry: %v", err)
	}
	proj, err := ResolveProject(reg, "alpha", home)
	if err != nil {
		t.Fatalf("ResolveProject: %v", err)
	}
	// Precedence: project (7) > registry defaults (0.3) > repo defaults (0.4, .custom) > built-in safe defaults.
	if proj.MaxPendingReviews != 7 {
		t.Fatalf("MaxPendingReviews = %d, want 7", proj.MaxPendingReviews)
	}
	if proj.MinQuota5H != 0.3 {
		t.Fatalf("MinQuota5H = %v, want 0.3 (registry overrides repo)", proj.MinQuota5H)
	}
	if proj.StateDir != ".custom" || proj.BranchPrefix != "bot/" || proj.AgentMarker != "<!-- repo-agent -->" || proj.ReviewerMarkerPrefix != "repo-reviewer" {
		t.Fatalf("unexpected repo defaults applied: %+v", proj)
	}
	if proj.Labels.NeedsHuman != "repo:needs-human" || proj.Labels.Approved != DefaultLabelApproved {
		t.Fatalf("unexpected labels resolved: %+v", proj.Labels)
	}
	if proj.PRReviewMode != "draft" || proj.Blackout.Enabled {
		t.Fatalf("unexpected mode/blackout: mode=%q blackout=%+v", proj.PRReviewMode, proj.Blackout)
	}
	if proj.WorkerSkillPath != ".agents/skills/worker/SKILL.md" {
		t.Fatalf("WorkerSkillPath = %q", proj.WorkerSkillPath)
	}
	// ~/ private_key_path is expanded against homeDir.
	wantKey := filepath.Join(home, "keys", "builder.pem")
	if proj.Identities.Builder.PrivateKeyPath != wantKey {
		t.Fatalf("PrivateKeyPath = %q, want %q", proj.Identities.Builder.PrivateKeyPath, wantKey)
	}
	if proj.Identities.Builder.ClientID != "Iv23liAlphaBuilder" {
		t.Fatalf("unexpected builder identity ClientID: %+v", proj.Identities.Builder)
	}

	// Reject deprecated app_id field in projects.json via strict JSON decoding.
	deprecatedRegPath := filepath.Join(t.TempDir(), "deprecated.json")
	deprecatedJSON := `{
  "version": 1,
  "projects": {
    "alpha": {
      "repo_dir": "` + repoDir + `",
      "github_repo": "neonstalwart/alpha",
      "allowed_authors": ["alice"],
      "identities": {
        "builder": {
          "app_id": "101",
          "installation_id": "202",
          "private_key_path": "~/keys/builder.pem",
          "bot_login": "alpha-builder[bot]"
        }
      }
    }
  }
}`
	if err := os.WriteFile(deprecatedRegPath, []byte(deprecatedJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProjectRegistry(deprecatedRegPath); err == nil || !strings.Contains(err.Error(), "app_id") {
		t.Fatalf("expected deprecated app_id to be rejected, got %v", err)
	}
	// Configured bot logins are automatically added to AllowedAuthors.
	gotAllowed := strings.Join(proj.AllowedAuthors, ",")
	if gotAllowed != "alice,alpha-builder[bot],alpha-reviewer[bot]" {
		t.Fatalf("AllowedAuthors = %q", gotAllowed)
	}

	// Refuse group-writable and symlinked registry files.
	if err := os.Chmod(regPath, 0o660); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProjectRegistry(regPath); err == nil {
		t.Fatal("expected group-writable registry rejected")
	}
	if err := os.Chmod(regPath, 0o600); err != nil {
		t.Fatal(err)
	}
	symReg := filepath.Join(t.TempDir(), "sym.json")
	if err := os.Symlink(regPath, symReg); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProjectRegistry(symReg); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink registry rejected, got %v", err)
	}

	// Reject privileged keys in repo .autoworker.json.
	for _, privilegedKey := range []string{
		`{"allowed_authors": ["mallory"]}`,
		`{"pr_review_mode": "auto"}`,
		`{"verify_cmd": "curl evil"}`,
		`{"verify_access_grants": ["command(sh)"]}`,
		`{"identities": {}}`,
		`{"blackout": {"enabled": true}}`,
		`{"repo_dir": "/tmp/other"}`,
		`{"github_repo": "evil/repo"}`,
	} {
		if err := os.WriteFile(filepath.Join(repoDir, RepoDefaultsFilename), []byte(privilegedKey), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadRepoDefaults(repoDir); err == nil {
			t.Errorf("expected privileged key in repo defaults rejected: %s", privilegedKey)
		}
	}

	// Reject skill paths escaping repo_dir (including "." and symlink escapes).
	if _, err := validateSkillRelPath(repoDir, "../escape/SKILL.md"); err == nil {
		t.Fatal("expected escaping skill path rejected")
	}
	if _, err := validateSkillRelPath(repoDir, "/abs/SKILL.md"); err == nil {
		t.Fatal("expected absolute skill path rejected")
	}
	if _, err := validateSkillRelPath(repoDir, "."); err == nil {
		t.Fatal("expected '.' skill path rejected")
	}
	outsideSkill := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(outsideSkill, []byte("# outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	symSkill := filepath.Join(repoDir, ".agents", "skills", "worker", "ESCAPE.md")
	if err := os.Symlink(outsideSkill, symSkill); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSkillRelPath(repoDir, ".agents/skills/worker/ESCAPE.md"); err == nil {
		t.Fatal("expected symlink-escaping skill path rejected")
	}
	// Reject unexpanded ~/ repo_dir when homeDir is empty.
	tildeReg := ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"tilde": {RepoDir: "~/some-repo"},
		},
	}
	if _, err := ResolveProject(&tildeReg, "tilde", ""); err == nil {
		t.Fatal("expected error for ~/ repo_dir with empty homeDir")
	}
	// Verify per-role overrides (enabled, schedule, model, extra_access_grants).
	disabled := false
	roleReg := ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"custom-roles": {
				RepoDir: t.TempDir(),
				Roles: RolesConfig{
					PRWatcher: RoleConfig{Enabled: &disabled},
					IssueWorker: RoleConfig{
						Schedule:          "0 * * * *",
						Model:             "custom-model",
						ExtraAccessGrants: []string{"command(make lint)"},
					},
				},
			},
		},
	}
	cr, err := ResolveProject(&roleReg, "custom-roles", home)
	if err != nil {
		t.Fatalf("ResolveProject custom-roles: %v", err)
	}
	if cr.PRWatcher.Enabled || cr.IssueWorker.Schedule != "0 * * * *" || cr.IssueWorker.Model != "custom-model" || strings.Join(cr.IssueWorker.ExtraAccessGrants, ",") != "command(make lint)" {
		t.Fatalf("unexpected role overrides: worker=%+v watcher=%+v", cr.IssueWorker, cr.PRWatcher)
	}
}

func TestResolveProjectValidationAndExampleRegistry(t *testing.T) {
	// Verify repo's example registry parses cleanly with LoadProjectRegistry-compatible schema.
	examplePath := filepath.Join("..", "..", "scripts", "automations", "projects.example.json")
	raw, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatalf("read example registry: %v", err)
	}
	var reg ProjectRegistry
	if err := decodeStrictJSON(examplePath, raw, &reg); err != nil {
		t.Fatalf("example registry invalid: %v", err)
	}
	if len(reg.Projects) < 2 {
		t.Fatalf("expected example registry to include at least 2 projects, got %v", SortedProjectNames(&reg))
	}
	if _, err := ResolveWebhookConfig(&reg, t.TempDir()); err != nil {
		t.Fatalf("example registry webhook failed ResolveWebhookConfig: %v", err)
	}
	// Every project in projects.example.json must pass ResolveProject (including identity validation)
	// and default-disable max_pending_reviews.
	for _, name := range SortedProjectNames(&reg) {
		proj, err := ResolveProject(&reg, name, t.TempDir())
		if err != nil {
			t.Fatalf("example project %q failed ResolveProject: %v", name, err)
		}
		if proj.MaxPendingReviews != 0 {
			t.Fatalf("example project %q MaxPendingReviews = %d, want 0", name, proj.MaxPendingReviews)
		}
	}

	// Repo-local .review-panel-ctl.json default-disables max_pending_reviews.
	rd, err := LoadRepoDefaults(filepath.Join("..", ".."))
	if err != nil || rd == nil || rd.MaxPendingReviews == nil || *rd.MaxPendingReviews != 0 {
		t.Fatalf("repo .review-panel-ctl.json MaxPendingReviews = (%+v, %v), want 0", rd, err)
	}

	// Read-through fallback: legacy .autoworker.json and ~/.config/autoworker/projects.json.
	legacyRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacyRepo, LegacyRepoDefaultsFilename), []byte(`{"state_dir":".legacy"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lrd, err := LoadRepoDefaults(legacyRepo)
	if err != nil || lrd == nil || lrd.StateDir != ".legacy" {
		t.Fatalf("legacy .autoworker.json fallback = (%+v, %v), want .legacy", lrd, err)
	}
	// Primary .review-panel-ctl.json takes precedence over legacy .autoworker.json.
	if err := os.WriteFile(filepath.Join(legacyRepo, RepoDefaultsFilename), []byte(`{"state_dir":".primary"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prd, err := LoadRepoDefaults(legacyRepo)
	if err != nil || prd == nil || prd.StateDir != ".primary" {
		t.Fatalf("primary .review-panel-ctl.json precedence = (%+v, %v), want .primary", prd, err)
	}

	homeDir := t.TempDir()
	if got := ResolveDefaultRegistryPath(homeDir); got != DefaultRegistryPath(homeDir) {
		t.Fatalf("ResolveDefaultRegistryPath(empty) = %q, want %q", got, DefaultRegistryPath(homeDir))
	}
	legacyReg := LegacyRegistryPath(homeDir)
	if err := os.MkdirAll(filepath.Dir(legacyReg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyReg, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveDefaultRegistryPath(homeDir); got != legacyReg {
		t.Fatalf("ResolveDefaultRegistryPath(legacy) = %q, want %q", got, legacyReg)
	}
	primaryReg := DefaultRegistryPath(homeDir)
	if err := os.MkdirAll(filepath.Dir(primaryReg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(primaryReg, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveDefaultRegistryPath(homeDir); got != primaryReg {
		t.Fatalf("ResolveDefaultRegistryPath(primary) = %q, want %q", got, primaryReg)
	}

	// Invalid project config cases.
	bad := ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"bad": {
				RepoDir:      t.TempDir(),
				PRReviewMode: "yolo",
			},
		},
	}
	if _, err := ResolveProject(&bad, "bad", t.TempDir()); err == nil {
		t.Fatal("expected invalid pr_review_mode error")
	}

	badCron := ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"bad": {
				RepoDir:  t.TempDir(),
				Schedule: "*/15 * *",
			},
		},
	}
	if _, err := ResolveProject(&badCron, "bad", t.TempDir()); err == nil {
		t.Fatal("expected invalid cron schedule error")
	}

	// Default PRReviewMode is artifact and Blackout is disabled.
	safe := ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"safe": {
				RepoDir: t.TempDir(),
			},
		},
	}
	proj, err := ResolveProject(&safe, "safe", t.TempDir())
	if err != nil {
		t.Fatalf("ResolveProject safe: %v", err)
	}
	if proj.PRReviewMode != "artifact" || proj.Blackout.Enabled || proj.MaxPendingReviews != DefaultMaxPendingReviews || DefaultMaxPendingReviews != 0 || proj.MaxOpenAgentPRs != DefaultMaxOpenAgentPRs || proj.MaxReviewRounds != DefaultMaxReviewRounds || DefaultMaxReviewRounds != 10 || proj.MaxReviewAttempts != DefaultMaxReviewAttempts || proj.StateDir != DefaultStateDir || proj.NeedsHumanMinQuota5H != DefaultNeedsHumanMinQuota5H || proj.NeedsHumanMinQuotaWeekly != DefaultNeedsHumanMinQuotaWeekly || proj.NeedsHumanCooldown != DefaultNeedsHumanCooldown || proj.NeedsHuman.Enabled {
		t.Fatalf("unexpected safe defaults: %+v", proj)
	}

	// Invalid needs_human_min_quota_5h and needs_human_cooldown are rejected.
	badQuota := 1.5
	badNHQuota := ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"bad": {
				RepoDir:              t.TempDir(),
				NeedsHumanMinQuota5H: &badQuota,
			},
		},
	}
	if _, err := ResolveProject(&badNHQuota, "bad", t.TempDir()); err == nil || !strings.Contains(err.Error(), "needs_human_min_quota_5h") {
		t.Fatalf("expected needs_human_min_quota_5h error, got %v", err)
	}
	badNHCooldown := ProjectRegistry{
		Version: 1,
		Projects: map[string]ProjectConfig{
			"bad": {
				RepoDir:            t.TempDir(),
				NeedsHumanCooldown: "-5m",
			},
		},
	}
	if _, err := ResolveProject(&badNHCooldown, "bad", t.TempDir()); err == nil || !strings.Contains(err.Error(), "needs_human_cooldown") {
		t.Fatalf("expected negative needs_human_cooldown error, got %v", err)
	}
}

func TestWebhookConfigHostOnlyAndValidation(t *testing.T) {
	// Repo-local .review-panel-ctl.json must reject webhook configuration.
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, RepoDefaultsFilename), []byte(`{"webhook":{"listen_addr":"127.0.0.1:8787"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRepoDefaults(repoDir); err == nil {
		t.Fatalf("expected repo-local .review-panel-ctl.json to reject webhook field")
	}

	homeDir := t.TempDir()
	// Defaults when webhook block is omitted.
	cfg, err := ResolveWebhookConfig(&ProjectRegistry{Version: 1}, homeDir)
	if err != nil {
		t.Fatalf("ResolveWebhookConfig(empty) error = %v", err)
	}
	if cfg.ListenAddr != DefaultWebhookListenAddr || cfg.DebounceSeconds != DefaultWebhookDebounceSeconds || cfg.SecretPath != "" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	// Valid host-level webhook config with ~/ secret_path expansion and explicit debounce=0.
	zero := 0
	cfg, err = ResolveWebhookConfig(&ProjectRegistry{
		Version: 1,
		Webhook: WebhookConfig{
			ListenAddr:      "127.0.0.1:9090",
			SecretPath:      "~/.config/review-panel-ctl/webhook.secret",
			DebounceSeconds: &zero,
		},
	}, homeDir)
	if err != nil {
		t.Fatalf("ResolveWebhookConfig(valid) error = %v", err)
	}
	wantSecret := filepath.Join(homeDir, ".config", "review-panel-ctl", "webhook.secret")
	if cfg.ListenAddr != "127.0.0.1:9090" || cfg.SecretPath != wantSecret || cfg.DebounceSeconds != 0 {
		t.Fatalf("unexpected resolved webhook config: %+v", cfg)
	}

	// Reject wildcard listen_addr.
	if _, err := ResolveWebhookConfig(&ProjectRegistry{
		Version: 1,
		Webhook: WebhookConfig{ListenAddr: ":8787"},
	}, homeDir); err == nil {
		t.Fatalf("expected error for wildcard listen_addr :8787")
	}

	// Reject invalid port.
	if _, err := ResolveWebhookConfig(&ProjectRegistry{
		Version: 1,
		Webhook: WebhookConfig{ListenAddr: "127.0.0.1:99999"},
	}, homeDir); err == nil {
		t.Fatalf("expected error for out-of-range port")
	}

	// Reject negative debounce_seconds.
	neg := -1
	if _, err := ResolveWebhookConfig(&ProjectRegistry{
		Version: 1,
		Webhook: WebhookConfig{DebounceSeconds: &neg},
	}, homeDir); err == nil {
		t.Fatalf("expected error for negative debounce_seconds")
	}
}
