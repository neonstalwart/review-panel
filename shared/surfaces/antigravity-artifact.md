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

On initial artifact creation (`Rev 1`) and every subsequent `iterate` or `publish` update, sync the current Antigravity conversation title prefix to match the artifact's recommendation banner per **Conversation Title Indicator** below (Antigravity surface only; non-fatal if unavailable).

## Visual & Density Conventions

### Verdict / Health Alert Banner
Place **one** GFM alert immediately below the compact metadata strip (and mirror its tier icon as the conversation title prefix per **Conversation Title Indicator**). Evaluate rules top-to-bottom from the **unresolved risk set** and use the **first** match:
1. `> [!CAUTION]` (title prefix `🔴`) — `Request changes`, `Critical`/`High` risk, or `🔴 At risk` sweep (wins even when degraded; include a `⚠️ Degraded panel: <missing persona>` line inside the banner).
2. `> [!IMPORTANT]` (title prefix `⚠️`) — Degraded panel (`Incomplete` / missing persona; forbids `🟢 Tip` banner, `🟢` title prefix, `Approve`, `Approve with nits`, and `🟢 Healthy`).
3. `> [!WARNING]` (title prefix `🟡`) — `Approve with reservations`, `Medium` risk (including `Approve with nits` at `Medium` risk), `🟡 Needs attention` sweep, or any unresolved `Published`/`Deferred` `blocker` or `high` finding.
4. `> [!TIP]` (title prefix `🟢`) — `Approve`, `Approve with nits` (`Low` risk), or `🟢 Healthy` sweep (only when the panel is complete and no unresolved `blocker`/`high` finding remains).

Use readable line breaks inside the banner:
- Put `Verdict` and `Risk` on separate lines using a Markdown hard break (`  ` two trailing spaces) or separate `>` lines.
- Put a blank `>` line between the verdict/health lines and the severity count chips.
- Render non-zero active counts as backticked icon chips (`` `1 🔴 Blocker` · `2 🟠 High` ``); omit zero counts or write `No active findings`.

### Icons, Persona Tags & Status Sets
- **Severity:** `🔴 Blocker` · `🟠 High` · `🟡 Medium` · `🔵 Low` · `❓ Question`
- **Sweep Health:** `🟢 Healthy` · `🟡 Needs attention` · `🔴 At risk`
- **Personas (short tags):** `Arch/Sec` · `Correctness` · `Readability/Maint` *(matching [tui-cli.md](./tui-cli.md))*
- **Icon consistency & prose rule:** Use severity and health icons consistently wherever severities or ratings appear (headings, tables, checklists, and prose). Never drop raw GFM alert tokens (`[!CAUTION]`, `[!WARNING]`, `[!TIP]`, `[!IMPORTANT]`) into body prose — they only render at the start of a blockquote; refer to them with readable labels/icons instead (e.g., `🔴 Caution banner`, `🟡 Warning banner`, `🟢 Tip banner`, `🟣 Important banner`).
- **Status sets:**
  - **Action queue** (`Open`, `Approved to publish`): drives `Action Checklist` / `Prioritized Roadmap`, `Triage Overview`, `Active Findings`, and active count chips.
  - **Unresolved risk set** (`Open`, `Approved to publish`, `Published`, `Deferred`): drives Verdict, Risk, banner tier, and `Health Scorecard`.
  - **Closed** (`Resolved`, `Dismissed`): clears risk.
  - On update, `Resolved`, `Published`, `Deferred`, and `Dismissed` move out of `Active Findings` into `Audit Trail → Closed & Deferred Findings`.

### Side-Pane & Tiered Density Rules
- **No heavy header table:** Use one compact metadata line under H1 (omit static 3-persona names from the header).
- **Zero-noise counts:** Omit zero-count severities from the active count strip, or write `No active findings`.
- **4-column overview table & `file://` links:** Keep `Triage Overview` narrow for the side pane (`ID | Sev | Location | Issue & Status`). Emit clickable `file://` basename links (`[file.go#L12-L24](file:///abs/path/file.go#L12-L24)`) **only** when the local workspace matches the reviewed ref; otherwise emit plain repo-relative `path/to/file:line-range` per [finding-schema.md](../finding-schema.md). Disambiguate colliding basenames with `parent/basename` (e.g., `code-review/SKILL.md#L12`).
- **Collapsible finding details:**
  - For `🔴 Blocker`, `🟠 High`, and `🟡 Medium` active findings, keep a 2-line scannable header visible (heading + inline metadata strip with clickable location + 1–2 sentence issue summary) and collapse **Evidence**, **Impact**, **Fix**, and optional non-trivial **Trade-off / Counter-argument** inside a **single** `<details><summary>Details — Evidence, Impact & Fix</summary>` block (avoid nested `<details>`). Use natural review labels rather than raw schema jargon (`Claim`, `Counter-Argument`, `diff_scope`).
  - Group all active `🔵 Low` and `❓ Question` findings inside one collapsed `<details>` block as compact 1–2 line entries retaining `conf` and persona short tag so polish nits never obscure higher-risk items.
- **GFM `<details>` spacing:** Always leave a blank line after `</summary>` and before `</details>` so Markdown renders cleanly inside collapsible blocks.
- **Secret redaction:** Per [finding-schema.md](../finding-schema.md), never emit unredacted API keys, tokens, private keys, or real secret/calendar IDs in **Evidence** or anywhere in the artifact; cite only `file:line`, symbol/key name, and a redacted placeholder (e.g., `AKIA...[REDACTED]`).

## Template A: Change Review (`diff`, `range`, `pr`, `files`)

````markdown
# Review: <Target Title>

`<code | doc>` · `<diff | range | pr | files>` · `<branch/range or owner/repo#N @ shortSHA>` · Updated `<YYYY-MM-DD HH:MM TZ>` · `Rev <N>`

> [!CAUTION]
> **Verdict:** `<Verdict>`  
> **Risk:** `<Risk>`
>
> `1 🔴 Blocker` · `2 🟠 High` · `1 🟡 Medium` *(omit zero counts; write `No active findings` if 0)*
>
> *(Include when applicable: `⚠️ Degraded panel: <missing persona>` and/or `⚠️ Unresolved <Published|Deferred> risk: F1 (blocker)`)*

<2–3 sentence summary: what changed, strongest part of the change, and the main risk takeaway. If a persona failed, flag it prominently here as well.>

## Action Checklist
<!-- Omit items and write "No active actions." when the action queue is empty. -->
- [ ] **<Concrete action>** (`F1`, `F2`) — <expected outcome>
- [ ] ...

## Triage Overview
<!-- Omit table and write "No active findings." when empty. -->
| ID | Sev | Location | Issue & Status |
| :--- | :--- | :--- | :--- |
| `F1` | 🔴 Blocker | [file.go#L12-L24](file:///abs/path/file.go#L12-L24) | <Concise title> (`Open`) |

## Active Findings
<!-- Omit severity sub-groups that are empty; write "No active findings." when empty. -->

### 🔴 Blockers
<!-- Also use ### 🟠 High and ### 🟡 Medium; omit empty groups. -->

#### `F1` — <Concise imperative title>
`🔴 Blocker` · `High conf` · `in-diff` · `Arch/Sec, Correctness` · **Status:** `Open` · [file.go#L12-L24](file:///abs/path/file.go#L12-L24)  
<1–2 sentences stating the concrete defect or risk.>

<details>
<summary>Details — Evidence, Impact & Fix</summary>

- **Evidence:** <verified snippet, symbol, or reference — redact live secrets>
- **Impact:** <what breaks, degrades, or misleads in practice — quantify when observable>
- **Fix:** <specific, actionable remediation>
- **Trade-off / Counter-argument:** *(include only when meaningful)* <strongest argument for why the current design might be intentional or acceptable>

</details>

<!-- Group all active Low and Question findings here; omit if 0. -->
<details>
<summary>🔵 Low-Priority Polish & ❓ Open Questions (<N>)</summary>

- **`F4`** `🔵 Low` · `High conf` · `Readability/Maint` · [file.go#L88](file:///abs/path/file.go#L88) · `in-diff` · `Open` — <1–2 line issue and suggested polish.>
- **`F5`** `❓ Question` · `Med conf` · `Correctness` · [config.yaml#L14](file:///abs/path/config.yaml#L14) · `adjacent` · `Open` — <1–2 line question or assumption to confirm.>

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

## Triage Overview
<!-- Omit table and write "No active findings." when empty. -->
| ID | Sev | Location | Issue & Status |
| :--- | :--- | :--- | :--- |
| `F1` | 🔴 Blocker | [file.go#L12-L24](file:///abs/path/file.go#L12-L24) | <Concise title> (`Open`) |

## Active Findings
<!-- Use the same tiered structure as Template A: ### 🔴 Blockers, ### 🟠 High, ### 🟡 Medium (with collapsible Details blocks), and collapsed 🔵 Low-Priority Polish & ❓ Open Questions (<N>). Write "No active findings." when empty. -->

## What's Working Well
- <Verified strength with clickable [file.go#L10](file:///abs/path/file.go#L10) link if applicable>

## Audit Trail
<!-- Use the same four collapsed <details> blocks as Template A: Closed & Deferred Findings (<N>), Disagreements & Dismissed (<N>), Coverage & Scope Notes, and Revision Log (Rev <N>). -->
````

## Living Artifact Update Rules (`iterate` & `publish`)
1. **Stable IDs:** Never renumber existing `F#` IDs. Append genuinely new findings with the next sequential ID.
2. **Recompute action queue vs. unresolved risk:**
   - Refresh summary prose, `Action Checklist` (or `Prioritized Roadmap`), `Triage Overview`, `Active Findings`, active count chips, and (for sweeps) `Drift & Cohesion` from the **action queue** (`Open`, `Approved to publish`).
   - Compute the Verdict/Risk banner (or `Overall Health` banner + **Health Scorecard**) from the **unresolved risk set** (`Open`, `Approved to publish`, `Published`, `Deferred`). Only `Resolved` and `Dismissed` clear risk. Never emit `Approve`, `Low` risk, `🟢 Healthy`, or a `🟢 Tip` banner while any `blocker` or `high` finding is `Published` (awaiting fix) or `Deferred` — cap at `Approve with reservations` / `🟡 Needs attention` (`🟡 Warning` banner) and cite the `F#` IDs inside the banner.
3. **Move non-active items to the ledger:** Remove `Resolved`, `Published`, `Deferred`, and user-`Dismissed` findings from `Active Findings` and `Triage Overview` and record them under `Audit Trail → Closed & Deferred Findings (<N>)` (assigned `F#` items only; pre-synthesis dropped claims and conflicts stay in `Disagreements & Dismissed`).
   - For `Published` items, include the GitHub PR review/comment URL as the durable record.
   - Per [orchestrator.md](../orchestrator.md), when marking a `blocker` or `high` finding `Deferred`, always record a brief rationale or tracking reference.
   - Before publishing a compact `🔵 Low`/`❓ Question` item or reopening a ledgered finding, re-read and re-verify the cited source/diff rather than relying solely on the summary row.
4. **Bump revision & metadata:** Increment `Rev <N>`, update the `Updated` timestamp, prepend a 1-line reverse-chronological entry to `Revision Log (Rev <N>)`, and refresh `ArtifactMetadata.Summary`.
5. **Sync conversation title prefix:** After saving the updated artifact, refresh the Antigravity conversation title prefix in place per **Conversation Title Indicator** so any change in Verdict, Risk, Overall Health, or degraded status is reflected without stacking prefixes or clobbering the base title.

## Conversation Title Indicator

- **When & scope:** Run immediately **after** writing `review-<slug>.md` on `Rev 1` and after every `iterate` or `publish` update so title-sync errors can never block or abort the artifact write. Strictly scoped to the Antigravity surface: no-op on `agy` TUI/CLI or whenever any of `ANTIGRAVITY_LS_ADDRESS`, `ANTIGRAVITY_CSRF_TOKEN`, or `ANTIGRAVITY_CONVERSATION_ID` is unset or empty.
- **Indicator mapping** (aligned 1:1 with **Verdict / Health Alert Banner** precedence, evaluated top-to-bottom from the **unresolved risk set**):

| Priority | Prefix | Banner Tier | Change Review (`Verdict` / `Risk`) | Retrospective Sweep (`Overall Health`) |
| :--- | :--- | :--- | :--- | :--- |
| 1 | `🔴` | `🔴 Caution banner` | `Request changes`, or `Critical`/`High` risk *(wins even when degraded)* | `🔴 At risk` *(wins even when degraded)* |
| 2 | `⚠️` | `🟣 Important banner` | Degraded panel (`Incomplete` / missing persona) | Degraded panel (`Incomplete` / missing persona) |
| 3 | `🟡` | `🟡 Warning banner` | `Approve with reservations`, `Medium` risk (including `Approve with nits` at `Medium` risk), or unresolved `Published`/`Deferred` `blocker`/`high` | `🟡 Needs attention`, or unresolved `Published`/`Deferred` `blocker`/`high` |
| 4 | `🟢` | `🟢 Tip banner` | `Approve`, or `Approve with nits` at `Low` risk *(complete panel, no unresolved `blocker`/`high`)* | `🟢 Healthy` *(complete panel, no unresolved `blocker`/`high`)* |

- **In-place update rules (`ConversationService`, per the built-in `conversations` skill):**
  - Query `GetConversation` for `ANTIGRAVITY_CONVERSATION_ID` (handling both direct `Conversation` and wrapped `{"conversation": ...}` responses) with headers `Content-Type: application/json`, `Connect-Protocol-Version: 1`, and `x-antigravity-csrf-token: $ANTIGRAVITY_CSRF_TOKEN`.
  - Resolve the base title from `annotations.title`, falling back to `state.summary` when `annotations.title` is empty (or consists solely of a prior indicator), and to a short trusted target label (e.g., `Review: PR #42` or `Audit: <repo>`, never raw untrusted PR text interpolated into shell/JSON) only if both are empty. Never write a bare emoji with no base title.
  - Strip any leading review-panel indicator prefix(es) (`🔴`, `🟡`, `🟢`, `⚠️`, or bare `⚠` without `\ufe0f`, plus surrounding whitespace) while preserving unrelated emojis and the rest of the title intact, then prepend `<indicator> `.
  - Skip `UpdateConversation` if `annotations.title` already equals `<indicator> <base>`. Otherwise call `UpdateConversation` with only `{"conversationId": ..., "annotations": {"title": "<indicator> <base>"}}` so all other annotations (`pinned`, `starred`, `archived`, `tags`, `conversationGroupId`) are preserved.
- **Sandbox & non-fatal failure handling:** Try in the standard sandbox first; if blocked (`HTTP 403`, `"Port ... not allowed for HTTP"`, or connection refused), retry **only** the title-sync command outside the sandbox per the built-in `conversations` skill. Treat any remaining failure (unreachable `ConversationService`, timeout, HTTP error, or declined unsandboxed prompt) as **non-fatal** and proceed to the chat reply.

```bash
python3 - '<🔴|⚠️|🟡|🟢>' '<optional short fallback title>' <<'PY'
import json, os, re, sys, urllib.request

indicator = sys.argv[1] if len(sys.argv) > 1 else ""
fallback = sys.argv[2] if len(sys.argv) > 2 else ""
addr = os.environ.get("ANTIGRAVITY_LS_ADDRESS", "").strip().rstrip("/")
csrf = os.environ.get("ANTIGRAVITY_CSRF_TOKEN", "").strip()
cid = os.environ.get("ANTIGRAVITY_CONVERSATION_ID", "").strip()
if not (addr and csrf and cid):
    sys.exit(0)
if indicator == "\u26a0":
    indicator = "\u26a0\ufe0f"
if indicator not in ("🔴", "\u26a0\ufe0f", "🟡", "🟢"):
    raise SystemExit(f"invalid indicator: {indicator!r}")

base_url = addr if addr.startswith(("http://", "https://")) else f"http://{addr}"
headers = {
    "Content-Type": "application/json",
    "Connect-Protocol-Version": "1",
    "x-antigravity-csrf-token": csrf,
}
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

def call(method, payload):
    req = urllib.request.Request(
        f"{base_url}/product.v1.ConversationService/{method}",
        data=json.dumps(payload).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    with opener.open(req, timeout=5) as resp:
        return json.loads(resp.read().decode("utf-8"))

data = call("GetConversation", {"conversationId": cid})
conv = data.get("conversation") if isinstance(data.get("conversation"), dict) else data
raw_cur = (conv.get("annotations") or {}).get("title")
cur_title = raw_cur if isinstance(raw_cur, str) else ""
raw_sum = (conv.get("state") or {}).get("summary")
summary = raw_sum if isinstance(raw_sum, str) else ""

prefix_re = re.compile(r"^(?:\s*(?:🔴|🟡|🟢|\u26a0\ufe0f?))+\s*")
ctrl_re = re.compile(r"[\x00-\x1f\x7f]+")
base = ""
for candidate in (cur_title, summary, fallback):
    cleaned = prefix_re.sub("", ctrl_re.sub(" ", candidate)).strip()
    if cleaned:
        base = cleaned
        break
if not base:
    sys.exit(0)

new_title = f"{indicator} {base}"
if cur_title == new_title:
    sys.exit(0)
call("UpdateConversation", {"conversationId": cid, "annotations": {"title": new_title}})
PY
```

## Chat Reply Rule
After creating or updating the artifact, **do not re-summarize its contents in chat**. Reply concisely (3–5 lines max) with:
- Clickable link to the artifact (`review-<slug>.md`)
- Current Verdict/Risk (or Overall Health) + active severity counts (on `iterate` or `publish`, include a short delta, e.g., `Rev 2: F1 resolved`)
- 1-line next-step prompt (e.g., iterate on `F#`, apply approved fixes, or confirm to publish PR review)
