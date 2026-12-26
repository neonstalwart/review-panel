package autoworker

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
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "testdata", "lifecycle_parity.json"))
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
	if err != nil || !reflect.DeepEqual(dryRes.Swept, []string{"auto-ok-1", "auto-fail"}) {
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
