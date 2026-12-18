# Surface Adapter: Antigravity Artifact

Use this renderer when running inside Antigravity where `<appDataDir>/brain/<conversation-id>` is available.

## Output Target
Write a user-facing Markdown artifact to:
`<appDataDir>/brain/<conversation-id>/review-<slug>.md`
with `ArtifactMetadata`:
- `UserFacing: true`
- `RequestFeedback: false`
- `Summary`: 2–3 line summary of target, verdict/scorecard, and finding counts.

Choose `<slug>` from the target and strictly sanitize to `[a-z0-9-]+` (strip `/`, `..`, and whitespace; e.g., `pr-42`, `uncommitted-diff`, `main-head`, `codebase-sweep`, `architecture-doc`). On `iterate`, update the existing `review-<slug>.md` in place so finding IDs (`F1`, `F2`, ...) and statuses stay continuous.

## Artifact Template

````markdown
# Review: <Target Title>

| Field | Value |
| :--- | :--- |
| **Mode / Scope** | `<code | doc>` · `<diff | range | pr | files | sweep | suite>` |
| **Target** | `<branch/range, PR owner/repo#N @ headRefOid, or repo path>` |
| **Reviewed At** | `<YYYY-MM-DD HH:MM TZ>` |
| **Verdict & Risk** *(or Health)* | `<Verdict — Risk>` *(or `<Overall Sweep Summary>`)* |
| **Counts** | `<B> blocker · <H> high · <M> medium · <L> low · <Q> question` |
| **Personas** | Architecture & Security · Correctness & Testing · Readability & Maintainability |

## Executive Summary
<2–4 sentences: what the change/system does, key strengths, and the main risk/drift takeaways.>

## Recommended Next Actions
- [ ] **<Action>** (`F1`, `F2`) — <concrete next step>
- [ ] ...

<!-- Include ONLY when structurally helpful (multi-component flow, trust boundary, or sweep topology). Never use unsupported diagram types. Quote labels with parentheses or brackets. -->
## Architecture / Flow Overview
```mermaid
flowchart LR
  A["Component (Role)"] --> B["Component"]
```

<!-- Include ONLY for sweep / suite reviews -->
## Health Scorecard
| Dimension | Rating | Summary |
| :--- | :--- | :--- |
| Architecture & Security | `<Healthy | Needs attention | At risk>` | <1-line summary> |
| Correctness & Testing | `<Healthy | Needs attention | At risk>` | <1-line summary> |
| Readability & Maintainability | `<Healthy | Needs attention | At risk>` | <1-line summary> |

<!-- Include ONLY for sweep / suite reviews -->
## Drift & Cohesion
- <Cross-cutting drift, competing patterns, or doc-vs-code mismatches observed>

<!-- Include ONLY for sweep / suite reviews -->
## Prioritized Roadmap
- **Now:** <Blockers & high-risk items with F# refs>
- **Next:** <Medium cohesion, structural, and test-gap items with F# refs>
- **Later:** <Low-severity polish and cleanup with F# refs>

## Findings Overview
| ID | Sev | Conf | Personas | Scope | Location | Title | Status |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `F1` | blocker | high | Arch/Sec, Correctness | in-diff | [file.go#L12-L24](file:///abs/path/file.go#L12-L24) | <Title> | Open |

## Detailed Findings
Group under `### Blockers`, `### High`, `### Medium`, `### Low`, `### Open Questions` (omit empty groups):

#### `F1` — <Title>
- **Severity / Confidence:** `<sev>` / `<conf>`
- **Personas:** `<persona list>`
- **Scope / Status:** `<diff_scope>` · `<Open | Approved to publish | Deferred | Dismissed | Resolved | Published>`
- **Location:** [basename#L12-L24](file:///abs/path/file.go#L12-L24)
- **Claim:** <...>
- **Evidence:** <verified snippet, symbol, or reference>
- **Impact:** <...>
- **Suggested Fix:** <...>
- **Counter-Argument:** <...>

## Strengths
- <Verified strength with clickable file link if applicable>

## Disagreements & Dismissed
- <Persona conflict + orchestrator synthesis, or dropped/unverified claim with reason>

## Coverage & Scope Notes
- **Baseline Docs:** <AGENTS.md / ARCHITECTURE.md etc. or "None found">
- **Verification Story:** <author/CI checks observed vs. unverified>
- **Inspected:** <files/subsystems>
- **Sampled / Skipped / Limits:** <explicit boundaries or "Full target inspected">
````

## Chat Reply Rule
After creating or updating the artifact, **do not re-summarize its contents in chat**. Reply concisely (3–5 lines max) with:
- Clickable link to the artifact
- Verdict / Risk (or Scorecard) + severity counts
- 1-line next-step prompt (e.g., iterate on `F#`, apply approved fixes, or confirm to publish PR review)
