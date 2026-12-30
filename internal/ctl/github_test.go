package ctl

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newTestHTTPClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		}),
	}
}

func TestGitHubClientPaginationAndFiltering(t *testing.T) {
	const baseURL = "http://github.test"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("missing or wrong Authorization header: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Errorf("unexpected API version header: %q", r.Header.Get("X-GitHub-Api-Version"))
		}

		switch r.URL.Path {
		case "/repos/neonstalwart/review-panel/issues":
			page := r.URL.Query().Get("page")
			if page == "" {
				if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("labels") != "agent:approved" {
					t.Errorf("unexpected issues query: %s", r.URL.RawQuery)
				}
				w.Header().Set("Link", `<`+baseURL+`/repos/neonstalwart/review-panel/issues?page=2>; rel="next", <`+baseURL+`/repos/neonstalwart/review-panel/issues?page=2>; rel="last"`)
				_, _ = w.Write([]byte(`[
					{"number": 10, "title": "PR disguised as issue", "state": "open", "labels": [{"name": "agent:approved"}], "pull_request": {"url": "https://api.github.com/pulls/10"}},
					{"number": 12, "title": "Real issue page 1", "state": "open", "labels": [{"name": "agent:approved"}]}
				]`))
				return
			}
			if page == "2" {
				_, _ = w.Write([]byte(`[
					{"number": 5, "title": "Real issue page 2", "state": "open", "labels": [{"name": "agent:approved"}]}
				]`))
				return
			}
		case "/repos/neonstalwart/review-panel/issues/5/dependencies/blocked_by":
			_, _ = w.Write([]byte(`[
				{"number": 1, "state": "closed"},
				{"number": 2, "state": "open"}
			]`))
			return
		case "/repos/neonstalwart/review-panel/pulls/42":
			_, _ = w.Write([]byte(`{
				"number": 42,
				"state": "closed",
				"merged": true,
				"merged_at": "2026-12-18T00:00:00Z",
				"title": "Add widget",
				"html_url": "https://github.com/neonstalwart/review-panel/pull/42",
				"head": {"sha": "abcdef1234567890"}
			}`))
			return
		case "/repos/neonstalwart/review-panel/commits/abcdef1234567890/check-runs":
			_, _ = w.Write([]byte(`{"check_runs": [
				{"name": "unit", "conclusion": "failure"},
				{"name": "lint", "conclusion": "success"},
				{"name": "timeout-job", "conclusion": "timed_out"},
				{"name": "unit", "conclusion": "cancelled"}
			]}`))
			return
		case "/repos/neonstalwart/review-panel/commits/abcdef1234567890/status":
			_, _ = w.Write([]byte(`{"statuses": [
				{"context": "ci/build", "state": "error"},
				{"context": "unit", "state": "failure"},
				{"context": "ci/docs", "state": "success"}
			]}`))
			return
		}
		http.NotFound(w, r)
	})

	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      "neonstalwart",
		Repo:       "review-panel",
		Token:      "test-token",
		HTTPClient: newTestHTTPClient(handler),
	}
	ctx := context.Background()

	issues, err := client.ListApprovedIssues(ctx)
	if err != nil {
		t.Fatalf("ListApprovedIssues: %v", err)
	}
	if len(issues) != 2 || issues[0].Number != 12 || issues[1].Number != 5 {
		b, _ := json.Marshal(issues)
		t.Fatalf("unexpected issues (expected PR #10 excluded and 2 pages merged): %s", string(b))
	}

	blockers, err := client.ListBlockedBy(ctx, 5)
	if err != nil {
		t.Fatalf("ListBlockedBy: %v", err)
	}
	if len(blockers) != 2 || blockers[1].Number != 2 || blockers[1].State != "open" {
		t.Fatalf("unexpected blockers: %+v", blockers)
	}

	pr, err := client.GetPullRequest(ctx, 42)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if pr.NormalizedState() != "MERGED" {
		t.Fatalf("NormalizedState = %q, want MERGED", pr.NormalizedState())
	}

	failed, err := client.ListFailedChecks(ctx, "abcdef1234567890")
	if err != nil {
		t.Fatalf("ListFailedChecks: %v", err)
	}
	wantFailed := []string{"ci/build", "timeout-job", "unit"}
	if !reflect.DeepEqual(failed, wantFailed) {
		t.Fatalf("ListFailedChecks = %v, want %v", failed, wantFailed)
	}
}

func TestGitHubClientHTTPError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"rate limit exceeded"}`))
	})

	client := &GitHubClient{
		BaseURL:    "http://github.test",
		Owner:      "o",
		Repo:       "r",
		HTTPClient: newTestHTTPClient(handler),
	}
	_, err := client.ListApprovedIssues(context.Background())
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected HTTP 403 error, got %v", err)
	}
	if !IsGlobalGitHubAuthError(err) {
		t.Fatalf("expected IsGlobalGitHubAuthError(403)=true")
	}
	if IsGlobalGitHubAuthError(&GitHubHTTPError{StatusCode: http.StatusNotFound}) {
		t.Fatalf("expected IsGlobalGitHubAuthError(404)=false")
	}
	if !IsGlobalGitHubAuthError(&GitHubHTTPError{StatusCode: http.StatusUnauthorized}) {
		t.Fatalf("expected IsGlobalGitHubAuthError(401)=true")
	}
}

func TestGitHubClientPaginationGuardsAndAuthorDecoding(t *testing.T) {
	const baseURL = "http://github.test"
	evilHit := false

	// 1. Cross-origin Link rejected.
	crossOrigin := &GitHubClient{
		BaseURL: baseURL,
		Owner:   "o",
		Repo:    "r",
		Token:   "tok",
		HTTPClient: newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Host != "github.test" {
				evilHit = true
			}
			w.Header().Set("Link", `<https://evil.example/steal>; rel="next"`)
			_, _ = w.Write([]byte(`[]`))
		})),
	}
	if _, err := crossOrigin.ListApprovedIssues(context.Background()); err == nil || !strings.Contains(err.Error(), "cross-origin") {
		t.Fatalf("expected cross-origin error, got %v", err)
	}
	if evilHit {
		t.Fatal("cross-origin URL must never be contacted")
	}

	// 2. Cycle rejected.
	cycle := &GitHubClient{
		BaseURL: baseURL,
		Owner:   "o",
		Repo:    "r",
		HTTPClient: newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", `<`+r.URL.String()+`>; rel="next"`)
			_, _ = w.Write([]byte(`[]`))
		})),
	}
	if _, err := cycle.ListApprovedIssues(context.Background()); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}

	// 3. MaxPages cap enforced.
	capped := &GitHubClient{
		BaseURL:  baseURL,
		Owner:    "o",
		Repo:     "r",
		MaxPages: 2,
		HTTPClient: newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("page") {
			case "":
				w.Header().Set("Link", `<`+baseURL+`/repos/o/r/issues?page=2>; rel="next"`)
			case "2":
				w.Header().Set("Link", `<`+baseURL+`/repos/o/r/issues?page=3>; rel="next"`)
			}
			_, _ = w.Write([]byte(`[]`))
		})),
	}
	if _, err := capped.ListApprovedIssues(context.Background()); err == nil || !strings.Contains(err.Error(), "max pages") {
		t.Fatalf("expected max pages error, got %v", err)
	}

	// 4. Author login and association decoded on comments and reviews.
	meta := &GitHubClient{
		BaseURL: baseURL,
		Owner:   "o",
		Repo:    "r",
		HTTPClient: newTestHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/o/r/issues/1/comments":
				_, _ = w.Write([]byte(`[{"id":1,"body":"hi","user":{"login":"alice"},"author_association":"OWNER"}]`))
			case "/repos/o/r/pulls/1/reviews":
				_, _ = w.Write([]byte(`[{"id":2,"state":"COMMENTED","body":"note","user":{"login":"bob"},"author_association":"COLLABORATOR"}]`))
			default:
				http.NotFound(w, r)
			}
		})),
	}
	ic, err := meta.ListIssueComments(context.Background(), 1)
	if err != nil || len(ic) != 1 || ic[0].User.Login != "alice" || ic[0].AuthorAssociation != "OWNER" {
		t.Fatalf("unexpected comments: %+v err=%v", ic, err)
	}
	rv, err := meta.ListPullReviews(context.Background(), 1)
	if err != nil || len(rv) != 1 || rv[0].User.Login != "bob" || rv[0].AuthorAssociation != "COLLABORATOR" {
		t.Fatalf("unexpected reviews: %+v err=%v", rv, err)
	}
}

func TestPullRequestNormalizedState(t *testing.T) {
	if s := (PullRequestInfo{State: "open"}).NormalizedState(); s != "OPEN" {
		t.Fatalf("got %q, want OPEN", s)
	}
	if s := (PullRequestInfo{State: "closed"}).NormalizedState(); s != "CLOSED" {
		t.Fatalf("got %q, want CLOSED", s)
	}
	if s := (PullRequestInfo{State: "closed", Merged: true}).NormalizedState(); s != "MERGED" {
		t.Fatalf("got %q, want MERGED", s)
	}
	if s := (PullRequestInfo{State: "closed", MergedAt: "2026-01-01T00:00:00Z"}).NormalizedState(); s != "MERGED" {
		t.Fatalf("got %q, want MERGED", s)
	}
}

func TestGitHubClientListOpenPullRequestsAndAddLabels(t *testing.T) {
	const baseURL = "http://github.test"
	var gotLabelsBody map[string][]string
	var gotContentType string

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls":
			if r.URL.Query().Get("page") == "" {
				if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("sort") != "created" || r.URL.Query().Get("direction") != "asc" {
					t.Errorf("unexpected pulls query: %s", r.URL.RawQuery)
				}
				w.Header().Set("Link", `<`+baseURL+`/repos/o/r/pulls?page=2>; rel="next"`)
				_, _ = w.Write([]byte(`[{
					"number": 10,
					"state": "open",
					"draft": true,
					"created_at": "2026-12-18T10:00:00Z",
					"title": "Draft PR",
					"html_url": "https://github.com/o/r/pull/10",
					"user": {"login": "alice"},
					"author_association": "OWNER",
					"labels": [{"name": "agent:review-in-progress"}],
					"head": {"ref": "auto/issue-10", "sha": "aaa111"},
					"base": {"ref": "main"}
				}]`))
				return
			}
			_, _ = w.Write([]byte(`[{
				"number": 11,
				"state": "open",
				"draft": false,
				"created_at": "2026-12-18T11:00:00Z",
				"title": "Ready PR",
				"user": {"login": "bob"},
				"author_association": "COLLABORATOR",
				"labels": [],
				"head": {"ref": "auto/issue-11", "sha": "bbb222"},
				"base": {"ref": "main"}
			}]`))
			return
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/11/labels":
			gotContentType = r.Header.Get("Content-Type")
			if err := json.NewDecoder(r.Body).Decode(&gotLabelsBody); err != nil {
				t.Errorf("decode labels body: %v", err)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"name": "needs-human-review"}]`))
			return
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/12/labels":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"validation failed"}`))
			return
		default:
			http.NotFound(w, r)
		}
	})

	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      "o",
		Repo:       "r",
		Token:      "tok",
		HTTPClient: newTestHTTPClient(handler),
	}
	ctx := context.Background()

	prs, err := client.ListOpenPullRequests(ctx)
	if err != nil {
		t.Fatalf("ListOpenPullRequests: %v", err)
	}
	if len(prs) != 2 {
		t.Fatalf("got %d PRs, want 2", len(prs))
	}
	if !prs[0].Draft || prs[0].User.Login != "alice" || prs[0].AuthorAssociation != "OWNER" || !prs[0].HasLabel(DefaultLabelReviewInProgress) || prs[0].CreatedAt != "2026-12-18T10:00:00Z" {
		t.Fatalf("unexpected PR[0]: %+v", prs[0])
	}
	if prs[1].Draft || prs[1].HasLabel(DefaultLabelNeedsHumanReview) || prs[1].Head.SHA != "bbb222" {
		t.Fatalf("unexpected PR[1]: %+v", prs[1])
	}

	if err := client.AddLabels(ctx, 11, nil); err != nil {
		t.Fatalf("AddLabels empty: %v", err)
	}
	if err := client.AddLabels(ctx, 11, []string{DefaultLabelNeedsHumanReview}); err != nil {
		t.Fatalf("AddLabels 11: %v", err)
	}
	if gotContentType != "application/json" || !reflect.DeepEqual(gotLabelsBody["labels"], []string{DefaultLabelNeedsHumanReview}) {
		t.Fatalf("unexpected AddLabels request: ct=%q body=%+v", gotContentType, gotLabelsBody)
	}
	err = client.AddLabels(ctx, 12, []string{DefaultLabelNeedsHumanReview})
	if err == nil || !strings.Contains(err.Error(), "POST") || !strings.Contains(err.Error(), "422") {
		t.Fatalf("expected POST 422 error, got %v", err)
	}
}

func TestGitHubClientCreateIssueComment(t *testing.T) {
	const baseURL = "http://github.test"
	var gotBody map[string]string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/35/comments":
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Fatalf("decode comment payload: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":999,"body":"posted"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/36/comments":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"forbidden"}`))
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	})
	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      "o",
		Repo:       "r",
		Token:      "tok",
		HTTPClient: newTestHTTPClient(handler),
	}
	c, err := client.CreateIssueComment(context.Background(), 35, "hello stall")
	if err != nil || c == nil || c.ID != 999 || gotBody["body"] != "hello stall" {
		t.Fatalf("CreateIssueComment 35 = (%+v, %v) payload=%+v", c, err, gotBody)
	}
	if _, err := client.CreateIssueComment(context.Background(), 36, "fail"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 error, got %v", err)
	}
}

func TestGitHubClientReviewActionEndpoints(t *testing.T) {
	const baseURL = "http://github.test"
	var gotDeletedPath string
	var gotDeletedReviewPath string
	var gotReviewPayload map[string]any
	var gotSubmitPayload map[string]any

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/issues/36/labels/agent:review-in-progress":
			gotDeletedPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/issues/37/labels/agent:review-in-progress":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Label does not exist"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login":"neonstalwart"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls/36/reviews":
			if err := json.NewDecoder(r.Body).Decode(&gotReviewPayload); err != nil {
				t.Errorf("decode review request: %v", err)
			}
			_, _ = w.Write([]byte(`{"id":77,"state":"PENDING","body":"Draft","html_url":"https://github.com/o/r/pull/36#pullrequestreview-77"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/36/reviews/77/comments":
			_, _ = w.Write([]byte(`[{"id":501,"path":"a.go","line":12,"original_line":12,"side":"RIGHT","body":"Check err","html_url":"https://github.com/o/r/pull/36#discussion_r501","user":{"login":"neonstalwart"}}]`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/pulls/36/reviews/77":
			gotDeletedReviewPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls/36/reviews/77/events":
			if err := json.NewDecoder(r.Body).Decode(&gotSubmitPayload); err != nil {
				t.Errorf("decode submit review request: %v", err)
			}
			_, _ = w.Write([]byte(`{"id":77,"state":"COMMENTED","body":"Final","html_url":"https://github.com/o/r/pull/36#pullrequestreview-77"}`))
		default:
			http.NotFound(w, r)
		}
	})

	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      "o",
		Repo:       "r",
		Token:      "tok",
		HTTPClient: newTestHTTPClient(handler),
	}
	ctx := context.Background()

	if !IsGitHubNotFoundError(&GitHubHTTPError{StatusCode: http.StatusNotFound}) || IsGitHubNotFoundError(&GitHubHTTPError{StatusCode: http.StatusInternalServerError}) {
		t.Fatal("IsGitHubNotFoundError classification mismatch")
	}
	if err := client.RemoveLabel(ctx, 36, DefaultLabelReviewInProgress); err != nil {
		t.Fatalf("RemoveLabel 36: %v", err)
	}
	if gotDeletedPath != "/repos/o/r/issues/36/labels/agent:review-in-progress" {
		t.Fatalf("unexpected delete path: %q", gotDeletedPath)
	}
	if err := client.RemoveLabel(ctx, 37, DefaultLabelReviewInProgress); err != nil {
		t.Fatalf("RemoveLabel 404 should be idempotent, got %v", err)
	}
	login, err := client.GetAuthenticatedUser(ctx)
	if err != nil || login != "neonstalwart" {
		t.Fatalf("GetAuthenticatedUser = (%q, %v)", login, err)
	}
	rv, err := client.CreatePullReview(ctx, 36, CreatePullReviewRequest{
		CommitID: "abc1234",
		Body:     "Draft",
	})
	if err != nil || rv.ID != 77 || rv.State != "PENDING" || rv.HTMLURL != "https://github.com/o/r/pull/36#pullrequestreview-77" {
		t.Fatalf("CreatePullReview = (%+v, %v)", rv, err)
	}
	if gotReviewPayload["commit_id"] != "abc1234" {
		t.Fatalf("expected commit_id=abc1234, got %+v", gotReviewPayload)
	}
	if _, hasEvent := gotReviewPayload["event"]; hasEvent {
		t.Fatalf("expected event omitted for PENDING draft, got %+v", gotReviewPayload)
	}
	comments, err := client.ListReviewComments(ctx, 36, 77)
	if err != nil || len(comments) != 1 || comments[0].HTMLURL != "https://github.com/o/r/pull/36#discussion_r501" {
		t.Fatalf("ListReviewComments = (%+v, %v)", comments, err)
	}
	if err := client.DeletePendingPullReview(ctx, 36, 77); err != nil {
		t.Fatalf("DeletePendingPullReview: %v", err)
	}
	if gotDeletedReviewPath != "/repos/o/r/pulls/36/reviews/77" {
		t.Fatalf("unexpected delete review path: %q", gotDeletedReviewPath)
	}
	submitted, err := client.SubmitPendingPullReview(ctx, 36, 77, SubmitPullReviewEventRequest{
		Body:  "Final",
		Event: "COMMENT",
	})
	if err != nil || submitted.State != "COMMENTED" || submitted.HTMLURL != "https://github.com/o/r/pull/36#pullrequestreview-77" {
		t.Fatalf("SubmitPendingPullReview = (%+v, %v)", submitted, err)
	}
	if gotSubmitPayload["event"] != "COMMENT" || gotSubmitPayload["body"] != "Final" {
		t.Fatalf("unexpected SubmitPendingPullReview payload: %+v", gotSubmitPayload)
	}
}

func TestGitHubClientMergeChecksFilesAndDeleteBranch(t *testing.T) {
	const baseURL = "http://github.test"
	var gotMergePayload map[string]any
	var gotDeletedRefPath string

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/commits/deadbeef/check-runs":
			_, _ = w.Write([]byte(`{"check_runs": [
				{"name": "unit", "status": "completed", "conclusion": "failure"},
				{"name": "lint", "status": "completed", "conclusion": "success"},
				{"name": "legacy-ok", "conclusion": "success"},
				{"name": "legacy-empty"},
				{"name": "e2e", "status": "in_progress", "conclusion": ""},
				{"name": "build", "status": "queued"}
			]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/commits/deadbeef/status":
			_, _ = w.Write([]byte(`{"statuses": [
				{"context": "ci/deploy", "state": "pending"},
				{"context": "ci/style", "state": "error"},
				{"context": "ci/docs", "state": "success"},
				{"context": "unit", "state": "failure"}
			]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/36/files":
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", `<`+baseURL+`/repos/o/r/pulls/36/files?page=2>; rel="next"`)
				_, _ = w.Write([]byte(`[{"filename":"plugin.json","status":"modified"}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"filename":"cmd/autoworker/main.go","status":"modified"}]`))
		case r.Method == http.MethodPut && r.URL.Path == "/repos/o/r/pulls/36/merge":
			if err := json.NewDecoder(r.Body).Decode(&gotMergePayload); err != nil {
				t.Errorf("decode merge request: %v", err)
			}
			_, _ = w.Write([]byte(`{"sha":"998877665544","merged":true,"message":"Pull Request successfully merged"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/git/refs/heads/auto/issue-36":
			gotDeletedRefPath = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/git/refs/heads/auto/missing-404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/git/refs/heads/auto/missing-422":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Reference does not exist"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/git/refs/heads/auto/fail-422":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Branch protection denied"}`))
		default:
			http.NotFound(w, r)
		}
	})

	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      "o",
		Repo:       "r",
		Token:      "tok",
		HTTPClient: newTestHTTPClient(handler),
	}
	ctx := context.Background()

	checks, err := client.InspectCommitChecks(ctx, "deadbeef")
	if err != nil {
		t.Fatalf("InspectCommitChecks: %v", err)
	}
	wantFailed := []string{"ci/style", "unit"}
	wantPending := []string{"build", "ci/deploy", "e2e", "legacy-empty"}
	if !reflect.DeepEqual(checks.Failed, wantFailed) || !reflect.DeepEqual(checks.Pending, wantPending) {
		t.Fatalf("InspectCommitChecks = %+v, want failed=%v pending=%v", checks, wantFailed, wantPending)
	}

	files, err := client.ListPullFiles(ctx, 36)
	if err != nil || len(files) != 2 || files[0].Filename != "plugin.json" || files[1].Filename != "cmd/autoworker/main.go" {
		t.Fatalf("ListPullFiles = (%+v, %v)", files, err)
	}

	mergeResp, err := client.MergePullRequest(ctx, 36, MergePullRequestRequest{
		SHA:         "deadbeef",
		MergeMethod: "squash",
		CommitTitle: "Merge PR #36",
	})
	if err != nil || !mergeResp.Merged || mergeResp.SHA != "998877665544" {
		t.Fatalf("MergePullRequest = (%+v, %v)", mergeResp, err)
	}
	if gotMergePayload["sha"] != "deadbeef" || gotMergePayload["merge_method"] != "squash" || gotMergePayload["commit_title"] != "Merge PR #36" {
		t.Fatalf("unexpected MergePullRequest payload: %+v", gotMergePayload)
	}

	if err := client.DeleteBranch(ctx, "auto/issue-36"); err != nil {
		t.Fatalf("DeleteBranch: %v", err)
	}
	if gotDeletedRefPath != "/repos/o/r/git/refs/heads/auto/issue-36" {
		t.Fatalf("unexpected DeleteBranch path: %q", gotDeletedRefPath)
	}
	if err := client.DeleteBranch(ctx, "auto/missing-404"); err != nil {
		t.Fatalf("DeleteBranch 404 should be idempotent, got %v", err)
	}
	if err := client.DeleteBranch(ctx, "auto/missing-422"); err != nil {
		t.Fatalf("DeleteBranch 422 'Reference does not exist' should be idempotent, got %v", err)
	}
	if err := client.DeleteBranch(ctx, "auto/fail-422"); err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatalf("expected non-missing 422 error, got %v", err)
	}
	for _, bad := range []string{"", "main", "MASTER", "auto/../main", "auto//bad", "auto/./x", "bad branch"} {
		if err := client.DeleteBranch(ctx, bad); err == nil {
			t.Errorf("DeleteBranch(%q) expected error", bad)
		}
	}
}

func TestListRepoLabelsPaginated(t *testing.T) {
	const baseURL = "http://github.test"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/octo/repo/labels" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"name":"agent:needs-human"},{"name":"needs-human-review"}]`))
			return
		}
		w.Header().Set("Link", `<`+baseURL+`/repos/octo/repo/labels?per_page=100&page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"name":"agent:approved"},{"name":"agent:in-progress"}]`))
	})

	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      "octo",
		Repo:       "repo",
		Token:      "tok",
		HTTPClient: newTestHTTPClient(handler),
	}
	labels, err := client.ListRepoLabels(context.Background())
	if err != nil {
		t.Fatalf("ListRepoLabels: %v", err)
	}
	if len(labels) != 4 || labels[0].Name != "agent:approved" || labels[3].Name != "needs-human-review" {
		t.Fatalf("unexpected labels: %+v", labels)
	}
}

func TestGitHubClientListOpenIssues(t *testing.T) {
	const baseURL = "http://github.test"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/neonstalwart/review-panel/issues" {
			http.NotFound(w, r)
			return
		}
		page := r.URL.Query().Get("page")
		if page == "" {
			q := r.URL.Query()
			if q.Get("state") != "open" || q.Get("sort") != "updated" || q.Get("direction") != "asc" || q.Get("per_page") != "100" {
				t.Errorf("unexpected ListOpenIssues query: %s", r.URL.RawQuery)
			}
			w.Header().Set("Link", `<`+baseURL+`/repos/neonstalwart/review-panel/issues?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[
				{"number": 20, "title": "PR item", "state": "open", "pull_request": {"url": "https://api.github.com/pulls/20"}},
				{"number": 21, "title": "Oldest issue", "state": "open", "updated_at": "2026-01-01T00:00:00Z"}
			]`))
			return
		}
		if page == "2" {
			_, _ = w.Write([]byte(`[
				{"number": 22, "title": "Second page issue", "state": "open", "updated_at": "2026-01-02T00:00:00Z"}
			]`))
			return
		}
		http.NotFound(w, r)
	})

	client := &GitHubClient{
		BaseURL:    baseURL,
		Owner:      "neonstalwart",
		Repo:       "review-panel",
		Token:      "test-token",
		HTTPClient: newTestHTTPClient(handler),
	}
	issues, err := client.ListOpenIssues(context.Background())
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if len(issues) != 2 || issues[0].Number != 21 || issues[1].Number != 22 {
		t.Fatalf("unexpected issues (expected PR #20 excluded and 2 pages merged): %+v", issues)
	}
}
