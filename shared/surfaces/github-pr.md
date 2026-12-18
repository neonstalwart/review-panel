# Surface Adapter: GitHub PR Review

Publishes confirmed findings from an existing review to a GitHub pull request using `gh`.

## Hard Safety Rules
1. **Never auto-publish:** Only invoke this flow when the user explicitly requests publishing/drafting a PR review.
2. **Mandatory dry-run confirmation:** Always display the exact payload preview (PR URL, `headRefOid`, review event, inline comments, and top-level body) and wait for **explicit user confirmation** before executing `gh api ... POST`.
3. **Never publish dismissed or resolved findings:** Only include findings explicitly named by the user or marked `Approved to publish` in the current review.

## Step 1: Resolve Parameters & Preflight PR State

1. Determine target PR (`{owner}/{repo}` and PR number `N`) and desired action:
   - `REQUEST_CHANGES`, `COMMENT`, `APPROVE`, or `PENDING` (draft review — omit `"event"` from JSON payload).
   - Default to `COMMENT` (or `REQUEST_CHANGES` if any approved finding is `blocker`) only when proposing the dry-run preview; let the user override before confirmation.
2. Run read-only preflight:
   - `gh pr view <N> --json number,url,state,headRefOid,baseRefName,headRefName`
   - `gh pr diff <N>`
3. **Staleness check:** Compare live `headRefOid` with the `headRefOid` recorded when the review ran. If they differ (or the PR is closed/merged), **stop and warn the user** before mapping comments; offer to re-verify affected findings on the new head commit.

## Step 2: Map Findings to Diff Hunks vs. Top-Level Body

Parse `gh pr diff <N>` to collect valid **right-side (`+` / context) line numbers** inside each file's `@@ ... +start,count @@` hunks:
- **Inline comment eligible:** Finding cites a file present in the diff AND its target `line` (and optional `start_line`) falls strictly within a single `+` / context hunk on the `RIGHT` side:
  - Single line: `{"path": "<path>", "line": <end>, "side": "RIGHT", "body": "<concise comment with severity, claim, evidence, fix>"}`
  - Multi-line (only if both `start_line` and `line` are in the same hunk and `start_line < line`): add `"start_line": <start>, "start_side": "RIGHT"`.
- **Body-only findings:** Any approved finding on deleted (`LEFT`-only) lines, outside diff hunks, `pre-existing` outside changed files, or `repo-wide` MUST go into a `### General / Outside-Diff Findings` section inside the top-level `body` (never send out-of-hunk lines in `comments[]`, which causes GitHub HTTP 422).

## Step 3: Present Mandatory Dry-Run Preview

Show the user:
- **PR:** `<url>` (`{owner}/{repo}#<N>`)
- **Commit (`commit_id`):** `<headRefOid>`
- **Action / Event:** `<COMMENT | REQUEST_CHANGES | APPROVE | PENDING (draft)>`
- **Inline comments (`comments[]`):** list each `F# -> path:line (side: RIGHT)` with its comment text
- **Body-only findings:** list `F#` IDs included in `body`
- **Exact top-level `body`:** verbatim Markdown

Ask for explicit confirmation (e.g., `"Confirm posting this review to PR #<N>?"`). **Stop and wait.**

## Step 4: Execute Only After Explicit Confirmation

1. Write the payload JSON (`commit_id`, optional `event`, `body`, `comments`) to `/tmp/pr-review-<N>.json`.
2. Run:
   ```bash
   gh api --method POST "repos/{owner}/{repo}/pulls/<N>/reviews" --input "/tmp/pr-review-<N>.json"
   ```
3. Clean up `/tmp/pr-review-<N>.json`.
4. Print the returned review `html_url` (and `state`), and update the Antigravity review artifact (if one exists) to mark published findings as `Published`.
5. **Failure handling:** If GitHub returns HTTP 422 (for example, invalid `line` or hunk mismatch), do **not** blindly retry or mutate the diff; report the exact error and failing comment, and offer to move that comment into `body` or refresh the diff.
