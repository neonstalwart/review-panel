package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"review-panel/internal/ctl"
)

func TestCLIRoleDispatcherRegistersAllRolesAndNonPrivKeys(t *testing.T) {
	dispatcher, err := newCLIRoleDispatcher()
	if err != nil {
		t.Fatalf("newCLIRoleDispatcher: %v", err)
	}

	// Verify all 4 canonical roles are registered by exercising the pause short-circuit
	// through the shared dispatch boundary (no external git/gh calls needed).
	repoDir := t.TempDir()
	stateDir := ".review-panel"
	pausePath, err := ctl.PausePath(repoDir, stateDir)
	if err != nil {
		t.Fatalf("PausePath: %v", err)
	}
	if _, err := ctl.SetPauseState(pausePath, "dispatch-test", time.Time{}, "test", time.Now()); err != nil {
		t.Fatalf("SetPauseState: %v", err)
	}

	for _, role := range ctl.AllRoles {
		var out bytes.Buffer
		if err := dispatcher.Dispatch(context.Background(), ctl.DispatchRequest{
			Target:   ctl.DispatchTarget{Role: role},
			RepoDir:  repoDir,
			StateDir: stateDir,
			Stdout:   &out,
		}); err != nil {
			t.Errorf("Dispatch(%s) paused returned error: %v", role, err)
		}
		if !strings.Contains(out.String(), ctl.RoleLogPrefix(role)+":") {
			t.Errorf("Dispatch(%s) paused output %q missing prefix %q", role, out.String(), ctl.RoleLogPrefix(role)+":")
		}
	}

	if got := roleNonPrivilegedEnvKeys(ctl.RoleIssueWorker); len(got) != 0 {
		t.Errorf("RoleIssueWorker nonPrivKeys = %v, want empty", got)
	}
	if got := roleNonPrivilegedEnvKeys(ctl.RolePRWatcher); len(got) == 0 || got[0] != "PR_WATCH_DRY_RUN" {
		t.Errorf("RolePRWatcher nonPrivKeys = %v, want PR_WATCH_DRY_RUN", got)
	}
	if got := roleNonPrivilegedEnvKeys(ctl.RolePRReviewer); len(got) == 0 || got[0] != "PR_REVIEW_DRY_RUN" {
		t.Errorf("RolePRReviewer nonPrivKeys = %v, want PR_REVIEW_DRY_RUN", got)
	}
	if got := roleNonPrivilegedEnvKeys(ctl.RoleNeedsHuman); len(got) == 0 || got[0] != "NEEDS_HUMAN_DRY_RUN" {
		t.Errorf("RoleNeedsHuman nonPrivKeys = %v, want NEEDS_HUMAN_DRY_RUN", got)
	}
	if got := roleNonPrivilegedEnvKeys(ctl.RoleParkedAudit); len(got) == 0 || got[0] != "PARKED_AUDIT_DRY_RUN" {
		t.Errorf("RoleParkedAudit nonPrivKeys = %v, want PARKED_AUDIT_DRY_RUN", got)
	}
}

func TestHandleIssueWorkerDispatchUsesInjectedLaunch(t *testing.T) {
	tmp := t.TempDir()
	fakeAgy := filepath.Join(tmp, "agy")
	script := "#!/bin/sh\ncat <<'EOF'\n{\"status\":\"SUCCESS\",\"command\":{\"data\":{\"groups\":[{\"name\":\"Gemini Models\",\"buckets\":[{\"id\":\"gemini-5h\",\"remaining_fraction\":0.90},{\"id\":\"gemini-weekly\",\"remaining_fraction\":0.80}]}]}}}\nEOF\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_BIN", fakeAgy)
	t.Setenv("GATE_SKIP_QUEUE", "1")
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "")

	dispatcher, err := newCLIRoleDispatcher()
	if err != nil {
		t.Fatalf("newCLIRoleDispatcher: %v", err)
	}

	var launchedDir string
	var launchedArgs []string
	var stdout, stderr bytes.Buffer
	err = dispatcher.Dispatch(context.Background(), ctl.DispatchRequest{
		Target:   ctl.DispatchTarget{Project: "demo", Role: ctl.RoleIssueWorker},
		HomeDir:  tmp,
		RepoDir:  tmp,
		StateDir: ".review-panel",
		CmdArgs:  []string{"agentapi", "new-conversation", "--model=test", "--", "hello"},
		Launch: func(_ context.Context, repoDir string, args []string, _, _ io.Writer) error {
			launchedDir = repoDir
			launchedArgs = append([]string(nil), args...)
			return nil
		},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Dispatch(issue-worker): %v", err)
	}
	if launchedDir != tmp {
		t.Errorf("launchedDir = %q, want %q", launchedDir, tmp)
	}
	if len(launchedArgs) != 5 || launchedArgs[0] != "agentapi" || launchedArgs[4] != "hello" {
		t.Errorf("launchedArgs = %v, want [agentapi new-conversation --model=test -- hello]", launchedArgs)
	}
	if !strings.Contains(stdout.String(), "gate: quota ok") {
		t.Errorf("expected quota ok output, got %q", stdout.String())
	}
}

func TestHandleParkedAuditDispatchUsesInjectedLaunch(t *testing.T) {
	tmp := t.TempDir()
	fakeAgy := filepath.Join(tmp, "agy")
	script := "#!/bin/sh\ncat <<'EOF'\n{\"status\":\"SUCCESS\",\"command\":{\"data\":{\"groups\":[{\"name\":\"Gemini Models\",\"buckets\":[{\"id\":\"gemini-5h\",\"remaining_fraction\":0.90},{\"id\":\"gemini-weekly\",\"remaining_fraction\":0.80}]}]}}}\nEOF\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_BIN", fakeAgy)
	t.Setenv("PARKED_AUDIT_SKIP_SCAN", "1")
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "")

	dispatcher, err := newCLIRoleDispatcher()
	if err != nil {
		t.Fatalf("newCLIRoleDispatcher: %v", err)
	}

	var launchedDir string
	var launchedArgs []string
	var stdout, stderr bytes.Buffer
	err = dispatcher.Dispatch(context.Background(), ctl.DispatchRequest{
		Target:   ctl.DispatchTarget{Project: "demo", Role: ctl.RoleParkedAudit},
		HomeDir:  tmp,
		RepoDir:  tmp,
		StateDir: ".review-panel",
		CmdArgs:  []string{"agentapi", "new-conversation", "--model=flash", "--", "audit prompt"},
		Launch: func(_ context.Context, repoDir string, args []string, _, _ io.Writer) error {
			launchedDir = repoDir
			launchedArgs = append([]string(nil), args...)
			return nil
		},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Dispatch(parked-audit): %v", err)
	}
	if launchedDir != tmp {
		t.Errorf("launchedDir = %q, want %q", launchedDir, tmp)
	}
	if len(launchedArgs) != 6 || launchedArgs[0] != "agentapi" || !strings.HasPrefix(launchedArgs[2], "--title=Parked Audit (") || launchedArgs[5] != "audit prompt" {
		t.Errorf("unexpected launchedArgs = %v", launchedArgs)
	}
	if !strings.Contains(stdout.String(), "parked-audit: quota ok") {
		t.Errorf("expected quota ok output, got %q", stdout.String())
	}
}

func TestHandleParkedAuditDispatchDryRunAndInvalidStaleDays(t *testing.T) {
	tmp := t.TempDir()
	fakeAgy := filepath.Join(tmp, "agy")
	script := "#!/bin/sh\ncat <<'EOF'\n{\"status\":\"SUCCESS\",\"command\":{\"data\":{\"groups\":[{\"name\":\"Gemini Models\",\"buckets\":[{\"id\":\"gemini-5h\",\"remaining_fraction\":0.90},{\"id\":\"gemini-weekly\",\"remaining_fraction\":0.80}]}]}}}\nEOF\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_BIN", fakeAgy)
	t.Setenv("PARKED_AUDIT_SKIP_SCAN", "1")
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "")

	dispatcher, err := newCLIRoleDispatcher()
	if err != nil {
		t.Fatalf("newCLIRoleDispatcher: %v", err)
	}

	t.Run("dry-run does not launch", func(t *testing.T) {
		t.Setenv("PARKED_AUDIT_DRY_RUN", "1")
		t.Setenv("PARKED_AUDIT_STALE_DAYS", "14")
		launched := false
		var stdout bytes.Buffer
		err := dispatcher.Dispatch(context.Background(), ctl.DispatchRequest{
			Target:   ctl.DispatchTarget{Project: "demo", Role: ctl.RoleParkedAudit},
			HomeDir:  tmp,
			RepoDir:  tmp,
			StateDir: ".review-panel",
			CmdArgs:  []string{"agentapi", "new-conversation", "--", "prompt"},
			Launch: func(_ context.Context, _ string, _ []string, _, _ io.Writer) error {
				launched = true
				return nil
			},
			Stdout: &stdout,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if launched {
			t.Fatal("expected launch not to be called in dry-run")
		}
		if !strings.Contains(stdout.String(), "DRY_RUN: parked-audit") {
			t.Errorf("unexpected stdout: %q", stdout.String())
		}
	})

	t.Run("invalid stale days rejected", func(t *testing.T) {
		t.Setenv("PARKED_AUDIT_DRY_RUN", "")
		t.Setenv("PARKED_AUDIT_STALE_DAYS", "0")
		err := dispatcher.Dispatch(context.Background(), ctl.DispatchRequest{
			Target:   ctl.DispatchTarget{Project: "demo", Role: ctl.RoleParkedAudit},
			HomeDir:  tmp,
			RepoDir:  tmp,
			StateDir: ".review-panel",
			CmdArgs:  []string{"agentapi", "new-conversation", "--", "prompt"},
		})
		if err == nil || !strings.Contains(err.Error(), "PARKED_AUDIT_STALE_DAYS") {
			t.Fatalf("expected PARKED_AUDIT_STALE_DAYS error, got %v", err)
		}
	})

	t.Run("configuredLabels includes SpecReady and Parked defaults", func(t *testing.T) {
		t.Setenv("LABEL_SPEC_READY", "")
		t.Setenv("LABEL_PARKED", "")
		lbls := configuredLabels()
		if lbls.SpecReady != ctl.DefaultLabelSpecReady {
			t.Errorf("SpecReady = %q, want %q", lbls.SpecReady, ctl.DefaultLabelSpecReady)
		}
		if lbls.Parked != ctl.DefaultLabelParked {
			t.Errorf("Parked = %q, want %q", lbls.Parked, ctl.DefaultLabelParked)
		}
	})
}
