package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"review-panel/internal/ctl"
)

type fleetTarget struct {
	HomeDir        string
	RepoDir        string
	StateDir       string
	ReviewsPath    string
	WatchesPath    string
	NeedsHumanPath string
	PausePath      string
}

func buildFleetTarget(homeDir, repoDir, stateDir string, ignoreAmbient bool) (*fleetTarget, error) {
	reviewsPath := filepath.Join(repoDir, stateDir, "pr-reviews.json")
	watchesPath := filepath.Join(repoDir, stateDir, "pr-watches.json")
	needsHumanPath := filepath.Join(repoDir, stateDir, "needs-human.json")
	if !ignoreAmbient {
		reviewsPath = envOrDefault("REVIEWS_FILE", reviewsPath)
		watchesPath = envOrDefault("WATCHES_FILE", watchesPath)
		needsHumanPath = envOrDefault("NEEDS_HUMAN_FILE", needsHumanPath)
	}
	pausePath, err := ctl.PausePath(repoDir, stateDir)
	if err != nil {
		return nil, err
	}
	return &fleetTarget{
		HomeDir:        homeDir,
		RepoDir:        repoDir,
		StateDir:       stateDir,
		ReviewsPath:    reviewsPath,
		WatchesPath:    watchesPath,
		NeedsHumanPath: needsHumanPath,
		PausePath:      pausePath,
	}, nil
}

func resolveFleetTarget(ctx context.Context, repoFlag, projectFlag, registryFlag string) (*fleetTarget, error) {
	homeDir, err := augmentProcessPath()
	if err != nil {
		return nil, err
	}
	pName := strings.TrimSpace(projectFlag)
	rFlag := strings.TrimSpace(repoFlag)
	regFlag := strings.TrimSpace(registryFlag)
	if pName != "" && rFlag != "" {
		return nil, errors.New("--project and --repo are mutually exclusive")
	}
	if regFlag != "" && pName == "" {
		return nil, errors.New("--registry requires --project")
	}

	if pName != "" {
		regPath, err := resolveRegistryPath(regFlag)
		if err != nil {
			return nil, err
		}
		reg, err := ctl.LoadProjectRegistry(regPath)
		if err != nil {
			return nil, err
		}
		proj, err := ctl.ResolveProject(reg, pName, homeDir)
		if err != nil {
			return nil, err
		}
		return buildFleetTarget(homeDir, proj.RepoDir, proj.StateDir, true)
	}

	exePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable path: %w", err)
	}
	pinned, err := ctl.LoadPinnedConfigNearExecutable(exePath)
	if err != nil {
		return nil, err
	}
	var pinnedRepo string
	if pinned.Exists {
		pinnedRepo = pinned.Vars["PINNED_REPO_DIR"]
	}
	repoDir, err := ctl.InferRepoDir(ctx, rFlag, pinnedRepo, os.Getenv("REPO_DIR"), "")
	if err != nil {
		return nil, err
	}

	sameAsPinned := false
	if pinned.Exists && strings.TrimSpace(pinnedRepo) != "" && strings.TrimSpace(repoDir) != "" {
		_, matchErr := ctl.ResolveAuthorizedRepoDir(pinnedRepo, repoDir)
		sameAsPinned = matchErr == nil
	}
	overridingPinned := pinned.Exists && rFlag != "" && !sameAsPinned
	ignoreAmbientFiles := overridingPinned

	stateDir := ""
	if sameAsPinned {
		stateDir = strings.TrimSpace(pinned.Vars["REVIEW_PANEL_CTL_STATE_DIR"])
		if stateDir == "" {
			stateDir = strings.TrimSpace(pinned.Vars["AUTOWORKER_STATE_DIR"])
		}
	}
	if stateDir == "" && !ignoreAmbientFiles {
		stateDir = strings.TrimSpace(os.Getenv("REVIEW_PANEL_CTL_STATE_DIR"))
		if stateDir == "" {
			stateDir = strings.TrimSpace(os.Getenv("AUTOWORKER_STATE_DIR"))
		}
	}
	// Honor non-privileged <repoDir>/.review-panel-ctl.json (or legacy .autoworker.json) state_dir when running without --project or matching pinned state_dir.
	if stateDir == "" {
		rd, err := ctl.LoadRepoDefaults(repoDir)
		if err != nil {
			return nil, err
		}
		if rd != nil && strings.TrimSpace(rd.StateDir) != "" {
			stateDir = strings.TrimSpace(rd.StateDir)
		}
	}
	validStateDir, err := ctl.NormalizeStateDirName(stateDir, ctl.DefaultStateDir)
	if err != nil {
		return nil, err
	}
	return buildFleetTarget(homeDir, repoDir, validStateDir, ignoreAmbientFiles)
}

func formatFleetTargetRef(pr, issue int) string {
	if pr > 0 {
		return fmt.Sprintf("PR #%-4d", pr)
	}
	return fmt.Sprintf("Issue #%-4d", issue)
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
		return errors.New("usage: review-panel-ctl fleet <status|broadcast|pause|resume> [options]")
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
	projectFlag := fs.String("project", "", "Project name from central registry")
	registryFlag := fs.String("registry", "", "Optional path to projects.json registry")
	group := fs.String("group", "all", "Target group: all, reviewers, workers, or needs-human")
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

	target, err := resolveFleetTarget(ctx, *repoFlag, *projectFlag, *registryFlag)
	if err != nil {
		return err
	}
	opCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	status, err := ctl.CollectFleetStatus(opCtx, ctl.FleetStatusOptions{
		RepoDir:         target.RepoDir,
		StateDir:        target.StateDir,
		ReviewsPath:     target.ReviewsPath,
		WatchesPath:     target.WatchesPath,
		NeedsHumanPath:  target.NeedsHumanPath,
		PausePath:       target.PausePath,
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
		} else if m.Group == "worker" && m.Issue > 0 {
			extra = fmt.Sprintf(" issue=#%d", m.Issue)
		}
		fmt.Printf("  %-11s %s %s  state=%s%s%s\n", m.Group, formatFleetTargetRef(m.PR, m.Issue), m.ConversationID, state, extra, archived)
	}
	return nil
}

func runFleetBroadcastCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fleet broadcast", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root directory (auto-inferred when omitted)")
	projectFlag := fs.String("project", "", "Project name from central registry")
	registryFlag := fs.String("registry", "", "Optional path to projects.json registry")
	group := fs.String("group", "all", "Target group: all, reviewers, workers, or needs-human")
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

	target, err := resolveFleetTarget(ctx, *repoFlag, *projectFlag, *registryFlag)
	if err != nil {
		return err
	}
	lsAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	csrfToken := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	skipLS := lsAddr == "" || csrfToken == ""

	opCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	status, err := ctl.CollectFleetStatus(opCtx, ctl.FleetStatusOptions{
		RepoDir:         target.RepoDir,
		StateDir:        target.StateDir,
		ReviewsPath:     target.ReviewsPath,
		WatchesPath:     target.WatchesPath,
		NeedsHumanPath:  target.NeedsHumanPath,
		PausePath:       target.PausePath,
		CallerProjectID: os.Getenv("ANTIGRAVITY_PROJECT_ID"),
		Group:           *group,
		SkipLS:          skipLS,
		LSAddr:          lsAddr,
		CSRFToken:       csrfToken,
	})
	if err != nil {
		return err
	}

	agentAPIBin := envOrDefault("AGENTAPI_BIN", ctl.DefaultAgentAPIBin(target.HomeDir))
	res, err := ctl.BroadcastFleet(opCtx, ctl.FleetBroadcastOptions{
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
			return ctl.SendFleetMessage(ctx, target.RepoDir, agentAPIBin, title, convID, msg, *asUser, *model)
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
			fmt.Printf("  %-11s %s %s  %s (%s)\n", t.Group, formatFleetTargetRef(t.PR, t.Issue), t.ConversationID, t.Status, t.Error)
		} else {
			fmt.Printf("  %-11s %s %s  %s\n", t.Group, formatFleetTargetRef(t.PR, t.Issue), t.ConversationID, t.Status)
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
	projectFlag := fs.String("project", "", "Project name from central registry")
	registryFlag := fs.String("registry", "", "Optional path to projects.json registry")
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
	target, err := resolveFleetTarget(ctx, *repoFlag, *projectFlag, *registryFlag)
	if err != nil {
		return err
	}
	st, err := ctl.SetPauseState(target.PausePath, *reason, until, os.Getenv("ANTIGRAVITY_CONVERSATION_ID"), time.Now())
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	fmt.Printf("fleet: paused %s", target.RepoDir)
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
	projectFlag := fs.String("project", "", "Project name from central registry")
	registryFlag := fs.String("registry", "", "Optional path to projects.json registry")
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

	target, err := resolveFleetTarget(ctx, *repoFlag, *projectFlag, *registryFlag)
	if err != nil {
		return err
	}
	wasPaused, err := ctl.ClearPauseState(target.PausePath)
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
		}{RepoDir: target.RepoDir, Paused: false, WasPaused: wasPaused})
	}
	if wasPaused {
		fmt.Printf("fleet: resumed %s\n", target.RepoDir)
	} else {
		fmt.Printf("fleet: %s was not paused\n", target.RepoDir)
	}
	return nil
}
