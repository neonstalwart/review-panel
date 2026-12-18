#!/usr/bin/env bash
set -euo pipefail

if [ -z "${HOME:-}" ]; then
  echo "Error: HOME is not set." >&2
  exit 1
fi

PLUGIN_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)"
TARGET="${HOME}/.gemini/config/plugins/review-panel"

usage() {
  echo "Usage: $(basename "$0") [--uninstall [--force] | -h | --help]"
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
      echo "Error: $TARGET exists and is not a symlink; refusing to remove." >&2
      exit 1
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
fi

mkdir -p "$(dirname "$TARGET")"

if [ -L "$TARGET" ]; then
  LINK_DEST="$(readlink "$TARGET")"
  if [ "$LINK_DEST" = "$PLUGIN_DIR" ]; then
    echo "Already installed: $TARGET -> $PLUGIN_DIR"
    exit 0
  fi
  echo "Error: $TARGET is a symlink pointing to $LINK_DEST. Remove or back it up manually first." >&2
  exit 1
fi

if [ -e "$TARGET" ]; then
  echo "Error: $TARGET already exists and is not a symlink. Remove or back it up manually first." >&2
  exit 1
fi

ln -s "$PLUGIN_DIR" "$TARGET"
echo "Installed: $TARGET -> $PLUGIN_DIR"
