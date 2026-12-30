package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DispatchTarget identifies a project and role to dispatch to its idempotent handler.
// Project is reserved for future multi-project routing; RoleDispatcher currently
// routes by Role only.
type DispatchTarget struct {
	Project string
	Role    string
}

// ValidateRole checks that role is one of the supported sidecar roles.
func ValidateRole(role string) error {
	switch role {
	case RoleIssueWorker, RolePRWatcher, RolePRReviewer, RoleNeedsHuman, RoleParkedAudit:
		return nil
	default:
		return fmt.Errorf("unknown role %q", role)
	}
}

// RoleLogPrefix returns the canonical log/notice prefix for a role handler.
func RoleLogPrefix(role string) string {
	switch role {
	case RoleIssueWorker:
		return "gate"
	case RolePRWatcher:
		return "pr-watch"
	case RolePRReviewer:
		return "pr-review-gate"
	case RoleNeedsHuman:
		return "needs-human"
	case RoleParkedAudit:
		return "parked-audit"
	default:
		return role
	}
}

// SidecarBinaryPath returns the installed sidecar binary path for (projectName, role).
// Invoking this binary automatically resolves its sibling 0600 pinned config.env.
func SidecarBinaryPath(sidecarsDir, projectName, role string) (string, error) {
	dir := strings.TrimSpace(sidecarsDir)
	if dir == "" {
		return "", errors.New("sidecars directory is required")
	}
	project := strings.TrimSpace(projectName)
	if !validProjectNameRE.MatchString(project) {
		return "", fmt.Errorf("invalid project name %q", projectName)
	}
	if err := ValidateRole(role); err != nil {
		return "", err
	}
	return filepath.Join(dir, SidecarID(project, role), SidecarBinaryName), nil
}

// RoleHandlerCommand maps (project, role) to the trigger-agnostic CLI invocation
// for its idempotent handler entrypoint (without any cron or event-source wrapper).
func RoleHandlerCommand(p *ResolvedProject, role, binDest string) ([]string, error) {
	if p == nil {
		return nil, errors.New("project is required")
	}
	bin := strings.TrimSpace(binDest)
	if bin == "" {
		return nil, errors.New("binary path is required")
	}
	rc, err := p.roleConfig(role)
	if err != nil {
		return nil, err
	}
	switch role {
	case RoleIssueWorker:
		return []string{
			bin,
			"gate",
			"--repo",
			p.RepoDir,
			"--",
			"agentapi",
			"new-conversation",
			"--model=" + rc.Model,
			"--",
			buildWorkerPrompt(p, bin),
		}, nil
	case RolePRWatcher:
		return []string{
			bin,
			"pr-watch",
			"poll",
			"--repo",
			p.RepoDir,
		}, nil
	case RolePRReviewer:
		return []string{
			bin,
			"pr-review-gate",
			"--repo",
			p.RepoDir,
			"--",
			"agentapi",
			"new-conversation",
			"--model=" + rc.Model,
			"--",
			buildReviewerPrompt(p, bin),
		}, nil
	case RoleNeedsHuman:
		return []string{
			bin,
			"needs-human",
			"poll",
			"--repo",
			p.RepoDir,
		}, nil
	case RoleParkedAudit:
		return []string{
			bin,
			"parked-audit-gate",
			"--repo",
			p.RepoDir,
			"--",
			"agentapi",
			"new-conversation",
			"--model=" + rc.Model,
			"--",
			buildParkedAuditPrompt(p, bin),
		}, nil
	default:
		return nil, fmt.Errorf("unknown role %q", role)
	}
}

// LaunchFunc executes a planned command (such as `agentapi new-conversation`) in repoDir.
// Single-shot CLI callers may supply an exec-replacing launcher, while long-lived
// event sources default to subprocess execution via RunSubprocess.
// Note: cmd/review-panel-ctl handlers rely on process-global env vars, os.Chdir,
// and a single sibling config.env, so long-lived or multi-project adapters must
// dispatch across process boundaries via SidecarBinaryPath + RoleHandlerCommand
// rather than reusing newCLIRoleDispatcher() in-process.
type LaunchFunc func(ctx context.Context, repoDir string, args []string, stdout, stderr io.Writer) error

// RunSubprocess executes args[0] args[1:]... as a child process in repoDir.
func RunSubprocess(ctx context.Context, repoDir string, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("launch command is empty")
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = repoDir
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}
	return cmd.Run()
}

// DispatchRequest carries the trigger-agnostic inputs for invoking a role handler.
// Event sources (cron sidecars, manual CLI runs, or future webhook adapters)
// must not pass trigger-specific branching flags or untrusted external payloads;
// handlers remain strictly state-driven and idempotent.
type DispatchRequest struct {
	Target   DispatchTarget
	HomeDir  string
	RepoDir  string
	StateDir string
	CmdArgs  []string
	Launch   LaunchFunc
	Stdout   io.Writer
	Stderr   io.Writer
}

// RoleHandler executes a single idempotent tick for one role.
type RoleHandler func(ctx context.Context, req DispatchRequest) error

// RoleDispatcher routes (project, role) dispatch requests to registered
// idempotent role handlers, applying shared pre-handler guards (role validation
// and fleet pause checks) uniformly regardless of event source.
type RoleDispatcher struct {
	handlers map[string]RoleHandler
	now      func() time.Time
}

// NewRoleDispatcher constructs a RoleDispatcher after validating all role keys and handlers.
func NewRoleDispatcher(handlers map[string]RoleHandler) (*RoleDispatcher, error) {
	copied := make(map[string]RoleHandler, len(handlers))
	for role, h := range handlers {
		if err := ValidateRole(role); err != nil {
			return nil, err
		}
		if h == nil {
			return nil, fmt.Errorf("handler for role %q is nil", role)
		}
		copied[role] = h
	}
	return &RoleDispatcher{
		handlers: copied,
		now:      time.Now,
	}, nil
}

// Dispatch validates req.Target.Role, fails closed if req.RepoDir is empty,
// normalizes req.StateDir, checks the repository fleet pause state unconditionally,
// and invokes the registered role handler.
// Non-blocking per-role run locking is enforced by the CLI role handlers (via
// runWithCLIRoleLock / WithRoleRunLock) and inside the internal/ctl handlers
// when LockHeld is false.
func (d *RoleDispatcher) Dispatch(ctx context.Context, req DispatchRequest) error {
	if d == nil {
		return errors.New("role dispatcher is nil")
	}
	if err := ValidateRole(req.Target.Role); err != nil {
		return err
	}
	handler, ok := d.handlers[req.Target.Role]
	if !ok {
		return fmt.Errorf("no handler registered for role %q", req.Target.Role)
	}
	repoDir := strings.TrimSpace(req.RepoDir)
	if repoDir == "" {
		return errors.New("repo directory is required")
	}
	stateDir, err := NormalizeStateDirName(req.StateDir, DefaultStateDir)
	if err != nil {
		return err
	}
	req.RepoDir = repoDir
	req.StateDir = stateDir
	if req.Stdout == nil {
		req.Stdout = io.Discard
	}
	if req.Stderr == nil {
		req.Stderr = io.Discard
	}
	if req.Launch == nil {
		req.Launch = RunSubprocess
	}
	pausePath, err := PausePath(req.RepoDir, req.StateDir)
	if err != nil {
		return err
	}
	nowFn := d.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if paused, err := CheckPauseNotice(pausePath, RoleLogPrefix(req.Target.Role), nowFn(), req.Stdout); err != nil {
		return err
	} else if paused {
		return nil
	}
	return handler(ctx, req)
}
