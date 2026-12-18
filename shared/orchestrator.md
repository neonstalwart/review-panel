# Review Orchestrator

Mode- and surface-agnostic protocol coordinating independent adversarial reviewers, verifying evidence, synthesizing findings, and rendering to the active surface.

**Core invariant:** Reviews are **strictly read-only**. Never modify repository files, never stage/commit, and never publish external PR comments unless explicitly confirmed via [surfaces/github-pr.md](./surfaces/github-pr.md).

## Step 1: Parse Request & Detect Surface

Determine:
1. **Mode:** `code` or `doc`.
2. **Scope:**
   - `diff`: uncommitted staged + unstaged changes (or `--staged`).
   - `range`: commit range (e.g., `main..HEAD`, `HEAD~3..HEAD`).
   - `pr`: GitHub pull request (`#N`, number, or URL).
   - `files`: explicit file(s), directory, or module path(s).
   - `sweep` (or `suite` for docs): full-repository codebase or doc-suite retrospective audit.
3. **Intent:**
   - `new` (default): run fresh panel review.
   - `iterate`: update an existing review artifact (mark items `Approved to publish`, `Deferred`, `Dismissed`, `Resolved`, or re-verify targeted fixes without re-running unaffected personas unnecessarily).
   - `publish`: push confirmed findings to GitHub PR via [surfaces/github-pr.md](./surfaces/github-pr.md).
4. **Speed preference:** If the user asks for a quick/fast/lightweight pass, use a faster model (`flash` in Antigravity) for subagents; otherwise inherit the active model.
5. **Active surface:**
   - **Antigravity IDE / App** (artifact directory `<appDataDir>/brain/<conversation-id>` is available): use [surfaces/antigravity-artifact.md](./surfaces/antigravity-artifact.md).
   - **`agy` TUI / CLI** (or headless/terminal host): use [surfaces/tui-cli.md](./surfaces/tui-cli.md).

## Step 2: Gather Context Packet (Read-Only)

Build one shared Context Packet before spawning reviewers:
1. **Repo baseline & conventions:** Check for and summarize/link `AGENTS.md`, `GEMINI.md`, `README.md`, `DESIGN.md`, `docs/ARCHITECTURE.md` (or equivalent project docs) if present. Treat explicit project rules as baseline contract.
2. **Scope-specific evidence:**
   - `diff`: `git status -s`, `git diff --stat`, `git diff` (plus `git diff --cached` if mixed; chunk/summarize if huge).
   - `range`: `git log --oneline <range>`, `git diff --stat <range>`, `git diff <range>`.
   - `pr`: `gh pr view <ref> --json number,title,body,baseRefName,headRefName,headRefOid,url,files`, `gh pr diff <ref>`, and `gh repo view --json nameWithOwner -q .nameWithOwner`.
   - `files`: explicit file list, sizes/line counts, and surrounding callers/docs if needed.
   - `sweep` / `suite`:
     - Repo tree (tracked files via `git ls-files`), language/build manifests (`go.mod`, `package.json`, `Cargo.toml`, `pyproject.toml`, `Makefile`, etc.).
     - File & line counts by top-level directory/extension.
     - Recent churn hotspots (`git log -n 30 --name-only --pretty=format:` aggregated).
     - Test layout and CI workflow files (`.github/workflows/*`).
     - Key architecture/design docs.
3. **Large-repo / large-diff guard:**
   - Trigger if `sweep` covers >~150 source files or >~30k LOC, or if a `diff`/`pr` exceeds ~1,500 changed lines.
   - Partition into **3–6 cohesive subsystems** (by package/directory/domain).
   - State the partitioning and sampling plan explicitly.
   - Run subsystem panels (in Antigravity, use `run_workflow` if available for clean fan-out, or batched parallel `research` subagents) before a cross-cutting synthesis pass.
   - Always record exact **inspected vs. sampled vs. skipped** coverage.

## Step 3: Blind Parallel Fan-Out

Spawn the 3 independent reviewer personas in parallel:
1. [personas/architecture-security.md](./personas/architecture-security.md)
2. [personas/correctness-testing.md](./personas/correctness-testing.md)
3. [personas/readability-maintainability.md](./personas/readability-maintainability.md)

**Isolation rules:**
- Each reviewer receives **only**:
  - Its own persona prompt file
  - [finding-schema.md](./finding-schema.md)
  - The active **mode** (`code` or `doc`) and **scope** (`diff`/`range`/`pr`/`files`/`sweep`) lens
  - The shared **Context Packet** (and target paths to read directly)
- **Never** share another reviewer's findings, scores, or opinions during Step 3.
- Reviewers are **read-only**: they inspect files and return structured findings only.

**Host execution mapping:**
- **Antigravity:** Invoke 3 `research` subagents via `invoke_subagent` (`TypeName: "research"`, distinct `Role` per persona, `Model: "inherit"` or `"flash"` if fast mode requested). Do **not** use `swarm`. Wait for all 3 replies without polling.
- **Other multi-agent hosts:** Use the host's parallel read-only subagent mechanism.
- **Single-agent fallback (no subagents available):** Run 3 explicit sequential passes, strictly adopting one persona at a time without referencing findings from earlier passes until Step 4.

## Step 4: Verify Citations

Before accepting any finding into synthesis:
- Read or verify every cited file path, line range, symbol name, CLI flag, and quoted snippet in the current workspace or PR diff.
- Drop fabricated, non-existent, or clearly misread claims.
- Downgrade confidence (or move to `Disagreements & Dismissed` with the verified counter-evidence) if the underlying code contradicts the claim.

## Step 5: Deduplicate, Resolve Conflicts & Rank

1. **Deduplicate:** Merge findings pointing to the same root cause/location. Preserve all contributing persona tags (e.g., `Architecture & Security`, `Correctness & Testing`), adopt the highest verified severity, and combine complementary evidence/fixes.
2. **Resolve disagreements:** When personas conflict (e.g., one flags an abstraction as over-engineered while another wants an interface boundary), summarize both sides and state the orchestrator's synthesis call in `Disagreements & Dismissed`.
3. **Assign stable IDs (`F1`, `F2`, ...):**
   - On `new`: assign sequential `F1..Fn` in ranked order.
   - On `iterate`: preserve existing `F#` IDs; mark fixed items `Resolved`, dropped items `Dismissed`, user-selected items `Approved to publish` or `Deferred`, and append any genuinely new findings at the end.
4. **Rank order:** Sort by:
   1. `severity` descending (`blocker` > `high` > `medium` > `low` > `question`)
   2. Corroboration count descending (multi-persona agreement rises)
   3. `confidence` descending (`high` > `medium` > `low`)
   4. `diff_scope` priority (`in-diff` / `systemic` before `adjacent` / `local` before `pre-existing`)
5. **Compute summary assessment:**
   - **Change reviews (`diff`, `range`, `pr`, targeted `files`):**
     - Verdict:
       - Any `blocker` → `Request changes`
       - No `blocker`, 2+ `high` (or 1 high-impact `high`) → `Approve with reservations`
       - Only `medium` / `low` / `question` → `Approve with nits`
       - No findings → `Approve`
     - Overall Risk: `Critical` | `High` | `Medium` | `Low`
   - **Retrospective sweeps (`sweep`, `suite`):**
     - **Health Scorecard** across the 3 dimensions (`Architecture & Security`, `Correctness & Testing`, `Readability & Maintainability`), each rated `Healthy` | `Needs attention` | `At risk` with a 1-line rationale.
     - **Prioritized Roadmap:** `Now` (blockers/high-risk), `Next` (medium structural/test/cohesion fixes), `Later` (low/cleanup).

## Step 6: Render to Active Surface

Format and deliver the synthesized review using the matching surface adapter:
- Antigravity → [surfaces/antigravity-artifact.md](./surfaces/antigravity-artifact.md)
- `agy` TUI/CLI → [surfaces/tui-cli.md](./surfaces/tui-cli.md)

## Step 7: Iterate & Optional PR Publishing

When the user follows up on an existing review:
- Update finding statuses (`Open`, `Approved to publish`, `Deferred`, `Dismissed`, `Resolved`, `Published`) in place without losing stable IDs.
- Only invoke [surfaces/github-pr.md](./surfaces/github-pr.md) when the user explicitly asks to publish or draft a GitHub PR review.
