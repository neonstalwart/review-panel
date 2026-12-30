# Antigravity Conversation Lifecycle

Centralized protocol for tracking live `review-panel` workflow state, origin tagging, and safe auto-archiving on Antigravity IDE/App via `ConversationService` and the installed Go CLI (`~/.gemini/config/plugins/review-panel/bin/review-panel-ctl lifecycle`).

## Scope & Failure Handling

- **Antigravity surface only:** Strictly a no-op on `agy` TUI/CLI or whenever `ANTIGRAVITY_LS_ADDRESS` or `ANTIGRAVITY_CSRF_TOKEN` is unset or empty (and skips single-conversation updates when `ANTIGRAVITY_CONVERSATION_ID` is unset or empty). The target conversation ID is read strictly from `ANTIGRAVITY_CONVERSATION_ID` (no CLI override flag) so allowlisted sidecars cannot mutate other conversations.
- **Non-fatal & standalone:** Run title/tag/archive hooks as a standalone final tool call **after** all primary artifacts or state writes complete (never in parallel with artifact edits, which can cancel the hook) so `ConversationService` errors can never block or abort a review.
- **Sandbox handling:** Try in the standard sandbox first; if blocked (`HTTP 403`, `"Port ... not allowed for HTTP"`, or connection refused), retry **only** the `review-panel-ctl lifecycle` command outside the sandbox per the built-in `conversations` skill. Treat any remaining failure (unreachable `ConversationService`, timeout, HTTP error, or declined prompt) as non-fatal and proceed.
- **Permission scope:** When configuring sidecar or agent `access_grants`, allowlist only `<binary> lifecycle` (never the bare `review-panel-ctl` binary, which exposes broader subcommands).

## Title Prefix Format & Precedence

- **`review-panel:manual` conversations** use a two-slot leading prefix: `👤 <state-icon> <base-title>` (e.g., `👤 🟡 Review PR #42`) so interactive review chats stand out in the Antigravity sidebar.
- **`review-panel:auto` conversations** use a single-slot leading prefix: `<state-icon> <base-title>` (e.g., `🟡 Review PR #42`).
- Every review conversation carries at most **one** lifecycle state indicator (updated in place without stacking, duplicating `👤`, or clobbering unrelated emojis or base titles). Precedence top-to-bottom:

| Precedence | Canonical `--state` | Prefix | Meaning / Trigger | Auto-Archive Eligible? |
| :--- | :--- | :--- | :--- | :--- |
| 1 | `running` | `⏳` | Panel, `iterate`, or `publish` actively running; no user action needed. | No |
| 2 | `clarify` | `❓` | Awaiting user answers to unresolved `❓ Question` findings or scope/intent ambiguity via `ask_question`. | No |
| 3 | `approval` | `✋` | Awaiting explicit user confirmation for a side-effecting action (e.g., PR `publish` dry-run). | No |
| 4 | `caution` | `🔴` | Unpublished `Request changes`, `Critical`/`High` risk, or `🔴 At risk` sweep (including unpublished unresolved/`Deferred` risk). | No |
| 5 | `degraded` | `⚠️` | Degraded panel (`Incomplete` / missing persona; wins over `warning`/`clean`/`done`). | No |
| 6 | `warning` | `🟡` | Unpublished `Comment` (any unresolved finding), `Medium` risk, `🟡 Needs attention` sweep, or unpublished unresolved/`Deferred` `blocker`/`high` finding. | No |
| 7 | `waiting` | `💤` | Paused awaiting external action (e.g., published `Comment` / `Request changes` awaiting author response, CI, or next automated poll, or `agent:needs-human` handoffs when `roles.needs_human.enabled` is `false`; alias `idle-external`). | No |
| 8 | `clean` | `🟢` | `Approve` (0 unresolved findings, ready to approve & merge) or `🟢 Healthy` sweep (complete panel only). | No (stays open) |
| 9 | `done` | `✅` | Merged, explicitly finished (all findings `Resolved`/`Dismissed`, 0 unresolved risk), or an automated `issue-worker` terminal exit (empty-queue exit, quota/blackout deferral, or `agent:needs-human` handoff when `roles.needs_human.enabled` is `true`). | Yes (`review-panel:auto` only; swept automatically by `gate`, `pr-watch poll`, and `pr-review-gate`) |

After publishing a `Comment` or `Request changes` review to GitHub (awaiting author response, CI, or the next automated poll — no user action needed), transition the conversation to `💤` (`waiting`, alias `idle-external`, explicitly non-archivable) by passing `--state waiting` alone (not combined with `--state caution`/`warning`, which outrank `waiting`) rather than keeping it in active `🔴`/`🟡`/`✋` or transitioning to `✅`; flip back to `⏳` (`running`) when Round 2+ begins. Unpublished local reviews with remaining unresolved/`Deferred` risk keep their `🔴`, `⚠️`, or `🟡` state. A zero-finding `Approve` on an open PR stays `🟢` (`clean`, unarchived) so the user can approve/merge; transition to `✅` (`done`) only after merge or explicit completion with zero unresolved risk remaining.

## Clarification-Pause Protocol (`❓`)

- **When to pause / present questions:** Applies to both interactive Antigravity conversations and unattended `review-panel-pr-reviewer` runs whenever:
  - Step 1–2 has genuine target, scope, or trade-off ambiguity, **or**
  - Synthesized review results (or `iterate` follow-ups) contain any unresolved `❓ Question` finding or blocking/clarifying question that requires user input.
- **When NOT to pause:** Never in headless terminal runs without an interactive Antigravity conversation (such as `agy` CLI/TUI).
- **Precedence & auto-archive protection:** Because `clarify` (precedence 2) outranks `approval`, `caution`, `degraded`, `warning`, `waiting`, `clean`, and `done`, never overwrite `❓` with a lower-precedence final state when ending a turn to wait for user answers (and never auto-archive a `❓` conversation).
- **Distinction from `✋`:** `❓` is for open questions requiring user input (scope/intent ambiguity or unresolved `❓ Question` findings); `✋` is strictly for confirming side-effecting actions (e.g., GitHub PR `publish` dry-run confirmation).
- **Flow on Antigravity:**
  1. Set prefix to `❓` (`--state clarify`, plus `--origin auto` in automated runs) before ending the turn.
  2. Present the open question(s) via `ask_question` (2–4 concise options with a `(Recommended)` default, or plain text when open-ended).
  3. End the turn to wait for user answers without overwriting `❓` with a lower-precedence state or auto-archiving.
  4. On user reply, flip prefix back to `⏳` (`--state running`), process the answers, and transition to the resulting state.

## Tag Taxonomy & Discovery

- Every review conversation carries the root tag `"review-panel"` plus one origin tag:
  - `"review-panel:manual"` — interactive user-started review conversations (added to `annotations.tags` on the first lifecycle hook, merging with and preserving all existing tags).
  - `"review-panel:auto"` — automated review conversations (set via `CreateConversation` `tags` in `metadata.tags` and/or `annotations.tags`).
- Existing `annotations.tags` are always preserved in order. `"review-panel:manual"` always wins over `"review-panel:auto"` and is never downgraded.
- If the required tags are already present across `metadata.tags` and `annotations.tags`, `annotations.tags` is omitted from `UpdateConversation`.

## Auto-Archive Rules

- **Auto-archive on idle (`done` / `✅`):** When an eligible idle `review-panel:auto` conversation transitions to `done` (`✅`), archive it by setting `annotations.archived: true` (unless `--no-auto-archive` is passed for an intermediate update). Active conversations (`RUN_STATE_RUNNING` or `RUN_STATE_CANCELLING`) are never self-archived inline so the in-flight turn is not canceled; they are archived by a subsequent `--archive-sweep` once idle. Conversations in `clean` (`🟢`) stay open so the user can review, approve, and merge.
- **Protected (never auto-archived):**
  - `annotations.pinned: true` or `annotations.starred: true`
  - Any state other than `done` (`⏳`, `❓`, `✋`, `🔴`, `⚠️`, `🟡`, `💤`, `🟢`), stacked prefixes containing a higher-precedence icon, or conversations without a leading lifecycle prefix
  - Active conversations (`RUN_STATE_RUNNING` or `RUN_STATE_CANCELLING`) during inline sync or `--archive-sweep`
  - All `"review-panel:manual"` and untagged conversations (never match by emoji or title alone)
- **Archive sweep (`--archive-sweep`):** Paginates `ListConversations` (`pageSize: 100`, `includeArchived: false`, without a server-side `tags` filter so conversations tagged only in `annotations.tags` are discovered) and archives any idle, unpinned, unstarred `"review-panel:auto"` conversation in `✅` (`done`). Invoked both inline on lifecycle transitions and periodically by `review-panel-pr-reviewer` / `review-panel-ctl`.

## Command Reference

Invoke `$REVIEW_PANEL_CTL_BIN` when set (e.g., inside `review-panel-pr-reviewer` sidecars), otherwise the installed plugin binary via one prefix-matchable command:

```bash
~/.gemini/config/plugins/review-panel/bin/review-panel-ctl lifecycle [--state <state>] [--origin <manual|auto>] [--fallback-title "<safe label>"] [--no-auto-archive] [--archive-sweep] [--project-id <id>] [--dry-run] [--json]
```

Common transitions:

- Start / resume manual review: `--state running` (defaults origin to `manual` if untagged)
- Start automated PR review: `--state running --origin auto`
- Wait for user answers (scope/intent ambiguity or unresolved `❓ Question` findings): `--state clarify` (add `--origin auto` in automated PR reviews)
- Wait for PR publish confirmation: `--state approval`
- Waiting on external action (published `comment` / `request-changes` awaiting author/CI): `--state waiting --archive-sweep`
- Complete / sync artifact tier: `--state <caution|degraded|warning|waiting|clean|done> --archive-sweep`
- Periodic sweep only: `--archive-sweep`

Fallback title rule: `--fallback-title` is used only when both `annotations.title` and `state.summary` are empty. Restrict values to `[A-Za-z0-9 .:_/#-]+` (e.g., `Review: PR #42`, `Audit: review-panel`), omit it for untrusted PR text, and never write a bare emoji with no base title.
