#!/usr/bin/env bash
set -euo pipefail

PLUGIN_DIR="$(cd "$(dirname "$0")" && pwd)"
TARGET="${HOME}/.gemini/config/plugins/review-panel"

usage() {
  echo "Usage: $(basename "$0") [--uninstall]" >&2
}

if [ $# -gt 1 ]; then
  usage
  exit 2
fi

if [ $# -eq 1 ]; then
  case "$1" in
    --uninstall)
      if [ ! -e "$TARGET" ] && [ ! -L "$TARGET" ]; then
        echo "Already uninstalled: $TARGET does not exist."
        exit 0
      fi
      if [ -L "$TARGET" ]; then
        rm "$TARGET"
        echo "Uninstalled symlink: $TARGET"
        exit 0
      fi
      echo "Error: $TARGET exists and is not a symlink; refusing to remove." >&2
      exit 1
      ;;
    *)
      usage
      exit 2
      ;;
  esac
fi

mkdir -p "${HOME}/.gemini/config/plugins"

if [ -L "$TARGET" ]; then
  if [ "$(readlink "$TARGET")" = "$PLUGIN_DIR" ]; then
    echo "Already installed: $TARGET -> $PLUGIN_DIR"
    exit 0
  fi
  echo "Error: $TARGET is a symlink pointing to $(readlink "$TARGET"). Remove or back it up manually first." >&2
  exit 1
fi

if [ -e "$TARGET" ]; then
  echo "Error: $TARGET already exists and is not a symlink. Remove or back it up manually first." >&2
  exit 1
fi

ln -s "$PLUGIN_DIR" "$TARGET"
echo "Installed: $TARGET -> $PLUGIN_DIR"
