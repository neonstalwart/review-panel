package ctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type lifecycleParityFixture struct {
	Constants struct {
		StateOrder                []string `json:"state_order"`
		ArchivableStates          []string `json:"archivable_states"`
		Tags                      struct {
			Root   string `json:"root"`
			Manual string `json:"manual"`
			Auto   string `json:"auto"`
		} `json:"tags"`
		MaxSweepPages             int   `json:"max_sweep_pages"`
		DefaultTimeoutSeconds     int   `json:"default_timeout_seconds"`
		DefaultResponseLimitBytes int64 `json:"default_response_limit_bytes"`
		ListResponseLimitBytes    int64 `json:"list_response_limit_bytes"`
	} `json:"constants"`
	ExtractLeadingStateCases []struct {
		Title string `json:"title"`
		Want  string `json:"want"`
	} `json:"extract_leading_state_cases"`
	MergeTagsCases []struct {
		Name            string   `json:"name"`
		MetadataTags    []string `json:"metadata_tags"`
		AnnotationTags  []string `json:"annotation_tags"`
		RequestedOrigin string   `json:"requested_origin"`
		WantTags        []string `json:"want_tags"`
		WantChanged     bool     `json:"want_changed"`
	} `json:"merge_tags_cases"`
	AutoArchiveEligibleCases []struct {
		Name string           `json:"name"`
		Conv ConversationInfo `json:"conv"`
		Want bool             `json:"want"`
	} `json:"auto_archive_eligible_cases"`
}

func loadLifecycleParityFixture(t *testing.T) lifecycleParityFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "lifecycle_parity.json"))
	if err != nil {
		t.Fatalf("read lifecycle_parity.json: %v", err)
	}
	var fx lifecycleParityFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse lifecycle_parity.json: %v", err)
	}
	return fx
}

func TestLifecycleParityFixture(t *testing.T) {
	fx := loadLifecycleParityFixture(t)
	c := fx.Constants
	if TagReviewPanel != c.Tags.Root || TagReviewPanelManual != c.Tags.Manual || TagReviewPanelAuto != c.Tags.Auto {
		t.Fatalf("tag constants mismatch: got (%q, %q, %q), want %+v", TagReviewPanel, TagReviewPanelManual, TagReviewPanelAuto, c.Tags)
	}
	if maxArchiveSweepPages != c.MaxSweepPages {
		t.Fatalf("maxArchiveSweepPages = %d, want %d", maxArchiveSweepPages, c.MaxSweepPages)
	}
	if defaultLSHTTPTimeout != time.Duration(c.DefaultTimeoutSeconds)*time.Second {
		t.Fatalf("defaultLSHTTPTimeout = %v, want %ds", defaultLSHTTPTimeout, c.DefaultTimeoutSeconds)
	}
	if defaultLSResponseLimitBytes != c.DefaultResponseLimitBytes {
		t.Fatalf("defaultLSResponseLimitBytes = %d, want %d", defaultLSResponseLimitBytes, c.DefaultResponseLimitBytes)
	}
	if listConversationsResponseLimitBytes != c.ListResponseLimitBytes {
		t.Fatalf("listConversationsResponseLimitBytes = %d, want %d", listConversationsResponseLimitBytes, c.ListResponseLimitBytes)
	}
	if !reflect.DeepEqual(LifecycleStateOrder, c.StateOrder) {
		t.Fatalf("LifecycleStateOrder = %v, want %v", LifecycleStateOrder, c.StateOrder)
	}
	for i, name := range c.StateOrder {
		if got := lifecycleStateRank[name]; got != i {
			t.Errorf("lifecycleStateRank[%q] = %d, want %d", name, got, i)
		}
	}
	if !reflect.DeepEqual(c.ArchivableStates, []string{"done"}) {
		t.Fatalf("archivable_states = %v, want [done]", c.ArchivableStates)
	}

	for _, tc := range fx.ExtractLeadingStateCases {
		if got := ExtractLeadingLifecycleState(tc.Title); got != tc.Want {
			t.Errorf("ExtractLeadingLifecycleState(%q) = %q, want %q", tc.Title, got, tc.Want)
		}
	}
	for _, tc := range fx.MergeTagsCases {
		t.Run("merge/"+tc.Name, func(t *testing.T) {
			gotTags, gotChanged := MergeLifecycleTags(tc.MetadataTags, tc.AnnotationTags, tc.RequestedOrigin)
			if gotChanged != tc.WantChanged || !reflect.DeepEqual(gotTags, tc.WantTags) {
				t.Fatalf("MergeLifecycleTags = (%v, %v), want (%v, %v)", gotTags, gotChanged, tc.WantTags, tc.WantChanged)
			}
		})
	}
	for _, tc := range fx.AutoArchiveEligibleCases {
		t.Run("eligible/"+tc.Name, func(t *testing.T) {
			conv := tc.Conv
			if got := IsAutoArchiveEligible(&conv); got != tc.Want {
				t.Fatalf("IsAutoArchiveEligible = %v, want %v", got, tc.Want)
			}
		})
	}
	if IsAutoArchiveEligible(nil) {
		t.Fatal("IsAutoArchiveEligible(nil) = true, want false")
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
		PageToken:       "p1",
		ProjectID:       "proj-1",
		IncludeArchived: false,
	})
	if err != nil || len(resp.Conversations) != 1 || resp.NextPageToken != "p2" {
		t.Fatalf("ListConversations = (%+v, %v)", resp, err)
	}
	for _, want := range []string{`"pageSize":100`, `"pageToken":"p1"`, `"projectId":"proj-1"`, `"includeArchived":false`} {
		if !strings.Contains(seen[0].body, want) {
			t.Fatalf("ListConversations body %s missing %s", seen[0].body, want)
		}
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

	// Error paths: missing LS env vars, invalid convID, HTTP 500, malformed JSON.
	if _, err := ListConversations(context.Background(), nil, "", "tok", ListConversationsRequest{}); err == nil || !strings.HasPrefix(err.Error(), "LS unavailable:") {
		t.Fatalf("expected LS unavailable from ListConversations, got %v", err)
	}
	if err := UpdateConversationAnnotations(context.Background(), nil, "", "tok", "c1", ConversationAnnotationsUpdate{}); err == nil || !strings.HasPrefix(err.Error(), "LS unavailable:") {
		t.Fatalf("expected LS unavailable from UpdateConversationAnnotations, got %v", err)
	}
	if err := UpdateConversationAnnotations(context.Background(), nil, "127.0.0.1:8080", "tok", "bad/id", ConversationAnnotationsUpdate{}); err == nil {
		t.Fatal("expected validation error for bad/id")
	}
	errClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	if _, err := ListConversations(context.Background(), errClient, "127.0.0.1:8080", "tok", ListConversationsRequest{}); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("expected HTTP 500 from ListConversations, got %v", err)
	}
	badJSONClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{not-json"))
	}))
	if _, err := ListConversations(context.Background(), badJSONClient, "127.0.0.1:8080", "tok", ListConversationsRequest{}); err == nil || !strings.Contains(err.Error(), "decode ListConversations response") {
		t.Fatalf("expected decode error from ListConversations, got %v", err)
	}
}

func TestConversationServiceResponseSizeLimits(t *testing.T) {
	// Tight explicit limit returns a clear size-exceeded error instead of truncating silently.
	overClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":"` + strings.Repeat("x", 128) + `"}`))
	}))
	if _, err := callConversationServiceWithLimit(context.Background(), overClient, "127.0.0.1:8080", "tok", "ListConversations", map[string]any{}, 64); err == nil || !strings.Contains(err.Error(), "exceeded max size of 64 bytes") {
		t.Fatalf("expected max size error, got %v", err)
	}

	// ListConversations accepts responses larger than the 1 MiB default limit.
	largeSummary := strings.Repeat("s", 1100*1024)
	largeClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"conversations":[{"id":"c-big","state":{"summary":"` + largeSummary + `"}}]}`))
	}))
	resp, err := ListConversations(context.Background(), largeClient, "127.0.0.1:8080", "tok", ListConversationsRequest{PageSize: 100})
	if err != nil || len(resp.Conversations) != 1 || resp.Conversations[0].ID != "c-big" {
		t.Fatalf("expected >1 MiB ListConversations response to decode cleanly, got (%v, %v)", resp == nil, err)
	}
}

func TestSweepAutoArchiveConversationsPaginationAndTolerance(t *testing.T) {
	pages := []*ListConversationsResponse{
		{
			Conversations: []ConversationInfo{
				{ID: "auto-ok-1", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "✅ PR #1"}},
				{ID: "auto-skipped", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "✅ PR #skipped"}},
				{ID: "auto-waiting", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "💤 PR #waiting"}},
				{ID: "auto-clean", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "🟢 PR #clean"}},
				{ID: "auto-fail", Annotations: ConversationAnnotations{Title: "✅ PR #2", Tags: []string{TagReviewPanelAuto}}},
				{ID: "bad/id", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "✅ PR #3"}},
				{ID: "manual-1", Annotations: ConversationAnnotations{Title: "✅ PR #4", Tags: []string{TagReviewPanelManual}}},
			},
			NextPageToken: "tok-2",
		},
		{
			Conversations: []ConversationInfo{
				// Duplicate ID across overlapping cursor pages must not be archived twice.
				{ID: "auto-ok-1", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "✅ PR #1"}},
				{ID: "auto-ok-2", Annotations: ConversationAnnotations{Title: "✅ PR #5", Tags: []string{TagReviewPanelAuto}}},
			},
			NextPageToken: "tok-2", // repeated token stops loop
		},
	}
	var seenTokens []string
	var archived []string
	res, err := SweepAutoArchiveConversations(context.Background(), ArchiveSweepOptions{
		ProjectID: "proj-42",
		List: func(_ context.Context, req ListConversationsRequest) (*ListConversationsResponse, error) {
			if len(req.Tags) != 0 || req.IncludeArchived || req.PageSize != 100 || req.ProjectID != "proj-42" {
				t.Errorf("unexpected list req: %+v", req)
			}
			seenTokens = append(seenTokens, req.PageToken)
			return pages[len(seenTokens)-1], nil
		},
		Archive: func(_ context.Context, convID string) error {
			if convID == "auto-fail" {
				return errors.New("boom")
			}
			if convID == "auto-skipped" {
				return &ArchiveSkippedError{Reason: "pinned"}
			}
			archived = append(archived, convID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("SweepAutoArchiveConversations: %v", err)
	}
	if !reflect.DeepEqual(seenTokens, []string{"", "tok-2"}) {
		t.Fatalf("seenTokens = %v, want [\"\" \"tok-2\"]", seenTokens)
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
	if err != nil || !reflect.DeepEqual(dryRes.Swept, []string{"auto-ok-1", "auto-skipped", "auto-fail"}) {
		t.Fatalf("dryRun = (%+v, %v)", dryRes, err)
	}

	// Mid-sweep listFn error returns partial Swept from prior page plus the error.
	callIdx := 0
	partialRes, err := SweepAutoArchiveConversations(context.Background(), ArchiveSweepOptions{
		List: func(context.Context, ListConversationsRequest) (*ListConversationsResponse, error) {
			callIdx++
			if callIdx == 1 {
				return &ListConversationsResponse{
					Conversations: []ConversationInfo{
						{ID: "p1-ok", Metadata: ConversationMetadata{Tags: []string{TagReviewPanelAuto}}, Annotations: ConversationAnnotations{Title: "✅ PR #1"}},
					},
					NextPageToken: "tok-2",
				}, nil
			}
			return nil, errors.New("page 2 down")
		},
		Archive: func(context.Context, string) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "page 2 down") || !reflect.DeepEqual(partialRes.Swept, []string{"p1-ok"}) {
		t.Fatalf("mid-sweep error = (%+v, %v)", partialRes, err)
	}

	// resp == nil terminates cleanly.
	nilRes, err := SweepAutoArchiveConversations(context.Background(), ArchiveSweepOptions{
		List: func(context.Context, ListConversationsRequest) (*ListConversationsResponse, error) { return nil, nil },
	})
	if err != nil || len(nilRes.Swept) != 0 {
		t.Fatalf("nil resp = (%+v, %v)", nilRes, err)
	}

	// maxArchiveSweepPages bounds distinct page tokens.
	capCalls := 0
	if _, err := SweepAutoArchiveConversations(context.Background(), ArchiveSweepOptions{
		List: func(context.Context, ListConversationsRequest) (*ListConversationsResponse, error) {
			capCalls++
			return &ListConversationsResponse{NextPageToken: fmt.Sprintf("tok-%d", capCalls)}, nil
		},
	}); err != nil {
		t.Fatalf("maxArchiveSweepPages sweep err: %v", err)
	}
	if capCalls != maxArchiveSweepPages {
		t.Fatalf("capCalls = %d, want %d", capCalls, maxArchiveSweepPages)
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

func TestLifecycleNormalizationPrecedenceAndBaseTitle(t *testing.T) {
	for raw, want := range map[string]string{
		"\u26a0":          "degraded",
		"request-changes": "caution",
		"busy":            "running",
		"closed":          "done",
		"APPROVE":         "clean",
		"question":        "clarify",
		"needs-decision":  "clarify",
		"needs_decision":  "clarify",
		"❓":               "clarify",
		"waiting":         "waiting",
		"idle-external":   "waiting",
		"idle_external":   "waiting",
		"IDLE-EXTERNAL":   "waiting",
		"💤":               "waiting",
	} {
		got, err := NormalizeLifecycleState(raw)
		if err != nil || got != want {
			t.Errorf("NormalizeLifecycleState(%q) = (%q, %v), want %q", raw, got, err, want)
		}
	}
	if _, err := NormalizeLifecycleState("bogus"); err == nil {
		t.Error("expected error for bogus state")
	}

	got, err := ResolveLifecyclePrecedence([]string{"done", "clean", "waiting", "warning", "degraded", "caution", "approval", "clarify", "running"})
	if err != nil || got != "running" {
		t.Fatalf("ResolveLifecyclePrecedence(all) = (%q, %v), want running", got, err)
	}
	got, err = ResolveLifecyclePrecedence([]string{"done", "clean", "waiting", "warning", "degraded", "caution", "approval", "clarify"})
	if err != nil || got != "clarify" {
		t.Fatalf("ResolveLifecyclePrecedence(clarify..done) = (%q, %v), want clarify", got, err)
	}
	got, err = ResolveLifecyclePrecedence([]string{"clean", "waiting"})
	if err != nil || got != "waiting" {
		t.Fatalf("ResolveLifecyclePrecedence(clean, waiting) = (%q, %v), want waiting", got, err)
	}
	got, err = ResolveLifecyclePrecedence([]string{"waiting", "warning"})
	if err != nil || got != "warning" {
		t.Fatalf("ResolveLifecyclePrecedence(waiting, warning) = (%q, %v), want warning", got, err)
	}
	got, err = ParseLifecycleStateArgs([]string{"clean,degraded", "warning"})
	if err != nil || got != "degraded" {
		t.Fatalf("ParseLifecycleStateArgs = (%q, %v), want degraded", got, err)
	}

	if b := ResolveBaseTitle("🔴 🟡 💤 \u26a0\ufe0f Review PR #5", "ignored", ""); b != "Review PR #5" {
		t.Errorf("ResolveBaseTitle(stacked) = %q", b)
	}
	if b := ResolveBaseTitle("🔴", "Summary title", ""); b != "Summary title" {
		t.Errorf("ResolveBaseTitle(summary fallback) = %q", b)
	}
	if b := ResolveBaseTitle("🔴", "  ", "Review: PR #5"); b != "Review: PR #5" {
		t.Errorf("ResolveBaseTitle(fallback) = %q", b)
	}
	if b := ResolveBaseTitle("🔴", "  ", ""); b != "" {
		t.Errorf("ResolveBaseTitle(empty) = %q", b)
	}
	if b := ResolveBaseTitle("👤 🟡 Review PR #42", "ignored", ""); b != "Review PR #42" {
		t.Errorf("ResolveBaseTitle(manual prefix) = %q", b)
	}
	if b := ResolveBaseTitle("👤 👤 🔴 🟡 Review PR #42", "ignored", ""); b != "Review PR #42" {
		t.Errorf("ResolveBaseTitle(duplicate manual prefix) = %q", b)
	}
	if b := ResolveBaseTitle("🟡 👤 Review PR #42", "ignored", ""); b != "Review PR #42" {
		t.Errorf("ResolveBaseTitle(reordered manual prefix) = %q", b)
	}
	if b := ResolveBaseTitle("👤", "Summary title", ""); b != "Summary title" {
		t.Errorf("ResolveBaseTitle(bare manual icon) = %q", b)
	}
	if b := ResolveBaseTitle("👤 🟡", "  ", "Fallback PR #42"); b != "Fallback PR #42" {
		t.Errorf("ResolveBaseTitle(bare manual prefix) = %q", b)
	}
	if b := ResolveBaseTitle("🚀 Review PR #42 👤", "ignored", ""); b != "🚀 Review PR #42 👤" {
		t.Errorf("ResolveBaseTitle(unrelated leading + trailing manual icon) = %q", b)
	}

	if got := FormatLifecyclePrefix("warning", "manual"); got != "👤 🟡" {
		t.Errorf("FormatLifecyclePrefix(warning, manual) = %q, want %q", got, "👤 🟡")
	}
	if got := FormatLifecyclePrefix("warning", "auto"); got != "🟡" {
		t.Errorf("FormatLifecyclePrefix(warning, auto) = %q, want %q", got, "🟡")
	}
	if got := FormatLifecyclePrefix("unknown", "manual"); got != "" {
		t.Errorf("FormatLifecyclePrefix(unknown, manual) = %q, want empty", got)
	}
}

func TestRunLifecycleSyncAutoArchiveAndSweep(t *testing.T) {
	ctx := context.Background()

	// 1. Manual transition preserves unrelated emojis and existing tags, sets origin=manual.
	var updates []string
	client := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"conversation":{"metadata":{},"annotations":{"title":"🚀 Review PR #42 🔴","tags":["user-tag"]},"state":{}}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err := RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     client,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"running"},
		FallbackTitle:  "Review: PR #42",
	})
	if err != nil || !res.Updated || res.Archived || res.Origin != "manual" || res.Prefix != "👤 ⏳" || res.Title != "👤 ⏳ 🚀 Review PR #42 🔴" {
		t.Fatalf("manual transition = (%+v, %v)", res, err)
	}
	if len(updates) != 1 || !strings.Contains(updates[0], `"tags":["user-tag","review-panel","review-panel:manual"]`) {
		t.Fatalf("unexpected manual update payload: %v", updates)
	}

	// 2. Auto clean stays open (not auto-archived); auto done stays unarchived while running so the active turn is not canceled.
	updates = nil
	autoClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"metadata":{"tags":["review-panel","review-panel:auto"]},"annotations":{"title":"⏳ Review PR #42"},"state":{"runState":"RUN_STATE_RUNNING"}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     autoClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"waiting"},
		Origin:         "auto",
	})
	if err != nil || !res.Updated || res.Archived || res.State != "waiting" || res.Prefix != "💤" || res.Title != "💤 Review PR #42" || len(updates) != 1 || strings.Contains(updates[0], `"archived"`) {
		t.Fatalf("auto waiting must stay open = (%+v, %v) updates=%v", res, err, updates)
	}

	updates = nil
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     autoClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"clean"},
		Origin:         "auto",
	})
	if err != nil || !res.Updated || res.Archived || len(updates) != 1 || strings.Contains(updates[0], `"archived"`) {
		t.Fatalf("auto clean must stay open = (%+v, %v) updates=%v", res, err, updates)
	}

	updates = nil
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     autoClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"done"},
		Origin:         "auto",
	})
	if err != nil || !res.Updated || res.Archived || len(updates) != 1 || strings.Contains(updates[0], `"archived"`) {
		t.Fatalf("auto done while running must not self-archive = (%+v, %v) updates=%v", res, err, updates)
	}

	// Idle auto done archives immediately unless --no-auto-archive, pinned, starred, or bare title.
	updates = nil
	idleAutoClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"metadata":{"tags":["review-panel","review-panel:auto"]},"annotations":{"title":"⏳ Review PR #42"},"state":{"runState":"RUN_STATE_IDLE"}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     idleAutoClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"done"},
		Origin:         "auto",
	})
	if err != nil || !res.Updated || !res.Archived || len(updates) != 1 || !strings.Contains(updates[0], `"archived":true`) {
		t.Fatalf("idle auto done immediate archive = (%+v, %v) updates=%v", res, err, updates)
	}

	updates = nil
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     idleAutoClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"done"},
		Origin:         "auto",
		NoAutoArchive:  true,
	})
	if err != nil || !res.Updated || res.Archived || len(updates) != 1 || strings.Contains(updates[0], `"archived"`) {
		t.Fatalf("no-auto-archive = (%+v, %v) updates=%v", res, err, updates)
	}

	// Omitted/unknown runState fails closed for inline self-archiving.
	updates = nil
	emptyRunStateClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"metadata":{"tags":["review-panel","review-panel:auto"]},"annotations":{"title":"⏳ Review PR #42"},"state":{}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     emptyRunStateClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"done"},
		Origin:         "auto",
	})
	if err != nil || !res.Updated || res.Archived || len(updates) != 1 || strings.Contains(updates[0], `"archived"`) {
		t.Fatalf("empty runState must not inline self-archive = (%+v, %v) updates=%v", res, err, updates)
	}

	// Bare title skips auto-archive and does not write a bare emoji title.
	updates = nil
	bareClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"metadata":{"tags":["review-panel:auto"]},"annotations":{"title":"🔴"},"state":{"summary":"  "}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     bareClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"done"},
		Origin:         "auto",
	})
	if err != nil || res.Archived || len(updates) != 1 || strings.Contains(updates[0], `"title"`) || strings.Contains(updates[0], `"archived"`) {
		t.Fatalf("bare title sync = (%+v, %v) updates=%v", res, err, updates)
	}

	// 3. Combined sync + --archive-sweep excludes current conv-1 and returns partial result on ListConversations failure.
	failListClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			_, _ = w.Write([]byte(`{"metadata":{},"annotations":{"title":"⏳ Current","tags":["review-panel","review-panel:auto"]},"state":{"runState":"RUN_STATE_RUNNING"}}`))
		case "/product.v1.ConversationService/UpdateConversation":
			_, _ = w.Write([]byte(`{}`))
		case "/product.v1.ConversationService/ListConversations":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("list down"))
		}
	}))
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     failListClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"done"},
		Origin:         "auto",
		ArchiveSweep:   true,
	})
	if err == nil || res == nil || !res.Updated || res.Archived || len(res.Errors) == 0 || !strings.Contains(res.Errors[0], "list-conversations:") {
		t.Fatalf("expected partial result with list error, got (%+v, %v)", res, err)
	}

	// 4. Missing convID with --state alone skips cleanly; with --archive-sweep still runs sweep.
	skipRes, err := RunLifecycle(ctx, LifecycleOptions{
		HTTPClient: autoClient,
		LSAddr:     "127.0.0.1:4242",
		CSRFToken:  "tok",
		States:     []string{"running"},
	})
	if err != nil || !skipRes.Skipped || skipRes.Reason != "missing conversation ID" {
		t.Fatalf("missing convID skip = (%+v, %v)", skipRes, err)
	}

	getCalled := false
	sweepOnlyClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			getCalled = true
			w.WriteHeader(http.StatusBadRequest)
		case "/product.v1.ConversationService/ListConversations":
			_, _ = w.Write([]byte(`{"conversations":[{"id":"auto-only","metadata":{"tags":["review-panel:auto"]},"annotations":{"title":"✅ PR 9"},"state":{"runState":"RUN_STATE_IDLE"}}]}`))
		case "/product.v1.ConversationService/UpdateConversation":
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	sweepRes, err := RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:   sweepOnlyClient,
		LSAddr:       "127.0.0.1:4242",
		CSRFToken:    "tok",
		States:       []string{"running"},
		ArchiveSweep: true,
	})
	if err != nil || getCalled || !reflect.DeepEqual(sweepRes.Swept, []string{"auto-only"}) {
		t.Fatalf("empty convID + sweep = (res=%+v, getCalled=%v, err=%v)", sweepRes, getCalled, err)
	}

	// 5. Non-loopback LS address is rejected even when a custom Transport is configured.
	if _, err := RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:   sweepOnlyClient,
		LSAddr:       "example.com:4242",
		CSRFToken:    "tok",
		ArchiveSweep: true,
	}); err == nil || !strings.Contains(err.Error(), "non-loopback") {
		t.Fatalf("expected non-loopback rejection with custom Transport, got %v", err)
	}
}

func TestRunLifecycleManualOriginPrefixAndIdempotency(t *testing.T) {
	ctx := context.Background()

	// 1. Idempotent re-sync on already-formatted manual conversation emits no UpdateConversation.
	var updates []string
	idempotentClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"conversation":{"metadata":{},"annotations":{"title":"👤 🟡 Review PR #42","tags":["review-panel","review-panel:manual"]},"state":{}}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err := RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     idempotentClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"warning"},
	})
	if err != nil || res.Updated || res.Prefix != "👤 🟡" || res.Title != "👤 🟡 Review PR #42" || len(updates) != 0 {
		t.Fatalf("idempotent manual re-sync = (%+v, %v) updates=%v", res, err, updates)
	}

	// 2. Manual state transition updates state icon without duplicating 👤.
	updates = nil
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     idempotentClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"clean"},
	})
	if err != nil || !res.Updated || res.Archived || res.Prefix != "👤 🟢" || res.Title != "👤 🟢 Review PR #42" || len(updates) != 1 {
		t.Fatalf("manual state transition = (%+v, %v) updates=%v", res, err, updates)
	}

	// 3. Manual protection always wins even when --origin auto is passed.
	updates = nil
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     idempotentClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"done"},
		Origin:         "auto",
	})
	if err != nil || !res.Updated || res.Archived || res.Origin != "manual" || res.Prefix != "👤 ✅" || res.Title != "👤 ✅ Review PR #42" || len(updates) != 1 || strings.Contains(updates[0], `"archived"`) {
		t.Fatalf("manual protection with --origin auto = (%+v, %v) updates=%v", res, err, updates)
	}

	// 4. Auto conversation uses single-slot prefix and strips any stray leading 👤.
	updates = nil
	autoClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"metadata":{"tags":["review-panel","review-panel:auto"]},"annotations":{"title":"👤 ⏳ Review PR #42"},"state":{}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     autoClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"warning"},
		Origin:         "auto",
	})
	if err != nil || !res.Updated || res.Archived || res.Origin != "auto" || res.Prefix != "🟡" || res.Title != "🟡 Review PR #42" || len(updates) != 1 {
		t.Fatalf("auto single-slot formatting = (%+v, %v) updates=%v", res, err, updates)
	}

	// 5. Bare manual prefix with empty summary/fallback skips title update.
	updates = nil
	bareManualClient := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/product.v1.ConversationService/GetConversation" {
			_, _ = w.Write([]byte(`{"metadata":{},"annotations":{"title":"👤 🔴","tags":["review-panel","review-panel:manual"]},"state":{"summary":" "}}`))
			return
		}
		updates = append(updates, string(raw))
		_, _ = w.Write([]byte(`{}`))
	}))
	res, err = RunLifecycle(ctx, LifecycleOptions{
		HTTPClient:     bareManualClient,
		LSAddr:         "127.0.0.1:4242",
		CSRFToken:      "tok",
		ConversationID: "conv-1",
		States:         []string{"warning"},
	})
	if err != nil || res.Updated || res.Title != "" || len(updates) != 0 {
		t.Fatalf("bare manual title skip = (%+v, %v) updates=%v", res, err, updates)
	}
}
