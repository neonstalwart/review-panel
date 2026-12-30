package reviewpanel

import _ "embed"

// IssueWorkerTemplate is the canonical shared issue-worker procedure Markdown
// embedded from shared/issue-worker.md so review-panel-ctl install can render
// it into each project's issue-worker sidecar directory.
//
//go:embed shared/issue-worker.md
var IssueWorkerTemplate string

// ParkedAuditTemplate is the canonical shared read-only parked-issues audit
// procedure Markdown embedded from shared/parked-audit.md so review-panel-ctl
// install can render it into each project's parked-audit sidecar directory.
//
//go:embed shared/parked-audit.md
var ParkedAuditTemplate string
