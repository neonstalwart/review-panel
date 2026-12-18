# Surface Adapter: `agy` TUI / CLI

Use this renderer when running in `agy` TUI/CLI, headless terminal agents, or any surface without Antigravity's artifact pane.

## Formatting Rules
- **Terminal-friendly width:** Keep lines scannable (~100 columns max). Avoid wide multi-column Markdown tables that wrap poorly in terminals.
- **Plain references:** Use full repo-relative `relative/path:line-range` — never bare basenames and never ephemeral `/tmp` `file://` links.
- **No Mermaid:** Omit Mermaid diagrams unless the user explicitly asks for one.
- **Plain severity tags:** `[BLOCKER]`, `[HIGH]`, `[MEDIUM]`, `[LOW]`, `[Q]`.

## Output Order

```markdown
## Review: <Target> (<mode> · <scope>)
Verdict: <Verdict> | Risk: <Risk> | Counts: <B> blocker, <H> high, <M> medium, <L> low, <Q> question
(For sweeps: Scorecard: Arch/Sec=<...> | Correctness/Test=<...> | Readability/Maint=<...>)

### Recommended Next Actions
1. [ ] <Action> (F1, F2)
2. [ ] ...

### Findings
**[BLOCKER] F1: <Title>** (`path/to/file:12-24` | `in-diff` | conf: high | Arch/Sec, Correctness) *(append `| <Status>` on `iterate` or when non-`Open`)*
- Claim: <...>
- Evidence: <...>
- Impact: <...>
- Fix: <...>
- Counter-argument: <...>

(Repeat for remaining findings, omitting empty severity tiers; for sweeps include ### Drift & Cohesion and ### Roadmap: Now / Next / Later.)

### Strengths
- <...>

### Disagreements & Dismissed
- <...>

### Coverage
- Inspected: <...>
- Skipped / Sampled: <...>
```

## Artifact Saving Behavior
- Sanitize `<slug>` strictly to `[a-z0-9-]+` (strip `/`, `..`, and whitespace).
- If the host TUI/CLI exposes a dedicated artifact directory, write this full TUI Markdown report there (`review-<slug>.md`) and print its path alongside the compact summary above.
- Otherwise, **print the compact report inline** and only write a file if the user asks to save it (use the user-specified path or `mktemp` at mode `0600` — never predictable `/tmp/review-<slug>.md` and never silently create untracked files inside a git repo).
