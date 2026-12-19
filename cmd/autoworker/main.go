package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"review-panel/internal/autoworker"
)

var privilegedReviewerEnvKeys = []string{
	"PR_REVIEW_MODE",
	"GITHUB_REPOSITORY",
	"GH_BIN",
	"REVIEWS_FILE",
	"PR_REVIEW_ALLOWED_AUTHORS",
	"MAX_REVIEW_ROUNDS",
	"MAX_REVIEW_ATTEMPTS",
	"PR_REVIEW_SCRATCH_DIR",
}

var nonPrivilegedReviewerGateEnvKeys = []string{
	"MIN_QUOTA_5H",
	"MIN_QUOTA_WEEKLY",
	"PR_REVIEW_DRY_RUN",
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	ctx := context.Background()
	var err error
	switch os.Args[1] {
	case "gate":
		err = runGateCmd(ctx, os.Args[2:])
	case "pr-watch":
		err = runPRWatchCmd(ctx, os.Args[2:])
	case "pr-review-gate":
		err = runPRReviewGateCmd(ctx, os.Args[2:])
	case "pr-review-defer-blackout":
		err = runPRReviewDeferBlackoutCmd(os.Args[2:])
	case "pr-review-register":
		err = runPRReviewRegisterCmd(os.Args[2:])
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
	case "fleet":
		err = runFleetCmd(ctx, os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "usage: autoworker <gate|pr-watch|pr-review-*|fleet> [options]")
	fmt.Fprintln(os.Stderr, "  autoworker gate [--repo <dir>] -- <cmd...>")
	fmt.Fprintln(os.Stderr, "  autoworker pr-watch register --pr <N> --issue <N> --worktree <path> [--branch <name>] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-watch poll [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-gate [--repo <dir>] -- <cmd...>")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-defer-blackout [--pr <N>] [--head-sha <sha>] [--until <RFC3339>] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-register --pr <N> --head-sha <sha> [--round <k>] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-claim --pr <N> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-release --pr <N> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-checkout --pr <N> --head-sha <sha> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-cleanup --pr <N> [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-submit --pr <N> --head-sha <sha> --round <k> --verdict <approve|comment|request-changes> (--body-file <path> | --body <text>) [--comments-file <path>] [--replace-draft] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker pr-review-publish --pr <N> --verdict <approve|comment|request-changes> [--review-id <id>] [--body-file <path> | --body <text>] [--head-sha <sha>] [--round <k>] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker fleet status [--group all|reviewers|workers] [--no-ls] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker fleet broadcast --message <text> [--title <title>] [--group all|reviewers|workers] [--pr <csv>] [--status <filter>] [--exclude <csv>] [--include-self] [--include-archived] [--as-user] [--model <m>] [--dry-run] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker fleet pause [--reason <text>] [--until <RFC3339>] [--json] [--repo <dir>]")
	fmt.Fprintln(os.Stderr, "  autoworker fleet resume [--json] [--repo <dir>]")
}

func resolveRepoDir(flagVal string) (string, error) {
	dir := strings.TrimSpace(flagVal)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("REPO_DIR"))
	}
	if dir == "" {
		dir = "."
	}
	return filepath.Abs(dir)
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func augmentProcessPath() string {
	homeDir, _ := os.UserHomeDir()
	_ = os.Setenv("PATH", autoworker.AugmentedPath(homeDir, os.Getenv("PATH")))
	return homeDir
}

func initRepoContext(repoFlag string, chdir bool) (string, string, error) {
	homeDir := augmentProcessPath()
	repoDir, err := resolveRepoDir(repoFlag)
	if err != nil {
		return "", "", err
	}
	if err := autoworker.LoadAutomationEnv(repoDir); err != nil {
		return "", "", err
	}
	if chdir {
		if err := os.Chdir(repoDir); err != nil {
			return "", "", fmt.Errorf("chdir %s: %w", repoDir, err)
		}
	}
	return homeDir, repoDir, nil
}

func loadAndApplyPinnedReviewerConfig(repoFlag string) (string, string, *autoworker.PinnedConfig, error) {
	homeDir := augmentProcessPath()
	exePath, err := os.Executable()
	if err != nil {
		return "", "", nil, fmt.Errorf("resolve executable path: %w", err)
	}
	pinned, err := autoworker.LoadPinnedConfigNearExecutable(exePath)
	if err != nil {
		return "", "", nil, err
	}
	if !pinned.Exists && os.Getenv("AUTOWORKER_ALLOW_UNPINNED") != "1" {
		return "", "", nil, fmt.Errorf("missing pinned config %s (run make install-automation from main, or set AUTOWORKER_ALLOW_UNPINNED=1 for local dev)", pinned.Path)
	}
	if pinned.Exists {
		if strings.TrimSpace(pinned.Vars["PINNED_REPO_DIR"]) == "" {
			return "", "", nil, fmt.Errorf("pinned config %s is missing PINNED_REPO_DIR", pinned.Path)
		}
		if err := autoworker.ApplyPinnedEnv(pinned.Vars, privilegedReviewerEnvKeys, os.Setenv, os.Unsetenv); err != nil {
			return "", "", nil, err
		}
	}
	requested := strings.TrimSpace(repoFlag)
	if requested == "" {
		requested = strings.TrimSpace(os.Getenv("REPO_DIR"))
	}
	repoDir, err := autoworker.ResolveAuthorizedRepoDir(pinned.Vars["PINNED_REPO_DIR"], requested)
	if err != nil {
		return "", "", nil, err
	}
	return homeDir, repoDir, pinned, nil
}

// initReviewerActionContext enforces sidecar-local pinned config.env without
// loading untrusted local/automation.env from caller-supplied --repo directories.
func initReviewerActionContext(repoFlag string) (string, error) {
	_, repoDir, _, err := loadAndApplyPinnedReviewerConfig(repoFlag)
	return repoDir, err
}

func allowedReviewScratchRoots(repoDir string) []string {
	roots := []string{
		filepath.Join(repoDir, ".review-panel", "review-scratch"),
	}
	if custom := strings.TrimSpace(os.Getenv("PR_REVIEW_SCRATCH_DIR")); custom != "" {
		if !filepath.IsAbs(custom) {
			custom = filepath.Join(repoDir, custom)
		}
		roots = append(roots, filepath.Clean(custom))
	}
	appData := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR"))
	convID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	if appData != "" && convID != "" && !strings.Contains(convID, string(os.PathSeparator)) && convID != "." && convID != ".." {
		roots = append(roots, filepath.Join(appData, "brain", convID, "scratch"))
	}
	return roots
}

func loadQuotaThresholds() (float64, float64, error) {
	min5h, err := autoworker.ParseFloatEnv("MIN_QUOTA_5H", autoworker.DefaultMinQuota5H)
	if err != nil {
		return 0, 0, err
	}
	minWeekly, err := autoworker.ParseFloatEnv("MIN_QUOTA_WEEKLY", autoworker.DefaultMinQuotaWeekly)
	if err != nil {
		return 0, 0, err
	}
	return min5h, minWeekly, nil
}

func newGitHubClient(ctx context.Context, repoDir, ghBin string) (*autoworker.GitHubClient, error) {
	owner, repo, err := autoworker.ResolveRepoSlug(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	token, err := autoworker.ResolveGitHubToken(ctx, ghBin)
	if err != nil {
		return nil, err
	}
	return &autoworker.GitHubClient{
		Owner: owner,
		Repo:  repo,
		Token: token,
	}, nil
}

func warnMissingArchiveEnv(prefix, lsAddr, csrfToken string) {
	if missing := autoworker.MissingArchiveEnvVars(lsAddr, csrfToken); len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "warn: %s: %s not set in sidecar environment; conversation archiving on PR merge/close will be skipped.\n", prefix, strings.Join(missing, ", "))
	}
}

func execCommand(launchArgs []string) error {
	binPath, err := exec.LookPath(launchArgs[0])
	if err != nil {
		return fmt.Errorf("resolve %s: %w", launchArgs[0], err)
	}
	return syscall.Exec(binPath, launchArgs, os.Environ())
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
		return errors.New("usage: autoworker gate [--repo <dir>] -- <cmd...>")
	}

	homeDir, repoDir, err := initRepoContext(*repoFlag, true)
	if err != nil {
		return err
	}
	if paused, err := autoworker.CheckPauseNotice(autoworker.DefaultPausePath(repoDir), "gate", time.Now(), os.Stdout); err != nil {
		return err
	} else if paused {
		return nil
	}
	min5h, minWeekly, err := loadQuotaThresholds()
	if err != nil {
		return err
	}
	ghBin := envOrDefault("GH_BIN", autoworker.DefaultGHBin)
	agyBin := envOrDefault("AGY_BIN", autoworker.DefaultAgyBin(homeDir))

	gateCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	launchArgs, shouldLaunch, err := autoworker.RunGate(gateCtx, autoworker.GateOptions{
		SkipQueue: os.Getenv("GATE_SKIP_QUEUE") == "1",
		QueueClientFactory: func(ctx context.Context) (autoworker.IssueQueueClient, error) {
			return newGitHubClient(ctx, repoDir, ghBin)
		},
		CheckQuota: func(ctx context.Context) (*autoworker.QuotaResult, error) {
			return autoworker.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
		},
		CmdArgs: cmdArgs,
		Stdout:  os.Stdout,
	})
	cancel()
	if err != nil {
		return err
	}
	if !shouldLaunch {
		return nil
	}
	return execCommand(launchArgs)
}

func runPRWatchCmd(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: autoworker pr-watch <register|poll> [options]")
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
	issueNum := fs.Int("issue", 0, "Issue number")
	worktree := fs.String("worktree", "", "Isolated worktree path")
	branch := fs.String("branch", "", "Git branch name (defaults to auto/issue-<N>)")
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

	_, repoDir, err := initRepoContext(*repoFlag, false)
	if err != nil {
		return err
	}
	convID := envOrDefault("CONVERSATION_ID", os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	watchesPath := envOrDefault("WATCHES_FILE", filepath.Join(repoDir, ".review-panel", "pr-watches.json"))

	entry, err := autoworker.RegisterWatch(watchesPath, repoDir, *prNum, *issueNum, *worktree, *branch, convID)
	if err != nil {
		return err
	}
	fmt.Printf("pr-watch: registered PR #%d (issue #%d) -> %s\n", entry.PR, entry.Issue, entry.ConversationID)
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

	homeDir, repoDir, err := initRepoContext(*repoFlag, true)
	if err != nil {
		return err
	}
	if paused, err := autoworker.CheckPauseNotice(autoworker.DefaultPausePath(repoDir), "pr-watch", time.Now(), os.Stdout); err != nil {
		return err
	} else if paused {
		return nil
	}
	min5h, minWeekly, err := loadQuotaThresholds()
	if err != nil {
		return err
	}
	ghBin := envOrDefault("GH_BIN", autoworker.DefaultGHBin)
	agyBin := envOrDefault("AGY_BIN", autoworker.DefaultAgyBin(homeDir))
	agentAPIBin := envOrDefault("AGENTAPI_BIN", autoworker.DefaultAgentAPIBin(homeDir))
	model := envOrDefault("MODEL", autoworker.DefaultModel)
	watchesPath := envOrDefault("WATCHES_FILE", filepath.Join(repoDir, ".review-panel", "pr-watches.json"))
	lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	warnMissingArchiveEnv("pr-watch", lsAddr, csrfToken)

	pollCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	return autoworker.PollWatches(pollCtx, autoworker.PollOptions{
		WatchesPath:    watchesPath,
		RepoDir:        repoDir,
		DryRun:         os.Getenv("PR_WATCH_DRY_RUN") == "1",
		AllowedAuthors: autoworker.ParseAllowedAuthorsEnv(os.Getenv("PR_WATCH_ALLOWED_AUTHORS")),
		GitHubFactory: func(ctx context.Context) (autoworker.PRWatchGitHubClient, error) {
			return newGitHubClient(ctx, repoDir, ghBin)
		},
		CheckQuota: func(ctx context.Context) (*autoworker.QuotaResult, error) {
			return autoworker.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
		},
		Archive: func(ctx context.Context, convID string) error {
			return autoworker.ArchiveConversation(ctx, nil, lsAddr, csrfToken, convID)
		},
		CleanupWorktree: autoworker.CleanupWorktree,
		SendMessage: func(ctx context.Context, convID, prompt string) error {
			return autoworker.SendAgentMessage(ctx, repoDir, agentAPIBin, model, convID, prompt)
		},
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
}

func runPRReviewGateCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-gate", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return errors.New("usage: autoworker pr-review-gate [--repo <dir>] -- <cmd...>")
	}

	homeDir, repoDir, pinned, err := loadAndApplyPinnedReviewerConfig(*repoFlag)
	if err != nil {
		return err
	}
	// Load only allowlisted non-privileged defaults from repo automation.env (ignoring ENV_FILE), then re-apply pinned keys.
	if err := autoworker.LoadNonPrivilegedAutomationEnv(repoDir, nonPrivilegedReviewerGateEnvKeys); err != nil {
		return err
	}
	if pinned.Exists {
		if err := autoworker.ApplyPinnedEnv(pinned.Vars, privilegedReviewerEnvKeys, os.Setenv, os.Unsetenv); err != nil {
			return err
		}
	}
	if err := os.Chdir(repoDir); err != nil {
		return fmt.Errorf("chdir %s: %w", repoDir, err)
	}
	if paused, err := autoworker.CheckPauseNotice(autoworker.DefaultPausePath(repoDir), "pr-review-gate", time.Now(), os.Stdout); err != nil {
		return err
	} else if paused {
		return nil
	}

	min5h, minWeekly, err := loadQuotaThresholds()
	if err != nil {
		return err
	}
	maxRounds, err := autoworker.ParsePositiveIntEnv("MAX_REVIEW_ROUNDS", autoworker.DefaultMaxReviewRounds)
	if err != nil {
		return err
	}
	maxAttempts, err := autoworker.ParsePositiveIntEnv("MAX_REVIEW_ATTEMPTS", autoworker.DefaultMaxReviewAttempts)
	if err != nil {
		return err
	}
	reviewMode, err := autoworker.ParseReviewModeEnv("PR_REVIEW_MODE")
	if err != nil {
		return err
	}

	ghBin := envOrDefault("GH_BIN", autoworker.DefaultGHBin)
	agyBin := envOrDefault("AGY_BIN", autoworker.DefaultAgyBin(homeDir))
	reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, ".review-panel", "pr-reviews.json"))
	lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	warnMissingArchiveEnv("pr-review-gate", lsAddr, csrfToken)

	gateCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	owner, repo, err := autoworker.ResolveRepoSlug(gateCtx, repoDir)
	if err != nil {
		return err
	}

	var inspectConv func(ctx context.Context, convID string) (*autoworker.ConversationInfo, error)
	if lsAddr != "" && csrfToken != "" {
		inspectConv = func(ctx context.Context, convID string) (*autoworker.ConversationInfo, error) {
			return autoworker.GetConversation(ctx, nil, lsAddr, csrfToken, convID)
		}
	}

	launchArgs, shouldLaunch, err := autoworker.RunPRReviewGate(gateCtx, autoworker.PRReviewGateOptions{
		ReviewsPath:       reviewsPath,
		RepoDir:           repoDir,
		RepoOwner:         owner,
		AllowedAuthors:    autoworker.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")),
		MaxRounds:         maxRounds,
		MaxLaunchAttempts: maxAttempts,
		Mode:              reviewMode,
		DryRun:            os.Getenv("PR_REVIEW_DRY_RUN") == "1",
		GitHubFactory: func(ctx context.Context) (autoworker.PRReviewGitHubClient, error) {
			token, err := autoworker.ResolveGitHubToken(ctx, ghBin)
			if err != nil {
				return nil, err
			}
			return &autoworker.GitHubClient{
				Owner: owner,
				Repo:  repo,
				Token: token,
			}, nil
		},
		CheckQuota: func(ctx context.Context) (*autoworker.QuotaResult, error) {
			return autoworker.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
		},
		Archive: func(ctx context.Context, convID string) error {
			return autoworker.ArchiveConversation(ctx, nil, lsAddr, csrfToken, convID)
		},
		InspectConversation: inspectConv,
		CmdArgs:             cmdArgs,
		Stdout:              os.Stdout,
		Stderr:              os.Stderr,
	})
	cancel()
	if err != nil && !shouldLaunch {
		return err
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: pr-review-gate: %v\n", err)
	}
	if !shouldLaunch {
		return nil
	}
	return execCommand(launchArgs)
}

func runPRReviewDeferBlackoutCmd(args []string) error {
	fs := flag.NewFlagSet("pr-review-defer-blackout", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Optional pull request number whose in-flight attempt should be rolled back")
	headSHA := fs.String("head-sha", "", "PR head SHA matching the in-flight attempt (7-40 hex chars; required when --pr > 0)")
	untilRaw := fs.String("until", "", "Optional RFC3339 blackout end time (clamped to [15m, 12h])")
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

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}
	var until time.Time
	if s := strings.TrimSpace(*untilRaw); s != "" {
		until, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return fmt.Errorf("invalid --until %q (expected RFC3339): %w", s, err)
		}
	}
	reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, ".review-panel", "pr-reviews.json"))
	effective, rolledBack, deferCount, err := autoworker.DeferReviewBlackout(reviewsPath, *prNum, *headSHA, until, time.Now())
	if err != nil {
		return err
	}
	rollbackNote := "no matching in-flight attempt rolled back"
	if rolledBack {
		rollbackNote = fmt.Sprintf("PR #%d attempt rolled back", *prNum)
	}
	if deferCount >= autoworker.DefaultMaxConsecutiveBlackoutDeferrals {
		fmt.Fprintf(os.Stderr, "warn: pr-review-defer-blackout: reached consecutive deferral limit (%d/%d)\n", deferCount, autoworker.DefaultMaxConsecutiveBlackoutDeferrals)
	}
	fmt.Printf("pr-review: deferred for show-day blackout until %s (%s, consecutive=%d/%d)\n", effective.Format(time.RFC3339), rollbackNote, deferCount, autoworker.DefaultMaxConsecutiveBlackoutDeferrals)
	return nil
}

func runPRReviewRegisterCmd(args []string) error {
	fs := flag.NewFlagSet("pr-review-register", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	headSHA := fs.String("head-sha", "", "Reviewed PR head commit SHA")
	round := fs.Int("round", 1, "Review round number")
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

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}

	convID := envOrDefault("CONVERSATION_ID", os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	if convID == "" {
		fmt.Fprintln(os.Stderr, "warn: pr-review-register: CONVERSATION_ID/ANTIGRAVITY_CONVERSATION_ID not set; saving review state without conversation ID.")
	}
	reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, ".review-panel", "pr-reviews.json"))

	entry, err := autoworker.RegisterReview(reviewsPath, *prNum, *headSHA, *round, convID)
	if err != nil {
		return err
	}
	fmt.Printf("pr-review: registered PR #%d (head=%s, round=%d) -> %s\n", entry.PR, entry.HeadSHA, entry.Round, entry.ConversationID)
	return nil
}

func runPRReviewLabelCmd(ctx context.Context, name string, args []string, claim bool) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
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

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}
	ghBin := envOrDefault("GH_BIN", autoworker.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	gh, err := newGitHubClient(opCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	if claim {
		allowed := autoworker.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS"))
		if err := autoworker.ClaimPRReview(opCtx, gh, *prNum, gh.Owner, allowed); err != nil {
			return err
		}
		if convID := envOrDefault("CONVERSATION_ID", os.Getenv("ANTIGRAVITY_CONVERSATION_ID")); convID != "" {
			reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, ".review-panel", "pr-reviews.json"))
			if attachErr := autoworker.AttachReviewConversation(reviewsPath, *prNum, convID); attachErr != nil {
				fmt.Fprintf(os.Stderr, "warn: pr-review-claim: attach conversation ID for PR #%d: %v\n", *prNum, attachErr)
			}
		}
		fmt.Printf("pr-review: claimed PR #%d (%s)\n", *prNum, autoworker.LabelReviewInProgress)
		return nil
	}
	if err := autoworker.ReleasePRReview(opCtx, gh, *prNum); err != nil {
		return err
	}
	fmt.Printf("pr-review: released PR #%d (%s)\n", *prNum, autoworker.LabelReviewInProgress)
	return nil
}

func runPRReviewCheckoutCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-checkout", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	headSHA := fs.String("head-sha", "", "PR head commit SHA")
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

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}
	wtPath, err := autoworker.CheckoutReviewWorktree(ctx, repoDir, *prNum, *headSHA, os.Stderr)
	if err != nil {
		return err
	}
	fmt.Println(wtPath)
	return nil
}

func runPRReviewCleanupCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-cleanup", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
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
	if *prNum <= 0 {
		return fmt.Errorf("invalid pr number: %d", *prNum)
	}

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}
	autoworker.CleanupReviewWorktree(ctx, repoDir, *prNum, os.Stderr)
	fmt.Printf("pr-review: cleaned up review worktree for PR #%d\n", *prNum)
	return nil
}

func runPRReviewSubmitCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-submit", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	headSHA := fs.String("head-sha", "", "Reviewed PR head commit SHA")
	round := fs.Int("round", 1, "Review round number")
	verdict := fs.String("verdict", "", "Review verdict: approve, comment, or request-changes")
	bodyText := fs.String("body", "", "Review summary body (mutually exclusive with --body-file)")
	bodyFile := fs.String("body-file", "", "Path to review summary body file inside scratch dir (<=256 KiB, mutually exclusive with --body)")
	commentsFile := fs.String("comments-file", "", `Optional JSON array file inside scratch dir (<=256 KiB) with items [{"path":"...","line":1,"side":"RIGHT","body":"..."}]`)
	replaceDraft := fs.Bool("replace-draft", false, "In draft mode, delete and replace an existing PENDING draft review owned by the authenticated user")
	jsonOut := fs.Bool("json", false, "Emit JSON result including review and inline comment html_url links")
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

	hasBody := strings.TrimSpace(*bodyText) != ""
	hasBodyFile := strings.TrimSpace(*bodyFile) != ""
	if hasBody == hasBodyFile {
		return errors.New("supply exactly one of --body or --body-file")
	}

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}
	reviewMode, err := autoworker.ParseReviewModeEnv("PR_REVIEW_MODE")
	if err != nil {
		return err
	}
	if reviewMode == "artifact" {
		return errors.New("PR_REVIEW_MODE=artifact prohibits posting GitHub reviews")
	}

	scratchRoots := allowedReviewScratchRoots(repoDir)
	body := *bodyText
	if hasBodyFile {
		raw, err := autoworker.ReadBoundedScratchFile(scratchRoots, *bodyFile, autoworker.DefaultMaxReviewPayloadBytes)
		if err != nil {
			return fmt.Errorf("read body-file: %w", err)
		}
		body = string(raw)
	}
	var comments []autoworker.PullReviewCommentInput
	if strings.TrimSpace(*commentsFile) != "" {
		raw, err := autoworker.ReadBoundedScratchFile(scratchRoots, *commentsFile, autoworker.DefaultMaxReviewPayloadBytes)
		if err != nil {
			return fmt.Errorf("read comments-file: %w", err)
		}
		if err := json.Unmarshal(raw, &comments); err != nil {
			return fmt.Errorf("parse comments-file %s: %w", *commentsFile, err)
		}
	}

	ghBin := envOrDefault("GH_BIN", autoworker.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	gh, err := newGitHubClient(opCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	res, err := autoworker.SubmitPRReview(opCtx, gh, autoworker.SubmitPRReviewOptions{
		PRNum:          *prNum,
		HeadSHA:        *headSHA,
		Round:          *round,
		Mode:           reviewMode,
		Verdict:        *verdict,
		Body:           body,
		Comments:       comments,
		ReplaceDraft:   *replaceDraft,
		RepoOwner:      gh.Owner,
		AllowedAuthors: autoworker.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")),
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	if !res.Posted {
		urlNote := ""
		if res.HTMLURL != "" {
			urlNote = " " + res.HTMLURL
		}
		fmt.Printf("pr-review: deferred PR #%d (existing PENDING draft review #%d)%s; do NOT call pr-review-register.\n", *prNum, res.DeferredPendingID, urlNote)
		return nil
	}
	urlNote := ""
	if res.HTMLURL != "" {
		urlNote = " " + res.HTMLURL
	}
	fmt.Printf("pr-review: submitted PR #%d review #%d (event=%s)%s\n", *prNum, res.ReviewID, res.Event, urlNote)
	if res.CommentsWarning != "" {
		fmt.Fprintf(os.Stderr, "warn: pr-review-submit: created review #%d, but failed to fetch comment URLs: %s\n", res.ReviewID, res.CommentsWarning)
	}
	for _, c := range res.Comments {
		line := c.Line
		if line == 0 {
			line = c.OriginalLine
		}
		if c.HTMLURL != "" {
			fmt.Printf("  - %s:%d -> %s\n", c.Path, line, c.HTMLURL)
		}
	}
	return nil
}

func runPRReviewPublishCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-publish", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	reviewID := fs.Int64("review-id", 0, "Optional PENDING draft review ID to publish (defaults to authenticated user's PENDING draft)")
	verdict := fs.String("verdict", "", "Review verdict: approve, comment, or request-changes")
	bodyText := fs.String("body", "", "Optional replacement review summary body (mutually exclusive with --body-file)")
	bodyFile := fs.String("body-file", "", "Optional path to replacement review summary body file inside scratch dir (<=256 KiB, mutually exclusive with --body)")
	headSHA := fs.String("head-sha", "", "Optional reviewed PR head commit SHA (inferred from draft marker or PR head when omitted)")
	round := fs.Int("round", 0, "Optional review round number (inferred from draft marker or 1 when omitted)")
	jsonOut := fs.Bool("json", false, "Emit JSON result including published review html_url")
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

	hasBody := strings.TrimSpace(*bodyText) != ""
	hasBodyFile := strings.TrimSpace(*bodyFile) != ""
	if hasBody && hasBodyFile {
		return errors.New("supply at most one of --body or --body-file")
	}

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}
	reviewMode, err := autoworker.ParseReviewModeEnv("PR_REVIEW_MODE")
	if err != nil {
		return err
	}
	if reviewMode == "artifact" {
		return errors.New("PR_REVIEW_MODE=artifact prohibits publishing GitHub reviews")
	}

	body := *bodyText
	if hasBodyFile {
		raw, err := autoworker.ReadBoundedScratchFile(allowedReviewScratchRoots(repoDir), *bodyFile, autoworker.DefaultMaxReviewPayloadBytes)
		if err != nil {
			return fmt.Errorf("read body-file: %w", err)
		}
		body = string(raw)
	}

	ghBin := envOrDefault("GH_BIN", autoworker.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	gh, err := newGitHubClient(opCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	res, err := autoworker.PublishPendingPRReview(opCtx, gh, autoworker.PublishPRReviewOptions{
		PRNum:          *prNum,
		ReviewID:       *reviewID,
		HeadSHA:        *headSHA,
		Round:          *round,
		Mode:           reviewMode,
		Verdict:        *verdict,
		Body:           body,
		RepoOwner:      gh.Owner,
		AllowedAuthors: autoworker.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")),
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	urlNote := ""
	if res.HTMLURL != "" {
		urlNote = " " + res.HTMLURL
	}
	fmt.Printf("pr-review: published PR #%d review #%d (event=%s)%s\n", *prNum, res.ReviewID, res.Event, urlNote)
	return nil
}

func resolveFleetRepo(ctx context.Context, repoFlag string) (string, string, error) {
	homeDir := augmentProcessPath()
	var pinnedRepo string
	if exePath, err := os.Executable(); err == nil {
		if pinned, perr := autoworker.LoadPinnedConfigNearExecutable(exePath); perr == nil && pinned.Exists {
			pinnedRepo = pinned.Vars["PINNED_REPO_DIR"]
		}
	}
	repoDir, err := autoworker.InferRepoDir(ctx, repoFlag, pinnedRepo, os.Getenv("REPO_DIR"), "")
	if err != nil {
		return "", "", err
	}
	return homeDir, repoDir, nil
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parsePRCSV(raw string) ([]int, error) {
	parts := splitCSV(raw)
	if len(parts) == 0 {
		return nil, nil
	}
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid PR number %q in --pr", p)
		}
		nums = append(nums, n)
	}
	return nums, nil
}

func runFleetCmd(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: autoworker fleet <status|broadcast|pause|resume> [options]")
	}
	switch args[0] {
	case "status":
		return runFleetStatusCmd(ctx, args[1:])
	case "broadcast":
		return runFleetBroadcastCmd(ctx, args[1:])
	case "pause":
		return runFleetPauseCmd(ctx, args[1:])
	case "resume":
		return runFleetResumeCmd(ctx, args[1:])
	default:
		return fmt.Errorf("unknown fleet subcommand %q (expected status, broadcast, pause, or resume)", args[0])
	}
}

func runFleetStatusCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fleet status", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory (auto-inferred when omitted)")
	group := fs.String("group", "all", "Target group: all, reviewers, or workers")
	noLS := fs.Bool("no-ls", false, "Skip live Language Server GetConversation lookups")
	jsonOut := fs.Bool("json", false, "Emit JSON status report")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}

	_, repoDir, err := resolveFleetRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	opCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	status, err := autoworker.CollectFleetStatus(opCtx, autoworker.FleetStatusOptions{
		RepoDir:         repoDir,
		ReviewsPath:     envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, ".review-panel", "pr-reviews.json")),
		WatchesPath:     envOrDefault("WATCHES_FILE", filepath.Join(repoDir, ".review-panel", "pr-watches.json")),
		PausePath:       autoworker.DefaultPausePath(repoDir),
		CallerProjectID: os.Getenv("ANTIGRAVITY_PROJECT_ID"),
		Group:           *group,
		SkipLS:          *noLS,
		LSAddr:          strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS")),
		CSRFToken:       strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN")),
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(status)
	}

	pauseLabel := "no"
	if status.Paused {
		pauseLabel = "YES"
		if status.Pause != nil && status.Pause.Reason != "" {
			pauseLabel += " (" + status.Pause.Reason + ")"
		}
	}
	fmt.Printf("fleet: repo=%s paused=%s", status.RepoDir, pauseLabel)
	if status.CallerProjectID != "" {
		fmt.Printf(" project=%s", status.CallerProjectID)
	}
	if status.BlackoutUntil != "" {
		fmt.Printf(" blackout_until=%s", status.BlackoutUntil)
	}
	fmt.Println()
	if status.LSWarning != "" {
		fmt.Fprintf(os.Stderr, "warn: %s\n", status.LSWarning)
	}
	if len(status.Members) == 0 {
		fmt.Println("  (no tracked conversations)")
		return nil
	}
	for _, m := range status.Members {
		state := m.RunState
		if state == "" {
			state = m.ReviewStatus
		}
		if state == "" {
			state = "-"
		}
		if m.LookupError != "" {
			state += " [ls_err: " + m.LookupError + "]"
		}
		archived := ""
		if m.Archived {
			archived = " [archived]"
		}
		extra := ""
		if m.Group == "reviewer" {
			extra = fmt.Sprintf(" round=%d", m.Round)
		} else if m.Issue > 0 {
			extra = fmt.Sprintf(" issue=#%d", m.Issue)
		}
		fmt.Printf("  %-8s PR #%-4d %s  state=%s%s%s\n", m.Group, m.PR, m.ConversationID, state, extra, archived)
	}
	return nil
}

func runFleetBroadcastCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fleet broadcast", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory (auto-inferred when omitted)")
	group := fs.String("group", "all", "Target group: all, reviewers, or workers")
	prCSV := fs.String("pr", "", "Optional comma-separated PR numbers to target")
	statusFilter := fs.String("status", "", "Optional status filter (e.g. running, idle, completed, launched)")
	excludeCSV := fs.String("exclude", "", "Optional comma-separated conversation IDs to exclude")
	includeSelf := fs.Bool("include-self", false, "Allow sending to ANTIGRAVITY_CONVERSATION_ID")
	includeArchived := fs.Bool("include-archived", false, "Include archived conversations")
	title := fs.String("title", "", "Optional message title")
	message := fs.String("message", "", "Message content to broadcast")
	asUser := fs.Bool("as-user", false, "Pass --as-user to agentapi send-message (sidecar-only)")
	model := fs.String("model", "", "Optional model flag when --as-user is set")
	dryRun := fs.Bool("dry-run", false, "Preview matched targets without sending")
	jsonOut := fs.Bool("json", false, "Emit JSON broadcast result")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}

	prFilter, err := parsePRCSV(*prCSV)
	if err != nil {
		return err
	}
	excludeIDs := splitCSV(*excludeCSV)
	if !*includeSelf {
		if selfID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID")); selfID != "" {
			excludeIDs = append(excludeIDs, selfID)
		}
	}

	homeDir, repoDir, err := resolveFleetRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	skipLS := lsAddr == "" || csrfToken == ""

	opCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	status, err := autoworker.CollectFleetStatus(opCtx, autoworker.FleetStatusOptions{
		RepoDir:         repoDir,
		ReviewsPath:     envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, ".review-panel", "pr-reviews.json")),
		WatchesPath:     envOrDefault("WATCHES_FILE", filepath.Join(repoDir, ".review-panel", "pr-watches.json")),
		PausePath:       autoworker.DefaultPausePath(repoDir),
		CallerProjectID: os.Getenv("ANTIGRAVITY_PROJECT_ID"),
		Group:           *group,
		SkipLS:          skipLS,
		LSAddr:          lsAddr,
		CSRFToken:       csrfToken,
	})
	if err != nil {
		return err
	}

	agentAPIBin := envOrDefault("AGENTAPI_BIN", autoworker.DefaultAgentAPIBin(homeDir))
	res, err := autoworker.BroadcastFleet(opCtx, autoworker.FleetBroadcastOptions{
		Members:         status.Members,
		Group:           *group,
		PRFilter:        prFilter,
		StatusFilter:    *statusFilter,
		ExcludeConvIDs:  excludeIDs,
		IncludeArchived: *includeArchived,
		Title:           *title,
		Message:         *message,
		DryRun:          *dryRun,
		Send: func(ctx context.Context, convID, title, msg string) error {
			return autoworker.SendFleetMessage(ctx, repoDir, agentAPIBin, title, convID, msg, *asUser, *model)
		},
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	if res.DryRun {
		fmt.Printf("fleet broadcast: DRY_RUN (%d target(s))\n", len(res.Targets))
	} else {
		fmt.Printf("fleet broadcast: sent=%d failed=%d total=%d\n", res.Sent, res.Failed, len(res.Targets))
	}
	for _, t := range res.Targets {
		if t.Error != "" {
			fmt.Printf("  %-8s PR #%-4d %s  %s (%s)\n", t.Group, t.PR, t.ConversationID, t.Status, t.Error)
		} else {
			fmt.Printf("  %-8s PR #%-4d %s  %s\n", t.Group, t.PR, t.ConversationID, t.Status)
		}
	}
	if res.Failed > 0 {
		return fmt.Errorf("%d broadcast target(s) failed", res.Failed)
	}
	return nil
}

func runFleetPauseCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fleet pause", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory (auto-inferred when omitted)")
	reason := fs.String("reason", "", "Reason for pausing automation")
	untilRaw := fs.String("until", "", "Optional RFC3339 auto-resume timestamp")
	jsonOut := fs.Bool("json", false, "Emit JSON pause state")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}

	var until time.Time
	if s := strings.TrimSpace(*untilRaw); s != "" {
		var err error
		until, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return fmt.Errorf("invalid --until %q (expected RFC3339): %w", s, err)
		}
	}
	_, repoDir, err := resolveFleetRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	st, err := autoworker.SetPauseState(autoworker.DefaultPausePath(repoDir), *reason, until, os.Getenv("ANTIGRAVITY_CONVERSATION_ID"), time.Now())
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	fmt.Printf("fleet: paused %s", repoDir)
	if st.Reason != "" {
		fmt.Printf(" (%s)", st.Reason)
	}
	if st.Until != "" {
		fmt.Printf(" until %s", st.Until)
	}
	fmt.Println()
	return nil
}

func runFleetResumeCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fleet resume", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory (auto-inferred when omitted)")
	jsonOut := fs.Bool("json", false, "Emit JSON resume result")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}

	_, repoDir, err := resolveFleetRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	wasPaused, err := autoworker.ClearPauseState(autoworker.DefaultPausePath(repoDir))
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			RepoDir   string `json:"repo_dir"`
			Paused    bool   `json:"paused"`
			WasPaused bool   `json:"was_paused"`
		}{RepoDir: repoDir, Paused: false, WasPaused: wasPaused})
	}
	if wasPaused {
		fmt.Printf("fleet: resumed %s\n", repoDir)
	} else {
		fmt.Printf("fleet: %s was not paused\n", repoDir)
	}
	return nil
}
