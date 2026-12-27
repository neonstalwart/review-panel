# Review Panel

Standalone Antigravity plugin providing adversarial multi-persona **code** and **doc** reviews across multiple scopes (uncommitted diffs, commit ranges, GitHub PRs, targeted files, and full codebase/doc-suite retrospective sweeps) and multiple surfaces (Antigravity artifacts, `agy` TUI/CLI, and confirmed GitHub PR reviews).

## Directory Layout

```text
review-panel/
├── plugin.json
├── README.md
├── install.sh
├── cmd/review-panel-ctl/
├── internal/ctl/
├── scripts/
│   └── test.sh
├── shared/
│   ├── conversation-lifecycle.md
│   ├── finding-schema.md
│   ├── issue-worker.md
│   ├── orchestrator.md
│   ├── personas/
│   │   ├── architecture-security.md
│   │   ├── correctness-testing.md
│   │   └── readability-maintainability.md
│   └── surfaces/
│       ├── antigravity-artifact.md
│       ├── tui-cli.md
│       └── github-pr.md
└── skills/
    ├── code-review/
    │   └── SKILL.md
    └── doc-review/
        └── SKILL.md
```

## Installation

Requires Go (`go` on `PATH` or `/opt/homebrew/bin/go`, or set `GO_BIN`). Copy `plugin.json`, `skills/`, and `shared/` as real files and build `bin/review-panel-ctl` into Antigravity's global plugins directory (`~/.gemini/config/plugins/review-panel`). Copy-installing avoids Antigravity's symlink path-boundary restriction in sandboxed workspaces and scheduled automations, and automatically migrates legacy symlinks created by older versions:

```bash
./install.sh
```

Re-run `./install.sh` after pulling or editing `review-panel` to refresh the installed copy.

Uninstall the installed plugin copy:

```bash
./install.sh --uninstall
```

## Verification

```bash
./scripts/test.sh && go test ./... && go vet ./...
```

## Usage Examples

- **Antigravity (artifact):** `"Review my current uncommitted changes"` or `"Review PR #42 and produce a review artifact"`
- **Full codebase sweep:** `"Run a full codebase retrospective review of this repository"`
- **`agy` TUI/CLI:** `"Use code-review on HEAD~3..HEAD"` or `"Use doc-review on docs/ARCHITECTURE.md"`
- **Iterate & publish PR review:** Review and refine the generated artifact (`"Drop F4, mark F1-F3 approved to publish"`), then explicitly request publishing (`"Publish approved findings to PR #42 as REQUEST_CHANGES"`). Explicit requests submit directly when `headRefOid` matches with no verdict downgrade; a dry-run preview is shown when scope is ambiguous, the head commit is stale, or a self-authored PR downgrades the event.

## Cross-Tool Portability

- **Antigravity / `agy`:** `./install.sh` copies runtime files (`plugin.json`, `skills/`, `shared/`) and builds `bin/review-panel-ctl` into `~/.gemini/config/plugins/review-panel`. Re-run `./install.sh` to deploy updates.
- **Per-workspace registration:** Reference this directory in `.agents/plugins.json` (`entries`) or point another agent's skill loader at `skills/code-review/SKILL.md` and `skills/doc-review/SKILL.md` — all personas, orchestrator rules, and surface renderers live in self-contained Markdown under `shared/`.

## Multi-Project Automation (Optional)

Standalone `review-panel` plugin users do **not** need sidecars. For opted-in repositories that want scheduled autonomous issue building, PR feedback watching, and read-only `review-panel` PR reviewing, see [docs/review-panel-ctl.md](docs/review-panel-ctl.md).
