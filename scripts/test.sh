#!/usr/bin/env bash
set -euo pipefail

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)"
INSTALL="$ROOT/install.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

assert_rc() {
  local expected="$1" actual="$2" label="$3"
  [ "$actual" -eq "$expected" ] || fail "$label (expected rc=$expected, got $actual)"
}

# 1. Syntax check
bash -n "$INSTALL" "$ROOT/scripts/install_automation.sh" "$0"

# 2. install.sh branches in isolated HOME
FAKE_HOME="$TMP/home dir"
mkdir -p "$FAKE_HOME"

# Help exits 0
set +e; HOME="$FAKE_HOME" "$INSTALL" -h >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "-h"
set +e; HOME="$FAKE_HOME" "$INSTALL" --help >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "--help"

# Invalid args exit 2
set +e; HOME="$FAKE_HOME" "$INSTALL" --bogus >/dev/null 2>&1; rc=$?; set -e
assert_rc 2 "$rc" "invalid arg"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall --bogus >/dev/null 2>&1; rc=$?; set -e
assert_rc 2 "$rc" "invalid uninstall flag"

# Empty HOME exits 1
set +e; HOME="" "$INSTALL" >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "empty HOME"

# Uninstall when absent exits 0
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "uninstall absent"

# Fresh copy-install via CDPATH & symlinked path
LINK_PARENT="$TMP/link-root"
ln -s "$ROOT" "$LINK_PARENT"
set +e; HOME="$FAKE_HOME" CDPATH="$TMP" "$LINK_PARENT/install.sh" >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "fresh copy-install via symlink + CDPATH"
TARGET="$FAKE_HOME/.gemini/config/plugins/review-panel"
[ -d "$TARGET" ] && [ ! -L "$TARGET" ] || fail "TARGET is not a real directory"
[ -f "$TARGET/plugin.json" ] || fail "missing plugin.json"
[ -f "$TARGET/skills/code-review/SKILL.md" ] || fail "missing skills/code-review/SKILL.md"
[ -f "$TARGET/skills/doc-review/SKILL.md" ] || fail "missing skills/doc-review/SKILL.md"
[ -f "$TARGET/skills/fleet/SKILL.md" ] || fail "missing skills/fleet/SKILL.md"
[ -f "$TARGET/skills/issue-worker/SKILL.md" ] || fail "missing skills/issue-worker/SKILL.md"
[ -f "$TARGET/skills/pr-reviewer/SKILL.md" ] || fail "missing skills/pr-reviewer/SKILL.md"
[ -f "$TARGET/shared/surfaces/antigravity-artifact.md" ] || fail "missing shared/surfaces/antigravity-artifact.md"
[ -f "$TARGET/shared/conversation-lifecycle.md" ] || fail "missing shared/conversation-lifecycle.md"
[ -f "$TARGET/shared/issue-worker.md" ] || fail "missing shared/issue-worker.md"
[ -f "$TARGET/shared/parked-audit.md" ] || fail "missing shared/parked-audit.md"
[ -x "$TARGET/bin/review-panel-ctl" ] || fail "missing executable bin/review-panel-ctl"
"$TARGET/bin/review-panel-ctl" lifecycle --help >/dev/null 2>&1 || fail "review-panel-ctl lifecycle --help failed"
[ ! -e "$TARGET/shared/scripts/conversation-lifecycle.py" ] || fail "legacy conversation-lifecycle.py should not be installed"
[ "$(cat "$TARGET/.review-panel-installed-from")" = "$ROOT" ] || fail "ownership marker mismatch"
[ ! -e "$TARGET/.git" ] && [ ! -e "$TARGET/docs" ] && [ ! -e "$TARGET/cmd" ] && [ ! -e "$TARGET/internal" ] && [ ! -e "$TARGET/scripts" ] && [ ! -e "$TARGET/AGENTS.md" ] && [ ! -e "$TARGET/embed.go" ] || fail "unexpected repo metadata copied"

# Idempotent reinstall cleans stale files
touch "$TARGET/stale.txt"
set +e; HOME="$FAKE_HOME" "$INSTALL" >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "idempotent reinstall"
[ ! -e "$TARGET/stale.txt" ] || fail "stale file was not removed on reinstall"
[ -f "$TARGET/plugin.json" ] || fail "missing plugin.json after reinstall"

# Uninstall owned copy
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "uninstall owned copy"
[ ! -e "$TARGET" ] && [ ! -L "$TARGET" ] || fail "owned copy not removed"

# Legacy owned symlink migration
ln -s "$ROOT" "$TARGET"
set +e; HOME="$FAKE_HOME" "$INSTALL" >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "legacy owned symlink migration"
[ -d "$TARGET" ] && [ ! -L "$TARGET" ] || fail "legacy symlink was not migrated to directory"
[ "$(cat "$TARGET/.review-panel-installed-from")" = "$ROOT" ] || fail "migrated ownership marker mismatch"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "uninstall migrated copy"
[ ! -e "$TARGET" ] && [ ! -L "$TARGET" ] || fail "migrated copy not removed"

# Foreign symlink refused on install and uninstall, removed with --uninstall --force
FOREIGN="$TMP/other-plugin"
mkdir -p "$FOREIGN"
mkdir -p "$(dirname "$TARGET")"
ln -s "$FOREIGN" "$TARGET"
set +e; HOME="$FAKE_HOME" "$INSTALL" >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "install refuses foreign symlink"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "uninstall refuses foreign symlink"
[ -L "$TARGET" ] || fail "foreign symlink was removed without --force"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall --force >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "uninstall --force removes foreign symlink"
[ ! -L "$TARGET" ] || fail "foreign symlink not removed with --force"

# Foreign-owned install dir refused on install and uninstall, removed with --uninstall --force
mkdir -p "$TARGET"
printf '%s\n' "$FOREIGN" > "$TARGET/.review-panel-installed-from"
set +e; HOME="$FAKE_HOME" "$INSTALL" >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "install refuses foreign-owned dir"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "uninstall refuses foreign-owned dir"
[ -d "$TARGET" ] || fail "foreign-owned dir removed without --force"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall --force >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "uninstall --force removes foreign-owned dir"
[ ! -e "$TARGET" ] || fail "foreign-owned dir not removed with --force"

# Unmanaged directory (no marker) refused on install and even --uninstall --force
mkdir -p "$TARGET"
set +e; HOME="$FAKE_HOME" "$INSTALL" >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "install refuses unmanaged directory"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall --force >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "uninstall --force refuses unmanaged directory"
[ -d "$TARGET" ] || fail "unmanaged directory was removed"

# 3. Manifest, doc contract, verdict taxonomy tests (Go), and issue-triage unit tests
if [ -n "${GO_BIN:-}" ]; then
  :
elif [ -x /opt/homebrew/bin/go ]; then
  GO_BIN=/opt/homebrew/bin/go
elif command -v go >/dev/null 2>&1; then
  GO_BIN="$(command -v go)"
else
  fail "go binary not found (checked GO_BIN, /opt/homebrew/bin/go, and PATH)"
fi
(cd "$ROOT" && "$GO_BIN" test ./internal/ctl -run 'TestPluginManifest|TestLifecycleDoc|TestVerdictTaxonomy')
python3 -B "$ROOT/scripts/test_issue_triage.py"

echo "PASS: all install.sh checks passed"

# 4. Non-failing freshness check against local installed copy (when owned by this checkout)
LIVE_TARGET="${HOME:-}/.gemini/config/plugins/review-panel"
if [ -n "${HOME:-}" ] && [ -d "$LIVE_TARGET" ] && [ ! -L "$LIVE_TARGET" ] &&
   [ -r "$LIVE_TARGET/.review-panel-installed-from" ] &&
   [ "$(cat "$LIVE_TARGET/.review-panel-installed-from" 2>/dev/null || true)" = "$ROOT" ]; then
  STALE=0
  for item in plugin.json skills shared bin/review-panel-ctl; do
    if [ ! -e "$LIVE_TARGET/$item" ]; then
      STALE=1
      break
    fi
    if [ -e "$ROOT/$item" ] && ! diff -rq "$ROOT/$item" "$LIVE_TARGET/$item" >/dev/null 2>&1; then
      STALE=1
      break
    fi
  done
  if [ "$STALE" -eq 1 ]; then
    echo "WARN: installed copy at $LIVE_TARGET differs from working tree; run ./install.sh to deploy." >&2
  fi
fi
