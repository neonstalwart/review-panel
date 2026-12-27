package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"review-panel/internal/ctl"
)

func runDeployMainCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("deploy-main", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository root checkout directory (must be clean and on main)")
	commandsCSV := fs.String("commands", "", "Optional comma-separated pinned deploy commands (./install.sh,./scripts/install_automation.sh)")
	allFlag := fs.Bool("all", false, "Run all pinned deploy commands (./install.sh and ./scripts/install_automation.sh)")
	skipTests := fs.Bool("skip-tests", false, "Skip ./scripts/test.sh before executing deploy commands")
	dryRun := fs.Bool("dry-run", false, "Verify root/main/clean/ownership guards without pulling or executing scripts")
	jsonOut := fs.Bool("json", false, "Emit JSON result")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}

	homeDir, err := augmentProcessPath()
	if err != nil {
		return err
	}
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	pinned, err := ctl.LoadPinnedConfigNearExecutable(exePath)
	if err != nil {
		return err
	}

	var repoDir string
	if pinned.Exists {
		pinnedRepo := strings.TrimSpace(pinned.Vars["PINNED_REPO_DIR"])
		if pinnedRepo == "" {
			return fmt.Errorf("pinned config %s is missing PINNED_REPO_DIR", pinned.Path)
		}
		requested := strings.TrimSpace(*repoFlag)
		if requested == "" {
			requested = strings.TrimSpace(os.Getenv("REPO_DIR"))
		}
		repoDir, err = ctl.ResolveAuthorizedRepoDir(pinnedRepo, requested)
		if err != nil {
			return err
		}
	} else {
		rawRepo := strings.TrimSpace(*repoFlag)
		if rawRepo == "" {
			rawRepo = strings.TrimSpace(os.Getenv("REPO_DIR"))
		}
		if rawRepo == "" {
			rawRepo, err = os.Getwd()
			if err != nil {
				return fmt.Errorf("resolve working directory: %w", err)
			}
		}
		repoDir, err = filepath.Abs(rawRepo)
		if err != nil {
			return fmt.Errorf("resolve repo path %q: %w", rawRepo, err)
		}
	}

	var explicitCmds []string
	if raw := strings.TrimSpace(*commandsCSV); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				explicitCmds = append(explicitCmds, trimmed)
			}
		}
		if len(explicitCmds) == 0 {
			return fmt.Errorf("invalid --commands %q: no commands specified", *commandsCSV)
		}
	}

	opCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	scriptOut := os.Stdout
	if *jsonOut {
		scriptOut = os.Stderr
	}
	res, err := ctl.DeployMain(opCtx, ctl.DeployMainOptions{
		RepoDir:   repoDir,
		TargetDir: ctl.DefaultPluginInstallDir(homeDir),
		Commands:  explicitCmds,
		All:       *allFlag,
		SkipTests: *skipTests,
		DryRun:    *dryRun,
		Stdout:    scriptOut,
		Stderr:    os.Stderr,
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
		if len(res.DeployCommands) > 0 {
			fmt.Printf("DRY_RUN: deploy-main verified %s (branch=%s, head=%s); would pull origin/main and run: %s\n", res.RepoDir, res.Branch, res.OldHead, strings.Join(res.DeployCommands, ", "))
		} else {
			fmt.Printf("DRY_RUN: deploy-main verified %s (branch=%s, head=%s); would pull origin/main and auto-detect pinned deploy commands\n", res.RepoDir, res.Branch, res.OldHead)
		}
		return nil
	}
	if !res.Updated && len(res.Executed) == 0 {
		fmt.Printf("deploy-main: %s is already up to date on %s (%s); no deploy scripts executed (pass --all or --commands to re-run).\n", res.RepoDir, res.Branch, res.NewHead)
		return nil
	}
	if len(res.Executed) == 0 {
		fmt.Printf("deploy-main: fast-forwarded %s (%s -> %s); no deploy scripts needed for %d changed file(s).\n", res.Branch, res.OldHead, res.NewHead, len(res.ChangedFiles))
		return nil
	}
	fmt.Printf("deploy-main: synced %s (%s -> %s) and executed: %s\n", res.Branch, res.OldHead, res.NewHead, strings.Join(res.Executed, ", "))
	return nil
}
