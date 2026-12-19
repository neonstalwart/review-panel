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
bash -n "$INSTALL" "$0"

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
[ -f "$TARGET/shared/surfaces/antigravity-artifact.md" ] || fail "missing shared/surfaces/antigravity-artifact.md"
[ "$(cat "$TARGET/.review-panel-installed-from")" = "$ROOT" ] || fail "ownership marker mismatch"
[ ! -e "$TARGET/.git" ] && [ ! -e "$TARGET/evals" ] && [ ! -e "$TARGET/AGENTS.md" ] || fail "unexpected repo metadata copied"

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

# 3. Validate plugin.json, SKILL.md frontmatter, relative Markdown links, and 4-backtick template fence
python3 - "$ROOT" <<'PY'
import json, pathlib, re, sys

root = pathlib.Path(sys.argv[1])
pj = json.loads((root / "plugin.json").read_text())
allowed = {"name","displayName","description","version","suggestedPrompts","author","homepage","repository","logo","disabled"}
extra = set(pj.keys()) - allowed
assert not extra, f"Disallowed plugin.json keys: {extra}"
assert pj.get("name") == "review-panel", pj.get("name")
assert pj.get("version") == "0.2.0", pj.get("version")
assert isinstance(pj.get("suggestedPrompts"), list) and len(pj["suggestedPrompts"]) == 3

for skill in ["skills/code-review/SKILL.md", "skills/doc-review/SKILL.md"]:
    txt = (root / skill).read_text()
    m = re.match(r"^---\n(.*?)\n---\n", txt, re.S)
    assert m, f"Missing YAML frontmatter in {skill}"
    assert "name:" in m.group(1) and "description:" in m.group(1), f"Missing name/description in {skill}"

art = (root / "shared/surfaces/antigravity-artifact.md").read_text()
assert "````markdown" in art and "\n````\n" in art, "antigravity-artifact.md missing 4-backtick outer fence"
opens = re.findall(r"^````markdown$", art, re.M)
closes = re.findall(r"^````$", art, re.M)
assert len(opens) >= 2 and len(opens) == len(closes), f"Unbalanced 4-backtick fences: opens={len(opens)} closes={len(closes)}"
art_lines = art.splitlines()
for i, line in enumerate(art_lines):
    if line.strip().endswith("</summary>"):
        assert i + 1 < len(art_lines) and art_lines[i + 1] == "", f"antigravity-artifact.md line {i+1}: missing blank line after </summary>"
    if line.strip() == "</details>":
        assert i > 0 and art_lines[i - 1] == "", f"antigravity-artifact.md line {i+1}: missing blank line before </details>"

link_re = re.compile(r"\[[^\]]+\]\(([^)]+)\)")
broken = []
for md in list(root.glob("README.md")) + list(root.glob("AGENTS.md")) + list((root / "skills").rglob("*.md")) + list((root / "shared").rglob("*.md")):
    for target in link_re.findall(md.read_text()):
        t = target.strip().split("#")[0]
        if not t or target.startswith(("http://", "https://", "file://", "customization://", "#")):
            continue
        if not (md.parent / t).resolve().exists():
            broken.append((md.relative_to(root).as_posix(), target))
assert not broken, f"Broken relative links: {broken}"
print("PASS: plugin.json, SKILL.md frontmatter, template fence, and relative links valid")
PY

echo "PASS: all install.sh checks passed"

# 4. Non-failing freshness check against local installed copy (when owned by this checkout)
LIVE_TARGET="${HOME:-}/.gemini/config/plugins/review-panel"
if [ -n "${HOME:-}" ] && [ -d "$LIVE_TARGET" ] && [ ! -L "$LIVE_TARGET" ] &&
   [ -r "$LIVE_TARGET/.review-panel-installed-from" ] &&
   [ "$(cat "$LIVE_TARGET/.review-panel-installed-from" 2>/dev/null || true)" = "$ROOT" ]; then
  STALE=0
  for item in plugin.json skills shared; do
    if ! diff -rq "$ROOT/$item" "$LIVE_TARGET/$item" >/dev/null 2>&1; then
      STALE=1
      break
    fi
  done
  if [ "$STALE" -eq 1 ]; then
    echo "WARN: installed copy at $LIVE_TARGET differs from working tree; run ./install.sh to deploy." >&2
  fi
fi
