package autoworker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// DefaultMaxReviewPayloadBytes caps review body and inline comments file reads.
const DefaultMaxReviewPayloadBytes = 256 * 1024

// PRReviewActionClient is the GitHub subset required by narrow PR reviewer action commands.
type PRReviewActionClient interface {
	GetPullRequest(ctx context.Context, prNum int) (*PullRequestInfo, error)
	GetAuthenticatedUser(ctx context.Context) (string, error)
	ListPullReviews(ctx context.Context, prNum int) ([]Review, error)
	ListReviewComments(ctx context.Context, prNum int, reviewID int64) ([]ReviewComment, error)
	AddLabels(ctx context.Context, issueNum int, labels []string) error
	RemoveLabel(ctx context.Context, issueNum int, label string) error
	CreatePullReview(ctx context.Context, prNum int, req CreatePullReviewRequest) (*Review, error)
	DeletePendingPullReview(ctx context.Context, prNum int, reviewID int64) error
	SubmitPendingPullReview(ctx context.Context, prNum int, reviewID int64, req SubmitPullReviewEventRequest) (*Review, error)
}

// ReadBoundedScratchFile reads a regular non-symlink file strictly inside one of
// allowedRoots and enforces maxBytes to prevent arbitrary host file exfiltration.
func ReadBoundedScratchFile(allowedRoots []string, filePath string, maxBytes int64) ([]byte, error) {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil, errors.New("file path is required")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxReviewPayloadBytes
	}
	if len(allowedRoots) == 0 {
		return nil, errors.New("no allowed scratch directories configured")
	}

	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, err
	}
	absPath = filepath.Clean(absPath)

	linfo, err := os.Lstat(absPath)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", filePath, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing symlink file %q", filePath)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %q", filePath)
	}

	resolvedFile, err := resolvePathWithSymlinks(absPath)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", filePath, err)
	}
	allowed := false
	var lastRootErr error
	for _, root := range allowedRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, rerr := filepath.Abs(root)
		if rerr != nil {
			continue
		}
		absRoot = filepath.Clean(absRoot)
		rootInfo, statErr := os.Lstat(absRoot)
		if statErr != nil {
			continue
		}
		if err := verifyNonSymlinkOwnedDir(absRoot); err != nil {
			lastRootErr = fmt.Errorf("scratch root invalid: %w", err)
			continue
		}
		if parent := filepath.Dir(absRoot); filepath.Base(parent) == ".review-panel" {
			if err := verifyNonSymlinkOwnedDir(parent); err != nil {
				lastRootErr = fmt.Errorf("scratch root ancestor invalid: %w", err)
				continue
			}
		}
		resolvedRoot, rerr := resolvePathWithSymlinks(absRoot)
		if rerr != nil {
			continue
		}
		rel, rerr := filepath.Rel(resolvedRoot, resolvedFile)
		if rerr != nil || rel == "" || rel == "." || rel == ".." ||
			strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
			continue
		}
		// Walk upward from the file's directory using os.SameFile so /var vs /private/var
		// aliases on macOS pass while symlinked or foreign-owned subdirectories fail.
		cur := filepath.Dir(absPath)
		reachedRoot := false
		for {
			curInfo, lerr := os.Lstat(cur)
			if lerr != nil {
				lastRootErr = lerr
				break
			}
			if os.SameFile(curInfo, rootInfo) {
				reachedRoot = true
				break
			}
			if err := verifyNonSymlinkOwnedDir(cur); err != nil {
				lastRootErr = fmt.Errorf("scratch subdirectory invalid: %w", err)
				break
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
		if reachedRoot {
			allowed = true
			break
		}
	}
	if !allowed {
		if lastRootErr != nil {
			return nil, lastRootErr
		}
		return nil, fmt.Errorf("file %q must reside inside an allowed scratch directory", filePath)
	}

	f, err := os.OpenFile(resolvedFile, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %q", filePath)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds max size of %d bytes", filePath, maxBytes)
	}
	return data, nil
}

// ClaimPRReview verifies prNum is open, non-draft, trusted (when repoOwner is set),
// and unclaimed, then adds agent:review-in-progress.
func ClaimPRReview(ctx context.Context, gh PRReviewActionClient, prNum int, repoOwner string, allowedAuthors []string) error {
	if prNum <= 0 {
		return fmt.Errorf("invalid pr number: %d", prNum)
	}
	pr, err := gh.GetPullRequest(ctx, prNum)
	if err != nil {
		return err
	}
	if pr.NormalizedState() != "OPEN" {
		return fmt.Errorf("cannot claim PR #%d: state is %s", prNum, pr.NormalizedState())
	}
	if pr.Draft {
		return fmt.Errorf("cannot claim PR #%d: PR is a draft", prNum)
	}
	if repoOwner != "" && !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, repoOwner, buildAllowedAuthorSet(allowedAuthors)) {
		return fmt.Errorf("cannot claim PR #%d: untrusted author %q", prNum, pr.User.Login)
	}
	if pr.HasLabel(LabelReviewInProgress) {
		return fmt.Errorf("cannot claim PR #%d: already labeled %s", prNum, LabelReviewInProgress)
	}
	if pr.HasLabel(LabelNeedsHumanReview) {
		return fmt.Errorf("cannot claim PR #%d: labeled %s", prNum, LabelNeedsHumanReview)
	}
	return gh.AddLabels(ctx, prNum, []string{LabelReviewInProgress})
}

// ReleasePRReview removes agent:review-in-progress from prNum (idempotent if already absent).
func ReleasePRReview(ctx context.Context, gh PRReviewActionClient, prNum int) error {
	if prNum <= 0 {
		return fmt.Errorf("invalid pr number: %d", prNum)
	}
	return gh.RemoveLabel(ctx, prNum, LabelReviewInProgress)
}

// SubmitPRReviewOptions configures SubmitPRReview.
type SubmitPRReviewOptions struct {
	PRNum          int
	HeadSHA        string
	Round          int
	Mode           string
	Verdict        string // approve | comment | request-changes
	Body           string
	Comments       []PullReviewCommentInput
	ReplaceDraft   bool
	RepoOwner      string
	AllowedAuthors []string
}

// SubmitPRReviewResult reports whether a review was created or deferred by an existing PENDING draft.
type SubmitPRReviewResult struct {
	Posted            bool            `json:"posted"`
	ReviewID          int64           `json:"review_id,omitempty"`
	Event             string          `json:"event,omitempty"`
	HTMLURL           string          `json:"html_url,omitempty"`
	DeferredPendingID int64           `json:"deferred_pending_id,omitempty"`
	ReplacedPendingID int64           `json:"replaced_pending_id,omitempty"`
	Comments          []ReviewComment `json:"comments,omitempty"`
	CommentsWarning   string          `json:"comments_warning,omitempty"`
}

// PublishPRReviewOptions configures PublishPendingPRReview.
type PublishPRReviewOptions struct {
	PRNum          int
	ReviewID       int64
	HeadSHA        string
	Round          int
	Mode           string
	Verdict        string // approve | comment | request-changes
	Body           string
	RepoOwner      string
	AllowedAuthors []string
}

// PublishPRReviewResult reports the submitted review details from PublishPendingPRReview.
type PublishPRReviewResult struct {
	ReviewID int64  `json:"review_id"`
	Event    string `json:"event"`
	State    string `json:"state,omitempty"`
	HTMLURL  string `json:"html_url,omitempty"`
}

func stripSubstringCompletely(s, sub string) string {
	for strings.Contains(s, sub) {
		s = strings.ReplaceAll(s, sub, "")
	}
	return s
}

func stripReviewerMarkersCompletely(s string) string {
	for reviewerMarkerRE.MatchString(s) {
		s = reviewerMarkerRE.ReplaceAllString(s, "")
	}
	return s
}

func formatReviewBodyWithMarkers(body, headSHA string, round int, verdict string) string {
	cleaned := stripSubstringCompletely(body, AgentMarker)
	cleaned = stripReviewerMarkersCompletely(cleaned)
	cleaned = strings.TrimSpace(cleaned)
	marker := FormatReviewerMarker(headSHA, round)

	var b strings.Builder
	if cleaned != "" {
		b.WriteString(cleaned)
		b.WriteString("\n\n")
	}
	b.WriteString(marker)
	if verdict == "approve" {
		b.WriteString("\n")
		b.WriteString(AgentMarker)
	}
	return b.String()
}

// SubmitPRReview enforces PR_REVIEW_MODE, PR eligibility, self-authored HTTP-422 guards,
// existing PENDING draft deduplication, commit_id anchoring, and watcher markers.
func SubmitPRReview(ctx context.Context, gh PRReviewActionClient, opts SubmitPRReviewOptions) (*SubmitPRReviewResult, error) {
	if opts.PRNum <= 0 {
		return nil, fmt.Errorf("invalid pr number: %d", opts.PRNum)
	}
	headSHA := strings.TrimSpace(opts.HeadSHA)
	if !commitSHARE.MatchString(headSHA) {
		return nil, fmt.Errorf("invalid head-sha %q (expected 7-40 hex chars)", opts.HeadSHA)
	}
	if opts.Round < 1 {
		return nil, fmt.Errorf("invalid review round: %d (must be >= 1)", opts.Round)
	}
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = DefaultReviewMode
	}
	if mode == "artifact" {
		return nil, errors.New("PR_REVIEW_MODE=artifact prohibits posting GitHub reviews")
	}
	if mode != "draft" && mode != "auto" {
		return nil, fmt.Errorf("invalid review mode %q (expected artifact, draft, or auto)", mode)
	}
	verdict := strings.ToLower(strings.TrimSpace(opts.Verdict))
	switch verdict {
	case "approve", "comment", "request-changes":
	default:
		return nil, fmt.Errorf("invalid verdict %q (expected approve, comment, or request-changes)", opts.Verdict)
	}
	if len(opts.Body) > DefaultMaxReviewPayloadBytes {
		return nil, fmt.Errorf("review body exceeds max size of %d bytes", DefaultMaxReviewPayloadBytes)
	}

	pr, err := gh.GetPullRequest(ctx, opts.PRNum)
	if err != nil {
		return nil, err
	}
	if pr.NormalizedState() != "OPEN" {
		return nil, fmt.Errorf("cannot submit review for PR #%d: state is %s", opts.PRNum, pr.NormalizedState())
	}
	if pr.Draft {
		return nil, fmt.Errorf("cannot submit review for PR #%d: PR is a draft", opts.PRNum)
	}
	if pr.HasLabel(LabelNeedsHumanReview) {
		return nil, fmt.Errorf("cannot submit review for PR #%d: labeled %s", opts.PRNum, LabelNeedsHumanReview)
	}
	if opts.RepoOwner != "" && !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, opts.RepoOwner, buildAllowedAuthorSet(opts.AllowedAuthors)) {
		return nil, fmt.Errorf("cannot submit review for PR #%d: untrusted author %q", opts.PRNum, pr.User.Login)
	}

	authLogin, err := gh.GetAuthenticatedUser(ctx)
	if err != nil {
		return nil, err
	}

	var replacedPendingID int64
	if mode == "draft" {
		reviews, err := gh.ListPullReviews(ctx, opts.PRNum)
		if err != nil {
			return nil, err
		}
		for _, r := range reviews {
			if strings.EqualFold(r.State, "PENDING") && strings.EqualFold(r.User.Login, authLogin) {
				if !opts.ReplaceDraft {
					return &SubmitPRReviewResult{
						Posted:            false,
						DeferredPendingID: r.ID,
						HTMLURL:           r.HTMLURL,
					}, nil
				}
				if err := gh.DeletePendingPullReview(ctx, opts.PRNum, r.ID); err != nil {
					return nil, fmt.Errorf("delete existing PENDING draft review #%d: %w", r.ID, err)
				}
				replacedPendingID = r.ID
				break
			}
		}
	}

	event := ""
	if mode == "auto" {
		if strings.EqualFold(authLogin, strings.TrimSpace(pr.User.Login)) {
			event = "COMMENT"
		} else {
			switch verdict {
			case "approve":
				event = "APPROVE"
			case "request-changes":
				event = "REQUEST_CHANGES"
			default:
				event = "COMMENT"
			}
		}
	}

	var sanitizedComments []PullReviewCommentInput
	if len(opts.Comments) > 0 {
		sanitizedComments = make([]PullReviewCommentInput, len(opts.Comments))
		copy(sanitizedComments, opts.Comments)
		if verdict != "approve" {
			for i := range sanitizedComments {
				sanitizedComments[i].Body = stripSubstringCompletely(sanitizedComments[i].Body, AgentMarker)
			}
		}
	}

	body := formatReviewBodyWithMarkers(opts.Body, headSHA, opts.Round, verdict)
	rv, err := gh.CreatePullReview(ctx, opts.PRNum, CreatePullReviewRequest{
		CommitID: headSHA,
		Body:     body,
		Event:    event,
		Comments: sanitizedComments,
	})
	if err != nil {
		return nil, err
	}
	postedEvent := event
	if postedEvent == "" {
		postedEvent = "PENDING"
	}
	res := &SubmitPRReviewResult{
		Posted:            true,
		ReviewID:          rv.ID,
		Event:             postedEvent,
		HTMLURL:           rv.HTMLURL,
		ReplacedPendingID: replacedPendingID,
	}
	if rv.ID > 0 && len(sanitizedComments) > 0 {
		listed, err := gh.ListReviewComments(ctx, opts.PRNum, rv.ID)
		if err != nil {
			res.CommentsWarning = err.Error()
		} else {
			res.Comments = listed
		}
	}
	return res, nil
}

// PublishPendingPRReview submits an existing PENDING draft review owned by the
// authenticated user, enforcing PR eligibility, self-authored HTTP-422 guards,
// and reviewer/agent marker polarity.
func PublishPendingPRReview(ctx context.Context, gh PRReviewActionClient, opts PublishPRReviewOptions) (*PublishPRReviewResult, error) {
	if opts.PRNum <= 0 {
		return nil, fmt.Errorf("invalid pr number: %d", opts.PRNum)
	}
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = DefaultReviewMode
	}
	if mode == "artifact" {
		return nil, errors.New("PR_REVIEW_MODE=artifact prohibits publishing GitHub reviews")
	}
	if mode != "draft" && mode != "auto" {
		return nil, fmt.Errorf("invalid review mode %q (expected artifact, draft, or auto)", opts.Mode)
	}
	verdict := strings.ToLower(strings.TrimSpace(opts.Verdict))
	switch verdict {
	case "approve", "comment", "request-changes":
	default:
		return nil, fmt.Errorf("invalid verdict %q (expected approve, comment, or request-changes)", opts.Verdict)
	}
	headSHA := strings.TrimSpace(opts.HeadSHA)
	if headSHA != "" && !commitSHARE.MatchString(headSHA) {
		return nil, fmt.Errorf("invalid head-sha %q (expected 7-40 hex chars)", opts.HeadSHA)
	}
	if len(opts.Body) > DefaultMaxReviewPayloadBytes {
		return nil, fmt.Errorf("review body exceeds max size of %d bytes", DefaultMaxReviewPayloadBytes)
	}

	pr, err := gh.GetPullRequest(ctx, opts.PRNum)
	if err != nil {
		return nil, err
	}
	if pr.NormalizedState() != "OPEN" {
		return nil, fmt.Errorf("cannot publish review for PR #%d: state is %s", opts.PRNum, pr.NormalizedState())
	}
	if pr.Draft {
		return nil, fmt.Errorf("cannot publish review for PR #%d: PR is a draft", opts.PRNum)
	}
	if pr.HasLabel(LabelNeedsHumanReview) {
		return nil, fmt.Errorf("cannot publish review for PR #%d: labeled %s", opts.PRNum, LabelNeedsHumanReview)
	}
	if opts.RepoOwner != "" && !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, opts.RepoOwner, buildAllowedAuthorSet(opts.AllowedAuthors)) {
		return nil, fmt.Errorf("cannot publish review for PR #%d: untrusted author %q", opts.PRNum, pr.User.Login)
	}

	authLogin, err := gh.GetAuthenticatedUser(ctx)
	if err != nil {
		return nil, err
	}
	reviews, err := gh.ListPullReviews(ctx, opts.PRNum)
	if err != nil {
		return nil, err
	}

	var pending *Review
	for i := range reviews {
		r := &reviews[i]
		if opts.ReviewID > 0 {
			if r.ID != opts.ReviewID {
				continue
			}
			if !strings.EqualFold(r.State, "PENDING") {
				return nil, fmt.Errorf("review #%d on PR #%d is %s, not PENDING", r.ID, opts.PRNum, r.State)
			}
			if !strings.EqualFold(r.User.Login, authLogin) {
				return nil, fmt.Errorf("review #%d on PR #%d is owned by %q, not %q", r.ID, opts.PRNum, r.User.Login, authLogin)
			}
			pending = r
			break
		}
		if strings.EqualFold(r.State, "PENDING") && strings.EqualFold(r.User.Login, authLogin) {
			pending = r
			break
		}
	}
	if pending == nil {
		if opts.ReviewID > 0 {
			return nil, fmt.Errorf("PENDING draft review #%d not found on PR #%d", opts.ReviewID, opts.PRNum)
		}
		return nil, fmt.Errorf("no PENDING draft review owned by %q found on PR #%d", authLogin, opts.PRNum)
	}

	markers := ParseReviewerMarkers(pending.Body)
	round := opts.Round
	if headSHA == "" && len(markers) > 0 {
		headSHA = markers[len(markers)-1].HeadSHA
	}
	if round <= 0 && len(markers) > 0 {
		round = markers[len(markers)-1].Round
	}
	if headSHA == "" {
		headSHA = strings.TrimSpace(pr.Head.SHA)
	}
	if round <= 0 {
		round = 1
	}

	rawBody := opts.Body
	if strings.TrimSpace(rawBody) == "" {
		rawBody = pending.Body
	}
	body := formatReviewBodyWithMarkers(rawBody, headSHA, round, verdict)

	var event string
	if strings.EqualFold(authLogin, strings.TrimSpace(pr.User.Login)) {
		event = "COMMENT"
	} else {
		switch verdict {
		case "approve":
			event = "APPROVE"
		case "request-changes":
			event = "REQUEST_CHANGES"
		default:
			event = "COMMENT"
		}
	}

	submitted, err := gh.SubmitPendingPullReview(ctx, opts.PRNum, pending.ID, SubmitPullReviewEventRequest{
		Body:  body,
		Event: event,
	})
	if err != nil {
		return nil, err
	}
	reviewID := submitted.ID
	if reviewID == 0 {
		reviewID = pending.ID
	}
	htmlURL := submitted.HTMLURL
	if htmlURL == "" {
		htmlURL = pending.HTMLURL
	}
	return &PublishPRReviewResult{
		ReviewID: reviewID,
		Event:    event,
		State:    submitted.State,
		HTMLURL:  htmlURL,
	}, nil
}
