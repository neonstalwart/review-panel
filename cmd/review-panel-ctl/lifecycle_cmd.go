package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"review-panel/internal/ctl"
)

const lifecycleCommandTimeout = 30 * time.Second

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runLifecycleCmd(ctx context.Context, args []string) error {
	return runLifecycleCmdWithIO(ctx, args, os.Stdout, os.Stderr)
}

func runLifecycleCmdWithIO(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("lifecycle", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var states stringSliceFlag
	fs.Var(&states, "state", "Lifecycle state (repeatable or comma-separated; highest precedence wins)")
	fallbackTitle := fs.String("fallback-title", "", "Fallback base title when annotations.title and state.summary are empty")
	origin := fs.String("origin", "", "Conversation origin tag to apply when not already tagged (manual or auto)")
	noAutoArchive := fs.Bool("no-auto-archive", false, "Update title/tags without immediately archiving even if eligible")
	archiveSweep := fs.Bool("archive-sweep", false, "Sweep idle unpinned unstarred review-panel:auto conversations in done state")
	projectID := fs.String("project-id", "", "Optional projectId filter passed to ListConversations during --archive-sweep")
	dryRun := fs.Bool("dry-run", false, "Compute intended updates without calling UpdateConversation")
	jsonOut := fs.Bool("json", false, "Emit structured JSON summary to stdout")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &ctl.LifecycleUsageError{Err: err}
	}
	if fs.NArg() > 0 {
		return &ctl.LifecycleUsageError{Err: fmt.Errorf("unexpected positional args: %v", fs.Args())}
	}

	opCtx, cancel := context.WithTimeout(ctx, lifecycleCommandTimeout)
	defer cancel()
	httpClient := ctl.NewDefaultLSHTTPClient(0)
	defer httpClient.CloseIdleConnections()

	res, err := ctl.RunLifecycle(opCtx, ctl.LifecycleOptions{
		HTTPClient:     httpClient,
		LSAddr:         os.Getenv("ANTIGRAVITY_LS_ADDRESS"),
		CSRFToken:      os.Getenv("ANTIGRAVITY_CSRF_TOKEN"),
		ConversationID: os.Getenv("ANTIGRAVITY_CONVERSATION_ID"),
		States:         states,
		FallbackTitle:  *fallbackTitle,
		Origin:         *origin,
		NoAutoArchive:  *noAutoArchive,
		ArchiveSweep:   *archiveSweep,
		ProjectID:      *projectID,
		DryRun:         *dryRun,
		Stderr:         stderr,
	})
	if *jsonOut && res != nil {
		_ = json.NewEncoder(stdout).Encode(res)
	}
	return err
}
