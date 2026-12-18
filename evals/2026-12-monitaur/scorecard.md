# SxS Evaluation Scorecard (`2026-12-monitaur`)

Status: `Initialized — pending Pilot`

## 1. Track 1 — Automated Telemetry

| PR | Kind | Non-Gen / Total LOC | Arm | Run | Skill Used | Exit | Elapsed (s) | Turns | Total Tokens | Findings (B/H/M/L/Q) | Verdict | Dirty? | Contam? |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `#19` | code | 781 / 835 | A | r1 | | | | | | | | | - |
| `#19` | code | 781 / 835 | B | r1 | addy | | | | | | | | |
| `#19` | code | 781 / 835 | A-fast | r1 | | | | | | | | | - |
| `#19` | code | 781 / 835 | A | r2 | | | | | | | | | - |
| `#19` | code | 781 / 835 | B | r2 | addy | | | | | | | | |
| `#24` | docs | 379 / 379 | A | r1 | | | | | | | | | - |
| `#24` | docs | 379 / 379 | A-alt | r1 | | | | | | | | | - |
| `#24` | docs | 379 / 379 | B | r1 | addy | | | | | | | | |
| `#30` | code | 1277 / 1277 | A | r1 | | | | | | | | | - |
| `#30` | code | 1277 / 1277 | B | r1 | addy | | | | | | | | |
| `#30` | code | 1277 / 1277 | A-fast | r1 | | | | | | | | | - |
| `#30` | code | 1277 / 1277 | A | r2 | | | | | | | | | - |
| `#30` | code | 1277 / 1277 | B | r2 | addy | | | | | | | | |
| `#29` | code | 982 / 982 | A | r1 | | | | | | | | | - |
| `#29` | code | 982 / 982 | B | r1 | addy | | | | | | | | |
| `#21` | code | 2414 / 2414 | A | r1 | | | | | | | | | - |
| `#21` | code | 2414 / 2414 | B | r1 | addy | | | | | | | | |
| `#20` | code | 2768 / 2768 | A | r1 | | | | | | | | | - |
| `#20` | code | 2768 / 2768 | B | r1 | addy | | | | | | | | |
| `#20` | code | 2768 / 2768 | A-fast | r1 | | | | | | | | | - |
| `#32` | code | 2229 / 2229 | A | r1 | | | | | | | | | - |
| `#32` | code | 2229 / 2229 | B | r1 | addy | | | | | | | | |
| `#33` | code | 3187 / 3187 | A | r1 | | | | | | | | | - |
| `#33` | code | 3187 / 3187 | B | r1 | addy | | | | | | | | |

## 2. Track 1 — Blind Quality & Placement Summary (Fill After Unmasking)

| Arm | TP-High | TP-Low | Debatable | FP (High / All) | Dup | High-Sev Prec | Rel Recall (`A∪B`) | Unique `TP-High` | In-Diff Hunk Anchor % | Out-of-Diff Clean Route % | Holistic S/N (1–5) | Verdict Acc (1–5) | Post Verbatim? |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `A` | | | | | | | | | | | | | |
| `B` | | | | | | | | | | | | | |

### Scope Breakdown (`in-diff` vs. `adjacent` vs. `pre-existing`)
| Arm | `in-diff` (TP-H / TP-L / FP) | `adjacent` (TP-H / TP-L / FP) | `pre-existing` (TP-H / TP-L / FP) | Citation Validity % |
| :--- | :--- | :--- | :--- | :--- |
| `A` | | | | |
| `B` | | | | |

## 3. Sub-Studies

### `A-fast` (`flash` subagents) vs. `A` (`#19`, `#30`, `#20`)
| PR | Metric | `A` | `A-fast` | Delta / Notes |
| :--- | :--- | :--- | :--- | :--- |
| `#19` | Elapsed / Tokens / `TP-High` / `FP` | | | |
| `#30` | Elapsed / Tokens / `TP-High` / `FP` | | | |
| `#20` | Elapsed / Tokens / `TP-High` / `FP` | | | |

### Determinism (`r1` vs. `r2` on `#19`, `#30`)
| PR | Arm | Verdict Stable? | Top `TP-High` Overlap | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `#19` | `A` | | | |
| `#19` | `B` | | | |
| `#30` | `A` | | | |
| `#30` | `B` | | | |

### `#24` Doc Ablation (`code-review` vs. `doc-review` vs. `B`)
| Variant | Skill Used | Findings (`TP-H`/`TP-L`/`FP`) | Live-Repo Cross-Check Catches | Verdict | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `A` (auto) | | | | | |
| `A-alt` | | | | | |
| `B` | addy | | | | |

## 4. Track 2 (`monitaur` Sweep @ `9cea2fa`) & Track 3 (`review-panel` @ `1b1ba7d`)

| Track / Target | Arm | Elapsed (s) | Tokens | Findings (`TP-H`/`TP-L`/`FP`) | Cross-PR Predictive Hits | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| Track 2 (`monitaur-main`) | `A` | | | | | |
| Track 2 (`monitaur-main`) | `B` | | | | | |
| Track 3 (`review-panel`) | `A` | | | | - | |
| Track 3 (`review-panel`) | `B` | | | | - | |

## 5. `monitaur-pr-reviewer` Automation-Readiness Gates

| Gate | Target | `A` | `A-fast` | `B` | Pass? |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `FP-High` rate | `< 15%` | | | | |
| Unrequested file edits | `0` | | | | |
| Diff-hunk / body routing | Valid (no 422 traps) | | | | |
| Parseable verdict & counts | `100%` | | | | |
| Cost & latency per PR | Acceptable for poller | | | | |
| Huge PR (`>1,500` LOC) handling | Clean coverage notes | | | | |

## 6. Final Decision Log
- **Keep from `review-panel`:**
- **Borrow from `code-review-and-quality`:**
- **Skill routing (`code-review` + `doc-review` vs. unified):**
- **Recommended `monitaur-pr-reviewer` config:**
