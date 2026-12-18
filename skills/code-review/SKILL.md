---
name: code-review
description: >-
  Run an adversarial multi-persona code review across uncommitted diffs, commit
  ranges, GitHub PRs, targeted files/modules, or full-repository retrospective
  sweeps. Synthesizes independent Architecture & Security, Correctness & Testing,
  and Readability & Maintainability reviews into an Antigravity artifact or
  compact TUI/CLI report, supports iterative refinement, and optionally publishes
  confirmed findings to GitHub PRs.
---

# Code Review

Coordinates three independent, read-only staff-engineer personas (`mode: code`), verifies every citation, deduplicates and ranks findings, and renders to the active surface.

## Protocol & Components

Follow [orchestrator.md](../../shared/orchestrator.md) with `mode: code` and [finding-schema.md](../../shared/finding-schema.md).

- **Personas (blind parallel fan-out):**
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
| "review uncommitted changes" / default | `diff` | `git status -s`, `git diff`, `git diff --cached` |
| "review `main..HEAD`" / commit range | `range` | `git log --oneline <range>`, `git diff <range>` |
| "review PR #42" / PR URL | `pr` | `gh pr view`, `gh pr diff` |
| "review `cmd/foo` / `file.go`" | `files` | Target files/dirs + direct callers/tests |
| "retrospective" / "full codebase sweep" / "audit repo" | `sweep` | Repo tree, manifests, churn hotspots, docs, tests (sharded if large) |
| Follow-up on existing review artifact | `iterate` | Update existing artifact IDs/statuses in place |
| "publish approved findings to PR #42" | `publish` | [github-pr.md](../../shared/surfaces/github-pr.md) (mandatory dry-run confirm) |

## Guardrails

- **Strictly read-only:** Never edit code, run formatters, or post PR comments during review.
- **Baseline contract:** Load and respect repo instruction/architecture docs (`AGENTS.md`, `GEMINI.md`, `DESIGN.md`, `docs/ARCHITECTURE.md`) when present.
- **Sweep discipline:** For full codebase sweeps on large repos, partition into cohesive subsystems first and report exact inspected vs. sampled vs. skipped coverage.
