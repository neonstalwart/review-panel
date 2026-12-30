package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// IssueQueueClient is the GitHub subset required by gate WIP caps and issue selection.
type IssueQueueClient interface {
	ListOpenPullRequests(ctx context.Context) ([]PullRequestInfo, error)
	ListIssuesByLabel(ctx context.Context, label string) ([]Issue, error)
	ListBlockedBy(ctx context.Context, issueNum int) ([]Issue, error)
}

// SelectedIssue describes the selected unblocked issue and its formatted title.
type SelectedIssue struct {
	Number         int
	Title          string
	FormattedTitle string
}

// FormatIssueTitle collapses whitespace and truncates titles over 60 runes with "...".
func FormatIssueTitle(raw string) string {
	collapsed := strings.Join(strings.Fields(raw), " ")
	runes := []rune(collapsed)
	if len(runes) <= 60 {
		return collapsed
	}
	prefix := strings.TrimRightFunc(string(runes[:57]), unicode.IsSpace)
	return prefix + "..."
}

// SelectNextIssue picks the lowest-numbered open unblocked issue with
// labels.Approved, skipping pull requests and issues labeled labels.InProgress,
// labels.PRReady, or labels.NeedsHuman. It also returns skipped blocked issue numbers.
func SelectNextIssue(ctx context.Context, gh IssueQueueClient, labels LabelsConfig) (*SelectedIssue, []int, error) {
	lbls := labels.WithDefaults()
	issues, err := gh.ListIssuesByLabel(ctx, lbls.Approved)
	if err != nil {
		return nil, nil, err
	}

	candidates := make([]Issue, 0, len(issues))
	for _, issue := range issues {
		if issue.PullRequest != nil {
			continue
		}
		if issue.HasLabel(lbls.InProgress) || issue.HasLabel(lbls.PRReady) || issue.HasLabel(lbls.NeedsHuman) {
			continue
		}
		candidates = append(candidates, issue)
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].Number < candidates[j].Number
	})

	var blocked []int
	for _, candidate := range candidates {
		blockers, err := gh.ListBlockedBy(ctx, candidate.Number)
		if err != nil {
			return nil, blocked, fmt.Errorf("check blocked_by for #%d: %w", candidate.Number, err)
		}
		hasOpenBlocker := false
		for _, b := range blockers {
			if strings.EqualFold(b.State, "open") {
				hasOpenBlocker = true
				break
			}
		}
		if hasOpenBlocker {
			blocked = append(blocked, candidate.Number)
			continue
		}
		return &SelectedIssue{
			Number:         candidate.Number,
			Title:          candidate.Title,
			FormattedTitle: FormatIssueTitle(candidate.Title),
		}, blocked, nil
	}

	return nil, blocked, nil
}

func extractBranchIssueNumber(ref, branchPrefix string) (int, bool) {
	if !strings.HasPrefix(ref, branchPrefix) {
		return 0, false
	}
	rest := strings.TrimPrefix(ref, branchPrefix)
	if !strings.HasPrefix(rest, "issue-") {
		return 0, false
	}
	digits := strings.TrimPrefix(rest, "issue-")
	end := 0
	for end < len(digits) && digits[end] >= '0' && digits[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	if end < len(digits) {
		sep := digits[end]
		if sep != '-' && sep != '_' && sep != '/' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(digits[:end])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// ActiveWorkFilter scopes open agent PR counting to the repository and trusted actors.
type ActiveWorkFilter struct {
	BranchPrefix    string
	InProgressLabel string
	RepoOwner       string
	RepoName        string
	AllowedAuthors  []string
}

// CountActiveAgentWork counts open same-repo trusted PRs whose head branch starts
// with filter.BranchPrefix plus open non-PR issues labeled filter.InProgressLabel
// that do not yet have a matching open agent PR (avoiding double-counting).
func CountActiveAgentWork(ctx context.Context, gh IssueQueueClient, filter ActiveWorkFilter) (int, error) {
	prefix, err := ValidateBranchPrefix(filter.BranchPrefix)
	if err != nil {
		return 0, err
	}
	label := strings.TrimSpace(filter.InProgressLabel)
	if label == "" {
		label = DefaultLabelInProgress
	}

	openPRs, err := gh.ListOpenPullRequests(ctx)
	if err != nil {
		return 0, err
	}
	inProgressIssues, err := gh.ListIssuesByLabel(ctx, label)
	if err != nil {
		return 0, err
	}

	repoOwner := strings.TrimSpace(filter.RepoOwner)
	repoName := strings.TrimSpace(filter.RepoName)
	targetFullName := ""
	if repoOwner != "" && repoName != "" {
		targetFullName = repoOwner + "/" + repoName
	}
	allowedSet := buildAllowedAuthorSet(filter.AllowedAuthors)

	active := 0
	seenIssues := make(map[int]struct{})
	for _, pr := range openPRs {
		ref := strings.TrimSpace(pr.Head.Ref)
		if !strings.HasPrefix(ref, prefix) {
			continue
		}
		if targetFullName != "" && pr.Head.Repo != nil && strings.TrimSpace(pr.Head.Repo.FullName) != "" &&
			!strings.EqualFold(strings.TrimSpace(pr.Head.Repo.FullName), targetFullName) {
			continue
		}
		if repoOwner != "" && !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, repoOwner, allowedSet) {
			continue
		}
		active++
		if n, ok := extractBranchIssueNumber(ref, prefix); ok {
			seenIssues[n] = struct{}{}
		}
	}
	for _, issue := range inProgressIssues {
		if issue.PullRequest != nil {
			continue
		}
		if _, hasPR := seenIssues[issue.Number]; hasPR {
			continue
		}
		active++
	}
	return active, nil
}

// InjectConversationTitle inserts --title=Issue #<N>: <title> directly after
// `agentapi new-conversation` when an issue was selected.
func InjectConversationTitle(args []string, issueNum int, formattedTitle string) []string {
	out := make([]string, len(args))
	copy(out, args)
	if issueNum <= 0 || len(args) < 2 {
		return out
	}
	if filepath.Base(args[0]) != "agentapi" || args[1] != "new-conversation" {
		return out
	}
	titleArg := fmt.Sprintf("--title=Issue #%d", issueNum)
	if formattedTitle != "" {
		titleArg = fmt.Sprintf("--title=Issue #%d: %s", issueNum, formattedTitle)
	}
	result := make([]string, 0, len(args)+1)
	result = append(result, args[0], args[1], titleArg)
	result = append(result, args[2:]...)
	return result
}

// GateOptions configures RunGate execution.
type GateOptions struct {
	SkipQueue          bool
	MaxOpenAgentPRs    int
	BranchPrefix       string
	Labels             LabelsConfig
	RepoDir            string
	StateDir           string
	RepoOwner          string
	RepoName           string
	AllowedAuthors     []string
	QueueClientFactory func(context.Context) (IssueQueueClient, error)
	CheckQuota         func(context.Context) (*QuotaResult, error)
	CmdArgs            []string
	Stdout             io.Writer
}

// RunGate checks upstream WIP caps, the issue queue, and live Gemini quota before launching CmdArgs.
func RunGate(ctx context.Context, opts GateOptions) ([]string, bool, error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	if repoDir := strings.TrimSpace(opts.RepoDir); repoDir != "" {
		stateDir, err := NormalizeStateDirName(opts.StateDir, DefaultStateDir)
		if err != nil {
			return nil, false, err
		}
		lockDir := filepath.Join(repoDir, stateDir)
		var (
			launchArgs   []string
			shouldLaunch bool
		)
		err = WithRoleRunLock(lockDir, RoleIssueWorker, func() error {
			var runErr error
			launchArgs, shouldLaunch, runErr = runGateUnlocked(ctx, opts, stdout)
			return runErr
		})
		if errors.Is(err, ErrLockBusy) {
			fmt.Fprintln(stdout, "gate: another run is already in progress; skipping.")
			return nil, false, nil
		}
		return launchArgs, shouldLaunch, err
	}
	return runGateUnlocked(ctx, opts, stdout)
}

func runGateUnlocked(ctx context.Context, opts GateOptions, stdout io.Writer) ([]string, bool, error) {
	lbls := opts.Labels.WithDefaults()

	var selectedNum int
	var selectedTitle string
	if !opts.SkipQueue {
		gh, err := opts.QueueClientFactory(ctx)
		if err != nil {
			return nil, false, err
		}
		if opts.MaxOpenAgentPRs > 0 {
			active, err := CountActiveAgentWork(ctx, gh, ActiveWorkFilter{
				BranchPrefix:    opts.BranchPrefix,
				InProgressLabel: lbls.InProgress,
				RepoOwner:       opts.RepoOwner,
				RepoName:        opts.RepoName,
				AllowedAuthors:  opts.AllowedAuthors,
			})
			if err != nil {
				return nil, false, fmt.Errorf("count open agent work: %w", err)
			}
			if active >= opts.MaxOpenAgentPRs {
				fmt.Fprintf(stdout, "gate: %d/%d open agent PRs/in-flight issues waiting on review/merge; skipping.\n", active, opts.MaxOpenAgentPRs)
				return nil, false, nil
			}
		}
		selected, blocked, err := SelectNextIssue(ctx, gh, lbls)
		if err != nil {
			return nil, false, err
		}
		if selected == nil {
			if len(blocked) > 0 {
				refs := make([]string, len(blocked))
				for i, n := range blocked {
					refs[i] = fmt.Sprintf("#%d", n)
				}
				fmt.Fprintf(stdout, "gate: no unblocked %s issues in queue (blocked: %s); skipping.\n", lbls.Approved, strings.Join(refs, ", "))
			} else {
				fmt.Fprintf(stdout, "gate: no unblocked %s issues in queue; skipping.\n", lbls.Approved)
			}
			return nil, false, nil
		}
		selectedNum = selected.Number
		selectedTitle = selected.FormattedTitle
		if selectedTitle != "" {
			fmt.Fprintf(stdout, "gate: found unblocked issue #%d: %s\n", selectedNum, selectedTitle)
		} else {
			fmt.Fprintf(stdout, "gate: found unblocked issue #%d\n", selectedNum)
		}
	}

	quota, err := opts.CheckQuota(ctx)
	if err != nil {
		return nil, false, err
	}
	if !quota.OK {
		fmt.Fprintf(stdout, "gate: quota below low-water mark (%s); skipping.\n", quota.Summary)
		return nil, false, nil
	}

	fmt.Fprintf(stdout, "gate: quota ok (%s); launching command.\n", quota.Summary)
	return InjectConversationTitle(opts.CmdArgs, selectedNum, selectedTitle), true, nil
}
