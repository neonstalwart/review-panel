package ctl

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func (s *prReviewGateState) isReviewerBotComment(prAuthor string, c Comment) bool {
	if len(ParseReviewerMarkers(s.reviewerMarkerPrefix, c.Body)) > 0 {
		return true
	}
	if reviewerStallMarkerRegexForPrefix(s.reviewerMarkerPrefix).MatchString(c.Body) {
		return true
	}
	if s.reviewerLogin != "" &&
		strings.EqualFold(strings.TrimSpace(c.User.Login), s.reviewerLogin) &&
		!strings.EqualFold(s.reviewerLogin, strings.TrimSpace(prAuthor)) {
		return true
	}
	return false
}

func (s *prReviewGateState) findLatestWaitingReview(reviews []Review, headSHA string) *Review {
	var latest *Review
	var latestTime time.Time
	hasLatestTime := false
	for i := range reviews {
		r := &reviews[i]
		if !isTrustedRepoActor(r.User.Login, r.AuthorAssociation, s.opts.RepoOwner, s.allowedAuthors) {
			continue
		}
		matchedHead := false
		for _, m := range ParseReviewerMarkers(s.reviewerMarkerPrefix, r.Body) {
			if strings.EqualFold(m.HeadSHA, headSHA) {
				matchedHead = true
				break
			}
		}
		if !matchedHead {
			continue
		}
		rt, hasRT := parseRFC3339Optional(r.SubmittedAt)
		if latest == nil {
			latest = r
			latestTime = rt
			hasLatestTime = hasRT
			continue
		}
		if hasRT && hasLatestTime {
			if rt.After(latestTime) || (rt.Equal(latestTime) && r.ID > latest.ID) {
				latest = r
				latestTime = rt
			}
		} else if r.ID > latest.ID {
			latest = r
			latestTime = rt
			hasLatestTime = hasRT
		}
	}
	if latest == nil {
		return nil
	}
	state := strings.ToUpper(strings.TrimSpace(latest.State))
	if state != "COMMENTED" && state != "CHANGES_REQUESTED" {
		return nil
	}
	// Self-authored APPROVE reviews downgrade to COMMENTED on the wire while
	// preserving agentMarker in the body; do not treat them as waiting reviews.
	if state == "COMMENTED" && strings.Contains(latest.Body, s.agentMarker) {
		return nil
	}
	return latest
}

func parseRFC3339Optional(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func (s *prReviewGateState) findCommentReplyWake(ctx context.Context, pr PullRequestInfo, headSHA string, entry *ReviewEntry) (*SelectedPR, error) {
	if entry == nil || !entry.IsCompleted() || !strings.EqualFold(strings.TrimSpace(entry.HeadSHA), headSHA) {
		return nil, nil
	}
	existingConvID := entry.LatestConversationID()
	if existingConvID == "" || validateConversationID(existingConvID) != nil {
		return nil, nil
	}

	// Check conversation liveness/lifecycle state before issuing paginated
	// GitHub REST calls so running, archived, clarify, clean, done, and missing
	// conversations short-circuit without consuming API quota.
	existingConvID, ok := s.inspectReviewerConversation(ctx, pr.Number, existingConvID, false, true, " comment-reply wake")
	if !ok || existingConvID == "" {
		return nil, nil
	}

	comments, err := s.gh.ListIssueComments(ctx, pr.Number)
	if err != nil {
		if s.handleError(pr.Number, "list issue comments", err) {
			return nil, fmt.Errorf("list issue comments for PR #%d: %w", pr.Number, err)
		}
		return nil, nil
	}
	var candidates []Comment
	for _, c := range comments {
		if c.ID <= entry.LastCommentID {
			continue
		}
		if !isTrustedRepoActor(c.User.Login, c.AuthorAssociation, s.opts.RepoOwner, s.allowedAuthors) {
			continue
		}
		if s.isReviewerBotComment(pr.User.Login, c) {
			continue
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	reviews, err := s.gh.ListPullReviews(ctx, pr.Number)
	if err != nil {
		if s.handleError(pr.Number, "list reviews", err) {
			return nil, fmt.Errorf("list reviews for PR #%d: %w", pr.Number, err)
		}
		return nil, nil
	}
	latestReview := s.findLatestWaitingReview(reviews, headSHA)
	if latestReview == nil {
		return nil, nil
	}

	cutoffTime, hasCutoff := parseRFC3339Optional(latestReview.SubmittedAt)
	if !hasCutoff {
		cutoffTime, hasCutoff = parseRFC3339Optional(entry.CompletedAt)
	}
	// Fail closed when neither timestamp parses as RFC3339 so pre-review
	// comments with ID > LastCommentID cannot trigger spurious wakeups.
	if !hasCutoff {
		return nil, nil
	}

	var latestReply *Comment
	replyCount := 0
	for i := range candidates {
		c := &candidates[i]
		ct, hasCT := parseRFC3339Optional(c.CreatedAt)
		if !hasCT || !ct.After(cutoffTime) {
			continue
		}
		replyCount++
		if latestReply == nil || c.ID > latestReply.ID {
			latestReply = c
		}
	}
	if latestReply == nil {
		return nil, nil
	}

	round := entry.Round
	if round < 1 {
		round = 1
	}
	return &SelectedPR{
		Number:                 pr.Number,
		FormattedTitle:         FormatIssueTitle(pr.Title),
		HTMLURL:                pr.HTMLURL,
		HeadSHA:                headSHA,
		Author:                 pr.User.Login,
		Round:                  round,
		MaxRounds:              s.maxRounds,
		Mode:                   s.mode,
		ExistingConversationID: existingConvID,
		WakeReason:             ReviewWakeCommentReply,
		ReplyCommentID:         latestReply.ID,
		ReplyCommentAt:         latestReply.CreatedAt,
		ReplyCommentAuthor:     latestReply.User.Login,
		ReplyCommentCount:      replyCount,
	}, nil
}
