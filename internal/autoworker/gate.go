package autoworker

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// IssueQueueClient is the GitHub subset required by gate issue selection.
type IssueQueueClient interface {
	ListApprovedIssues(ctx context.Context) ([]Issue, error)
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

// SelectNextIssue picks the lowest-numbered open unblocked agent:approved issue,
// skipping pull requests and issues labeled agent:in-progress or agent:pr-ready.
// It also returns the list of candidate issue numbers skipped due to open blockers.
func SelectNextIssue(ctx context.Context, gh IssueQueueClient) (*SelectedIssue, []int, error) {
	issues, err := gh.ListApprovedIssues(ctx)
	if err != nil {
		return nil, nil, err
	}

	candidates := make([]Issue, 0, len(issues))
	for _, issue := range issues {
		if issue.PullRequest != nil {
			continue
		}
		if issue.HasLabel("agent:in-progress") || issue.HasLabel("agent:pr-ready") {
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
	QueueClientFactory func(context.Context) (IssueQueueClient, error)
	CheckQuota         func(context.Context) (*QuotaResult, error)
	CmdArgs            []string
	Stdout             io.Writer
}

// RunGate checks the issue queue and live Gemini quota before launching CmdArgs.
func RunGate(ctx context.Context, opts GateOptions) ([]string, bool, error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}

	var selectedNum int
	var selectedTitle string
	if !opts.SkipQueue {
		gh, err := opts.QueueClientFactory(ctx)
		if err != nil {
			return nil, false, err
		}
		selected, blocked, err := SelectNextIssue(ctx, gh)
		if err != nil {
			return nil, false, err
		}
		if selected == nil {
			if len(blocked) > 0 {
				refs := make([]string, len(blocked))
				for i, n := range blocked {
					refs[i] = fmt.Sprintf("#%d", n)
				}
				fmt.Fprintf(stdout, "gate: no unblocked agent:approved issues in queue (blocked: %s); skipping.\n", strings.Join(refs, ", "))
			} else {
				fmt.Fprintln(stdout, "gate: no unblocked agent:approved issues in queue; skipping.")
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
