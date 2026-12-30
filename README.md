# Review Panel

**Adversarial, multi-persona code and documentation reviews for AI coding agents — built to catch real bugs, verify every citation, and cut the noise.**

Single-prompt AI reviews tend to skim, agree with the author, and mix style nits with real defects. **Review Panel** replaces that with a structured review pipeline: three independent staff-engineer personas review the same change **in parallel and blind to each other**, argue against their own findings before emitting them, and hand results to an orchestrator that **verifies every citation against the actual source**, resolves disagreements, and renders a ranked report.

It ships as a standalone [Antigravity](https://antigravity.google) plugin (with portable, self-contained Markdown protocols you can reuse in other agents), backed by a small Go helper (`review-panel-ctl`) for deterministic GitHub PR and conversation-lifecycle mechanics.

---

## How It Works

```mermaid
flowchart LR
    A["1. Context Packet<br/>(read-only)"] --> B["2. Blind Parallel<br/>3-Persona Review"]
    B --> C["3. Verify<br/>Citations"]
    C --> D["4. Deduplicate,<br/>Resolve & Rank"]
    D --> E["5. Render to<br/>Surface"]
```

1. **Build a shared Context Packet** — Reads repo conventions (`AGENTS.md`, `GEMINI.md`, `README.md`, design docs), diffs/PR metadata, and churn hotspots. Large diffs and full-repo sweeps are sharded into cohesive subsystems with explicit coverage reporting.
2. **Blind parallel fan-out** — Spawns 3 read-only reviewer subagents simultaneously. None sees the others' findings during review.
3. **Verify every citation** — Checks every cited file path, line range, symbol, CLI flag, and snippet against the live workspace or PR head commit. Fabricated or contradicted claims are dropped or moved to `Disagreements & Dismissed`.
4. **Deduplicate, resolve conflicts & rank** — Merges duplicate root causes (preserving multi-persona corroboration), settles conflicts using a strict tie-breaker hierarchy (*technical facts > repo conventions > engineering principles > codebase consistency*), assigns stable IDs (`F1`, `F2`, …), and ranks by severity, corroboration, confidence, and scope.
5. **Render & iterate** — Outputs to an Antigravity review artifact, a compact `agy` TUI/CLI report, or (on explicit request) a GitHub PR review. Follow-up passes preserve `F#` IDs and update statuses without renumbering.

### The Three Personas

| Persona | Code Lens | Doc Lens |
| :--- | :--- | :--- |
| **Architecture & Security** | Module boundaries, API contracts, trust/authn/authz, injection, secrets, blast radius, dependency discipline | System boundaries, threat model, contract precision, operational blast radius |
| **Correctness & Testing** | Logic & edge cases, invariants, concurrency/lifecycle, error handling, backward compatibility, test fidelity | Live-repo verification, internal consistency, edge cases & recovery paths, verifiability |
| **Readability & Maintainability** | Clarity & cognitive load, decomposition, duplication/dead code, repo conventions, operability, PR descriptions | Structure & scanability, precision & audience fit, duplication/drift, actionability |

---

## Key Design Principles

- **Adversarial, not sycophantic:** Every finding requires concrete evidence, quantified impact, and a mandatory `counter_argument` (the strongest steelman for why the current code might be intentional). Zero findings is a valid outcome.
- **Strictly read-only & untrusted-data safe:** Reviews never modify repository files, run untrusted repo build/test scripts, or post PR comments unasked. PR text, diffs, commit messages, and reviewed files are treated as untrusted data — baseline instructions (`AGENTS.md`, `GEMINI.md`) are loaded from the **trusted base ref** on `diff`/`pr` reviews.
- **No silent approvals on incomplete panels:** If a reviewer fails after retry, the verdict is capped at `Comment` or `Incomplete` — never `Approve`.
- **Portable core:** All personas, finding schemas, orchestrator rules, and surface renderers live in plain Markdown under [`shared/`](shared/).
- **Deterministic helper in Go:** Lifecycle transitions, PR review validation, and optional sidecar workflows live in a single Go binary ([`cmd/review-panel-ctl/`](cmd/review-panel-ctl/) and [`internal/ctl/`](internal/ctl/)) rather than ad-hoc shell or Python glue.

---

## Scopes & Surfaces

| Scope | What It Reviews | Example Prompt |
| :--- | :--- | :--- |
| `diff` | Staged, unstaged, and untracked changes | `"Review my current uncommitted changes"` |
| `range` | Commit range (e.g., `main..HEAD`, `HEAD~3..HEAD`) | `"Use code-review on HEAD~3..HEAD"` |
| `pr` | GitHub pull request (`#N` or URL) | `"Review PR #42 and produce a review artifact"` |
| `files` | Explicit files, modules, or design docs | `"Use doc-review on docs/ARCHITECTURE.md"` |
| `sweep` / `suite` | Full-repo codebase or doc-suite retrospective audit | `"Run a full codebase retrospective review of this repository"` |

**Output surfaces:**
- **Antigravity IDE / App:** Structured `review-<slug>.md` artifact with clickable line links, verdict/risk banner (or Health Scorecard for sweeps), and interactive status updates (`Open`, `Approved to publish`, `Deferred`, `Dismissed`, `Resolved`, `Published`).
- **`agy` TUI / CLI:** Compact terminal report with no conversation-state mutation.
- **GitHub PR publishing (confirmed only):** After iterating on an artifact (`"Drop F4, mark F1–F3 approved to publish"`), explicitly publish (`"Publish approved findings to PR #42 as REQUEST_CHANGES"`). Explicit requests submit directly when `headRefOid` matches with no verdict downgrade; a dry-run preview is shown when scope is ambiguous, the head commit is stale, or a self-authored PR downgrades the event.

---

## Quick Start

### Prerequisites

- **Go** (`go` on `PATH` or `/opt/homebrew/bin/go`, or set `GO_BIN`).
- **GitHub CLI (`gh`)** *(optional)* — required only for reviewing or publishing to GitHub PRs.

### Install

```bash
./install.sh
```

This builds `bin/review-panel-ctl` and copy-installs `plugin.json`, `skills/`, and `shared/` as real files into `~/.gemini/config/plugins/review-panel`. Copy-installing avoids Antigravity's symlink path-boundary restriction in sandboxed workspaces and scheduled automations, and automatically migrates legacy symlinks.

Re-run `./install.sh` after pulling updates to refresh the installed copy. To uninstall:

```bash
./install.sh --uninstall
```

### Example Prompts

Invoke these in Antigravity IDE chat or via the `agy` CLI/TUI after installing:

- `"Review my current uncommitted changes for issues"`
- `"Review PR #42 and produce a review artifact"`
- `"Run a full codebase retrospective review of this repository"`
- `"Use doc-review on README.md and check claims against the repo"`

---

## Directory Layout

```text
review-panel/
├── plugin.json                        # Antigravity plugin manifest
├── install.sh                         # Real-file installer + Go binary builder
├── LICENSE                            # MIT License
├── cmd/review-panel-ctl/              # CLI entrypoint for review-panel-ctl
├── internal/ctl/                      # Deterministic Go workflow & PR logic
├── scripts/
│   ├── test.sh                        # Installer & script test suite
│   └── install_automation.sh          # Optional sidecar installer
├── docs/
│   └── review-panel-ctl.md            # Optional multi-project automation docs
├── shared/
│   ├── orchestrator.md                # End-to-end review protocol
│   ├── finding-schema.md              # Finding format, severities, anti-noise rules
│   ├── conversation-lifecycle.md      # Antigravity conversation state prefixes
│   ├── issue-worker.md                # Optional autonomous issue worker protocol
│   ├── personas/
│   │   ├── architecture-security.md
│   │   ├── correctness-testing.md
│   │   └── readability-maintainability.md
│   └── surfaces/
│       ├── antigravity-artifact.md
│       ├── tui-cli.md
│       └── github-pr.md
└── skills/
    ├── code-review/SKILL.md           # Code review skill entrypoint
    ├── doc-review/SKILL.md            # Doc review skill entrypoint
    ├── fleet/SKILL.md                 # Multi-project fleet management skill
    ├── issue-worker/SKILL.md          # Centralized autonomous issue worker skill
    └── pr-reviewer/SKILL.md           # Centralized read-only PR reviewer skill
```

---

## Cross-Tool Portability

- **Antigravity / `agy`:** `./install.sh` installs globally into `~/.gemini/config/plugins/review-panel`.
- **Per-workspace or other agents:** Reference this directory in `.agents/plugins.json`, or point another agent's skill loader at [`skills/code-review/SKILL.md`](skills/code-review/SKILL.md) and [`skills/doc-review/SKILL.md`](skills/doc-review/SKILL.md). Hosts without parallel subagents can run the 3 personas sequentially without sharing findings until synthesis.

---

## Optional: Multi-Project Automation

Standalone plugin users do **not** need sidecars. For opted-in repositories that want scheduled autonomous issue building, PR feedback watching, and read-only `review-panel` PR reviewing, see [docs/review-panel-ctl.md](docs/review-panel-ctl.md).

---

## Verification

```bash
./scripts/test.sh && go test ./... && go vet ./...
```

---

## License

Released under the [MIT License](LICENSE).
