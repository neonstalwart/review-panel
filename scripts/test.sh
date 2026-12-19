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

# 3b. Conversation title indicator contract & extracted snippet tests (in-process mock, no network)
import os, unittest.mock as mock, urllib.request

def extract_h2(doc, heading):
    m = re.search(rf"(?ms)^## {re.escape(heading)}\n(.*?)(?=^## |\Z)", doc)
    assert m, f"Missing '## {heading}' section"
    return m.group(1)

sec = extract_h2(art, "Conversation Title Indicator")
for tok in (
    "GetConversation",
    "UpdateConversation",
    "ANTIGRAVITY_LS_ADDRESS",
    "ANTIGRAVITY_CSRF_TOKEN",
    "ANTIGRAVITY_CONVERSATION_ID",
    "annotations.title",
    "state.summary",
    "🔴",
    "⚠️",
    "🟡",
    "🟢",
):
    assert tok in sec, f"Conversation Title Indicator missing {tok!r}"
for raw_alert in ("[!CAUTION]", "[!IMPORTANT]", "[!WARNING]", "[!TIP]"):
    assert raw_alert not in sec, f"Raw GFM alert token {raw_alert} in Conversation Title Indicator"

orch = (root / "shared/orchestrator.md").read_text()
step6 = extract_h2(orch, "Step 6: Render to Active Surface")
assert "antigravity-artifact.md" in step6 and "tui-cli.md" in step6, "orchestrator.md Step 6 missing surface adapter links"
assert re.search(r"conversation title", step6, re.I), "orchestrator.md Step 6 missing conversation title sync"
assert re.search(r"no\b.*conversation title", step6, re.I), "orchestrator.md Step 6 missing TUI/CLI no-mutation scope note"
step7 = extract_h2(orch, "Step 7: Iterate & Optional PR Publishing")
assert "antigravity-artifact.md" in step7, "orchestrator.md Step 7 missing antigravity-artifact.md link"
assert re.search(r"conversation title", step7, re.I), "orchestrator.md Step 7 missing conversation title sync"

snip_m = re.search(r"<<'PY'\n(.*?)\nPY\n", sec, re.S)
assert snip_m, "Conversation Title Indicator missing python3 <<'PY' snippet"
code = compile(snip_m.group(1), "antigravity-artifact.md:title-sync", "exec")

base_env = {
    "ANTIGRAVITY_LS_ADDRESS": "127.0.0.1:4242",
    "ANTIGRAVITY_CSRF_TOKEN": "csrf-tok",
    "ANTIGRAVITY_CONVERSATION_ID": "conv-1",
}

def run_snippet(indicator, fallback="", get_resp=None, env=None):
    calls = []
    proxy_args = []
    real_proxy_handler = urllib.request.ProxyHandler

    class FakeResp:
        def __init__(self, body):
            self._body = json.dumps(body).encode("utf-8")
        def read(self):
            return self._body
        def __enter__(self):
            return self
        def __exit__(self, *args):
            return False

    class FakeOpener:
        def open(self, req, timeout=None):
            assert req.get_method() == "POST", req.get_method()
            assert timeout == 5, f"expected timeout=5, got {timeout}"
            assert req.get_header("Content-type") == "application/json", req.headers
            assert req.get_header("Connect-protocol-version") == "1", req.headers
            assert req.get_header("X-antigravity-csrf-token") == (env or base_env)["ANTIGRAVITY_CSRF_TOKEN"], req.headers
            payload = json.loads(req.data.decode("utf-8"))
            calls.append((req.full_url, payload))
            if req.full_url.endswith("/GetConversation"):
                return FakeResp(get_resp)
            if req.full_url.endswith("/UpdateConversation"):
                return FakeResp({})
            raise AssertionError(f"unexpected URL: {req.full_url}")

    def fake_proxy_handler(proxies=None):
        proxy_args.append(proxies)
        return real_proxy_handler(proxies)

    def fake_build_opener(*handlers):
        assert proxy_args == [{}], f"expected empty ProxyHandler, got {proxy_args}"
        return FakeOpener()

    rc = 0
    with mock.patch.dict(os.environ, base_env if env is None else env, clear=True), \
         mock.patch.object(sys, "argv", ["-", indicator, fallback]), \
         mock.patch.object(urllib.request, "ProxyHandler", fake_proxy_handler), \
         mock.patch.object(urllib.request, "build_opener", fake_build_opener):
        try:
            exec(code, {"__name__": "__main__"})
        except SystemExit as exc:
            rc = 0 if exc.code in (None, 0) else (exc.code if isinstance(exc.code, int) else 1)
    return rc, calls

def assert_updated(calls, expected_title, base_url="http://127.0.0.1:4242"):
    assert len(calls) == 2, f"expected Get+Update, got {calls}"
    assert calls[0] == (f"{base_url}/product.v1.ConversationService/GetConversation", {"conversationId": "conv-1"}), calls[0]
    assert calls[1] == (f"{base_url}/product.v1.ConversationService/UpdateConversation", {"conversationId": "conv-1", "annotations": {"title": expected_title}}), calls[1]

# 1. Rev 1: empty annotations falls back to state.summary
rc, calls = run_snippet("🔴", get_resp={"annotations": {}, "state": {"summary": "Review PR #42"}})
assert rc == 0, rc
assert_updated(calls, "🔴 Review PR #42")

# 2. Iterate in-place update
rc, calls = run_snippet("🟡", get_resp={"annotations": {"title": "🔴 Review PR #42"}, "state": {"summary": "ignored"}})
assert rc == 0, rc
assert_updated(calls, "🟡 Review PR #42")

# 3. Degraded / variation-selector handling
rc, calls = run_snippet("🟢", get_resp={"annotations": {"title": "\u26a0 Review PR #42"}})
assert rc == 0, rc
assert_updated(calls, "🟢 Review PR #42")
rc, calls = run_snippet("🟡", get_resp={"annotations": {"title": "\u26a0\ufe0f Review PR #42"}})
assert rc == 0, rc
assert_updated(calls, "🟡 Review PR #42")
rc, calls = run_snippet("\u26a0", get_resp={"annotations": {"title": "Review PR #42"}})
assert rc == 0, rc
assert_updated(calls, "\u26a0\ufe0f Review PR #42")

# 4. Stacked prefixes stripped
rc, calls = run_snippet("🟢", get_resp={"annotations": {"title": "🔴 🟡 \u26a0\ufe0f Review PR #42"}})
assert rc == 0, rc
assert_updated(calls, "🟢 Review PR #42")

# 5. Unrelated leading emoji and non-leading indicator preserved
rc, calls = run_snippet("🟡", get_resp={"annotations": {"title": "🚀 Review PR #42 🔴"}})
assert rc == 0, rc
assert_updated(calls, "🟡 🚀 Review PR #42 🔴")

# 6. Idempotent no-op skips UpdateConversation
rc, calls = run_snippet("🟢", get_resp={"annotations": {"title": "🟢 Review PR #42"}})
assert rc == 0 and len(calls) == 1 and calls[0][0].endswith("/GetConversation"), (rc, calls)

# 7. Fallbacks: bare-indicator title -> summary; both empty -> CLI fallback; all empty -> skip update
rc, calls = run_snippet("🟢", get_resp={"annotations": {"title": "🔴"}, "state": {"summary": "Review PR #42"}})
assert rc == 0, rc
assert_updated(calls, "🟢 Review PR #42")
rc, calls = run_snippet("🟡", fallback="Review: PR #42", get_resp={"annotations": {}, "state": {}})
assert rc == 0, rc
assert_updated(calls, "🟡 Review: PR #42")
rc, calls = run_snippet("🟡", fallback="", get_resp={"annotations": {"title": "🔴"}, "state": {"summary": "  "}})
assert rc == 0 and len(calls) == 1, (rc, calls)

# 8. Wrapped conversation object, https URL normalization, control-char/quote sanitization
rc, calls = run_snippet(
    "🟡",
    get_resp={"conversation": {"annotations": {"title": 'Fix "auth"\nflow'}, "state": {}}},
    env={**base_env, "ANTIGRAVITY_LS_ADDRESS": "https://127.0.0.1:4242/"},
)
assert rc == 0, rc
assert_updated(calls, '🟡 Fix "auth" flow', base_url="https://127.0.0.1:4242")

# 9. Missing env var gracefully no-ops with zero HTTP calls
for missing_key in ("ANTIGRAVITY_LS_ADDRESS", "ANTIGRAVITY_CSRF_TOKEN", "ANTIGRAVITY_CONVERSATION_ID"):
    partial = {k: v for k, v in base_env.items() if k != missing_key}
    rc, calls = run_snippet("🔴", env=partial)
    assert rc == 0 and calls == [], (missing_key, rc, calls)

# 10. Invalid indicator fails non-zero before HTTP calls
for bad in ("🚀", ""):
    rc, calls = run_snippet(bad, get_resp={"annotations": {"title": "Review PR #42"}})
    assert rc != 0 and calls == [], (bad, rc, calls)

print("PASS: conversation title indicator contract and snippet tests valid")

# 3c. Verdict taxonomy contract: 3-way verdicts (Approve / Comment / Request changes), no "Approve with ..."
for md_dir in ("shared", "skills"):
    for md in (root / md_dir).rglob("*.md"):
        low = md.read_text().lower()
        for banned in ("approve with nits", "approve with reservations"):
            assert banned not in low, f"{md.relative_to(root)} contains deprecated verdict {banned!r}"
for tok in ("`Request changes`", "`Comment`", "`Approve`"):
    assert tok in orch, f"shared/orchestrator.md missing verdict {tok}"
gh_pr = (root / "shared/surfaces/github-pr.md").read_text()
assert "Never combine `APPROVE` with findings or inline comments" in gh_pr, (
    "shared/surfaces/github-pr.md missing no-comments-on-APPROVE rule"
)
print("PASS: 3-way verdict taxonomy contract valid")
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
