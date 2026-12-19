package autoworker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAgyUsage(t *testing.T) {
	validJSON := func(r5, rw string) []byte {
		return []byte(`{
			"status": "SUCCESS",
			"command": {
				"data": {
					"groups": [
						{"name": "Other", "buckets": [{"id": "other", "remaining_fraction": 0.99}]},
						{"name": "Gemini Models", "buckets": [
							{"id": "gemini-5h", "remaining_fraction": ` + r5 + `},
							{"id": "gemini-weekly", "remaining_fraction": ` + rw + `}
						]}
					]
				}
			}
		}`)
	}

	res, err := ParseAgyUsage(validJSON("0.50", "0.25"), 0.25, 0.20)
	if err != nil {
		t.Fatalf("ParseAgyUsage: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK=true, got false (%s)", res.Summary)
	}
	if res.Summary != "5h=50.0% (min 25%), weekly=25.0% (min 20%)" {
		t.Fatalf("unexpected summary: %q", res.Summary)
	}

	// Exact boundary passes.
	resBoundary, err := ParseAgyUsage(validJSON("0.25", "0.20"), 0.25, 0.20)
	if err != nil || !resBoundary.OK {
		t.Fatalf("expected boundary OK=true, got res=%+v err=%v", resBoundary, err)
	}

	// Below 5h threshold.
	resLow5h, err := ParseAgyUsage(validJSON("0.249", "0.80"), 0.25, 0.20)
	if err != nil || resLow5h.OK {
		t.Fatalf("expected low 5h OK=false, got res=%+v err=%v", resLow5h, err)
	}

	// Below weekly threshold (including 0.0).
	resZeroWeekly, err := ParseAgyUsage(validJSON("0.90", "0.0"), 0.25, 0.20)
	if err != nil || resZeroWeekly.OK {
		t.Fatalf("expected zero weekly OK=false without error, got res=%+v err=%v", resZeroWeekly, err)
	}

	// Null remaining_fraction returns missing bucket error.
	if _, err := ParseAgyUsage(validJSON("null", "0.50"), 0.25, 0.20); err == nil {
		t.Fatal("expected error for null remaining_fraction")
	}

	// Non-SUCCESS status returns error.
	if _, err := ParseAgyUsage([]byte(`{"status":"ERROR"}`), 0.25, 0.20); err == nil || !strings.Contains(err.Error(), "status=ERROR") {
		t.Fatalf("expected status error, got %v", err)
	}

	// Missing Gemini Models group returns error.
	if _, err := ParseAgyUsage([]byte(`{"status":"SUCCESS","command":{"data":{"groups":[]}}}`), 0.25, 0.20); err == nil {
		t.Fatal("expected missing bucket error")
	}
}

func TestCheckQuotaCLIPreservesStderrAndStdoutDiagnostics(t *testing.T) {
	dir := t.TempDir()

	bothPath := filepath.Join(dir, "agy-both")
	if err := os.WriteFile(bothPath, []byte("#!/bin/sh\necho partial-stdout\necho real-stderr-reason >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := CheckQuotaCLI(context.Background(), bothPath, 0.25, 0.20)
	if err == nil || !strings.Contains(err.Error(), "real-stderr-reason") {
		t.Fatalf("expected stderr diagnostic even with stdout present, got %v", err)
	}

	stdoutOnlyPath := filepath.Join(dir, "agy-stdout")
	if err := os.WriteFile(stdoutOnlyPath, []byte("#!/bin/sh\necho stdout-only-reason\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = CheckQuotaCLI(context.Background(), stdoutOnlyPath, 0.25, 0.20)
	if err == nil || !strings.Contains(err.Error(), "stdout-only-reason") {
		t.Fatalf("expected stdout fallback diagnostic, got %v", err)
	}
}
