# Frozen SxS Evaluation Protocol: `review-panel` vs. `code-review-and-quality`

## Purpose
Evaluate `review-panel` (frozen at `1b1ba7d`) against Addy Osmani's `code-review-and-quality` (`addyosmani/agent-skills` @ `57d90c8b288b6d87787e6451f24af6e095ef4488`, including `references/shared/*`) across real-world PRs and repository sweeps in `/Users/neonstalwart/code/monitaur`, plus a self-review of `review-panel`. Results drive:
1. Which `review-panel` differentiators to preserve.
2. Which specific Addy rules to adopt (evidence-driven, not blind convergence).
3. Whether `doc-review` and `code-review` should remain two skills or unify.
4. Architecture and thresholds for a future automated `monitaur-pr-reviewer` worker.

## Pinned Baselines
- **Arm A (`review-panel`):** `/Users/neonstalwart/code/review-panel` @ `1b1ba7d01446a2ba3bed33ce68b867cc0181f434` (installed globally at `~/.gemini/config/plugins/review-panel`).
- **Arm B (`code-review-and-quality`):** Vendored locally (gitignored) at `vendor/code-review-and-quality/` from `addyosmani/agent-skills` @ `57d90c8b288b6d87787e6451f24af6e095ef4488` (`SKILL.md` + `references/shared/{agent-first-clis,performance-checklist,security-checklist}.md`).
- **Target repo (`monitaur`):** `main` @ `9cea2faa45680b56448e863826663812518ffd69` (75 tracked files), 14 open `auto/issue-*` PRs frozen in [manifest.json](./manifest.json).

## Arms
| Arm | Configuration | Purpose |
| :--- | :--- | :--- |
| `A` | `review-panel` default model; **auto-routes** between `code-review` and `doc-review` (must declare `SKILL_USED: <name>` on line 1) | Primary `review-panel` arm |
| `A-fast` | `review-panel` requesting `flash` subagents (`orchestrator.md` speed preference) on `#19`, `#30`, `#20` | Cost/latency vs. quality trade-off for automated PR polling |
| `A-code` / `A-doc` | Forced opposite skill on `#24` (whichever `A` did *not* pick) | Ablation validating whether 2 skills are needed |
| `B` | Addy Osmani `code-review-and-quality` + `references/shared/*`, same base model & effort | External baseline |

## Execution & Isolation Controls
- **Runner:** Headless `agy --no-server --output-format json --mode plan --print-timeout 900s --print "..."` via [run-eval.sh](./run-eval.sh).
  - *Verified `agy` CLI behavior:* `--settings '{"plugins":...}'` fails (`unknown setting "plugins"`), and `--disable-slash-commands` disables `--mode plan` without hiding global skills. Therefore Arm B isolation uses:
    1. Fresh isolated `agy` conversation per `(target, arm, run)` (no shared history).
    2. `--add-dir` pointing to `vendor/code-review-and-quality` and an isolated per-run context dir (`/tmp/review-eval-worktrees/<run-id>-ctx/`).
    3. Explicit prompt prohibition against activating or reading `code-review`, `doc-review`, or `~/.gemini/config/plugins/review-panel`.
    4. Post-run contamination check inspecting `transcript.jsonl` (when accessible) for any access to `review-panel`.
- **Worktrees:** Every run operates in a fresh detached `git worktree` under `/tmp/review-eval-worktrees/<run-id>` checked out at the pinned `headRefOid` (or target SHA), removed immediately after capture. Never touches `/Users/neonstalwart/code/monitaur/.monitaur/worktrees/`.
- **Frozen PR metadata:** Each PR's title, body, author, URL, `baseRefOid`, and `headRefOid` are snapshotted once to `raw/pr-<N>/pr-meta.json` and staged into the per-run `-ctx` dir so neither arm ever sees the other arm's outputs.
- **Read-only audit:** Pre- and post-run `git status --short` is recorded; if Arm B edits a file (e.g., `SKILL.md` L164 mutation test), the diff is saved to `<run>.dirty.patch` and flagged.
- **Zero GitHub side effects during eval:** Both arms are strictly forbidden from posting GitHub comments/reviews.
- **Quota gate:** Before every run, `run-eval.sh` mirrors `monitaur/scripts/automations/gate.sh` via `agy usage --json` (`MIN_QUOTA_5H=0.25`, `MIN_QUOTA_WEEKLY=0.20`) and pauses cleanly if below threshold.

## 3-Track Matrix (28 Core Study Runs)
- **Track 1 — `monitaur` Open PRs (24 runs across 8 stratified PRs):**
  - **Pilot (3 PRs, 6 runs + 1 ablation = 7 runs):** `#19` (835 LOC, smallest code), `#24` (379 LOC, security docs Spike — tests auto-routing + `A-code`/`A-doc` ablation), `#30` (1,277 LOC / 3 files, authenticated MCP endpoint).
  - **Core (5 PRs, 10 runs):** `#29` (982 LOC, MLX/Ollama), `#21` (2,414 LOC, M32 fallback routing), `#20` (2,768 LOC, REAPER sync/concurrency), `#32` (2,229 LOC, SwiftUI), `#33` (3,187 LOC / -518, `cmd/autoworker` Go migration).
  - **`A-fast` (3 runs):** `#19`, `#30`, `#20`.
  - **Determinism repeats (`r2`, 4 runs):** `#19` (`A`, `B`) and `#30` (`A`, `B`).
  - *Remaining 6 PRs (`#18`, `#28`, `#31`, `#22`, `#23`, `#25`):* Deferred until post-study readout (run with winning/hybrid skill or both).
- **Track 2 — `monitaur` Baseline Sweep (`main` @ `9cea2fa`, 2 runs, asymmetric):**
  - `A` (`code-review` `sweep`) vs. `B` (same retrospective repo audit prompt). Evaluates sweep/sharding value and whether sweep findings predict issues seen in Track 1 PRs.
- **Track 3 — `review-panel` Self-Review (`1b1ba7d`, 2 runs):**
  - `A` vs. `B` reviewing `review-panel`'s initial 13-file commit. (`B` prompt clarifies that the worktree files are the target under review, not the rubric.)

## Hybrid Curation & `pr-watch.sh` Publishing Workflow
1. **Batch execution:** Run Pilot first (`--pilot`), inspect telemetry and output quality, then run `--doc-ablation`, `--core`, `--fast`, `--determinism`, `--track2`, `--track3`.
2. **Blind finding pool:** For each graded PR, extract atomic findings from Arm `A` and Arm `B`, shuffle and anonymize into `F1..Fn` inside a single Antigravity review artifact (`review-eval-pr-<N>.md`), storing the source mapping privately in `raw/pr-<N>/key.json` (gitignored).
3. **Grade = Curate:** Assign each finding a quality grade (`TP-High`, `TP-Low`, `Debatable`, `FP`, `Dup`) while simultaneously setting its PR status (`Approved to publish`, `Deferred`, `Dismissed`). Score holistic per-PR quality separately on blinded `Review X` / `Review Y` transcripts.
4. **Apply via `shared/surfaces/github-pr.md` (small batches of 2–3 PRs):**
   - Remember `monitaur/scripts/automations/pr-watch.sh` watches all 14 PRs (`pr-watches.json`) and ignores reviews containing `<!-- monitaur-agent -->`.
   - Posting a curated review **without** `<!-- monitaur-agent -->` automatically wakes that PR's `monitaur-issue-worker` conversation via `agentapi send-message` to implement fixes.
   - **Quirk (`pr-watch.sh` L236):** Any review with `CHANGES_REQUESTED` **or a non-empty `body`** triggers a wakeup — including `APPROVE` with a summary body. On clean approvals where no worker action is wanted, append `<!-- monitaur-agent -->` to the body.

## Metrics & Rubric
**Automated (per run):**
- `elapsed_s`, `exit_code`, `num_turns`, token counts (`input_tokens`, `output_tokens`, `thinking_tokens`, `cache_read_tokens`, `total_tokens`), `skill_used`, `contamination_check` (Arm B), `dirty` + `dirty.patch` (read-only safety), finding counts by severity, verdict, zero-finding flag, citation validity (% cited `path:line` & symbols existing at `headRefOid`).

**Split Diff-Hunk Placement vs. Contextual / Out-of-Diff Value (do not penalize catching pre-existing incoherence):**
1. **Placement accuracy (bot HTTP-422 readiness):**
   - `in-diff` findings: `%` anchored to a valid right-side (`+`/context) hunk line in `gh pr diff`.
   - `adjacent` / `pre-existing` findings: `%` cleanly routed to top-level review body / explicitly labeled outside-diff (vs. emitted with an invalid inline line).
2. **Contextual / out-of-diff value:**
   - Separate counts and `TP-High` / `FP` precision broken down by `in-diff`, `adjacent`, and `pre-existing` (and `local` vs. `systemic` on sweeps).

**Blind Human-Graded:**
- Per-finding label: `TP-High` (real defect, fix before merge) · `TP-Low` (valid nit/polish) · `Debatable` · `FP` (incorrect, ruled out by callers/guards, or hallucinated) · `Dup` (duplicate within same arm).
- Derived:
  - **High-severity precision:** `TP-High / (TP-High + FP-High)` *(primary gate for an automated bot)*.
  - **Relative recall:** `arm TP-High / |verified TP-High(A ∪ B)|`.
  - **Unique catches:** `A \ B` vs. `B \ A`.
- Per-PR holistic (1–5): signal-to-noise, verdict accuracy (no over-blocking), and *"Would I let a bot post this verbatim?"* (`Yes` / `Minor edits` / `No`).

**Automation-Readiness Gates (`monitaur-pr-reviewer`):**
- `FP-High` rate `< 15%`
- `0` unrequested file mutations
- Valid diff-hunk placement / body fallback (no raw 422 traps)
- Parseable structured verdict + severity counts
- Acceptable latency & quota impact per PR (`A` vs. `A-fast`)
- Graceful handling of `>1,500`-LOC PRs

## Decision Rule (Post-Readout)
- **Keep** every `review-panel` mechanism linked to unique `TP-High` catches, lower `FP`, or superior contextual/sweep insights.
- **Borrow** from `code-review-and-quality` *only* rules whose absence explains a unique Arm `B` `TP-High` find or an Arm `A` `FP`/over-block.
- **Skill count decision:** Keep `doc-review` separate only if `#24` (`A-doc` vs. `A-code`) and Track 1/3 show measurable benefit over a single auto-routed skill.
