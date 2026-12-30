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

	"review-panel/internal/ctl"
)

func resolveInstallBinary(binFlag string) (string, error) {
	if s := strings.TrimSpace(binFlag); s != "" {
		return filepath.Abs(s)
	}
	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	return exePath, nil
}

func runInstallCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	projectFlag := fs.String("project", "", "Project name in registry")
	registryFlag := fs.String("registry", "", "Path to projects.json registry (defaults to ~/.config/review-panel-ctl/projects.json, falling back to ~/.config/autoworker/projects.json)")
	sidecarsFlag := fs.String("sidecars-dir", "", "Sidecars destination root (defaults to ~/.gemini/config/sidecars)")
	binFlag := fs.String("bin", "", "Path to review-panel-ctl binary to install (defaults to current executable)")
	dryRun := fs.Bool("dry-run", false, "Preview sidecars without writing files")
	skipLabelCheck := fs.Bool("skip-label-check", false, "Skip best-effort GitHub label preflight check")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	projectName := strings.TrimSpace(*projectFlag)
	if projectName == "" {
		return errors.New("usage: review-panel-ctl install --project <name> [--registry <path>] [--sidecars-dir <dir>] [--bin <path>] [--dry-run] [--skip-label-check]")
	}
	homeDir, err := resolveHomeDir()
	if err != nil {
		return err
	}
	regPath, err := resolveRegistryPath(*registryFlag)
	if err != nil {
		return err
	}
	sidecarsDir, err := resolveSidecarsDir(*sidecarsFlag)
	if err != nil {
		return err
	}
	binPath, err := resolveInstallBinary(*binFlag)
	if err != nil {
		return err
	}
	reg, err := ctl.LoadProjectRegistry(regPath)
	if err != nil {
		return err
	}
	proj, err := ctl.ResolveProject(reg, projectName, homeDir)
	if err != nil {
		return err
	}
	var labelChecker ctl.LabelLister
	if !*skipLabelCheck {
		labelChecker = ctl.ListProjectGitHubLabels
	}
	_, err = ctl.InstallProject(ctl.InstallOptions{
		Context:      ctx,
		Project:      proj,
		SidecarsDir:  sidecarsDir,
		BinaryPath:   binPath,
		DryRun:       *dryRun,
		LabelChecker: labelChecker,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
	})
	return err
}

func runInstallAllCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("install-all", flag.ContinueOnError)
	registryFlag := fs.String("registry", "", "Path to projects.json registry (defaults to ~/.config/review-panel-ctl/projects.json, falling back to ~/.config/autoworker/projects.json)")
	sidecarsFlag := fs.String("sidecars-dir", "", "Sidecars destination root (defaults to ~/.gemini/config/sidecars)")
	binFlag := fs.String("bin", "", "Path to review-panel-ctl binary to install (defaults to current executable)")
	dryRun := fs.Bool("dry-run", false, "Preview sidecars without writing files")
	skipLabelCheck := fs.Bool("skip-label-check", false, "Skip best-effort GitHub label preflight check")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	homeDir, err := resolveHomeDir()
	if err != nil {
		return err
	}
	regPath, err := resolveRegistryPath(*registryFlag)
	if err != nil {
		return err
	}
	sidecarsDir, err := resolveSidecarsDir(*sidecarsFlag)
	if err != nil {
		return err
	}
	binPath, err := resolveInstallBinary(*binFlag)
	if err != nil {
		return err
	}
	reg, err := ctl.LoadProjectRegistry(regPath)
	if err != nil {
		return err
	}
	var labelChecker ctl.LabelLister
	if !*skipLabelCheck {
		labelChecker = ctl.ListProjectGitHubLabels
	}
	_, err = ctl.InstallAllProjects(ctl.InstallAllOptions{
		Context:      ctx,
		Registry:     reg,
		HomeDir:      homeDir,
		SidecarsDir:  sidecarsDir,
		BinaryPath:   binPath,
		DryRun:       *dryRun,
		LabelChecker: labelChecker,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
	})
	return err
}

func runUninstallCmd(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	projectFlag := fs.String("project", "", "Project name to uninstall")
	sidecarsFlag := fs.String("sidecars-dir", "", "Sidecars root (defaults to ~/.gemini/config/sidecars)")
	dryRun := fs.Bool("dry-run", false, "Preview removals without deleting directories")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	projectName := strings.TrimSpace(*projectFlag)
	if projectName == "" {
		return errors.New("usage: review-panel-ctl uninstall --project <name> [--sidecars-dir <dir>] [--dry-run]")
	}
	sidecarsDir, err := resolveSidecarsDir(*sidecarsFlag)
	if err != nil {
		return err
	}
	removed, err := ctl.UninstallProject(sidecarsDir, projectName, *dryRun, os.Stdout)
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		fmt.Printf("No managed sidecars found for %s in %s\n", projectName, sidecarsDir)
	}
	return nil
}

func runProjectCmd(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: review-panel-ctl project <list|validate> [options]")
	}
	switch args[0] {
	case "list":
		return runProjectListCmd(args[1:])
	case "validate":
		return runProjectValidateCmd(args[1:])
	default:
		return fmt.Errorf("unknown project subcommand %q (expected list or validate)", args[0])
	}
}

func runProjectListCmd(args []string) error {
	fs := flag.NewFlagSet("project list", flag.ContinueOnError)
	registryFlag := fs.String("registry", "", "Path to projects.json registry (defaults to ~/.config/review-panel-ctl/projects.json, falling back to ~/.config/autoworker/projects.json)")
	jsonOut := fs.Bool("json", false, "Emit JSON list")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	homeDir, err := resolveHomeDir()
	if err != nil {
		return err
	}
	regPath, err := resolveRegistryPath(*registryFlag)
	if err != nil {
		return err
	}
	reg, err := ctl.LoadProjectRegistry(regPath)
	if err != nil {
		return err
	}
	if _, err := ctl.ResolveWebhookConfig(reg, homeDir); err != nil {
		return err
	}
	names := ctl.SortedProjectNames(reg)
	type item struct {
		Name       string   `json:"name"`
		RepoDir    string   `json:"repo_dir"`
		Mode       string   `json:"pr_review_mode"`
		StateDir   string   `json:"state_dir"`
		Roles      []string `json:"roles"`
		Blackout   bool     `json:"blackout_enabled"`
		MaxPending int      `json:"max_pending_reviews"`
		MaxOpen    int      `json:"max_open_agent_prs"`
	}
	var items []item
	for _, n := range names {
		p, err := ctl.ResolveProject(reg, n, homeDir)
		if err != nil {
			return err
		}
		var roles []string
		if p.IssueWorker.Enabled {
			roles = append(roles, ctl.RoleIssueWorker)
		}
		if p.PRWatcher.Enabled {
			roles = append(roles, ctl.RolePRWatcher)
		}
		if p.PRReviewer.Enabled {
			roles = append(roles, ctl.RolePRReviewer)
		}
		if p.NeedsHuman.Enabled {
			roles = append(roles, ctl.RoleNeedsHuman)
		}
		if p.ParkedAudit.Enabled {
			roles = append(roles, ctl.RoleParkedAudit)
		}
		items = append(items, item{
			Name:       p.Name,
			RepoDir:    p.RepoDir,
			Mode:       p.PRReviewMode,
			StateDir:   p.StateDir,
			Roles:      roles,
			Blackout:   p.Blackout.Enabled,
			MaxPending: p.MaxPendingReviews,
			MaxOpen:    p.MaxOpenAgentPRs,
		})
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(items)
	}
	for _, it := range items {
		fmt.Printf("%-16s repo=%s mode=%s state=%s roles=%s blackout=%t caps=%d/%d\n",
			it.Name, it.RepoDir, it.Mode, it.StateDir, strings.Join(it.Roles, ","), it.Blackout, it.MaxPending, it.MaxOpen)
	}
	return nil
}

func runProjectValidateCmd(args []string) error {
	fs := flag.NewFlagSet("project validate", flag.ContinueOnError)
	projectFlag := fs.String("project", "", "Optional single project name to validate")
	registryFlag := fs.String("registry", "", "Path to projects.json registry (defaults to ~/.config/review-panel-ctl/projects.json, falling back to ~/.config/autoworker/projects.json)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional args: %v", fs.Args())
	}
	homeDir, err := resolveHomeDir()
	if err != nil {
		return err
	}
	regPath, err := resolveRegistryPath(*registryFlag)
	if err != nil {
		return err
	}
	reg, err := ctl.LoadProjectRegistry(regPath)
	if err != nil {
		return err
	}
	if _, err := ctl.ResolveWebhookConfig(reg, homeDir); err != nil {
		return err
	}
	names := ctl.SortedProjectNames(reg)
	if p := strings.TrimSpace(*projectFlag); p != "" {
		names = []string{p}
	}
	for _, n := range names {
		p, err := ctl.ResolveProject(reg, n, homeDir)
		if err != nil {
			return err
		}
		if warn := ctl.ReviewModeDeprecationWarning(p.PRReviewMode); warn != "" {
			fmt.Fprintf(os.Stderr, "warn: project %q: %s\n", p.Name, warn)
		}
	}
	fmt.Printf("ok: validated %d project(s) from %s\n", len(names), regPath)
	return nil
}
