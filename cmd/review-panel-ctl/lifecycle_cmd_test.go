package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"review-panel/internal/ctl"
)

func TestLifecycleCmdValidationAndSkip(t *testing.T) {
	ctx := context.Background()

	// Rejects unknown --conversation-id override flag before any HTTP call.
	var out, errBuf bytes.Buffer
	err := runLifecycleCmdWithIO(ctx, []string{"--state", "running", "--conversation-id", "other"}, &out, &errBuf)
	var usageErr *ctl.LifecycleUsageError
	if !errors.As(err, &usageErr) {
		t.Fatalf("expected LifecycleUsageError for --conversation-id, got %v", err)
	}

	// Rejects invalid state, empty state, and empty args with LifecycleUsageError.
	for _, bad := range [][]string{
		{"--state", "bogus"},
		{"--state", ""},
		{"--state", "running", "--origin", "invalid"},
		{},
	} {
		out.Reset()
		errBuf.Reset()
		err := runLifecycleCmdWithIO(ctx, bad, &out, &errBuf)
		if !errors.As(err, &usageErr) {
			t.Errorf("runLifecycleCmdWithIO(%v) = %v, want LifecycleUsageError", bad, err)
		}
	}

	// Missing LS env vars skips cleanly with exit 0 and emits skipped JSON.
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-1")
	out.Reset()
	errBuf.Reset()
	if err := runLifecycleCmdWithIO(ctx, []string{"--state", "running", "--archive-sweep", "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("expected skip without error when LS env unset, got %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("decode skip JSON %q: %v", out.String(), err)
	}
	if payload["skipped"] != true || payload["reason"] != "missing LS env vars" {
		t.Fatalf("unexpected skip JSON: %+v", payload)
	}

	// Invalid ANTIGRAVITY_CONVERSATION_ID exits 2 via built binary.
	bin := buildTestCLI(t)
	cmd := exec.Command(bin, "lifecycle", "--state", "running")
	cmd.Env = []string{
		"ANTIGRAVITY_LS_ADDRESS=127.0.0.1:4242",
		"ANTIGRAVITY_CSRF_TOKEN=tok",
		"ANTIGRAVITY_CONVERSATION_ID=bad/id",
	}
	var exitErr *exec.ExitError
	combined, err := cmd.CombinedOutput()
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || !strings.Contains(string(combined), "invalid conversation ID") {
		t.Fatalf("expected exit 2 for bad/id, got err=%v output=%q", err, string(combined))
	}
}
