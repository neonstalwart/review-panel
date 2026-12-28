package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const (
	TagReviewPanel       = "review-panel"
	TagReviewPanelManual = "review-panel:manual"
	TagReviewPanelAuto   = "review-panel:auto"

	LifecycleManualOriginEmoji = "👤"

	maxArchiveSweepPages = 50
)

var (
	lifecyclePrefixRE       = regexp.MustCompile(`^(?:\s*(?:👤|⏳|❓|✋|🔴|🟡|💤|🟢|✅|\x{26a0}\x{fe0f}?))+\s*`)
	lifecycleSinglePrefixRE = regexp.MustCompile(`(?:⏳|❓|✋|🔴|🟡|💤|🟢|✅|\x{26a0}\x{fe0f}?)`)
	lifecycleCtrlRE         = regexp.MustCompile(`[\x00-\x1f\x7f]+`)

	// LifecycleStateOrder defines canonical lifecycle states from highest to lowest precedence.
	LifecycleStateOrder = []string{
		"running",
		"clarify",
		"approval",
		"caution",
		"degraded",
		"warning",
		"waiting",
		"clean",
		"done",
	}

	// LifecycleStateEmoji maps canonical lifecycle state names to their title prefix emojis.
	LifecycleStateEmoji = map[string]string{
		"running":  "⏳",
		"clarify":  "❓",
		"approval": "✋",
		"caution":  "🔴",
		"degraded": "\u26a0\ufe0f",
		"warning":  "🟡",
		"waiting":  "💤",
		"clean":    "🟢",
		"done":     "✅",
	}

	lifecycleStateRank = map[string]int{
		"running":  0,
		"clarify":  1,
		"approval": 2,
		"caution":  3,
		"degraded": 4,
		"warning":  5,
		"waiting":  6,
		"clean":    7,
		"done":     8,
	}

	lifecycleEmojiToState = map[string]string{
		"⏳":             "running",
		"❓":             "clarify",
		"✋":             "approval",
		"🔴":             "caution",
		"\u26a0\ufe0f": "degraded",
		"\u26a0":       "degraded",
		"🟡":             "warning",
		"💤":             "waiting",
		"🟢":             "clean",
		"✅":             "done",
	}

	lifecycleStateAliases = map[string]string{
		// Canonical names
		"running":  "running",
		"clarify":  "clarify",
		"approval": "approval",
		"caution":  "caution",
		"degraded": "degraded",
		"warning":  "warning",
		"waiting":  "waiting",
		"clean":    "clean",
		"done":     "done",
		// Readable aliases
		"busy":              "running",
		"question":          "clarify",
		"needs-decision":    "clarify",
		"awaiting-approval": "approval",
		"confirm":           "approval",
		"request-changes":   "caution",
		"at-risk":           "caution",
		"incomplete":        "degraded",
		"comment":           "warning",
		"needs-attention":   "warning",
		"idle-external":     "waiting",
		"approve":           "clean",
		"healthy":           "clean",
		"resolved":          "done",
		"closed":            "done",
	}
)

func init() {
	for emoji, state := range lifecycleEmojiToState {
		lifecycleStateAliases[emoji] = state
	}
}

// NormalizeLifecycleState normalizes a state name, alias, or emoji into a canonical state name.
func NormalizeLifecycleState(raw string) (string, error) {
	token := strings.TrimSpace(raw)
	if state, ok := lifecycleStateAliases[token]; ok {
		return state, nil
	}
	low := strings.ReplaceAll(strings.ToLower(token), "_", "-")
	if state, ok := lifecycleStateAliases[low]; ok {
		return state, nil
	}
	return "", fmt.Errorf("invalid state: %q", raw)
}

// ResolveLifecyclePrecedence returns the single highest-precedence canonical state from states.
func ResolveLifecyclePrecedence(states []string) (string, error) {
	if len(states) == 0 {
		return "", fmt.Errorf("at least one state is required")
	}
	best := ""
	bestRank := len(lifecycleStateRank)
	for _, raw := range states {
		norm, err := NormalizeLifecycleState(raw)
		if err != nil {
			return "", err
		}
		if rank := lifecycleStateRank[norm]; rank < bestRank {
			best = norm
			bestRank = rank
		}
	}
	return best, nil
}

// ParseLifecycleStateArgs parses repeatable/comma-separated --state arguments into the highest-precedence canonical state.
func ParseLifecycleStateArgs(rawStates []string) (string, error) {
	var tokens []string
	for _, item := range rawStates {
		for _, part := range strings.Split(item, ",") {
			if t := strings.TrimSpace(part); t != "" {
				tokens = append(tokens, t)
			}
		}
	}
	if len(tokens) == 0 {
		return "", fmt.Errorf("--state requires at least one non-empty state")
	}
	return ResolveLifecyclePrecedence(tokens)
}

// FormatLifecyclePrefix returns the leading title prefix for targetState and origin:
// "👤 <emoji>" for manual conversations and "<emoji>" for auto conversations.
func FormatLifecyclePrefix(targetState, origin string) string {
	emoji := LifecycleStateEmoji[targetState]
	if emoji == "" {
		return ""
	}
	if origin == "manual" {
		return LifecycleManualOriginEmoji + " " + emoji
	}
	return emoji
}

// ResolveBaseTitle returns the first non-empty candidate after stripping control chars and leading prefixes.
func ResolveBaseTitle(curTitle, summary, fallback string) string {
	for _, candidate := range []string{curTitle, summary, fallback} {
		cleaned := strings.TrimSpace(lifecyclePrefixRE.ReplaceAllString(lifecycleCtrlRE.ReplaceAllString(candidate, " "), ""))
		if cleaned != "" {
			return cleaned
		}
	}
	return ""
}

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

// ResolveLifecycleOrigin resolves effective origin ('manual' or 'auto'); manual protection always wins.
func ResolveLifecycleOrigin(metadataTags, annotationTags []string, requestedOrigin string) string {
	present := make(map[string]struct{}, len(metadataTags)+len(annotationTags))
	for _, t := range dedupeStrings(metadataTags) {
		present[t] = struct{}{}
	}
	for _, t := range dedupeStrings(annotationTags) {
		present[t] = struct{}{}
	}
	_, hasManual := present[TagReviewPanelManual]
	_, hasAuto := present[TagReviewPanelAuto]
	if hasManual || strings.EqualFold(strings.TrimSpace(requestedOrigin), "manual") {
		return "manual"
	}
	if strings.EqualFold(strings.TrimSpace(requestedOrigin), "auto") || hasAuto {
		return "auto"
	}
	return "manual"
}

// MergeLifecycleTags preserves annotationTags and appends review-panel + origin
// tags when absent from both metadataTags and annotationTags.
// Manual protection always wins: an existing review-panel:manual tag is never downgraded.
func MergeLifecycleTags(metadataTags, annotationTags []string, requestedOrigin string) ([]string, bool) {
	merged, _, changed := MergeLifecycleTagsWithOrigin(metadataTags, annotationTags, requestedOrigin)
	return merged, changed
}

// MergeLifecycleTagsWithOrigin behaves like MergeLifecycleTags and also returns the resolved origin.
func MergeLifecycleTagsWithOrigin(metadataTags, annotationTags []string, requestedOrigin string) ([]string, string, bool) {
	meta := dedupeStrings(metadataTags)
	ann := dedupeStrings(annotationTags)
	present := make(map[string]struct{}, len(meta)+len(ann)+2)
	for _, t := range meta {
		present[t] = struct{}{}
	}
	for _, t := range ann {
		present[t] = struct{}{}
	}

	origin := ResolveLifecycleOrigin(meta, ann, requestedOrigin)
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
	return merged, origin, !slices.Equal(merged, ann)
}

// IsAutoArchiveEligibleWithOptions reports whether info may be auto-archived:
// unarchived, unpinned, unstarred, not actively running/cancelling,
// tagged review-panel:auto (and not review-panel:manual), with state done.
func IsAutoArchiveEligibleWithOptions(info *ConversationInfo, effectiveState string) bool {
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
	var state string
	if strings.TrimSpace(effectiveState) != "" {
		norm, err := NormalizeLifecycleState(effectiveState)
		if err != nil {
			return false
		}
		state = norm
	} else {
		state = ExtractLeadingLifecycleState(info.Annotations.Title)
	}
	return state == "done"
}

// IsAutoArchiveEligible reports whether info may be auto-archived by a sweep:
// unarchived, unpinned, unstarred, not actively running/cancelling, tagged
// review-panel:auto (and not review-panel:manual), with leading prefix done.
func IsAutoArchiveEligible(info *ConversationInfo) bool {
	return IsAutoArchiveEligibleWithOptions(info, "")
}

// ArchiveSweepOptions configures SweepAutoArchiveConversations.
type ArchiveSweepOptions struct {
	HTTPClient *http.Client
	LSAddr     string
	CSRFToken  string
	ProjectID  string
	ExcludeID  string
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
			return archiveConversationUnchecked(ctx, opts.HTTPClient, opts.LSAddr, opts.CSRFToken, convID)
		}
	}

	res := &ArchiveSweepResult{}
	pageToken := ""
	seenTokens := make(map[string]struct{})
	seenIDs := make(map[string]struct{})
	if ex := strings.TrimSpace(opts.ExcludeID); ex != "" {
		seenIDs[ex] = struct{}{}
	}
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
			if _, dup := seenIDs[convID]; dup {
				continue
			}
			seenIDs[convID] = struct{}{}
			if !IsAutoArchiveEligible(conv) {
				continue
			}
			if opts.DryRun {
				res.Swept = append(res.Swept, convID)
				continue
			}
			if err := archiveFn(ctx, convID); err != nil {
				if errors.Is(err, ErrArchiveSkipped) {
					continue
				}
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

// LifecycleOptions configures RunLifecycle.
type LifecycleOptions struct {
	HTTPClient     *http.Client
	LSAddr         string
	CSRFToken      string
	ConversationID string
	States         []string
	FallbackTitle  string
	Origin         string // "", "manual", or "auto"
	NoAutoArchive  bool
	ArchiveSweep   bool
	ProjectID      string
	DryRun         bool
	Stderr         io.Writer
}

// LifecycleResult is the structured JSON output emitted by RunLifecycle.
type LifecycleResult struct {
	Skipped        bool                           `json:"skipped"`
	Reason         string                         `json:"reason,omitempty"`
	DryRun         bool                           `json:"dry_run,omitempty"`
	Updated        bool                           `json:"updated,omitempty"`
	Archived       bool                           `json:"archived,omitempty"`
	ConversationID string                         `json:"conversation_id,omitempty"`
	State          string                         `json:"state,omitempty"`
	Prefix         string                         `json:"prefix,omitempty"`
	Origin         string                         `json:"origin,omitempty"`
	Title          string                         `json:"title,omitempty"`
	Annotations    *ConversationAnnotationsUpdate `json:"annotations,omitempty"`
	Swept          []string                       `json:"swept,omitempty"`
	Errors         []string                       `json:"errors,omitempty"`
}

// LifecycleUsageError marks invalid CLI arguments/env validation errors (distinct from LS runtime errors).
type LifecycleUsageError struct {
	Err error
}

func (e *LifecycleUsageError) Error() string { return e.Err.Error() }
func (e *LifecycleUsageError) Unwrap() error { return e.Err }

// RunLifecycle executes single-conversation lifecycle prefix/tag/auto-archive sync
// and/or --archive-sweep against the local Antigravity ConversationService.
func RunLifecycle(ctx context.Context, opts LifecycleOptions) (*LifecycleResult, error) {
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	if len(opts.States) == 0 && !opts.ArchiveSweep {
		return nil, &LifecycleUsageError{Err: fmt.Errorf("at least one of --state or --archive-sweep is required")}
	}
	originOpt := strings.TrimSpace(opts.Origin)
	if originOpt != "" && originOpt != "manual" && originOpt != "auto" {
		return nil, &LifecycleUsageError{Err: fmt.Errorf("invalid --origin %q (expected manual or auto)", opts.Origin)}
	}
	targetState := ""
	if len(opts.States) > 0 {
		var err error
		targetState, err = ParseLifecycleStateArgs(opts.States)
		if err != nil {
			return nil, &LifecycleUsageError{Err: err}
		}
	}

	convID := strings.TrimSpace(opts.ConversationID)
	if convID != "" {
		if err := validateConversationID(convID); err != nil {
			return nil, &LifecycleUsageError{Err: err}
		}
	}

	addr := strings.TrimSpace(opts.LSAddr)
	csrf := strings.TrimSpace(opts.CSRFToken)
	if addr == "" || csrf == "" {
		return &LifecycleResult{Skipped: true, Reason: "missing LS env vars"}, nil
	}
	if _, err := buildLSEndpoint(addr, "GetConversation", true); err != nil {
		return nil, &LifecycleUsageError{Err: err}
	}

	if targetState != "" && convID == "" && !opts.ArchiveSweep {
		return &LifecycleResult{Skipped: true, Reason: "missing conversation ID"}, nil
	}

	res := &LifecycleResult{
		Skipped: false,
		DryRun:  opts.DryRun,
		Swept:   []string{},
		Errors:  []string{},
	}

	ok := true
	handledID := ""
	if targetState != "" && convID != "" {
		handledID = convID
		if !syncConversationLifecycle(ctx, opts, addr, csrf, convID, targetState, res, stderr) {
			ok = false
		}
	}

	if opts.ArchiveSweep {
		sweepRes, err := SweepAutoArchiveConversations(ctx, ArchiveSweepOptions{
			HTTPClient: opts.HTTPClient,
			LSAddr:     addr,
			CSRFToken:  csrf,
			ProjectID:  opts.ProjectID,
			ExcludeID:  handledID,
			DryRun:     opts.DryRun,
		})
		if sweepRes != nil {
			res.Swept = append(res.Swept, sweepRes.Swept...)
			for _, e := range sweepRes.Errors {
				res.Errors = append(res.Errors, e)
				fmt.Fprintf(stderr, "warn: archive-sweep failed for %s\n", e)
			}
		}
		if err != nil {
			msg := fmt.Sprintf("list-conversations: %v", err)
			res.Errors = append(res.Errors, msg)
			fmt.Fprintf(stderr, "error: archive-sweep ListConversations failed: %v\n", err)
			ok = false
		}
	}

	if !ok {
		return res, fmt.Errorf("lifecycle operation completed with errors: %s", strings.Join(res.Errors, "; "))
	}
	return res, nil
}

func syncConversationLifecycle(
	ctx context.Context,
	opts LifecycleOptions,
	addr, csrf, convID, targetState string,
	res *LifecycleResult,
	stderr io.Writer,
) bool {
	info, err := GetConversation(ctx, opts.HTTPClient, addr, csrf, convID)
	if err != nil {
		msg := fmt.Sprintf("%s: %v", convID, err)
		res.Errors = append(res.Errors, msg)
		fmt.Fprintf(stderr, "error: conversation sync failed for %s\n", msg)
		return false
	}

	curTitle := info.Annotations.Title
	summary := info.State.Summary
	base := ResolveBaseTitle(curTitle, summary, opts.FallbackTitle)
	mergedTags, origin, tagsChanged := MergeLifecycleTagsWithOrigin(info.Metadata.Tags, info.Annotations.Tags, opts.Origin)
	prefix := FormatLifecyclePrefix(targetState, origin)
	newTitle := ""
	if base != "" && prefix != "" {
		newTitle = prefix + " " + base
	}

	synthetic := *info
	synthetic.Annotations.Tags = mergedTags

	shouldArchive := newTitle != "" &&
		!opts.NoAutoArchive &&
		strings.ToUpper(strings.TrimSpace(info.State.RunState)) == "RUN_STATE_IDLE" &&
		IsAutoArchiveEligibleWithOptions(&synthetic, targetState)

	patch := &ConversationAnnotationsUpdate{}
	hasPatch := false
	if newTitle != "" && newTitle != curTitle {
		t := newTitle
		patch.Title = &t
		hasPatch = true
	}
	if tagsChanged {
		patch.Tags = mergedTags
		hasPatch = true
	}
	if shouldArchive {
		a := true
		patch.Archived = &a
		hasPatch = true
	}

	res.ConversationID = convID
	res.State = targetState
	res.Prefix = prefix
	res.Origin = origin
	res.Annotations = patch
	if newTitle != "" {
		res.Title = newTitle
	}

	if hasPatch {
		if !opts.DryRun {
			if err := UpdateConversationAnnotations(ctx, opts.HTTPClient, addr, csrf, convID, *patch); err != nil {
				msg := fmt.Sprintf("%s: %v", convID, err)
				res.Errors = append(res.Errors, msg)
				fmt.Fprintf(stderr, "error: conversation sync failed for %s\n", msg)
				return false
			}
		}
		res.Updated = true
		res.Archived = shouldArchive
	}
	return true
}
