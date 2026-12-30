package ctl

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFormatIssueTitle(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"  hello   world\t\nfoo  ", "hello world foo"},
		{"", ""},
		{strings.Repeat("a", 60), strings.Repeat("a", 60)},
		{strings.Repeat("a", 61), strings.Repeat("a", 57) + "..."},
		{strings.Repeat("a", 56) + "   extra words beyond sixty chars", strings.Repeat("a", 56) + "..."},
		{strings.Repeat("é", 62), strings.Repeat("é", 57) + "..."},
	}
	for _, tc := range cases {
		if got := FormatIssueTitle(tc.in); got != tc.want {
			t.Errorf("FormatIssueTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestInjectConversationTitle(t *testing.T) {
	orig := []string{
		"/Users/alice/.gemini/antigravity/bin/agentapi",
		"new-conversation",
		"--model=gemini-pro",
		"--",
		"prompt",
	}
	got := InjectConversationTitle(orig, 26, "Short title")
	want := []string{
		"/Users/alice/.gemini/antigravity/bin/agentapi",
		"new-conversation",
		"--title=Issue #26: Short title",
		"--model=gemini-pro",
		"--",
		"prompt",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("InjectConversationTitle = %#v, want %#v", got, want)
	}
	if len(orig) != 5 || orig[2] != "--model=gemini-pro" {
		t.Fatalf("original slice mutated: %#v", orig)
	}

	gotEmpty := InjectConversationTitle([]string{"agentapi", "new-conversation", "--", "p"}, 26, "")
	if gotEmpty[2] != "--title=Issue #26" {
		t.Fatalf("got %q, want --title=Issue #26", gotEmpty[2])
	}

	other := []string{"echo", "new-conversation", "hi"}
	if gotOther := InjectConversationTitle(other, 26, "Title"); !reflect.DeepEqual(gotOther, other) {
		t.Fatalf("non-agentapi modified: %#v", gotOther)
	}
}

func TestRunGateQueueSelectionAndQuota(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues":
			_, _ = w.Write([]byte(`[
				{"number": 2, "title": "Already active", "state": "open", "labels": [{"name": "agent:approved"}, {"name": "agent:in-progress"}]},
				{"number": 3, "title": "Blocked issue", "state": "open", "labels": [{"name": "agent:approved"}]},
				{"number": 4, "title": "PR ready issue", "state": "open", "labels": [{"name": "agent:approved"}, {"name": "agent:pr-ready"}]},
				{"number": 6, "title": "Needs human issue", "state": "open", "labels": [{"name": "agent:approved"}, {"name": "agent:needs-human"}]},
				{"number": 8, "title": "   First   unblocked issue with a very long title exceeding sixty runes   ", "state": "open", "labels": [{"name": "agent:approved"}]},
				{"number": 5, "title": "Closed blocker candidate", "state": "open", "labels": [{"name": "agent:approved"}]}
			]`))
		case "/repos/o/r/issues/3/dependencies/blocked_by":
			_, _ = w.Write([]byte(`[{"number": 2, "state": "open"}]`))
		case "/repos/o/r/issues/5/dependencies/blocked_by":
			_, _ = w.Write([]byte(`[{"number": 1, "state": "closed"}]`))
		default:
			http.NotFound(w, r)
		}
	})

	var stdout bytes.Buffer
	quotaCalled := 0
	launchArgs, shouldLaunch, err := RunGate(context.Background(), GateOptions{
		QueueClientFactory: func(context.Context) (IssueQueueClient, error) {
			return &GitHubClient{
				BaseURL:    "http://github.test",
				Owner:      "o",
				Repo:       "r",
				HTTPClient: newTestHTTPClient(handler),
			}, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalled++
			return &QuotaResult{
				Remaining5H:     0.80,
				RemainingWeekly: 0.70,
				Min5H:           0.25,
				MinWeekly:       0.20,
				OK:              true,
				Summary:         "5h=80.0% (min 25%), weekly=70.0% (min 20%)",
			}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--model=m", "--", "hello"},
		Stdout:  &stdout,
	})
	if err != nil {
		t.Fatalf("RunGate: %v", err)
	}
	if !shouldLaunch || quotaCalled != 1 {
		t.Fatalf("shouldLaunch=%v quotaCalled=%d", shouldLaunch, quotaCalled)
	}
	want := []string{"agentapi", "new-conversation", "--title=Issue #5: Closed blocker candidate", "--model=m", "--", "hello"}
	if !reflect.DeepEqual(launchArgs, want) {
		t.Fatalf("launchArgs = %#v, want %#v", launchArgs, want)
	}
	if !strings.Contains(stdout.String(), "gate: found unblocked issue #5: Closed blocker candidate") {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}
}

func TestRunGateEmptyQueueSkipsQuota(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues":
			_, _ = w.Write([]byte(`[{"number": 3, "title": "Blocked", "state": "open", "labels": [{"name": "agent:approved"}]}]`))
		case "/repos/o/r/issues/3/dependencies/blocked_by":
			_, _ = w.Write([]byte(`[{"number": 2, "state": "open"}]`))
		default:
			http.NotFound(w, r)
		}
	})

	var stdout bytes.Buffer
	quotaCalled := false
	_, shouldLaunch, err := RunGate(context.Background(), GateOptions{
		QueueClientFactory: func(context.Context) (IssueQueueClient, error) {
			return &GitHubClient{
				BaseURL:    "http://github.test",
				Owner:      "o",
				Repo:       "r",
				HTTPClient: newTestHTTPClient(handler),
			}, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalled = true
			return &QuotaResult{OK: true}, nil
		},
		CmdArgs: []string{"echo", "hi"},
		Stdout:  &stdout,
	})
	if err != nil {
		t.Fatalf("RunGate: %v", err)
	}
	if shouldLaunch {
		t.Fatal("expected shouldLaunch=false")
	}
	if quotaCalled {
		t.Fatal("expected quota check to be skipped when no issue qualifies")
	}
	if !strings.Contains(stdout.String(), "blocked: #3") {
		t.Fatalf("expected blocked issue in output, got %q", stdout.String())
	}
}

func TestRunGateSkipQueueAndLowQuotaSilentExit(t *testing.T) {
	queueCalled := false
	var stdout bytes.Buffer
	_, shouldLaunch, err := RunGate(context.Background(), GateOptions{
		SkipQueue: true,
		QueueClientFactory: func(context.Context) (IssueQueueClient, error) {
			queueCalled = true
			return nil, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: false, Summary: "5h=10.0% (min 25%), weekly=50.0% (min 20%)"}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation"},
		Stdout:  &stdout,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if queueCalled {
		t.Fatal("queue check should be skipped when SkipQueue=true")
	}
	if shouldLaunch {
		t.Fatal("expected shouldLaunch=false on low quota")
	}
	if !strings.Contains(stdout.String(), "gate: quota below low-water mark (5h=10.0% (min 25%), weekly=50.0% (min 20%)); skipping.") {
		t.Fatalf("expected low-quota deferral log, got %q", stdout.String())
	}
}

func TestRunGateWIPCapDeduplicationAndDisable(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/pulls":
			_, _ = w.Write([]byte(`[
				{"number": 10, "user": {"login": "o"}, "author_association": "OWNER", "head": {"ref": "auto/issue-1", "sha": "aaa1111", "repo": {"full_name": "o/r"}}},
				{"number": 11, "user": {"login": "builder[bot]"}, "author_association": "NONE", "head": {"ref": "auto/issue-2-fix", "sha": "bbb2222", "repo": {"full_name": "o/r"}}},
				{"number": 12, "user": {"login": "o"}, "author_association": "OWNER", "head": {"ref": "feature/manual", "sha": "ccc3333", "repo": {"full_name": "o/r"}}},
				{"number": 13, "user": {"login": "stranger"}, "author_association": "NONE", "head": {"ref": "auto/issue-3", "sha": "ddd4444", "repo": {"full_name": "stranger/r"}}},
				{"number": 14, "user": {"login": "stranger"}, "author_association": "NONE", "head": {"ref": "auto/fork-spam", "sha": "eee5555", "repo": {"full_name": "o/r"}}}
			]`))
		case "/repos/o/r/issues":
			switch r.URL.Query().Get("labels") {
			case "custom:wip", "agent:in-progress":
				_, _ = w.Write([]byte(`[
					{"number": 1, "state": "open", "labels": [{"name": "agent:in-progress"}]},
					{"number": 2, "state": "open", "labels": [{"name": "agent:in-progress"}]},
					{"number": 3, "state": "open", "labels": [{"name": "agent:in-progress"}]},
					{"number": 99, "state": "open", "labels": [{"name": "agent:in-progress"}], "pull_request": {"url": "http://pr/99"}}
				]`))
			case "custom:ready", "agent:approved":
				_, _ = w.Write([]byte(`[
					{"number": 4, "title": "Next work", "state": "open", "labels": [{"name": "custom:ready"}]}
				]`))
			default:
				http.NotFound(w, r)
			}
		case "/repos/o/r/issues/4/dependencies/blocked_by":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	})
	mkClient := func(context.Context) (IssueQueueClient, error) {
		return &GitHubClient{
			BaseURL:    "http://github.test",
			Owner:      "o",
			Repo:       "r",
			HTTPClient: newTestHTTPClient(handler),
		}, nil
	}

	// Active count should be 3: auto/issue-1 (PR+issue deduplicated), auto/issue-2-fix (trusted bot, PR+issue deduplicated), issue #3 (fork PR #13 ignored, untrusted PR #14 ignored).
	customLabels := LabelsConfig{Approved: "custom:ready", InProgress: "custom:wip", PRReady: "custom:done"}
	var stdout bytes.Buffer
	quotaCalls := 0
	_, shouldLaunch, err := RunGate(context.Background(), GateOptions{
		MaxOpenAgentPRs:    3,
		BranchPrefix:       "auto/",
		Labels:             customLabels,
		RepoOwner:          "o",
		RepoName:           "r",
		AllowedAuthors:     []string{"builder[bot]"},
		QueueClientFactory: mkClient,
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:  &stdout,
	})
	if err != nil {
		t.Fatalf("RunGate at cap: %v", err)
	}
	if shouldLaunch || quotaCalls != 0 {
		t.Fatalf("expected deferral with 0 quota calls, got shouldLaunch=%v quotaCalls=%d", shouldLaunch, quotaCalls)
	}
	if !strings.Contains(stdout.String(), "gate: 3/3 open agent PRs/in-flight issues waiting on review/merge; skipping.") {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}

	// Below cap (cap=4) launches using custom approved label.
	stdout.Reset()
	_, shouldLaunch, err = RunGate(context.Background(), GateOptions{
		MaxOpenAgentPRs:    4,
		BranchPrefix:       "auto/",
		Labels:             customLabels,
		RepoOwner:          "o",
		RepoName:           "r",
		AllowedAuthors:     []string{"builder[bot]"},
		QueueClientFactory: mkClient,
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:  &stdout,
	})
	if err != nil || !shouldLaunch || quotaCalls != 1 {
		t.Fatalf("below cap = (shouldLaunch=%v, quotaCalls=%d, err=%v)", shouldLaunch, quotaCalls, err)
	}

	// Cap=0 disables WIP check and launches.
	_, shouldLaunch, err = RunGate(context.Background(), GateOptions{
		MaxOpenAgentPRs:    0,
		Labels:             customLabels,
		QueueClientFactory: mkClient,
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalls++
			return &QuotaResult{OK: true, Summary: "ok"}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:  &stdout,
	})
	if err != nil || !shouldLaunch || quotaCalls != 2 {
		t.Fatalf("disabled cap = (shouldLaunch=%v, quotaCalls=%d, err=%v)", shouldLaunch, quotaCalls, err)
	}
}

func TestSelectNextIssueSkipsNeedsHumanAndUnapproved(t *testing.T) {
	// 1. Default agent:needs-human is skipped even if agent:approved is still present.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues":
			switch r.URL.Query().Get("labels") {
			case DefaultLabelApproved:
				_, _ = w.Write([]byte(`[
					{"number": 10, "title": "Needs human default", "state": "open", "labels": [{"name": "agent:approved"}, {"name": "agent:needs-human"}]}
				]`))
			case "custom:approved":
				_, _ = w.Write([]byte(`[
					{"number": 11, "title": "Needs human custom", "state": "open", "labels": [{"name": "custom:approved"}, {"name": "custom:needs-human"}]},
					{"number": 12, "title": "Eligible custom", "state": "open", "labels": [{"name": "custom:approved"}]}
				]`))
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		case "/repos/o/r/issues/12/dependencies/blocked_by":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	})
	client := &GitHubClient{
		BaseURL:    "http://github.test",
		Owner:      "o",
		Repo:       "r",
		HTTPClient: newTestHTTPClient(handler),
	}

	selected, blocked, err := SelectNextIssue(context.Background(), client, LabelsConfig{})
	if err != nil {
		t.Fatalf("SelectNextIssue default: %v", err)
	}
	if selected != nil || len(blocked) != 0 {
		t.Fatalf("expected nil selection for agent:needs-human issue, got selected=%+v blocked=%v", selected, blocked)
	}

	// 2. Custom NeedsHuman label is skipped while next eligible issue is selected.
	customLabels := LabelsConfig{Approved: "custom:approved", NeedsHuman: "custom:needs-human"}
	selected, blocked, err = SelectNextIssue(context.Background(), client, customLabels)
	if err != nil {
		t.Fatalf("SelectNextIssue custom: %v", err)
	}
	if selected == nil || selected.Number != 12 || len(blocked) != 0 {
		t.Fatalf("expected issue #12, got selected=%+v blocked=%v", selected, blocked)
	}

	// 3. Re-running RunGate skips an issue after handoff (agent:approved removed, agent:needs-human added).
	handoffHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues":
			// GitHub's labels=agent:approved query returns empty once agent:approved is removed.
			if r.URL.Query().Get("labels") == DefaultLabelApproved {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	var stdout bytes.Buffer
	quotaCalled := false
	_, shouldLaunch, err := RunGate(context.Background(), GateOptions{
		QueueClientFactory: func(context.Context) (IssueQueueClient, error) {
			return &GitHubClient{
				BaseURL:    "http://github.test",
				Owner:      "o",
				Repo:       "r",
				HTTPClient: newTestHTTPClient(handoffHandler),
			}, nil
		},
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			quotaCalled = true
			return &QuotaResult{OK: true}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:  &stdout,
	})
	if err != nil {
		t.Fatalf("RunGate after handoff: %v", err)
	}
	if shouldLaunch || quotaCalled {
		t.Fatalf("expected skip after agent:approved removal, got shouldLaunch=%v quotaCalled=%v", shouldLaunch, quotaCalled)
	}
}

func TestRunGateRunLockSkipsWhenBusy(t *testing.T) {
	dir := t.TempDir()
	lockDir := filepath.Join(dir, DefaultStateDir)

	var stdout bytes.Buffer
	err := WithRoleRunLock(lockDir, RoleIssueWorker, func() error {
		launchArgs, shouldLaunch, runErr := RunGate(context.Background(), GateOptions{
			RepoDir:   dir,
			StateDir:  DefaultStateDir,
			SkipQueue: true,
			QueueClientFactory: func(context.Context) (IssueQueueClient, error) {
				t.Fatal("QueueClientFactory must not be called while run lock is held")
				return nil, nil
			},
			CheckQuota: func(context.Context) (*QuotaResult, error) {
				t.Fatal("CheckQuota must not be called while run lock is held")
				return nil, nil
			},
			CmdArgs: []string{"agentapi", "new-conversation", "--", "go"},
			Stdout:  &stdout,
		})
		if runErr != nil {
			t.Fatalf("RunGate while locked: %v", runErr)
		}
		if shouldLaunch || len(launchArgs) != 0 {
			t.Fatalf("expected clean no-op while locked, got shouldLaunch=%v args=%v", shouldLaunch, launchArgs)
		}
		if !strings.Contains(stdout.String(), "another run is already in progress") {
			t.Fatalf("expected busy status line, got %q", stdout.String())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithRoleRunLock: %v", err)
	}

	// Once released, RunGate proceeds normally.
	stdout.Reset()
	launchArgs, shouldLaunch, err := RunGate(context.Background(), GateOptions{
		RepoDir:   dir,
		StateDir:  DefaultStateDir,
		SkipQueue: true,
		CheckQuota: func(context.Context) (*QuotaResult, error) {
			return &QuotaResult{OK: true, Summary: "5h=90% weekly=80%"}, nil
		},
		CmdArgs: []string{"agentapi", "new-conversation", "--", "go"},
		Stdout:  &stdout,
	})
	if err != nil {
		t.Fatalf("RunGate after unlock: %v", err)
	}
	if !shouldLaunch || len(launchArgs) == 0 {
		t.Fatalf("expected launch after unlock, got shouldLaunch=%v args=%v", shouldLaunch, launchArgs)
	}
}
