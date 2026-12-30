package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const parkedAuditMaxConcurrency = 4

// ParkedAuditGitHubClient is the strictly read-only GitHub subset required by
// parked-audit-gate and parked-audit-scan.
type ParkedAuditGitHubClient interface {
	ListOpenIssues(ctx context.Context) ([]Issue, error)
	ListBlockedBy(ctx context.Context, issueNum int) ([]Issue, error)
}

// ParkedAuditBlocker is the compact representation of a native GitHub blocked_by issue.
type ParkedAuditBlocker struct {
	Number int    `json:"number"`
	State  string `json:"state"`
}

// ParkedAuditSummary summarizes open unapproved issues scanned by parked-audit-scan.
type ParkedAuditSummary struct {
	Candidates     []Issue                      `json:"candidates"`
	NewlyUnblocked []int                        `json:"newly_unblocked,omitempty"`
	Parked         []int                        `json:"parked,omitempty"`
	StaleSpecReady []int                        `json:"stale_spec_ready,omitempty"`
	BlockedBy      map[int][]ParkedAuditBlocker `json:"blocked_by,omitempty"`
	Warnings       []string                     `json:"warnings,omitempty"`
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

// FilterParkedAuditCandidates returns open non-PR issues lacking labels.Approved
// and labels.PRReady, sorted ascending by issue number.
func FilterParkedAuditCandidates(issues []Issue, labels LabelsConfig) []Issue {
	lbls := labels.WithDefaults()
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
	return candidates
}

// ScanParkedAuditCandidates performs a strictly read-only scan of open issues
// lacking labels.Approved and labels.PRReady, checking native blocked_by
// dependencies with bounded concurrency and classifying newly unblocked,
// parked, and stale unblocked spec-ready candidates. Individual non-fatal
// blocked_by errors are recorded in Warnings; context cancellation/deadlines
// and global GitHub 401/403 auth/rate-limit errors are returned as fatal.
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

	candidates := FilterParkedAuditCandidates(issues, lbls)
	// Strip issue bodies from scan output to keep token usage tight and narrow
	// the untrusted-input surface; the audit agent fetches bodies selectively.
	for i := range candidates {
		candidates[i].Body = ""
		candidates[i].PullRequest = nil
	}
	summary := &ParkedAuditSummary{
		Candidates: candidates,
	}
	if len(candidates) == 0 {
		return summary, nil
	}

	type blockerResult struct {
		blockers []Issue
		err      error
	}
	results := make([]blockerResult, len(candidates))
	sem := make(chan struct{}, parkedAuditMaxConcurrency)
	var wg sync.WaitGroup
	for i, issue := range candidates {
		wg.Add(1)
		go func(idx int, num int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx].err = ctx.Err()
				return
			}
			blockers, berr := gh.ListBlockedBy(ctx, num)
			results[idx] = blockerResult{blockers: blockers, err: berr}
		}(i, issue.Number)
	}
	wg.Wait()

	for i, issue := range candidates {
		parked := IsParkedIssue(issue, lbls.Parked)
		if parked {
			summary.Parked = append(summary.Parked, issue.Number)
		}

		res := results[i]
		hasOpenBlocker := false
		if res.err != nil {
			if errors.Is(res.err, context.Canceled) || errors.Is(res.err, context.DeadlineExceeded) || IsGlobalGitHubAuthError(res.err) {
				return nil, fmt.Errorf("check blocked_by for #%d: %w", issue.Number, res.err)
			}
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("blocked_by lookup failed for #%d: %v", issue.Number, res.err))
		} else {
			if len(res.blockers) > 0 {
				if summary.BlockedBy == nil {
					summary.BlockedBy = make(map[int][]ParkedAuditBlocker)
				}
				compact := make([]ParkedAuditBlocker, 0, len(res.blockers))
				for _, b := range res.blockers {
					compact = append(compact, ParkedAuditBlocker{Number: b.Number, State: b.State})
					if strings.EqualFold(strings.TrimSpace(b.State), "open") {
						hasOpenBlocker = true
					}
				}
				summary.BlockedBy[issue.Number] = compact
				if !hasOpenBlocker {
					summary.NewlyUnblocked = append(summary.NewlyUnblocked, issue.Number)
				}
			}
		}

		if !parked && res.err == nil && !hasOpenBlocker && issue.HasLabel(lbls.SpecReady) {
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

// RunParkedAuditGate checks whether any open unapproved issues exist (skipping
// with zero tokens and without per-issue blocked_by fan-out when none exist)
// and verifies live Gemini quota before launching CmdArgs.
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
		issues, err := gh.ListOpenIssues(ctx)
		if err != nil {
			return nil, false, err
		}
		candidates := FilterParkedAuditCandidates(issues, opts.Labels)
		if len(candidates) == 0 {
			fmt.Fprintln(stdout, "parked-audit: no unapproved open issues to audit; skipping.")
			return nil, false, nil
		}
		fmt.Fprintf(stdout, "parked-audit: found %d candidate issue(s)\n", len(candidates))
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
