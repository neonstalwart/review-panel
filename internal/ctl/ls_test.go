package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBuildLSEndpointValidation(t *testing.T) {
	validLoopback := []struct {
		addr string
		want string
	}{
		{"localhost:8080", "http://localhost:8080/product.v1.ConversationService/GetConversation"},
		{"127.0.0.1:9000", "http://127.0.0.1:9000/product.v1.ConversationService/GetConversation"},
		{"[::1]:9000", "http://[::1]:9000/product.v1.ConversationService/GetConversation"},
		{"https://127.0.0.1:8443/", "https://127.0.0.1:8443/product.v1.ConversationService/GetConversation"},
	}
	for _, tc := range validLoopback {
		got, err := buildLSEndpoint(tc.addr, "GetConversation", true)
		if err != nil || got != tc.want {
			t.Errorf("buildLSEndpoint(%q, loopback=true) = (%q, %v), want %q", tc.addr, got, err, tc.want)
		}
	}

	invalidLoopback := []string{
		"",
		"   ",
		"ftp://localhost:8080",
		"http://",
		"http://127.0.0.1:8080/extra",
		"http://127.0.0.1:8080?a=1",
		"http://127.0.0.1:8080#frag",
		"example.com:8080",
		"192.168.1.5:8080",
	}
	for _, addr := range invalidLoopback {
		if got, err := buildLSEndpoint(addr, "GetConversation", true); err == nil {
			t.Errorf("expected error for buildLSEndpoint(%q, loopback=true), got %q", addr, got)
		}
	}

	got, err := buildLSEndpoint("example.com:8080", "UpdateConversation", false)
	if err != nil || got != "http://example.com:8080/product.v1.ConversationService/UpdateConversation" {
		t.Fatalf("buildLSEndpoint(non-loopback, loopback=false) = (%q, %v)", got, err)
	}
}

func TestDefaultLSHTTPClientAndRedirectRefusal(t *testing.T) {
	def := newDefaultLSHTTPClient(0)
	if def.Timeout != 10*time.Second {
		t.Fatalf("default timeout = %v, want 10s", def.Timeout)
	}
	custom := newDefaultLSHTTPClient(3 * time.Second)
	if custom.Timeout != 3*time.Second {
		t.Fatalf("custom timeout = %v, want 3s", custom.Timeout)
	}
	if err := def.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	requests := 0
	client := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Location", "http://evil.test/steal")
		w.WriteHeader(http.StatusFound)
	}))
	client.CheckRedirect = def.CheckRedirect

	_, err := callConversationService(context.Background(), client, "127.0.0.1:8080", "tok", "GetConversation", map[string]string{"conversationId": "c1"})
	var httpErr *lsHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusFound || requests != 1 {
		t.Fatalf("expected 302 without redirect follow (requests=%d), got err=%v", requests, err)
	}
}

func TestConversationIDValidationAndMissingLSEnvError(t *testing.T) {
	badIDs := []string{
		"",
		"   ",
		"bad/id",
		"-bad",
		strings.Repeat("a", 129),
	}
	for _, id := range badIDs {
		if err := validateConversationID(id); err == nil {
			t.Errorf("expected validateConversationID(%q) error", id)
		}
		if _, err := GetConversation(context.Background(), nil, "127.0.0.1:8080", "tok", id); err == nil {
			t.Errorf("expected GetConversation(%q) validation error", id)
		}
		if err := ArchiveConversation(context.Background(), nil, "127.0.0.1:8080", "tok", id); err == nil || !strings.Contains(err.Error(), "archive unavailable:") {
			t.Errorf("expected ArchiveConversation(%q) archive unavailable error, got %v", id, err)
		}
	}

	_, err := GetConversation(context.Background(), nil, "", "tok", "conv-1")
	var missingErr *missingLSEnvError
	if err == nil || !strings.HasPrefix(err.Error(), "LS unavailable:") || !errors.As(err, &missingErr) {
		t.Fatalf("GetConversation missing env err = %v, want LS unavailable wrapping *missingLSEnvError", err)
	}
	err = ArchiveConversation(context.Background(), nil, "127.0.0.1:8080", "", "conv-1")
	missingErr = nil
	if err == nil || !strings.HasPrefix(err.Error(), "archive unavailable:") || !errors.As(err, &missingErr) {
		t.Fatalf("ArchiveConversation missing env err = %v, want archive unavailable wrapping *missingLSEnvError", err)
	}
}

func TestGetConversationDecodingCases(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantID  string
		wantErr string
	}{
		{
			name:   "wrapped",
			body:   `{"conversation":{"id":"c-wrap"}}`,
			wantID: "c-wrap",
		},
		{
			name:   "null wrapper falls back to direct",
			body:   `{"conversation":null,"id":"c-null"}`,
			wantID: "c-null",
		},
		{
			name:    "malformed wrapper",
			body:    `{"conversation":"bad"}`,
			wantErr: "decode GetConversation wrapper",
		},
		{
			name:    "malformed top-level JSON",
			body:    `{not-json`,
			wantErr: "decode GetConversation response",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			info, err := GetConversation(context.Background(), client, "127.0.0.1:8080", "tok", "conv-1")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || info == nil || info.ID != tc.wantID {
				t.Fatalf("got (%+v, %v), want id=%q", info, err, tc.wantID)
			}
		})
	}
}

func TestIsConversationNotFoundError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ls 404", &lsHTTPError{StatusCode: http.StatusNotFound, Body: "missing"}, true},
		{"wrapped ls 404", fmt.Errorf("rpc: %w", &lsHTTPError{StatusCode: http.StatusNotFound}), true},
		{"ls 500", &lsHTTPError{StatusCode: http.StatusInternalServerError, Body: "boom"}, false},
		{"string HTTP 404", errors.New("HTTP 404: gone"), true},
		{"string not_found", errors.New("rpc code not_found"), true},
		{"unrelated", errors.New("connection refused"), false},
	}
	for _, tc := range cases {
		if got := IsConversationNotFoundError(tc.err); got != tc.want {
			t.Errorf("%s: IsConversationNotFoundError(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestCreateConversation(t *testing.T) {
	ctx := context.Background()
	var gotBody string
	var gotPath string
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotPath = req.URL.Path
			raw, _ := io.ReadAll(req.Body)
			gotBody = string(raw)
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString(`{"conversation":{"id":"conv-new-1","annotations":{"title":"❓ Issue #67"}}}`)
			return rec.Result(), nil
		}),
	}
	info, err := CreateConversation(ctx, client, "127.0.0.1:4242", "csrf-tok", CreateConversationRequest{
		ProjectID: "proj-1",
		Title:     "❓ Issue #67",
		Tags:      []string{TagReviewPanel, TagReviewPanelAuto, TagNeedsHuman},
		Model:     "flash",
		Prompt:    []CreateConversationPromptItem{{Text: "hello"}},
	})
	if err != nil || info == nil || info.ID != "conv-new-1" {
		t.Fatalf("CreateConversation = (%+v, %v)", info, err)
	}
	if gotPath != "/product.v1.ConversationService/CreateConversation" {
		t.Errorf("path = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"projectId":"proj-1"`) || !strings.Contains(gotBody, `"needs-human"`) {
		t.Errorf("unexpected request body: %s", gotBody)
	}

	// Missing LS env fails cleanly.
	if _, err := CreateConversation(ctx, client, "", "tok", CreateConversationRequest{}); err == nil || !strings.Contains(err.Error(), "LS unavailable") {
		t.Fatalf("expected LS unavailable error, got %v", err)
	}

	// Direct (unwrapped) JSON response works.
	directClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString(`{"id":"conv-direct-2"}`)
			return rec.Result(), nil
		}),
	}
	directInfo, err := CreateConversation(ctx, directClient, "127.0.0.1:4242", "csrf-tok", CreateConversationRequest{Title: "direct"})
	if err != nil || directInfo == nil || directInfo.ID != "conv-direct-2" {
		t.Fatalf("direct CreateConversation = (%+v, %v)", directInfo, err)
	}

	// Invalid returned conversation ID is rejected.
	badIDClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString(`{"conversation":{"id":"../bad"}}`)
			return rec.Result(), nil
		}),
	}
	if _, err := CreateConversation(ctx, badIDClient, "127.0.0.1:4242", "csrf-tok", CreateConversationRequest{Title: "bad"}); err == nil || !strings.Contains(err.Error(), "invalid conversation ID") {
		t.Fatalf("expected invalid conversation ID error, got %v", err)
	}
}
