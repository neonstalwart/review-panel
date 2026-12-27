package ctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEnvFileAndApplyEnvDefaults(t *testing.T) {
	dir := t.TempDir()
	envDir := filepath.Join(dir, "local")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(envDir, "automation.env")
	content := `# comment line
export MIN_QUOTA_5H="0.40"
MIN_QUOTA_WEEKLY='0.30'
SHOW_CALENDAR_ID=cal@example.com # trailing comment
QUOTED_ESCAPE="hello \"world\"\\test"
EMPTY_VAL=
`
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	parsed, err := ParseEnvFile(envPath)
	if err != nil {
		t.Fatalf("ParseEnvFile: %v", err)
	}
	if parsed["MIN_QUOTA_5H"] != "0.40" {
		t.Fatalf("MIN_QUOTA_5H = %q, want 0.40", parsed["MIN_QUOTA_5H"])
	}
	if parsed["MIN_QUOTA_WEEKLY"] != "0.30" {
		t.Fatalf("MIN_QUOTA_WEEKLY = %q, want 0.30", parsed["MIN_QUOTA_WEEKLY"])
	}
	if parsed["SHOW_CALENDAR_ID"] != "cal@example.com" {
		t.Fatalf("SHOW_CALENDAR_ID = %q, want cal@example.com", parsed["SHOW_CALENDAR_ID"])
	}
	if parsed["QUOTED_ESCAPE"] != `hello "world"\test` {
		t.Fatalf("QUOTED_ESCAPE = %q", parsed["QUOTED_ESCAPE"])
	}
	if parsed["EMPTY_VAL"] != "" {
		t.Fatalf("EMPTY_VAL = %q, want empty", parsed["EMPTY_VAL"])
	}

	// Preserve caller-set MIN_QUOTA_5H while populating unset MIN_QUOTA_WEEKLY.
	env := map[string]string{"MIN_QUOTA_5H": "0.55", "MIN_QUOTA_WEEKLY": ""}
	if err := ApplyEnvDefaults(
		parsed,
		func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
		func(k, v string) error {
			env[k] = v
			return nil
		},
	); err != nil {
		t.Fatalf("ApplyEnvDefaults: %v", err)
	}
	if got := env["MIN_QUOTA_5H"]; got != "0.55" {
		t.Fatalf("caller MIN_QUOTA_5H overwritten: got %q, want 0.55", got)
	}
	if got := env["MIN_QUOTA_WEEKLY"]; got != "0.30" {
		t.Fatalf("MIN_QUOTA_WEEKLY = %q, want 0.30", got)
	}
	if got := env["SHOW_CALENDAR_ID"]; got != "cal@example.com" {
		t.Fatalf("SHOW_CALENDAR_ID = %q, want cal@example.com", got)
	}
}

func TestLoadNonPrivilegedAutomationEnvMissingIsIgnored(t *testing.T) {
	dir := t.TempDir()
	if err := LoadNonPrivilegedAutomationEnv(dir, []string{"MIN_QUOTA_5H"}); err != nil {
		t.Fatalf("expected nil on missing env file, got %v", err)
	}
}

func TestParseGitHubRemoteURL(t *testing.T) {
	cases := []struct {
		raw       string
		wantOwner string
		wantRepo  string
		wantErr   bool
	}{
		{"git@github.com:neonstalwart/review-panel.git", "neonstalwart", "review-panel", false},
		{"git@github.com:neonstalwart/review-panel", "neonstalwart", "review-panel", false},
		{"ssh://git@github.com/neonstalwart/review-panel.git", "neonstalwart", "review-panel", false},
		{"https://github.com/neonstalwart/review-panel.git", "neonstalwart", "review-panel", false},
		{"https://github.com/neonstalwart/review-panel/", "neonstalwart", "review-panel", false},
		{"https://token@github.com/neonstalwart/review-panel.git", "neonstalwart", "review-panel", false},
		{"", "", "", true},
		{"https://github.com/onlyowner", "", "", true},
	}

	for _, tc := range cases {
		owner, repo, err := ParseGitHubRemoteURL(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseGitHubRemoteURL(%q) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
			continue
		}
		if owner != tc.wantOwner || repo != tc.wantRepo {
			t.Errorf("ParseGitHubRemoteURL(%q) = (%q, %q), want (%q, %q)", tc.raw, owner, repo, tc.wantOwner, tc.wantRepo)
		}
	}
}

func TestAugmentedPath(t *testing.T) {
	got := AugmentedPath("/Users/alice", "/usr/bin:/bin")
	want := "/Users/alice/.gemini/antigravity/bin:/opt/homebrew/bin:/Users/alice/.local/bin:/usr/bin:/bin"
	if got != want {
		t.Fatalf("AugmentedPath = %q, want %q", got, want)
	}
	if gotEmpty := AugmentedPath("/Users/alice", ""); gotEmpty != "/Users/alice/.gemini/antigravity/bin:/opt/homebrew/bin:/Users/alice/.local/bin" {
		t.Fatalf("AugmentedPath empty = %q", gotEmpty)
	}
	if gotNoHome := AugmentedPath("", "/usr/bin"); gotNoHome != "/opt/homebrew/bin:/usr/bin" {
		t.Fatalf("AugmentedPath empty home = %q, want /opt/homebrew/bin:/usr/bin", gotNoHome)
	}
}

func TestParseFloatEnvRangeValidation(t *testing.T) {
	for _, valid := range []string{"0", "0.25", "1"} {
		t.Setenv("TEST_FLOAT", valid)
		if _, err := ParseFloatEnv("TEST_FLOAT", 0.5); err != nil {
			t.Errorf("ParseFloatEnv(%q) unexpected err: %v", valid, err)
		}
	}
	for _, invalid := range []string{"NaN", "Inf", "-Inf", "-0.1", "1.01", "abc"} {
		t.Setenv("TEST_FLOAT", invalid)
		if _, err := ParseFloatEnv("TEST_FLOAT", 0.5); err == nil {
			t.Errorf("ParseFloatEnv(%q) expected error, got nil", invalid)
		}
	}
}

func TestParsePositiveIntEnv(t *testing.T) {
	t.Setenv("TEST_POS_INT", "")
	if got, err := ParsePositiveIntEnv("TEST_POS_INT", 2); err != nil || got != 2 {
		t.Fatalf("empty = (%d, %v), want (2, nil)", got, err)
	}
	t.Setenv("TEST_POS_INT", " 4 ")
	if got, err := ParsePositiveIntEnv("TEST_POS_INT", 2); err != nil || got != 4 {
		t.Fatalf("valid = (%d, %v), want (4, nil)", got, err)
	}
	for _, invalid := range []string{"0", "-1", "1.5", "abc"} {
		t.Setenv("TEST_POS_INT", invalid)
		if _, err := ParsePositiveIntEnv("TEST_POS_INT", 2); err == nil {
			t.Errorf("ParsePositiveIntEnv(%q) expected error, got nil", invalid)
		}
	}
}

func TestParseNonNegativeIntEnvAndValidators(t *testing.T) {
	t.Setenv("TEST_NONNEG_INT", "")
	if got, err := ParseNonNegativeIntEnv("TEST_NONNEG_INT", 5); err != nil || got != 5 {
		t.Fatalf("empty = (%d, %v), want (5, nil)", got, err)
	}
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"0", 0},
		{" 8 ", 8},
	} {
		t.Setenv("TEST_NONNEG_INT", tc.raw)
		if got, err := ParseNonNegativeIntEnv("TEST_NONNEG_INT", 5); err != nil || got != tc.want {
			t.Fatalf("ParseNonNegativeIntEnv(%q) = (%d, %v), want (%d, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, invalid := range []string{"-1", "2.5", "nope"} {
		t.Setenv("TEST_NONNEG_INT", invalid)
		if _, err := ParseNonNegativeIntEnv("TEST_NONNEG_INT", 5); err == nil {
			t.Errorf("ParseNonNegativeIntEnv(%q) expected error", invalid)
		}
	}

	if got, err := NormalizeStateDirName("", ".review-panel"); err != nil || got != ".review-panel" {
		t.Fatalf("NormalizeStateDirName fallback = (%q, %v)", got, err)
	}
	if got, err := NormalizeStateDirName(".example-app", ""); err != nil || got != ".example-app" {
		t.Fatalf("NormalizeStateDirName = (%q, %v)", got, err)
	}
	for _, bad := range []string{".", "..", "a/b", `a\b`, "bad dir"} {
		if _, err := NormalizeStateDirName(bad, ""); err == nil {
			t.Errorf("NormalizeStateDirName(%q) expected error", bad)
		}
	}

	if got, err := ValidateBranchPrefix("bot/work"); err != nil || got != "bot/work/" {
		t.Fatalf("ValidateBranchPrefix = (%q, %v), want bot/work/", got, err)
	}
	for _, bad := range []string{"/abs", "a/../b", `a\b`, "bad prefix", "-bad/", ".hidden/", "auto//x/", "a/.b/", "a./b/"} {
		if _, err := ValidateBranchPrefix(bad); err == nil {
			t.Errorf("ValidateBranchPrefix(%q) expected error", bad)
		}
	}

	if got, err := ValidateReviewerMarkerPrefix("example-app-reviewer"); err != nil || got != "example-app-reviewer" {
		t.Fatalf("ValidateReviewerMarkerPrefix = (%q, %v)", got, err)
	}
	for _, bad := range []string{"bad prefix", "a/b", "a<!--"} {
		if _, err := ValidateReviewerMarkerPrefix(bad); err == nil {
			t.Errorf("ValidateReviewerMarkerPrefix(%q) expected error", bad)
		}
	}

	if got, err := ValidateAgentMarker("<!-- custom -->"); err != nil || got != "<!-- custom -->" {
		t.Fatalf("ValidateAgentMarker = (%q, %v)", got, err)
	}
	if _, err := ValidateAgentMarker("line1\nline2"); err == nil {
		t.Fatal("expected multiline agent marker error")
	}

	lbls := (LabelsConfig{Approved: "ready"}).WithDefaults()
	if lbls.Approved != "ready" || lbls.InProgress != DefaultLabelInProgress || lbls.PRReady != DefaultLabelPRReady || lbls.NeedsHuman != DefaultLabelNeedsHuman || lbls.NeedsHumanReview != DefaultLabelNeedsHumanReview {
		t.Fatalf("unexpected LabelsConfig.WithDefaults: %+v", lbls)
	}

	if got, err := ValidateLabel("labels.approved", "agent:approved"); err != nil || got != "agent:approved" {
		t.Fatalf("ValidateLabel = (%q, %v)", got, err)
	}
	for _, bad := range []string{"", "bad\nlabel", `has"quote`, "has'quote", "has`tick", "has$var", "has\\slash", strings.Repeat("a", 51)} {
		if _, err := ValidateLabel("labels.approved", bad); err == nil {
			t.Errorf("ValidateLabel(%q) expected error", bad)
		}
	}
}

func TestParseReviewModeEnv(t *testing.T) {
	t.Setenv("TEST_REVIEW_MODE", "")
	if got, err := ParseReviewModeEnv("TEST_REVIEW_MODE"); err != nil || got != "artifact" {
		t.Fatalf("empty = (%q, %v), want (artifact, nil)", got, err)
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"artifact", "artifact"},
		{" DRAFT ", "draft"},
		{"Auto", "auto"},
	} {
		t.Setenv("TEST_REVIEW_MODE", tc.in)
		if got, err := ParseReviewModeEnv("TEST_REVIEW_MODE"); err != nil || got != tc.want {
			t.Errorf("ParseReviewModeEnv(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	for _, invalid := range []string{"post", "comment", "pending"} {
		t.Setenv("TEST_REVIEW_MODE", invalid)
		if _, err := ParseReviewModeEnv("TEST_REVIEW_MODE"); err == nil {
			t.Errorf("ParseReviewModeEnv(%q) expected error, got nil", invalid)
		}
	}

	if warn := ReviewModeDeprecationWarning("draft"); !strings.Contains(warn, "deprecated") || !strings.Contains(warn, "artifact") || !strings.Contains(warn, "auto") {
		t.Errorf("ReviewModeDeprecationWarning(draft) = %q, expected deprecation steering to artifact/auto", warn)
	}
	if warn := ReviewModeDeprecationWarning(" DRAFT "); warn == "" {
		t.Errorf("ReviewModeDeprecationWarning( DRAFT ) expected non-empty warning")
	}
	for _, okMode := range []string{"", "artifact", "auto"} {
		if warn := ReviewModeDeprecationWarning(okMode); warn != "" {
			t.Errorf("ReviewModeDeprecationWarning(%q) = %q, want empty", okMode, warn)
		}
	}
}

func TestValidateGitHubRepoSlugAndPinnedConfig(t *testing.T) {
	if err := ValidateGitHubRepoSlug("neonstalwart", "review-panel.go_1-2"); err != nil {
		t.Fatalf("valid slug rejected: %v", err)
	}
	for _, tc := range [][2]string{
		{"", "repo"},
		{"owner", ""},
		{"..", "repo"},
		{"owner", "."},
		{"owner?x=1", "repo"},
		{"owner", "repo#frag"},
		{"owner/sub", "repo"},
		{"owner", "repo%2f"},
	} {
		if err := ValidateGitHubRepoSlug(tc[0], tc[1]); err == nil {
			t.Errorf("ValidateGitHubRepoSlug(%q, %q) expected error", tc[0], tc[1])
		}
	}

	dir := t.TempDir()
	other := t.TempDir()
	exe := filepath.Join(dir, "autoworker")
	cfg, err := LoadPinnedConfigNearExecutable(exe)
	if err != nil || cfg.Exists {
		t.Fatalf("missing pinned config = (%+v, %v)", cfg, err)
	}
	cfgPath := filepath.Join(dir, PinnedConfigFilename)
	content := "PINNED_REPO_DIR=" + dir + "\nPR_REVIEW_MODE=artifact\nUNPINNED=ignored\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadPinnedConfigNearExecutable(exe)
	if err != nil || !cfg.Exists || cfg.Vars["PINNED_REPO_DIR"] != dir {
		t.Fatalf("loaded pinned config = (%+v, %v)", cfg, err)
	}

	if got, err := ResolveAuthorizedRepoDir(dir, dir); err != nil || got != dir {
		t.Fatalf("matching repo = (%q, %v)", got, err)
	}
	if _, err := ResolveAuthorizedRepoDir(dir, other); err == nil {
		t.Fatal("expected mismatch error when --repo differs from PINNED_REPO_DIR")
	}

	env := map[string]string{"PR_REVIEW_MODE": "auto", "REVIEWS_FILE": "/ambient/bad", "UNPINNED": "caller"}
	if err := ApplyPinnedEnv(
		cfg.Vars,
		[]string{"PR_REVIEW_MODE", "REVIEWS_FILE"},
		func(k, v string) error {
			env[k] = v
			return nil
		},
		func(k string) error {
			delete(env, k)
			return nil
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, stillSet := env["REVIEWS_FILE"]; stillSet {
		t.Fatalf("expected omitted privileged key REVIEWS_FILE to be unset: %+v", env)
	}
	if env["PR_REVIEW_MODE"] != "artifact" || env["UNPINNED"] != "caller" {
		t.Fatalf("unexpected ApplyPinnedEnv result: %+v", env)
	}

	// Group/world-writable config.env and symlinked config.env must be rejected.
	if err := os.Chmod(cfgPath, 0o620); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPinnedConfigNearExecutable(exe); err == nil {
		t.Fatal("expected group-writable config.env to be rejected")
	}
	symDir := t.TempDir()
	symCfg := filepath.Join(symDir, PinnedConfigFilename)
	if err := os.Symlink(cfgPath, symCfg); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPinnedConfigNearExecutable(filepath.Join(symDir, "autoworker")); err == nil {
		t.Fatal("expected symlinked config.env to be rejected")
	}

	// Oversized config.env must be rejected.
	bigDir := t.TempDir()
	bigCfg := filepath.Join(bigDir, PinnedConfigFilename)
	bigContent := make([]byte, maxPinnedConfigBytes+1)
	for i := range bigContent {
		bigContent[i] = '#'
	}
	if err := os.WriteFile(bigCfg, bigContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPinnedConfigNearExecutable(filepath.Join(bigDir, "autoworker")); err == nil {
		t.Fatal("expected oversized config.env to be rejected")
	}

	// LoadNonPrivilegedAutomationEnv ignores ENV_FILE and loads only allowlisted keys.
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, "local"), 0o755); err != nil {
		t.Fatal(err)
	}
	evilEnvFile := filepath.Join(repoDir, "evil.env")
	if err := os.WriteFile(evilEnvFile, []byte("MIN_QUOTA_5H=0.99\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoEnv := "MIN_QUOTA_5H=0.33\nPR_REVIEW_MODE=auto\nREVIEWS_FILE=/tmp/bad\nPINNED_REPO_DIR=/tmp/bad\nAGY_BIN=/tmp/evil-agy\nGIT_SSH_COMMAND=/tmp/evil-ssh\n"
	if err := os.WriteFile(filepath.Join(repoDir, "local", "automation.env"), []byte(repoEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENV_FILE", evilEnvFile)
	t.Setenv("MIN_QUOTA_5H", "")
	t.Setenv("PR_REVIEW_MODE", "")
	t.Setenv("REVIEWS_FILE", "")
	t.Setenv("AGY_BIN", "")
	t.Setenv("GIT_SSH_COMMAND", "")
	if err := LoadNonPrivilegedAutomationEnv(repoDir, []string{"MIN_QUOTA_5H", "MIN_QUOTA_WEEKLY", "PR_REVIEW_DRY_RUN"}); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("MIN_QUOTA_5H"); got != "0.33" {
		t.Fatalf("MIN_QUOTA_5H = %q, want 0.33 (must ignore ENV_FILE)", got)
	}
	if os.Getenv("PR_REVIEW_MODE") != "" || os.Getenv("REVIEWS_FILE") != "" || os.Getenv("AGY_BIN") != "" || os.Getenv("GIT_SSH_COMMAND") != "" {
		t.Fatalf("non-allowlisted keys must not load from repo automation.env: mode=%q reviews=%q agy=%q git=%q", os.Getenv("PR_REVIEW_MODE"), os.Getenv("REVIEWS_FILE"), os.Getenv("AGY_BIN"), os.Getenv("GIT_SSH_COMMAND"))
	}
}
