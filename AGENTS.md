# review-panel Agent Instructions

- **Deploy after plugin edits:** After modifying `plugin.json`, `skills/`, or `shared/`, always run `./scripts/test.sh` and then re-run `./install.sh` to refresh the installed copy at `~/.gemini/config/plugins/review-panel`. (Writing outside this workspace requires unsandboxed execution.)
- **Never revert `install.sh` to a symlink:** Antigravity resolves symlinks before enforcing path boundaries; a symlink to this checkout breaks `read_file` in sandboxed workspaces and scheduled automations (e.g., `monitaur-pr-reviewer`). Keep real-file copy-installs with the `.review-panel-installed-from` ownership marker.
- **Installed payload boundary:** [install.sh](./install.sh) copies only `plugin.json`, `skills/`, and `shared/` (never `.git/`, `evals/`, `scripts/`, `README.md`, or `AGENTS.md`).
