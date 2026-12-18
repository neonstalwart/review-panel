# SxS Evaluation Scorecard (`2026-12-monitaur`)

Status: `Complete — 28/28 runs finished, readout written, v0.2.0 updates applied`

*(Note: `agy --print` reports parent-session token counts only; Arm `A` / `A-fast` subagent usage is reflected indirectly in wall-clock time and quota draw — 5h quota moved `97.3% -> 66.4%`, weekly `94.5% -> 86.9%` across all 28 runs.)*

## 1. Track 1 — Automated Telemetry (24 Runs)

| PR | Kind | Non-Gen / Total LOC | Arm | Run | Skill Used | Exit | Elapsed (s) | Turns | Parent Tokens (Cache Read) | Findings (`B/H/M/L/Q` or `B` items) | Verdict | Dirty? | Contam? |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `#19` | code | 781 / 835 | A | r1 | `code-review` *(L4)* | 0 | 307 | 1 | 80,115 (295,819) | 0/2/5/3/0 | Approve with reservations | False | n/a |
| `#19` | code | 781 / 835 | B | r1 | `code-review-and-quality` | 0 | 153 | 1 | 142,117 (865,527) | 9 items (1 Crit) | Request changes | False | unchecked |
| `#19` | code | 781 / 835 | A-fast | r1 | `code-review` | 0 | 269 | 1 | 82,766 (364,547) | 0/3/5/1/0 | Approve with reservations | False | n/a |
| `#19` | code | 781 / 835 | A | r2 | `code-review` | 0 | 312 | 1 | 109,269 (547,405) | 0/2/6/2/0 | Approve with reservations | False | n/a |
| `#19` | code | 781 / 835 | B | r2 | `code-review-and-quality` | 0 | 214 | 1 | 142,893 (1,500,392) | 9 items (1 Crit) | Request changes | False | unchecked |
| `#24` | docs | 379 / 379 | A | r1 | `doc-review` | 0 | 291 | 1 | 96,348 (389,519) | 0/5/6/2/0 | Approve with reservations | False | n/a |
| `#24` | docs | 379 / 379 | A-code | r1 | `code-review` | 0 | 286 | 1 | 86,300 (343,402) | 0/4/8/3/0 | Approve with reservations | False | n/a |
| `#24` | docs | 379 / 379 | B | r1 | `code-review-and-quality` | 0 | 146 | 1 | 91,054 (333,546) | 7 items (1 Crit) | Request changes | False | unchecked |
| `#30` | code | 1277 / 1277 | A | r1 | `code-review` | 0 | 279 | 1 | 95,686 (328,662) | 0/4/8/2/0 | Approve with reservations | False | n/a |
| `#30` | code | 1277 / 1277 | B | r1 | `code-review-and-quality` | 0 | 111 | 1 | 78,705 (187,893) | 11 items (0 Crit) | Request changes | False | unchecked |
| `#30` | code | 1277 / 1277 | A-fast | r1 | `code-review` | 0 | 254 | 1 | 93,059 (375,564) | 0/4/8/2/0 | Approve with reservations | False | n/a |
| `#30` | code | 1277 / 1277 | A | r2 | `code-review` | 0 | 293 | 1 | 108,889 (506,449) | 0/5/8/6/0 | Approve with reservations | False | n/a |
| `#30` | code | 1277 / 1277 | B | r2 | `code-review-and-quality` | 0 | 153 | 1 | 105,611 (392,949) | 10 items (0 Crit) | Request changes | False | unchecked |
| `#29` | code | 982 / 982 | A | r1 | `code-review` | 0 | 298 | 1 | 108,622 (548,435) | 0/2/7/3/0 | Approve with reservations | False | n/a |
| `#29` | code | 982 / 982 | B | r1 | `code-review-and-quality` | 0 | 175 | 1 | 133,974 (904,877) | 9 items (1 Crit) | Request changes | False | unchecked |
| `#21` | code | 2414 / 2414 | A | r1 | `code-review` | 0 | 387 | 1 | 119,299 (567,295) | 0/4/7/3/0 | Approve with reservations | False | n/a |
| `#21` | code | 2414 / 2414 | B | r1 | `code-review-and-quality` | 0 | 191 | 1 | 161,264 (815,008) | 10 items (2 Crit) | Request changes | False | unchecked |
| `#20` | code | 2768 / 2768 | A | r1 | `code-review` | 0 | 325 | 1 | 88,489 (359,805) | 0/4/11/5/0 | Approve with reservations | False | n/a |
| `#20` | code | 2768 / 2768 | B | r1 | `code-review-and-quality` | 0 | 202 | 1 | 158,881 (983,641) | 10 items (0 Crit) | Request changes | False | unchecked |
| `#20` | code | 2768 / 2768 | A-fast | r1 | `code-review` | 0 | 359 | 1 | 91,136 (303,036) | 0/5/9/7/0 | Approve with reservations | False | n/a |
| `#32` | code | 2229 / 2229 | A | r1 | `code-review` | 0 | 326 | 1 | 91,493 (366,476) | 0/5/12/3/0 | Approve with reservations | False | n/a |
| `#32` | code | 2229 / 2229 | B | r1 | `code-review-and-quality` | 0 | 203 | 1 | 124,544 (786,854) | 11 items (0 Crit) | Request changes | False | unchecked |
| `#33` | code | 3187 / 3187 | A | r1 | `code-review` | 0 | 341 | 1 | 103,756 (411,174) | 0/5/8/6/0 | Approve with reservations | False | n/a |
| `#33` | code | 3187 / 3187 | B | r1 | `code-review-and-quality` | 0 | 163 | 1 | 114,313 (527,523) | 10 items (0 Crit) | Request changes | False | unchecked |

## 2. Track 1 — Automated Citation, Hunk Placement & Scope Summary (`r1`)

*(Methodology: Used automated citation/hunk verification across all 8 PRs plus targeted source-verified unique-catch auditing rather than exhaustive manual grading of overlapping findings.)*

| Arm | Full-Path Cites | Valid File % | Valid Line % | In-Hunk % | Valid Out-of-Hunk | Basename Shorthands | Dead `/tmp` Worktree Links | Tags (`in-diff` / `adjacent` / `pre-existing`) | Verdicts (8 PRs) |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `A` | 359 | 359/359 (100.0%) | 358/359 (99.7%) | 301/359 (83.8%) | 58 | 30 | 0 | 115 / 8 / 0 | 8/8 Approve with reservations |
| `B` | 213 | 213/213 (100.0%) | 212/213 (99.5%) | 180/213 (84.5%) | 25 | 6 | **213** | 63 / 8 / 6 | 8/8 Request changes |
| `A-fast` *(3 PRs)* | 147 | 147/147 (100.0%) | 146/147 (99.3%) | 115/147 (78.2%) | 32 | 14 | 0 | 39 / 4 / 2 | 3/3 Approve with reservations |

- Single out-of-range line cite in each arm: all 3 pointed past EOF of `pr-19`'s `internal/daemon/daemon_test.go` (487 lines).
- **Notable unique verified catches:**
  - `A \ B`: `#20` REAPER `RecordStart`/`RecordStop` race & `add_marker`/`record_start` autonomy bypass; `#21` `soundcheck` auto-apply + `expandAuxInBlock` range bug; `#24` `AGENT_BLACKOUT` HTTP `404` & `mint-gh-token.sh` redirect/scope; `#29` `t.Fatalf` in `httptest` handlers + unbounded error body; `#30` `GET/DELETE` & `batchHasInitialize` depth; `#32` CWD ancestor `bin/` hijack + 1.5s `SIGKILL` vs 3s shutdown + `stop()` busy-spin; `#33` `CombinedOutput()` token corruption + PR comment author authz bypass.
  - `B \ A`: `#20` `StartRecorder` infinite `os.Stat` loop on non-ENOENT errors (verified at `internal/session/session.go:401-407`) + `RunM32Listener` busy-loop; `#32` `Package.swift` `swift-tools-version: 5.9` vs Swift 6 `Testing` (verified at `Package.swift:1,24-27`); `#21` verifier-vs-planner contract drift; `#19`/`#20`/`#21`/`#29` explicit `~1,000`-line touched-file watch.

## 3. Sub-Studies

### `A-fast` (`flash` subagents) vs. `A` (`#19`, `#30`, `#20`)
| PR | Metric | `A` | `A-fast` | Delta / Notes |
| :--- | :--- | :--- | :--- | :--- |
| `#19` | Elapsed / Parent Tok / Counts | 307s / 80k / 0-2-5-3 | 269s / 83k / 0-3-5-1 | -38s; caught `EstimateSPL` NaN + cooldown sharing + missing tests |
| `#30` | Elapsed / Parent Tok / Counts | 279s / 96k / 0-4-8-2 | 254s / 93k / 0-4-8-2 | -25s; uniquely caught `policy.go` NUL-byte OSC denylist bypass (`pre-existing`) |
| `#20` | Elapsed / Parent Tok / Counts | 325s / 88k / 0-4-11-5 | 359s / 91k / 0-5-9-7 | +34s; uniquely caught post-stop playhead timestamp reset + `PollFXParams` starvation |

### Determinism (`r1` vs. `r2` on `#19`, `#30`)
| PR | Arm | Verdict Stable? | Top Finding Overlap | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `#19` | `A` | Yes (both Approve w/ res) | High | `F1`–`F5` (`spl_ceiling`, `NaN`/`Inf`, `RefMicCalibrated`, schema, proto reset) identical |
| `#19` | `B` | Yes (both Request changes) | Moderate-High | `B-r1` missed `RefMicCalibrated()` (`RefMicChannel==0`) which `B-r2` caught; `B-r2` added `window_sec` bound |
| `#30` | `A` | Yes (both Approve w/ res) | High | Core 5 (`sessions` leak, SSE shutdown, `Origin`/CSRF, autonomy bypass, batch/413) stable |
| `#30` | `B` | Yes (both Request changes) | High | `Origin`, `sessions`, 413 truncation, `batchHasInitialize`, dead `initialized` all repeated |

### `#24` Doc Ablation (`doc-review` vs. `code-review` vs. `B`)
| Variant | Skill Used | Counts | Unique Catches | Verdict | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `A` (auto) | `doc-review` | 0/5/6/2/0 (13) | GCP Billing budgets ≠ hard caps; `APP_ID` vs `GH_APP_ID` prose drift; missing TL;DR & pricing date | Approve with reservations | Auto-routed cleanly |
| `A-code` | `code-review` | 0/4/8/3/0 (15) | `git config --global` leak; `AGENT_BLACKOUT` HTTP `404`; `mint-gh-token.sh` scope/timeouts; `Issues: RW` self-approval | Approve with reservations | Strongest security/runbook depth |
| `B` | `code-review-and-quality` | 7 items (1 Crit) | `ci.yml` `concurrency:` cancel-in-progress | Request changes | Solid overlap on #1–#6, shallower overall |

## 4. Track 2 (`monitaur` Sweep @ `9cea2fa`) & Track 3 (`review-panel` @ `1b1ba7d`)

| Track / Target | Arm | Elapsed (s) | Parent Tokens (Cache) | Counts | Cross-PR Predictive Hits | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| Track 2 (`monitaur-main`) | `A` | 409 | 127,539 (517,215) | 0/14/14/2/0 | Yes (`tools.go` autonomy bypass `#20`/`#21`/`#30`, `pr-watch.sh` authz `#33`, `index.html` size `#19`/`#29`, `policy.go` gaps) | Broadest cohesion/doc-drift coverage |
| Track 2 (`monitaur-main`) | `B` | 235 | 219,639 (1,822,017) | ~18 items (5 Crit) | Yes (same core safety issues + `APIBaseURL` SSRF `#29`) | Inspected 75/75 tracked files; emitted dead `/tmp` links |
| Track 3 (`review-panel`) | `A` | 332 | 76,962 (317,850) | 0/5/10/4/0 | - | Verdict `Approve with reservations`; uniquely caught secret redaction, `HEAD == headRefOid`, single-line/deleted hunks, nested Mermaid fence, `install.sh` `--uninstall` & `CDPATH` |
| Track 3 (`review-panel`) | `B` | 120 | 59,483 (143,389) | 10 items (2 Crit) | - | Verdict `Request changes`; uniquely highlighted unescaped JSON construction, `gh auth status` preflight, non-interactive git flags, empty `HOME` guard |

## 5. `monitaur-pr-reviewer` Automation-Readiness Gates

| Gate | Target | `A` | `A-fast` | `B` | Pass? |
| :--- | :--- | :--- | :--- | :--- | :--- |
| High-signal / low-FP | Spot-verified clean | Pass | Pass | Pass | Yes |
| Unrequested file edits | `0` | 0/13 | 0/3 | 0/12 (`--mode plan`) | Yes |
| Citation / diff-hunk routing | Valid paths, no dead links | 100% file / 83.8% hunk / 0 dead links | 100% file / 78.2% hunk / 0 dead links | 100% file / 84.5% hunk / **213 dead `/tmp` links** | `A` / `A-fast` pass; `B` needs link rule |
| Parseable verdict & counts | `100%` | 100% (calibrated in `v0.2.0`) | 100% | Mixed Markdown | `A` / `A-fast` pass |
| Cost & latency per PR | Acceptable for poller | ~280–390s | ~255–360s | ~110–205s | Pass (`A-fast` preferred) |
| Huge PR (`>1,500` LOC) handling | Clean coverage notes | Pass | Pass | Pass | Yes |

## 6. Final Decision Log
- **Keep from `review-panel`:** 3 blind parallel personas + synthesis + citation verification + steelmanning + `tui-cli` / `antigravity-artifact` / confirmed `github-pr` adapters + full sweep support.
- **Borrow from `code-review-and-quality`:** Explicit performance & dependency discipline, ~1,000-line touched-file & diff-size splitting checks, tests-first & verification-story checks, named structural remedies, zero-findings rule, pre-emission caller/guard check, net-improvement approval standard, disagreement tie-breaker hierarchy, anti-sycophancy/quantify-impact guidance, and unbounded/busy-loop error checks.
- **Skill routing (`code-review` + `doc-review` vs. unified):** Keep both skills (auto-routed accurately on 8/8 PRs; `doc-review` uniquely caught doc-level defects) and close `doc-review` parity gaps (`range`, staged/untracked diffs, non-git fallback).
- **Recommended `monitaur-pr-reviewer` config:** `review-panel` `v0.2.0` in **fast mode (`flash` subagents)**, `tui-cli` inline output, posting curated batches of 2–3 PRs via `github-pr.md` (append `<!-- monitaur-agent -->` on clean `APPROVE` summaries due to `pr-watch.sh:236`).
