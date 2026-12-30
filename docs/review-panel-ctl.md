# Multi-Project `review-panel-ctl` Infrastructure

`cmd/review-panel-ctl` and `internal/ctl` provide the single pure-stdlib Go binary backing all deterministic `review-panel` workflows—both interactive plugin lifecycle hooks and scheduled multi-project sidecar orchestration:

- **`lifecycle`** (`review-panel-ctl lifecycle`): manages Antigravity `ConversationService` title prefixes (`👤 <state-icon>` for `review-panel:manual`, single-slot `<state-icon>` for `review-panel:auto`, with states `⏳`/`❓`/`✋`/`🔴`/`⚠️`/`🟡`/`💤`/`🟢`/`✅`), origin tagging (`review-panel:manual` / `review-panel:auto`), and safe auto-archiving (`--archive-sweep`; only `done` / `✅` auto-archives, `clean` / `🟢` stays open until merge). Installed into `~/.gemini/config/plugins/review-panel/bin/review-panel-ctl` by `./install.sh`.
- **`issue-worker`** (`review-panel-ctl gate`): polls open unblocked approved issues oldest-first, enforces upstream WIP throttling caps and live `agy usage --json` quota floors, and launches an isolated worktree conversation.
- **`pr-watcher`** (`review-panel-ctl pr-watch`): watches registered PRs for trusted review/comment feedback or failing CI checks, wakes the originating worker conversation, and archives conversations + removes worktrees on `MERGED`/`CLOSED`.
- **`needs-human`** (`review-panel-ctl needs-human poll`, opt-in via `roles.needs_human.enabled: true`): polls open GitHub issues carrying the configured `labels.needs_human` label (default `agent:needs-human`, matched case-insensitively), starts a dedicated Antigravity conversation per issue seeded with the issue description and latest trusted comments wrapped in `<untrusted_github_content>` delimiters (with `❓` lifecycle prefix and `review-panel:auto` + `needs-human` tags), enforces dedicated lower quota floors (`needs_human_min_quota_5h` / `needs_human_min_quota_weekly`, default `0.10`), a per-poll launch cap (default `2`), a non-blocking poll lock, and a per-issue re-label cooldown (`needs_human_cooldown`, default `1h`), wakes still-open conversations on re-label after cooldown (or starts a new conversation if archived/deleted), and archives conversations when the label is removed or the issue is closed (skipping pinned or starred conversations). Mutating `gh` commands (`issue edit`/`comment`/`close`) are intentionally not pre-granted in `sidecar.json` so GitHub edits require interactive user approval.
- **`pr-reviewer`** (`review-panel-ctl pr-review-gate` + `pr-review-{claim,release,checkout,cleanup,submit,publish,merge,register,defer-blackout}`): runs `review-panel` strictly read-only in a `0700` detached worktree with Go-enforced `artifact` (default) / `auto` modes (`draft` is deprecated—emits a warning and steers toward `artifact` or `auto` because GitHub App `PENDING` drafts cannot be viewed by humans in the GitHub UI; iterate in the local `review-pr-<N>.md` artifact with clickable commit blob line links before publishing directly), round/attempt caps, optional round-1 pending-review cap (disabled by default), and close/merge conversation archiving.
- **`parked-audit`** (`review-panel-ctl parked-audit-gate`, opt-in via `roles.parked_audit.enabled: true`, default weekly Monday 9:00 AM `0 9 * * 1` in `cron_tz`): scans open issues without `labels.approved` or `labels.pr_ready` (skipping with 0 LLM tokens when none exist), enforces live Gemini quota floors and a non-blocking run lock, and launches a strictly read-only audit conversation (`shared/parked-audit.md` rendered into `<project>-parked-audit/parked-audit.md`) that emits a compact 60-second digest (newly unblocked, parked with met revisit triggers, top 3–5 stale unblocked `labels.spec_ready` issues older than `parked_audit_stale_days`, and potentially drifted/superseded specs) exclusively in the run transcript/log without mutating GitHub issues or labels.

## Event-Source & Handler Dispatch Boundary

Event sources (scheduled cron sidecars, manual CLI runs, and any future webhook adapter) are separated from role handlers by a thin dispatch contract in `internal/ctl/dispatch.go`:

- **Trigger-agnostic handlers (`gate.go`, `prwatch.go`, `prreview.go`, `needshuman.go`, `parked_audit.go`):** Handlers are idempotent, state-driven, and unaware of what triggered them—they never branch on cron vs. webhook vs. manual invocation and never accept untrusted external event payloads.
- **Role-dispatch contract (`DispatchTarget`, `RoleHandlerCommand`, `RoleDispatcher`):** Maps `(project, role)` to its canonical handler entrypoint (`gate`, `pr-watch poll`, `pr-review-gate`, `needs-human poll`, `parked-audit-gate`) and applies shared pre-handler guards (role validation, fail-closed `RepoDir` / normalized `StateDir`, and unconditional fleet pause checks) uniformly across event sources. Each CLI handler wraps execution with the non-blocking per-role run lock (`runWithCLIRoleLock` / `WithRoleRunLock`). `LaunchFunc` defaults to subprocess execution (`RunSubprocess`) while single-shot CLI `gate` may supply an exec-replacing launcher.
- **Process boundary for external adapters:** `cmd/review-panel-ctl`'s handlers rely on process-global env vars, `os.Chdir`, and a single sibling `config.env`. Long-lived or multi-project adapters (e.g., a webhook receiver) must dispatch across process boundaries by spawning the installed sidecar binary via `SidecarBinaryPath` + `RoleHandlerCommand` rather than calling `newCLIRoleDispatcher()` in-process.
- **Thin adapters:** `cmd/review-panel-ctl` subcommands (`gate`, `pr-watch poll`, `pr-review-gate`, `needs-human poll`, `parked-audit-gate`) parse flags and delegate through the shared dispatch boundary and pinned `config.env` resolution. `installer.go` builds `sidecar.json` `schedule` entries by prepending the cron expression to `RoleHandlerCommand`, keeping scheduling assumptions decoupled from role definitions.

## Central Project Registry

Host-level configuration lives at `~/.config/review-panel-ctl/projects.json` (with read-through fallback to legacy `~/.config/autoworker/projects.json` when the new path does not yet exist; must be owned by the current user, non-symlink, and not group- or world-writable; mode `0600` recommended). See [`scripts/automations/projects.example.json`](../scripts/automations/projects.example.json) for a full example covering `review-panel` and a generic secondary project (`example-app`).

### Configuration Precedence & Security Boundary

Precedence (highest to lowest):

1. Project entry in `~/.config/review-panel-ctl/projects.json` (or legacy `~/.config/autoworker/projects.json`)
2. Registry `defaults` block
3. Optional repo-local `<repoDir>/.review-panel-ctl.json` (with read-through fallback to legacy `<repoDir>/.autoworker.json`; strictly non-privileged keys only)
4. Built-in safe defaults (`pr_review_mode: "artifact"`, `blackout.enabled: false`, `max_pending_reviews: 0`, `max_open_agent_prs: 8`, `max_review_rounds: 10`, `max_review_attempts: 2`, `state_dir: ".review-panel-ctl"`)

`<repoDir>/.review-panel-ctl.json` is parsed with `DisallowUnknownFields()` and accepts only non-privileged defaults (`state_dir`, `branch_prefix`, `agent_marker`, `reviewer_marker_prefix`, `labels`, `min_quota_5h`, `min_quota_weekly`, `needs_human_min_quota_5h`, `needs_human_min_quota_weekly`, `needs_human_cooldown`, `parked_audit_stale_days`, `max_pending_reviews`, `max_open_agent_prs`, `max_review_rounds`, `max_review_attempts`, `worker_skill`, `worker_skill_path`, `reviewer_skill`, `reviewer_skill_path`). Privileged keys (`allowed_authors`, `pr_review_mode`, `verify_cmd`, `verify_access_grants`, `identities`, `blackout`, `repo_dir`, `github_repo`, `roles`, `webhook`) are rejected.

Configurable `labels` fields default to: `approved` (`agent:approved`), `in_progress` (`agent:in-progress`), `pr_ready` (`agent:pr-ready`), `needs_human` (`agent:needs-human` — issue-worker no-op/blocked handoff, distinct from PR reviews), `review_in_progress` (`agent:review-in-progress`), `needs_human_review` (`needs-human-review` — PR review round cap or stall escalation), `spec_ready` (`agent:spec-ready`), and `parked` (`parked` — checked by `review-panel-ctl install` when `roles.parked_audit.enabled` is `true`).

Installed sidecars live under `~/.gemini/config/sidecars/<project>-<role>/` (`0700` directory) with a `review-panel-ctl` binary (`0755`), least-privilege `sidecar.json` (`0600`), sibling pinned `config.env` (`0600`, opened with `O_NOFOLLOW`), and `.review-panel-ctl-managed` ownership marker (`0600`). For the `issue-worker` and `parked-audit` roles, `review-panel-ctl install` also renders the canonical shared procedures into `issue-worker.md` and `parked-audit.md` (`0600`) inside `<project>-issue-worker/` and `<project>-parked-audit/`. At runtime, pinned `config.env` overrides ambient environment values and rejects `--repo` mismatches.

### Migrating from `autoworker`

- **Drain active runs first:** Pause or wait for active sidecar runs to finish before upgrading, since `review-panel-ctl install` removes the legacy `autoworker` binary inside each managed sidecar directory immediately after installing `review-panel-ctl`.
- **Registry:** Existing `~/.config/autoworker/projects.json` files continue to work via read-through fallback. To migrate cleanly, move `~/.config/autoworker/projects.json` to `~/.config/review-panel-ctl/projects.json`.
- **Repo defaults:** Existing `<repoDir>/.autoworker.json` files continue to work via read-through fallback until renamed to `.review-panel-ctl.json`.
- **Environment variables:** `REVIEW_PANEL_CTL_STATE_DIR` replaces `AUTOWORKER_STATE_DIR` and `REVIEW_PANEL_CTL_ALLOW_UNPINNED` replaces `AUTOWORKER_ALLOW_UNPINNED`. Legacy `AUTOWORKER_STATE_DIR` is still read as a fallback when unpinned (and inside legacy pinned `config.env` files that omit `REVIEW_PANEL_CTL_STATE_DIR`); ambient `AUTOWORKER_STATE_DIR` is unset in pinned mode so it cannot override `config.env`.
- **Built-in defaults (`state_dir`, `agent_marker`, `reviewer_marker_prefix`):** Built-in defaults changed from `.autoworker`, `<!-- autoworker-agent -->`, and `autoworker-reviewer` to `.review-panel-ctl`, `<!-- review-panel-ctl-agent -->`, and `review-panel-ctl-reviewer`. Repositories relying on the old built-in defaults (without setting them in `projects.json` or `.autoworker.json`) should explicitly pin `state_dir: ".autoworker"`, `agent_marker: "<!-- autoworker-agent -->"`, and `reviewer_marker_prefix: "autoworker-reviewer"` until existing `.autoworker/pr-{watches,reviews}.json` files and open PR markers finish migrating.
- **Sidecars:** Re-running `review-panel-ctl install --project <name>` (or `./scripts/install_automation.sh` from `main`) installs `review-panel-ctl` + `.review-panel-ctl-managed` and automatically removes legacy `autoworker` binaries and `.autoworker-managed` markers inside each managed sidecar directory. `review-panel-ctl uninstall` recognizes both `.review-panel-ctl-managed` and legacy `.autoworker-managed`.

## WIP Throttling Caps

WIP throttling happens at intake (`gate`) alongside quota low-water marks (`MIN_QUOTA_5H`, `MIN_QUOTA_WEEKLY`), show-day blackouts, and cron pacing, rather than at the review outlet.

- **`max_open_agent_prs` (`MAX_OPEN_AGENT_PRS`, default `8`, `0` disables):** In `gate`, counts open PRs whose head branch starts with `branch_prefix` (default `auto/`) plus open non-PR `in_progress` issues without a matching open `<branch_prefix>issue-<N>` PR (no double-counting).
- **`max_pending_reviews` (`MAX_PENDING_REVIEWS`, default `0` / disabled):** Optional opt-in cap in `pr-review-gate`. Merged/closed archiving always runs first so closing PRs drains the backlog while throttled. Counts open non-draft PRs waiting on human action (completed review matching the current `headRefOid`, or labeled `needs_human_review`; PRs with newer pushed commits do not count against the cap). When enabled (`> 0`), it only gates initial (`round == 1`) reviews—`round > 1` re-reviews are never gated so in-flight PRs can always drain.
- **Reviewer-declared stall/oscillation & `max_review_rounds` (default `10`):** `pr-review-gate` remains strictly 0-token and enforces `max_review_rounds` as a deterministic runaway backstop. On `round > 1`, the reviewer may also call `pr-review-register --progress <stalled|oscillating> --progress-reason "<rationale>"`: in `artifact` mode this records `progress` / `progress_reason` in `pr-reviews.json` and logs a warning only; in `draft` / `auto` modes it additionally applies `needs_human_review` and posts a deduplicated PR notice comment stamped with `agent_marker`. Removing `needs_human_review` is sufficient to resume automated reviews.

When throttled (and no eligible `round > 1` re-review exists in `pr-review-gate`), the gate exits cleanly with 0 LLM tokens and 0 `agy usage` calls.

## Optional Calendar Blackout

Calendar blackout gating is **off by default** (`blackout.enabled: false`). When enabled for a project, `RenderSidecarJSON` grants `pr-review-defer-blackout` and adds the blackout check clause to the role prompt. When disabled, `pr-review-defer-blackout` is omitted from `sidecar.json` and rejected at runtime when `BLACKOUT_ENABLED != 1`.

## Optional GitHub App Bot Identities

Each project may configure separate `identities.builder` and `identities.reviewer` blocks in `~/.config/review-panel-ctl/projects.json` (`identities` is a privileged key and is rejected in repo-local `.review-panel-ctl.json`):

- **GitHub App (`client_id`, `installation_id`, `private_key_path`, `bot_login` — all required):** Mints short-lived RS256 JWTs (9-minute TTL) using `client_id` (e.g. `Iv23li...`) as the JWT `iss` claim and exchanges them for installation access tokens (`POST /app/installations/{installation_id}/access_tokens`) using pure Go stdlib (`crypto/rsa`). Private keys are opened with `O_NOFOLLOW`, must be regular non-symlink files `<= 64 KiB`, and must be owner-only (`0600` or `0400`). `bot_login` (e.g. `my-app[bot]`) is required so `gate`, `pr-watch`, and `pr-reviewer` all trust bot-authored PRs, drafts, markers, and reviews without extra `GET /app` calls.
- **Explicit token env var (`token_env`, optional `bot_login`):** Reads a pre-injected token from the named env var (fails closed if unset).
- **Default fallback:** Uses `GITHUB_TOKEN` / `GH_TOKEN` / `gh auth token` and falls back to `GET /user` with self-authored HTTP-422 guards (`COMMENT` in `auto` mode, and `PENDING` in deprecated `draft` mode).

When `bot_login` is configured, `pr-review-submit` and `pr-review-publish` compare against the PR author without requiring `GET /user` (allowing distinct `builder[bot]` / `reviewer[bot]` `APPROVE` and `REQUEST_CHANGES` reviews). Configured `identities.{builder,reviewer}.bot_login` entries (and the resolved reviewer actor on `submit`/`publish`) are automatically added to the trusted-author allowlist so `author_association: "NONE"` bot actors are accepted.

**Multi-project reuse & local git authorship:**
- **Reuse across projects:** One builder GitHub App and one reviewer GitHub App can be reused across multiple `review-panel`-managed projects under the same GitHub account—install both apps on all target repositories and reference the same `client_id`, `installation_id`, `private_key_path`, and `bot_login` in each project entry. *(Note: GitHub App permissions and minted installation tokens apply across every repository on the same `installation_id` because `ExchangeInstallationToken` posts `{}` without a `repositories` filter—for example, enabling `Contents: Read and write` on a shared reviewer app for `pr-review-merge` grants it to all installed repos; use a separate app when strict per-repo isolation matters.)*
- **Local git commit authorship unchanged:** GitHub App identities only authenticate `review-panel-ctl` REST API calls (`gate`, `pr-watch`, `pr-review-*`). Local git commits created by `issue-worker` continue to use your configured `git config user.name` and `user.email`, and `git push` continues to use your local git/SSH credentials unless you separately inject an HTTPS token.

### Step-by-Step GitHub App Setup

1. **Create two GitHub Apps** (one builder, one reviewer) at **GitHub → Settings → Developer settings → GitHub Apps → New GitHub App**:
   - **GitHub App name:** Must be globally unique across GitHub (e.g. `<handle>-review-panel-builder` and `<handle>-review-panel-reviewer`). The resulting `bot_login` is `<app-slug>[bot]` (shown in `https://github.com/apps/<app-slug>`).
   - **Homepage URL:** Any valid URL (e.g. your repository URL).
   - **Identifying and authorizing users (Callback URL):** Leave blank / disabled (no OAuth user flow).
   - **Webhook:** Uncheck **Active** (no webhook URL or secret required; `review-panel-ctl` polls).
   - **Repository permissions:** Set the least-privilege permissions from the [Endpoint-Verified Permissions Matrix](#endpoint-verified-permissions-matrix) below.
   - **Where can this GitHub App be installed?:** Select **Only on this account**.

2. **Generate and secure `.pem` private keys:**
   On each app's **General** page, click **Generate a private key** (RSA PKCS#1 or PKCS#8 PEM). Move both keys into an owner-only directory as regular, non-symlink `0600` files:
   ```bash
   mkdir -p ~/.config/review-panel-ctl/keys
   chmod 700 ~/.config/review-panel-ctl/keys
   mv ~/Downloads/<builder-app>.*.private-key.pem ~/.config/review-panel-ctl/keys/builder.pem
   mv ~/Downloads/<reviewer-app>.*.private-key.pem ~/.config/review-panel-ctl/keys/reviewer.pem
   chmod 600 ~/.config/review-panel-ctl/keys/builder.pem ~/.config/review-panel-ctl/keys/reviewer.pem
   ```

3. **Install both apps on target repositories:**
   On each app's **Install App** tab, click **Install** for your account, select **Only select repositories** (least-privilege), and choose every repository managed by `review-panel-ctl`. When onboarding a new project later, add that repository to the existing installation instead of creating new apps.

4. **Read `client_id`, `installation_id`, and `bot_login`:**
   - **`client_id`:** String labeled **Client ID** on the app's **General** settings page (e.g. `"Iv23li..."`).
   - **`installation_id`:** Positive integer in the installation configuration URL: `https://github.com/settings/installations/<installation_id>` (also accessible via **Settings → Applications → Installed GitHub Apps → Configure**). Must be a quoted JSON string (e.g. `"98765432"`) in `projects.json`.
   - **`bot_login`:** `<app-slug>[bot]` (exact slug from `https://github.com/apps/<app-slug>`, with `[bot]` suffix).

5. **Configure `~/.config/review-panel-ctl/projects.json`:**
   Add an `identities` block to each project entry (`~/` in `private_key_path` is expanded at resolve/install time and pinned as an absolute path in each sidecar's `0600` `config.env`):
   ```json
   "identities": {
     "builder": {
       "client_id": "Iv23liBuilderExample",
       "installation_id": "98765432",
       "private_key_path": "~/.config/review-panel-ctl/keys/builder.pem",
       "bot_login": "<handle>-review-panel-builder[bot]"
     },
     "reviewer": {
       "client_id": "Iv23liReviewerExample",
       "installation_id": "87654321",
       "private_key_path": "~/.config/review-panel-ctl/keys/reviewer.pem",
       "bot_login": "<handle>-review-panel-reviewer[bot]"
     }
   }
   ```
   `review-panel-ctl install` pins `identities.builder` into `<project>-issue-worker/config.env`, `<project>-pr-watcher/config.env`, `<project>-needs-human/config.env`, and `<project>-parked-audit/config.env`, and pins `identities.reviewer` into `<project>-pr-reviewer/config.env`.

### Endpoint-Verified Permissions Matrix

#### Required by Unattended `review-panel-ctl` CLI

Every permission below corresponds to the exact REST endpoints called in `internal/ctl/github.go`:

| Repository Permission | Builder (`identities.builder`) | Reviewer (`identities.reviewer`) | Verified Endpoints & `review-panel-ctl` Commands |
| :--- | :--- | :--- | :--- |
| **Metadata** | Read-only *(automatic)* | Read-only *(automatic)* | Required automatically by GitHub Apps when any repo permission is enabled. |
| **Issues** | **Read-only** | **Read and write** | Builder: `GET /issues`, `GET /issues/{n}/dependencies/blocked_by` (`gate`, `parked-audit-gate` / `parked-audit-scan`); `GET /issues/{n}/comments` (`pr-watch poll`); `GET /issues`, `GET /issues/{n}`, `GET /issues/{n}/comments` (`needs-human poll`). Reviewer: `GET /issues/{n}/comments` (`pr-review-gate`, `pr-review-register`); `POST /issues/{n}/comments` (`pr-review-register` when `stalled`/`oscillating`); `POST /issues/{n}/labels` (`pr-review-gate`, `pr-review-claim`, `pr-review-register`); `DELETE /issues/{n}/labels/{label}` (`pr-review-release`, `pr-review-merge`). |
| **Pull requests** | **Read-only** | **Read and write** | Builder: `GET /pulls` (`gate`); `GET /pulls/{n}`, `GET /pulls/{n}/reviews`, `GET /pulls/{n}/comments` (`pr-watch poll`). Reviewer: `GET /pulls`, `GET /pulls/{n}`, `GET /pulls/{n}/reviews` (`pr-review-gate`, `pr-review-*`); `GET /pulls/{n}/reviews/{id}/comments`, `POST /pulls/{n}/reviews`, `DELETE /pulls/{n}/reviews/{id}`, `POST /pulls/{n}/reviews/{id}/events` (`pr-review-submit`, `pr-review-publish`); `GET /pulls/{n}/files`, `PUT /pulls/{n}/merge` (`pr-review-merge`). |
| **Checks** | **Read-only** | **Read-only** | `GET /commits/{sha}/check-runs` — Builder (`pr-watch poll` failed CI detection) and Reviewer (`pr-review-merge` check gate). |
| **Commit statuses** | **Read-only** | **Read-only** | `GET /commits/{sha}/status` — Builder (`pr-watch poll` legacy status checks) and Reviewer (`pr-review-merge` status gate). |
| **Contents** | **No access** | **No access** *(or **Read and write** only for `pr-review-merge`)* | Unattended `artifact`/`draft`/`auto` review flows do not need `Contents`. Required as **Read and write** only when running interactive `pr-review-merge` (merging writes to the base branch, and `--delete-branch` calls `DELETE /git/refs/heads/{branch}`). |
| **Actions** | **No access** | **No access** | Neither role calls `/actions/*`; CI check inspection uses the Checks and Commit statuses endpoints above. |

#### Optional Additions for Interactive / LLM Worker Conversations

By default, `identities.builder` authenticates `review-panel-ctl gate`, `pr-watch`, `needs-human`, and `parked-audit-gate` / `parked-audit-scan` API calls only; launched worker/triage LLM conversations still invoke `gh` with ambient/configured credentials unless a builder token is separately injected. If you inject the builder installation token into worker `gh` / HTTPS `git` calls, also grant on the **Builder** app:

| Repository Permission | Level | Purpose in Worker Conversations |
| :--- | :--- | :--- |
| **Issues** | **Read and write** | `gh issue create` (opening `agent:needs-human` follow-up issues — configurable via `labels.needs_human` — for deferred out-of-scope work), `gh issue edit` (adding/removing `agent:in-progress`, `agent:approved`, `agent:pr-ready`, and `agent:needs-human`), and `gh issue comment` (blocker/no-op comments). |
| **Pull requests** | **Read and write** | `gh pr create` and `gh pr comment`. |
| **Contents** | **Read and write** | Only if pushing `auto/issue-*` branches over HTTPS with the builder token (not needed when pushing via local SSH keys). |

### Validation, Multi-Project Deploy & Live Token-Mint Verification

Run build and deployment commands from a clean `main` checkout (never from a worktree or unmerged branch):

1. **Build and validate the registry:**
   ```bash
   go build -o bin/review-panel-ctl ./cmd/review-panel-ctl
   ./bin/review-panel-ctl project validate
   ```
   `project validate` checks that the registry is owned by the current user, non-symlink, and not group- or world-writable (mode `0600` recommended), validates strict JSON schema (including quoted string values for `client_id` / `installation_id`), checks `client_id` format, positive-integer `installation_id`, `bot_login` presence, and `private_key_path` expansion across every project (or a single project with `--project <name>`). `.pem` file existence and owner-only (`0600`/`0400`) permissions are checked at runtime in step 3 rather than during `project validate`.

2. **Preview and deploy across all projects:**
   ```bash
   ./bin/review-panel-ctl install-all --dry-run
   ./bin/review-panel-ctl install-all
   ```
   This atomically updates `~/.gemini/config/sidecars/<project>-{issue-worker,pr-watcher,pr-reviewer,needs-human,parked-audit}/` with the binary, least-privilege `sidecar.json`, and pinned `0600` `config.env` containing `GITHUB_APP_CLIENT_ID`, `GITHUB_APP_INSTALLATION_ID`, `GITHUB_APP_PRIVATE_KEY_PATH`, and `GITHUB_BOT_LOGIN`.

3. **Verify live token minting (zero-mutation dry runs):**
   Exercise each installed sidecar against GitHub to confirm `O_NOFOLLOW`/`0600` key loading, RS256 JWT signing, installation token exchange (`POST /app/installations/{id}/access_tokens`), and repository API permissions without mutating GitHub state or launching an LLM conversation:
   ```bash
   # Builder identity (mints builder installation token and queries issues/PRs; /usr/bin/true is a no-op)
   ~/.gemini/config/sidecars/<project>-issue-worker/review-panel-ctl gate --repo <repo-dir> -- /usr/bin/true

   # Reviewer identity (mints reviewer installation token and queries open PRs/reviews in dry-run mode)
   PR_REVIEW_DRY_RUN=1 ~/.gemini/config/sidecars/<project>-pr-reviewer/review-panel-ctl pr-review-gate --repo <repo-dir> -- /usr/bin/true
   ```
   A clean exit (`0`) with normal `gate:` / `pr-review-gate:` status output confirms live token minting and read-only repo access are working. *(Caveats: both `gate` and `pr-review-gate` exit `0` before loading credentials or minting a token if the fleet is paused, so resume first when verifying; write endpoints and `/check-runs`/`/status` are exercised on the first live `pr-watch` / `pr-review-*` call.)* If verification fails:
   - `private key: ...` → ensure the `.pem` file is a non-symlink regular file owned by you with `chmod 600`.
   - `HTTP 401` on `/access_tokens` → recheck `client_id` and that the `.pem` matches that app (and system clock skew).
   - `HTTP 403` or `HTTP 404` on `/repos/...` → confirm the app is installed on the target repository (`installation_id`) with the permissions in the table above.

## Optional Webhook Serve Adapter (Poke-Only Fast Path)

Default deployment remains polling-only via scheduled cron sidecars. When lower pickup latency is desired, `review-panel-ctl webhook serve` runs an optional, pure-stdlib (`net/http`, `crypto/hmac`, `crypto/sha256`) poke-only HTTP adapter that binds to `127.0.0.1:8787` by default (expose externally only behind a TLS tunnel such as Tailscale Funnel or `cloudflared`).

### Host-Level Configuration

Configure `webhook` strictly at the top level of `~/.config/review-panel-ctl/projects.json` (rejected in repo-local `.review-panel-ctl.json`):

```json
"webhook": {
  "listen_addr": "127.0.0.1:8787",
  "secret_path": "~/.config/review-panel-ctl/webhook.secret",
  "debounce_seconds": 5
}
```

- **`listen_addr`:** Defaults to `127.0.0.1:8787` and requires an explicit host (`host:port`) to prevent accidental wildcard binds (`:8787`). Can also be overridden per invocation with `--listen`.
- **`secret_path`:** Required by `webhook serve`. Loaded with `O_NOFOLLOW` and must be a regular, non-symlink file owned by the current user with owner-only permissions (`0600` or `0400`, `<= 4 KiB`).
- **`debounce_seconds`:** Coalescing window per `(project, role)` lane (default `5`; must be `>= 0`).

### Security & Dispatch Contract

- **Constant-time HMAC-SHA256 verification:** Every `POST /webhook` request must carry a valid `X-Hub-Signature-256: sha256=<hex>` header verified with `crypto/hmac.Equal` against the raw body; invalid or missing signatures return `401 Unauthorized`.
- **Body size cap & delivery deduplication:** Request bodies are capped at 1 MiB (`413 Request Entity Too Large` if exceeded). `X-GitHub-Delivery` IDs are deduplicated in memory (bounded TTL cache, recorded only after signature verification succeeds so unauthenticated traffic cannot poison the cache).
- **Envelope-only poke routing (event-driven roles):** Only `X-GitHub-Event`, `action`, and `repository.full_name` are inspected to map events to the four event-driven enabled roles (`issue-worker`, `pr-watcher`, `pr-reviewer`, `needs-human`) for the matching project (`parked-audit` is cron-only). Untrusted payload fields are never forwarded to handlers.
- **Immediate `202 Accepted` + shared debounce/lock boundary:** Valid signed deliveries return `202 Accepted` immediately (with `GET /healthz` for local tunnel liveness). Coalesced triggers probe the per-role non-blocking run lock (`WithRoleRunLock`, scheduling a follow-up retry on `ErrLockBusy`) and spawn each installed sidecar binary (`SidecarBinaryPath` + `RoleHandlerCommand`), preserving pinned `config.env`, trusted-author checks, fleet pause, and quota gates. Keep slow cron polling enabled as the reconciliation fallback for machine sleep, tunnel drops, quota resets, and cooldown expiry.

## CLI Usage

```bash
go build -o bin/review-panel-ctl ./cmd/review-panel-ctl

./bin/review-panel-ctl lifecycle [--state <state>] [--origin <manual|auto>] [--fallback-title "<safe label>"] [--no-auto-archive] [--archive-sweep] [--project-id <id>] [--dry-run] [--json]
./bin/review-panel-ctl needs-human poll [--repo <dir>]
./bin/review-panel-ctl parked-audit-gate [--repo <dir>] -- <cmd...>
./bin/review-panel-ctl parked-audit-scan [--repo <dir>] [--json]
./bin/review-panel-ctl webhook serve [--registry <path>] [--sidecars-dir <dir>] [--listen <addr>]

./bin/review-panel-ctl project list [--registry <path>] [--json]
./bin/review-panel-ctl project validate [--project <name>] [--registry <path>]
./bin/review-panel-ctl install --project <name> [--registry <path>] [--sidecars-dir <dir>] [--bin <path>] [--dry-run] [--skip-label-check]
./bin/review-panel-ctl install-all [--registry <path>] [--sidecars-dir <dir>] [--bin <path>] [--dry-run] [--skip-label-check]
./bin/review-panel-ctl uninstall --project <name> [--sidecars-dir <dir>] [--dry-run]

./bin/review-panel-ctl fleet status --project <name> [--group all|reviewers|workers|needs-human] [--no-ls] [--json]
./bin/review-panel-ctl fleet pause --project <name> --reason "maintenance"
./bin/review-panel-ctl fleet resume --project <name>
```

## Self-Hosting (`review-panel`)

`review-panel` ships non-privileged defaults in [`.review-panel-ctl.json`](../.review-panel-ctl.json) (`state_dir: ".review-panel"`, `blackout.enabled: false`). From `main` only (never from an unmerged branch):

```bash
./scripts/install_automation.sh --dry-run
./scripts/install_automation.sh
```

If `~/.config/review-panel-ctl/projects.json` (or legacy `~/.config/autoworker/projects.json`) exists, `scripts/install_automation.sh` runs `install-all` to update sidecars for all registered projects (set `PROJECT_NAME=<name>` in the environment or `ENV_FILE`, default `local/automation.env`, to target a single project); otherwise it generates a temporary `0600` registry defaulting `pr_review_mode` to `artifact`.

## Optional GitHub Issue Triage

[`.github/workflows/reusable-issue-triage.yml`](../.github/workflows/reusable-issue-triage.yml) provides a reusable `workflow_call` Gemini issue triage job outside the installed plugin payload. It injects `git ls-files` plus configured context files (32k chars/file), wraps issue title and body in untrusted-data XML delimiters (neutralizing embedded tag variants), sends `GEMINI_API_KEY` via `x-goog-api-key`, retries transient `429`/`5xx`/transport errors with exponential backoff, configures `thinkingConfig`, skips untrusted `issues` events outside `OWNER`/`MEMBER`/`COLLABORATOR`, fails closed on non-`STOP` `finishReason`, and only adds `agent:spec-ready` when **Open Questions / Decisions Needed** has no blocking questions and the author association is `OWNER`, `MEMBER`, or `COLLABORATOR`.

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

## Centralized Plugin Skills & Consumer Skill Contract

`./install.sh` installs three centralized automation skills alongside `code-review` and `doc-review` into `~/.gemini/config/plugins/review-panel/skills/`:

- **`fleet`** ([`skills/fleet/SKILL.md`](../skills/fleet/SKILL.md)): generic wrapper around `review-panel-ctl fleet {status,broadcast,pause,resume}` supporting `--project <name>`, `--repo <dir>`, or pinned sidecar binaries. Downstream repositories (for example, `monitaur`) can delete any repo-local `*-fleet` skill copies and invoke the installed `fleet` skill directly.
- **`issue-worker`** ([`skills/issue-worker/SKILL.md`](../skills/issue-worker/SKILL.md)): centralized entrypoint delegating to the single canonical procedure in [`shared/issue-worker.md`](../shared/issue-worker.md) (GitHub label setup, oldest-first `agent:approved` polling and native `blocked_by` checks, isolated worktree creation, direct `gh` invocation without `cd ... &&` chaining, scratch-file `--body-file` usage, rebase-conflict handling, no-op/blocked handoff, and `lifecycle --state done --origin auto` on empty-queue exits, quota/blackout deferrals, and handoffs when `needs_human.enabled` is true—or `--state waiting` otherwise—swept periodically by `gate`, `pr-watch poll`, and `pr-review-gate`). For sandboxed scheduled sidecar runs, `review-panel-ctl` also embeds `shared/issue-worker.md` at build time and renders project-specific values into `~/.gemini/config/sidecars/<project>-issue-worker/issue-worker.md` (`0600`) during `review-panel-ctl install` / `install-all`.
- **`pr-reviewer`** ([`skills/pr-reviewer/SKILL.md`](../skills/pr-reviewer/SKILL.md)): full, parameterized read-only PR review procedure (`pr-review-{claim,checkout,submit,merge,register,cleanup,release}`, verdict selection criteria, deferred-work verification, comment-reply wakeups, and `lifecycle` transitions). Downstream repositories with no repo-specific reviewer overrides can omit `reviewer_skill_path` entirely so `pr-review-gate` prompts invoke the centralized `pr-reviewer` skill directly.

- **Thin consumer `SKILL.md` (optional, only when repo-specific overrides exist):** Consumer repositories that need repo-specific rules (architecture/guidelines links, verification commands, calendar blackout details, or domain guardrails) only need a minimal `.agents/skills/<project>-{issue-worker,pr-reviewer}/SKILL.md` pointing to the centralized plugin skill (and rendered sidecar doc for `issue-worker`):

```markdown
---
name: example-app-issue-worker
description: Autonomous GitHub Issue builder for example-app.
---

# example-app Autonomous Issue Worker

Follow the centralized `issue-worker` plugin skill (`~/.gemini/config/plugins/review-panel/skills/issue-worker/SKILL.md`) and rendered sidecar procedure (`~/.gemini/config/sidecars/example-app-issue-worker/issue-worker.md`) end to end.

## Project-Specific Overrides
- **Project docs:** Follow `AGENTS.md` and `docs/ARCHITECTURE.md`.
- **Verification:** `/opt/homebrew/bin/go test ./... && /opt/homebrew/bin/go vet ./...`
- **Calendar blackout:** Check `shows@example.com` + primary calendar (next 12h) and defer if active.
- **Guardrails:** Never deploy or run release scripts from an unmerged `auto/issue-<N>` branch.
```

See [`.agents/skills/review-panel-issue-worker/SKILL.md`](../.agents/skills/review-panel-issue-worker/SKILL.md) and [`.agents/skills/review-panel-pr-reviewer/SKILL.md`](../.agents/skills/review-panel-pr-reviewer/SKILL.md) for the live self-hosted references.

## Onboarding an Additional Project

1. Add a project entry (for example `example-app`) to `~/.config/review-panel-ctl/projects.json` based on `scripts/automations/projects.example.json` (configuring `state_dir: ".example-app"`, `agent_marker: "<!-- example-app-agent -->"`, `reviewer_marker_prefix: "example-app-reviewer"`, and optional `blackout.enabled` / `blackout.calendar_id`).
2. Validate and preview without mutating live sidecars:
   ```bash
   ./bin/review-panel-ctl project validate --project example-app
   ./bin/review-panel-ctl install --project example-app --dry-run
   ```
3. Install sidecars from `main`, confirm a clean gate tick in each role via `fleet status --project example-app`, and verify state files under `.example-app/pr-watches.json`, `.example-app/pr-reviews.json`, and (when `roles.needs_human.enabled: true`) `.example-app/needs-human.json` (created lazily once watches, reviews, or needs-human issues are registered).
4. If migrating from an ad-hoc per-repo `autoworker` setup, once parity is verified, remove that repository's legacy `cmd/autoworker`, `internal/autoworker/`, and any in-repo automation prompt or config files in a follow-up PR in the target repository.
