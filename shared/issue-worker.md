# Shared Autonomous Issue Worker Procedure

Canonical, project-agnostic procedure for autonomous GitHub issue building across `review-panel`-managed repositories. Pre-approved `{{LABEL_APPROVED}}` issues do not require interactive plan confirmation, but **must never push directly to `main`**.

When `review-panel-ctl install` (or `install-all`) installs a project's `issue-worker` sidecar, it renders this document with the project's resolved configuration into `~/.gemini/config/sidecars/<project>-issue-worker/issue-worker.md` so sandboxed consumer workers can read it without direct access to the `review-panel` repository.

## Project Parameters

| Parameter | Resolved Value |
| :--- | :--- |
| Project | `{{PROJECT_NAME}}` |
| Repository directory | `{{REPO_DIR}}` |
| GitHub CLI (`gh`) | `{{GH_BIN}}` |
| Control binary | `{{CTL_BIN}}` |
| State directory | `{{STATE_DIR}}` |
| Worktree path | `{{STATE_DIR}}/worktrees/issue-<N>` |
| Branch pattern | `{{BRANCH_PREFIX}}issue-<N>` |
| Agent marker | `{{AGENT_MARKER}}` |
| Labels | approved=`{{LABEL_APPROVED}}`, in-progress=`{{LABEL_IN_PROGRESS}}`, pr-ready=`{{LABEL_PR_READY}}`, needs-human=`{{LABEL_NEEDS_HUMAN}}`, needs-human-review=`{{LABEL_NEEDS_HUMAN_REVIEW}}` |
| Quota floors | 5h=`{{MIN_QUOTA_5H}}`, weekly=`{{MIN_QUOTA_WEEKLY}}` |
| Verification command | `{{VERIFY_CMD}}` |
| Calendar blackout | {{BLACKOUT_CLAUSE}} |
| Project-local overrides | {{WORKER_SKILL_REF}} |

## Command-Execution & Permission Hygiene

1. **Always invoke `{{GH_BIN}}` directly as the first token** — never bare `gh`, and **never** chain `cd <worktree> && {{GH_BIN}} ...` (prefix chaining breaks `AccessGrants` prefix matching, and `/opt/homebrew/bin` may not be on `PATH`). Run `{{GH_BIN}}` from the repository root and pass `--head {{BRANCH_PREFIX}}issue-<N>` (or `--repo <owner>/<repo>`) instead.
2. **Always write PR, issue, and comment bodies to a scratch file and pass `--body-file <path>`** (for example, `<scratch-dir>/pr-<N>-body.md` or `<scratch-dir>/issue-<N>-comment.md`). **Never** pass inline `--body "..."` (especially with backticks, markdown, `$(...)`, or heredocs, which break `AccessGrants` prefix matching).
3. **Use standalone `git -C` commands** inside the isolated worktree (`git -C {{STATE_DIR}}/worktrees/issue-<N> ...`) rather than `cd ... && git ...`, and never use `GIT_EDITOR=...`, `-c core.editor=...`, or shell-chaining with env-var prefixes.

## One-Time GitHub Labels

Create these repository labels once if they do not exist yet:

```bash
{{GH_BIN}} label create "{{LABEL_APPROVED}}" --color "389863" --description "Approved for autonomous PR build" --force
{{GH_BIN}} label create "{{LABEL_IN_PROGRESS}}" --color "d4a017" --description "Autonomous issue worker active" --force
{{GH_BIN}} label create "{{LABEL_PR_READY}}" --color "6e5494" --description "Autonomous PR opened and tests passing" --force
{{GH_BIN}} label create "{{LABEL_NEEDS_HUMAN}}" --color "b60205" --description "No-op or blocked issue awaiting human triage" --force
{{GH_BIN}} label create "{{LABEL_NEEDS_HUMAN_REVIEW}}" --color "d93f0b" --description "PR requires human review or conflict resolution" --force
```

## 1. Pre-Flight (Quota & Optional Calendar Blackout)

- Scheduled runs enforce live Gemini 5h (`{{MIN_QUOTA_5H}}`) and weekly (`{{MIN_QUOTA_WEEKLY}}`) quota before launching an agent conversation via `review-panel-ctl gate` (`agy usage --json`, pinned in sidecar `config.env`).
- For manual `/goal` runs, check `~/.local/bin/agy usage` (or `--json`) before starting and defer if at or below the low-water mark.
- **Calendar blackout:** {{BLACKOUT_CLAUSE}}

## 2. Poll Approved GitHub Issues

1. Query open issues labeled `{{LABEL_APPROVED}}`, oldest first:
   ```bash
   {{GH_BIN}} issue list --state open --label "{{LABEL_APPROVED}}" --search "sort:created-asc" --json number,title,labels --limit 100
   ```
2. Sort ascending by `number` as a tiebreaker and skip any issue that already has `{{LABEL_IN_PROGRESS}}`, `{{LABEL_PR_READY}}`, or `{{LABEL_NEEDS_HUMAN}}`.
3. For each remaining candidate `#<N>`, check native GitHub **Blocked by** dependencies (GET only):
   ```bash
   {{GH_BIN}} api repos/{owner}/{repo}/issues/<N>/dependencies/blocked_by --jq '[.[] | select(.state == "open") | .number]'
   ```
   Skip `#<N>` if the returned array is non-empty (has an open blocker).
4. Pick the single oldest unblocked qualifying issue `#<N>`. If none qualify, for scheduled/automated sidecar runs call `{{CTL_BIN}} lifecycle --state done --origin auto` as a standalone final tool call (omit `--origin auto` or pass `--origin manual` for interactive `/goal` runs) and exit cleanly (`"No approved issues in queue."`, briefly noting any skipped blocked issue numbers).

## 3. Claim & Isolate in a Worktree

1. Guard against leftovers from an interrupted run before claiming:
   ```bash
   git fetch origin main
   git ls-remote --heads origin {{BRANCH_PREFIX}}issue-<N>
   git rev-parse --verify --quiet refs/heads/{{BRANCH_PREFIX}}issue-<N>
   test ! -e {{STATE_DIR}}/worktrees/issue-<N>
   {{GH_BIN}} pr list --state open --head {{BRANCH_PREFIX}}issue-<N> --json number,url
   ```
   If a local/remote `{{BRANCH_PREFIX}}issue-<N>` branch, worktree, or open PR already exists, **stop**, write a concise comment to a scratch file noting the existing branch/worktree/PR, post it via `{{GH_BIN}} issue comment <N> --body-file <scratch-path>`, do not overwrite or duplicate it, and (for scheduled/automated sidecar runs) call `{{CTL_BIN}} lifecycle --state done --origin auto` as a standalone final tool call.
2. Claim the issue:
   ```bash
   {{GH_BIN}} issue edit <N> --add-label "{{LABEL_IN_PROGRESS}}"
   ```
3. Read the full issue + all comments (including any triage spec and owner replies):
   ```bash
   {{GH_BIN}} issue view <N> --comments
   ```
4. Create an isolated git worktree off `origin/main` so the main checkout stays untouched on `main`:
   ```bash
   git worktree add -b {{BRANCH_PREFIX}}issue-<N> {{STATE_DIR}}/worktrees/issue-<N> origin/main
   ```
   *(Perform all file edits, builds, tests, commits, and pushes inside `{{STATE_DIR}}/worktrees/issue-<N>`. Never commit directly to `main`.)*

## 4. Implement, Test & Open PR

1. Follow the repository's `AGENTS.md` and `README.md`; project-local worker skill overrides: {{WORKER_SKILL_REF}} **Never** install sidecars, plugins, or deployment artifacts from an unmerged `{{BRANCH_PREFIX}}issue-<N>` branch.
2. Implement the requested change with focused unit tests inside `{{STATE_DIR}}/worktrees/issue-<N>`.
3. Verify inside `{{STATE_DIR}}/worktrees/issue-<N>`:
   ```bash
   {{VERIFY_CMD}}
   ```
4. Commit with a standalone imperative subject stating *what* changed + concise body explaining *what* and *why* (never `"Fix bug"`, `"Phase 1"`, or `"Address review feedback"`), and push `{{BRANCH_PREFIX}}issue-<N>` from the worktree:
   ```bash
   git -C {{STATE_DIR}}/worktrees/issue-<N> push -u origin {{BRANCH_PREFIX}}issue-<N>
   ```
5. Write the PR body to a scratch file (for example, `<scratch-dir>/pr-<N>-body.md`):
   ```markdown
   Closes #<N>

   ### Summary
   ...

   ### Verification
   - {{VERIFY_CMD}}

   {{AGENT_MARKER}}
   ```
   Then open the PR by invoking `{{GH_BIN}}` directly as the first token with `--head` and `--body-file` (never `cd <worktree> && {{GH_BIN}} ...` and never inline `--body`):
   ```bash
   {{GH_BIN}} pr create --head {{BRANCH_PREFIX}}issue-<N> --title '<concise title>' --body-file <scratch-dir>/pr-<N>-body.md
   ```
6. Update labels and register the PR for reactive feedback wakeups (uses `$ANTIGRAVITY_CONVERSATION_ID`):
   ```bash
   {{GH_BIN}} issue edit <N> --remove-label "{{LABEL_IN_PROGRESS}}" --add-label "{{LABEL_PR_READY}}"
   {{CTL_BIN}} pr-watch register --repo {{REPO_DIR}} --pr <PR_NUM> --issue <N> --worktree {{STATE_DIR}}/worktrees/issue-<N>
   ```

## 5. Addressing PR Feedback (Follow-Up Wakeups)

When woken by `pr-watcher` for new review comments, failing CI checks, or merge conflicts on PR `#<PR_NUM>`:

1. Verify `{{STATE_DIR}}/worktrees/issue-<N>` exists; if missing, recreate it from the existing branch:
   ```bash
   git fetch origin {{BRANCH_PREFIX}}issue-<N>
   git worktree add {{STATE_DIR}}/worktrees/issue-<N> {{BRANCH_PREFIX}}issue-<N>
   ```
<!-- Keep rebase-conflict instructions in sync with buildWakeupPrompt in internal/ctl/prwatch.go -->
2. Rebase onto `origin/main` before applying fixes using standalone `git -C` commands:
   ```bash
   git -C {{STATE_DIR}}/worktrees/issue-<N> fetch origin main
   git -C {{STATE_DIR}}/worktrees/issue-<N> rebase origin/main
   ```
   If rebase hits conflicts, resolve the conflicted files, check status, and continue with separate standalone commands staging only the resolved files (avoid `git add -A` on reused worktrees, and never use `GIT_EDITOR=...`, `-c core.editor=...`, or shell-chaining with env-var prefixes, which break `AccessGrants` prefix matching or get overridden by `GIT_EDITOR=false`):
   ```bash
   git -C {{STATE_DIR}}/worktrees/issue-<N> add -- <resolved-files>
   git -C {{STATE_DIR}}/worktrees/issue-<N> commit --no-edit
   git -C {{STATE_DIR}}/worktrees/issue-<N> rebase --continue
   ```
   If conflict resolution leaves an empty commit, run `git -C {{STATE_DIR}}/worktrees/issue-<N> rebase --skip`. If conflicts cannot be resolved cleanly, run `git -C {{STATE_DIR}}/worktrees/issue-<N> rebase --abort`, write a blocker comment to a scratch file and post it via `{{GH_BIN}} pr comment <PR_NUM> --body-file <scratch-path>`, and add the `{{LABEL_NEEDS_HUMAN_REVIEW}}` label (`{{GH_BIN}} issue edit <PR_NUM> --add-label "{{LABEL_NEEDS_HUMAN_REVIEW}}"`).
3. Inspect the new reviews/comments (`{{GH_BIN}} pr view <PR_NUM> --comments` and `{{GH_BIN}} api repos/{owner}/{repo}/pulls/<PR_NUM>/comments`) and failing checks (`{{GH_BIN}} pr checks <PR_NUM>`).
4. Make targeted fixes inside `{{STATE_DIR}}/worktrees/issue-<N>`, verify with `{{VERIFY_CMD}}`, commit with a descriptive imperative subject + body stating *what* changed and *why* (never `"Address review feedback"`), and push with `git -C {{STATE_DIR}}/worktrees/issue-<N> push --force-with-lease`.
5. **If proposing to defer requested work as out of scope:** open a follow-up GitHub issue labeled `{{LABEL_NEEDS_HUMAN}}` (never `{{LABEL_APPROVED}}`, so it is triaged before entering the build queue) **before** asking the reviewer to agree. Write the issue body to a scratch file containing context, a link to the originating PR `#<PR_NUM>` / issue `#<N>`, and why the work is being deferred, then invoke `{{GH_BIN}}` directly with `--body-file`:
   ```bash
   {{GH_BIN}} issue create --title '<concise title>' --label "{{LABEL_NEEDS_HUMAN}}" --body-file <scratch-dir>/followup-<PR_NUM>.md
   ```
   Cite the created issue number (`#<new>`) in your PR reply so `pr-reviewer` can verify it. Blocking findings (`REQUEST_CHANGES`) cannot be cleared unilaterally by deferral—even with a tracking issue, the reviewer must pause for explicit human sign-off (or you must fix the defect in this PR).
6. Write a concise summary reply ending with `{{AGENT_MARKER}}` to a scratch file and post it via `--body-file` (so the watcher ignores your own comment and `AccessGrants` prefix matching succeeds):
   ```bash
   {{GH_BIN}} pr comment <PR_NUM> --body-file <scratch-dir>/pr-<PR_NUM>-reply.md
   ```

## 6. No-Op, Blocked Handoff & Rate-Limit Recovery

- **No-op / already satisfied / invalid / blocked on human input** (concluding no PR should be opened, or blocked by ambiguity or unresolvable test failures):
  1. **Do not auto-close the issue.**
  2. Write an evidence comment explaining why no PR was opened to a scratch file and post it on `#<N>` via `{{GH_BIN}} issue comment <N> --body-file <scratch-dir>/issue-<N>-handoff.md`.
  3. Remove `{{LABEL_IN_PROGRESS}}` and `{{LABEL_APPROVED}}` first, then add `{{LABEL_NEEDS_HUMAN}}` in a separate call (splitting prevents `gh issue edit` from failing atomically and leaving both labels attached if `{{LABEL_NEEDS_HUMAN}}` has not been created yet):
     ```bash
     {{GH_BIN}} issue edit <N> --remove-label "{{LABEL_IN_PROGRESS}}" --remove-label "{{LABEL_APPROVED}}"
     {{GH_BIN}} issue edit <N> --add-label "{{LABEL_NEEDS_HUMAN}}"
     ```
  4. If no commits or PR were pushed, remove the temporary worktree and branch (`git worktree remove --force {{STATE_DIR}}/worktrees/issue-<N>` and `git branch -D {{BRANCH_PREFIX}}issue-<N>`); otherwise leave the worktree intact and note the branch in your comment.
  5. For scheduled/automated sidecar runs, mark the conversation `done` (`✅`) as a standalone final tool call when the `needs-human` sidecar is enabled (`roles.needs_human.enabled: true`) so the periodic archive sweep (`gate` / `pr-watch poll` / `pr-review-gate`) cleans it up once idle; otherwise use `--state waiting` (`💤`) so the handoff stays surfaced in the sidebar (omit `--origin auto` or pass `--origin manual` for interactive `/goal` runs). When `needs-human` is enabled it tracks its own conversation while the issue carries `{{LABEL_NEEDS_HUMAN}}`, and once `{{LABEL_APPROVED}}` is re-added the next `gate` tick starts a fresh worker conversation:
     ```bash
     {{CTL_BIN}} lifecycle --state done --origin auto
     ```
- **Transient quota / rate-limit error** (where retrying on a later run is desired):
  1. Remove only `{{LABEL_IN_PROGRESS}}` (`{{GH_BIN}} issue edit <N> --remove-label "{{LABEL_IN_PROGRESS}}"`) — keep `{{LABEL_APPROVED}}` so a future scheduled run can retry once quota recovers.
  2. Write a concise comment noting the transient error to a scratch file and post it on `#<N>` via `{{GH_BIN}} issue comment <N> --body-file <scratch-dir>/issue-<N>-retry.md`.
  3. If no commits or PR were pushed, remove the temporary worktree and branch (`git worktree remove --force {{STATE_DIR}}/worktrees/issue-<N>` and `git branch -D {{BRANCH_PREFIX}}issue-<N>`).
  4. For scheduled/automated sidecar runs, mark the conversation `done` (`✅`) as a standalone final tool call so the periodic archive sweep (`gate` / `pr-watch poll` / `pr-review-gate`) cleans it up once idle (omit `--origin auto` or pass `--origin manual` for interactive `/goal` runs):
     ```bash
     {{CTL_BIN}} lifecycle --state done --origin auto
     ```
