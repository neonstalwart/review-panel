package ctl

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestRoleRunLockPath(t *testing.T) {
	dir := t.TempDir()
	for _, role := range AllRoles {
		got, err := RoleRunLockPath(dir, role)
		if err != nil {
			t.Fatalf("RoleRunLockPath(%q): %v", role, err)
		}
		want := filepath.Join(dir, "."+role+".run.lock")
		if got != want {
			t.Errorf("RoleRunLockPath(%q) = %q, want %q", role, got, want)
		}
	}

	if _, err := RoleRunLockPath("", RoleIssueWorker); err == nil {
		t.Error("expected error for empty lockDir")
	}
	if _, err := RoleRunLockPath(dir, "unknown-role"); err == nil {
		t.Error("expected error for unknown role")
	}
	if _, err := RoleRunLockPath(dir, "../escape"); err == nil {
		t.Error("expected error for traversal role")
	}
}

func TestWithRoleRunLockNonBlocking(t *testing.T) {
	dir := t.TempDir()

	// Hold issue-worker lock while checking concurrent same-role skip and
	// different-role independence.
	outerCalled := false
	err := WithRoleRunLock(dir, RoleIssueWorker, func() error {
		outerCalled = true

		// Concurrent acquisition for the same role returns ErrLockBusy without invoking fn.
		innerCalled := false
		busyErr := WithRoleRunLock(dir, RoleIssueWorker, func() error {
			innerCalled = true
			return nil
		})
		if !errors.Is(busyErr, ErrLockBusy) {
			t.Fatalf("same-role concurrent lock err = %v, want ErrLockBusy", busyErr)
		}
		if innerCalled {
			t.Fatal("same-role fn must not run when lock is busy")
		}

		// A different role uses its own lock file and must not be blocked.
		otherCalled := false
		if otherErr := WithRoleRunLock(dir, RolePRWatcher, func() error {
			otherCalled = true
			return nil
		}); otherErr != nil {
			t.Fatalf("different-role concurrent lock err = %v", otherErr)
		}
		if !otherCalled {
			t.Fatal("different-role fn did not execute")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("outer WithRoleRunLock: %v", err)
	}
	if !outerCalled {
		t.Fatal("outer fn did not execute")
	}

	// After release, acquiring the same role lock succeeds again.
	reacquired := false
	if err := WithRoleRunLock(dir, RoleIssueWorker, func() error {
		reacquired = true
		return nil
	}); err != nil {
		t.Fatalf("reacquire WithRoleRunLock: %v", err)
	}
	if !reacquired {
		t.Fatal("reacquired fn did not execute")
	}
}

func TestResolveRoleLockDir(t *testing.T) {
	dir := t.TempDir()

	// Empty statePath and repoDir returns empty lockDir without creating files in CWD.
	got, err := resolveRoleLockDir("", "", DefaultStateDir)
	if err != nil || got != "" {
		t.Fatalf("resolveRoleLockDir(empty) = (%q, %v), want (\"\", nil)", got, err)
	}

	// statePath takes precedence over repoDir.
	statePath := filepath.Join(dir, "custom", "state.json")
	got, err = resolveRoleLockDir(statePath, filepath.Join(dir, "other"), DefaultStateDir)
	if err != nil || got != filepath.Dir(statePath) {
		t.Fatalf("resolveRoleLockDir(statePath) = (%q, %v), want (%q, nil)", got, err, filepath.Dir(statePath))
	}

	// Falls back to <repoDir>/<stateDir>.
	got, err = resolveRoleLockDir("", dir, ".custom-state")
	want := filepath.Join(dir, ".custom-state")
	if err != nil || got != want {
		t.Fatalf("resolveRoleLockDir(repoDir) = (%q, %v), want (%q, nil)", got, err, want)
	}

	// Rejects invalid stateDir traversal.
	if _, err := resolveRoleLockDir("", dir, "../escape"); err == nil {
		t.Fatal("expected error for invalid stateDir")
	}
}
