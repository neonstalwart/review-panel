package reviewpanel

import _ "embed"

// IssueWorkerTemplate is the canonical shared issue-worker procedure Markdown
// embedded from shared/issue-worker.md so review-panel-ctl install can render
// it into each project's issue-worker sidecar directory.
//
//go:embed shared/issue-worker.md
var IssueWorkerTemplate string
