# Surface Adapter: GitHub PR Review

Publishes confirmed findings from an existing review to a GitHub pull request using `review-panel-ctl pr-review-submit` (in managed reviewer sidecars) or `gh` (in standalone ad-hoc reviews).

## Hard Safety Rules
1. **Never auto-publish:** Only invoke this flow when the user explicitly requests publishing a PR review.
2. **Confirm ambiguous or risky posts:** If the user's chat instruction already explicitly names what to publish (e.g., `"post all findings"`, `"publish F1, F2"`, or `"approve"` on a zero-finding review) and `headRefOid` matches with no unexpected verdict downgrade, treat it as confirmation and proceed straight to Step 4 (no extra dry-run turn). Otherwise—when the scope is ambiguous, the head commit is stale, or a self-authored PR requires downgrading `APPROVE`/`REQUEST_CHANGES` to `COMMENT`—display the Step 3 dry-run preview (PR URL, `headRefOid`, review event, inline comments, and top-level body) and wait for **explicit user confirmation** before executing Step 4.
3. **Never publish dismissed or resolved findings:** Only include findings explicitly named by the user or marked `Approved to publish` in the current review.
4. **Mandatory secret redaction:** Never include unredacted API keys, tokens, private keys, or real secret/calendar IDs in inline comments or `body`.
5. **Never combine `APPROVE` with findings or inline comments:** Either publish `APPROVE` cleanly with zero inline `comments[]` and no unresolved findings in `body`, or publish `COMMENT` / `REQUEST_CHANGES` with the findings/nits.

## Comment Content & Style

- Write every inline comment (`comments[].body`) and top-level review `body` as direct, natural review feedback—like a human reviewer would write without this process.
- Omit all review-process metadata from posted GitHub text:
  - No finding IDs (`F1`, `F2`, ...).
  - No severity labels, badges, or emojis (`blocker`, `[High]`, `🔴 Blocker`, `medium`, `low`, `question`).
  - No review rounds or revision numbers (`Round 2/5`, `Rev 2`).
  - No confidence scores (`High conf`, `Med conf`).
  - No persona or panel names (`Arch/Sec`, `Correctness`, `Readability/Maint`, `review-panel`).
  - No `diff_scope` tags (`in-diff`, `adjacent`, `pre-existing`).
  - No raw schema labels (`Claim:`, `Evidence:`, `Impact:`, `Suggested fix:`).
- Lead with the concrete issue or question, explain why it matters concisely, and suggest a specific fix (or GitHub `suggestion` block) in plain prose.
- Aim for **3 tight sentences** per inline comment (issue → why it matters → specific fix/suggestion); split multi-paragraph explorations or hypothetical alternatives unless strictly needed to decide.
- Keep `F#` finding IDs strictly in the local Step 3 dry-run preview shown to the user—never inside posted `comments[].body` or `body`.

## Step 1: Resolve Parameters & Preflight PR State

1. In standalone ad-hoc `gh` reviews, preflight `command -v gh` and `gh auth status`. *(Skip `gh auth status` and `gh api user` in managed reviewer sidecars, which use `REVIEW_PANEL_CTL_BIN` and may act as a GitHub App bot.)*
2. Determine target PR (`{owner}/{repo}` matching `^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$` and numeric `<N>` matching `^[0-9]+$`) and desired action:
   - `REQUEST_CHANGES`, `COMMENT`, or `APPROVE`. Do not create `PENDING` draft reviews on GitHub for iteration—refine finding wording in the local review artifact (with clickable commit blob line links) before publishing directly. Note: GitHub rejects `REQUEST_CHANGES`/`APPROVE` on **self-authored PRs** with HTTP 422. In standalone `gh` reviews, when `author.login` matches the authenticated `gh` user, default to `COMMENT` and note it in the dry-run preview. In managed reviewer sidecars, always pass the true semantic verdict (`approve` / `comment` / `request-changes`) to `pr-review-submit --verdict` so Go performs the wire-level `COMMENT` downgrade automatically while preserving agent-marker semantics on clean self-authored PRs.
   - **Verdict selection** (aligned with [orchestrator.md](../orchestrator.md)):
     - `REQUEST_CHANGES`: strictly for merge-blocking `Critical` / `High` defects — any approved `blocker` finding, or `2+` high-confidence `in-diff` `high` findings (security, correctness, data-loss, or broken-contract bugs) when the PR is not self-authored. Do not use `REQUEST_CHANGES` for nits, polish, hardening suggestions, or non-blocking test-coverage gaps.
     - `COMMENT` (default): for any other approved findings (`1` `high`, `high` only in `adjacent`/`pre-existing` scope, `medium`, `low`, or `question` — including nits, polish, hardening suggestions, and non-blocking suggestions), degraded panels, or self-authored PRs.
     - `APPROVE`: only when the panel is complete and zero unresolved findings or inline comments are attached.
     Use this event directly for explicit scope-only requests that skip the preview (unless a self-authored PR forces downgrading `APPROVE`/`REQUEST_CHANGES` to `COMMENT`, in which case fall back to Step 3); when proposing a Step 3 preview, let the user override before confirmation.
3. Run read-only preflight with explicit `-R "{owner}/{repo}"` scoping:
   - `gh pr view -R "{owner}/{repo}" <N> --json number,url,state,headRefOid,baseRefName,headRefName,author`
   - `gh api user --jq .login` *(standalone `gh` reviews only, to detect self-authored PRs before selecting `event`)*
   - `gh pr diff -R "{owner}/{repo}" <N>`
4. **Staleness check:** Compare live `headRefOid` with the `headRefOid` recorded when the review ran. If they differ (or the PR is closed/merged), **stop and warn the user** before mapping comments; offer to re-verify affected findings on the new head commit.

## Step 2: Map Findings to Diff Hunks vs. Top-Level Body

Parse `gh pr diff -R "{owner}/{repo}" <N>` to collect valid **right-side (`+` / context) line numbers** inside each file's `@@ ... +start(,count)? @@` hunks (when `,count` is omitted, `count = 1`; `+0,0` deleted-file hunks have zero `RIGHT` lines):
- **Inline comment eligible:** Finding cites a file present in the diff AND its target `line` (and optional `start_line`) falls strictly within a single `+` / context hunk on the `RIGHT` side:
  - Single line: `{"path": "<path>", "line": <end>, "side": "RIGHT", "body": "<direct, natural review comment stating the issue, why it matters, and suggested fix — no finding IDs, severity tags, review rounds, or process metadata>"}`
  - Multi-line (standalone `gh api` reviews only, and only if both `start_line` and `line` are in the same hunk and `start_line < line`): add `"start_line": <start>, "start_side": "RIGHT"`. *(In managed sidecars, `pr-review-submit --comments-file` decodes into `PullReviewCommentInput`, which currently supports single-line comments only — `path`, `line`, `side`, `body`. Place multi-line feedback or multi-line suggestion blocks in `body` instead.)*
- **Body-only findings:** Any approved finding on deleted (`LEFT`-only) lines, outside diff hunks, `pre-existing` outside changed files, or `repo-wide` MUST go into the top-level `body` as natural prose or bullets citing the relevant file/line—without `F#` IDs, severity tags, or process headings (never send out-of-hunk lines in `comments[]`, which causes GitHub HTTP 422).

## Step 3: Present Dry-Run Preview (When Required)

When confirmation is still needed (ambiguous scope, stale `headRefOid`, or unexpected verdict downgrade), show the user:
- **PR:** `<url>` (`{owner}/{repo}#<N>` @ short 7-char `<headRefOid>`)
- **Action / Event:** `<COMMENT | REQUEST_CHANGES | APPROVE>`
- **Findings (`comments[]` & body):** 1-line list of `F# -> path:line (inline | body) — <concise title>` *(local preview only; `F#` is omitted from posted GitHub text)*
- **Verbatim payload:** Show the exact `body` and inline `comments[].body` inline when scope is ambiguous, `headRefOid` is stale, the verdict is downgraded, or the surface does not support collapsible Markdown (e.g., terminal TUI/CLI). On Antigravity otherwise, collapse inside `<details><summary>Full comment text</summary>` (with blank lines inside the block) so the preview stays scannable.

On Antigravity, set the conversation lifecycle prefix to `✋` (`--state approval`) via [conversation-lifecycle.md](../conversation-lifecycle.md) before ending the turn (non-fatal; no-op on `agy` TUI/CLI).

Ask for explicit confirmation (e.g., `"Confirm posting this review to PR #<N>?"`). **Stop and wait.**

## Step 4: Execute Only After Explicit Request or Confirmation

1. On Antigravity, flip the conversation lifecycle prefix to `⏳` (`--state running`) via [conversation-lifecycle.md](../conversation-lifecycle.md) before posting (non-fatal; no-op on `agy` TUI/CLI).
   - **Managed reviewer sidecars (active managed reviewer run where `REVIEW_PANEL_CTL_BIN` is provided for this project — typically `~/.gemini/config/sidecars/<project>-pr-reviewer/review-panel-ctl`):** **Never** fall back to `python3 -c` or raw `gh api --method POST repos/{owner}/{repo}/pulls/<N>/reviews` — managed sidecar permissions deny raw review API writes so auth, `commit_id` anchoring, self-authored `COMMENT` downgrades, and reviewer/agent markers are enforced in Go. Write the review `body` (and optional single-line inline `comments` JSON array matching `[{"path": "...", "line": 42, "side": "RIGHT", "body": "..."}]`) as regular non-symlink files (`<= 256 KiB` each) in `<REPO_DIR>/<STATE_DIR>/review-scratch/` (default `.review-panel-ctl`, or `.review-panel` for `review-panel`; `PR_REVIEW_SCRATCH_DIR` and the conversation `scratch/` directory are also accepted when `ANTIGRAVITY_APP_DATA_DIR` and `ANTIGRAVITY_CONVERSATION_ID` are set) and submit via:
     ```bash
     <REVIEW_PANEL_CTL_BIN> pr-review-submit --repo <REPO_DIR> --pr <N> --head-sha <headRefOid> --round <k> --verdict <approve|comment|request-changes> --body-file <path> [--comments-file <path>] [--confirm-interactive] --json
     ```
     - `<REPO_DIR>` is the project repository root; `--round` defaults to `1`.
     - Pass `--confirm-interactive` for interactive publishing whenever `PR_REVIEW_MODE=artifact` or legacy `PR_REVIEW_MODE=draft` and the user explicitly requested/confirmed publishing in chat (omitting it fails in `artifact` mode with `PR_REVIEW_MODE=artifact prohibits posting GitHub reviews`, and in legacy `draft` mode creates or defers to a `PENDING` draft review instead of publishing directly).
     - Pass the true semantic verdict (`approve` / `comment` / `request-changes`) to `--verdict`; `pr-review-submit` handles the wire-level `COMMENT` downgrade on self-authored PRs automatically while preserving agent-marker semantics, and rejects `--verdict approve` when `--comments-file` has inline comments.
     - `--body` and `--body-file` are mutually exclusive; prefer `--body-file` for multi-line markdown.
   - **Standalone ad-hoc reviews (not a managed reviewer sidecar run):** Build the payload JSON (`commit_id`, `event`, `body`, `comments`) using structured serialization (`jq -n` or `python3` `json.dumps` — never hand-escaped shell strings) and pipe directly via stdin (no predictable `/tmp` file):
     ```bash
     gh api --method POST "repos/{owner}/{repo}/pulls/<N>/reviews" --input -
     ```
2. Print the returned review `html_url` (and `state`), and update the Antigravity review artifact (if one exists) per [antigravity-artifact.md](./antigravity-artifact.md) to mark published findings as `Published` and refresh the banner and revision log. Then sync the conversation lifecycle prefix and run `--archive-sweep` as a standalone final tool call per [conversation-lifecycle.md](../conversation-lifecycle.md): use `💤` (`waiting`, non-archivable) after publishing a `COMMENT` or `REQUEST_CHANGES` review awaiting external action (author response/CI; flip back to `⏳` when Round 2+ begins), keep unpublished/degraded reviews with remaining active risk at `🔴` / `⚠️` / `🟡`, use `🟢` (`clean`) for a zero-finding `APPROVE` (complete panel, 0 unresolved findings; stays open until merged or explicitly finished), and reserve `✅` (`done`, auto-archive eligible for `review-panel:auto`) for merged or explicitly completed reviews with zero unresolved risk remaining.
3. **Failure handling:** If `pr-review-submit` or GitHub returns an error or HTTP 422 (for example, invalid `line`/hunk mismatch, missing `--confirm-interactive` in `artifact` mode, or `REQUEST_CHANGES`/`APPROVE` on a self-authored PR), do **not** bypass `pr-review-submit` with raw `gh api`, blindly retry, or mutate the diff; on Antigravity, perform a non-fatal lifecycle sync back from `⏳` to the review's unresolved state (`caution`/`degraded`/`warning`, or `approval`/`clarify` while awaiting the user's recovery choice) before ending the turn, report the exact error and failing comment, and offer to move that comment into `body`, switch `event` to `COMMENT`, or refresh the diff.
