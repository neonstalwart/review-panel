# Surface Adapter: Antigravity Artifact

Use this renderer when running inside Antigravity IDE/App where the interactive artifact pane is available.

## Output Target & Living Artifact Contract
Write a user-facing Markdown artifact to:
`<appDataDir>/brain/<conversation-id>/review-<slug>.md`
with `ArtifactMetadata`:
- `UserFacing: true`
- `RequestFeedback: false`
- `Summary`: 2–3 lines reflecting the current target, Verdict/Health, **active action-queue** counts, and any unresolved `Published`/`Deferred` `blocker`/`high` findings.

Choose `<slug>` from the target and strictly sanitize to `[a-z0-9-]+` (strip `/`, `..`, and whitespace; e.g., `pr-42`, `uncommitted-diff`, `main-head`, `codebase-sweep`, `architecture-doc`).

Maintain **one living artifact per target**: on `iterate` or `publish`, update the existing `review-<slug>.md` in place rather than creating duplicate files. Keep top-of-file triage sections synced to current actionable state; record historical outcomes and revision history inside the collapsed **Audit Trail** at the bottom.

On initial artifact creation (`Rev 1`) and every subsequent `iterate` or `publish` update, sync the current Antigravity conversation lifecycle state and title prefix per **Conversation Lifecycle Sync** below (Antigravity surface only; non-fatal if unavailable).

## Visual & Density Conventions

### Verdict / Health Alert Banner
Place **one** GFM alert immediately below the compact metadata strip (and mirror its tier icon via **Conversation Lifecycle Sync** — unless unresolved `❓ Question` findings or blocking/clarifying questions await user input via `ask_question`, in which case the conversation title prefix overrides to `❓` / `--state clarify`). Evaluate rules top-to-bottom from the **unresolved risk set** and use the **first** match:
1. `> [!CAUTION]` (title prefix `🔴`) — `Request changes`, `Critical`/`High` risk, or `🔴 At risk` sweep (wins even when degraded; include a `⚠️ Degraded panel: <missing persona>` line inside the banner).
2. `> [!IMPORTANT]` (title prefix `⚠️`) — Degraded panel (`Incomplete` / missing persona; forbids `🟢 Tip` banner, `🟢` title prefix, `Approve`, and `🟢 Healthy`).
3. `> [!WARNING]` (title prefix `🟡`) — `Comment` (any unresolved finding), `Medium` risk, `🟡 Needs attention` sweep, or any unresolved `Published`/`Deferred` `blocker` or `high` finding.
4. `> [!TIP]` (title prefix `🟢`) — `Approve` (0 unresolved findings) or `🟢 Healthy` sweep (only when the panel is complete and no unresolved finding blocks approval).

Use readable, compact lines inside the banner:
- For **Template A** (change reviews), put **Verdict**, **Risk**, and **Action** on separate lines using Markdown hard breaks (`  ` two trailing spaces) or separate `>` lines (Template B keeps `**Overall Health:**` alone):
  - `**Verdict:** <Verdict>`
  - `**Risk:** <Risk>`
  - `**Action:** <Needs fixes | Publish & wait | Answer questions | Waiting on author/CI | Merge as-is>` — pick `Answer questions` when unresolved `❓` items await user input, `Needs fixes` for local/unpublished `Request changes` or degraded panels requiring re-run, `Publish & wait` for unpublished `Comment` findings ready to post on a PR, `Waiting on author/CI` after publishing `Comment`/`Request changes`, and `Merge as-is` only for a complete, zero-finding `Approve`.
- Put a blank `>` line between the verdict/risk/action (or health) lines and the severity count chips.
- Render non-zero active counts as backticked icon chips (`` `1 🔴 Blocker` · `2 🟠 High` ``); omit zero counts or write `No active findings`.

### Icons, Persona Tags & Status Sets
- **Severity:** `🔴 Blocker` · `🟠 High` · `🟡 Medium` · `🔵 Low` · `❓ Question`
- **Sweep Health:** `🟢 Healthy` · `🟡 Needs attention` · `🔴 At risk`
- **Personas (short tags):** `Arch/Sec` · `Correctness` · `Readability/Maint` *(matching [tui-cli.md](./tui-cli.md))*
- **Icon consistency & prose rule:** Use severity and health icons consistently wherever severities or ratings appear (headings, tables, checklists, and prose). Never drop raw GFM alert tokens (`[!CAUTION]`, `[!WARNING]`, `[!TIP]`, `[!IMPORTANT]`) into body prose — they only render at the start of a blockquote; refer to them with readable labels/icons instead (e.g., `🔴 Caution banner`, `🟡 Warning banner`, `🟢 Tip banner`, `🟣 Important banner`).
- **Status sets:**
  - **Action queue** (`Open`, `Approved to publish`): drives `Action Checklist` / `Prioritized Roadmap`, `Active Findings`, and active count chips.
  - **Unresolved risk set** (`Open`, `Approved to publish`, `Published`, `Deferred`): drives Verdict, Risk, banner tier, and `Health Scorecard`.
  - **Closed** (`Resolved`, `Dismissed`): clears risk.
  - On update, `Resolved`, `Published`, `Deferred`, and `Dismissed` move out of `Active Findings` into `Audit Trail → Closed & Deferred Findings`.

### Side-Pane & Decision-Inbox Density Rules
- **Compact, linked header line:** Use one compact metadata line under H1 (short 7-char SHA, not 40-char; omit static 3-persona names and extra `**Review Metadata:**` lines). **Link every identifier where a URL exists** (e.g., `[owner/repo#84](https://github.com/owner/repo/pull/84)` and `[a1b2c3d](https://github.com/owner/repo/commit/<fullSHA>)` for PRs/commits). Put full SHAs and prior review URL lists inside `Audit Trail → Coverage & Scope Notes`.
- **Zero-noise counts & empty sections:** Omit zero-count severities from the active count strip, or write `No active findings`. On any review, sweep, or revision with `0` active findings, omit `Action Checklist` and `Active Findings` rather than emitting empty `"No active ..."` blocks.
- **No duplicate triage lists:** Go straight from the summary to `Active Findings` (no separate `Triage Overview` table or `Jump List`). Omit `Action Checklist` when there are `≤ 5` active findings and no cross-cutting multi-finding action groups.
- **Clickable line links everywhere:** Emit clickable line links **everywhere a file/line is cited**—in finding headers, `Evidence`, `Impact`, `What's Working Well`, and `Audit Trail`—never bare `file.go:51` text when a link is possible. Priority order: (1) for GitHub PR reviews (`scope: pr` / `review-pr-<N>.md`), always emit GitHub commit blob links (`[file.go#L12-L24](https://github.com/<owner>/<repo>/blob/<headRefOid>/<path>#L<start>-L<end>)`, or `#L<line>` for a single line); (2) for local `diff`/`range`/`files`/`sweep` reviews matching the workspace ref, emit `file://` basename links (`[file.go#L12-L24](file:///abs/path/file.go#L12-L24)`); (3) otherwise emit plain repo-relative `path/to/file:line-range` per [finding-schema.md](../finding-schema.md). Disambiguate colliding basenames with `parent/basename` (e.g., `code-review/SKILL.md#L12`).
- **Decision-first cards (bulleted Problem + Fix visible, proof/comment/metadata collapsed):**
  - Start every finding title and visible summary with the **concrete symptom or outcome** in plain English (keep regexes, function signatures, and long line proofs inside `<details>`).
  - For `🔴 Blocker`, `🟠 High`, and `🟡 Medium` active findings, keep the left edge scannable with a tight bulleted layout: heading, minimal metadata line (**severity + clickable location**, append `· Approved to publish` only if not `Open`), then an optional question bullet followed by problem and fix:
    - **❓ Question:** *(optional; only when an unresolved question blocks or shapes this finding)* 1-line question or assumption to confirm (also surfaced via `ask_question` before ending the turn).
    - **Problem:** 1–2 plain-English sentences stating the concrete defect or risk.
    - **Fix:** 1-line specific remediation.
  - Collapse **Evidence** (with clickable line links), **Impact**, **Proposed comment** (for PR reviews: the exact natural GitHub review prose formatted as a Markdown blockquote with no `F#`, severity tags, or schema jargon), and optional **Trade-off / Counter-argument** inside a **single** `<details><summary>Details — Evidence, Impact & Comment</summary>` block (avoid nested `<details>`). Omit internal metadata rows (`conf`, `diff_scope`, persona tags, `Open` status) from these cards. Use natural review labels rather than raw schema jargon (`Claim`, `Counter-Argument`, `diff_scope`).
  - Only emit a standalone `### ❓ Open Questions` section for unresolved questions not tied to an existing finding (do not bury them inside collapsed polish), **and** present all unresolved questions (attached or standalone) via `ask_question` before ending the turn (setting conversation state to `clarify` / `❓`). Group only active `🔵 Low` polish nits (and non-blocking/already-asked questions) inside one collapsed `<details>` block as compact 1–2 line entries retaining `conf` and persona short tag.
- **GFM `<details>` spacing:** Always leave a blank line after `</summary>` and before `</details>` so Markdown renders cleanly inside collapsible blocks.
- **Secret redaction:** Per [finding-schema.md](../finding-schema.md), never emit unredacted API keys, tokens, private keys, or real secret/calendar IDs in **Evidence** or anywhere in the artifact; cite only `file:line`, symbol/key name, and a redacted placeholder (e.g., `AKIA...[REDACTED]`).

## Template A: Change Review (`diff`, `range`, `pr`, `files`)

````markdown
# Review: <Target Title>

`<code | doc>` · `<diff | range | pr | files>` · [`owner/repo#N`](https://github.com/owner/repo/pull/N) @ [`shortSHA`](https://github.com/owner/repo/commit/<fullSHA>) · Updated `<YYYY-MM-DD HH:MM TZ>` · `Rev <N>`

> [!CAUTION]
> **Verdict:** `<Verdict>`  
> **Risk:** `<Risk>`  
> **Action:** `<Needs fixes | Publish & wait | Answer questions | Merge as-is>`
>
> `1 🔴 Blocker` · `2 🟠 High` · `1 🟡 Medium` *(omit zero counts; write `No active findings` if 0)*
>
> *(Include when applicable: `⚠️ Degraded panel: <missing persona>` and/or `⚠️ Unresolved <Published|Deferred> risk: F1 (blocker)`)*

<1–2 sentences: what changed, what matters most for the decision, and any degraded-panel warning.>

## Action Checklist
<!-- Omit section when the action queue is empty, or when ≤ 5 ungrouped active findings are already listed in Active Findings. -->
- [ ] **<Concrete action>** (`F1`, `F2`) — <expected outcome>
- [ ] ...

## Active Findings
<!-- Omit section when empty; omit empty severity sub-groups. -->

### 🔴 Blockers
<!-- Also use ### 🟠 High and ### 🟡 Medium; omit empty groups. -->

#### `F1` — <Concise imperative title>
`🔴 Blocker` · [file.go#L12-L24](file:///abs/path/file.go#L12-L24) *(append `· Approved to publish` only if not `Open`)*
- **❓ Question:** *(omit if none; also present via `ask_question` before ending the turn)* <1-line question tied to this finding.>
- **Problem:** <1–2 sentences stating the concrete defect or risk.>
- **Fix:** <1-line specific, actionable remediation.>

<details>
<summary>Details — Evidence, Impact & Comment</summary>

- **Evidence:** <verified snippet or reference with clickable [file.go#L14](file:///abs/path/file.go#L14) links — redact live secrets>
- **Impact:** <what breaks, degrades, or misleads in practice — quantify when observable>
- **Proposed comment:** *(for PR reviews)*
  > <exact natural GitHub review prose with no `F#`, severity tags, or schema jargon>
- **Trade-off / Counter-argument:** *(include only when meaningful)* <strongest argument for why the current design might be intentional or acceptable>

</details>

### ❓ Open Questions
<!-- Omit unless unresolved questions are standalone (not tied to an existing finding above). Present all unresolved questions (attached or standalone) via ask_question before ending the turn. -->

- **`F5`** `❓ Question` · [config.yaml#L14](file:///abs/path/config.yaml#L14) — <1–2 line standalone question or assumption to confirm.> *(Med conf · `adjacent` · `Correctness`)*

<!-- Group active Low polish nits (and non-blocking/already-asked questions) here; omit if 0. -->
<details>
<summary>🔵 Low-Priority Polish (<N>)</summary>

- **`F4`** `🔵 Low` · `High conf` · `Readability/Maint` · [file.go#L88](file:///abs/path/file.go#L88) · `in-diff` · `Open` — <1–2 line issue and suggested polish.>

</details>

<!-- Include ONLY when structurally helpful (multi-component flow or trust boundary). Never use unsupported diagram types. Quote labels with parentheses or brackets. -->
## Architecture / Flow
```mermaid
flowchart LR
  A["Component (Role)"] --> B["Component"]
```

## What's Working Well
- <Verified strength with clickable [file.go#L10](file:///abs/path/file.go#L10) link if applicable>

## Audit Trail

<!-- Omit when 0 non-active findings exist (e.g., initial Rev 1). Assigned F# findings moved to Resolved, Published, Deferred, or user-Dismissed go here. -->
<details>
<summary>Closed & Deferred Findings (<N>)</summary>

| ID | Sev | Status | Location | Summary & Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `F2` | 🟠 High | `Resolved` | [file.go#L40](file:///abs/path/file.go#L40) | <Concise title — fixed in abc1234 / rationale> |

</details>

<!-- Omit when 0 disagreements or pre-synthesis dropped claims exist. Persona conflicts and dropped/unverified claims (not assigned F# items) go here. -->
<details>
<summary>Disagreements & Dismissed (<N>)</summary>

- <Persona conflict + orchestrator synthesis, or dropped/unverified claim with verified counter-evidence>

</details>

<details>
<summary>Coverage & Scope Notes</summary>

- **Personas Run:** <Architecture & Security · Correctness & Testing · Readability & Maintainability (or missing persona flag)>
- **Target Commit / Ref:** <full headRefOid, commit range, or branch @ SHA>
- **Baseline Docs:** <AGENTS.md / ARCHITECTURE.md etc. or "None found">
- **Verification Observed:** <author/CI checks observed vs. unverified>
- **Inspected:** <files/subsystems>
- **Sampled / Skipped / Limits:** <explicit boundaries or "Full target inspected">

</details>

<details>
<summary>Revision Log (Rev <N>)</summary>

- **Rev 1** (`<YYYY-MM-DD HH:MM TZ>`): Initial review — `<B>B <H>H <M>M <L>L <Q>Q`, verdict/health `<Verdict | Overall Health>`.

</details>
````

## Template B: Retrospective Sweep (`sweep`, `suite`)

````markdown
# Audit: <Target Title>

`<code | doc>` · `<sweep | suite>` · `<repo/path @ shortSHA>` · Updated `<YYYY-MM-DD HH:MM TZ>` · `Rev <N>`

> [!WARNING]
> **Overall Health:** `<🟢 Healthy | 🟡 Needs attention | 🔴 At risk>`
>
> `1 🔴 Blocker` · `2 🟠 High` · `1 🟡 Medium` *(omit zero counts; write `No active findings` if 0)*
>
> *(Include when applicable: `⚠️ Degraded panel: <missing persona>` and/or `⚠️ Unresolved <Published|Deferred> risk: F1 (blocker)`)*

<2–3 sentence summary: current system state, strongest area, and primary systemic risk or drift. If a persona failed, flag it prominently here as well.>

## Health Scorecard
| Dimension | Rating | Takeaway |
| :--- | :--- | :--- |
| Architecture & Security | `<🟢 Healthy | 🟡 Needs attention | 🔴 At risk>` | <1-line takeaway> |
| Correctness & Testing | `<🟢 Healthy | 🟡 Needs attention | 🔴 At risk>` | <1-line takeaway> |
| Readability & Maintainability | `<🟢 Healthy | 🟡 Needs attention | 🔴 At risk>` | <1-line takeaway> |

## Prioritized Roadmap
<!-- Omit empty tiers (Now / Next / Later); write "No active roadmap items." when all tiers are empty. -->
### Now (Blockers & High Risk)
- [ ] **<Concrete action>** (`F1`, `F2`) — <expected outcome>

### Next (Structural, Cohesion & Test Gaps)
- [ ] **<Concrete action>** (`F3`) — <expected outcome>

### Later (Polish & Cleanup)
- [ ] **<Concrete action>** (`F4`) — <expected outcome>

## Drift & Cohesion
- <Cross-cutting drift, competing patterns, or doc-vs-code mismatches observed>

<!-- Include ONLY when structurally helpful (sweep topology or key subsystem boundaries). Never use unsupported diagram types. Quote labels with parentheses or brackets. -->
## System Topology / Flow
```mermaid
flowchart LR
  A["Subsystem (Role)"] --> B["Subsystem"]
```

## Active Findings
<!-- Omit section when empty. Use the same tiered structure as Template A: ### 🔴 Blockers, ### 🟠 High, ### 🟡 Medium (with optional **❓ Question:** + **Problem:** + **Fix:** bullets visible and collapsible Evidence/Impact/Comment blocks), standalone-only ### ❓ Open Questions (all unresolved questions also surfaced via ask_question), and collapsed 🔵 Low-Priority Polish (<N>). -->

## What's Working Well
- <Verified strength with clickable [file.go#L10](file:///abs/path/file.go#L10) link if applicable>

## Audit Trail
<!-- Use the same four collapsed <details> blocks as Template A: Closed & Deferred Findings (<N>), Disagreements & Dismissed (<N>), Coverage & Scope Notes, and Revision Log (Rev <N>). -->
````

## Living Artifact Update Rules (`iterate` & `publish`)
1. **Stable IDs:** Never renumber existing `F#` IDs. Append genuinely new findings with the next sequential ID.
2. **Recompute action queue vs. unresolved risk:**
   - Refresh summary prose, `Action Checklist` (or `Prioritized Roadmap`), `Active Findings`, active count chips, and (for sweeps) `Drift & Cohesion` from the **action queue** (`Open`, `Approved to publish`).
   - Compute the Verdict/Risk banner (or `Overall Health` banner + **Health Scorecard**) from the **unresolved risk set** (`Open`, `Approved to publish`, `Published`, `Deferred`). Only `Resolved` and `Dismissed` clear risk. Never emit `Approve` or a `🟢 Tip` banner while any unresolved finding remains; while any `blocker` or `high` finding is `Published` (awaiting fix) or `Deferred`, never emit `Low` risk or `🟢 Healthy` — cap at `Comment` / `🟡 Needs attention` (`🟡 Warning` banner) and cite the `F#` IDs inside the banner.
3. **Move non-active items to the ledger:** Remove `Resolved`, `Published`, `Deferred`, and user-`Dismissed` findings from `Active Findings` and record them under `Audit Trail → Closed & Deferred Findings (<N>)` (assigned `F#` items only; pre-synthesis dropped claims and conflicts stay in `Disagreements & Dismissed`).
   - For `Published` items, include the GitHub PR review/comment URL as the durable record.
   - Per [orchestrator.md](../orchestrator.md), when marking a `blocker` or `high` finding `Deferred`, always record a brief rationale or tracking reference.
   - Before publishing a compact `🔵 Low`/`❓ Question` item or reopening a ledgered finding, re-read and re-verify the cited source/diff rather than relying solely on the summary row.
4. **Bump revision & metadata:** Increment `Rev <N>`, update the `Updated` timestamp, prepend a 1-line reverse-chronological entry to `Revision Log (Rev <N>)`, and refresh `ArtifactMetadata.Summary`.
5. **Sync conversation lifecycle state:** After saving the updated artifact, refresh the Antigravity conversation lifecycle prefix and run `--archive-sweep` as a standalone final tool call per **Conversation Lifecycle Sync** so any change in Verdict, Risk, Overall Health, degraded status, clean (`🟢`), or completion (`✅`) is reflected without stacking prefixes or clobbering the base title.

## Conversation Lifecycle Sync

All `ConversationService` operations (title prefix format & precedence, origin tagging, auto-archiving, and non-fatal failure handling) live in [conversation-lifecycle.md](../conversation-lifecycle.md) and the installed `review-panel-ctl lifecycle` Go CLI.

- **When to run:** As a standalone final tool call **after** writing `review-<slug>.md` on `Rev 1` and after every `iterate` or `publish` update (never in parallel with artifact edits; Antigravity surface only; non-fatal no-op on `agy` TUI/CLI or missing env vars). Active turns are never self-archived inline; multi-step or automated callers with post-artifact steps (such as `review-panel-pr-reviewer` posting a review or running cleanup) should still pass `--no-auto-archive` or defer sync until workflow completion.
- **Banner-to-state mapping** (evaluates `clarify` first, then mirrors **Verdict / Health Alert Banner** rules 1–4 above):

| Priority | Condition / Banner Tier | `--state` | Prefix |
| :--- | :--- | :--- | :--- |
| 1 | Unresolved `❓ Question` finding or blocking/clarifying question awaiting user input via `ask_question` | `clarify` | `❓` |
| 2 | Unpublished `🔴 Caution banner` | `caution` | `🔴` |
| 3 | `🟣 Important banner` | `degraded` | `⚠️` |
| 4 | Unpublished `🟡 Warning banner` | `warning` | `🟡` |
| 5 | Published `Comment` / `Request changes` awaiting external action (author response, CI, or next poll — non-archivable) | `waiting` | `💤` |
| 6 | `🟢 Tip banner` (0 unresolved findings, complete panel — ready to approve/merge; stays open) | `clean` | `🟢` |
| 7 | Merged or explicitly finished with 0 unresolved risk (auto-archive eligible for `review-panel:auto`) | `done` | `✅` |

- Because `clarify` (`❓`, rank 2 in [conversation-lifecycle.md](../conversation-lifecycle.md)) outranks `approval`/`caution`/`degraded`/`warning`/`waiting`/`clean`/`done`, do not overwrite `❓` with a lower-precedence banner state when ending a turn to wait for user answers (and it is never auto-archived). On user reply, flip back to `⏳` (`--state running`), process the answers, update `review-<slug>.md`, and transition to the resulting state.
- Published `Comment` / `Request changes` reviews awaiting author fixes or CI transition to `waiting` (`💤`, non-archivable) via `--state waiting` alone rather than staying in active `🔴`/`🟡`/`✋` or transitioning to `done` (`✅`); unpublished artifacts with remaining unresolved/`Deferred` risk stay at `caution` (`🔴`), `degraded` (`⚠️`), or `warning` (`🟡`).
- **Invoke** (`$REVIEW_PANEL_CTL_BIN` when set, otherwise the installed plugin binary):

```bash
~/.gemini/config/plugins/review-panel/bin/review-panel-ctl lifecycle --state <clarify|caution|degraded|warning|waiting|clean|done> [--fallback-title "<safe label>"] --archive-sweep
```

## Chat Reply Rule
After creating or updating the artifact, **do not re-summarize its full contents in chat**. Reply concisely, decision-first, and self-sufficiently enough that the user can act without opening the artifact just to decode `F#` IDs:
- **Line 1 (Outcome):** Verdict (or Overall Health) + linked PR/short 7-char SHA where available + 1 short plain-English sentence on what matters most (never 40-char SHAs).
- **Line 2 (Link & delta):** Clickable link to `review-<slug>.md` (plus short delta on `iterate`/`publish`, e.g., `Rev 2: F1 resolved`, or `N published` when active count is `0` after publishing). Omit severity count chips whenever the finding bullets below already show them (include chips only when all findings are omitted/collapsed or on `0` unresolved findings).
- **Top finding gists (when active or just-published findings exist, up to 3 bullets):** One tight bullet per top finding with `F#` and a 1-phrase gist (e.g., `- 🔴 F1: guard nil map write in handler`). Omit only for 0-finding clean reviews (no active and no unresolved `Published` findings); note `(+N more in artifact)` if more than 3 exist.
- **Next step:**
  - If any unresolved `❓ Question` finding or blocking/clarifying question requires user input, set the conversation title prefix to `❓` (`--state clarify`) before ending the turn and present the question(s) via `ask_question` (2–4 concise options with a `(Recommended)` default, or plain text when open-ended).
  - Otherwise, a 1-line next-step prompt (e.g., `Reply "publish" to post F1–F2, or "approve and merge" if clean`).
- **No happy-path ops plumbing:** Omit internal ops details (e.g., lifecycle flags, cleanup, and mode/gate checks) from chat replies unless a step failed or requires user attention.
