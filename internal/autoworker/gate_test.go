package autoworker

import (
	"bytes"
	"context"
	"net/http"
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
