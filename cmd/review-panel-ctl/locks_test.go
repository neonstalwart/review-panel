package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"review-panel/internal/ctl"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = origStdout
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String(), runErr
}

func TestCLICommandsSkipCleanlyWhenRoleLockHeld(t *testing.T) {
	repoDir := t.TempDir()
	stateDir := ".review-panel"
	lockDir := filepath.Join(repoDir, stateDir)
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})

	// Point external binaries/endpoints to bogus values so any attempt to mint tokens,
	// call gh/agy, or sweep the Language Server while locked would fail.
	t.Setenv("REVIEW_PANEL_CTL_ALLOW_UNPINNED", "1")
	t.Setenv("REVIEW_PANEL_CTL_STATE_DIR", stateDir)
	t.Setenv("GH_BIN", filepath.Join(repoDir, "missing-gh"))
	t.Setenv("AGY_BIN", filepath.Join(repoDir, "missing-agy"))
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "127.0.0.1:1")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "fake-token")
	t.Setenv("GATE_SKIP_QUEUE", "0")
	t.Setenv("WATCHES_FILE", "")
	t.Setenv("REVIEWS_FILE", "")
	t.Setenv("NEEDS_HUMAN_FILE", "")

	cases := []struct {
		name    string
		role    string
		wantMsg string
		run     func(context.Context) error
	}{
		{
			name:    "gate",
			role:    ctl.RoleIssueWorker,
			wantMsg: "gate: another run is already in progress; skipping.",
			run: func(ctx context.Context) error {
				return runGateCmd(ctx, []string{"--repo", repoDir, "--", "false"})
			},
		},
		{
			name:    "pr-watch poll",
			role:    ctl.RolePRWatcher,
			wantMsg: "pr-watch: another poll is already running; skipping.",
			run: func(ctx context.Context) error {
				return runPRWatchPoll(ctx, []string{"--repo", repoDir})
			},
		},
		{
			name:    "needs-human poll",
			role:    ctl.RoleNeedsHuman,
			wantMsg: "needs-human: another poll is already running; skipping.",
			run: func(ctx context.Context) error {
				return runNeedsHumanPoll(ctx, []string{"--repo", repoDir})
			},
		},
		{
			name:    "pr-review-gate",
			role:    ctl.RolePRReviewer,
			wantMsg: "pr-review-gate: another run is already in progress; skipping.",
			run: func(ctx context.Context) error {
				return runPRReviewGateCmd(ctx, []string{"--repo", repoDir, "--", "false"})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ctl.WithRoleRunLock(lockDir, tc.role, func() error {
				out, runErr := captureStdout(t, func() error {
					return tc.run(context.Background())
				})
				if runErr != nil {
					t.Fatalf("%s returned error while lock held: %v (stdout=%q)", tc.name, runErr, out)
				}
				if !strings.Contains(out, tc.wantMsg) {
					t.Fatalf("%s stdout = %q, want substring %q", tc.name, out, tc.wantMsg)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("WithRoleRunLock(%s): %v", tc.role, err)
			}
		})
	}
}
