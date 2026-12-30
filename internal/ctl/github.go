package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

const (
	defaultGitHubAPIBaseURL   = "https://api.github.com"
	defaultMaxPaginationPages = 50
)

// Label represents a GitHub issue label.
type Label struct {
	Name string `json:"name"`
}

// Issue represents a GitHub issue item from the REST API.
type Issue struct {
	Number      int              `json:"number"`
	Title       string           `json:"title"`
	State       string           `json:"state"`
	Body        string           `json:"body,omitempty"`
	HTMLURL     string           `json:"html_url,omitempty"`
	CreatedAt   string           `json:"created_at,omitempty"`
	UpdatedAt   string           `json:"updated_at,omitempty"`
	Labels      []Label          `json:"labels"`
	PullRequest *json.RawMessage `json:"pull_request,omitempty"`
}

// HasLabel reports whether the issue has the given label name (case-insensitive, matching GitHub semantics).
func (i Issue) HasLabel(name string) bool {
	target := strings.TrimSpace(name)
	for _, lbl := range i.Labels {
		if strings.EqualFold(strings.TrimSpace(lbl.Name), target) {
			return true
		}
	}
	return false
}

// PullRequestRepo identifies the head repository of a pull request.
type PullRequestRepo struct {
	FullName string `json:"full_name"`
}

// PullRequestHead holds the head commit metadata for a pull request.
type PullRequestHead struct {
	SHA  string           `json:"sha"`
	Ref  string           `json:"ref,omitempty"`
	Repo *PullRequestRepo `json:"repo,omitempty"`
}

// PullRequestBase holds the base branch metadata for a pull request.
type PullRequestBase struct {
	SHA  string           `json:"sha,omitempty"`
	Ref  string           `json:"ref,omitempty"`
	Repo *PullRequestRepo `json:"repo,omitempty"`
}

// PullRequestInfo represents a GitHub pull request from the REST API.
type PullRequestInfo struct {
	Number            int             `json:"number"`
	State             string          `json:"state"`
	Draft             bool            `json:"draft"`
	Merged            bool            `json:"merged"`
	MergedAt          string          `json:"merged_at"`
	CreatedAt         string          `json:"created_at"`
	Title             string          `json:"title"`
	HTMLURL           string          `json:"html_url"`
	User              GitHubUser      `json:"user"`
	AuthorAssociation string          `json:"author_association"`
	Labels            []Label         `json:"labels"`
	Head              PullRequestHead `json:"head"`
	Base              PullRequestBase `json:"base"`
	Mergeable         *bool           `json:"mergeable,omitempty"`
	MergeableState    string          `json:"mergeable_state,omitempty"`
}

// HasLabel reports whether the pull request has the given label name.
func (p PullRequestInfo) HasLabel(name string) bool {
	for _, lbl := range p.Labels {
		if lbl.Name == name {
			return true
		}
	}
	return false
}

// HasMergeConflicts reports whether GitHub has determined the pull request has
// merge conflicts. It returns false when mergeability is unknown or clean.
func (p PullRequestInfo) HasMergeConflicts() bool {
	if p.Mergeable != nil && !*p.Mergeable {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(p.MergeableState), "dirty")
}

// NormalizedState returns MERGED, CLOSED, or OPEN matching gh pr view semantics.
func (p PullRequestInfo) NormalizedState() string {
	if p.Merged || strings.TrimSpace(p.MergedAt) != "" {
		return "MERGED"
	}
	if strings.EqualFold(p.State, "closed") {
		return "CLOSED"
	}
	return "OPEN"
}

// GitHubUser identifies the author of a GitHub comment or review.
type GitHubUser struct {
	Login string `json:"login"`
}

// Comment represents an issue comment or inline PR review comment.
type Comment struct {
	ID                int64      `json:"id"`
	Body              string     `json:"body"`
	CreatedAt         string     `json:"created_at,omitempty"`
	User              GitHubUser `json:"user"`
	AuthorAssociation string     `json:"author_association"`
}

// Review represents a GitHub pull request review.
type Review struct {
	ID                int64      `json:"id"`
	State             string     `json:"state"`
	Body              string     `json:"body"`
	SubmittedAt       string     `json:"submitted_at,omitempty"`
	HTMLURL           string     `json:"html_url,omitempty"`
	User              GitHubUser `json:"user"`
	AuthorAssociation string     `json:"author_association"`
}

// ReviewComment represents an inline comment attached to a specific PR review.
type ReviewComment struct {
	ID           int64      `json:"id"`
	Path         string     `json:"path"`
	Line         int        `json:"line,omitempty"`
	OriginalLine int        `json:"original_line,omitempty"`
	Side         string     `json:"side,omitempty"`
	Body         string     `json:"body"`
	HTMLURL      string     `json:"html_url,omitempty"`
	User         GitHubUser `json:"user,omitempty"`
}

// SubmitPullReviewEventRequest represents POST /pulls/{num}/reviews/{id}/events.
type SubmitPullReviewEventRequest struct {
	Body  string `json:"body,omitempty"`
	Event string `json:"event"`
}

// GitHubHTTPError represents a non-2xx response from the GitHub REST API.
type GitHubHTTPError struct {
	Method     string
	URL        string
	StatusCode int
	Body       string
}

func (e *GitHubHTTPError) Error() string {
	method := e.Method
	if method == "" {
		method = http.MethodGet
	}
	return fmt.Sprintf("github %s %s: HTTP %d: %s", method, e.URL, e.StatusCode, e.Body)
}

// IsGlobalGitHubAuthError reports whether err represents a 401/403 GitHub auth or rate-limit failure.
func IsGlobalGitHubAuthError(err error) bool {
	var httpErr *GitHubHTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	return httpErr.StatusCode == http.StatusUnauthorized || httpErr.StatusCode == http.StatusForbidden
}

// IsGitHubNotFoundError reports whether err represents a 404 GitHub response.
func IsGitHubNotFoundError(err error) bool {
	var httpErr *GitHubHTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	return httpErr.StatusCode == http.StatusNotFound
}

// PullReviewCommentInput represents an inline review comment passed to CreatePullReview.
type PullReviewCommentInput struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side,omitempty"`
	Body string `json:"body"`
}

// CreatePullReviewRequest represents the request body for POST /pulls/{num}/reviews.
type CreatePullReviewRequest struct {
	CommitID string                   `json:"commit_id,omitempty"`
	Body     string                   `json:"body"`
	Event    string                   `json:"event,omitempty"`
	Comments []PullReviewCommentInput `json:"comments,omitempty"`
}

// CheckRun represents a GitHub Actions / Checks API check run.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// CommitStatus represents a legacy GitHub commit status context.
type CommitStatus struct {
	Context string `json:"context"`
	State   string `json:"state"`
}

// CommitCheckSummary summarizes failing and pending checks/statuses for a commit.
type CommitCheckSummary struct {
	Failed  []string `json:"failed,omitempty"`
	Pending []string `json:"pending,omitempty"`
}

// PullRequestFile represents a changed file returned by GET /pulls/{num}/files.
type PullRequestFile struct {
	Filename string `json:"filename"`
	Status   string `json:"status,omitempty"`
}

// MergePullRequestRequest represents the body for PUT /pulls/{num}/merge.
type MergePullRequestRequest struct {
	SHA           string `json:"sha,omitempty"`
	MergeMethod   string `json:"merge_method,omitempty"`
	CommitTitle   string `json:"commit_title,omitempty"`
	CommitMessage string `json:"commit_message,omitempty"`
}

// MergePullRequestResponse represents the response from PUT /pulls/{num}/merge.
type MergePullRequestResponse struct {
	SHA     string `json:"sha"`
	Merged  bool   `json:"merged"`
	Message string `json:"message"`
}

// ResolveGitHubTokenWithSource resolves a GitHub token from ambient env vars or
// `gh auth token`, returning the token and source ("ambient_env" or "gh_cli").
func ResolveGitHubTokenWithSource(ctx context.Context, ghBin string) (string, string, error) {
	for _, key := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if tok := strings.TrimSpace(os.Getenv(key)); tok != "" {
			return tok, "ambient_env", nil
		}
	}
	if ghBin == "" {
		ghBin = DefaultGHBin
	}
	subCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(subCtx, ghBin, "auth", "token")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
				return "", "", fmt.Errorf("%s auth token: %w (%s)", ghBin, err, stderr)
			}
		}
		return "", "", fmt.Errorf("%s auth token: %w", ghBin, err)
	}
	tok := strings.TrimSpace(string(out))
	if tok == "" {
		return "", "", errors.New("empty GitHub auth token")
	}
	return tok, "gh_cli", nil
}

// GitHubClient calls the GitHub REST API using stdlib net/http.
type GitHubClient struct {
	BaseURL    string
	Owner      string
	Repo       string
	Token      string
	HTTPClient *http.Client
	MaxPages   int
}

func (c *GitHubClient) maxPages() int {
	if c.MaxPages > 0 {
		return c.MaxPages
	}
	return defaultMaxPaginationPages
}

func (c *GitHubClient) validateNextURL(nextURL string) (string, error) {
	base, err := url.Parse(c.baseURL())
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", fmt.Errorf("invalid GitHub base URL %q", c.baseURL())
	}
	next, err := url.Parse(nextURL)
	if err != nil || next.Scheme == "" || next.Host == "" {
		return "", fmt.Errorf("invalid pagination next URL %q", nextURL)
	}
	if !strings.EqualFold(next.Scheme, base.Scheme) || !strings.EqualFold(next.Host, base.Host) {
		return "", fmt.Errorf("refusing cross-origin pagination URL %q (expected %s://%s)", nextURL, base.Scheme, base.Host)
	}
	return next.String(), nil
}

func (c *GitHubClient) baseURL() string {
	if c.BaseURL == "" {
		return defaultGitHubAPIBaseURL
	}
	return strings.TrimRight(c.BaseURL, "/")
}

func (c *GitHubClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// ParseNextLink parses an RFC 5988 Link header and returns the URL for rel="next".
func ParseNextLink(linkHeader string) string {
	if linkHeader == "" {
		return ""
	}
	for _, part := range strings.Split(linkHeader, ",") {
		segments := strings.Split(strings.TrimSpace(part), ";")
		if len(segments) < 2 {
			continue
		}
		rawURL := strings.TrimSpace(segments[0])
		if !strings.HasPrefix(rawURL, "<") || !strings.HasSuffix(rawURL, ">") {
			continue
		}
		isNext := false
		for _, param := range segments[1:] {
			if strings.TrimSpace(param) == `rel="next"` {
				isNext = true
				break
			}
		}
		if isNext {
			return rawURL[1 : len(rawURL)-1]
		}
	}
	return ""
}

func (c *GitHubClient) doRequest(ctx context.Context, method, rawURL string, reqBody []byte) ([]byte, string, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		bodyReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "review-panel-ctl")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 512 {
			snippet = snippet[:512] + "..."
		}
		return nil, "", &GitHubHTTPError{Method: method, URL: rawURL, StatusCode: resp.StatusCode, Body: snippet}
	}
	return body, ParseNextLink(resp.Header.Get("Link")), nil
}

func (c *GitHubClient) doGET(ctx context.Context, rawURL string) ([]byte, string, error) {
	return c.doRequest(ctx, http.MethodGet, rawURL, nil)
}

func (c *GitHubClient) nextPageURL(next string, pageCount int, visited map[string]struct{}) (string, error) {
	if next == "" {
		return "", nil
	}
	if pageCount >= c.maxPages() {
		return "", fmt.Errorf("github pagination exceeded max pages (%d)", c.maxPages())
	}
	validated, err := c.validateNextURL(next)
	if err != nil {
		return "", err
	}
	if _, seen := visited[validated]; seen {
		return "", fmt.Errorf("github pagination cycle detected for %q", validated)
	}
	visited[validated] = struct{}{}
	return validated, nil
}

func getPaginated[T any](ctx context.Context, c *GitHubClient, startURL string) ([]T, error) {
	var all []T
	visited := map[string]struct{}{startURL: {}}
	nextURL := startURL
	for pageCount := 1; nextURL != ""; pageCount++ {
		body, next, err := c.doGET(ctx, nextURL)
		if err != nil {
			return nil, err
		}
		var page []T
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("decode %s: %w", nextURL, err)
		}
		all = append(all, page...)
		nextURL, err = c.nextPageURL(next, pageCount, visited)
		if err != nil {
			return nil, err
		}
	}
	return all, nil
}

// ListOpenIssues lists all open issues ordered by oldest updated first,
// excluding pull requests returned by GitHub's /issues endpoint.
func (c *GitHubClient) ListOpenIssues(ctx context.Context) ([]Issue, error) {
	startURL := fmt.Sprintf(
		"%s/repos/%s/%s/issues?state=open&sort=updated&direction=asc&per_page=100",
		c.baseURL(), c.Owner, c.Repo,
	)
	items, err := getPaginated[Issue](ctx, c, startURL)
	if err != nil {
		return nil, err
	}
	issues := make([]Issue, 0, len(items))
	for _, item := range items {
		if item.PullRequest != nil {
			continue
		}
		issues = append(issues, item)
	}
	return issues, nil
}

// ListIssuesByLabel lists open issues with the given label oldest-first,
// excluding pull requests returned by GitHub's /issues endpoint.
func (c *GitHubClient) ListIssuesByLabel(ctx context.Context, label string) ([]Issue, error) {
	lbl := strings.TrimSpace(label)
	if lbl == "" {
		lbl = DefaultLabelApproved
	}
	startURL := fmt.Sprintf(
		"%s/repos/%s/%s/issues?state=open&labels=%s&sort=created&direction=asc&per_page=100",
		c.baseURL(), c.Owner, c.Repo, url.QueryEscape(lbl),
	)
	items, err := getPaginated[Issue](ctx, c, startURL)
	if err != nil {
		return nil, err
	}
	issues := make([]Issue, 0, len(items))
	for _, item := range items {
		if item.PullRequest != nil {
			continue
		}
		issues = append(issues, item)
	}
	return issues, nil
}

// ListApprovedIssues lists open issues labeled agent:approved oldest-first,
// excluding pull requests returned by GitHub's /issues endpoint.
func (c *GitHubClient) ListApprovedIssues(ctx context.Context) ([]Issue, error) {
	return c.ListIssuesByLabel(ctx, DefaultLabelApproved)
}

// ListBlockedBy returns the native GitHub blocked_by dependencies for an issue.
func (c *GitHubClient) ListBlockedBy(ctx context.Context, issueNum int) ([]Issue, error) {
	startURL := fmt.Sprintf(
		"%s/repos/%s/%s/issues/%d/dependencies/blocked_by?per_page=100",
		c.baseURL(), c.Owner, c.Repo, issueNum,
	)
	return getPaginated[Issue](ctx, c, startURL)
}

// ListOpenPullRequests lists open pull requests oldest-first.
func (c *GitHubClient) ListOpenPullRequests(ctx context.Context) ([]PullRequestInfo, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/pulls?state=open&sort=created&direction=asc&per_page=100", c.baseURL(), c.Owner, c.Repo)
	return getPaginated[PullRequestInfo](ctx, c, u)
}

// ListRepoLabels lists all labels configured in the repository.
func (c *GitHubClient) ListRepoLabels(ctx context.Context) ([]Label, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/labels?per_page=100", c.baseURL(), c.Owner, c.Repo)
	return getPaginated[Label](ctx, c, u)
}

// AddLabels adds labels to an issue or pull request via POST /issues/{num}/labels.
func (c *GitHubClient) AddLabels(ctx context.Context, issueNum int, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	payload, err := json.Marshal(struct {
		Labels []string `json:"labels"`
	}{Labels: labels})
	if err != nil {
		return err
	}
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d/labels", c.baseURL(), c.Owner, c.Repo, issueNum)
	_, _, err = c.doRequest(ctx, http.MethodPost, u, payload)
	return err
}

// RemoveLabel removes a label from an issue or pull request via DELETE /issues/{num}/labels/{label}.
// Missing labels (HTTP 404) are treated as already absent and return nil.
func (c *GitHubClient) RemoveLabel(ctx context.Context, issueNum int, label string) error {
	label = strings.TrimSpace(label)
	if label == "" {
		return nil
	}
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d/labels/%s", c.baseURL(), c.Owner, c.Repo, issueNum, url.PathEscape(label))
	_, _, err := c.doRequest(ctx, http.MethodDelete, u, nil)
	if IsGitHubNotFoundError(err) {
		return nil
	}
	return err
}

// GetAuthenticatedUser returns the login of the user owning the configured GitHub token.
func (c *GitHubClient) GetAuthenticatedUser(ctx context.Context) (string, error) {
	u := fmt.Sprintf("%s/user", c.baseURL())
	body, _, err := c.doGET(ctx, u)
	if err != nil {
		return "", err
	}
	var user GitHubUser
	if err := json.Unmarshal(body, &user); err != nil {
		return "", fmt.Errorf("decode %s: %w", u, err)
	}
	login := strings.TrimSpace(user.Login)
	if login == "" {
		return "", errors.New("github /user returned empty login")
	}
	return login, nil
}

// CreatePullReview creates a draft (when req.Event is empty) or submitted review on a pull request.
func (c *GitHubClient) CreatePullReview(ctx context.Context, prNum int, req CreatePullReviewRequest) (*Review, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/reviews", c.baseURL(), c.Owner, c.Repo, prNum)
	body, _, err := c.doRequest(ctx, http.MethodPost, u, payload)
	if err != nil {
		return nil, err
	}
	var rv Review
	if err := json.Unmarshal(body, &rv); err != nil {
		return nil, fmt.Errorf("decode %s: %w", u, err)
	}
	return &rv, nil
}

// ListReviewComments returns inline comments attached to a specific PR review (including PENDING drafts).
func (c *GitHubClient) ListReviewComments(ctx context.Context, prNum int, reviewID int64) ([]ReviewComment, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/reviews/%d/comments?per_page=100", c.baseURL(), c.Owner, c.Repo, prNum, reviewID)
	return getPaginated[ReviewComment](ctx, c, u)
}

// DeletePendingPullReview deletes a PENDING draft pull request review.
func (c *GitHubClient) DeletePendingPullReview(ctx context.Context, prNum int, reviewID int64) error {
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/reviews/%d", c.baseURL(), c.Owner, c.Repo, prNum, reviewID)
	_, _, err := c.doRequest(ctx, http.MethodDelete, u, nil)
	return err
}

// SubmitPendingPullReview submits a PENDING draft pull request review via POST /pulls/{num}/reviews/{id}/events.
func (c *GitHubClient) SubmitPendingPullReview(ctx context.Context, prNum int, reviewID int64, req SubmitPullReviewEventRequest) (*Review, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/reviews/%d/events", c.baseURL(), c.Owner, c.Repo, prNum, reviewID)
	body, _, err := c.doRequest(ctx, http.MethodPost, u, payload)
	if err != nil {
		return nil, err
	}
	var rv Review
	if err := json.Unmarshal(body, &rv); err != nil {
		return nil, fmt.Errorf("decode %s: %w", u, err)
	}
	return &rv, nil
}

// GetIssue fetches metadata for a GitHub issue.
func (c *GitHubClient) GetIssue(ctx context.Context, issueNum int) (*Issue, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d", c.baseURL(), c.Owner, c.Repo, issueNum)
	body, _, err := c.doGET(ctx, u)
	if err != nil {
		return nil, err
	}
	var issue Issue
	if err := json.Unmarshal(body, &issue); err != nil {
		return nil, fmt.Errorf("decode %s: %w", u, err)
	}
	return &issue, nil
}

// GetPullRequest fetches metadata for a pull request.
func (c *GitHubClient) GetPullRequest(ctx context.Context, prNum int) (*PullRequestInfo, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d", c.baseURL(), c.Owner, c.Repo, prNum)
	body, _, err := c.doGET(ctx, u)
	if err != nil {
		return nil, err
	}
	var pr PullRequestInfo
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, fmt.Errorf("decode %s: %w", u, err)
	}
	return &pr, nil
}

// ListIssueComments returns issue-level comments on a PR.
func (c *GitHubClient) ListIssueComments(ctx context.Context, prNum int) ([]Comment, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments?per_page=100", c.baseURL(), c.Owner, c.Repo, prNum)
	return getPaginated[Comment](ctx, c, u)
}

// CreateIssueComment posts an issue-level comment on an issue or pull request via POST /issues/{num}/comments.
func (c *GitHubClient) CreateIssueComment(ctx context.Context, issueNum int, body string) (*Comment, error) {
	payload, err := json.Marshal(struct {
		Body string `json:"body"`
	}{Body: body})
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments", c.baseURL(), c.Owner, c.Repo, issueNum)
	respBody, _, err := c.doRequest(ctx, http.MethodPost, u, payload)
	if err != nil {
		return nil, err
	}
	var comment Comment
	if err := json.Unmarshal(respBody, &comment); err != nil {
		return nil, fmt.Errorf("decode %s: %w", u, err)
	}
	return &comment, nil
}

// ListPullReviews returns reviews submitted on a PR.
func (c *GitHubClient) ListPullReviews(ctx context.Context, prNum int) ([]Review, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/reviews?per_page=100", c.baseURL(), c.Owner, c.Repo, prNum)
	return getPaginated[Review](ctx, c, u)
}

// ListPullReviewComments returns inline review comments on a PR.
func (c *GitHubClient) ListPullReviewComments(ctx context.Context, prNum int) ([]Comment, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/comments?per_page=100", c.baseURL(), c.Owner, c.Repo, prNum)
	return getPaginated[Comment](ctx, c, u)
}

// ListPullFiles returns all changed files on a pull request.
func (c *GitHubClient) ListPullFiles(ctx context.Context, prNum int) ([]PullRequestFile, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/files?per_page=100", c.baseURL(), c.Owner, c.Repo, prNum)
	return getPaginated[PullRequestFile](ctx, c, u)
}

// MergePullRequest merges a pull request via PUT /pulls/{num}/merge.
func (c *GitHubClient) MergePullRequest(ctx context.Context, prNum int, req MergePullRequestRequest) (*MergePullRequestResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/merge", c.baseURL(), c.Owner, c.Repo, prNum)
	body, _, err := c.doRequest(ctx, http.MethodPut, u, payload)
	if err != nil {
		return nil, err
	}
	var resp MergePullRequestResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode %s: %w", u, err)
	}
	return &resp, nil
}

// DeleteBranch deletes a branch ref via DELETE /git/refs/heads/{branch}.
// It refuses protected default branch names ("main", "master") and invalid path segments.
// HTTP 404 and HTTP 422 "Reference does not exist" are treated as already deleted (nil).
func (c *GitHubClient) DeleteBranch(ctx context.Context, branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return errors.New("branch name is required")
	}
	if strings.EqualFold(branch, "main") || strings.EqualFold(branch, "master") {
		return fmt.Errorf("refusing to delete protected branch %q", branch)
	}
	if strings.ContainsAny(branch, " \t\r\n") {
		return fmt.Errorf("invalid branch name %q: contains whitespace", branch)
	}
	parts := strings.Split(branch, "/")
	escaped := make([]string, len(parts))
	for i, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid branch name %q: invalid segment %q", branch, seg)
		}
		escaped[i] = url.PathEscape(seg)
	}
	u := fmt.Sprintf("%s/repos/%s/%s/git/refs/heads/%s", c.baseURL(), c.Owner, c.Repo, strings.Join(escaped, "/"))
	_, _, err := c.doRequest(ctx, http.MethodDelete, u, nil)
	if IsGitHubNotFoundError(err) {
		return nil
	}
	var httpErr *GitHubHTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnprocessableEntity &&
		strings.Contains(strings.ToLower(httpErr.Body), "reference does not exist") {
		return nil
	}
	return err
}

// InspectCommitChecks returns sorted, deduplicated failing and pending check runs and commit statuses for sha.
func (c *GitHubClient) InspectCommitChecks(ctx context.Context, sha string) (*CommitCheckSummary, error) {
	if strings.TrimSpace(sha) == "" {
		return &CommitCheckSummary{}, nil
	}
	failed := make(map[string]struct{})
	pending := make(map[string]struct{})

	nextChecks := fmt.Sprintf("%s/repos/%s/%s/commits/%s/check-runs?per_page=100", c.baseURL(), c.Owner, c.Repo, sha)
	visitedChecks := map[string]struct{}{nextChecks: {}}
	for pageCount := 1; nextChecks != ""; pageCount++ {
		body, next, err := c.doGET(ctx, nextChecks)
		if err != nil {
			return nil, err
		}
		var payload struct {
			CheckRuns []CheckRun `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode %s: %w", nextChecks, err)
		}
		for _, cr := range payload.CheckRuns {
			name := strings.TrimSpace(cr.Name)
			if name == "" {
				name = "check"
			}
			status := strings.ToUpper(strings.TrimSpace(cr.Status))
			conclusion := strings.ToUpper(strings.TrimSpace(cr.Conclusion))
			if isFailedConclusion(conclusion) {
				failed[name] = struct{}{}
			} else if (status != "" && status != "COMPLETED") || (status == "" && conclusion == "") {
				pending[name] = struct{}{}
			}
		}
		nextChecks, err = c.nextPageURL(next, pageCount, visitedChecks)
		if err != nil {
			return nil, err
		}
	}

	nextStatus := fmt.Sprintf("%s/repos/%s/%s/commits/%s/status?per_page=100", c.baseURL(), c.Owner, c.Repo, sha)
	visitedStatus := map[string]struct{}{nextStatus: {}}
	for pageCount := 1; nextStatus != ""; pageCount++ {
		body, next, err := c.doGET(ctx, nextStatus)
		if err != nil {
			return nil, err
		}
		var payload struct {
			Statuses []CommitStatus `json:"statuses"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode %s: %w", nextStatus, err)
		}
		for _, st := range payload.Statuses {
			name := strings.TrimSpace(st.Context)
			if name == "" {
				name = "check"
			}
			if isFailedStatusState(st.State) {
				failed[name] = struct{}{}
			} else if strings.EqualFold(strings.TrimSpace(st.State), "pending") {
				pending[name] = struct{}{}
			}
		}
		nextStatus, err = c.nextPageURL(next, pageCount, visitedStatus)
		if err != nil {
			return nil, err
		}
	}

	summary := &CommitCheckSummary{}
	if len(failed) > 0 {
		summary.Failed = make([]string, 0, len(failed))
		for name := range failed {
			summary.Failed = append(summary.Failed, name)
		}
		sort.Strings(summary.Failed)
	}
	if len(pending) > 0 {
		summary.Pending = make([]string, 0, len(pending))
		for name := range pending {
			summary.Pending = append(summary.Pending, name)
		}
		sort.Strings(summary.Pending)
	}
	return summary, nil
}

// ListFailedChecks returns sorted, deduplicated failing check names and commit statuses for sha.
func (c *GitHubClient) ListFailedChecks(ctx context.Context, sha string) ([]string, error) {
	summary, err := c.InspectCommitChecks(ctx, sha)
	if err != nil {
		return nil, err
	}
	return summary.Failed, nil
}

func isFailedConclusion(conclusion string) bool {
	switch strings.ToUpper(strings.TrimSpace(conclusion)) {
	case "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "CANCELLED":
		return true
	default:
		return false
	}
}

func isFailedStatusState(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "FAILURE", "ERROR":
		return true
	default:
		return false
	}
}
