#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="${REPO_DIR:-$(cd "$SCRIPT_DIR/.." && pwd)}"
ENV_FILE="${ENV_FILE:-$REPO_DIR/local/automation.env}"

if [[ -f "$ENV_FILE" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "$ENV_FILE"
  set +a
fi

SIDECAR_ID="${SIDECAR_ID:-review-panel-issue-worker}"
WATCHER_ID="${WATCHER_ID:-review-panel-pr-watcher}"
REVIEWER_ID="${REVIEWER_ID:-review-panel-pr-reviewer}"
CRON_TZ="${CRON_TZ:-America/Denver}"
TEMPLATE="${TEMPLATE:-$REPO_DIR/scripts/automations/$SIDECAR_ID.sidecar.json.tmpl}"
WATCHER_TEMPLATE="${WATCHER_TEMPLATE:-$REPO_DIR/scripts/automations/$WATCHER_ID.sidecar.json.tmpl}"
REVIEWER_TEMPLATE="${REVIEWER_TEMPLATE:-$REPO_DIR/scripts/automations/$REVIEWER_ID.sidecar.json.tmpl}"
DEST_DIR="${DEST_DIR:-$HOME/.gemini/config/sidecars/$SIDECAR_ID}"
WATCHER_DEST_DIR="${WATCHER_DEST_DIR:-$HOME/.gemini/config/sidecars/$WATCHER_ID}"
REVIEWER_DEST_DIR="${REVIEWER_DEST_DIR:-$HOME/.gemini/config/sidecars/$REVIEWER_ID}"
DEST="$DEST_DIR/sidecar.json"
WORKER_BIN_DEST="$DEST_DIR/autoworker"
WATCHER_DEST="$WATCHER_DEST_DIR/sidecar.json"
WATCHER_BIN_DEST="$WATCHER_DEST_DIR/autoworker"
REVIEWER_DEST="$REVIEWER_DEST_DIR/sidecar.json"
REVIEWER_BIN_DEST="$REVIEWER_DEST_DIR/autoworker"
REVIEWER_CONFIG_DEST="$REVIEWER_DEST_DIR/config.env"

if [[ -n "${GO_BIN:-}" ]]; then
  :
elif [[ -x /opt/homebrew/bin/go ]]; then
  GO_BIN=/opt/homebrew/bin/go
elif command -v go >/dev/null 2>&1; then
  GO_BIN="$(command -v go)"
else
  echo "error: go binary not found (checked /opt/homebrew/bin/go and PATH)" >&2
  exit 1
fi

for req in "$TEMPLATE" "$WATCHER_TEMPLATE" "$REVIEWER_TEMPLATE"; do
  if [[ ! -f "$req" ]]; then
    echo "error: required template not found: $req" >&2
    exit 1
  fi
done

mkdir -p "$REPO_DIR/bin" "$DEST_DIR" "$WATCHER_DEST_DIR" "$REVIEWER_DEST_DIR"
(cd "$REPO_DIR" && "$GO_BIN" build -o "$REPO_DIR/bin/autoworker" ./cmd/autoworker)

TMP_FILE="$(mktemp "$DEST_DIR/.sidecar.json.XXXXXX")"
TMP_WORKER_BIN="$(mktemp "$DEST_DIR/.autoworker.XXXXXX")"
TMP_WATCHER="$(mktemp "$WATCHER_DEST_DIR/.sidecar.json.XXXXXX")"
TMP_WATCHER_BIN="$(mktemp "$WATCHER_DEST_DIR/.autoworker.XXXXXX")"
TMP_REVIEWER="$(mktemp "$REVIEWER_DEST_DIR/.sidecar.json.XXXXXX")"
TMP_REVIEWER_BIN="$(mktemp "$REVIEWER_DEST_DIR/.autoworker.XXXXXX")"
TMP_REVIEWER_CONFIG="$(mktemp "$REVIEWER_DEST_DIR/.config.env.XXXXXX")"
trap 'rm -f "$TMP_FILE" "$TMP_WORKER_BIN" "$TMP_WATCHER" "$TMP_WATCHER_BIN" "$TMP_REVIEWER" "$TMP_REVIEWER_BIN" "$TMP_REVIEWER_CONFIG"' EXIT

cp "$REPO_DIR/bin/autoworker" "$TMP_WORKER_BIN"
chmod 755 "$TMP_WORKER_BIN"

cp "$REPO_DIR/bin/autoworker" "$TMP_WATCHER_BIN"
chmod 755 "$TMP_WATCHER_BIN"

cp "$REPO_DIR/bin/autoworker" "$TMP_REVIEWER_BIN"
chmod 755 "$TMP_REVIEWER_BIN"

render_template() {
  local tmpl_path="$1" out_path="$2" repo_dir="$3" cron_tz="$4" bin_dest="$5"
  python3 - "$tmpl_path" "$out_path" "$repo_dir" "$cron_tz" "$bin_dest" <<'PY'
import json, re, sys

tmpl_path, out_path, repo_dir, cron_tz, bin_dest = sys.argv[1:6]
with open(tmpl_path, "r", encoding="utf-8") as f:
    text = f.read()

replacements = {
    "{{REPO_DIR}}": repo_dir,
    "{{CRON_TZ}}": cron_tz,
    "{{AUTOWORKER_BIN}}": bin_dest,
}
for key, val in replacements.items():
    escaped = json.dumps(val)[1:-1]
    text = text.replace(key, escaped)

leftover = re.findall(r"\{\{[A-Z0-9_]+\}\}", text)
if leftover:
    sys.exit(f"error: unreplaced placeholders: {sorted(set(leftover))}")

json.loads(text)

with open(out_path, "w", encoding="utf-8", newline="\n") as f:
    f.write(text)
PY
}

render_template "$TEMPLATE" "$TMP_FILE" "$REPO_DIR" "$CRON_TZ" "$WORKER_BIN_DEST"
render_template "$WATCHER_TEMPLATE" "$TMP_WATCHER" "$REPO_DIR" "$CRON_TZ" "$WATCHER_BIN_DEST"
render_template "$REVIEWER_TEMPLATE" "$TMP_REVIEWER" "$REPO_DIR" "$CRON_TZ" "$REVIEWER_BIN_DEST"

chmod 600 "$TMP_FILE" "$TMP_WATCHER" "$TMP_REVIEWER"

python3 - "$TMP_REVIEWER_CONFIG" "$REPO_DIR" "${PR_REVIEW_MODE:-draft}" "${MAX_REVIEW_ROUNDS:-2}" "${MAX_REVIEW_ATTEMPTS:-2}" "${GH_BIN:-/opt/homebrew/bin/gh}" "${REVIEWS_FILE:-}" "${PR_REVIEW_SCRATCH_DIR:-}" "${PR_REVIEW_ALLOWED_AUTHORS:-}" "${GITHUB_REPOSITORY:-}" <<'PY'
import sys

out_path, repo_dir, mode, max_rounds, max_attempts, gh_bin, reviews_file, scratch_dir, allowed_authors, gh_repo = sys.argv[1:11]

def quote_env(val: str) -> str:
    escaped = val.replace("\\", "\\\\").replace('"', '\\"').replace("\n", "\\n").replace("\r", "\\r")
    return f'"{escaped}"'

entries = [
    ("PINNED_REPO_DIR", repo_dir),
    ("PR_REVIEW_MODE", mode),
    ("MAX_REVIEW_ROUNDS", max_rounds),
    ("MAX_REVIEW_ATTEMPTS", max_attempts),
    ("GH_BIN", gh_bin),
    ("REVIEWS_FILE", reviews_file),
    ("PR_REVIEW_SCRATCH_DIR", scratch_dir),
    ("PR_REVIEW_ALLOWED_AUTHORS", allowed_authors),
    ("GITHUB_REPOSITORY", gh_repo),
]

with open(out_path, "w", encoding="utf-8", newline="\n") as f:
    f.write("# Installed by scripts/install_automation.sh (pinned outside repo)\n")
    for k, v in entries:
        f.write(f"{k}={quote_env(v)}\n")
PY
chmod 600 "$TMP_REVIEWER_CONFIG"

mv "$TMP_WORKER_BIN" "$WORKER_BIN_DEST"
mv "$TMP_FILE" "$DEST"
mv "$TMP_WATCHER_BIN" "$WATCHER_BIN_DEST"
mv "$TMP_WATCHER" "$WATCHER_DEST"
mv "$TMP_REVIEWER_BIN" "$REVIEWER_BIN_DEST"
mv "$TMP_REVIEWER" "$REVIEWER_DEST"
mv "$TMP_REVIEWER_CONFIG" "$REVIEWER_CONFIG_DEST"
trap - EXIT
echo "Installed $WORKER_BIN_DEST"
echo "Installed $DEST"
echo "Installed $WATCHER_BIN_DEST"
echo "Installed $WATCHER_DEST"
echo "Installed $REVIEWER_BIN_DEST"
echo "Installed $REVIEWER_DEST"
echo "Installed $REVIEWER_CONFIG_DEST"
