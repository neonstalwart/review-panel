---
name: fleet
description: >-
  Inspect, broadcast to, pause, and resume review-panel-ctl automation fleets
  (issue workers, PR reviewers, and needs-human triage conversations) across
  any registered project or repository.
---

# Fleet Management (`review-panel-ctl fleet`)

Manage active `review-panel-ctl` autonomous conversations and automation pause state across any managed repository without maintaining repo-local fleet skill copies.

## Binary & Target Resolution

Choose one of two entrypoints:

1. **Installed plugin binary (recommended for interactive / cross-repo use):**
   ```bash
   ~/.gemini/config/plugins/review-panel/bin/review-panel-ctl fleet <subcommand> [flags]
   ```
   - Pass `--project <name>` to resolve `repo_dir` and `state_dir` from `~/.config/review-panel-ctl/projects.json` (optional `--registry <path>`).
   - Or pass `--repo <abs-repo-path>` (mutually exclusive with `--project`) to target a repository directly.
   - If neither `--project` nor `--repo` is given, `review-panel-ctl` infers the git repository root from the current working directory and reads `.review-panel-ctl.json` (if present) for `state_dir`.

2. **Pinned sidecar binary (when running inside or targeting a specific project's sidecar):**
   ```bash
   ~/.gemini/config/sidecars/<project>-<role>/review-panel-ctl fleet <subcommand> [flags]
   ```
   - Automatically targets the sidecar's pinned `PINNED_REPO_DIR` and `REVIEW_PANEL_CTL_STATE_DIR` from sibling `config.env` without needing `--project` or `--repo`.

*(Rules: `--project` and `--repo` are mutually exclusive; `--registry` requires `--project`.)*

## Subcommands

### 1. Inspect Fleet Status (`fleet status`)

Lists tracked reviewer, worker, and needs-human conversations along with live Antigravity Language Server run states, pause state, and blackout status:

```bash
~/.gemini/config/plugins/review-panel/bin/review-panel-ctl fleet status \
  --project <name> \
  [--group all|reviewers|workers|needs-human] \
  [--no-ls] \
  [--json]
```

- `--group` (default `all`): filter to `all`, `reviewers`, `workers`, or `needs-human`.
- `--no-ls`: skip live Language Server `GetConversation` lookups (offline/fast inspection of tracked state files only).
- `--json`: emit structured JSON output.

### 2. Broadcast to Tracked Conversations (`fleet broadcast`)

Send a message to matching tracked conversations via `agentapi send-message`. **Always preview with `--dry-run` first** before sending to multiple conversations.

```bash
# 1. Dry-run preview
~/.gemini/config/plugins/review-panel/bin/review-panel-ctl fleet broadcast \
  --project <name> \
  --group <all|reviewers|workers|needs-human> \
  [--pr <n1,n2>] \
  [--status <state>] \
  [--exclude <conv-id-1,conv-id-2>] \
  [--include-self] \
  [--include-archived] \
  [--title "<title>"] \
  --message "<message>" \
  --dry-run

# 2. Send after confirming matched targets
~/.gemini/config/plugins/review-panel/bin/review-panel-ctl fleet broadcast \
  --project <name> \
  --group <all|reviewers|workers|needs-human> \
  --message "<message>" \
  [--as-user] \
  [--model <model>] \
  [--json]
```

- Self-exclusion: the caller's `ANTIGRAVITY_CONVERSATION_ID` is excluded by default unless `--include-self` is passed.
- Archived conversations are skipped by default unless `--include-archived` is passed.
- `--pr <n1,n2>`: comma-separated PR numbers to target.
- `--status <state>`: filter by run/review state (e.g. `running`, `idle`, `completed`, `launched`).
- `--as-user` / `--model`: sidecar-only flags passed through to `agentapi send-message` (`--model` only takes effect when `--as-user` is also set).

### 3. Pause Automation (`fleet pause`)

Writes `<state-dir>/pause.json` so scheduled `gate`, `pr-watch poll`, `pr-review-gate`, and `needs-human poll` ticks exit cleanly with zero LLM tokens:

```bash
~/.gemini/config/plugins/review-panel/bin/review-panel-ctl fleet pause \
  --project <name> \
  [--reason "<reason>"] \
  [--until <RFC3339>] \
  [--json]
```

- `--reason`: human-readable reason surfaced in `fleet status` and gate logs (e.g. `"maintenance"`).
- `--until`: optional RFC3339 timestamp (e.g. `2026-12-30T18:00:00Z`) for automatic resume.

### 4. Resume Automation (`fleet resume`)

Removes `<state-dir>/pause.json` so scheduled automation resumes on the next tick:

```bash
~/.gemini/config/plugins/review-panel/bin/review-panel-ctl fleet resume \
  --project <name> \
  [--json]
```

## Operational Guardrails

- **Preview broadcasts first:** Always run `fleet broadcast --dry-run` before delivering a live broadcast unless explicitly targeting a single verified PR or conversation.
- **Drain before upgrades:** Use `fleet pause` and check `fleet status` before deploying sidecar binary upgrades or changing registry config.
- **Sandboxed execution:** `fleet status` (without `--no-ls`) and `fleet broadcast` communicate with the local Antigravity Language Server / `agentapi`; if blocked inside a sandbox, retry that command alone outside the sandbox.
