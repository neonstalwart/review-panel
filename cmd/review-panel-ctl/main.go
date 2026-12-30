package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"review-panel/internal/ctl"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	ctx := context.Background()
	var err error
	switch os.Args[1] {
	case "lifecycle":
		err = runLifecycleCmd(ctx, os.Args[2:])
	case "gate":
		err = runGateCmd(ctx, os.Args[2:])
	case "pr-watch":
		err = runPRWatchCmd(ctx, os.Args[2:])
	case "needs-human":
		err = runNeedsHumanCmd(ctx, os.Args[2:])
	case "parked-audit-gate":
		err = runParkedAuditGateCmd(ctx, os.Args[2:])
	case "parked-audit-scan":
		err = runParkedAuditScanCmd(ctx, os.Args[2:])
	case "pr-review-gate":
		err = runPRReviewGateCmd(ctx, os.Args[2:])
	case "pr-review-defer-blackout":
		err = runPRReviewDeferBlackoutCmd(os.Args[2:])
	case "pr-review-register":
		err = runPRReviewRegisterCmd(ctx, os.Args[2:])
	case "pr-review-claim":
		err = runPRReviewLabelCmd(ctx, "pr-review-claim", os.Args[2:], true)
	case "pr-review-release":
		err = runPRReviewLabelCmd(ctx, "pr-review-release", os.Args[2:], false)
	case "pr-review-checkout":
		err = runPRReviewCheckoutCmd(ctx, os.Args[2:])
	case "pr-review-cleanup":
		err = runPRReviewCleanupCmd(ctx, os.Args[2:])
	case "pr-review-submit":
		err = runPRReviewSubmitCmd(ctx, os.Args[2:])
	case "pr-review-publish":
		err = runPRReviewPublishCmd(ctx, os.Args[2:])
	case "pr-review-merge":
		err = runPRReviewMergeCmd(ctx, os.Args[2:])
	case "deploy-main":
		err = runDeployMainCmd(ctx, os.Args[2:])
	case "fleet":
		err = runFleetCmd(ctx, os.Args[2:])
	case "install":
		err = runInstallCmd(ctx, os.Args[2:])
	case "install-all":
		err = runInstallAllCmd(ctx, os.Args[2:])
	case "uninstall":
		err = runUninstallCmd(os.Args[2:])
	case "project":
		err = runProjectCmd(os.Args[2:])
	case "webhook":
		err = runWebhookCmd(ctx, os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
	if err != nil {
		var usageErr *ctl.LifecycleUsageError
		if errors.As(err, &usageErr) {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "usage: review-panel-ctl <lifecycle|gate|pr-watch|needs-human|parked-audit-gate|parked-audit-scan|pr-review-*|deploy-main|fleet|install|install-all|uninstall|project|webhook> [options]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl lifecycle [--state <state>] [--origin <manual|auto>] [--fallback-title <label>] [--no-auto-archive] [--archive-sweep] [--project-id <id>] [--dry-run] [--json]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl gate [--repo <dir>] -- <cmd...>")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-watch register --pr <N> [--issue <N>] --worktree <path> [--branch <name>] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-watch poll [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl needs-human poll [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl parked-audit-gate [--repo <dir>] -- <cmd...>")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl parked-audit-scan [--repo <dir>] [--json]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-gate [--repo <dir>] -- <cmd...>")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-defer-blackout [--pr <N>] [--head-sha <sha>] [--until <RFC3339>] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-register --pr <N> --head-sha <sha> [--round <k>] [--progress <progressing|stalled|oscillating>] [--progress-reason <text>] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-claim --pr <N> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-release --pr <N> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-checkout --pr <N> --head-sha <sha> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-cleanup --pr <N> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-submit --pr <N> --head-sha <sha> --round <k> --verdict <approve|comment|request-changes> (--body-file <path> | --body <text>) [--comments-file <path>] [--confirm-interactive] [--replace-draft] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-publish --pr <N> --verdict <approve|comment|request-changes> [--review-id <id>] [--body-file <path> | --body <text>] [--head-sha <sha>] [--round <k>] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl pr-review-merge --pr <N> --head-sha <sha> [--method <squash|merge|rebase>] [--commit-title <title>] [--commit-message <msg>] [--delete-branch=true] [--allow-pending] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl deploy-main [--repo <dir>] [--commands <csv>] [--all] [--skip-tests] [--dry-run] [--json]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl fleet status [--project <name>] [--registry <path>] [--group all|reviewers|workers|needs-human] [--no-ls] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl fleet broadcast [--project <name>] [--registry <path>] --message <text> [--title <title>] [--group all|reviewers|workers|needs-human] [--pr <csv>] [--status <filter>] [--exclude <csv>] [--include-self] [--include-archived] [--as-user] [--model <m>] [--dry-run] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl fleet pause [--project <name>] [--registry <path>] [--reason <text>] [--until <RFC3339>] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl fleet resume [--project <name>] [--registry <path>] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl install --project <name> [--registry <path>] [--sidecars-dir <dir>] [--bin <path>] [--dry-run] [--skip-label-check]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl install-all [--registry <path>] [--sidecars-dir <dir>] [--bin <path>] [--dry-run] [--skip-label-check]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl uninstall --project <name> [--sidecars-dir <dir>] [--dry-run]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl project list [--registry <path>] [--json]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl project validate [--project <name>] [--registry <path>]")
	fmt.Fprintln(os.Stderr, "  review-panel-ctl webhook serve [--registry <path>] [--sidecars-dir <dir>] [--listen <addr>]")
}
