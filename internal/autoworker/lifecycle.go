package autoworker

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const (
	TagReviewPanel       = "review-panel"
	TagReviewPanelManual = "review-panel:manual"
	TagReviewPanelAuto   = "review-panel:auto"

	maxArchiveSweepPages = 50
)

var (
	lifecyclePrefixRE       = regexp.MustCompile(`^(?:\s*(?:⏳|❓|✋|🔴|🟡|🟢|✅|\x{26a0}\x{fe0f}?))+\s*`)
	lifecycleSinglePrefixRE = regexp.MustCompile(`(?:⏳|❓|✋|🔴|🟡|🟢|✅|\x{26a0}\x{fe0f}?)`)
	lifecycleCtrlRE         = regexp.MustCompile(`[\x00-\x1f\x7f]+`)

	lifecycleStateRank = map[string]int{
		"running":  0,
		"clarify":  1,
		"approval": 2,
		"caution":  3,
		"degraded": 4,
		"warning":  5,
		"clean":    6,
		"done":     7,
	}

	lifecycleEmojiToState = map[string]string{
		"⏳":             "running",
		"❓":             "clarify",
		"✋":             "approval",
		"🔴":             "caution",
		"\u26a0\ufe0f": "degraded",
		"\u26a0":       "degraded",
		"🟡":             "warning",
		"🟢":             "clean",
		"✅":             "done",
	}
)

// ExtractLeadingLifecycleState returns the highest-precedence canonical state
// matching any leading lifecycle emoji prefix(es) on title, or "" when absent.
func ExtractLeadingLifecycleState(title string) string {
	sanitized := lifecycleCtrlRE.ReplaceAllString(title, " ")
	match := lifecyclePrefixRE.FindString(sanitized)
	if match == "" {
		return ""
	}
	best := ""
	bestRank := len(lifecycleStateRank)
	for _, tok := range lifecycleSinglePrefixRE.FindAllString(match, -1) {
		state, ok := lifecycleEmojiToState[tok]
		if !ok {
			continue
		}
		if rank := lifecycleStateRank[state]; rank < bestRank {
			best = state
			bestRank = rank
		}
	}
	return best
}

func normalizeLifecycleTags(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		tag := strings.TrimSpace(item)
		if tag == "" {
			continue
		}
		if _, dup := seen[tag]; dup {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	return out
}

// HasLifecycleTag reports whether info contains tag in metadata.tags or annotations.tags.
func HasLifecycleTag(info *ConversationInfo, tag string) bool {
	if info == nil {
		return false
	}
	for _, t := range info.Metadata.Tags {
		if strings.TrimSpace(t) == tag {
			return true
		}
	}
	for _, t := range info.Annotations.Tags {
		if strings.TrimSpace(t) == tag {
			return true
		}
	}
	return false
}

// MergeLifecycleTags preserves annotationTags and appends review-panel + origin
// tags when absent from both metadataTags and annotationTags.
// Manual protection always wins: an existing review-panel:manual tag is never downgraded.
func MergeLifecycleTags(metadataTags, annotationTags []string, requestedOrigin string) ([]string, bool) {
	meta := normalizeLifecycleTags(metadataTags)
	ann := normalizeLifecycleTags(annotationTags)
	present := make(map[string]struct{}, len(meta)+len(ann)+2)
	for _, t := range meta {
		present[t] = struct{}{}
	}
	for _, t := range ann {
		present[t] = struct{}{}
	}

	origin := "manual"
	_, hasManual := present[TagReviewPanelManual]
	_, hasAuto := present[TagReviewPanelAuto]
	if hasManual || strings.EqualFold(strings.TrimSpace(requestedOrigin), "manual") {
		origin = "manual"
	} else if strings.EqualFold(strings.TrimSpace(requestedOrigin), "auto") || hasAuto {
		origin = "auto"
	}
	originTag := TagReviewPanelManual
	if origin == "auto" {
		originTag = TagReviewPanelAuto
	}

	merged := make([]string, len(ann), len(ann)+2)
	copy(merged, ann)
	for _, t := range []string{TagReviewPanel, originTag} {
		if _, ok := present[t]; !ok {
			merged = append(merged, t)
			present[t] = struct{}{}
		}
	}
	return merged, !slices.Equal(merged, ann)
}

// IsAutoArchiveEligible reports whether info may be auto-archived by a sweep:
// unarchived, unpinned, unstarred, not actively running/cancelling, tagged
// review-panel:auto (and not review-panel:manual), with leading prefix clean or done.
func IsAutoArchiveEligible(info *ConversationInfo) bool {
	if info == nil {
		return false
	}
	if info.Annotations.Archived || info.Annotations.Pinned || info.Annotations.Starred {
		return false
	}
	runState := strings.ToUpper(strings.TrimSpace(info.State.RunState))
	if runState == "RUN_STATE_RUNNING" || runState == "RUN_STATE_CANCELLING" {
		return false
	}
	if !HasLifecycleTag(info, TagReviewPanelAuto) || HasLifecycleTag(info, TagReviewPanelManual) {
		return false
	}
	switch ExtractLeadingLifecycleState(info.Annotations.Title) {
	case "clean", "done":
		return true
	default:
		return false
	}
}

// ArchiveSweepOptions configures SweepAutoArchiveConversations.
type ArchiveSweepOptions struct {
	HTTPClient *http.Client
	LSAddr     string
	CSRFToken  string
	ProjectID  string
	DryRun     bool
	List       func(ctx context.Context, req ListConversationsRequest) (*ListConversationsResponse, error)
	Archive    func(ctx context.Context, convID string) error
}

// ArchiveSweepResult summarizes a SweepAutoArchiveConversations run.
type ArchiveSweepResult struct {
	Swept  []string
	Errors []string
}

// SweepAutoArchiveConversations paginates ListConversations without a server-side
// tags filter (so conversations tagged only in annotations.tags are discovered) and
// archives every eligible finished automated review conversation.
func SweepAutoArchiveConversations(ctx context.Context, opts ArchiveSweepOptions) (*ArchiveSweepResult, error) {
	listFn := opts.List
	if listFn == nil {
		listFn = func(ctx context.Context, req ListConversationsRequest) (*ListConversationsResponse, error) {
			return ListConversations(ctx, opts.HTTPClient, opts.LSAddr, opts.CSRFToken, req)
		}
	}
	archiveFn := opts.Archive
	if archiveFn == nil {
		archiveFn = func(ctx context.Context, convID string) error {
			return ArchiveConversation(ctx, opts.HTTPClient, opts.LSAddr, opts.CSRFToken, convID)
		}
	}

	res := &ArchiveSweepResult{}
	pageToken := ""
	seenTokens := make(map[string]struct{})
	projectID := strings.TrimSpace(opts.ProjectID)

	for range maxArchiveSweepPages {
		req := ListConversationsRequest{
			PageSize:        100,
			PageToken:       pageToken,
			ProjectID:       projectID,
			IncludeArchived: false,
		}
		resp, err := listFn(ctx, req)
		if err != nil {
			return res, err
		}
		if resp == nil {
			break
		}
		for i := range resp.Conversations {
			conv := &resp.Conversations[i]
			convID := strings.TrimSpace(conv.ID)
			if convID == "" || validateConversationID(convID) != nil {
				continue
			}
			if !IsAutoArchiveEligible(conv) {
				continue
			}
			if opts.DryRun {
				res.Swept = append(res.Swept, convID)
				continue
			}
			if err := archiveFn(ctx, convID); err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", convID, err))
				continue
			}
			res.Swept = append(res.Swept, convID)
		}
		next := strings.TrimSpace(resp.NextPageToken)
		if next == "" {
			break
		}
		if _, dup := seenTokens[next]; dup {
			break
		}
		seenTokens[next] = struct{}{}
		pageToken = next
	}
	return res, nil
}

// TagAutoReviewConversation ensures convID carries review-panel and review-panel:auto
// in its tags while preserving existing annotations.tags and never downgrading manual tags.
func TagAutoReviewConversation(ctx context.Context, httpClient *http.Client, lsAddr, csrfToken, convID string) error {
	info, err := GetConversation(ctx, httpClient, lsAddr, csrfToken, convID)
	if err != nil {
		return err
	}
	merged, changed := MergeLifecycleTags(info.Metadata.Tags, info.Annotations.Tags, "auto")
	if !changed {
		return nil
	}
	return UpdateConversationAnnotations(ctx, httpClient, lsAddr, csrfToken, convID, ConversationAnnotationsUpdate{
		Tags: merged,
	})
}
