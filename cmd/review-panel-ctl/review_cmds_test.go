package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"review-panel/internal/ctl"
)

func TestRunPRReviewLaunchesJoinsErrorsAndPreservesGateErr(t *testing.T) {
	dir := t.TempDir()
	gateErr := errors.New("record failed mid-batch")
	var rolledBack []int
	launches := []ctl.ReviewLaunchPlan{
		{
			Args:     []string{"/bin/sh", "-c", "echo first; exit 1"},
			Rollback: func() error { rolledBack = append(rolledBack, 1); return nil },
		},
		{
			Args:     []string{"/bin/sh", "-c", "echo second"},
			Rollback: func() error { rolledBack = append(rolledBack, 2); return nil },
		},
	}
	var stdout, stderr bytes.Buffer
	err := runPRReviewLaunches(context.Background(), dir, launches, gateErr, nil, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected joined error, got nil")
	}
	if !errors.Is(err, gateErr) {
		t.Fatalf("expected gateErr preserved in %v", err)
	}
	if !strings.Contains(err.Error(), "launch 1/2") {
		t.Fatalf("expected launch 1/2 error in %v", err)
	}
	if !strings.Contains(stdout.String(), "first") || !strings.Contains(stdout.String(), "second") {
		t.Fatalf("expected both launches executed despite first failure, got stdout=%q", stdout.String())
	}
	if len(rolledBack) != 1 || rolledBack[0] != 1 {
		t.Fatalf("expected rollback only for failed launch 1, got %v", rolledBack)
	}
}

func TestRunPRReviewLaunchesSkipsWhenContextCanceled(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var rolledBack []int
	launches := []ctl.ReviewLaunchPlan{
		{
			Args:     []string{"/bin/sh", "-c", "echo should-not-run"},
			Rollback: func() error { rolledBack = append(rolledBack, 1); return nil },
		},
		{
			Args:     []string{"/bin/sh", "-c", "echo should-not-run-2"},
			Rollback: func() error { rolledBack = append(rolledBack, 2); return nil },
		},
	}
	var stdout, stderr bytes.Buffer
	err := runPRReviewLaunches(ctx, dir, launches, nil, nil, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "launch 1/2 skipped") {
		t.Fatalf("expected launch 1/2 skipped error, got %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected no launches executed, got stdout=%q", stdout.String())
	}
	if len(rolledBack) != 2 || rolledBack[0] != 1 || rolledBack[1] != 2 {
		t.Fatalf("expected rollback for both skipped launches, got %v", rolledBack)
	}
}
