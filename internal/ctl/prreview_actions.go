package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// DefaultMaxReviewPayloadBytes caps review body and inline comments file reads.
const DefaultMaxReviewPayloadBytes = 256 * 1024

// maxStallReasonBytes caps the sanitized rationale embedded in stall PR comments.
const maxStallReasonBytes = 1500

// DefaultMergeMethod is the default GitHub merge method used by MergePR.
const DefaultMergeMethod = "squash"

// PRMergeClient is the GitHub subset required by pr-review-merge.
type PRMergeClient interface {
	GetPullRequest(ctx context.Context, prNum int) (*PullRequestInfo, error)
	GetAuthenticatedUser(ctx context.Context) (string, error)
	ListPullReviews(ctx context.Context, prNum int) ([]Review, error)
	InspectCommitChecks(ctx context.Context, sha string) (*CommitCheckSummary, error)
	ListPullFiles(ctx context.Context, prNum int) ([]PullRequestFile, error)
	MergePullRequest(ctx context.Context, prNum int, req MergePullRequestRequest) (*MergePullRequestResponse, error)
	DeleteBranch(ctx context.Context, branch string) error
	RemoveLabel(ctx context.Context, issueNum int, label string) error
}

// PRReviewStallClient is the GitHub subset required when escalating a stalled or oscillating review.
type PRReviewStallClient interface {
	GetPullRequest(ctx context.Context, prNum int) (*PullRequestInfo, error)
	AddLabels(ctx context.Context, issueNum int, labels []string) error
	ListIssueComments(ctx context.Context, prNum int) ([]Comment, error)
	CreateIssueComment(ctx context.Context, issueNum int, body string) (*Comment, error)
}

// EscalateStalledPRReviewOptions configures EscalateStalledPRReview.
type EscalateStalledPRReviewOptions struct {
	PRNum                 int
	HeadSHA               string
	Round                 int
	Progress              string
	ProgressReason        string
	RepoOwner             string
	AllowedAuthors        []string
	AgentMarker           string
	ReviewerMarkerPrefix  string
	LabelNeedsHumanReview string
}

// EscalateStalledPRReviewResult reports non-fatal outcomes of applying the label and posting the stall comment.
type EscalateStalledPRReviewResult struct {
	LabelApplied   bool
	LabelWarning   string
	CommentPosted  bool
	CommentSkipped bool
	CommentWarning string
}

func reviewerStallMarkerRegexForPrefix(prefix string) *regexp.Regexp {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = DefaultReviewerMarkerPrefix
	}
	return regexp.MustCompile(`<!--\s*` + regexp.QuoteMeta(p) + `-stall\s+head=([A-Za-z0-9._-]+)\s*-->`)
}

// FormatReviewerStallMarker emits a stall comment deduplication marker using prefix (or DefaultReviewerMarkerPrefix).
func FormatReviewerStallMarker(prefix, headSHA string) string {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = DefaultReviewerMarkerPrefix
	}
	return fmt.Sprintf("<!-- %s-stall head=%s -->", p, strings.TrimSpace(headSHA))
}

// HasReviewerStallMarker reports whether body contains a stall dedupe marker matching headSHA.
func HasReviewerStallMarker(prefix, body, headSHA string) bool {
	sha := strings.TrimSpace(headSHA)
	if sha == "" {
		return false
	}
	re := reviewerStallMarkerRegexForPrefix(prefix)
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		if strings.EqualFold(m[1], sha) {
			return true
		}
	}
	return false
}

func stripReviewerStallMarkersCompletely(prefix, s string) string {
	re := reviewerStallMarkerRegexForPrefix(prefix)
	for re.MatchString(s) {
		s = re.ReplaceAllString(s, "")
	}
	return s
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	if maxBytes <= 3 {
		return s[:maxBytes]
	}
	cut := maxBytes - 3
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "..."
}

// EscalateStalledPRReview applies the configured needs_human_review label and posts
// a deduplicated PR comment explaining why automated review paused. Failures are
// recorded as non-fatal warnings in the returned result so local state registration
// still succeeds.
func EscalateStalledPRReview(ctx context.Context, gh PRReviewStallClient, opts EscalateStalledPRReviewOptions) EscalateStalledPRReviewResult {
	var res EscalateStalledPRReviewResult
	progress, reason, err := NormalizeReviewProgress(opts.Progress, opts.ProgressReason)
	if err != nil || !IsReviewStalled(progress) || opts.PRNum <= 0 {
		return res
	}
	headSHA := strings.TrimSpace(opts.HeadSHA)
	if !commitSHARE.MatchString(headSHA) {
		res.CommentWarning = fmt.Sprintf("invalid head-sha %q for stall escalation", opts.HeadSHA)
		return res
	}
	label := strings.TrimSpace(opts.LabelNeedsHumanReview)
	if label == "" {
		label = DefaultLabelNeedsHumanReview
	}
	agentMarker, reviewerPrefix := resolveActionMarkers(opts.AgentMarker, opts.ReviewerMarkerPrefix)

	pr, err := gh.GetPullRequest(ctx, opts.PRNum)
	if err != nil {
		res.LabelWarning = fmt.Sprintf("get PR #%d for stall escalation: %v", opts.PRNum, err)
		return res
	}
	if pr.NormalizedState() != "OPEN" {
		res.LabelWarning = fmt.Sprintf("skipping stall escalation for PR #%d: state is %s", opts.PRNum, pr.NormalizedState())
		return res
	}
	if pr.Draft {
		res.LabelWarning = fmt.Sprintf("skipping stall escalation for PR #%d: PR is a draft", opts.PRNum)
		return res
	}
	allowedSet := buildAllowedAuthorSet(opts.AllowedAuthors)
	if opts.RepoOwner != "" && !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, opts.RepoOwner, allowedSet) {
		res.LabelWarning = fmt.Sprintf("skipping stall escalation for PR #%d: untrusted author %q", opts.PRNum, pr.User.Login)
		return res
	}

	if err := gh.AddLabels(ctx, opts.PRNum, []string{label}); err != nil {
		res.LabelWarning = fmt.Sprintf("add %s label: %v", label, err)
	} else {
		res.LabelApplied = true
	}

	comments, err := gh.ListIssueComments(ctx, opts.PRNum)
	if err != nil {
		res.CommentWarning = fmt.Sprintf("list issue comments: %v", err)
		return res
	}
	for _, c := range comments {
		if opts.RepoOwner != "" && !isTrustedRepoActor(c.User.Login, c.AuthorAssociation, opts.RepoOwner, allowedSet) {
			continue
		}
		if HasReviewerStallMarker(reviewerPrefix, c.Body, headSHA) {
			res.CommentSkipped = true
			return res
		}
	}

	shortSHA := headSHA
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}
	cleanReason := stripSubstringCompletely(reason, agentMarker)
	cleanReason = stripReviewerMarkersCompletely(reviewerPrefix, cleanReason)
	cleanReason = stripReviewerStallMarkersCompletely(reviewerPrefix, cleanReason)
	cleanReason = truncateUTF8(strings.TrimSpace(cleanReason), maxStallReasonBytes)
	stallMarker := FormatReviewerStallMarker(reviewerPrefix, headSHA)
	body := fmt.Sprintf(
		"Automated PR review paused (`%s` at round %d, `%s`): %s\n\nRemove the `%s` label once ready to resume automated reviews.\n\n%s\n%s",
		progress, opts.Round, shortSHA, cleanReason, label, stallMarker, agentMarker,
	)
	if _, err := gh.CreateIssueComment(ctx, opts.PRNum, body); err != nil {
		res.CommentWarning = fmt.Sprintf("create issue comment: %v", err)
		return res
	}
	res.CommentPosted = true
	return res
}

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
		// Validate the ancestor directory for dot-prefixed project state dirs
		// (e.g. .autoworker, .review-panel, .example-app) and review-scratch roots
		// without rejecting system parents (e.g. /var) or brain/<conv>/scratch.
		if parent := filepath.Dir(absRoot); strings.HasPrefix(filepath.Base(parent), ".") || filepath.Base(absRoot) == "review-scratch" {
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

func validateReviewSubmission(rawMode, rawVerdict, body string, allowArtifactInteractive bool) (string, string, error) {
	mode := strings.ToLower(strings.TrimSpace(rawMode))
	if mode == "" {
		mode = DefaultReviewMode
	}
	if mode == "artifact" && !allowArtifactInteractive {
		return "", "", errors.New("PR_REVIEW_MODE=artifact prohibits posting GitHub reviews")
	}
	if mode != "artifact" && mode != "draft" && mode != "auto" {
		return "", "", fmt.Errorf("invalid review mode %q (expected artifact, draft, or auto)", rawMode)
	}
	verdict := strings.ToLower(strings.TrimSpace(rawVerdict))
	switch verdict {
	case "approve", "comment", "request-changes":
	default:
		return "", "", fmt.Errorf("invalid verdict %q (expected approve, comment, or request-changes)", rawVerdict)
	}
	if len(body) > DefaultMaxReviewPayloadBytes {
		return "", "", fmt.Errorf("review body exceeds max size of %d bytes", DefaultMaxReviewPayloadBytes)
	}
	return mode, verdict, nil
}

func fetchEligiblePR(ctx context.Context, gh PRReviewActionClient, prNum int, repoOwner string, allowedAuthors []string, needsHumanLabel, action string) (*PullRequestInfo, error) {
	if prNum <= 0 {
		return nil, fmt.Errorf("invalid pr number: %d", prNum)
	}
	pr, err := gh.GetPullRequest(ctx, prNum)
	if err != nil {
		return nil, err
	}
	if pr.NormalizedState() != "OPEN" {
		return nil, fmt.Errorf("cannot %s PR #%d: state is %s", action, prNum, pr.NormalizedState())
	}
	if pr.Draft {
		return nil, fmt.Errorf("cannot %s PR #%d: PR is a draft", action, prNum)
	}
	label := strings.TrimSpace(needsHumanLabel)
	if label == "" {
		label = DefaultLabelNeedsHumanReview
	}
	if pr.HasLabel(label) {
		return nil, fmt.Errorf("cannot %s PR #%d: labeled %s", action, prNum, label)
	}
	if repoOwner != "" && !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, repoOwner, buildAllowedAuthorSet(allowedAuthors)) {
		return nil, fmt.Errorf("cannot %s PR #%d: untrusted author %q", action, prNum, pr.User.Login)
	}
	return pr, nil
}

func resolveReviewActor(ctx context.Context, gh PRReviewActionClient, actorLogin string) (string, error) {
	if auth := strings.TrimSpace(actorLogin); auth != "" {
		return auth, nil
	}
	return gh.GetAuthenticatedUser(ctx)
}

func resolveReviewEvent(authLogin, prAuthor, verdict string) string {
	if strings.EqualFold(authLogin, strings.TrimSpace(prAuthor)) {
		return "COMMENT"
	}
	switch verdict {
	case "approve":
		return "APPROVE"
	case "request-changes":
		return "REQUEST_CHANGES"
	default:
		return "COMMENT"
	}
}

// ClaimPRReview verifies prNum is open, non-draft, trusted (when repoOwner is set),
// and unclaimed, then adds labels.ReviewInProgress.
func ClaimPRReview(ctx context.Context, gh PRReviewActionClient, prNum int, repoOwner string, allowedAuthors []string, labels LabelsConfig) error {
	lbls := labels.WithDefaults()
	pr, err := fetchEligiblePR(ctx, gh, prNum, repoOwner, allowedAuthors, lbls.NeedsHumanReview, "claim")
	if err != nil {
		return err
	}
	if pr.HasLabel(lbls.ReviewInProgress) {
		return fmt.Errorf("cannot claim PR #%d: already labeled %s", prNum, lbls.ReviewInProgress)
	}
	return gh.AddLabels(ctx, prNum, []string{lbls.ReviewInProgress})
}

// ReleasePRReview removes labels.ReviewInProgress from prNum (idempotent if already absent).
func ReleasePRReview(ctx context.Context, gh PRReviewActionClient, prNum int, labels LabelsConfig) error {
	if prNum <= 0 {
		return fmt.Errorf("invalid pr number: %d", prNum)
	}
	lbls := labels.WithDefaults()
	return gh.RemoveLabel(ctx, prNum, lbls.ReviewInProgress)
}

// SubmitPRReviewOptions configures SubmitPRReview.
type SubmitPRReviewOptions struct {
	PRNum                 int
	HeadSHA               string
	Round                 int
	Mode                  string
	Verdict               string // approve | comment | request-changes
	Body                  string
	Comments              []PullReviewCommentInput
	ReplaceDraft          bool
	ConfirmInteractive    bool
	RepoOwner             string
	AllowedAuthors        []string
	ActorLogin            string
	AgentMarker           string
	ReviewerMarkerPrefix  string
	LabelNeedsHumanReview string
}

// SubmitPRReviewResult reports whether a review was created or deferred by an existing PENDING draft.
type SubmitPRReviewResult struct {
	Posted             bool            `json:"posted"`
	ReviewID           int64           `json:"review_id,omitempty"`
	Event              string          `json:"event,omitempty"`
	HTMLURL            string          `json:"html_url,omitempty"`
	DeferredPendingID  int64           `json:"deferred_pending_id,omitempty"`
	ReplacedPendingID  int64           `json:"replaced_pending_id,omitempty"`
	Comments           []ReviewComment `json:"comments,omitempty"`
	CommentsWarning    string          `json:"comments_warning,omitempty"`
	DeprecationWarning string          `json:"deprecation_warning,omitempty"`
}

// PublishPRReviewOptions configures PublishPendingPRReview.
type PublishPRReviewOptions struct {
	PRNum                 int
	ReviewID              int64
	HeadSHA               string
	Round                 int
	Mode                  string
	Verdict               string // approve | comment | request-changes
	Body                  string
	RepoOwner             string
	AllowedAuthors        []string
	ActorLogin            string
	AgentMarker           string
	ReviewerMarkerPrefix  string
	LabelNeedsHumanReview string
}

// PublishPRReviewResult reports the submitted review details from PublishPendingPRReview.
type PublishPRReviewResult struct {
	ReviewID           int64  `json:"review_id"`
	Event              string `json:"event"`
	State              string `json:"state,omitempty"`
	HTMLURL            string `json:"html_url,omitempty"`
	DeprecationWarning string `json:"deprecation_warning,omitempty"`
}

func stripSubstringCompletely(s, sub string) string {
	for strings.Contains(s, sub) {
		s = strings.ReplaceAll(s, sub, "")
	}
	return s
}

func stripReviewerMarkersCompletely(prefix, s string) string {
	re := reviewerMarkerRegexForPrefix(prefix)
	for re.MatchString(s) {
		s = re.ReplaceAllString(s, "")
	}
	return s
}

func resolveActionMarkers(agentMarker, reviewerPrefix string) (string, string) {
	am := strings.TrimSpace(agentMarker)
	if am == "" {
		am = DefaultAgentMarker
	}
	rp := strings.TrimSpace(reviewerPrefix)
	if rp == "" {
		rp = DefaultReviewerMarkerPrefix
	}
	return am, rp
}

func formatReviewBodyWithMarkers(body, headSHA string, round int, verdict, agentMarker, reviewerPrefix string) string {
	am, rp := resolveActionMarkers(agentMarker, reviewerPrefix)
	cleaned := stripSubstringCompletely(body, am)
	cleaned = stripReviewerMarkersCompletely(rp, cleaned)
	cleaned = strings.TrimSpace(cleaned)
	marker := FormatReviewerMarker(rp, headSHA, round)

	var b strings.Builder
	if cleaned != "" {
		b.WriteString(cleaned)
		b.WriteString("\n\n")
	}
	b.WriteString(marker)
	if verdict == "approve" {
		b.WriteString("\n")
		b.WriteString(am)
	}
	return b.String()
}

// SubmitPRReview enforces PR_REVIEW_MODE, PR eligibility, self-authored HTTP-422 guards,
// existing PENDING draft deduplication, commit_id anchoring, and watcher markers.
func SubmitPRReview(ctx context.Context, gh PRReviewActionClient, opts SubmitPRReviewOptions) (*SubmitPRReviewResult, error) {
	headSHA := strings.TrimSpace(opts.HeadSHA)
	if !commitSHARE.MatchString(headSHA) {
		return nil, fmt.Errorf("invalid head-sha %q (expected 7-40 hex chars)", opts.HeadSHA)
	}
	if opts.Round < 1 {
		return nil, fmt.Errorf("invalid review round: %d (must be >= 1)", opts.Round)
	}
	mode, verdict, err := validateReviewSubmission(opts.Mode, opts.Verdict, opts.Body, opts.ConfirmInteractive)
	if err != nil {
		return nil, err
	}
	if verdict == "approve" && len(opts.Comments) > 0 {
		return nil, errors.New(`cannot combine verdict "approve" with inline comments; use "comment" or "request-changes"`)
	}

	pr, err := fetchEligiblePR(ctx, gh, opts.PRNum, opts.RepoOwner, opts.AllowedAuthors, opts.LabelNeedsHumanReview, "submit review for")
	if err != nil {
		return nil, err
	}
	authLogin, err := resolveReviewActor(ctx, gh, opts.ActorLogin)
	if err != nil {
		return nil, err
	}

	deprecationWarn := ReviewModeDeprecationWarning(mode)
	var replacedPendingID int64
	if mode == "draft" && !opts.ConfirmInteractive {
		reviews, err := gh.ListPullReviews(ctx, opts.PRNum)
		if err != nil {
			return nil, err
		}
		for _, r := range reviews {
			if strings.EqualFold(r.State, "PENDING") && strings.EqualFold(r.User.Login, authLogin) {
				if !opts.ReplaceDraft {
					return &SubmitPRReviewResult{
						Posted:             false,
						DeferredPendingID:  r.ID,
						HTMLURL:            r.HTMLURL,
						DeprecationWarning: deprecationWarn,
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
	if mode == "auto" || opts.ConfirmInteractive {
		event = resolveReviewEvent(authLogin, pr.User.Login, verdict)
	}

	agentMarker, reviewerPrefix := resolveActionMarkers(opts.AgentMarker, opts.ReviewerMarkerPrefix)
	var sanitizedComments []PullReviewCommentInput
	if len(opts.Comments) > 0 {
		sanitizedComments = make([]PullReviewCommentInput, len(opts.Comments))
		copy(sanitizedComments, opts.Comments)
		if verdict != "approve" {
			for i := range sanitizedComments {
				sanitizedComments[i].Body = stripSubstringCompletely(sanitizedComments[i].Body, agentMarker)
			}
		}
	}

	body := formatReviewBodyWithMarkers(opts.Body, headSHA, opts.Round, verdict, agentMarker, reviewerPrefix)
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
		Posted:             true,
		ReviewID:           rv.ID,
		Event:              postedEvent,
		HTMLURL:            rv.HTMLURL,
		ReplacedPendingID:  replacedPendingID,
		DeprecationWarning: deprecationWarn,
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
	_, verdict, err := validateReviewSubmission(opts.Mode, opts.Verdict, opts.Body, false)
	if err != nil {
		return nil, err
	}
	headSHA := strings.TrimSpace(opts.HeadSHA)
	if headSHA != "" && !commitSHARE.MatchString(headSHA) {
		return nil, fmt.Errorf("invalid head-sha %q (expected 7-40 hex chars)", opts.HeadSHA)
	}

	pr, err := fetchEligiblePR(ctx, gh, opts.PRNum, opts.RepoOwner, opts.AllowedAuthors, opts.LabelNeedsHumanReview, "publish review for")
	if err != nil {
		return nil, err
	}
	authLogin, err := resolveReviewActor(ctx, gh, opts.ActorLogin)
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
	if verdict == "approve" {
		comments, err := gh.ListReviewComments(ctx, opts.PRNum, pending.ID)
		if err != nil {
			return nil, fmt.Errorf("check inline comments on PENDING draft review #%d before approving: %w", pending.ID, err)
		}
		if len(comments) > 0 {
			return nil, fmt.Errorf(`cannot publish PENDING draft review #%d as "approve" with %d inline comment(s); use "comment" or "request-changes"`, pending.ID, len(comments))
		}
	}

	agentMarker, reviewerPrefix := resolveActionMarkers(opts.AgentMarker, opts.ReviewerMarkerPrefix)
	markers := ParseReviewerMarkers(reviewerPrefix, pending.Body)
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
	body := formatReviewBodyWithMarkers(rawBody, headSHA, round, verdict, agentMarker, reviewerPrefix)

	event := resolveReviewEvent(authLogin, pr.User.Login, verdict)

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
		ReviewID:           reviewID,
		Event:              event,
		State:              submitted.State,
		HTMLURL:            htmlURL,
		DeprecationWarning: PublishPendingDeprecationWarning,
	}, nil
}

// MergePROptions configures MergePR.
type MergePROptions struct {
	PRNum                 int
	HeadSHA               string
	Method                string
	CommitTitle           string
	CommitMessage         string
	DeleteBranch          bool
	AllowPending          bool
	RepoOwner             string
	AllowedAuthors        []string
	ActorLogin            string
	LabelReviewInProgress string
}

// MergePRResult reports the outcome of MergePR and any post-merge deploy commands.
type MergePRResult struct {
	Merged              bool     `json:"merged"`
	PRNum               int      `json:"pr_num"`
	MergeSHA            string   `json:"merge_sha,omitempty"`
	Method              string   `json:"method"`
	Message             string   `json:"message,omitempty"`
	HTMLURL             string   `json:"html_url,omitempty"`
	BranchDeleted       bool     `json:"branch_deleted"`
	DeletedBranch       string   `json:"deleted_branch,omitempty"`
	BranchDeleteWarning string   `json:"branch_delete_warning,omitempty"`
	DeployCommands      []string `json:"deploy_commands,omitempty"`
	DeployCheckWarning  string   `json:"deploy_check_warning,omitempty"`
}

// DetectDeployCommandsForPaths returns deterministic post-merge deploy commands implied by changed repo-relative paths.
func DetectDeployCommandsForPaths(paths []string) []string {
	needInstallPlugin := false
	needInstallAutomation := false
	for _, p := range paths {
		norm := strings.TrimPrefix(path.Clean(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")), "./")
		if norm == "plugin.json" || norm == "install.sh" || norm == "embed.go" ||
			strings.HasPrefix(norm, "skills/") || strings.HasPrefix(norm, "shared/") ||
			strings.HasPrefix(norm, "cmd/review-panel-ctl/") || strings.HasPrefix(norm, "internal/ctl/") {
			needInstallPlugin = true
		}
		if norm == "scripts/install_automation.sh" || norm == "embed.go" || norm == "shared/issue-worker.md" ||
			norm == ".review-panel-ctl.json" || norm == ".autoworker.json" ||
			strings.HasPrefix(norm, "cmd/review-panel-ctl/") || strings.HasPrefix(norm, "internal/ctl/") ||
			strings.HasPrefix(norm, "scripts/automations/") {
			needInstallAutomation = true
		}
	}
	var cmds []string
	if needInstallPlugin {
		cmds = append(cmds, DeployCmdInstallPlugin)
	}
	if needInstallAutomation {
		cmds = append(cmds, DeployCmdInstallAutomation)
	}
	return cmds
}

// DetectDeployCommands returns deterministic post-merge deploy commands implied by changed PR files.
func DetectDeployCommands(files []PullRequestFile) []string {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Filename
	}
	return DetectDeployCommandsForPaths(paths)
}

// MergePR enforces PR eligibility, exact reviewed head SHA matching, conflict-free state,
// absence of unpublished owned PENDING draft reviews, and check status guards before merging.
// Note: DefaultLabelNeedsHumanReview is intentionally permitted since human-requested merge resolves it.
func MergePR(ctx context.Context, gh PRMergeClient, opts MergePROptions) (*MergePRResult, error) {
	if opts.PRNum <= 0 {
		return nil, fmt.Errorf("invalid pr number: %d", opts.PRNum)
	}
	headSHA := strings.TrimSpace(opts.HeadSHA)
	if !commitSHARE.MatchString(headSHA) {
		return nil, fmt.Errorf("invalid head-sha %q (expected 7-40 hex chars)", opts.HeadSHA)
	}
	method := strings.ToLower(strings.TrimSpace(opts.Method))
	if method == "" {
		method = DefaultMergeMethod
	}
	switch method {
	case "squash", "merge", "rebase":
	default:
		return nil, fmt.Errorf("invalid merge method %q (expected squash, merge, or rebase)", opts.Method)
	}

	pr, err := gh.GetPullRequest(ctx, opts.PRNum)
	if err != nil {
		return nil, err
	}
	if pr.NormalizedState() != "OPEN" {
		return nil, fmt.Errorf("cannot merge PR #%d: state is %s", opts.PRNum, pr.NormalizedState())
	}
	if pr.Draft {
		return nil, fmt.Errorf("cannot merge PR #%d: PR is a draft", opts.PRNum)
	}
	if opts.RepoOwner != "" && !isTrustedRepoActor(pr.User.Login, pr.AuthorAssociation, opts.RepoOwner, buildAllowedAuthorSet(opts.AllowedAuthors)) {
		return nil, fmt.Errorf("cannot merge PR #%d: untrusted author %q", opts.PRNum, pr.User.Login)
	}
	prHeadSHA := strings.TrimSpace(pr.Head.SHA)
	if !strings.EqualFold(prHeadSHA, headSHA) {
		return nil, fmt.Errorf("cannot merge PR #%d: head SHA changed (expected %s, current %s)", opts.PRNum, headSHA, prHeadSHA)
	}
	if pr.HasMergeConflicts() {
		return nil, fmt.Errorf("cannot merge PR #%d: branch has merge conflicts (mergeable_state=%q)", opts.PRNum, pr.MergeableState)
	}

	authLogin := strings.TrimSpace(opts.ActorLogin)
	if authLogin == "" {
		authLogin, err = gh.GetAuthenticatedUser(ctx)
		if err != nil {
			return nil, err
		}
	}
	reviews, err := gh.ListPullReviews(ctx, opts.PRNum)
	if err != nil {
		return nil, err
	}
	for _, r := range reviews {
		if strings.EqualFold(r.State, "PENDING") && strings.EqualFold(r.User.Login, authLogin) {
			return nil, fmt.Errorf("cannot merge PR #%d: unpublished PENDING draft review #%d exists (publish or delete it first)", opts.PRNum, r.ID)
		}
	}

	checks, err := gh.InspectCommitChecks(ctx, prHeadSHA)
	if err != nil {
		return nil, err
	}
	if len(checks.Failed) > 0 {
		return nil, fmt.Errorf("cannot merge PR #%d: failing checks: %s", opts.PRNum, strings.Join(checks.Failed, ", "))
	}
	if !opts.AllowPending && len(checks.Pending) > 0 {
		return nil, fmt.Errorf("cannot merge PR #%d: pending checks: %s (pass --allow-pending to override)", opts.PRNum, strings.Join(checks.Pending, ", "))
	}

	var deployCommands []string
	var deployWarning string
	files, err := gh.ListPullFiles(ctx, opts.PRNum)
	if err != nil {
		deployWarning = err.Error()
	} else {
		deployCommands = DetectDeployCommands(files)
	}

	resp, err := gh.MergePullRequest(ctx, opts.PRNum, MergePullRequestRequest{
		SHA:           prHeadSHA,
		MergeMethod:   method,
		CommitTitle:   strings.TrimSpace(opts.CommitTitle),
		CommitMessage: strings.TrimSpace(opts.CommitMessage),
	})
	if err != nil {
		return nil, err
	}
	if !resp.Merged {
		return nil, fmt.Errorf("cannot merge PR #%d: %s", opts.PRNum, strings.TrimSpace(resp.Message))
	}

	res := &MergePRResult{
		Merged:             true,
		PRNum:              opts.PRNum,
		MergeSHA:           resp.SHA,
		Method:             method,
		Message:            resp.Message,
		HTMLURL:            pr.HTMLURL,
		DeployCommands:     deployCommands,
		DeployCheckWarning: deployWarning,
	}

	if opts.DeleteBranch {
		headRef := strings.TrimSpace(pr.Head.Ref)
		baseRef := strings.TrimSpace(pr.Base.Ref)
		sameRepo := pr.Head.Repo != nil && pr.Base.Repo != nil &&
			strings.TrimSpace(pr.Head.Repo.FullName) != "" &&
			strings.EqualFold(strings.TrimSpace(pr.Head.Repo.FullName), strings.TrimSpace(pr.Base.Repo.FullName))
		if headRef != "" && sameRepo && !strings.EqualFold(headRef, baseRef) &&
			!strings.EqualFold(headRef, "main") && !strings.EqualFold(headRef, "master") {
			if err := gh.DeleteBranch(ctx, headRef); err != nil {
				res.BranchDeleteWarning = err.Error()
			} else {
				res.BranchDeleted = true
				res.DeletedBranch = headRef
			}
		}
	}

	inProgressLabel := strings.TrimSpace(opts.LabelReviewInProgress)
	if inProgressLabel == "" {
		inProgressLabel = DefaultLabelReviewInProgress
	}
	if pr.HasLabel(inProgressLabel) {
		_ = gh.RemoveLabel(ctx, opts.PRNum, inProgressLabel)
	}
	return res, nil
}
