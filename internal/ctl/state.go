package ctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

func loadJSONState[T any](path string, dst *T) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return true, fmt.Errorf("parse %s: %w", path, err)
	}
	return true, nil
}

func saveJSONStateAtomic(path, tmpPattern string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	payload, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	tmpFile, err := os.CreateTemp(dir, tmpPattern)
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func withFileLock(lockPath string, fn func() error) error {
	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open lock %s: %w", lockPath, err)
	}
	defer f.Close()

	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("flock %s: %w", lockPath, err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()
	return fn()
}

// ErrLockBusy is returned by withFileLockNonBlocking when another process holds the lock.
var ErrLockBusy = errors.New("lock busy")

// RoleRunLockPath returns the advisory run-lock file path for role inside lockDir
// (<lockDir>/.<role>.run.lock).
func RoleRunLockPath(lockDir, role string) (string, error) {
	dir := strings.TrimSpace(lockDir)
	if dir == "" {
		return "", errors.New("lock directory is required")
	}
	r := strings.TrimSpace(role)
	switch r {
	case RoleIssueWorker, RolePRWatcher, RolePRReviewer, RoleNeedsHuman, RoleParkedAudit:
		return filepath.Join(dir, fmt.Sprintf(".%s.run.lock", r)), nil
	default:
		return "", fmt.Errorf("unknown role %q", role)
	}
}

// WithRoleRunLock acquires a non-blocking exclusive advisory flock for role
// inside lockDir for the duration of fn. If another process already holds the
// role lock, it returns ErrLockBusy without invoking fn.
// os.OpenFile sets O_CLOEXEC on Unix, so syscall.Exec releases the lock fd.
func WithRoleRunLock(lockDir, role string, fn func() error) error {
	lockPath, err := RoleRunLockPath(lockDir, role)
	if err != nil {
		return err
	}
	return withFileLockNonBlocking(lockPath, fn)
}

func resolveRoleLockDir(statePath, repoDir, stateDir string) (string, error) {
	if sp := strings.TrimSpace(statePath); sp != "" {
		return filepath.Dir(sp), nil
	}
	if rd := strings.TrimSpace(repoDir); rd != "" {
		dirName, err := NormalizeStateDirName(stateDir, DefaultStateDir)
		if err != nil {
			return "", err
		}
		return filepath.Join(rd, dirName), nil
	}
	return "", nil
}

func withOptionalRoleRunLock(role, statePath, repoDir, stateDir string, skipLock bool, busyMsg string, stdout io.Writer, fn func() error) error {
	if skipLock {
		return fn()
	}
	lockDir, err := resolveRoleLockDir(statePath, repoDir, stateDir)
	if err != nil {
		return err
	}
	if lockDir == "" {
		return fn()
	}
	err = WithRoleRunLock(lockDir, role, fn)
	if errors.Is(err, ErrLockBusy) {
		if stdout != nil && busyMsg != "" {
			fmt.Fprintln(stdout, busyMsg)
		}
		return nil
	}
	return err
}

func withFileLockNonBlocking(lockPath string, fn func() error) error {
	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open lock %s: %w", lockPath, err)
	}
	defer f.Close()

	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return ErrLockBusy
		}
		return fmt.Errorf("flock %s: %w", lockPath, err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()
	return fn()
}

func sortedNumericKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ni, erri := strconv.Atoi(keys[i])
		nj, errj := strconv.Atoi(keys[j])
		if erri == nil && errj == nil && ni != nj {
			return ni < nj
		}
		return keys[i] < keys[j]
	})
	return keys
}
