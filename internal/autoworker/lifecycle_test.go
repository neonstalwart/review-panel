package autoworker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestExtractLeadingLifecycleState(t *testing.T) {
	cases := []struct {
		title string
		want  string
	}{
		{"⏳ Review PR #1", "running"},
		{"❓ Review PR #2", "clarify"},
		{"✋ Review PR #3", "approval"},
		{"🔴 Review PR #4", "caution"},
		{"\u26a0\ufe0f Review PR #5", "degraded"},
		{"\u26a0 Review PR #5b", "degraded"},
		{"🟡 Review PR #6", "warning"},
		{"🟢 Review PR #7", "clean"},
		{"✅ Review PR #8", "done"},
		{"🔴 🟢 Stacked PR #9", "caution"},
		{"  🟡  ✅ Stacked PR #10", "warning"},
		{"🚀 Review PR #11 🔴", ""},
		{"Plain title", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ExtractLeadingLifecycleState(tc.title); got != tc.want {
			t.Errorf("ExtractLeadingLifecycleState(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}
}

func TestMergeLifecycleTags(t *testing.T) {
	cases := []struct {
		name        string
		meta        []string
		ann         []string
		origin      string
		wantTags    []string
		wantChanged bool
	}{
		{
			name:        "manual adds root and manual while preserving existing",
			meta:        nil,
			ann:         []string{"custom", "custom", " "},
			origin:      "manual",
			wantTags:    []string{"custom", TagReviewPanel, TagReviewPanelManual},
			wantChanged: true,
		},
		{
			name:        "auto already present in metadata skips write",
			meta:        []string{TagReviewPanel, TagReviewPanelAuto},
			ann:         []string{"keep"},
			origin:      "auto",
			wantTags:    []string{"keep"},
			wantChanged: false,
		},
		{
			name:        "auto requested preserves existing annotation tags",
			meta:        nil,
			ann:         []string{"team-a"},
			origin:      "auto",
			wantTags:    []string{"team-a", TagReviewPanel, TagReviewPanelAuto},
			wantChanged: true,
		},
		{
			name:        "manual tag in annotations is never downgraded to auto",
			meta:        nil,
			ann:         []string{"keep", TagReviewPanelManual},
			origin:      "auto",
			wantTags:    []string{"keep", TagReviewPanelManual, TagReviewPanel},
			wantChanged: true,
		},
		{
			name:        "manual tag in metadata is never downgraded to auto",
			meta:        []string{TagReviewPanel, TagReviewPanelManual},
			ann:         []string{"keep"},
			origin:      "auto",
			wantTags:    []string{"keep"},
			wantChanged: false,
		},
		{
			name:        "auto inferred from annotations without requested origin",
			meta:        nil,
			ann:         []string{TagReviewPanel, TagReviewPanelAuto},
			origin:      "",
			wantTags:    []string{TagReviewPanel, TagReviewPanelAuto},
			wantChanged: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTags, gotChanged := MergeLifecycleTags(tc.meta, tc.ann, tc.origin)
			if gotChanged != tc.wantChanged || !reflect.DeepEqual(gotTags, tc.wantTags) {
				t.Fatalf("MergeLifecycleTags = (%v, %v), want (%v, %v)", gotTags, gotChanged, tc.wantTags, tc.wantChanged)
			}
		})
	}
}

func TestIsAutoArchiveEligible(t *testing.T) {
	mk := func(meta, ann []string, title, runState string, pinned, starred, archived bool) *ConversationInfo {
		return &ConversationInfo{
			ID:          "conv-1",
			Metadata:    ConversationMetadata{Tags: meta},
			Annotations: ConversationAnnotations{Title: title, Tags: ann, Pinned: pinned, Starred: starred, Archived: archived},
			State:       ConversationState{RunState: runState},
		}
	}
	cases := []struct {
		name string
		info *ConversationInfo
		want bool
	}{
		{"nil", nil, false},
		{"meta auto clean idle", mk([]string{TagReviewPanelAuto}, nil, "🟢 PR #1", "RUN_STATE_IDLE", false, false, false), true},
		{"ann auto done idle", mk(nil, []string{TagReviewPanelAuto}, "✅ PR #2", "RUN_STATE_IDLE", false, false, false), true},
		{"archived", mk([]string{TagReviewPanelAuto}, nil, "🟢 PR #3", "RUN_STATE_IDLE", false, false, true), false},
		{"pinned", mk([]string{TagReviewPanelAuto}, nil, "🟢 PR #4", "RUN_STATE_IDLE", true, false, false), false},
		{"starred", mk([]string{TagReviewPanelAuto}, nil, "✅ PR #5", "RUN_STATE_IDLE", false, true, false), false},
		{"running", mk([]string{TagReviewPanelAuto}, nil, "🟢 PR #6", "RUN_STATE_RUNNING", false, false, false), false},
		{"cancelling", mk([]string{TagReviewPanelAuto}, nil, "✅ PR #7", "RUN_STATE_CANCELLING", false, false, false), false},
		{"manual blocked", mk(nil, []string{TagReviewPanelManual}, "🟢 PR #8", "RUN_STATE_IDLE", false, false, false), false},
		{"both manual and auto blocked", mk([]string{TagReviewPanelAuto}, []string{TagReviewPanelManual}, "🟢 PR #9", "RUN_STATE_IDLE", false, false, false), false},
		{"only root tag blocked", mk([]string{TagReviewPanel}, nil, "🟢 PR #10", "RUN_STATE_IDLE", false, false, false), false},
		{"untagged blocked", mk(nil, nil, "🟢 PR #11", "RUN_STATE_IDLE", false, false, false), false},
		{"running prefix blocked", mk([]string{TagReviewPanelAuto}, nil, "⏳ PR #12", "RUN_STATE_IDLE", false, false, false), false},
		{"clarify prefix blocked", mk([]string{TagReviewPanelAuto}, nil, "❓ PR #13", "RUN_STATE_IDLE", false, false, false), false},
		{"approval prefix blocked", mk([]string{TagReviewPanelAuto}, nil, "✋ PR #14", "RUN_STATE_IDLE", false, false, false), false},
		{"caution prefix blocked", mk([]string{TagReviewPanelAuto}, nil, "🔴 PR #15", "RUN_STATE_IDLE", false, false, false), false},
		{"degraded prefix blocked", mk([]string{TagReviewPanelAuto}, nil, "⚠️ PR #16", "RUN_STATE_IDLE", false, false, false), false},
		{"warning prefix blocked", mk([]string{TagReviewPanelAuto}, nil, "🟡 PR #17", "RUN_STATE_IDLE", false, false, false), false},
		{"stacked caution+clean blocked", mk([]string{TagReviewPanelAuto}, nil, "🔴 🟢 PR #18", "RUN_STATE_IDLE", false, false, false), false},
		{"no prefix blocked", mk([]string{TagReviewPanelAuto}, nil, "PR #19", "RUN_STATE_IDLE", false, false, false), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsAutoArchiveEligible(tc.info); got != tc.want {
				t.Fatalf("IsAutoArchiveEligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestListConversationsAndUpdateConversationAnnotations(t *testing.T) {
	var seen []struct {
		path string
		body string
	}
	client := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen = append(seen, struct {
			path string
			body string
		}{path: r.URL.Path, body: string(raw)})
		if r.URL.Path == "/product.v1.ConversationService/ListConversations" {
			if r.Header.Get("Connect-Protocol-Version") != "1" || r.Header.Get("x-antigravity-csrf-token") != "tok" {
				t.Errorf("missing LS headers: %v", r.Header)
			}
			_, _ = w.Write([]byte(`{"conversations":[{"id":"c1","annotations":{"title":"🟢 PR #1"}}],"nextPageToken":"p2"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))

	resp, err := ListConversations(context.Background(), client, "127.0.0.1:8080", "tok", ListConversationsRequest{
		PageSize:        100,
		IncludeArchived: false,
	})
	if err != nil || len(resp.Conversations) != 1 || resp.NextPageToken != "p2" {
		t.Fatalf("ListConversations = (%+v, %v)", resp, err)
	}
	if strings.Contains(seen[0].body, `"tags"`) {
		t.Fatalf("unexpected tags filter in ListConversations body: %s", seen[0].body)
	}

	if err := UpdateConversationAnnotations(context.Background(), client, "127.0.0.1:8080", "tok", "c1", ConversationAnnotationsUpdate{
		Tags: []string{"a", TagReviewPanel, TagReviewPanelAuto},
	}); err != nil {
		t.Fatalf("UpdateConversationAnnotations: %v", err)
	}
	if seen[1].path != "/product.v1.ConversationService/UpdateConversation" {
		t.Fatalf("unexpected path: %s", seen[1].path)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(seen[1].body), &decoded); err != nil {
		t.Fatal(err)
	}
	ann := decoded["annotations"].(map[string]any)
	for _, omitted := range []string{"title", "archived", "pinned", "starred"} {
		if _, exists := ann[omitted]; exists {
			t.Fatalf("expected unset field %q omitted from partial update: %s", omitted, seen[1].body)
		}
	}
}

func TestSweepAutoArchiveConversationsPaginationAndTolerance(t *testing.T) {
	pages := []*ListConversationsResponse{
		{
			Conversations: []ConversationInfo{
				{ID: "auto-ok-1", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "🟢 PR #1"}},
				{ID: "auto-fail", Annotations: ConversationAnnotations{Title: "✅ PR #2", Tags: []string{TagReviewPanelAuto}}},
				{ID: "bad/id", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "🟢 PR #3"}},
				{ID: "manual-1", Annotations: ConversationAnnotations{Title: "🟢 PR #4", Tags: []string{TagReviewPanelManual}}},
			},
			NextPageToken: "tok-2",
		},
		{
			Conversations: []ConversationInfo{
				{ID: "auto-ok-2", Annotations: ConversationAnnotations{Title: "✅ PR #5", Tags: []string{TagReviewPanelAuto}}},
			},
			NextPageToken: "tok-2", // repeated token stops loop
		},
	}
	listCalls := 0
	var archived []string
	res, err := SweepAutoArchiveConversations(context.Background(), ArchiveSweepOptions{
		List: func(_ context.Context, req ListConversationsRequest) (*ListConversationsResponse, error) {
			if len(req.Tags) != 0 || req.IncludeArchived || req.PageSize != 100 {
				t.Errorf("unexpected list req: %+v", req)
			}
			p := pages[listCalls]
			listCalls++
			return p, nil
		},
		Archive: func(_ context.Context, convID string) error {
			if convID == "auto-fail" {
				return errors.New("boom")
			}
			archived = append(archived, convID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("SweepAutoArchiveConversations: %v", err)
	}
	if listCalls != 2 {
		t.Fatalf("listCalls = %d, want 2", listCalls)
	}
	if !reflect.DeepEqual(archived, []string{"auto-ok-1", "auto-ok-2"}) || !reflect.DeepEqual(res.Swept, archived) {
		t.Fatalf("archived=%v swept=%v", archived, res.Swept)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "auto-fail") {
		t.Fatalf("unexpected errors: %v", res.Errors)
	}

	// Dry-run does not invoke Archive callback.
	dryRes, err := SweepAutoArchiveConversations(context.Background(), ArchiveSweepOptions{
		DryRun: true,
		List: func(context.Context, ListConversationsRequest) (*ListConversationsResponse, error) {
			return &ListConversationsResponse{Conversations: pages[0].Conversations}, nil
		},
		Archive: func(context.Context, string) error {
			t.Fatal("Archive must not be called in dry-run")
			return nil
		},
	})
	if err != nil || !reflect.DeepEqual(dryRes.Swept, []string{"auto-ok-1", "auto-fail"}) {
		t.Fatalf("dryRun = (%+v, %v)", dryRes, err)
	}
}

func TestTagAutoReviewConversation(t *testing.T) {
	var updates []string
	client := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"conversation":{"id":"c1","annotations":{"tags":["existing"]}}}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))

	if err := TagAutoReviewConversation(context.Background(), client, "127.0.0.1:8080", "tok", "c1"); err != nil {
		t.Fatalf("TagAutoReviewConversation: %v", err)
	}
	if len(updates) != 1 || !strings.Contains(updates[0], `"tags":["existing","review-panel","review-panel:auto"]`) {
		t.Fatalf("unexpected update payloads: %v", updates)
	}

	// Already tagged via metadata -> no UpdateConversation call.
	updates = nil
	alreadyClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"id":"c1","metadata":{"tags":["review-panel","review-panel:auto"]},"annotations":{"tags":["existing"]}}`))
			return
		}
		updates = append(updates, "unexpected")
		_, _ = w.Write([]byte(`{}`))
	}))
	if err := TagAutoReviewConversation(context.Background(), alreadyClient, "127.0.0.1:8080", "tok", "c1"); err != nil {
		t.Fatalf("TagAutoReviewConversation (already tagged): %v", err)
	}
	if len(updates) != 0 {
		t.Fatalf("expected no UpdateConversation when already tagged, got %v", updates)
	}
}
