#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="${REPO_DIR:-$(cd "$SCRIPT_DIR/.." && pwd)}"
if [[ -z "${REGISTRY_FILE:-}" ]]; then
  if [[ -f "$HOME/.config/review-panel-ctl/projects.json" ]]; then
    REGISTRY_FILE="$HOME/.config/review-panel-ctl/projects.json"
  elif [[ -f "$HOME/.config/autoworker/projects.json" ]]; then
    REGISTRY_FILE="$HOME/.config/autoworker/projects.json"
  else
    REGISTRY_FILE="$HOME/.config/review-panel-ctl/projects.json"
  fi
fi
SIDECARS_DIR="${SIDECARS_DIR:-$HOME/.gemini/config/sidecars}"
ENV_FILE="${ENV_FILE:-$REPO_DIR/local/automation.env}"
DRY_RUN=0

for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    -h|--help)
      echo "Usage: $(basename "$0") [--dry-run]"
      exit 0
      ;;
    *)
      echo "error: unknown argument: $arg" >&2
      exit 2
      ;;
  esac
done

if [[ -f "$ENV_FILE" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "$ENV_FILE"
  set +a
fi

if [[ -n "${PROJECT_NAME:-}" ]]; then
  PROJECT_NAME_SET=1
else
  PROJECT_NAME_SET=0
  PROJECT_NAME="review-panel"
fi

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

json_escape() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//$'\t'/\\t}"
  s="${s//$'\r'/\\r}"
  s="${s//$'\n'/\\n}"
  printf '%s' "$s"
}

require_uint() {
  local name="$1" val="$2"
  if [[ ! "$val" =~ ^(0|[1-9][0-9]*)$ ]]; then
    echo "error: $name must be a canonical non-negative integer (no leading zeros), got '$val'" >&2
    exit 1
  fi
}

mkdir -p "$REPO_DIR/bin"
(cd "$REPO_DIR" && "$GO_BIN" build -o "$REPO_DIR/bin/review-panel-ctl" ./cmd/review-panel-ctl)

TMP_DIR=""
cleanup() {
  if [[ -n "${TMP_DIR:-}" && -d "$TMP_DIR" ]]; then
    rm -rf "$TMP_DIR"
  fi
}
trap cleanup EXIT

REG_TO_USE="$REGISTRY_FILE"
USE_SYNTHESIZED_REG=0
if [[ ! -f "$REG_TO_USE" ]]; then
  USE_SYNTHESIZED_REG=1
  ESC_PROJECT="$(json_escape "$PROJECT_NAME")"
  ESC_REPO_DIR="$(json_escape "$REPO_DIR")"
  ESC_GH_REPO="$(json_escape "${GITHUB_REPOSITORY:-}")"
  ESC_CRON_TZ="$(json_escape "${CRON_TZ:-America/Denver}")"
  ESC_GH_BIN="$(json_escape "${GH_BIN:-/opt/homebrew/bin/gh}")"
  ESC_MODE="$(json_escape "${PR_REVIEW_MODE:-artifact}")"

  EXTRA_FIELDS=""
  add_uint_field() {
    local env_name="$1" json_key="$2" val="$3"
    if [[ -n "$val" ]]; then
      require_uint "$env_name" "$val"
      EXTRA_FIELDS+="      \"$json_key\": $val,"$'\n'
    fi
  }
  add_uint_field MAX_REVIEW_ROUNDS max_review_rounds "${MAX_REVIEW_ROUNDS:-}"
  add_uint_field MAX_REVIEW_ATTEMPTS max_review_attempts "${MAX_REVIEW_ATTEMPTS:-}"
  add_uint_field MAX_PENDING_REVIEWS max_pending_reviews "${MAX_PENDING_REVIEWS:-}"
  add_uint_field MAX_OPEN_AGENT_PRS max_open_agent_prs "${MAX_OPEN_AGENT_PRS:-}"

  TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/review-panel-ctl-registry.XXXXXX")"
  chmod 700 "$TMP_DIR"
  TMP_REG="$TMP_DIR/projects.json"
  (
    umask 077
    cat >"$TMP_REG" <<EOF
{
  "version": 1,
  "projects": {
    "$ESC_PROJECT": {
      "repo_dir": "$ESC_REPO_DIR",
      "github_repo": "$ESC_GH_REPO",
      "cron_tz": "$ESC_CRON_TZ",
      "gh_bin": "$ESC_GH_BIN",
      "pr_review_mode": "$ESC_MODE",
${EXTRA_FIELDS}      "verify_cmd": "./scripts/test.sh && /opt/homebrew/bin/go test ./... && /opt/homebrew/bin/go vet ./...",
      "verify_access_grants": [
        "command(./scripts/test.sh)",
        "command(/opt/homebrew/bin/go test)",
        "command(/opt/homebrew/bin/go vet)",
        "command(go test)",
        "command(go vet)"
      ],
      "blackout": {
        "enabled": false
      }
    }
  }
}
EOF
  )
  chmod 600 "$TMP_REG"
  REG_TO_USE="$TMP_REG"
fi

if [[ "$PROJECT_NAME_SET" -eq 0 && "$USE_SYNTHESIZED_REG" -eq 0 ]]; then
  CTL_ARGS=(install-all)
else
  if [[ "$PROJECT_NAME_SET" -eq 1 && "$USE_SYNTHESIZED_REG" -eq 0 ]]; then
    echo "note: PROJECT_NAME=$PROJECT_NAME restricts existing-registry run to a single project (unset to run install-all)." >&2
  fi
  CTL_ARGS=(install --project "$PROJECT_NAME")
fi
CTL_ARGS+=(
  --registry "$REG_TO_USE"
  --sidecars-dir "$SIDECARS_DIR"
  --bin "$REPO_DIR/bin/review-panel-ctl"
)
if [[ "$DRY_RUN" -eq 1 ]]; then
  CTL_ARGS+=(--dry-run)
fi
"$REPO_DIR/bin/review-panel-ctl" "${CTL_ARGS[@]}"
