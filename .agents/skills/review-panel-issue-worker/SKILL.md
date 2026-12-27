---
name: review-panel-issue-worker
description: Autonomous GitHub Issue builder for review-panel. Checks live quota via agy usage, polls `agent:approved` issues via `gh` (respecting native `blocked_by` dependencies), implements on an isolated `auto/` branch, runs full tests, and opens a PR for review.
---

# review-panel Autonomous Issue Worker

Use this procedure during unattended Antigravity App Scheduled Tasks or `/goal` queue-drain runs. Pre-approved `agent:approved` issues do not require interactive plan confirmation, but **must never push directly to `main`**.

*(Schedule, gate, and permissions are rendered from `cmd/review-panel-ctl` and `~/.config/review-panel-ctl/projects.json` (with read-through fallback to `~/.config/autoworker/projects.json` and non-privileged defaults in `.review-panel-ctl.json`); deploy changes only from `main` via `review-panel-ctl install --project review-panel` or `./scripts/install_automation.sh`.)*

## One-Time GitHub Labels

Create these repository labels once if they do not exist yet:

```bash
/opt/homebrew/bin/gh label create "agent:approved" --color "389863" --description "Approved for autonomous PR build" --force
/opt/homebrew/bin/gh label create "agent:in-progress" --color "d4a017" --description "Autonomous issue worker active" --force
/opt/homebrew/bin/gh label create "agent:pr-ready" --color "6e5494" --description "Autonomous PR opened and tests passing" --force
/opt/homebrew/bin/gh label create "agent:needs-human" --color "b60205" --description "No-op or blocked issue awaiting human triage" --force
/opt/homebrew/bin/gh label create "needs-human-review" --color "e99695" --description "PR or issue requires human review or conflict resolution" --force
```

## 1. Quota Low-Water-Mark Check
- Scheduled runs enforce live Gemini 5h and weekly quota before launching an agent conversation via `review-panel-ctl gate` (`agy usage --json`, defaults `MIN_QUOTA_5H=0.25`, `MIN_QUOTA_WEEKLY=0.20`, pinned in sidecar `config.env` from `~/.config/review-panel-ctl/projects.json` / `.review-panel-ctl.json`; `local/automation.env` applies only during local dev with `REVIEW_PANEL_CTL_ALLOW_UNPINNED=1`).
- For manual `/goal` runs, check `~/.local/bin/agy usage` (or `--json`) before starting and defer if at or below the low-water mark.

## 2. Poll Approved GitHub Issues
*Note: Always invoke `/opt/homebrew/bin/gh` (not bare `gh`), because `/opt/homebrew/bin` may not be on `PATH` when running with access to `~/.config/gh` and the network.*

1. Query open issues labeled `agent:approved`, oldest first:
   ```bash
   /opt/homebrew/bin/gh issue list --state open --label "agent:approved" --search "sort:created-asc" --json number,title,labels --limit 100
   ```
2. Sort ascending by `number` as a tiebreaker and skip any issue that already has `agent:in-progress`, `agent:pr-ready`, or `agent:needs-human`.
3. For each remaining candidate `#<N>`, check native GitHub **Blocked by** dependencies (GET only):
   ```bash
   /opt/homebrew/bin/gh api repos/{owner}/{repo}/issues/<N>/dependencies/blocked_by --jq '[.[] | select(.state == "open") | .number]'
   ```
   Skip `#<N>` if the returned array is non-empty (has an open blocker).
4. Pick the single oldest unblocked qualifying issue `#<N>`. If none qualify, exit cleanly (`"No approved issues in queue."`, briefly noting any skipped blocked issue numbers).

## 3. Claim & Isolate in a Worktree
1. Guard against leftovers from an interrupted run before claiming:
   ```bash
   git fetch origin main
   git ls-remote --heads origin auto/issue-<N>
   git rev-parse --verify --quiet refs/heads/auto/issue-<N>
   test ! -e .review-panel/worktrees/issue-<N>
   /opt/homebrew/bin/gh pr list --state open --head auto/issue-<N> --json number,url
   ```
   If a local/remote `auto/issue-<N>` branch, worktree, or open PR already exists, **stop**, post a concise comment on `#<N>` noting the existing branch/worktree/PR, and do not overwrite or duplicate it.
2. Claim the issue:
   ```bash
   /opt/homebrew/bin/gh issue edit <N> --add-label "agent:in-progress"
   ```
3. Read the full issue + all comments (including the Stage 1 triage spec and any user replies):
   ```bash
   /opt/homebrew/bin/gh issue view <N> --comments
   ```
4. Create an isolated git worktree off `origin/main` so the main checkout stays untouched on `main`:
   ```bash
   git worktree add -b auto/issue-<N> .review-panel/worktrees/issue-<N> origin/main
   ```
   *(Perform all file edits, builds, tests, commits, and pushes inside `.review-panel/worktrees/issue-<N>`, e.g., `cd .review-panel/worktrees/issue-<N>` or `git -C .review-panel/worktrees/issue-<N>`. Never commit directly to `main`.)*

## 4. Implement, Test & Open PR
1. Follow [AGENTS.md](../../../AGENTS.md) and [README.md](../../../README.md). **Never** run `./install.sh` or `./scripts/install_automation.sh` from an unmerged `auto/issue-<N>` branch (never mutate `~/.gemini/config/plugins/review-panel` or `~/.gemini/config/sidecars/` from unmerged branches).
2. Implement the requested change with focused unit tests inside `.review-panel/worktrees/issue-<N>`.
3. Verify inside `.review-panel/worktrees/issue-<N>`:
   ```bash
   ./scripts/test.sh && /opt/homebrew/bin/go test ./... && /opt/homebrew/bin/go vet ./...
   ```
4. Commit (standalone imperative subject stating *what* changed + concise body explaining *what* and *why*—never `"Fix bug"`, `"Phase 1"`, or `"Address review feedback"`), push `auto/issue-<N>` from the worktree, and open a PR ending with `<!-- review-panel-agent -->` (use single-quoted `--body` or `--body-file` for `gh pr create`, `gh pr comment`, and `gh issue comment`, and never use `$(...)`, heredocs, or unescaped backticks inside double-quoted `--body`, which trigger command substitution and break `AccessGrants` prefix matching):
   ```bash
   git -C .review-panel/worktrees/issue-<N> push -u origin auto/issue-<N>
   /opt/homebrew/bin/gh pr create --title '<concise title>' --body 'Closes #<N>

### Summary
...

### Verification
- ./scripts/test.sh passed
- go test ./... passed
- go vet ./... passed

<!-- review-panel-agent -->'
   ```
5. Update labels and register the PR for reactive feedback wakeups (uses `$ANTIGRAVITY_CONVERSATION_ID`):
   ```bash
   /opt/homebrew/bin/gh issue edit <N> --remove-label "agent:in-progress" --add-label "agent:pr-ready"
   ~/.gemini/config/sidecars/review-panel-issue-worker/review-panel-ctl pr-watch register --repo <REPO_DIR> --pr <PR_NUM> --issue <N> --worktree .review-panel/worktrees/issue-<N>
   ```

## 5. Addressing PR Feedback (Follow-Up Wakeups)
When woken by `review-panel-pr-watcher` for new review comments, failing CI checks, or merge conflicts on PR `#<PR_NUM>`:
1. Verify `.review-panel/worktrees/issue-<N>` exists; if missing, recreate it from the existing branch:
   ```bash
   git fetch origin auto/issue-<N>
   git worktree add .review-panel/worktrees/issue-<N> auto/issue-<N>
   ```
<!-- Keep rebase-conflict instructions in sync with buildWakeupPrompt in internal/ctl/prwatch.go -->
2. Rebase onto `origin/main` before applying fixes using standalone `git -C` commands:
   ```bash
   git -C .review-panel/worktrees/issue-<N> fetch origin main
   git -C .review-panel/worktrees/issue-<N> rebase origin/main
   ```
   If rebase hits conflicts, resolve the conflicted files, check status, and continue with separate standalone commands staging only the resolved files (avoid `git add -A` on reused worktrees, and never use `GIT_EDITOR=...`, `-c core.editor=...`, or shell-chaining with env-var prefixes, which break `AccessGrants` prefix matching or get overridden by `GIT_EDITOR=false`):
   ```bash
   git -C .review-panel/worktrees/issue-<N> add -- <resolved-files>
   git -C .review-panel/worktrees/issue-<N> commit --no-edit
   git -C .review-panel/worktrees/issue-<N> rebase --continue
   ```
   If conflict resolution leaves an empty commit, run `git -C .review-panel/worktrees/issue-<N> rebase --skip`. If conflicts cannot be resolved cleanly, run `git -C .review-panel/worktrees/issue-<N> rebase --abort`, post a blocker comment on PR `#<PR_NUM>`, and add the `needs-human-review` label (`/opt/homebrew/bin/gh pr edit <PR_NUM> --add-label "needs-human-review"`).
3. Inspect the new reviews/comments (`/opt/homebrew/bin/gh pr view <PR_NUM> --comments` and `/opt/homebrew/bin/gh api repos/{owner}/{repo}/pulls/<PR_NUM>/comments`) and failing checks (`/opt/homebrew/bin/gh pr checks <PR_NUM>`).
4. Make targeted fixes inside `.review-panel/worktrees/issue-<N>`, verify `./scripts/test.sh && /opt/homebrew/bin/go test ./... && /opt/homebrew/bin/go vet ./...`, commit with a descriptive imperative subject + body stating *what* changed and *why* (never `"Address review feedback"`), and push with `git -C .review-panel/worktrees/issue-<N> push --force-with-lease`.
5. Post a concise summary reply on the PR ending with `<!-- review-panel-agent -->` so the watcher ignores your own comment:
   ```bash
   /opt/homebrew/bin/gh pr comment <PR_NUM> --body "...\n\n<!-- review-panel-agent -->"
   ```

## 6. No-Op, Blocked Handoff & Rate-Limit Recovery
- **No-op / already satisfied / invalid / blocked on human input** (concluding no PR should be opened, or blocked by ambiguity or unresolvable test failures):
  1. **Do not auto-close the issue.**
  2. Post an evidence comment on `#<N>` explaining why no PR was opened (`/opt/homebrew/bin/gh issue comment <N> --body "..."`).
  3. Remove `agent:in-progress` and `agent:approved` first, then add `agent:needs-human` in a separate call (splitting prevents `gh issue edit` from failing atomically and leaving both labels attached if `agent:needs-human` has not been created yet):
     ```bash
     /opt/homebrew/bin/gh issue edit <N> --remove-label "agent:in-progress" --remove-label "agent:approved"
     /opt/homebrew/bin/gh issue edit <N> --add-label "agent:needs-human"
     ```
  4. If no commits or PR were pushed, remove the temporary worktree and branch (`git worktree remove --force .review-panel/worktrees/issue-<N> && git branch -D auto/issue-<N>`); otherwise leave the worktree intact and note the branch in your comment.
  5. Set the conversation lifecycle state to `waiting` (`💤`) as a standalone final tool call so it surfaces in the sidebar for review:
     ```bash
     ~/.gemini/config/sidecars/review-panel-issue-worker/review-panel-ctl lifecycle --state waiting --origin auto
     ```
- **Transient quota / rate-limit error** (where retrying on a later run is desired):
  1. Remove only `agent:in-progress` (`/opt/homebrew/bin/gh issue edit <N> --remove-label "agent:in-progress"`)—keep `agent:approved` so a future scheduled run can retry once quota recovers.
  2. Post a concise comment on `#<N>` noting the transient error (`/opt/homebrew/bin/gh issue comment <N> --body "..."`).
  3. If no commits or PR were pushed, remove the temporary worktree and branch (`git worktree remove --force .review-panel/worktrees/issue-<N> && git branch -D auto/issue-<N>`).
