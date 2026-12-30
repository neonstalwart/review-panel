package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"review-panel/internal/ctl"
)

func runBestEffortArchiveSweep(ctx context.Context, roleName, lsAddr, csrfToken string, dryRun bool, httpClient *http.Client, stdout, stderr io.Writer) {
	addr := strings.TrimSpace(lsAddr)
	csrf := strings.TrimSpace(csrfToken)
	if addr == "" || csrf == "" {
		return
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	sweepCtx, cancel := context.WithTimeout(ctx, archiveSweepTimeout)
	defer cancel()
	res, err := ctl.SweepAutoArchiveConversations(sweepCtx, ctl.ArchiveSweepOptions{
		HTTPClient: httpClient,
		LSAddr:     addr,
		CSRFToken:  csrf,
		DryRun:     dryRun,
	})
	if res != nil {
		if len(res.Swept) > 0 {
			if dryRun {
				fmt.Fprintf(stdout, "DRY_RUN: %s: would auto-archive %d finished conversation(s): %s\n", roleName, len(res.Swept), strings.Join(res.Swept, ", "))
			} else {
				fmt.Fprintf(stdout, "%s: auto-archived %d finished conversation(s): %s\n", roleName, len(res.Swept), strings.Join(res.Swept, ", "))
			}
		}
		for _, e := range res.Errors {
			fmt.Fprintf(stderr, "warn: %s: archive-sweep failed for %s\n", roleName, e)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "warn: %s: archive-sweep failed: %v\n", roleName, err)
	}
}

func runWithCLIRoleLock(lockDir, role, busyMsg string, skipLock bool, stdout io.Writer, fn func() error) error {
	if skipLock {
		return fn()
	}
	err := ctl.WithRoleRunLock(lockDir, role, fn)
	if errors.Is(err, ctl.ErrLockBusy) {
		if stdout != nil && busyMsg != "" {
			fmt.Fprintln(stdout, busyMsg)
		}
		return nil
	}
	return err
}

func runGateCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return errors.New("usage: review-panel-ctl gate [--repo <dir>] -- <cmd...>")
	}
	return dispatchCLIRole(ctx, ctl.RoleIssueWorker, *repoFlag, cmdArgs, execCommandLaunch)
}

func handleIssueWorkerDispatch(ctx context.Context, req ctl.DispatchRequest) error {
	if len(req.CmdArgs) == 0 {
		return errors.New("gate: launch command is required")
	}
	lockDir := filepath.Join(req.RepoDir, req.StateDir)
	return runWithCLIRoleLock(lockDir, ctl.RoleIssueWorker, "gate: another run is already in progress; skipping.", false, req.Stdout, func() error {
		min5h, minWeekly, err := loadQuotaThresholds()
		if err != nil {
			return err
		}
		maxOpen, err := ctl.ParseNonNegativeIntEnv("MAX_OPEN_AGENT_PRS", ctl.DefaultMaxOpenAgentPRs)
		if err != nil {
			return err
		}
		branchPrefix, err := configuredBranchPrefix()
		if err != nil {
			return err
		}
		ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(req.HomeDir))

		gateCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()

		skipQueue := os.Getenv("GATE_SKIP_QUEUE") == "1"
		var owner, repo string
		if !skipQueue {
			owner, repo, err = ctl.ResolveRepoSlug(gateCtx, req.RepoDir)
			if err != nil {
				return err
			}
		}

		launchArgs, shouldLaunch, err := ctl.RunGate(gateCtx, ctl.GateOptions{
			SkipQueue:       skipQueue,
			MaxOpenAgentPRs: maxOpen,
			BranchPrefix:    branchPrefix,
			Labels:          configuredLabels(),
			RepoDir:         req.RepoDir,
			StateDir:        req.StateDir,
			LockHeld:        true,
			RepoOwner:       owner,
			RepoName:        repo,
			AllowedAuthors:  ctl.ParseAllowedAuthorsEnv(os.Getenv("ALLOWED_AUTHORS")),
			QueueClientFactory: func(ctx context.Context) (ctl.IssueQueueClient, error) {
				gh, _, err := newGitHubClientWithActor(ctx, owner, repo, ghBin)
				return gh, err
			},
			CheckQuota: func(ctx context.Context) (*ctl.QuotaResult, error) {
				return ctl.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
			},
			CmdArgs: req.CmdArgs,
			Stdout:  req.Stdout,
		})
		cancel()
		runBestEffortArchiveSweep(ctx, "gate", os.Getenv("ANTIGRAVITY_LS_ADDRESS"), os.Getenv("ANTIGRAVITY_CSRF_TOKEN"), false, nil, req.Stdout, req.Stderr)
		if err != nil {
			return err
		}
		if !shouldLaunch {
			return nil
		}
		return req.Launch(ctx, req.RepoDir, launchArgs, req.Stdout, req.Stderr)
	})
}

func runPRWatchCmd(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: review-panel-ctl pr-watch <register|poll> [options]")
	}
	switch args[0] {
	case "register":
		return runPRWatchRegister(args[1:])
	case "poll":
		return runPRWatchPoll(ctx, args[1:])
	default:
		return fmt.Errorf("unknown pr-watch subcommand %q (expected register or poll)", args[0])
	}
}

func runPRWatchRegister(args []string) error {
	fs := flag.NewFlagSet("pr-watch register", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	issueNum := fs.Int("issue", 0, "Issue number (optional; 0 for standalone PR)")
	worktree := fs.String("worktree", "", "Isolated worktree path")
	branch := fs.String("branch", "", "Git branch name (defaults to <branch_prefix>issue-<N> or <branch_prefix>pr-<PR>)")
	repoFlag := fs.String("repo", "", "Repository root directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}

	_, repoDir, err := loadPinnedRoleConfig(*repoFlag, ctl.RoleIssueWorker, roleConfigOptions{})
	if err != nil {
		return err
	}
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	branchPrefix, err := configuredBranchPrefix()
	if err != nil {
		return err
	}
	convID := envOrDefault("CONVERSATION_ID", os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	watchesPath := envOrDefault("WATCHES_FILE", filepath.Join(repoDir, stateDir, "pr-watches.json"))

	entry, err := ctl.RegisterWatch(watchesPath, repoDir, stateDir, *prNum, *issueNum, *worktree, *branch, branchPrefix, convID)
	if err != nil {
		return err
	}
	if entry.Issue > 0 {
		fmt.Printf("pr-watch: registered PR #%d (issue #%d) -> %s\n", entry.PR, entry.Issue, entry.ConversationID)
	} else {
		fmt.Printf("pr-watch: registered PR #%d -> %s\n", entry.PR, entry.ConversationID)
	}
	return nil
}

func runPRWatchPoll(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-watch poll", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	return dispatchCLIRole(ctx, ctl.RolePRWatcher, *repoFlag, nil, nil)
}

func handlePRWatcherDispatch(ctx context.Context, req ctl.DispatchRequest) error {
	watchesPath := envOrDefault("WATCHES_FILE", filepath.Join(req.RepoDir, req.StateDir, "pr-watches.json"))
	dryRun := os.Getenv("PR_WATCH_DRY_RUN") == "1"
	return runWithCLIRoleLock(filepath.Dir(watchesPath), ctl.RolePRWatcher, "pr-watch: another poll is already running; skipping.", dryRun, req.Stdout, func() error {
		min5h, minWeekly, err := loadQuotaThresholds()
		if err != nil {
			return err
		}
		ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(req.HomeDir))
		agentAPIBin := envOrDefault("AGENTAPI_BIN", ctl.DefaultAgentAPIBin(req.HomeDir))
		model := envOrDefault("MODEL", ctl.DefaultModel)
		reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(req.RepoDir, req.StateDir, "pr-reviews.json"))
		lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
		csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
		warnMissingLSEnv(req.Stderr, "pr-watch", lsAddr, csrfToken, "conversation archiving on PR merge/close")

		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()

		pollErr := ctl.PollWatches(pollCtx, ctl.PollOptions{
			WatchesPath:           watchesPath,
			ReviewsPath:           reviewsPath,
			RepoDir:               req.RepoDir,
			StateDir:              req.StateDir,
			AgentMarker:           configuredAgentMarker(),
			LabelNeedsHumanReview: configuredLabels().NeedsHumanReview,
			WorkerSkill:           os.Getenv("WORKER_SKILL"),
			VerifyCmd:             os.Getenv("VERIFY_CMD"),
			GHBin:                 ghBin,
			DryRun:                dryRun,
			LockHeld:              !dryRun,
			AllowedAuthors:        ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_WATCH_ALLOWED_AUTHORS")),
			GitHubFactory: func(ctx context.Context) (ctl.PRWatchGitHubClient, error) {
				gh, _, err := newGitHubClientForRepo(ctx, req.RepoDir, ghBin)
				return gh, err
			},
			CheckQuota: func(ctx context.Context) (*ctl.QuotaResult, error) {
				return ctl.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
			},
			Archive: func(ctx context.Context, convID string) error {
				return ctl.ArchiveConversation(ctx, nil, lsAddr, csrfToken, convID)
			},
			SendMessage: func(ctx context.Context, convID, prompt string) error {
				return ctl.SendAgentMessage(ctx, req.RepoDir, agentAPIBin, model, convID, prompt)
			},
			Stdout: req.Stdout,
			Stderr: req.Stderr,
		})
		cancel()
		runBestEffortArchiveSweep(ctx, "pr-watch", lsAddr, csrfToken, dryRun, nil, req.Stdout, req.Stderr)
		return pollErr
	})
}

func runNeedsHumanCmd(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: review-panel-ctl needs-human <poll> [options]")
	}
	switch args[0] {
	case "poll":
		return runNeedsHumanPoll(ctx, args[1:])
	default:
		return fmt.Errorf("unknown needs-human subcommand %q (expected poll)", args[0])
	}
}

func runNeedsHumanPoll(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("needs-human poll", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	return dispatchCLIRole(ctx, ctl.RoleNeedsHuman, *repoFlag, nil, nil)
}

func handleNeedsHumanDispatch(ctx context.Context, req ctl.DispatchRequest) error {
	statePath := envOrDefault("NEEDS_HUMAN_FILE", filepath.Join(req.RepoDir, req.StateDir, "needs-human.json"))
	dryRun := os.Getenv("NEEDS_HUMAN_DRY_RUN") == "1"
	return runWithCLIRoleLock(filepath.Dir(statePath), ctl.RoleNeedsHuman, "needs-human: another poll is already running; skipping.", dryRun, req.Stdout, func() error {
		min5h, minWeekly, err := loadNeedsHumanQuotaThresholds()
		if err != nil {
			return err
		}
		defaultCooldown, _ := time.ParseDuration(ctl.DefaultNeedsHumanCooldown)
		cooldown, err := ctl.ParseNonNegativeDurationEnv("NEEDS_HUMAN_COOLDOWN", defaultCooldown)
		if err != nil {
			return err
		}
		ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(req.HomeDir))
		agentAPIBin := envOrDefault("AGENTAPI_BIN", ctl.DefaultAgentAPIBin(req.HomeDir))
		model := envOrDefault("MODEL", ctl.DefaultModel)
		ctlBin := ctl.SidecarBinaryName
		if exePath, exeErr := os.Executable(); exeErr == nil && strings.TrimSpace(exePath) != "" {
			ctlBin = exePath
		}
		lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
		csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
		projectID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_PROJECT_ID"))
		warnMissingLSEnv(req.Stderr, "needs-human", lsAddr, csrfToken, "conversation creation and archiving")

		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()

		repoSlug := ""
		if owner, repo, slugErr := ctl.ResolveRepoSlug(pollCtx, req.RepoDir); slugErr == nil {
			repoSlug = owner + "/" + repo
		}

		return ctl.PollNeedsHuman(pollCtx, ctl.NeedsHumanPollOptions{
			StatePath:      statePath,
			RepoDir:        req.RepoDir,
			StateDir:       req.StateDir,
			RepoSlug:       repoSlug,
			Labels:         configuredLabels(),
			AllowedAuthors: ctl.ParseAllowedAuthorsEnv(os.Getenv("ALLOWED_AUTHORS")),
			GHBin:          ghBin,
			CTLBin:         ctlBin,
			Model:          model,
			ProjectID:      projectID,
			Cooldown:       cooldown,
			DryRun:         dryRun,
			LockHeld:       !dryRun,
			GitHubFactory: func(ctx context.Context) (ctl.NeedsHumanGitHubClient, error) {
				gh, _, err := newGitHubClientForRepo(ctx, req.RepoDir, ghBin)
				return gh, err
			},
			CheckQuota: func(ctx context.Context) (*ctl.QuotaResult, error) {
				return ctl.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
			},
			GetConversation: func(ctx context.Context, convID string) (*ctl.ConversationInfo, error) {
				return ctl.GetConversation(ctx, nil, lsAddr, csrfToken, convID)
			},
			CreateConversation: func(ctx context.Context, createReq ctl.CreateConversationRequest) (*ctl.ConversationInfo, error) {
				return ctl.CreateConversation(ctx, nil, lsAddr, csrfToken, createReq)
			},
			SendMessage: func(ctx context.Context, convID, prompt string) error {
				return ctl.SendAgentMessage(ctx, req.RepoDir, agentAPIBin, model, convID, prompt)
			},
			Archive: func(ctx context.Context, convID string) error {
				return ctl.ArchiveConversation(ctx, nil, lsAddr, csrfToken, convID)
			},
			Stdout: req.Stdout,
			Stderr: req.Stderr,
		})
	})
}

func runParkedAuditGateCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("parked-audit-gate", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return errors.New("usage: review-panel-ctl parked-audit-gate [--repo <dir>] -- <cmd...>")
	}
	return dispatchCLIRole(ctx, ctl.RoleParkedAudit, *repoFlag, cmdArgs, execCommandLaunch)
}

func runParkedAuditScanCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("parked-audit-scan", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory")
	jsonOut := fs.Bool("json", false, "Emit JSON scan summary")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	_, repoDir, err := loadPinnedRoleConfig(*repoFlag, ctl.RoleParkedAudit, roleConfigOptions{
		nonPrivKeys: roleNonPrivilegedEnvKeys(ctl.RoleParkedAudit),
	})
	if err != nil {
		return err
	}
	staleDays, err := ctl.ParsePositiveIntEnv("PARKED_AUDIT_STALE_DAYS", ctl.DefaultParkedAuditStaleDays)
	if err != nil {
		return err
	}
	ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
	scanCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	gh, _, err := newGitHubClientForRepo(scanCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	summary, err := ctl.ScanParkedAuditCandidates(scanCtx, gh, configuredLabels(), staleDays, time.Now().UTC())
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(summary)
	}
	fmt.Printf("parked-audit-scan: candidates=%d newly_unblocked=%d parked=%d stale_spec_ready=%d\n",
		len(summary.Candidates), len(summary.NewlyUnblocked), len(summary.Parked), len(summary.StaleSpecReady))
	for _, w := range summary.Warnings {
		fmt.Fprintf(os.Stderr, "warn: %s\n", w)
	}
	return nil
}

func handleParkedAuditDispatch(ctx context.Context, req ctl.DispatchRequest) error {
	if len(req.CmdArgs) == 0 {
		return errors.New("parked-audit: launch command is required")
	}
	dryRun := os.Getenv("PARKED_AUDIT_DRY_RUN") == "1"
	lockDir := filepath.Join(req.RepoDir, req.StateDir)
	return runWithCLIRoleLock(lockDir, ctl.RoleParkedAudit, "parked-audit: another run is already in progress; skipping.", dryRun, req.Stdout, func() error {
		min5h, minWeekly, err := loadQuotaThresholds()
		if err != nil {
			return err
		}
		staleDays, err := ctl.ParsePositiveIntEnv("PARKED_AUDIT_STALE_DAYS", ctl.DefaultParkedAuditStaleDays)
		if err != nil {
			return err
		}
		ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(req.HomeDir))

		gateCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()

		skipScan := os.Getenv("PARKED_AUDIT_SKIP_SCAN") == "1"
		launchArgs, shouldLaunch, err := ctl.RunParkedAuditGate(gateCtx, ctl.ParkedAuditGateOptions{
			SkipScan:  skipScan,
			DryRun:    dryRun,
			StaleDays: staleDays,
			Labels:    configuredLabels(),
			RepoDir:   req.RepoDir,
			StateDir:  req.StateDir,
			LockHeld:  !dryRun,
			GitHubFactory: func(ctx context.Context) (ctl.ParkedAuditGitHubClient, error) {
				gh, _, err := newGitHubClientForRepo(ctx, req.RepoDir, ghBin)
				return gh, err
			},
			CheckQuota: func(ctx context.Context) (*ctl.QuotaResult, error) {
				return ctl.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
			},
			CmdArgs: req.CmdArgs,
			Stdout:  req.Stdout,
		})
		cancel()
		runBestEffortArchiveSweep(ctx, "parked-audit", os.Getenv("ANTIGRAVITY_LS_ADDRESS"), os.Getenv("ANTIGRAVITY_CSRF_TOKEN"), dryRun, nil, req.Stdout, req.Stderr)
		if err != nil {
			return err
		}
		if !shouldLaunch {
			return nil
		}
		return req.Launch(ctx, req.RepoDir, launchArgs, req.Stdout, req.Stderr)
	})
}
