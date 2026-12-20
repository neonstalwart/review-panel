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
[ -f "$TARGET/shared/conversation-lifecycle.md" ] || fail "missing shared/conversation-lifecycle.md"
[ -x "$TARGET/shared/scripts/conversation-lifecycle.py" ] || fail "missing executable shared/scripts/conversation-lifecycle.py"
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
python3 -B - "$ROOT" <<'PY'
import importlib.util, io, json, os, pathlib, re, sys, unittest.mock as mock, urllib.error, urllib.request
sys.dont_write_bytecode = True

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

# 3b. Conversation lifecycle contract & helper unit tests (in-process mock, no network)
def extract_h2(doc, heading):
    m = re.search(rf"(?ms)^## {re.escape(heading)}\n(.*?)(?=^## |\Z)", doc)
    assert m, f"Missing '## {heading}' section"
    return m.group(1)

lc_doc = (root / "shared/conversation-lifecycle.md").read_text()
for tok in (
    "conversation-lifecycle.py",
    "⏳",
    "❓",
    "✋",
    "🔴",
    "⚠️",
    "🟡",
    "🟢",
    "✅",
    "review-panel",
    "review-panel:manual",
    "review-panel:auto",
    "--archive-sweep",
    "ask_question",
    "Published",
    "annotations.tags",
    "metadata.tags",
):
    assert tok in lc_doc, f"shared/conversation-lifecycle.md missing {tok!r}"
for raw_alert in ("[!CAUTION]", "[!IMPORTANT]", "[!WARNING]", "[!TIP]"):
    assert raw_alert not in lc_doc, f"Raw GFM alert token {raw_alert} in shared/conversation-lifecycle.md"

sec = extract_h2(art, "Conversation Lifecycle Sync")
assert "conversation-lifecycle.md" in sec, "antigravity-artifact.md missing conversation-lifecycle.md link"
assert "conversation-lifecycle.py" in sec, "antigravity-artifact.md missing conversation-lifecycle.py reference"
assert "<<'PY'" not in art, "antigravity-artifact.md must not embed an inline python heredoc"
for raw_alert in ("[!CAUTION]", "[!IMPORTANT]", "[!WARNING]", "[!TIP]"):
    assert raw_alert not in sec, f"Raw GFM alert token {raw_alert} in Conversation Lifecycle Sync"

orch = (root / "shared/orchestrator.md").read_text()
step1 = extract_h2(orch, "Step 1: Parse Request & Detect Surface")
assert "Clarification-Pause Protocol" in step1 and "ask_question" in step1 and "❓" in step1, "orchestrator.md Step 1 missing clarification-pause protocol"
assert "conversation-lifecycle.md" in step1 and "--state running" in step1, "orchestrator.md Step 1 missing lifecycle running hook"
step6 = extract_h2(orch, "Step 6: Render to Active Surface")
assert "antigravity-artifact.md" in step6 and "tui-cli.md" in step6 and "conversation-lifecycle.md" in step6, "orchestrator.md Step 6 missing adapter/lifecycle links"
assert re.search(r"no\b.*conversation title", step6, re.I), "orchestrator.md Step 6 missing TUI/CLI no-mutation scope note"
step7 = extract_h2(orch, "Step 7: Iterate & Optional PR Publishing")
assert "antigravity-artifact.md" in step7 and "conversation-lifecycle.md" in step7, "orchestrator.md Step 7 missing antigravity-artifact.md/lifecycle links"
assert "Published" in step7 and "✅" in step7, "orchestrator.md Step 7 missing Published-risk / done distinction"

gh_pr_doc = (root / "shared/surfaces/github-pr.md").read_text()
assert "✋" in extract_h2(gh_pr_doc, "Step 3: Present Mandatory Dry-Run Preview"), "github-pr.md Step 3 missing approval prefix"
step4_pr = extract_h2(gh_pr_doc, "Step 4: Execute Only After Explicit Confirmation")
assert "conversation-lifecycle.md" in step4_pr and "--archive-sweep" in step4_pr and "Published" in step4_pr, "github-pr.md Step 4 missing post-publish lifecycle sync"

reviewer_skill = (root / ".agents/skills/review-panel-pr-reviewer/SKILL.md").read_text()
for tok in ("conversation-lifecycle.py", "--origin auto", "--archive-sweep", "--no-auto-archive", "Never trigger `❓` clarification pauses"):
    assert tok in reviewer_skill, f"review-panel-pr-reviewer SKILL.md missing {tok!r}"

script_path = root / "shared/scripts/conversation-lifecycle.py"
spec = importlib.util.spec_from_file_location("conversation_lifecycle", script_path)
lc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lc)

# 1. Precedence, aliases, variation selector, and leading extraction
assert lc.STATE_ORDER == ("running", "clarify", "approval", "caution", "degraded", "warning", "clean", "done")
assert lc.normalize_state("\u26a0") == "degraded"
assert lc.normalize_state("request-changes") == "caution"
assert lc.normalize_state("busy") == "running"
assert lc.normalize_state("closed") == "done"
assert lc.resolve_precedence(["done", "clean", "warning", "degraded", "caution", "approval", "clarify", "running"]) == "running"
assert lc.resolve_precedence(["done", "warning", "degraded"]) == "degraded"
assert lc.resolve_precedence(["done", "clean"]) == "clean"
assert lc.extract_leading_state("🔴 🟢 Review PR #5") == "caution"
assert lc.extract_leading_state(" \u26a0  Review PR #5") == "degraded"
assert lc.extract_leading_state("🚀 Review PR #5 🔴") is None
assert lc.resolve_base_title("🔴 🟡 \u26a0\ufe0f Review PR #5", "ignored") == "Review PR #5"
assert lc.resolve_base_title("🔴", "Summary title") == "Summary title"
assert lc.resolve_base_title("🔴", "  ", "Review: PR #5") == "Review: PR #5"
assert lc.resolve_base_title("🔴", "  ", "") == ""

# 2. Tag preservation, origin resolution, and manual protection
tags, origin, changed = lc.merge_tags([], ["custom-tag"], "manual")
assert (tags, origin, changed) == (["custom-tag", "review-panel", "review-panel:manual"], "manual", True)
tags, origin, changed = lc.merge_tags(["review-panel", "review-panel:auto"], ["keep"], None)
assert (tags, origin, changed) == (["keep"], "auto", False)
tags, origin, changed = lc.merge_tags([], ["review-panel:manual", "keep"], "auto")
assert (tags, origin, changed) == (["review-panel:manual", "keep", "review-panel"], "manual", True)
tags, origin, changed = lc.merge_tags(["review-panel:manual"], ["keep"], "auto")
assert origin == "manual" and "review-panel:auto" not in tags and "review-panel" in tags and changed is True
tags, origin, changed = lc.merge_tags([], ["keep"], "auto")
assert (tags, origin, changed) == (["keep", "review-panel", "review-panel:auto"], "auto", True)
# Already tagged via annotations.tags -> no-op on subsequent auto hook
tags, origin, changed = lc.merge_tags([], ["keep", "review-panel", "review-panel:auto"], None)
assert (tags, origin, changed) == (["keep", "review-panel", "review-panel:auto"], "auto", False)

# 3. Auto-archive eligibility protections
def mk_conv(cid, title, meta_tags=(), ann_tags=(), pinned=False, starred=False, archived=False, run_state="RUN_STATE_IDLE"):
    return {
        "id": cid,
        "metadata": {"tags": list(meta_tags)},
        "annotations": {
            "title": title,
            "tags": list(ann_tags),
            "pinned": pinned,
            "starred": starred,
            "archived": archived,
        },
        "state": {"runState": run_state},
    }

assert lc.is_auto_archive_eligible(mk_conv("c1", "🟢 Review PR #1", meta_tags=["review-panel:auto"]))
assert lc.is_auto_archive_eligible(mk_conv("c2", "✅ Review PR #2", ann_tags=["review-panel:auto"]))
assert not lc.is_auto_archive_eligible(mk_conv("c3", "🟢 Review PR #3", meta_tags=["review-panel:auto"], pinned=True))
assert not lc.is_auto_archive_eligible(mk_conv("c4", "✅ Review PR #4", ann_tags=["review-panel:auto"], starred=True))
assert not lc.is_auto_archive_eligible(mk_conv("c5", "🟢 Review PR #5", meta_tags=["review-panel:auto"], archived=True))
assert not lc.is_auto_archive_eligible(mk_conv("c6", "🟢 Review PR #6", meta_tags=["review-panel:auto"], run_state="RUN_STATE_RUNNING"))
assert not lc.is_auto_archive_eligible(mk_conv("c7", "🟢 Review PR #7", meta_tags=["review-panel:auto"], run_state="RUN_STATE_CANCELLING"))
for blocked_prefix in ("⏳", "❓", "✋", "🔴", "⚠️", "🟡", "🔴 🟢", ""):
    title = f"{blocked_prefix} Review PR #8".strip()
    assert not lc.is_auto_archive_eligible(mk_conv("c8", title, meta_tags=["review-panel:auto"])), title
assert not lc.is_auto_archive_eligible(mk_conv("c9", "🟢 Review PR #9", ann_tags=["review-panel:manual"]))
assert not lc.is_auto_archive_eligible(mk_conv("c10", "🟢 Review PR #10", meta_tags=["review-panel:auto"], ann_tags=["review-panel:manual"]))
assert not lc.is_auto_archive_eligible(mk_conv("c11", "🟢 Review PR #11", ann_tags=["review-panel"]))
assert not lc.is_auto_archive_eligible(mk_conv("c12", "🟢 Review PR #12"))

# 4. Loopback base URL validation
assert lc.build_base_url("localhost:8080") == "http://localhost:8080"
assert lc.build_base_url("https://127.0.0.1:4242/") == "https://127.0.0.1:4242"
assert lc.build_base_url("[::1]:4242") == "http://[::1]:4242"
for bad_addr in ("", "example.com:4242", "http://127.0.0.1:4242/extra", "ftp://127.0.0.1:4242", "http://127.0.0.1:4242?x=1"):
    try:
        lc.build_base_url(bad_addr)
        raise AssertionError(f"expected ValueError for {bad_addr!r}")
    except ValueError:
        pass

base_env = {
    "ANTIGRAVITY_LS_ADDRESS": "127.0.0.1:4242",
    "ANTIGRAVITY_CSRF_TOKEN": "csrf-tok",
    "ANTIGRAVITY_CONVERSATION_ID": "conv-1",
}

def run_cli(argv, get_resp=None, list_pages=None, env=None, fail_update_ids=()):
    calls = []
    proxy_args = []
    real_proxy_handler = urllib.request.ProxyHandler
    page_idx = {"i": 0}
    eff_env = base_env if env is None else env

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
            assert timeout == 5, timeout
            assert req.get_header("Content-type") == "application/json", req.headers
            assert req.get_header("Connect-protocol-version") == "1", req.headers
            assert req.get_header("X-antigravity-csrf-token") == eff_env["ANTIGRAVITY_CSRF_TOKEN"], req.headers
            payload = json.loads(req.data.decode("utf-8"))
            calls.append((req.full_url, payload))
            if req.full_url.endswith("/GetConversation"):
                return FakeResp(get_resp)
            if req.full_url.endswith("/ListConversations"):
                pages = list_pages or [{"conversations": []}]
                idx = min(page_idx["i"], len(pages) - 1)
                page_idx["i"] += 1
                return FakeResp(pages[idx])
            if req.full_url.endswith("/UpdateConversation"):
                if payload.get("conversationId") in fail_update_ids:
                    raise urllib.error.URLError("transient failure")
                return FakeResp({})
            raise AssertionError(f"unexpected URL: {req.full_url}")

    def fake_proxy_handler(proxies=None):
        proxy_args.append(proxies)
        return real_proxy_handler(proxies)

    def fake_build_opener(*handlers):
        assert proxy_args and all(p == {} for p in proxy_args), f"expected empty ProxyHandler, got {proxy_args}"
        assert any(isinstance(h, lc._NoRedirectHandler) for h in handlers), handlers
        return FakeOpener()

    stdout_buf = io.StringIO()
    stderr_buf = io.StringIO()
    with mock.patch.dict(os.environ, eff_env, clear=True), \
         mock.patch.object(urllib.request, "ProxyHandler", fake_proxy_handler), \
         mock.patch.object(urllib.request, "build_opener", fake_build_opener), \
         mock.patch.object(sys, "stdout", stdout_buf), \
         mock.patch.object(sys, "stderr", stderr_buf):
        rc = lc.main(argv)
    return rc, calls, stdout_buf.getvalue(), stderr_buf.getvalue()

# 5. Full manual transition sequence preserving tags & unrelated emoji
rc, calls, _, _ = run_cli(
    ["--state", "running", "--fallback-title", "Review: PR #42"],
    get_resp={"conversation": {"metadata": {}, "annotations": {"title": "🚀 Review PR #42 🔴", "tags": ["user-tag"]}, "state": {}}},
)
assert rc == 0 and len(calls) == 2
assert calls[1][1] == {
    "conversationId": "conv-1",
    "annotations": {
        "title": "⏳ 🚀 Review PR #42 🔴",
        "tags": ["user-tag", "review-panel", "review-panel:manual"],
    },
}, calls[1]

# Multi-state flag picks highest precedence; idempotent skips UpdateConversation
rc, calls, _, _ = run_cli(
    ["--state", "clean,degraded", "--state", "warning"],
    get_resp={"metadata": {}, "annotations": {"title": "⏳ Review PR #42", "tags": ["review-panel", "review-panel:manual"]}, "state": {}},
)
assert rc == 0 and calls[1][1] == {"conversationId": "conv-1", "annotations": {"title": "\u26a0\ufe0f Review PR #42"}}, calls[1]

rc, calls, _, _ = run_cli(
    ["--state", "done"],
    get_resp={"metadata": {}, "annotations": {"title": "✅ Review PR #42", "tags": ["review-panel", "review-panel:manual"]}, "state": {}},
)
assert rc == 0 and len(calls) == 1, calls

# Immediate auto-archive on review-panel:auto reaching clean/done (even while RUN_STATE_RUNNING)
rc, calls, _, _ = run_cli(
    ["--state", "clean", "--origin", "auto"],
    get_resp={"metadata": {"tags": ["review-panel", "review-panel:auto"]}, "annotations": {"title": "⏳ Review PR #42"}, "state": {"runState": "RUN_STATE_RUNNING"}},
)
assert rc == 0 and calls[1][1] == {"conversationId": "conv-1", "annotations": {"title": "🟢 Review PR #42", "archived": True}}, calls[1]

# --no-auto-archive blocks immediate archiving
rc, calls, _, _ = run_cli(
    ["--state", "done", "--origin", "auto", "--no-auto-archive"],
    get_resp={"metadata": {"tags": ["review-panel", "review-panel:auto"]}, "annotations": {"title": "⏳ Review PR #42"}, "state": {"runState": "RUN_STATE_RUNNING"}},
)
assert rc == 0 and calls[1][1] == {"conversationId": "conv-1", "annotations": {"title": "✅ Review PR #42"}}, calls[1]

# Pinned / starred / manual never auto-archived even on clean/done
for extra in ({"pinned": True}, {"starred": True}):
    rc, calls, _, _ = run_cli(
        ["--state", "clean", "--origin", "auto"],
        get_resp={"metadata": {"tags": ["review-panel:auto"]}, "annotations": {"title": "⏳ PR", **extra}, "state": {}},
    )
    assert rc == 0 and "archived" not in calls[1][1]["annotations"], calls[1]

# Bare-indicator title -> summary -> empty skips title update
rc, calls, _, _ = run_cli(
    ["--state", "approval"],
    get_resp={"metadata": {}, "annotations": {"title": "🔴", "tags": ["review-panel", "review-panel:manual"]}, "state": {"summary": "  "}},
)
assert rc == 0 and len(calls) == 1, calls

# 6. --archive-sweep pagination, repeated-token guard, no server-side tags filter, combined --state no double-archive, error tolerance
pages = [
    {
        "conversations": [
            mk_conv("conv-1", "✅ Current", ann_tags=["review-panel", "review-panel:auto"]),
            mk_conv("auto-ok-meta", "🟢 PR 1", meta_tags=["review-panel:auto"]),
            mk_conv("auto-fail", "✅ PR 2", ann_tags=["review-panel:auto"]),
            mk_conv("auto-pinned", "🟢 PR 3", meta_tags=["review-panel:auto"], pinned=True),
            mk_conv("manual-ok", "🟢 PR 4", ann_tags=["review-panel:manual"]),
            mk_conv("auto-running", "🟢 PR 5", meta_tags=["review-panel:auto"], run_state="RUN_STATE_RUNNING"),
            mk_conv("auto-caution", "🔴 🟢 PR 6", meta_tags=["review-panel:auto"]),
        ],
        "nextPageToken": "tok-2",
    },
    {
        "conversations": [
            mk_conv("auto-ok-ann", "✅ PR 7", ann_tags=["review-panel:auto"]),
            mk_conv("untagged", "🟢 PR 8"),
        ],
        "nextPageToken": "tok-2",  # repeated token terminates loop
    },
]
rc, calls, out, err = run_cli(
    ["--state", "done", "--origin", "auto", "--archive-sweep", "--json"],
    get_resp={"metadata": {}, "annotations": {"title": "⏳ Current", "tags": ["review-panel", "review-panel:auto"]}, "state": {"runState": "RUN_STATE_RUNNING"}},
    list_pages=pages,
    fail_update_ids=("auto-fail",),
)
assert rc == 0, (rc, err)
payload = json.loads(out)
assert payload["archived"] is True
assert payload["swept"] == ["auto-ok-meta", "auto-ok-ann"], payload
assert len(payload["errors"]) == 1 and "auto-fail" in payload["errors"][0], payload
list_calls = [c[1] for c in calls if c[0].endswith("/ListConversations")]
assert len(list_calls) == 2 and all("tags" not in req and req["includeArchived"] is False for req in list_calls), list_calls
archived_ids = [c[1]["conversationId"] for c in calls if c[0].endswith("/UpdateConversation") and c[1]["annotations"].get("archived")]
assert archived_ids == ["conv-1", "auto-ok-meta", "auto-fail", "auto-ok-ann"], archived_ids

# --dry-run sends zero UpdateConversation calls
rc, calls, out, _ = run_cli(["--archive-sweep", "--dry-run", "--json"], list_pages=pages)
assert rc == 0 and not any(c[0].endswith("/UpdateConversation") for c in calls), calls
assert json.loads(out)["swept"] == ["conv-1", "auto-ok-meta", "auto-fail", "auto-ok-ann"]

# 7. Missing env vars no-op cleanly; missing conversation ID still allows --archive-sweep
for missing_key in ("ANTIGRAVITY_LS_ADDRESS", "ANTIGRAVITY_CSRF_TOKEN"):
    partial = {k: v for k, v in base_env.items() if k != missing_key}
    rc, calls, _, _ = run_cli(["--state", "running", "--archive-sweep"], env=partial)
    assert rc == 0 and calls == [], (missing_key, rc, calls)
no_cid = {k: v for k, v in base_env.items() if k != "ANTIGRAVITY_CONVERSATION_ID"}
rc, calls, _, _ = run_cli(["--state", "running"], env=no_cid)
assert rc == 0 and calls == [], (rc, calls)
rc, calls, out, _ = run_cli(["--state", "running", "--archive-sweep", "--json"], env=no_cid, list_pages=[{"conversations": [mk_conv("auto-only", "🟢 PR 9", ann_tags=["review-panel:auto"])]}])
assert rc == 0 and json.loads(out)["swept"] == ["auto-only"]
assert not any(c[0].endswith("/GetConversation") for c in calls), calls

# 8. Invalid state / bad conversation ID fail non-zero before HTTP calls
for bad_args in (["--state", "bogus"], ["--state", ""], ["--state", "running", "--conversation-id", "bad/id"], []):
    try:
        rc, calls, _, _ = run_cli(bad_args)
    except SystemExit as exc:
        rc = exc.code if isinstance(exc.code, int) else 1
        calls = []
    assert rc != 0 and calls == [], (bad_args, rc, calls)

# 9. Redirect refusal handler raises HTTPError
handler = lc._NoRedirectHandler()
req = urllib.request.Request("http://127.0.0.1:4242/test", method="POST")
try:
    handler.redirect_request(req, None, 302, "Found", {}, "http://evil.test/steal")
    raise AssertionError("expected redirect refusal")
except urllib.error.HTTPError as exc:
    assert exc.code == 302

print("PASS: conversation lifecycle contract and helper tests valid")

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
