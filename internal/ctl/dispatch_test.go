package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateRoleAndLogPrefix(t *testing.T) {
	wantPrefix := map[string]string{
		RoleIssueWorker: "gate",
		RolePRWatcher:   "pr-watch",
		RolePRReviewer:  "pr-review-gate",
		RoleNeedsHuman:  "needs-human",
		RoleParkedAudit: "parked-audit",
	}
	for _, role := range AllRoles {
		if err := ValidateRole(role); err != nil {
			t.Errorf("ValidateRole(%q) unexpected error: %v", role, err)
		}
		if got := RoleLogPrefix(role); got != wantPrefix[role] {
			t.Errorf("RoleLogPrefix(%q) = %q, want %q", role, got, wantPrefix[role])
		}
	}
	if err := ValidateRole("unknown-role"); err == nil {
		t.Error("ValidateRole(unknown-role) expected error, got nil")
	}
	if got := RoleLogPrefix("custom"); got != "custom" {
		t.Errorf("RoleLogPrefix(custom) = %q, want custom", got)
	}
}

func TestSidecarBinaryPath(t *testing.T) {
	got, err := SidecarBinaryPath("/tmp/sidecars", "demo", RolePRWatcher)
	if err != nil {
		t.Fatalf("SidecarBinaryPath unexpected error: %v", err)
	}
	want := filepath.Join("/tmp/sidecars", "demo-pr-watcher", SidecarBinaryName)
	if got != want {
		t.Errorf("SidecarBinaryPath = %q, want %q", got, want)
	}

	for _, tc := range []struct {
		name    string
		dir     string
		project string
		role    string
	}{
		{"empty dir", "", "demo", RoleIssueWorker},
		{"bad project traversal", "/tmp/sidecars", "../escape", RoleIssueWorker},
		{"empty project", "/tmp/sidecars", "", RoleIssueWorker},
		{"bad role", "/tmp/sidecars", "demo", "bad-role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := SidecarBinaryPath(tc.dir, tc.project, tc.role); err == nil {
				t.Errorf("SidecarBinaryPath(%q, %q, %q) expected error, got nil", tc.dir, tc.project, tc.role)
			}
		})
	}
}

func TestRoleHandlerCommandMatchesSidecarScheduleArgs(t *testing.T) {
	p := &ResolvedProject{
		Name:         "demo",
		RepoDir:      "/tmp/demo",
		StateDir:     ".demo",
		BranchPrefix: "auto/",
		AgentMarker:  "<!-- demo-agent -->",
		CronTZ:       "America/Denver",
		GHBin:        "/opt/homebrew/bin/gh",
		PRReviewMode: "artifact",
		MaxReviewRounds: 10,
		Labels:       (LabelsConfig{}).WithDefaults(),
		IssueWorker:  ResolvedRole{Enabled: true, Schedule: "*/15 * * * *", Model: "model-w"},
		PRWatcher:    ResolvedRole{Enabled: true, Schedule: "*/10 * * * *", Model: "model-p"},
		PRReviewer:           ResolvedRole{Enabled: true, Schedule: "*/20 * * * *", Model: "model-r"},
		NeedsHuman:           ResolvedRole{Enabled: true, Schedule: "*/30 * * * *", Model: "model-n"},
		ParkedAudit:          ResolvedRole{Enabled: true, Schedule: "0 9 * * 1", Model: "model-a"},
		ParkedAuditStaleDays: 14,
	}
	binDest := "/tmp/sidecars/demo-role/review-panel-ctl"

	for _, role := range AllRoles {
		t.Run(role, func(t *testing.T) {
			cmd, err := RoleHandlerCommand(p, role, binDest)
			if err != nil {
				t.Fatalf("RoleHandlerCommand(%s): %v", role, err)
			}
			if len(cmd) < 2 || cmd[0] != binDest {
				t.Fatalf("unexpected handler command %v", cmd)
			}

			raw, err := RenderSidecarJSON(p, role, binDest)
			if err != nil {
				t.Fatalf("RenderSidecarJSON(%s): %v", role, err)
			}
			var sc struct {
				Builtin string   `json:"builtin"`
				Args    []string `json:"args"`
			}
			if err := json.Unmarshal(raw, &sc); err != nil {
				t.Fatalf("unmarshal sidecar json: %v", err)
			}
			if sc.Builtin != "schedule" {
				t.Fatalf("builtin = %q, want schedule", sc.Builtin)
			}
			if len(sc.Args) != len(cmd)+1 {
				t.Fatalf("sidecar args len = %d, want %d (args=%v)", len(sc.Args), len(cmd)+1, sc.Args)
			}
			for i := range cmd {
				if sc.Args[i+1] != cmd[i] {
					t.Errorf("sidecar args[%d] = %q, want %q", i+1, sc.Args[i+1], cmd[i])
				}
			}
		})
	}

	if _, err := RoleHandlerCommand(nil, RoleIssueWorker, binDest); err == nil {
		t.Error("expected error for nil project")
	}
	if _, err := RoleHandlerCommand(p, RoleIssueWorker, ""); err == nil {
		t.Error("expected error for empty binDest")
	}
	if _, err := RoleHandlerCommand(p, "nope", binDest); err == nil {
		t.Error("expected error for unknown role")
	}
}

func TestRoleDispatcherValidationRoutingAndPauseGuard(t *testing.T) {
	if _, err := NewRoleDispatcher(map[string]RoleHandler{"bogus": func(context.Context, DispatchRequest) error { return nil }}); err == nil {
		t.Fatal("expected error for unknown role in NewRoleDispatcher")
	}
	if _, err := NewRoleDispatcher(map[string]RoleHandler{RoleIssueWorker: nil}); err == nil {
		t.Fatal("expected error for nil handler in NewRoleDispatcher")
	}

	var nilDispatcher *RoleDispatcher
	if err := nilDispatcher.Dispatch(context.Background(), DispatchRequest{Target: DispatchTarget{Role: RoleIssueWorker}}); err == nil {
		t.Fatal("expected error for nil dispatcher")
	}

	var called bool
	var gotReq DispatchRequest
	dispatcher, err := NewRoleDispatcher(map[string]RoleHandler{
		RoleIssueWorker: func(_ context.Context, req DispatchRequest) error {
			called = true
			gotReq = req
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewRoleDispatcher: %v", err)
	}

	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{Target: DispatchTarget{Role: "invalid"}}); err == nil {
		t.Fatal("expected error for invalid role")
	}
	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{Target: DispatchTarget{Role: RolePRWatcher}}); err == nil {
		t.Fatal("expected error for unregistered role")
	}
	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{Target: DispatchTarget{Role: RoleIssueWorker}}); err == nil {
		t.Fatal("expected error for empty RepoDir")
	}

	repoDir := t.TempDir()
	stateDir := ".review-panel"
	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{
		Target:   DispatchTarget{Role: RoleIssueWorker},
		RepoDir:  repoDir,
		StateDir: "../escape",
	}); err == nil {
		t.Fatal("expected error for invalid StateDir")
	}

	// Empty StateDir should normalize to DefaultStateDir and still check pause state.
	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{
		Target:  DispatchTarget{Project: "demo", Role: RoleIssueWorker},
		RepoDir: repoDir,
		CmdArgs: []string{"echo", "ok"},
	}); err != nil {
		t.Fatalf("Dispatch default StateDir: %v", err)
	}
	if gotReq.StateDir != DefaultStateDir {
		t.Errorf("normalized StateDir = %q, want %q", gotReq.StateDir, DefaultStateDir)
	}

	called = false
	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{
		Target:   DispatchTarget{Project: "demo", Role: RoleIssueWorker},
		RepoDir:  repoDir,
		StateDir: stateDir,
		CmdArgs:  []string{"echo", "ok"},
	}); err != nil {
		t.Fatalf("Dispatch unpaused: %v", err)
	}
	if !called {
		t.Fatal("expected registered handler to be called")
	}
	if gotReq.Launch == nil || gotReq.Stdout == nil || gotReq.Stderr == nil {
		t.Fatal("expected Dispatch to populate default Launch, Stdout, and Stderr")
	}

	// Malformed pause.json must fail closed before invoking the handler.
	pausePath, err := PausePath(repoDir, stateDir)
	if err != nil {
		t.Fatalf("PausePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(pausePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pausePath, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	called = false
	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{
		Target:   DispatchTarget{Project: "demo", Role: RoleIssueWorker},
		RepoDir:  repoDir,
		StateDir: stateDir,
	}); err == nil {
		t.Fatal("expected error for malformed pause.json")
	}
	if called {
		t.Fatal("expected handler not to run on malformed pause.json")
	}

	// Activate fleet pause and verify the handler is skipped cleanly at the dispatch boundary.
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	dispatcher.now = func() time.Time { return now }
	if _, err := SetPauseState(pausePath, "maintenance", time.Time{}, "test", now.Add(-time.Minute)); err != nil {
		t.Fatalf("SetPauseState: %v", err)
	}

	called = false
	var out bytes.Buffer
	if err := dispatcher.Dispatch(context.Background(), DispatchRequest{
		Target:   DispatchTarget{Project: "demo", Role: RoleIssueWorker},
		RepoDir:  repoDir,
		StateDir: stateDir,
		Stdout:   &out,
	}); err != nil {
		t.Fatalf("Dispatch paused: %v", err)
	}
	if called {
		t.Fatal("expected handler to be skipped while fleet is paused")
	}
	if !strings.Contains(out.String(), "gate:") || !strings.Contains(out.String(), "maintenance") {
		t.Errorf("expected pause notice with gate prefix, got %q", out.String())
	}
}

func TestRunSubprocess(t *testing.T) {
	if err := RunSubprocess(context.Background(), t.TempDir(), nil, io.Discard, io.Discard); err == nil {
		t.Fatal("expected error for empty args")
	}
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := RunSubprocess(context.Background(), dir, []string{"/bin/sh", "-c", "pwd"}, &stdout, &stderr); err != nil {
		t.Fatalf("RunSubprocess: %v", err)
	}
	gotDir, err := filepath.EvalSymlinks(strings.TrimSpace(stdout.String()))
	if err != nil {
		t.Fatalf("EvalSymlinks(stdout): %v", err)
	}
	wantDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(dir): %v", err)
	}
	if gotDir != wantDir {
		t.Errorf("subprocess pwd = %q, want %q", gotDir, wantDir)
	}

	boom := RunSubprocess(context.Background(), dir, []string{"/bin/sh", "-c", "exit 7"}, io.Discard, io.Discard)
	var exitErr *os.PathError
	if boom == nil || errors.As(boom, &exitErr) {
		t.Fatalf("expected non-zero exit error, got %v", boom)
	}
}
