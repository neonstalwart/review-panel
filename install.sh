#!/usr/bin/env bash
set -euo pipefail

if [ -z "${HOME:-}" ]; then
  echo "Error: HOME is not set." >&2
  exit 1
fi

PLUGIN_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)"
TARGET="${HOME}/.gemini/config/plugins/review-panel"
MARKER_NAME=".review-panel-installed-from"

usage() {
  echo "Usage: $(basename "$0") [--uninstall [--force] | -h | --help]"
}

is_owned_dir() {
  [ -d "$TARGET" ] && [ ! -L "$TARGET" ] &&
    [ -f "$TARGET/$MARKER_NAME" ] && [ ! -L "$TARGET/$MARKER_NAME" ] &&
    [ "$(cat "$TARGET/$MARKER_NAME")" = "$PLUGIN_DIR" ]
}

is_foreign_managed_dir() {
  [ -d "$TARGET" ] && [ ! -L "$TARGET" ] &&
    [ -f "$TARGET/$MARKER_NAME" ] && [ ! -L "$TARGET/$MARKER_NAME" ] &&
    [ "$(cat "$TARGET/$MARKER_NAME")" != "$PLUGIN_DIR" ]
}

if [ $# -gt 2 ]; then
  usage >&2
  exit 2
fi

if [ $# -ge 1 ]; then
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --uninstall)
      UNINSTALL_FORCE=0
      if [ $# -eq 2 ]; then
        if [ "$2" = "--force" ]; then
          UNINSTALL_FORCE=1
        else
          usage >&2
          exit 2
        fi
      fi
      if [ ! -e "$TARGET" ] && [ ! -L "$TARGET" ]; then
        echo "Already uninstalled: $TARGET does not exist."
        exit 0
      fi
      if [ -L "$TARGET" ]; then
        LINK_DEST="$(readlink "$TARGET")"
        if [ "$LINK_DEST" = "$PLUGIN_DIR" ] || [ "$UNINSTALL_FORCE" -eq 1 ]; then
          rm "$TARGET"
          echo "Uninstalled symlink: $TARGET"
          exit 0
        fi
        echo "Error: $TARGET points to $LINK_DEST (not $PLUGIN_DIR); refusing to remove without --force." >&2
        exit 1
      fi
      if is_owned_dir; then
        rm -rf "$TARGET"
        echo "Uninstalled: $TARGET"
        exit 0
      fi
      if is_foreign_managed_dir; then
        if [ "$UNINSTALL_FORCE" -eq 1 ]; then
          rm -rf "$TARGET"
          echo "Uninstalled foreign managed install: $TARGET"
          exit 0
        fi
        echo "Error: $TARGET was installed from $(cat "$TARGET/$MARKER_NAME") (not $PLUGIN_DIR); refusing to remove without --force." >&2
        exit 1
      fi
      echo "Error: $TARGET exists and is not a review-panel managed install; refusing to remove." >&2
      exit 1
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
fi

PARENT_DIR="$(dirname "$TARGET")"
mkdir -p "$PARENT_DIR"

if [ -L "$TARGET" ]; then
  LINK_DEST="$(readlink "$TARGET")"
  if [ "$LINK_DEST" = "$PLUGIN_DIR" ]; then
    ACTION="migrated"
  else
    echo "Error: $TARGET is a symlink pointing to $LINK_DEST. Remove or back it up manually first." >&2
    exit 1
  fi
elif is_owned_dir; then
  ACTION="updated"
elif [ -e "$TARGET" ]; then
  echo "Error: $TARGET already exists and is not managed by this checkout. Remove or back it up manually first." >&2
  exit 1
else
  ACTION="installed"
fi

STAGE="$(mktemp -d "${PARENT_DIR}/.review-panel-install.XXXXXX")"
BACKUP=""
cleanup() {
  if [ -n "${STAGE:-}" ] && [ -d "$STAGE" ]; then
    rm -rf "$STAGE"
  fi
  if [ -n "${BACKUP:-}" ] && [ -d "$BACKUP" ]; then
    rm -rf "$BACKUP"
  fi
}
trap cleanup EXIT

if [ -n "${GO_BIN:-}" ]; then
  :
elif [ -x /opt/homebrew/bin/go ]; then
  GO_BIN=/opt/homebrew/bin/go
elif command -v go >/dev/null 2>&1; then
  GO_BIN="$(command -v go)"
else
  echo "Error: go binary not found (checked GO_BIN, /opt/homebrew/bin/go, and PATH)." >&2
  exit 1
fi

chmod 755 "$STAGE"
cp -RP "$PLUGIN_DIR/plugin.json" "$PLUGIN_DIR/skills" "$PLUGIN_DIR/shared" "$STAGE/"
mkdir -p "$STAGE/bin"
(cd "$PLUGIN_DIR" && "$GO_BIN" build -trimpath -o "$STAGE/bin/review-panel-ctl" ./cmd/review-panel-ctl)
chmod 755 "$STAGE/bin/review-panel-ctl"
printf '%s\n' "$PLUGIN_DIR" > "$STAGE/$MARKER_NAME"

case "$ACTION" in
  migrated)
    rm "$TARGET"
    mv "$STAGE" "$TARGET"
    STAGE=""
    echo "Migrated symlink to installed copy: $TARGET (from $PLUGIN_DIR)"
    ;;
  updated)
    BACKUP="$(mktemp -d "${PARENT_DIR}/.review-panel-backup.XXXXXX")"
    mv "$TARGET" "$BACKUP/old"
    if mv "$STAGE" "$TARGET"; then
      STAGE=""
      rm -rf "$BACKUP"
      BACKUP=""
      echo "Updated: $TARGET (from $PLUGIN_DIR)"
    else
      mv "$BACKUP/old" "$TARGET" || true
      echo "Error: failed to activate staged install at $TARGET; restored previous copy." >&2
      exit 1
    fi
    ;;
  installed)
    mv "$STAGE" "$TARGET"
    STAGE=""
    echo "Installed: $TARGET (from $PLUGIN_DIR)"
    ;;
esac
