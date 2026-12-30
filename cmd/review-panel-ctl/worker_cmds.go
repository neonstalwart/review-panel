package main

import (
	"context"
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

	homeDir, repoDir, err := loadPinnedRoleConfig(*repoFlag, ctl.RoleIssueWorker, roleConfigOptions{loadUnpinnedQuota: true, chdir: true})
	if err != nil {
		return err
	}
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	lockDir := filepath.Join(repoDir, stateDir)
	return runWithCLIRoleLock(lockDir, ctl.RoleIssueWorker, "gate: another run is already in progress; skipping.", false, os.Stdout, func() error {
		pausePath, err := ctl.PausePath(repoDir, stateDir)
		if err != nil {
			return err
		}
		if paused, err := ctl.CheckPauseNotice(pausePath, "gate", time.Now(), os.Stdout); err != nil {
			return err
		} else if paused {
			return nil
		}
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
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(homeDir))

		gateCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()

		skipQueue := os.Getenv("GATE_SKIP_QUEUE") == "1"
		var owner, repo string
		if !skipQueue {
			owner, repo, err = ctl.ResolveRepoSlug(gateCtx, repoDir)
			if err != nil {
				return err
			}
		}

		launchArgs, shouldLaunch, err := ctl.RunGate(gateCtx, ctl.GateOptions{
			SkipQueue:       skipQueue,
			MaxOpenAgentPRs: maxOpen,
			BranchPrefix:    branchPrefix,
			Labels:          configuredLabels(),
			RepoDir:         repoDir,
			StateDir:        stateDir,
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
			CmdArgs: cmdArgs,
			Stdout:  os.Stdout,
		})
		cancel()
		runBestEffortArchiveSweep(ctx, "gate", os.Getenv("ANTIGRAVITY_LS_ADDRESS"), os.Getenv("ANTIGRAVITY_CSRF_TOKEN"), false, nil, os.Stdout, os.Stderr)
		if err != nil {
			return err
		}
		if !shouldLaunch {
			return nil
		}
		return execCommand(launchArgs)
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

	homeDir, repoDir, err := loadPinnedRoleConfig(*repoFlag, ctl.RolePRWatcher, roleConfigOptions{nonPrivKeys: nonPrivilegedWatcherEnvKeys, loadUnpinnedQuota: true, chdir: true})
	if err != nil {
		return err
	}
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	watchesPath := envOrDefault("WATCHES_FILE", filepath.Join(repoDir, stateDir, "pr-watches.json"))
	dryRun := os.Getenv("PR_WATCH_DRY_RUN") == "1"
	return runWithCLIRoleLock(filepath.Dir(watchesPath), ctl.RolePRWatcher, "pr-watch: another poll is already running; skipping.", dryRun, os.Stdout, func() error {
		pausePath, err := ctl.PausePath(repoDir, stateDir)
		if err != nil {
			return err
		}
		if paused, err := ctl.CheckPauseNotice(pausePath, "pr-watch", time.Now(), os.Stdout); err != nil {
			return err
		} else if paused {
			return nil
		}
		min5h, minWeekly, err := loadQuotaThresholds()
		if err != nil {
			return err
		}
		ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(homeDir))
		agentAPIBin := envOrDefault("AGENTAPI_BIN", ctl.DefaultAgentAPIBin(homeDir))
		model := envOrDefault("MODEL", ctl.DefaultModel)
		reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, stateDir, "pr-reviews.json"))
		lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
		csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
		warnMissingLSEnv("pr-watch", lsAddr, csrfToken, "conversation archiving on PR merge/close")

		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()

		pollErr := ctl.PollWatches(pollCtx, ctl.PollOptions{
			WatchesPath:           watchesPath,
			ReviewsPath:           reviewsPath,
			RepoDir:               repoDir,
			StateDir:              stateDir,
			AgentMarker:           configuredAgentMarker(),
			LabelNeedsHumanReview: configuredLabels().NeedsHumanReview,
			WorkerSkill:           os.Getenv("WORKER_SKILL"),
			VerifyCmd:             os.Getenv("VERIFY_CMD"),
			GHBin:                 ghBin,
			DryRun:                dryRun,
			LockHeld:              !dryRun,
			AllowedAuthors:        ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_WATCH_ALLOWED_AUTHORS")),
			GitHubFactory: func(ctx context.Context) (ctl.PRWatchGitHubClient, error) {
				gh, _, err := newGitHubClientForRepo(ctx, repoDir, ghBin)
				return gh, err
			},
			CheckQuota: func(ctx context.Context) (*ctl.QuotaResult, error) {
				return ctl.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
			},
			Archive: func(ctx context.Context, convID string) error {
				return ctl.ArchiveConversation(ctx, nil, lsAddr, csrfToken, convID)
			},
			SendMessage: func(ctx context.Context, convID, prompt string) error {
				return ctl.SendAgentMessage(ctx, repoDir, agentAPIBin, model, convID, prompt)
			},
			Stdout: os.Stdout,
			Stderr: os.Stderr,
		})
		cancel()
		runBestEffortArchiveSweep(ctx, "pr-watch", lsAddr, csrfToken, dryRun, nil, os.Stdout, os.Stderr)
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

	homeDir, repoDir, err := loadPinnedRoleConfig(*repoFlag, ctl.RoleNeedsHuman, roleConfigOptions{nonPrivKeys: nonPrivilegedNeedsHumanEnvKeys, loadUnpinnedQuota: true, chdir: true})
	if err != nil {
		return err
	}
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	statePath := envOrDefault("NEEDS_HUMAN_FILE", filepath.Join(repoDir, stateDir, "needs-human.json"))
	dryRun := os.Getenv("NEEDS_HUMAN_DRY_RUN") == "1"
	return runWithCLIRoleLock(filepath.Dir(statePath), ctl.RoleNeedsHuman, "needs-human: another poll is already running; skipping.", dryRun, os.Stdout, func() error {
		pausePath, err := ctl.PausePath(repoDir, stateDir)
		if err != nil {
			return err
		}
		if paused, err := ctl.CheckPauseNotice(pausePath, "needs-human", time.Now(), os.Stdout); err != nil {
			return err
		} else if paused {
			return nil
		}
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
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(homeDir))
		agentAPIBin := envOrDefault("AGENTAPI_BIN", ctl.DefaultAgentAPIBin(homeDir))
		model := envOrDefault("MODEL", ctl.DefaultModel)
		ctlBin := ctl.SidecarBinaryName
		if exePath, exeErr := os.Executable(); exeErr == nil && strings.TrimSpace(exePath) != "" {
			ctlBin = exePath
		}
		lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
		csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
		projectID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_PROJECT_ID"))
		warnMissingLSEnv("needs-human", lsAddr, csrfToken, "conversation creation and archiving")

		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()

		repoSlug := ""
		if owner, repo, slugErr := ctl.ResolveRepoSlug(pollCtx, repoDir); slugErr == nil {
			repoSlug = owner + "/" + repo
		}

		return ctl.PollNeedsHuman(pollCtx, ctl.NeedsHumanPollOptions{
			StatePath:      statePath,
			RepoDir:        repoDir,
			StateDir:       stateDir,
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
				gh, _, err := newGitHubClientForRepo(ctx, repoDir, ghBin)
				return gh, err
			},
			CheckQuota: func(ctx context.Context) (*ctl.QuotaResult, error) {
				return ctl.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
			},
			GetConversation: func(ctx context.Context, convID string) (*ctl.ConversationInfo, error) {
				return ctl.GetConversation(ctx, nil, lsAddr, csrfToken, convID)
			},
			CreateConversation: func(ctx context.Context, req ctl.CreateConversationRequest) (*ctl.ConversationInfo, error) {
				return ctl.CreateConversation(ctx, nil, lsAddr, csrfToken, req)
			},
			SendMessage: func(ctx context.Context, convID, prompt string) error {
				return ctl.SendAgentMessage(ctx, repoDir, agentAPIBin, model, convID, prompt)
			},
			Archive: func(ctx context.Context, convID string) error {
				return ctl.ArchiveConversation(ctx, nil, lsAddr, csrfToken, convID)
			},
			Stdout: os.Stdout,
			Stderr: os.Stderr,
		})
	})
}
