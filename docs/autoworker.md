# Multi-Project `autoworker` Infrastructure

`cmd/autoworker` and `internal/autoworker` provide generic, pure-stdlib Go sidecar orchestration for any opted-in local repository:

- **`issue-worker`** (`autoworker gate`): polls open unblocked approved issues oldest-first, enforces upstream WIP throttling caps and live `agy usage --json` quota floors, and launches an isolated worktree conversation.
- **`pr-watcher`** (`autoworker pr-watch`): watches registered PRs for trusted review/comment feedback or failing CI checks, wakes the originating worker conversation, and archives conversations + removes worktrees on `MERGED`/`CLOSED`.
- **`pr-reviewer`** (`autoworker pr-review-gate` + `pr-review-{claim,release,checkout,cleanup,submit,publish,register,defer-blackout}`): runs `review-panel` strictly read-only in a `0700` detached worktree with Go-enforced `artifact` (default) / `draft` / `auto` modes, round/attempt caps, optional round-1 pending-review cap (disabled by default), and close/merge conversation archiving.

The standalone `review-panel` plugin (`plugin.json`, `skills/`, `shared/`, `install.sh`) remains completely decoupled from `autoworker`.

## Central Project Registry

Host-level configuration lives at `~/.config/autoworker/projects.json` (must be owned by the current user, non-symlink, and not group- or world-writable; mode `0600` recommended). See [`scripts/automations/projects.example.json`](../scripts/automations/projects.example.json) for a full example covering `review-panel` and `monitaur`.

### Configuration Precedence & Security Boundary

Precedence (highest to lowest):

1. Project entry in `~/.config/autoworker/projects.json`
2. Registry `defaults` block
3. Optional repo-local `<repoDir>/.autoworker.json` (strictly non-privileged keys only)
4. Built-in safe defaults (`pr_review_mode: "artifact"`, `blackout.enabled: false`, `max_pending_reviews: 0`, `max_open_agent_prs: 8`, `max_review_rounds: 5`, `max_review_attempts: 2`, `state_dir: ".autoworker"`)

`<repoDir>/.autoworker.json` is parsed with `DisallowUnknownFields()` and accepts only non-privileged defaults (`state_dir`, `branch_prefix`, `agent_marker`, `reviewer_marker_prefix`, `labels`, `min_quota_5h`, `min_quota_weekly`, `max_pending_reviews`, `max_open_agent_prs`, `max_review_rounds`, `max_review_attempts`, `worker_skill`, `worker_skill_path`, `reviewer_skill`, `reviewer_skill_path`). Privileged keys (`allowed_authors`, `pr_review_mode`, `verify_cmd`, `verify_access_grants`, `identities`, `blackout`, `repo_dir`, `github_repo`, `roles`) are rejected.

Installed sidecars live under `~/.gemini/config/sidecars/<project>-<role>/` (`0700` directory) with an `autoworker` binary (`0755`), least-privilege `sidecar.json` (`0600`), sibling pinned `config.env` (`0600`, opened with `O_NOFOLLOW`), and `.autoworker-managed` ownership marker (`0600`). At runtime, pinned `config.env` overrides ambient environment values and rejects `--repo` mismatches.

## WIP Throttling Caps

WIP throttling happens at intake (`gate`) alongside quota low-water marks (`MIN_QUOTA_5H`, `MIN_QUOTA_WEEKLY`), show-day blackouts, and cron pacing, rather than at the review outlet.

- **`max_open_agent_prs` (`MAX_OPEN_AGENT_PRS`, default `8`, `0` disables):** In `gate`, counts open PRs whose head branch starts with `branch_prefix` (default `auto/`) plus open non-PR `in_progress` issues without a matching open `<branch_prefix>issue-<N>` PR (no double-counting).
- **`max_pending_reviews` (`MAX_PENDING_REVIEWS`, default `0` / disabled):** Optional opt-in cap in `pr-review-gate`. Merged/closed archiving always runs first so closing PRs drains the backlog while throttled. Counts open non-draft PRs waiting on human action (completed review matching the current `headRefOid`, or labeled `needs_human_review`; PRs with newer pushed commits do not count against the cap). When enabled (`> 0`), it only gates initial (`round == 1`) reviews—`round > 1` re-reviews are never gated so in-flight PRs can always drain.

When throttled (and no eligible `round > 1` re-review exists in `pr-review-gate`), the gate exits cleanly with 0 LLM tokens and 0 `agy usage` calls.

## Optional Calendar Blackout

Calendar blackout gating is **off by default** (`blackout.enabled: false`). When enabled for a project, `RenderSidecarJSON` grants `pr-review-defer-blackout` and adds the blackout check clause to the role prompt. When disabled, `pr-review-defer-blackout` is omitted from `sidecar.json` and rejected at runtime when `BLACKOUT_ENABLED != 1`.

## Optional GitHub App Bot Identities

Each project may configure separate `identities.builder` and `identities.reviewer` blocks:

- **GitHub App (`app_id`, `installation_id`, `private_key_path`, `bot_login` — all required):** Mints short-lived RS256 JWTs and installation access tokens using pure Go stdlib (`crypto/rsa`). Private keys are opened with `O_NOFOLLOW` and must be owner-only (`0600`/`0400`). `bot_login` (e.g. `my-app[bot]`) is required so `gate`, `pr-watch`, and `pr-reviewer` all trust bot-authored PRs, drafts, markers, and reviews without extra `GET /app` calls.
- **Explicit token env var (`token_env`, optional `bot_login`):** Reads a pre-injected token from the named env var (fails closed if unset).
- **Default fallback:** Uses `GITHUB_TOKEN` / `GH_TOKEN` / `gh auth token` and falls back to `GET /user` with self-authored HTTP-422 guards (`PENDING` in `draft` mode, `COMMENT` in `auto`/publish mode).

When `bot_login` is configured, `pr-review-submit` and `pr-review-publish` compare against the PR author without requiring `GET /user` (allowing distinct `builder[bot]` / `reviewer[bot]` `APPROVE` and `REQUEST_CHANGES` reviews). Configured `identities.{builder,reviewer}.bot_login` entries (and the resolved reviewer actor on `submit`/`publish`) are automatically added to the trusted-author allowlist so `author_association: "NONE"` bot actors are accepted. Note: `identities.builder` authenticates `autoworker gate` and `pr-watch` API calls; launched worker LLM conversations still invoke `gh` with ambient/configured credentials unless a builder token is separately injected.

## CLI Usage

```bash
go build -o bin/autoworker ./cmd/autoworker

./bin/autoworker project list [--registry <path>] [--json]
./bin/autoworker project validate [--project <name>] [--registry <path>]
./bin/autoworker install --project <name> [--registry <path>] [--sidecars-dir <dir>] [--bin <path>] [--dry-run]
./bin/autoworker install-all [--registry <path>] [--sidecars-dir <dir>] [--bin <path>] [--dry-run]
./bin/autoworker uninstall --project <name> [--sidecars-dir <dir>] [--dry-run]

./bin/autoworker fleet status --project <name> [--no-ls] [--json]
./bin/autoworker fleet pause --project <name> --reason "maintenance"
./bin/autoworker fleet resume --project <name>
```

## Self-Hosting (`review-panel`)

`review-panel` ships non-privileged defaults in [`.autoworker.json`](../.autoworker.json) (`state_dir: ".review-panel"`, `blackout.enabled: false`). From `main` only (never from an unmerged branch):

```bash
./scripts/install_automation.sh --dry-run
./scripts/install_automation.sh
```

If `~/.config/autoworker/projects.json` exists, `scripts/install_automation.sh` installs from it; otherwise it generates a temporary `0600` registry defaulting `pr_review_mode` to `artifact`.

## Optional GitHub Issue Triage

[`.github/workflows/reusable-issue-triage.yml`](../.github/workflows/reusable-issue-triage.yml) provides a reusable `workflow_call` Gemini issue triage job outside the installed plugin payload. It injects `git ls-files` plus configured context files (32k chars/file), sends `GEMINI_API_KEY` via `x-goog-api-key`, retries transient `429`/`5xx`/transport errors with exponential backoff, configures `thinkingConfig`, checks `finishReason`, and only adds `agent:spec-ready` when **Open Questions / Decisions Needed** has no blocking questions and output was not truncated.

| Input | Default | Description |
| --- | --- | --- |
| `issue_number` | `""` | Issue number to triage (defaults to event issue number) |
| `model` | `gemini-3.5-flash-lite` | Gemini model name |
| `thinking_level` | `LOW` | `LOW`, `MEDIUM`, `HIGH`, or `""` to omit |
| `repo_context` | `this repository` | Short domain description for the prompt |
| `context_files` | `AGENTS.md,docs/ARCHITECTURE.md,README.md` | Comma-separated repo-relative context files (override if your repo lacks `docs/ARCHITECTURE.md`) |
| `spec_ready_label` | `agent:spec-ready` | Label applied when clear (`""` disables labeling) |

- **Self-hosted caller:** [`.github/workflows/issue-triage.yml`](../.github/workflows/issue-triage.yml) (requires `GEMINI_API_KEY` repo secret; optional `TRIAGE_MODEL` repo variable).
- **Private cross-repo access:** In `review-panel` → **Settings → Actions → General → Access**, select **Accessible from repositories owned by 'neonstalwart' user** so sibling private repos can call `neonstalwart/review-panel/.github/workflows/reusable-issue-triage.yml@main` without making this repo public.

## Migrating `monitaur`

1. Add a `monitaur` entry to `~/.config/autoworker/projects.json` based on `scripts/automations/projects.example.json` (preserving `state_dir: ".monitaur"`, `agent_marker: "<!-- monitaur-agent -->"`, `reviewer_marker_prefix: "monitaur-reviewer"`, `blackout.enabled: true`, and `blackout.calendar_id`).
2. Validate and preview without mutating live sidecars:
   ```bash
   ./bin/autoworker project validate --project monitaur
   ./bin/autoworker install --project monitaur --dry-run
   ```
3. Install sidecars from `main`, verify parity against `monitaur`'s existing `.monitaur/pr-watches.json`, `.monitaur/pr-reviews.json`, and `fleet status --project monitaur`, and confirm a clean gate tick in each role.
4. Once parity is verified, remove `monitaur`'s ad-hoc `cmd/autoworker`, `internal/autoworker/`, and static templates in a follow-up PR in `neonstalwart/monitaur`.
