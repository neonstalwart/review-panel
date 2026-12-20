package autoworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var validConversationIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// MissingLSEnvVars returns the names of missing Antigravity LS env vars
// required to call ConversationService endpoints.
func MissingLSEnvVars(lsAddr, csrfToken string) []string {
	var missing []string
	if strings.TrimSpace(lsAddr) == "" {
		missing = append(missing, "ANTIGRAVITY_LS_ADDRESS")
	}
	if strings.TrimSpace(csrfToken) == "" {
		missing = append(missing, "ANTIGRAVITY_CSRF_TOKEN")
	}
	return missing
}

func validateConversationID(convID string) error {
	trimmed := strings.TrimSpace(convID)
	if trimmed == "" {
		return errors.New("empty conversation ID")
	}
	if !validConversationIDRE.MatchString(trimmed) {
		return fmt.Errorf("invalid conversation ID %q", convID)
	}
	return nil
}

func newDefaultLSHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func buildLSEndpoint(lsAddr, method string, enforceLoopback bool) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(lsAddr), "/")
	if base == "" {
		return "", errors.New("empty ANTIGRAVITY_LS_ADDRESS")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("invalid ANTIGRAVITY_LS_ADDRESS %q: %w", lsAddr, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid ANTIGRAVITY_LS_ADDRESS %q", lsAddr)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("ANTIGRAVITY_LS_ADDRESS %q must not include path, query, or fragment", lsAddr)
	}
	if enforceLoopback {
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		switch host {
		case "localhost", "127.0.0.1", "::1":
		default:
			return "", fmt.Errorf("refusing non-loopback ANTIGRAVITY_LS_ADDRESS host %q", u.Hostname())
		}
	}
	return strings.TrimRight(u.String(), "/") + "/product.v1.ConversationService/" + method, nil
}

type missingLSEnvError struct {
	Vars []string
}

func (e *missingLSEnvError) Error() string {
	return fmt.Sprintf("missing %s", strings.Join(e.Vars, ", "))
}

type lsHTTPError struct {
	StatusCode int
	Body       string
}

func (e *lsHTTPError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Body)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

// IsConversationNotFoundError reports whether err indicates an Antigravity LS 404 / not_found response.
func IsConversationNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *lsHTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 404") || strings.Contains(strings.ToLower(msg), "not_found")
}

func callConversationService(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, method string, reqPayload any) ([]byte, error) {
	if missing := MissingLSEnvVars(lsAddr, csrfToken); len(missing) > 0 {
		return nil, &missingLSEnvError{Vars: missing}
	}
	enforceLoopback := httpClient == nil || httpClient.Transport == nil
	if httpClient == nil {
		httpClient = newDefaultLSHTTPClient(10 * time.Second)
	}
	endpoint, err := buildLSEndpoint(lsAddr, method, enforceLoopback)
	if err != nil {
		return nil, err
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", csrfToken)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(respBody))
		if len(snippet) > 512 {
			snippet = snippet[:512] + "..."
		}
		return nil, &lsHTTPError{StatusCode: resp.StatusCode, Body: snippet}
	}
	return respBody, nil
}

// GetConversation queries ConversationService/GetConversation on the local Antigravity LS.
func GetConversation(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, convID string) (*ConversationInfo, error) {
	convID = strings.TrimSpace(convID)
	if err := validateConversationID(convID); err != nil {
		return nil, err
	}
	respBody, err := callConversationService(ctx, httpClient, lsAddr, csrfToken, "GetConversation", struct {
		ConversationID string `json:"conversationId"`
	}{ConversationID: convID})
	if err != nil {
		var missingErr *missingLSEnvError
		if errors.As(err, &missingErr) {
			return nil, fmt.Errorf("LS unavailable: %w", err)
		}
		return nil, err
	}

	var envelope struct {
		Conversation json.RawMessage `json:"conversation"`
	}
	if err := json.Unmarshal(respBody, &envelope); err == nil {
		rawConv := bytes.TrimSpace(envelope.Conversation)
		if len(rawConv) > 0 && !bytes.Equal(rawConv, []byte("null")) {
			var info ConversationInfo
			if err := json.Unmarshal(rawConv, &info); err != nil {
				return nil, fmt.Errorf("decode GetConversation wrapper: %w", err)
			}
			return &info, nil
		}
	}
	var direct ConversationInfo
	if err := json.Unmarshal(respBody, &direct); err != nil {
		return nil, fmt.Errorf("decode GetConversation response: %w", err)
	}
	return &direct, nil
}

// ListConversationsRequest filters ConversationService/ListConversations requests.
type ListConversationsRequest struct {
	PageSize             int      `json:"pageSize,omitempty"`
	PageToken            string   `json:"pageToken,omitempty"`
	ProjectID            string   `json:"projectId,omitempty"`
	ParentConversationID *string  `json:"parentConversationId,omitempty"`
	Tags                 []string `json:"tags,omitempty"`
	IncludeArchived      bool     `json:"includeArchived"`
}

// ListConversationsResponse captures ConversationService/ListConversations responses.
type ListConversationsResponse struct {
	Conversations []ConversationInfo `json:"conversations"`
	NextPageToken string             `json:"nextPageToken,omitempty"`
}

// ConversationAnnotationsUpdate represents a partial update to Conversation.annotations.
// Nil/empty fields are omitted so existing values are preserved.
type ConversationAnnotationsUpdate struct {
	Title    *string  `json:"title,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Archived *bool    `json:"archived,omitempty"`
	Pinned   *bool    `json:"pinned,omitempty"`
	Starred  *bool    `json:"starred,omitempty"`
}

// ListConversations queries ConversationService/ListConversations on the local Antigravity LS.
func ListConversations(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken string, req ListConversationsRequest) (*ListConversationsResponse, error) {
	respBody, err := callConversationService(ctx, httpClient, lsAddr, csrfToken, "ListConversations", req)
	if err != nil {
		var missingErr *missingLSEnvError
		if errors.As(err, &missingErr) {
			return nil, fmt.Errorf("LS unavailable: %w", err)
		}
		return nil, err
	}
	var out ListConversationsResponse
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, fmt.Errorf("decode ListConversations response: %w", err)
	}
	return &out, nil
}

// UpdateConversationAnnotations partially updates annotations on convID via ConversationService/UpdateConversation.
func UpdateConversationAnnotations(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, convID string, annotations ConversationAnnotationsUpdate) error {
	convID = strings.TrimSpace(convID)
	if err := validateConversationID(convID); err != nil {
		return err
	}
	payload := struct {
		ConversationID string                        `json:"conversationId"`
		Annotations    ConversationAnnotationsUpdate `json:"annotations"`
	}{
		ConversationID: convID,
		Annotations:    annotations,
	}
	if _, err := callConversationService(ctx, httpClient, lsAddr, csrfToken, "UpdateConversation", payload); err != nil {
		var missingErr *missingLSEnvError
		if errors.As(err, &missingErr) {
			return fmt.Errorf("LS unavailable: %w", err)
		}
		return err
	}
	return nil
}
