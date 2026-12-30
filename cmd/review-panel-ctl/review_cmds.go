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
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"review-panel/internal/ctl"
)

const (
	archiveSweepTimeout = 20 * time.Second
	prReviewLaunchTimeout       = 60 * time.Second
	prReviewBatchTimeout        = (ctl.DefaultMaxReReviewsPerTick + 1) * prReviewLaunchTimeout
)

func runPRReviewLaunches(ctx context.Context, repoDir string, launches []ctl.ReviewLaunchPlan, gateErr error, stdout, stderr io.Writer) error {
	var launchErrs []error
	if gateErr != nil {
		launchErrs = append(launchErrs, gateErr)
	}
	if len(launches) == 0 {
		return errors.Join(launchErrs...)
	}
	rollbackLaunch := func(i int, plan ctl.ReviewLaunchPlan) {
		if plan.Rollback == nil {
			return
		}
		if rbErr := plan.Rollback(); rbErr != nil {
			fmt.Fprintf(stderr, "warn: pr-review-gate: rollback failed for launch %d/%d: %v\n", i+1, len(launches), rbErr)
		}
	}
	batchCtx, batchCancel := context.WithTimeout(ctx, prReviewBatchTimeout)
	defer batchCancel()
	for i, plan := range launches {
		if len(plan.Args) == 0 {
			continue
		}
		if err := batchCtx.Err(); err != nil {
			rollbackLaunch(i, plan)
			launchErrs = append(launchErrs, fmt.Errorf("launch %d/%d skipped: %w", i+1, len(launches), err))
			for j := i + 1; j < len(launches); j++ {
				rollbackLaunch(j, launches[j])
			}
			break
		}
		runCtx, runCancel := context.WithTimeout(batchCtx, prReviewLaunchTimeout)
		cmd := exec.CommandContext(runCtx, plan.Args[0], plan.Args[1:]...)
		cmd.Dir = repoDir
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		runErr := cmd.Run()
		runCancel()
		if runErr != nil {
			rollbackLaunch(i, plan)
			launchErrs = append(launchErrs, fmt.Errorf("launch %d/%d: %w", i+1, len(launches), runErr))
		}
	}
	return errors.Join(launchErrs...)
}

func newPRReviewGateLSCallbacks(lsAddr, csrfToken string, dryRun bool, httpClient *http.Client) (func(context.Context, string) (*ctl.ConversationInfo, error), func(context.Context) (*ctl.ArchiveSweepResult, error)) {
	addr := strings.TrimSpace(lsAddr)
	csrf := strings.TrimSpace(csrfToken)
	if addr == "" || csrf == "" {
		return nil, nil
	}
	inspectConv := func(ctx context.Context, convID string) (*ctl.ConversationInfo, error) {
		return ctl.GetConversation(ctx, httpClient, addr, csrf, convID)
	}
	archiveSweep := func(ctx context.Context) (*ctl.ArchiveSweepResult, error) {
		sweepCtx, cancel := context.WithTimeout(ctx, archiveSweepTimeout)
		defer cancel()
		return ctl.SweepAutoArchiveConversations(sweepCtx, ctl.ArchiveSweepOptions{
			HTTPClient: httpClient,
			LSAddr:     addr,
			CSRFToken:  csrf,
			DryRun:     dryRun,
		})
	}
	return inspectConv, archiveSweep
}

func tagClaimedReviewConversation(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, convID string, prNum int, stderr io.Writer) {
	addr := strings.TrimSpace(lsAddr)
	csrf := strings.TrimSpace(csrfToken)
	cid := strings.TrimSpace(convID)
	if addr == "" || csrf == "" || cid == "" {
		return
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if tagErr := ctl.TagAutoReviewConversation(ctx, httpClient, addr, csrf, cid); tagErr != nil {
		fmt.Fprintf(stderr, "warn: pr-review-claim: tag auto conversation %s for PR #%d: %v\n", cid, prNum, tagErr)
	}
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
		return errors.New("usage: review-panel-ctl pr-review-gate [--repo <dir>] -- <cmd...>")
	}

	homeDir, repoDir, err := loadPinnedRoleConfig(*repoFlag, ctl.RolePRReviewer, roleConfigOptions{nonPrivKeys: nonPrivilegedReviewerGateEnvKeys, loadUnpinnedQuota: true, chdir: true})
	if err != nil {
		return err
	}
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, stateDir, "pr-reviews.json"))
	dryRun := os.Getenv("PR_REVIEW_DRY_RUN") == "1"
	return runWithCLIRoleLock(filepath.Dir(reviewsPath), ctl.RolePRReviewer, "pr-review-gate: another run is already in progress; skipping.", dryRun, os.Stdout, func() error {
		pausePath, err := ctl.PausePath(repoDir, stateDir)
		if err != nil {
			return err
		}
		if paused, err := ctl.CheckPauseNotice(pausePath, "pr-review-gate", time.Now(), os.Stdout); err != nil {
			return err
		} else if paused {
			return nil
		}

		min5h, minWeekly, err := loadQuotaThresholds()
		if err != nil {
			return err
		}
		maxRounds, err := ctl.ParsePositiveIntEnv("MAX_REVIEW_ROUNDS", ctl.DefaultMaxReviewRounds)
		if err != nil {
			return err
		}
		maxAttempts, err := ctl.ParsePositiveIntEnv("MAX_REVIEW_ATTEMPTS", ctl.DefaultMaxReviewAttempts)
		if err != nil {
			return err
		}
		maxPending, err := ctl.ParseNonNegativeIntEnv("MAX_PENDING_REVIEWS", ctl.DefaultMaxPendingReviews)
		if err != nil {
			return err
		}
		reviewMode, err := ctl.ParseReviewModeEnv("PR_REVIEW_MODE")
		if err != nil {
			return err
		}
		if warn := ctl.ReviewModeDeprecationWarning(reviewMode); warn != "" {
			fmt.Fprintf(os.Stderr, "warn: pr-review-gate: %s\n", warn)
		}

		ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
		agyBin := envOrDefault("AGY_BIN", ctl.DefaultAgyBin(homeDir))
		lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
		csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
		warnMissingLSEnv("pr-review-gate", lsAddr, csrfToken, "conversation liveness inspection and merge/close archiving")

		gateCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()

		owner, repo, err := ctl.ResolveRepoSlug(gateCtx, repoDir)
		if err != nil {
			return err
		}

		gh, actorLogin, err := newGitHubClientWithActor(gateCtx, owner, repo, ghBin)
		if err != nil {
			return err
		}
		allowed := mergeAllowedAuthors(ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")), actorLogin)

		inspectConv, archiveSweep := newPRReviewGateLSCallbacks(lsAddr, csrfToken, dryRun, nil)

		launches, err := ctl.RunPRReviewGateBatchPlan(gateCtx, ctl.PRReviewGateOptions{
			ReviewsPath:          reviewsPath,
			RepoDir:              repoDir,
			StateDir:             stateDir,
			RepoOwner:            owner,
			AllowedAuthors:       allowed,
			Labels:               configuredLabels(),
			AgentMarker:          configuredAgentMarker(),
			ReviewerMarkerPrefix: configuredReviewerMarkerPrefix(),
			ReviewerLogin:        actorLogin,
			MaxRounds:            maxRounds,
			MaxPendingReviews:    maxPending,
			MaxLaunchAttempts:    maxAttempts,
			Mode:                 reviewMode,
			DryRun:               dryRun,
			LockHeld:             !dryRun,
			GitHubFactory: func(context.Context) (ctl.PRReviewGitHubClient, error) {
				return gh, nil
			},
			CheckQuota: func(ctx context.Context) (*ctl.QuotaResult, error) {
				return ctl.CheckQuotaCLI(ctx, agyBin, min5h, minWeekly)
			},
			Archive: func(ctx context.Context, convID string) error {
				return ctl.ArchiveConversation(ctx, nil, lsAddr, csrfToken, convID)
			},
			ArchiveSweep:        archiveSweep,
			InspectConversation: inspectConv,
			CmdArgs:             cmdArgs,
			Stdout:              os.Stdout,
			Stderr:              os.Stderr,
		})
		cancel()
		if err != nil && len(launches) == 0 {
			return err
		}
		return runPRReviewLaunches(ctx, repoDir, launches, err, os.Stdout, os.Stderr)
	})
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
	if os.Getenv("BLACKOUT_ENABLED") != "1" {
		return errors.New("calendar blackout is disabled for this project (BLACKOUT_ENABLED != 1)")
	}
	stateDir, err := configuredStateDir()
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
	reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, stateDir, "pr-reviews.json"))
	effective, rolledBack, deferCount, err := ctl.DeferReviewBlackout(reviewsPath, *prNum, *headSHA, until, time.Now())
	if err != nil {
		return err
	}
	rollbackNote := "no matching in-flight attempt rolled back"
	if rolledBack {
		rollbackNote = fmt.Sprintf("PR #%d attempt rolled back", *prNum)
	}
	if deferCount >= ctl.DefaultMaxConsecutiveBlackoutDeferrals {
		fmt.Fprintf(os.Stderr, "warn: pr-review-defer-blackout: reached consecutive deferral limit (%d/%d)\n", deferCount, ctl.DefaultMaxConsecutiveBlackoutDeferrals)
	}
	fmt.Printf("pr-review: deferred for calendar blackout until %s (%s, consecutive=%d/%d)\n", effective.Format(time.RFC3339), rollbackNote, deferCount, ctl.DefaultMaxConsecutiveBlackoutDeferrals)
	return nil
}

func runPRReviewRegisterCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-register", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	headSHA := fs.String("head-sha", "", "Reviewed PR head commit SHA")
	round := fs.Int("round", 1, "Review round number")
	progress := fs.String("progress", ctl.ReviewProgressProgressing, "Review convergence state: progressing, stalled, or oscillating")
	progressReason := fs.String("progress-reason", "", "Concise rationale when --progress is stalled or oscillating")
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

	normProgress, normReason, err := ctl.NormalizeReviewProgress(*progress, *progressReason)
	if err != nil {
		return err
	}

	repoDir, err := initReviewerActionContext(*repoFlag)
	if err != nil {
		return err
	}
	reviewMode, err := ctl.ParseReviewModeEnv("PR_REVIEW_MODE")
	if err != nil {
		return err
	}
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	convID := envOrDefault("CONVERSATION_ID", os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	if convID == "" {
		fmt.Fprintln(os.Stderr, "warn: pr-review-register: CONVERSATION_ID/ANTIGRAVITY_CONVERSATION_ID not set; saving review state without conversation ID.")
	}
	reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, stateDir, "pr-reviews.json"))

	entry, err := ctl.RegisterReviewWithProgress(reviewsPath, *prNum, *headSHA, *round, convID, normProgress, normReason)
	if err != nil {
		return err
	}
	if ctl.IsReviewStalled(entry.Progress) {
		fmt.Printf("pr-review: registered PR #%d (head=%s, round=%d, progress=%s) -> %s\n", entry.PR, entry.HeadSHA, entry.Round, entry.Progress, entry.ConversationID)
	} else {
		fmt.Printf("pr-review: registered PR #%d (head=%s, round=%d) -> %s\n", entry.PR, entry.HeadSHA, entry.Round, entry.ConversationID)
	}

	if !ctl.IsReviewStalled(normProgress) {
		return nil
	}
	if reviewMode == "artifact" {
		fmt.Fprintf(os.Stderr, "warn: pr-review-register: PR #%d marked %s (%s); skipping GitHub label and comment in PR_REVIEW_MODE=artifact.\n", entry.PR, normProgress, normReason)
		return nil
	}

	ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	gh, actorLogin, err := newGitHubClientForRepo(opCtx, repoDir, ghBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: pr-review-register: PR #%d state saved, but failed to initialize GitHub client for %s escalation: %v\n", entry.PR, normProgress, err)
		return nil
	}
	labels := configuredLabels()
	allowed := mergeAllowedAuthors(ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")), actorLogin)
	res := ctl.EscalateStalledPRReview(opCtx, gh, ctl.EscalateStalledPRReviewOptions{
		PRNum:                 entry.PR,
		HeadSHA:               entry.HeadSHA,
		Round:                 entry.Round,
		Progress:              normProgress,
		ProgressReason:        normReason,
		RepoOwner:             gh.Owner,
		AllowedAuthors:        allowed,
		AgentMarker:           configuredAgentMarker(),
		ReviewerMarkerPrefix:  configuredReviewerMarkerPrefix(),
		LabelNeedsHumanReview: labels.NeedsHumanReview,
	})
	if res.LabelWarning != "" {
		fmt.Fprintf(os.Stderr, "warn: pr-review-register: PR #%d %s\n", entry.PR, res.LabelWarning)
	} else if res.LabelApplied {
		fmt.Printf("pr-review: labeled PR #%d %s (%s)\n", entry.PR, labels.NeedsHumanReview, normProgress)
	}
	if res.CommentWarning != "" {
		fmt.Fprintf(os.Stderr, "warn: pr-review-register: PR #%d %s\n", entry.PR, res.CommentWarning)
	} else if res.CommentPosted {
		fmt.Printf("pr-review: posted %s notice comment on PR #%d\n", normProgress, entry.PR)
	} else if res.CommentSkipped {
		fmt.Printf("pr-review: %s notice comment already present on PR #%d for head %s; skipped\n", normProgress, entry.PR, entry.HeadSHA)
	}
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
	ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	gh, _, err := newGitHubClientForRepo(opCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	labels := configuredLabels()
	if claim {
		allowed := ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS"))
		if err := ctl.ClaimPRReview(opCtx, gh, *prNum, gh.Owner, allowed, labels); err != nil {
			return err
		}
		if convID := envOrDefault("CONVERSATION_ID", os.Getenv("ANTIGRAVITY_CONVERSATION_ID")); convID != "" {
			stateDir, sdErr := configuredStateDir()
			if sdErr != nil {
				fmt.Fprintf(os.Stderr, "warn: pr-review-claim: resolve state dir for PR #%d: %v\n", *prNum, sdErr)
			} else {
				reviewsPath := envOrDefault("REVIEWS_FILE", filepath.Join(repoDir, stateDir, "pr-reviews.json"))
				if attachErr := ctl.AttachReviewConversation(reviewsPath, *prNum, convID); attachErr != nil {
					fmt.Fprintf(os.Stderr, "warn: pr-review-claim: attach conversation ID for PR #%d: %v\n", *prNum, attachErr)
				}
			}
			tagClaimedReviewConversation(opCtx, nil, os.Getenv("ANTIGRAVITY_LS_ADDRESS"), os.Getenv("ANTIGRAVITY_CSRF_TOKEN"), convID, *prNum, os.Stderr)
		}
		fmt.Printf("pr-review: claimed PR #%d (%s)\n", *prNum, labels.ReviewInProgress)
		return nil
	}
	if err := ctl.ReleasePRReview(opCtx, gh, *prNum, labels); err != nil {
		return err
	}
	fmt.Printf("pr-review: released PR #%d (%s)\n", *prNum, labels.ReviewInProgress)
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
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	wtPath, err := ctl.CheckoutReviewWorktree(ctx, repoDir, stateDir, *prNum, *headSHA, os.Stderr)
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
	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	ctl.CleanupReviewWorktree(ctx, repoDir, stateDir, *prNum, os.Stderr)
	fmt.Printf("pr-review: cleaned up review worktree for PR #%d\n", *prNum)
	return nil
}

func runPRReviewSubmitCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-submit", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	headSHA := fs.String("head-sha", "", "Reviewed PR head commit SHA")
	round := fs.Int("round", 1, "Review round number")
	verdict := fs.String("verdict", "", "Review verdict: approve (zero findings/inline comments), comment (non-blocking findings/nits), or request-changes (merge-blocking Critical/High defects)")
	bodyText := fs.String("body", "", "Review summary body (mutually exclusive with --body-file)")
	bodyFile := fs.String("body-file", "", "Path to review summary body file inside scratch dir (<=256 KiB, mutually exclusive with --body)")
	commentsFile := fs.String("comments-file", "", `Optional JSON array file inside scratch dir (<=256 KiB) with items [{"path":"...","line":1,"side":"RIGHT","body":"..."}]`)
	replaceDraft := fs.Bool("replace-draft", false, "(deprecated) In draft mode, delete and replace an existing PENDING draft review owned by the authenticated user")
	confirmInteractive := fs.Bool("confirm-interactive", false, "Allow direct review submission in artifact mode after explicit interactive user confirmation (never pre-granted in artifact sidecars)")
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
	reviewMode, err := ctl.ParseReviewModeEnv("PR_REVIEW_MODE")
	if err != nil {
		return err
	}
	if warn := ctl.ReviewModeDeprecationWarning(reviewMode); warn != "" {
		fmt.Fprintf(os.Stderr, "warn: pr-review-submit: %s\n", warn)
	}
	if reviewMode == "artifact" && !*confirmInteractive {
		return errors.New("PR_REVIEW_MODE=artifact prohibits posting GitHub reviews (pass --confirm-interactive only after explicit user confirmation)")
	}

	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	scratchRoots := allowedReviewScratchRoots(repoDir, stateDir)
	body := *bodyText
	if hasBodyFile {
		raw, err := ctl.ReadBoundedScratchFile(scratchRoots, *bodyFile, ctl.DefaultMaxReviewPayloadBytes)
		if err != nil {
			return fmt.Errorf("read body-file: %w", err)
		}
		body = string(raw)
	}
	var comments []ctl.PullReviewCommentInput
	if strings.TrimSpace(*commentsFile) != "" {
		raw, err := ctl.ReadBoundedScratchFile(scratchRoots, *commentsFile, ctl.DefaultMaxReviewPayloadBytes)
		if err != nil {
			return fmt.Errorf("read comments-file: %w", err)
		}
		if err := json.Unmarshal(raw, &comments); err != nil {
			return fmt.Errorf("parse comments-file %s: %w", *commentsFile, err)
		}
	}

	ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	gh, actorLogin, err := newGitHubClientForRepo(opCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	allowed := mergeAllowedAuthors(ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")), actorLogin)
	labels := configuredLabels()
	res, err := ctl.SubmitPRReview(opCtx, gh, ctl.SubmitPRReviewOptions{
		PRNum:                 *prNum,
		HeadSHA:               *headSHA,
		Round:                 *round,
		Mode:                  reviewMode,
		Verdict:               *verdict,
		Body:                  body,
		Comments:              comments,
		ReplaceDraft:          *replaceDraft,
		ConfirmInteractive:    *confirmInteractive,
		RepoOwner:             gh.Owner,
		AllowedAuthors:        allowed,
		ActorLogin:            actorLogin,
		AgentMarker:           configuredAgentMarker(),
		ReviewerMarkerPrefix:  configuredReviewerMarkerPrefix(),
		LabelNeedsHumanReview: labels.NeedsHumanReview,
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
	if !res.Posted {
		fmt.Printf("pr-review: deferred PR #%d (existing PENDING draft review #%d)%s; do NOT call pr-review-register.\n", *prNum, res.DeferredPendingID, urlNote)
		return nil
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
	verdict := fs.String("verdict", "", "Review verdict: approve (zero findings/inline comments), comment (non-blocking findings/nits), or request-changes (merge-blocking Critical/High defects)")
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
	reviewMode, err := ctl.ParseReviewModeEnv("PR_REVIEW_MODE")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "warn: pr-review-publish: %s\n", ctl.PublishPendingDeprecationWarning)
	if reviewMode == "artifact" {
		return errors.New("PR_REVIEW_MODE=artifact prohibits publishing GitHub reviews")
	}

	stateDir, err := configuredStateDir()
	if err != nil {
		return err
	}
	body := *bodyText
	if hasBodyFile {
		raw, err := ctl.ReadBoundedScratchFile(allowedReviewScratchRoots(repoDir, stateDir), *bodyFile, ctl.DefaultMaxReviewPayloadBytes)
		if err != nil {
			return fmt.Errorf("read body-file: %w", err)
		}
		body = string(raw)
	}

	ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	gh, actorLogin, err := newGitHubClientForRepo(opCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	allowed := mergeAllowedAuthors(ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")), actorLogin)
	labels := configuredLabels()
	res, err := ctl.PublishPendingPRReview(opCtx, gh, ctl.PublishPRReviewOptions{
		PRNum:                 *prNum,
		ReviewID:              *reviewID,
		HeadSHA:               *headSHA,
		Round:                 *round,
		Mode:                  reviewMode,
		Verdict:               *verdict,
		Body:                  body,
		RepoOwner:             gh.Owner,
		AllowedAuthors:        allowed,
		ActorLogin:            actorLogin,
		AgentMarker:           configuredAgentMarker(),
		ReviewerMarkerPrefix:  configuredReviewerMarkerPrefix(),
		LabelNeedsHumanReview: labels.NeedsHumanReview,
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

func runPRReviewMergeCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr-review-merge", flag.ContinueOnError)
	prNum := fs.Int("pr", 0, "Pull request number")
	headSHA := fs.String("head-sha", "", "Reviewed PR head commit SHA (required)")
	method := fs.String("method", ctl.DefaultMergeMethod, "Merge method: squash, merge, or rebase")
	commitTitle := fs.String("commit-title", "", "Optional merge commit title")
	commitMessage := fs.String("commit-message", "", "Optional merge commit message")
	deleteBranch := fs.Bool("delete-branch", true, "Delete same-repo head branch after merge")
	allowPending := fs.Bool("allow-pending", false, "Allow merging while checks are still pending")
	jsonOut := fs.Bool("json", false, "Emit JSON result including deploy_commands")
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
	ghBin := envOrDefault("GH_BIN", ctl.DefaultGHBin)
	opCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	gh, actorLogin, err := newGitHubClientForRepo(opCtx, repoDir, ghBin)
	if err != nil {
		return err
	}
	allowed := mergeAllowedAuthors(ctl.ParseAllowedAuthorsEnv(os.Getenv("PR_REVIEW_ALLOWED_AUTHORS")), actorLogin)
	labels := configuredLabels()
	res, err := ctl.MergePR(opCtx, gh, ctl.MergePROptions{
		PRNum:                 *prNum,
		HeadSHA:               *headSHA,
		Method:                *method,
		CommitTitle:           *commitTitle,
		CommitMessage:         *commitMessage,
		DeleteBranch:          *deleteBranch,
		AllowPending:          *allowPending,
		RepoOwner:             gh.Owner,
		AllowedAuthors:        allowed,
		ActorLogin:            actorLogin,
		LabelReviewInProgress: labels.ReviewInProgress,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	fmt.Printf("pr-review: merged PR #%d via %s (sha=%s)\n", res.PRNum, res.Method, res.MergeSHA)
	if res.BranchDeleted {
		fmt.Printf("branch deleted: %s\n", res.DeletedBranch)
	} else if res.BranchDeleteWarning != "" {
		fmt.Fprintf(os.Stderr, "warn: pr-review-merge: branch deletion failed: %s\n", res.BranchDeleteWarning)
	}
	if res.DeployCheckWarning != "" {
		fmt.Fprintf(os.Stderr, "warn: pr-review-merge: could not inspect PR files for deploy hints: %s\n", res.DeployCheckWarning)
	}
	if len(res.DeployCommands) > 0 {
		fmt.Printf("deploy reminder: run review-panel-ctl deploy-main --repo %s (will pull main and run: %s)\n", repoDir, strings.Join(res.DeployCommands, ", "))
	}
	return nil
}
