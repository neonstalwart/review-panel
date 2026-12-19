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

# Fresh install via CDPATH & symlinked path
LINK_PARENT="$TMP/link-root"
ln -s "$ROOT" "$LINK_PARENT"
set +e; HOME="$FAKE_HOME" CDPATH="$TMP" "$LINK_PARENT/install.sh" >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "fresh install via symlink + CDPATH"
TARGET="$FAKE_HOME/.gemini/config/plugins/review-panel"
[ -L "$TARGET" ] || fail "TARGET is not a symlink"
[ "$(readlink "$TARGET")" = "$ROOT" ] || fail "symlink target mismatch: $(readlink "$TARGET")"

# Idempotent re-install
set +e; HOME="$FAKE_HOME" "$INSTALL" >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "idempotent reinstall"

# Uninstall owned symlink
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall >/dev/null; rc=$?; set -e
assert_rc 0 "$rc" "uninstall owned symlink"
[ ! -L "$TARGET" ] || fail "owned symlink not removed"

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

# Non-symlink directory refused on install and uninstall
mkdir -p "$TARGET"
set +e; HOME="$FAKE_HOME" "$INSTALL" >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "install refuses non-symlink"
set +e; HOME="$FAKE_HOME" "$INSTALL" --uninstall --force >/dev/null 2>&1; rc=$?; set -e
assert_rc 1 "$rc" "uninstall --force refuses non-symlink"
[ -d "$TARGET" ] || fail "non-symlink directory was removed"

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
for md in list(root.glob("README.md")) + list((root / "skills").rglob("*.md")) + list((root / "shared").rglob("*.md")):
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
