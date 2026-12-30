package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunWebhookCmdValidation(t *testing.T) {
	ctx := context.Background()

	if err := runWebhookCmd(ctx, nil); err == nil || !strings.Contains(err.Error(), "usage: review-panel-ctl webhook serve") {
		t.Fatalf("runWebhookCmd(nil) = %v, want usage error", err)
	}
	if err := runWebhookCmd(ctx, []string{"unknown"}); err == nil || !strings.Contains(err.Error(), "unknown webhook subcommand") {
		t.Fatalf("runWebhookCmd(unknown) = %v, want unknown subcommand error", err)
	}

	// Valid registry with missing secret_path should fail closed when serving.
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	regPath := filepath.Join(dir, "projects.json")
	regJSON := `{"version":1,"projects":{"demo":{"repo_dir":"` + repoDir + `","github_repo":"acme/demo"}}}`
	if err := os.WriteFile(regPath, []byte(regJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	err := runWebhookCmd(ctx, []string{"serve", "--registry", regPath, "--sidecars-dir", filepath.Join(dir, "sidecars")})
	if err == nil || !strings.Contains(err.Error(), "secret_path is required") {
		t.Fatalf("runWebhookCmd(serve without secret_path) = %v, want secret_path required error", err)
	}

	// Invalid --listen override (wildcard host) should be rejected.
	err = runWebhookCmd(ctx, []string{"serve", "--registry", regPath, "--sidecars-dir", filepath.Join(dir, "sidecars"), "--listen", ":8787"})
	if err == nil || !strings.Contains(err.Error(), "must specify an explicit host") {
		t.Fatalf("runWebhookCmd(serve --listen :8787) = %v, want explicit host error", err)
	}

	// project validate and project list must reject an invalid host-level webhook block.
	badRegPath := filepath.Join(dir, "bad-projects.json")
	badRegJSON := `{"version":1,"webhook":{"listen_addr":":8787"},"projects":{"demo":{"repo_dir":"` + repoDir + `","github_repo":"acme/demo"}}}`
	if err := os.WriteFile(badRegPath, []byte(badRegJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runProjectValidateCmd([]string{"--registry", badRegPath}); err == nil || !strings.Contains(err.Error(), "must specify an explicit host") {
		t.Fatalf("runProjectValidateCmd(bad webhook) = %v, want explicit host error", err)
	}
	if err := runProjectListCmd([]string{"--registry", badRegPath}); err == nil || !strings.Contains(err.Error(), "must specify an explicit host") {
		t.Fatalf("runProjectListCmd(bad webhook) = %v, want explicit host error", err)
	}
}
