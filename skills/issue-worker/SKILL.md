---
name: issue-worker
description: >-
  Autonomous GitHub Issue builder for review-panel-ctl-managed repositories.
  Polls oldest unblocked approved issues (respecting native blocked_by
  dependencies), isolates edits and tests in a dedicated git worktree, opens a
  PR linked to the issue, registers it with pr-watcher, and handles follow-up
  review feedback or no-op/blocked handoffs cleanly.
---

# Autonomous Issue Worker

Centralized entrypoint for autonomous GitHub issue building across `review-panel-ctl`-managed repositories. Follow the single canonical procedure end to end:

- **Canonical procedure:** [issue-worker.md](../../shared/issue-worker.md)
- **Conversation lifecycle protocol:** [conversation-lifecycle.md](../../shared/conversation-lifecycle.md)

## Parameter & Override Resolution

Resolve project-specific parameters from (in order of precedence):

1. **Scheduled sidecar runs:** The gate prompt and rendered sidecar procedure (`~/.gemini/config/sidecars/<project>-issue-worker/issue-worker.md`, rendered from [issue-worker.md](../../shared/issue-worker.md) during `review-panel-ctl install` / `install-all`) supply the authoritative resolved values for `PROJECT_NAME`, `REPO_DIR`, `GH_BIN`, `CTL_BIN`, `STATE_DIR`, `BRANCH_PREFIX`, `AGENT_MARKER`, `LABEL_*`, quota floors, `VERIFY_CMD`, calendar blackout, and any repo-local override skill.
2. **Interactive / manual runs (e.g. `/goal`):** Read `<REPO_DIR>/.review-panel-ctl.json` (if present), `AGENTS.md`, `README.md`, and any repo-local `.agents/skills/<project>-issue-worker/SKILL.md` for project-specific verification commands, blackout rules, and guardrails. Omit `--origin auto` (or pass `--origin manual`) on `review-panel-ctl lifecycle` calls during interactive `/goal` runs so they are not tagged `review-panel:auto`.
