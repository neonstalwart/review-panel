package main

import (
	"context"
	"io"
	"os"

	"review-panel/internal/ctl"
)

func roleNonPrivilegedEnvKeys(role string) []string {
	switch role {
	case ctl.RolePRWatcher:
		return nonPrivilegedWatcherEnvKeys
	case ctl.RolePRReviewer:
		return nonPrivilegedReviewerGateEnvKeys
	case ctl.RoleNeedsHuman:
		return nonPrivilegedNeedsHumanEnvKeys
	case ctl.RoleParkedAudit:
		return nonPrivilegedParkedAuditEnvKeys
	default:
		return nil
	}
}

func execCommandLaunch(_ context.Context, _ string, args []string, _, _ io.Writer) error {
	return execCommand(args)
}

// newCLIRoleDispatcher wires the single-shot CLI role handlers through
// RoleDispatcher as the shared seam for pre-handler guards (each handler wraps
// execution with runWithCLIRoleLock). Long-lived or multi-project adapters
// should spawn sidecar binaries via SidecarBinaryPath + RoleHandlerCommand
// rather than calling this in-process.
func newCLIRoleDispatcher() (*ctl.RoleDispatcher, error) {
	return ctl.NewRoleDispatcher(map[string]ctl.RoleHandler{
		ctl.RoleIssueWorker: handleIssueWorkerDispatch,
		ctl.RolePRWatcher:   handlePRWatcherDispatch,
		ctl.RolePRReviewer:  handlePRReviewerDispatch,
		ctl.RoleNeedsHuman:  handleNeedsHumanDispatch,
		ctl.RoleParkedAudit: handleParkedAuditDispatch,
	})
}

func dispatchCLIRole(ctx context.Context, role, repoFlag string, cmdArgs []string, launch ctl.LaunchFunc) error {
	homeDir, repoDir, err := loadPinnedRoleConfig(repoFlag, role, roleConfigOptions{
		nonPrivKeys:       roleNonPrivilegedEnvKeys(role),
		loadUnpinnedQuota: true,
		chdir:             true,
	})
	if err != nil {
		return err
	}
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	dispatcher, err := newCLIRoleDispatcher()
	if err != nil {
		return err
	}
	return dispatcher.Dispatch(ctx, ctl.DispatchRequest{
		Target: ctl.DispatchTarget{
			Role: role,
		},
		HomeDir:  homeDir,
		RepoDir:  repoDir,
		StateDir: stateDir,
		CmdArgs:  cmdArgs,
		Launch:   launch,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
	})
}
