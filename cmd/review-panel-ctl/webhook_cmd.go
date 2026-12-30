package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"review-panel/internal/ctl"
)

func runWebhookCmd(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: review-panel-ctl webhook serve [--registry <path>] [--sidecars-dir <dir>] [--listen <addr>]")
	}
	switch args[0] {
	case "serve":
		return runWebhookServeCmd(ctx, args[1:])
	default:
		return fmt.Errorf("unknown webhook subcommand %q (expected serve)", args[0])
	}
}

func runWebhookServeCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("webhook serve", flag.ContinueOnError)
	registryFlag := fs.String("registry", "", "Path to projects.json registry (defaults to ~/.config/review-panel-ctl/projects.json, falling back to ~/.config/autoworker/projects.json)")
	sidecarsFlag := fs.String("sidecars-dir", "", "Sidecars installation root (defaults to ~/.gemini/config/sidecars)")
	listenFlag := fs.String("listen", "", "Optional listen address override (defaults to webhook.listen_addr or 127.0.0.1:8787)")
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

	reg, err := ctl.LoadProjectRegistry(regPath)
	if err != nil {
		return err
	}
	webhookCfg, err := ctl.ResolveWebhookConfig(reg, homeDir)
	if err != nil {
		return err
	}
	if override := strings.TrimSpace(*listenFlag); override != "" {
		validated, err := ctl.ValidateWebhookListenAddr(override)
		if err != nil {
			return err
		}
		webhookCfg.ListenAddr = validated
	}

	names := ctl.SortedProjectNames(reg)
	projects := make([]*ctl.ResolvedProject, 0, len(names))
	for _, name := range names {
		p, err := ctl.ResolveProject(reg, name, homeDir)
		if err != nil {
			return err
		}
		projects = append(projects, p)
	}

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, err := ctl.NewWebhookServer(sigCtx, ctl.WebhookServerOptions{
		Config:      webhookCfg,
		Projects:    projects,
		SidecarsDir: sidecarsDir,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
	})
	if err != nil {
		return err
	}
	return srv.Serve(sigCtx)
}
