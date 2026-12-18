# Finding Schema

Every reviewer persona MUST emit findings using this schema so the orchestrator can verify citations, deduplicate, resolve conflicts, and render consistently across surfaces.

## Severity Levels

- `blocker`: Must fix before merge/adoption — correctness failure, security vulnerability, data loss, broken contract, or dangerous default.
- `high`: Significant bug, architectural/trust boundary flaw, missing critical test/invariant, or serious operational/doc hazard that should be fixed promptly.
- `medium`: Meaningful maintainability, design, test-gap, or clarity issue worth addressing in this change or near-term backlog.
- `low`: Minor cleanup, localized simplification, or non-urgent polish.
- `question`: Ambiguous intent, unverified assumption, or trade-off needing author confirmation before classifying as a defect.

## Confidence Levels

- `high`: Directly observed in inspected code, diff, docs, or command output.
- `medium`: Strong inference from partial context or adjacent call sites; note what remains unverified.
- `low`: Plausible hypothesis or risk flagged for author/orchestrator verification.

## Finding Format

Emit each finding as a consistent Markdown block (avoid raw JSON/YAML escaping pitfalls):

```markdown
### Finding: <concise imperative title>
- **severity:** blocker | high | medium | low | question
- **confidence:** high | medium | low
- **category:** <architecture | security | correctness | testing | readability | maintainability | docs>
- **location:** <relative/path:start-end | relative/path | repo-wide>
- **diff_scope:** <in-diff | adjacent | pre-existing | local | systemic>
- **claim:** <1-2 sentences stating the concrete defect or risk>
- **evidence:** <exact observed symbol, line, snippet, or doc excerpt — never fabricated>
- **impact:** <what breaks, degrades, or misleads in practice>
- **suggested_fix:** <specific, actionable remediation>
- **counter_argument:** <strongest steelman for why the current design might be intentional or acceptable>
```

### `diff_scope` Values
- Change reviews (`diff`, `range`, `pr`, targeted `files`):
  - `in-diff`: Directly introduced or modified by the target change.
  - `adjacent`: Existing code/doc immediately coupled to or exposed by the change.
  - `pre-existing`: Unrelated legacy issue noticed during inspection.
- Retrospective / codebase or doc-suite sweeps (`sweep`, `suite`):
  - `local`: Isolated to one file, package, or document.
  - `systemic`: Cross-cutting drift, repeated pattern, or repo-wide structural issue.

## Supporting Sections (Per Persona Output)

1. **Strengths** (2–4 concise bullets): Concrete things done well (good invariants, clean boundaries, strong tests, clear docs).
2. **Findings**: Ordered highest severity first, capped at the **12–15 highest-signal findings**. If more exist, add a one-line note summarizing how many lower-severity items were omitted.
3. **Coverage Notes**: Bullet list of files/modules/docs **inspected** vs. **skipped or not verified** (and why).

## Anti-Noise Rules

- **No generic checklist padding:** Only report issues grounded in observed files, lines, or symbols.
- **No speculative bugs without evidence:** If you cannot point to the exact code/doc path and failure mechanism, either investigate or omit.
- **Respect scope:** During small diffs/PRs, do not nitpick style on untouched code; label unavoidable nearby hazards as `adjacent` or `pre-existing`.
- **Steelman first:** Writing `counter_argument` is mandatory — if the steelman completely defeats the claim, drop the finding.
