package ctl

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ParkedAuditGitHubClient is the strictly read-only GitHub subset required by
// parked-audit-gate pre-flight scanning.
type ParkedAuditGitHubClient interface {
	ListOpenIssues(ctx context.Context) ([]Issue, error)
	ListBlockedBy(ctx context.Context, issueNum int) ([]Issue, error)
}

// ParkedAuditSummary summarizes open unapproved issues scanned by parked-audit-gate.
type ParkedAuditSummary struct {
	Candidates     []Issue
	NewlyUnblocked []int
	Parked         []int
	StaleSpecReady []int
}

// IsParkedIssue reports whether issue is explicitly parked via the configured
// parked label (case-insensitive) or a "(parked)" title convention (case-insensitive).
func IsParkedIssue(issue Issue, parkedLabel string) bool {
	lbl := strings.TrimSpace(parkedLabel)
	if lbl == "" {
		lbl = DefaultLabelParked
	}
	if issue.HasLabel(lbl) {
		return true
	}
	return strings.Contains(strings.ToLower(issue.Title), "(parked)")
}

// ScanParkedAuditCandidates performs a strictly read-only scan of open issues
// lacking labels.Approved and labels.PRReady, classifying newly unblocked,
// parked, and stale unblocked spec-ready candidates.
func ScanParkedAuditCandidates(ctx context.Context, gh ParkedAuditGitHubClient, labels LabelsConfig, staleDays int, now time.Time) (*ParkedAuditSummary, error) {
	lbls := labels.WithDefaults()
	if staleDays <= 0 {
		staleDays = DefaultParkedAuditStaleDays
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	staleCutoff := time.Duration(staleDays) * 24 * time.Hour

	issues, err := gh.ListOpenIssues(ctx)
	if err != nil {
		return nil, err
	}

	candidates := make([]Issue, 0, len(issues))
	for _, issue := range issues {
		if issue.PullRequest != nil {
			continue
		}
		if issue.HasLabel(lbls.Approved) || issue.HasLabel(lbls.PRReady) {
			continue
		}
		candidates = append(candidates, issue)
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].Number < candidates[j].Number
	})

	summary := &ParkedAuditSummary{
		Candidates: candidates,
	}
	for _, issue := range candidates {
		parked := IsParkedIssue(issue, lbls.Parked)
		if parked {
			summary.Parked = append(summary.Parked, issue.Number)
		}

		blockers, err := gh.ListBlockedBy(ctx, issue.Number)
		if err != nil {
			return nil, fmt.Errorf("check blocked_by for #%d: %w", issue.Number, err)
		}
		hasOpenBlocker := false
		for _, b := range blockers {
			if strings.EqualFold(strings.TrimSpace(b.State), "open") {
				hasOpenBlocker = true
				break
			}
		}
		if len(blockers) > 0 && !hasOpenBlocker {
			summary.NewlyUnblocked = append(summary.NewlyUnblocked, issue.Number)
		}

		if !parked && !hasOpenBlocker && issue.HasLabel(lbls.SpecReady) {
			if rawUpdated := strings.TrimSpace(issue.UpdatedAt); rawUpdated != "" {
				if updatedAt, parseErr := time.Parse(time.RFC3339, rawUpdated); parseErr == nil {
					if now.Sub(updatedAt) > staleCutoff {
						summary.StaleSpecReady = append(summary.StaleSpecReady, issue.Number)
					}
				}
			}
		}
	}

	return summary, nil
}

// InjectParkedAuditTitle inserts --title=Parked Audit (YYYY-MM-DD) directly after
// `agentapi new-conversation`.
func InjectParkedAuditTitle(args []string, now time.Time) []string {
	out := make([]string, len(args))
	copy(out, args)
	if len(args) < 2 {
		return out
	}
	if filepath.Base(args[0]) != "agentapi" || args[1] != "new-conversation" {
		return out
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	titleArg := fmt.Sprintf("--title=Parked Audit (%s)", now.Format("2006-01-02"))
	result := make([]string, 0, len(args)+1)
	result = append(result, args[0], args[1], titleArg)
	result = append(result, args[2:]...)
	return result
}

// ParkedAuditGateOptions configures RunParkedAuditGate execution.
type ParkedAuditGateOptions struct {
	SkipScan      bool
	DryRun        bool
	StaleDays     int
	Labels        LabelsConfig
	RepoDir       string
	StateDir      string
	LockHeld      bool
	Now           func() time.Time
	GitHubFactory func(context.Context) (ParkedAuditGitHubClient, error)
	CheckQuota    func(context.Context) (*QuotaResult, error)
	CmdArgs       []string
	Stdout        io.Writer
}

// RunParkedAuditGate scans open unapproved issues (skipping with zero tokens when
// none exist) and checks live Gemini quota before launching CmdArgs.
func RunParkedAuditGate(ctx context.Context, opts ParkedAuditGateOptions) ([]string, bool, error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	var (
		launchArgs   []string
		shouldLaunch bool
	)
	err := withOptionalRoleRunLock(
		RoleParkedAudit,
		"",
		opts.RepoDir,
		opts.StateDir,
		opts.LockHeld || opts.DryRun,
		"parked-audit: another run is already in progress; skipping.",
		stdout,
		func() error {
			var runErr error
			launchArgs, shouldLaunch, runErr = runParkedAuditGateUnlocked(ctx, opts, stdout)
			return runErr
		},
	)
	return launchArgs, shouldLaunch, err
}

func runParkedAuditGateUnlocked(ctx context.Context, opts ParkedAuditGateOptions, stdout io.Writer) ([]string, bool, error) {
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}

	if !opts.SkipScan {
		gh, err := opts.GitHubFactory(ctx)
		if err != nil {
			return nil, false, err
		}
		summary, err := ScanParkedAuditCandidates(ctx, gh, opts.Labels, opts.StaleDays, now)
		if err != nil {
			return nil, false, err
		}
		if len(summary.Candidates) == 0 {
			fmt.Fprintln(stdout, "parked-audit: no unapproved open issues to audit; skipping.")
			return nil, false, nil
		}
		fmt.Fprintf(stdout, "parked-audit: found %d candidate issue(s) (newly_unblocked=%d, parked=%d, stale_spec_ready=%d)\n",
			len(summary.Candidates), len(summary.NewlyUnblocked), len(summary.Parked), len(summary.StaleSpecReady))
	}

	quota, err := opts.CheckQuota(ctx)
	if err != nil {
		return nil, false, err
	}
	if !quota.OK {
		fmt.Fprintf(stdout, "parked-audit: quota below low-water mark (%s); skipping.\n", quota.Summary)
		return nil, false, nil
	}

	if opts.DryRun {
		fmt.Fprintf(stdout, "DRY_RUN: parked-audit: quota ok (%s); would launch audit.\n", quota.Summary)
		return nil, false, nil
	}

	fmt.Fprintf(stdout, "parked-audit: quota ok (%s); launching audit.\n", quota.Summary)
	return InjectParkedAuditTitle(opts.CmdArgs, now), true, nil
}
