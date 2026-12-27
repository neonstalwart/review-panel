package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRunPRReviewLaunchesJoinsErrorsAndPreservesGateErr(t *testing.T) {
	dir := t.TempDir()
	gateErr := errors.New("record failed mid-batch")
	launches := [][]string{
		{"/bin/sh", "-c", "echo first; exit 1"},
		{"/bin/sh", "-c", "echo second"},
	}
	var stdout, stderr bytes.Buffer
	err := runPRReviewLaunches(context.Background(), dir, launches, gateErr, &stdout, &stderr)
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
}
