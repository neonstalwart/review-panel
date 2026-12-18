---
name: doc-review
description: >-
  Run an adversarial multi-persona documentation review across RFCs, design docs,
  ADRs, architecture specs, READMEs, runbooks, doc diffs/PRs, or full doc-suite
  audits. Uses the shared Architecture & Security, Correctness & Testing, and
  Readability & Maintainability personas with doc-specific lenses, cross-checking
  claims against the live repository when present.
---

# Doc Review

Coordinates the shared three-persona adversarial panel under `mode: doc`, verifies doc claims against the live repository when inside a codebase, and renders to Antigravity artifacts, `agy` TUI/CLI, or confirmed GitHub PR reviews.

## Protocol & Components

Follow [orchestrator.md](../../shared/orchestrator.md) with `mode: doc` and [finding-schema.md](../../shared/finding-schema.md).

- **Personas (blind parallel fan-out, using each file's `Doc Lens`):**
  - [architecture-security.md](../../shared/personas/architecture-security.md)
  - [correctness-testing.md](../../shared/personas/correctness-testing.md)
  - [readability-maintainability.md](../../shared/personas/readability-maintainability.md)
- **Surfaces:**
  - Antigravity artifact: [antigravity-artifact.md](../../shared/surfaces/antigravity-artifact.md)
  - `agy` TUI / CLI: [tui-cli.md](../../shared/surfaces/tui-cli.md)
  - GitHub PR publishing (confirmed only): [github-pr.md](../../shared/surfaces/github-pr.md)

## Target Resolution

| User Request | Resolved Scope | Primary Inputs |
| :--- | :--- | :--- |
| "review doc changes" | `diff` | `git diff` on changed doc files + repo context |
| "review PR #42 docs" | `pr` | `gh pr view`, `gh pr diff` |
| "review `DESIGN.md`" / RFC / ADR | `files` | Target doc(s) + referenced code/configs |
| "audit all docs" / "check doc drift" | `suite` | All Markdown/docs + code manifests/entrypoints for drift |
| Follow-up on existing doc review artifact | `iterate` | Update existing artifact IDs/statuses in place |
| "publish doc review to PR #42" | `publish` | [github-pr.md](../../shared/surfaces/github-pr.md) (mandatory dry-run confirm) |

## Doc-Specific Rules

- **Cross-check live repo:** Whenever inside a repository, verify cited file paths, symbols, CLI flags, Makefile targets, config keys, and architecture claims against actual source files.
- **Strictly read-only:** Never rewrite the documentation during a review; provide concrete suggested edits in findings.
