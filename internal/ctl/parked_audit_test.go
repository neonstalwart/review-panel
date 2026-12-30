package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeParkedAuditGH struct {
	openIssues []Issue
	blockedBy  map[int][]Issue
	listErr    error
	blockErr   error
}

func (f *fakeParkedAuditGH) ListOpenIssues(_ context.Context) ([]Issue, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.openIssues, nil
}

func (f *fakeParkedAuditGH) ListBlockedBy(_ context.Context, issueNum int) ([]Issue, error) {
	if f.blockErr != nil {
		return nil, f.blockErr
	}
	return f.blockedBy[issueNum], nil
}

func TestIsParkedIssue(t *testing.T) {
	tests := []struct {
		name  string
		issue Issue
		label string
		want  bool
	}{
		{
			name:  "matches parked label case-insensitive",
			issue: Issue{Number: 1, Title: "Normal title", Labels: []Label{{Name: "Parked"}}},
			label: "parked",
			want:  true,
		},
		{
			name:  "matches custom parked label",
			issue: Issue{Number: 2, Title: "Normal title", Labels: []Label{{Name: "parking-lot"}}},
			label: "parking-lot",
			want:  true,
		},
		{
			name:  "matches title convention case-insensitive",
			issue: Issue{Number: 3, Title: "Revisit cache architecture (PARKED)"},
			label: "parked",
			want:  true,
		},
		{
			name:  "not parked",
			issue: Issue{Number: 4, Title: "Regular enhancement", Labels: []Label{{Name: "agent:spec-ready"}}},
			label: "parked",
			want:  false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsParkedIssue(tc.issue, tc.label); got != tc.want {
				t.Errorf("IsParkedIssue(%v, %q) = %v, want %v", tc.issue, tc.label, got, tc.want)
			}
		})
	}
}

func TestScanParkedAuditCandidates(t *testing.T) {
	now := time.Date(2026, 4, 20, 9, 0, 0, 0, time.UTC)
	prRaw := json.RawMessage(`{}`)
	gh := &fakeParkedAuditGH{
		openIssues: []Issue{
			// Skipped: PR
			{Number: 1, Title: "A PR", PullRequest: &prRaw},
			// Skipped: approved
			{Number: 2, Title: "Approved issue", Labels: []Label{{Name: "agent:approved"}}},
			// Skipped: pr-ready
			{Number: 3, Title: "PR ready issue", Labels: []Label{{Name: "agent:pr-ready"}}},
			// Newly unblocked (all blockers closed) + stale spec-ready
			{
				Number:    10,
				Title:     "Unblocked stale spec",
				Body:      "untrusted body content",
				Labels:    []Label{{Name: "agent:spec-ready"}},
				UpdatedAt: now.Add(-20 * 24 * time.Hour).Format(time.RFC3339),
			},
			// Still blocked (open blocker) -> excluded from newly unblocked and stale
			{
				Number:    11,
				Title:     "Still blocked spec",
				Labels:    []Label{{Name: "agent:spec-ready"}},
				UpdatedAt: now.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
			},
			// Parked by label -> in Parked, excluded from StaleSpecReady
			{
				Number:    12,
				Title:     "Future architecture idea",
				Labels:    []Label{{Name: "parked"}, {Name: "agent:spec-ready"}},
				UpdatedAt: now.Add(-40 * 24 * time.Hour).Format(time.RFC3339),
			},
			// Parked by title convention
			{
				Number:    13,
				Title:     "Migration plan (parked)",
				UpdatedAt: now.Add(-5 * 24 * time.Hour).Format(time.RFC3339),
			},
			// Fresh spec-ready (within 14d threshold)
			{
				Number:    14,
				Title:     "Fresh spec",
				Labels:    []Label{{Name: "agent:spec-ready"}},
				UpdatedAt: now.Add(-3 * 24 * time.Hour).Format(time.RFC3339),
			},
		},
		blockedBy: map[int][]Issue{
			10: {{Number: 5, State: "closed"}},
			11: {{Number: 6, State: "open"}, {Number: 7, State: "closed"}},
		},
	}

	summary, err := ScanParkedAuditCandidates(context.Background(), gh, LabelsConfig{}, 14, now)
	if err != nil {
		t.Fatalf("ScanParkedAuditCandidates: %v", err)
	}
	if len(summary.Candidates) != 5 {
		t.Fatalf("len(Candidates) = %d, want 5", len(summary.Candidates))
	}
	if !reflect.DeepEqual(summary.NewlyUnblocked, []int{10}) {
		t.Errorf("NewlyUnblocked = %v, want [10]", summary.NewlyUnblocked)
	}
	if !reflect.DeepEqual(summary.Parked, []int{12, 13}) {
		t.Errorf("Parked = %v, want [12 13]", summary.Parked)
	}
	if !reflect.DeepEqual(summary.StaleSpecReady, []int{10}) {
		t.Errorf("StaleSpecReady = %v, want [10]", summary.StaleSpecReady)
	}
	if len(summary.Warnings) != 0 {
		t.Errorf("unexpected Warnings: %v", summary.Warnings)
	}
	if len(summary.BlockedBy[10]) != 1 || summary.BlockedBy[10][0].Number != 5 || summary.BlockedBy[10][0].State != "closed" {
		t.Errorf("unexpected BlockedBy[10]: %+v", summary.BlockedBy[10])
	}
	// Verify body is stripped and BlockedBy encodes compactly without empty title/labels.
	raw, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	if strings.Contains(string(raw), `"body"`) {
		t.Errorf("expected candidate body omitted from JSON: %s", string(raw))
	}
	blockedRaw, err := json.Marshal(summary.BlockedBy)
	if err != nil {
		t.Fatalf("marshal BlockedBy: %v", err)
	}
	if strings.Contains(string(blockedRaw), `"labels"`) || strings.Contains(string(blockedRaw), `"title"`) {
		t.Errorf("expected compact blocker without title/labels in JSON: %s", string(blockedRaw))
	}
}

func TestScanParkedAuditCandidatesFatalErrors(t *testing.T) {
	now := time.Date(2026, 4, 20, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"context canceled", context.Canceled},
		{"context deadline exceeded", context.DeadlineExceeded},
		{"github 401", &GitHubHTTPError{StatusCode: 401, Body: "unauthorized"}},
		{"github 403", &GitHubHTTPError{StatusCode: 403, Body: "rate limit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeParkedAuditGH{
				openIssues: []Issue{{Number: 10, Title: "Spec"}},
				blockErr:   tc.err,
			}
			if _, err := ScanParkedAuditCandidates(context.Background(), gh, LabelsConfig{}, 14, now); err == nil {
				t.Fatalf("expected fatal error for %s, got nil", tc.name)
			}
		})
	}
}

func TestScanParkedAuditCandidatesToleratesBlockerErrors(t *testing.T) {
	now := time.Date(2026, 4, 20, 9, 0, 0, 0, time.UTC)
	gh := &fakeParkedAuditGH{
		openIssues: []Issue{
			{
				Number:    10,
				Title:     "Spec with blocker error",
				Labels:    []Label{{Name: "agent:spec-ready"}},
				UpdatedAt: now.Add(-20 * 24 * time.Hour).Format(time.RFC3339),
			},
			{
				Number:    11,
				Title:     "Parked idea",
				Labels:    []Label{{Name: "parked"}},
				UpdatedAt: now.Add(-20 * 24 * time.Hour).Format(time.RFC3339),
			},
		},
		blockErr: errors.New("boom"),
	}
	summary, err := ScanParkedAuditCandidates(context.Background(), gh, LabelsConfig{}, 14, now)
	if err != nil {
		t.Fatalf("expected warnings instead of fatal error, got: %v", err)
	}
	if len(summary.Warnings) != 2 {
		t.Fatalf("len(Warnings) = %d, want 2: %v", len(summary.Warnings), summary.Warnings)
	}
	if !reflect.DeepEqual(summary.Parked, []int{11}) {
		t.Errorf("Parked = %v, want [11]", summary.Parked)
	}
	if len(summary.StaleSpecReady) != 0 {
		t.Errorf("expected #10 excluded from StaleSpecReady on blocker error, got %v", summary.StaleSpecReady)
	}
}

func TestRunParkedAuditGate(t *testing.T) {
	now := time.Date(2026, 4, 20, 9, 0, 0, 0, time.UTC)

	t.Run("skips with zero quota calls when no candidates", func(t *testing.T) {
		quotaCalled := false
		var out bytes.Buffer
		args, launch, err := RunParkedAuditGate(context.Background(), ParkedAuditGateOptions{
			Now: func() time.Time { return now },
			GitHubFactory: func(context.Context) (ParkedAuditGitHubClient, error) {
				return &fakeParkedAuditGH{
					openIssues: []Issue{{Number: 1, Title: "Approved", Labels: []Label{{Name: "agent:approved"}}}},
				}, nil
			},
			CheckQuota: func(context.Context) (*QuotaResult, error) {
				quotaCalled = true
				return &QuotaResult{OK: true}, nil
			},
			CmdArgs: []string{"agentapi", "new-conversation", "--", "prompt"},
			Stdout:  &out,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if launch || args != nil {
			t.Fatalf("expected skip, got launch=%v args=%v", launch, args)
		}
		if quotaCalled {
			t.Error("expected CheckQuota not to be called when no candidates exist")
		}
		if !strings.Contains(out.String(), "no unapproved open issues") {
			t.Errorf("unexpected stdout: %q", out.String())
		}
	})

	t.Run("skips when quota below threshold", func(t *testing.T) {
		var out bytes.Buffer
		_, launch, err := RunParkedAuditGate(context.Background(), ParkedAuditGateOptions{
			Now: func() time.Time { return now },
			GitHubFactory: func(context.Context) (ParkedAuditGitHubClient, error) {
				return &fakeParkedAuditGH{
					openIssues: []Issue{{Number: 9, Title: "Parked (parked)"}},
				}, nil
			},
			CheckQuota: func(context.Context) (*QuotaResult, error) {
				return &QuotaResult{OK: false, Summary: "5h=0.10"}, nil
			},
			CmdArgs: []string{"agentapi", "new-conversation", "--", "prompt"},
			Stdout:  &out,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if launch {
			t.Fatal("expected skip on low quota")
		}
		if !strings.Contains(out.String(), "quota below low-water mark") {
			t.Errorf("unexpected stdout: %q", out.String())
		}
	})

	t.Run("launches with injected title when candidates and quota ok", func(t *testing.T) {
		var out bytes.Buffer
		args, launch, err := RunParkedAuditGate(context.Background(), ParkedAuditGateOptions{
			Now: func() time.Time { return now },
			GitHubFactory: func(context.Context) (ParkedAuditGitHubClient, error) {
				return &fakeParkedAuditGH{
					openIssues: []Issue{{Number: 9, Title: "Idea (parked)"}},
					blockErr:   errors.New("ListBlockedBy must not be called by gate"),
				}, nil
			},
			CheckQuota: func(context.Context) (*QuotaResult, error) {
				return &QuotaResult{OK: true, Summary: "5h=0.90"}, nil
			},
			CmdArgs: []string{"agentapi", "new-conversation", "--model=flash", "--", "prompt"},
			Stdout:  &out,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !launch {
			t.Fatal("expected launch=true")
		}
		want := []string{"agentapi", "new-conversation", "--title=Parked Audit (2026-04-20)", "--model=flash", "--", "prompt"}
		if !reflect.DeepEqual(args, want) {
			t.Errorf("args = %v, want %v", args, want)
		}
	})

	t.Run("dry-run skips launch", func(t *testing.T) {
		var out bytes.Buffer
		_, launch, err := RunParkedAuditGate(context.Background(), ParkedAuditGateOptions{
			DryRun: true,
			Now:    func() time.Time { return now },
			GitHubFactory: func(context.Context) (ParkedAuditGitHubClient, error) {
				return &fakeParkedAuditGH{
					openIssues: []Issue{{Number: 9, Title: "Idea (parked)"}},
				}, nil
			},
			CheckQuota: func(context.Context) (*QuotaResult, error) {
				return &QuotaResult{OK: true, Summary: "5h=0.90"}, nil
			},
			CmdArgs: []string{"agentapi", "new-conversation", "--", "prompt"},
			Stdout:  &out,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if launch {
			t.Fatal("expected launch=false in dry-run")
		}
		if !strings.Contains(out.String(), "DRY_RUN: parked-audit") {
			t.Errorf("unexpected stdout: %q", out.String())
		}
	})
}

func TestParkedAuditRegistryAndInstaller(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sidecarsDir := filepath.Join(tmp, "sidecars")
	binSrc := filepath.Join(tmp, "review-panel-ctl")
	if err := os.WriteFile(binSrc, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	enabled := true
	disabled := false
	staleDays := 21
	reg := &ProjectRegistry{
		Version: DefaultRegistryVersion,
		Projects: map[string]ProjectConfig{
			"demo": {
				RepoDir:              repoDir,
				GitHubRepo:           "acme/demo",
				ParkedAuditStaleDays: &staleDays,
				Roles: RolesConfig{
					IssueWorker: RoleConfig{Enabled: &disabled},
					PRWatcher:   RoleConfig{Enabled: &disabled},
					PRReviewer:  RoleConfig{Enabled: &disabled},
					NeedsHuman:  RoleConfig{Enabled: &disabled},
					ParkedAudit: RoleConfig{Enabled: &enabled, Model: "gemini-3.5-flash-lite"},
				},
			},
		},
	}

	proj, err := ResolveProject(reg, "demo", tmp)
	if err != nil {
		t.Fatalf("ResolveProject: %v", err)
	}
	if !proj.ParkedAudit.Enabled {
		t.Fatal("expected ParkedAudit.Enabled=true")
	}
	if proj.ParkedAudit.Schedule != DefaultParkedAuditSchedule {
		t.Errorf("ParkedAudit.Schedule = %q, want %q", proj.ParkedAudit.Schedule, DefaultParkedAuditSchedule)
	}
	if proj.ParkedAudit.Model != "gemini-3.5-flash-lite" {
		t.Errorf("ParkedAudit.Model = %q, want gemini-3.5-flash-lite", proj.ParkedAudit.Model)
	}
	if proj.ParkedAuditStaleDays != 21 {
		t.Errorf("ParkedAuditStaleDays = %d, want 21", proj.ParkedAuditStaleDays)
	}
	if req := RequiredLabels(proj); !reflect.DeepEqual(req, []string{"parked"}) {
		t.Errorf("RequiredLabels = %v, want [parked]", req)
	}

	installed, err := InstallProject(InstallOptions{
		Context:     context.Background(),
		Project:     proj,
		SidecarsDir: sidecarsDir,
		BinaryPath:  binSrc,
	})
	if err != nil {
		t.Fatalf("InstallProject: %v", err)
	}
	if len(installed) != 1 || installed[0].Role != RoleParkedAudit {
		t.Fatalf("unexpected installed sidecars: %+v", installed)
	}
	if installed[0].AuditDocPath == "" {
		t.Fatal("expected non-empty AuditDocPath")
	}

	// Verify rendered parked-audit.md has no unreplaced placeholders.
	docRaw, err := os.ReadFile(installed[0].AuditDocPath)
	if err != nil {
		t.Fatalf("read parked-audit.md: %v", err)
	}
	if strings.Contains(string(docRaw), "{{") {
		t.Errorf("parked-audit.md contains unreplaced placeholder: %s", string(docRaw))
	}
	if !strings.Contains(string(docRaw), "`21` days") {
		t.Errorf("parked-audit.md missing configured stale threshold `21` days")
	}

	// Verify sidecar.json is strictly read-only (no mutating gh/git grants).
	scRaw, err := os.ReadFile(installed[0].Sidecar)
	if err != nil {
		t.Fatalf("read sidecar.json: %v", err)
	}
	scText := string(scRaw)
	for _, want := range []string{
		"parked-audit-gate",
		"CRON_TZ=America/Denver 0 9 * * 1",
		"--model=gemini-3.5-flash-lite",
		"parked-audit-scan)",
		"command(/opt/homebrew/bin/gh issue list)",
	} {
		if !strings.Contains(scText, want) {
			t.Errorf("sidecar.json missing %q", want)
		}
	}
	var scParsed sidecarConfig
	if err := json.Unmarshal(scRaw, &scParsed); err != nil {
		t.Fatalf("unmarshal sidecar.json: %v", err)
	}
	grantsText := strings.Join(scParsed.AgentPermissions.AccessGrants, "\n")
	for _, forbidden := range []string{
		"gh api",
		"gh issue edit",
		"gh issue comment",
		"gh issue create",
		"gh pr create",
		"gh pr comment",
		"git push",
		"git commit",
	} {
		if strings.Contains(grantsText, forbidden) {
			t.Errorf("sidecar.json access_grants must not grant %q: %v", forbidden, scParsed.AgentPermissions.AccessGrants)
		}
	}

	// Verify pinned config.env includes parked-audit keys.
	cfgRaw, err := os.ReadFile(installed[0].ConfigPath)
	if err != nil {
		t.Fatalf("read config.env: %v", err)
	}
	cfgText := string(cfgRaw)
	for _, want := range []string{
		`LABEL_APPROVED="agent:approved"`,
		`LABEL_PR_READY="agent:pr-ready"`,
		`LABEL_SPEC_READY="agent:spec-ready"`,
		`LABEL_PARKED="parked"`,
		`PARKED_AUDIT_STALE_DAYS="21"`,
	} {
		if !strings.Contains(cfgText, want) {
			t.Errorf("config.env missing %q", want)
		}
	}

	// Verify invalid stale_days <= 0 is rejected.
	zero := 0
	reg.Projects["demo"] = ProjectConfig{
		RepoDir:              repoDir,
		ParkedAuditStaleDays: &zero,
	}
	if _, err := ResolveProject(reg, "demo", tmp); err == nil {
		t.Error("expected error for parked_audit_stale_days=0")
	}
}
