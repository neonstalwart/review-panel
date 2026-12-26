#!/usr/bin/env python3
"""Manifest, documentation contract, parity, and unit tests for review-panel lifecycle."""

import http.client
import importlib.util
import io
import json
import os
import pathlib
import re
import sys
import unittest
import unittest.mock as mock
import urllib.error
import urllib.request

sys.dont_write_bytecode = True

ROOT = pathlib.Path(__file__).resolve().parent.parent
FIXTURE = json.loads((ROOT / "scripts/testdata/lifecycle_parity.json").read_text())

_SPEC = importlib.util.spec_from_file_location(
    "conversation_lifecycle",
    ROOT / "shared/scripts/conversation-lifecycle.py",
)
lc = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(lc)

BASE_ENV = {
    "ANTIGRAVITY_LS_ADDRESS": "127.0.0.1:4242",
    "ANTIGRAVITY_CSRF_TOKEN": "csrf-tok",
    "ANTIGRAVITY_CONVERSATION_ID": "conv-1",
}


def extract_h2(doc: str, heading: str) -> str:
    m = re.search(rf"(?ms)^## {re.escape(heading)}\n(.*?)(?=^## |\Z)", doc)
    if not m:
        raise AssertionError(f"Missing '## {heading}' section")
    return m.group(1)


def mk_conv(
    cid: str,
    title: str,
    meta_tags=(),
    ann_tags=(),
    pinned: bool = False,
    starred: bool = False,
    archived: bool = False,
    run_state: str = "RUN_STATE_IDLE",
) -> dict:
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


def make_fake_opener(
    calls: list,
    proxy_args: list,
    eff_csrf: str,
    get_resp=None,
    list_pages=None,
    fail_list_at=None,
    fail_get: bool = False,
    fail_update_ids=(),
    fail_update_exc=None,
    oversized_list_bytes: int = 0,
):
    real_proxy_handler = urllib.request.ProxyHandler
    page_idx = {"i": 0}

    class FakeResp:
        def __init__(self, body_bytes: bytes):
            self._buf = io.BytesIO(body_bytes)

        def read(self, amt=-1):
            return self._buf.read(amt)

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

    class FakeOpener:
        def open(self, req, timeout=None):
            assert req.get_method() == "POST", req.get_method()
            assert timeout == lc.DEFAULT_TIMEOUT, timeout
            assert req.get_header("Content-type") == "application/json", req.headers
            assert req.get_header("Connect-protocol-version") == "1", req.headers
            assert req.get_header("X-antigravity-csrf-token") == eff_csrf, req.headers
            payload = json.loads(req.data.decode("utf-8"))
            calls.append((req.full_url, payload))
            if req.full_url.endswith("/GetConversation"):
                if fail_get:
                    raise http.client.RemoteDisconnected("connection dropped")
                return FakeResp(json.dumps(get_resp).encode("utf-8"))
            if req.full_url.endswith("/ListConversations"):
                idx = page_idx["i"]
                page_idx["i"] += 1
                if fail_list_at is not None and idx == fail_list_at:
                    raise urllib.error.URLError("list failed")
                if oversized_list_bytes > 0:
                    return FakeResp(b"{" + b"a" * oversized_list_bytes)
                pages = list_pages or [{"conversations": []}]
                return FakeResp(json.dumps(pages[min(idx, len(pages) - 1)]).encode("utf-8"))
            if req.full_url.endswith("/UpdateConversation"):
                if payload.get("conversationId") in fail_update_ids:
                    exc = fail_update_exc or urllib.error.URLError("transient failure")
                    raise exc
                return FakeResp(b"{}")
            raise AssertionError(f"unexpected URL: {req.full_url}")

    def fake_proxy_handler(proxies=None):
        proxy_args.append(proxies)
        return real_proxy_handler(proxies)

    def fake_build_opener(*handlers):
        assert proxy_args and all(p == {} for p in proxy_args), proxy_args
        assert any(isinstance(h, lc._NoRedirectHandler) for h in handlers), handlers
        return FakeOpener()

    return fake_proxy_handler, fake_build_opener


def run_cli(argv, get_resp=None, list_pages=None, env=None, **kwargs):
    calls = []
    proxy_args = []
    eff_env = BASE_ENV if env is None else env
    fake_proxy, fake_opener = make_fake_opener(
        calls,
        proxy_args,
        eff_env.get("ANTIGRAVITY_CSRF_TOKEN", ""),
        get_resp=get_resp,
        list_pages=list_pages,
        **kwargs,
    )
    stdout_buf = io.StringIO()
    stderr_buf = io.StringIO()
    with mock.patch.dict(os.environ, eff_env, clear=True), \
         mock.patch.object(urllib.request, "ProxyHandler", fake_proxy), \
         mock.patch.object(urllib.request, "build_opener", fake_opener), \
         mock.patch.object(sys, "stdout", stdout_buf), \
         mock.patch.object(sys, "stderr", stderr_buf):
        rc = lc.main(argv)
    return rc, calls, stdout_buf.getvalue(), stderr_buf.getvalue()


class ManifestAndDocsTest(unittest.TestCase):
    def test_plugin_manifest_frontmatter_fences_and_links(self):
        pj = json.loads((ROOT / "plugin.json").read_text())
        allowed = {
            "name",
            "displayName",
            "description",
            "version",
            "suggestedPrompts",
            "author",
            "homepage",
            "repository",
            "logo",
            "disabled",
        }
        self.assertEqual(set(pj.keys()) - allowed, set())
        self.assertEqual(pj.get("name"), "review-panel")
        self.assertEqual(pj.get("version"), "0.2.0")
        self.assertIsInstance(pj.get("suggestedPrompts"), list)
        self.assertEqual(len(pj["suggestedPrompts"]), 3)

        for skill in ("skills/code-review/SKILL.md", "skills/doc-review/SKILL.md"):
            txt = (ROOT / skill).read_text()
            m = re.match(r"^---\n(.*?)\n---\n", txt, re.S)
            self.assertIsNotNone(m, f"Missing YAML frontmatter in {skill}")
            self.assertIn("name:", m.group(1))
            self.assertIn("description:", m.group(1))

        art = (ROOT / "shared/surfaces/antigravity-artifact.md").read_text()
        self.assertIn("````markdown", art)
        self.assertIn("\n````\n", art)
        opens = re.findall(r"^````markdown$", art, re.M)
        closes = re.findall(r"^````$", art, re.M)
        self.assertGreaterEqual(len(opens), 2)
        self.assertEqual(len(opens), len(closes))
        art_lines = art.splitlines()
        for i, line in enumerate(art_lines):
            if line.strip().endswith("</summary>"):
                self.assertTrue(i + 1 < len(art_lines) and art_lines[i + 1] == "", f"line {i+1}")
            if line.strip() == "</details>":
                self.assertTrue(i > 0 and art_lines[i - 1] == "", f"line {i+1}")

        link_re = re.compile(r"\[[^\]]+\]\(([^)]+)\)")
        broken = []
        candidates = (
            list(ROOT.glob("README.md"))
            + list(ROOT.glob("AGENTS.md"))
            + list((ROOT / "skills").rglob("*.md"))
            + list((ROOT / "shared").rglob("*.md"))
        )
        for md in candidates:
            for target in link_re.findall(md.read_text()):
                t = target.strip().split("#")[0]
                if not t or target.startswith(("http://", "https://", "file://", "customization://", "#")):
                    continue
                if not (md.parent / t).resolve().exists():
                    broken.append((md.relative_to(ROOT).as_posix(), target))
        self.assertEqual(broken, [])

    def test_lifecycle_doc_and_skill_contracts(self):
        lc_doc = (ROOT / "shared/conversation-lifecycle.md").read_text()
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
            "no CLI override flag",
        ):
            self.assertIn(tok, lc_doc)
        for raw_alert in ("[!CAUTION]", "[!IMPORTANT]", "[!WARNING]", "[!TIP]"):
            self.assertNotIn(raw_alert, lc_doc)

        art = (ROOT / "shared/surfaces/antigravity-artifact.md").read_text()
        sec = extract_h2(art, "Conversation Lifecycle Sync")
        self.assertIn("conversation-lifecycle.md", sec)
        self.assertIn("conversation-lifecycle.py", sec)
        self.assertIn("--no-auto-archive", sec)
        self.assertIn('[--fallback-title "<safe label>"]', sec)
        self.assertNotIn("<<'PY'", art)
        for raw_alert in ("[!CAUTION]", "[!IMPORTANT]", "[!WARNING]", "[!TIP]"):
            self.assertNotIn(raw_alert, sec)

        orch = (ROOT / "shared/orchestrator.md").read_text()
        step1 = extract_h2(orch, "Step 1: Parse Request & Detect Surface")
        self.assertIn("Clarification-Pause Protocol", step1)
        self.assertIn("ask_question", step1)
        self.assertIn("❓", step1)
        self.assertIn("conversation-lifecycle.md", step1)
        self.assertIn("--state running", step1)
        step6 = extract_h2(orch, "Step 6: Render to Active Surface")
        self.assertIn("antigravity-artifact.md", step6)
        self.assertIn("tui-cli.md", step6)
        self.assertIn("conversation-lifecycle.md", step6)
        self.assertIn("standalone final tool call", step6)
        self.assertRegex(step6, re.compile(r"no\b.*conversation title", re.I))
        step7 = extract_h2(orch, "Step 7: Iterate & Optional PR Publishing")
        self.assertIn("antigravity-artifact.md", step7)
        self.assertIn("conversation-lifecycle.md", step7)
        self.assertIn("Published", step7)
        self.assertIn("standalone final tool call", step7)
        self.assertIn("🟢", step7)
        self.assertIn("merged or explicitly finished", step7)
        self.assertIn("✅", step7)

        gh_pr_doc = (ROOT / "shared/surfaces/github-pr.md").read_text()
        self.assertIn("✋", extract_h2(gh_pr_doc, "Step 3: Present Mandatory Dry-Run Preview"))
        step4_pr = extract_h2(gh_pr_doc, "Step 4: Execute Only After Explicit Confirmation")
        self.assertIn("conversation-lifecycle.md", step4_pr)
        self.assertIn("--archive-sweep", step4_pr)
        self.assertIn("Published", step4_pr)
        self.assertIn("`🟢` (`clean`) for a zero-finding `APPROVE`", step4_pr)
        self.assertIn("back from `⏳`", step4_pr)

        reviewer_skill = (ROOT / ".agents/skills/review-panel-pr-reviewer/SKILL.md").read_text()
        for tok in (
            "conversation-lifecycle.py",
            "--origin auto",
            "--archive-sweep",
            "--no-auto-archive",
            "Never trigger `❓` clarification pauses",
            "<caution|degraded|warning|approval|clean|done>",
            "If `pr-review-publish` fails",
            "standalone final tool call",
            "pr-review-merge",
        ):
            self.assertIn(tok, reviewer_skill)

    def test_verdict_taxonomy_contract(self):
        for md_dir in ("shared", "skills"):
            for md in (ROOT / md_dir).rglob("*.md"):
                low = md.read_text().lower()
                for banned in ("approve with nits", "approve with reservations"):
                    self.assertNotIn(banned, low, str(md.relative_to(ROOT)))
        orch = (ROOT / "shared/orchestrator.md").read_text()
        for tok in ("`Request changes`", "`Comment`", "`Approve`"):
            self.assertIn(tok, orch)
        gh_pr = (ROOT / "shared/surfaces/github-pr.md").read_text()
        self.assertIn("Never combine `APPROVE` with findings or inline comments", gh_pr)


class LifecycleParityTest(unittest.TestCase):
    def test_constants_match_fixture(self):
        c = FIXTURE["constants"]
        self.assertEqual(list(lc.STATE_ORDER), c["state_order"])
        self.assertEqual(set(lc.ARCHIVABLE_STATES), set(c["archivable_states"]))
        self.assertEqual(lc.TAG_ROOT, c["tags"]["root"])
        self.assertEqual(lc.TAG_MANUAL, c["tags"]["manual"])
        self.assertEqual(lc.TAG_AUTO, c["tags"]["auto"])
        self.assertEqual(lc.MAX_SWEEP_PAGES, c["max_sweep_pages"])
        self.assertEqual(lc.DEFAULT_TIMEOUT, c["default_timeout_seconds"])
        self.assertEqual(lc.DEFAULT_RESPONSE_LIMIT_BYTES, c["default_response_limit_bytes"])
        self.assertEqual(lc.LIST_RESPONSE_LIMIT_BYTES, c["list_response_limit_bytes"])

    def test_extract_leading_state_parity(self):
        for case in FIXTURE["extract_leading_state_cases"]:
            with self.subTest(title=case["title"]):
                got = lc.extract_leading_state(case["title"]) or ""
                self.assertEqual(got, case["want"])

    def test_merge_tags_parity(self):
        for case in FIXTURE["merge_tags_cases"]:
            with self.subTest(name=case["name"]):
                origin_arg = case["requested_origin"] or None
                got_tags, _, got_changed = lc.merge_tags(
                    case["metadata_tags"],
                    case["annotation_tags"],
                    origin_arg,
                )
                self.assertEqual(got_tags, case["want_tags"])
                self.assertEqual(got_changed, case["want_changed"])

    def test_auto_archive_eligible_parity(self):
        for case in FIXTURE["auto_archive_eligible_cases"]:
            with self.subTest(name=case["name"]):
                self.assertEqual(lc.is_auto_archive_eligible(case["conv"]), case["want"])


class LifecycleHelpersTest(unittest.TestCase):
    def test_precedence_aliases_and_base_title(self):
        self.assertEqual(lc.normalize_state("\u26a0"), "degraded")
        self.assertEqual(lc.normalize_state("request-changes"), "caution")
        self.assertEqual(lc.normalize_state("busy"), "running")
        self.assertEqual(lc.normalize_state("closed"), "done")
        self.assertEqual(
            lc.resolve_precedence(
                ["done", "clean", "warning", "degraded", "caution", "approval", "clarify", "running"]
            ),
            "running",
        )
        self.assertEqual(lc.resolve_precedence(["done", "warning", "degraded"]), "degraded")
        self.assertEqual(lc.resolve_precedence(["done", "clean"]), "clean")
        self.assertEqual(lc.resolve_base_title("🔴 🟡 \u26a0\ufe0f Review PR #5", "ignored"), "Review PR #5")
        self.assertEqual(lc.resolve_base_title("🔴", "Summary title"), "Summary title")
        self.assertEqual(lc.resolve_base_title("🔴", "  ", "Review: PR #5"), "Review: PR #5")
        self.assertEqual(lc.resolve_base_title("🔴", "  ", ""), "")

    def test_loopback_validation_and_redirect_refusal(self):
        self.assertEqual(lc.build_base_url("localhost:8080"), "http://localhost:8080")
        self.assertEqual(lc.build_base_url("https://127.0.0.1:4242/"), "https://127.0.0.1:4242")
        self.assertEqual(lc.build_base_url("[::1]:4242"), "http://[::1]:4242")
        for bad in ("", "example.com:4242", "http://127.0.0.1:4242/extra", "ftp://127.0.0.1:4242", "http://127.0.0.1:4242?x=1"):
            with self.subTest(addr=bad):
                with self.assertRaises(ValueError):
                    lc.build_base_url(bad)

        handler = lc._NoRedirectHandler()
        req = urllib.request.Request("http://127.0.0.1:4242/test", method="POST")
        with self.assertRaises(urllib.error.HTTPError) as ctx:
            handler.redirect_request(req, None, 302, "Found", {}, "http://evil.test/steal")
        self.assertEqual(ctx.exception.code, 302)

    def test_call_service_bounded_read_cap(self):
        calls, proxy_args = [], []
        fake_proxy, fake_opener = make_fake_opener(calls, proxy_args, "tok", oversized_list_bytes=128)
        with mock.patch.object(urllib.request, "ProxyHandler", fake_proxy), \
             mock.patch.object(urllib.request, "build_opener", fake_opener):
            with self.assertRaisesRegex(ValueError, "exceeded max size of 64 bytes"):
                lc.call_service("http://127.0.0.1:4242", "tok", "ListConversations", {}, max_bytes=64)

    def test_sync_conversation_bare_title_skips_auto_archive(self):
        for raw_title, target_state in (("🔴", "done"), ("🟢", "caution")):
            with self.subTest(raw_title=raw_title, target_state=target_state):
                calls, proxy_args = [], []
                fake_proxy, fake_opener = make_fake_opener(
                    calls,
                    proxy_args,
                    "tok",
                    get_resp={
                        "metadata": {"tags": ["review-panel:auto"]},
                        "annotations": {"title": raw_title},
                        "state": {"summary": "  "},
                    },
                )
                result = {"updated": False, "archived": False, "errors": []}
                with mock.patch.object(urllib.request, "ProxyHandler", fake_proxy), \
                     mock.patch.object(urllib.request, "build_opener", fake_opener):
                    ok = lc._sync_conversation(
                        "http://127.0.0.1:4242",
                        "tok",
                        "conv-1",
                        target_state,
                        "",
                        "auto",
                        False,
                        False,
                        result,
                    )
                self.assertTrue(ok)
                self.assertFalse(result["archived"])
                # Only tags added (no title, no archived=True).
                self.assertEqual(calls[1][1]["annotations"], {"tags": ["review-panel"]})

    def test_sync_conversation_catches_http_exception(self):
        calls, proxy_args = [], []
        fake_proxy, fake_opener = make_fake_opener(calls, proxy_args, "tok", fail_get=True)
        result = {"updated": False, "archived": False, "errors": []}
        stderr_buf = io.StringIO()
        with mock.patch.object(urllib.request, "ProxyHandler", fake_proxy), \
             mock.patch.object(urllib.request, "build_opener", fake_opener), \
             mock.patch.object(sys, "stderr", stderr_buf):
            ok = lc._sync_conversation(
                "http://127.0.0.1:4242", "tok", "conv-1", "running", "", "auto", False, False, result
            )
        self.assertFalse(ok)
        self.assertEqual(len(result["errors"]), 1)
        self.assertIn("connection dropped", stderr_buf.getvalue())

    def test_run_archive_sweep_dedup_http_exception_and_page_cap(self):
        pages = [
            {
                "conversations": [
                    mk_conv("dup-id", "✅ PR 1", meta_tags=["review-panel:auto"]),
                    mk_conv("clean-id", "🟢 PR clean", meta_tags=["review-panel:auto"]),
                    mk_conv("drop-id", "✅ PR 2", ann_tags=["review-panel:auto"]),
                ],
                "nextPageToken": "tok-2",
            },
            {
                "conversations": [
                    mk_conv("dup-id", "✅ PR 1", meta_tags=["review-panel:auto"]),
                    mk_conv("ok-2", "✅ PR 3", ann_tags=["review-panel:auto"]),
                ],
            },
        ]
        calls, proxy_args = [], []
        fake_proxy, fake_opener = make_fake_opener(
            calls,
            proxy_args,
            "tok",
            list_pages=pages,
            fail_update_ids=("drop-id",),
            fail_update_exc=http.client.RemoteDisconnected("dropped"),
        )
        result = {"swept": [], "errors": []}
        stderr_buf = io.StringIO()
        with mock.patch.object(urllib.request, "ProxyHandler", fake_proxy), \
             mock.patch.object(urllib.request, "build_opener", fake_opener), \
             mock.patch.object(sys, "stderr", stderr_buf):
            ok = lc._run_archive_sweep("http://127.0.0.1:4242", "tok", "proj-9", "", False, result)
        self.assertTrue(ok)
        self.assertEqual(result["swept"], ["dup-id", "ok-2"])
        self.assertEqual(len(result["errors"]), 1)
        self.assertIn("drop-id", result["errors"][0])
        list_reqs = [c[1] for c in calls if c[0].endswith("/ListConversations")]
        self.assertEqual(len(list_reqs), 2)
        self.assertEqual(list_reqs[0], {"pageSize": 100, "includeArchived": False, "projectId": "proj-9"})
        self.assertEqual(
            list_reqs[1],
            {"pageSize": 100, "includeArchived": False, "projectId": "proj-9", "pageToken": "tok-2"},
        )
        archived_ids = [c[1]["conversationId"] for c in calls if c[0].endswith("/UpdateConversation")]
        self.assertEqual(archived_ids, ["dup-id", "drop-id", "ok-2"])

        # Verify MAX_SWEEP_PAGES stops unbounded distinct tokens.
        cap_pages = [{"conversations": [], "nextPageToken": f"tok-{i}"} for i in range(1, lc.MAX_SWEEP_PAGES + 10)]
        cap_calls, cap_proxies = [], []
        fake_proxy2, fake_opener2 = make_fake_opener(cap_calls, cap_proxies, "tok", list_pages=cap_pages)
        with mock.patch.object(urllib.request, "ProxyHandler", fake_proxy2), \
             mock.patch.object(urllib.request, "build_opener", fake_opener2):
            lc._run_archive_sweep("http://127.0.0.1:4242", "tok", "", "", False, {"swept": [], "errors": []})
        self.assertEqual(len(cap_calls), lc.MAX_SWEEP_PAGES)


class LifecycleCLITest(unittest.TestCase):
    def test_manual_transitions_precedence_and_idempotency(self):
        rc, calls, _, _ = run_cli(
            ["--state", "running", "--fallback-title", "Review: PR #42"],
            get_resp={
                "conversation": {
                    "metadata": {},
                    "annotations": {"title": "🚀 Review PR #42 🔴", "tags": ["user-tag"]},
                    "state": {},
                }
            },
        )
        self.assertEqual(rc, 0)
        self.assertEqual(len(calls), 2)
        self.assertEqual(
            calls[1][1],
            {
                "conversationId": "conv-1",
                "annotations": {
                    "title": "⏳ 🚀 Review PR #42 🔴",
                    "tags": ["user-tag", "review-panel", "review-panel:manual"],
                },
            },
        )

        rc, calls, _, _ = run_cli(
            ["--state", "clean,degraded", "--state", "warning"],
            get_resp={
                "metadata": {},
                "annotations": {"title": "⏳ Review PR #42", "tags": ["review-panel", "review-panel:manual"]},
                "state": {},
            },
        )
        self.assertEqual(rc, 0)
        self.assertEqual(calls[1][1], {"conversationId": "conv-1", "annotations": {"title": "\u26a0\ufe0f Review PR #42"}})

        rc, calls, _, _ = run_cli(
            ["--state", "done"],
            get_resp={
                "metadata": {},
                "annotations": {"title": "✅ Review PR #42", "tags": ["review-panel", "review-panel:manual"]},
                "state": {},
            },
        )
        self.assertEqual(rc, 0)
        self.assertEqual(len(calls), 1)

    def test_immediate_auto_archive_and_protections(self):
        # clean stays open (never auto-archived).
        rc, calls, _, _ = run_cli(
            ["--state", "clean", "--origin", "auto"],
            get_resp={
                "metadata": {"tags": ["review-panel", "review-panel:auto"]},
                "annotations": {"title": "⏳ Review PR #42"},
                "state": {"runState": "RUN_STATE_RUNNING"},
            },
        )
        self.assertEqual(rc, 0)
        self.assertEqual(
            calls[1][1],
            {"conversationId": "conv-1", "annotations": {"title": "🟢 Review PR #42"}},
        )

        # done auto-archives immediately for review-panel:auto.
        rc, calls, _, _ = run_cli(
            ["--state", "done", "--origin", "auto"],
            get_resp={
                "metadata": {"tags": ["review-panel", "review-panel:auto"]},
                "annotations": {"title": "⏳ Review PR #42"},
                "state": {"runState": "RUN_STATE_RUNNING"},
            },
        )
        self.assertEqual(rc, 0)
        self.assertEqual(
            calls[1][1],
            {"conversationId": "conv-1", "annotations": {"title": "✅ Review PR #42", "archived": True}},
        )

        rc, calls, _, _ = run_cli(
            ["--state", "done", "--origin", "auto", "--no-auto-archive"],
            get_resp={
                "metadata": {"tags": ["review-panel", "review-panel:auto"]},
                "annotations": {"title": "⏳ Review PR #42"},
                "state": {"runState": "RUN_STATE_RUNNING"},
            },
        )
        self.assertEqual(rc, 0)
        self.assertEqual(calls[1][1], {"conversationId": "conv-1", "annotations": {"title": "✅ Review PR #42"}})

        for extra in ({"pinned": True}, {"starred": True}):
            rc, calls, _, _ = run_cli(
                ["--state", "done", "--origin", "auto"],
                get_resp={"metadata": {"tags": ["review-panel:auto"]}, "annotations": {"title": "⏳ PR", **extra}, "state": {}},
            )
            self.assertEqual(rc, 0)
            self.assertNotIn("archived", calls[1][1]["annotations"])

    def test_archive_sweep_pagination_and_partial_json_on_list_failure(self):
        pages = [
            {
                "conversations": [
                    mk_conv("conv-1", "✅ Current", ann_tags=["review-panel", "review-panel:auto"]),
                    mk_conv("auto-ok-meta", "✅ PR 1", meta_tags=["review-panel:auto"]),
                    mk_conv("auto-clean", "🟢 PR clean", meta_tags=["review-panel:auto"]),
                    mk_conv("auto-fail", "✅ PR 2", ann_tags=["review-panel:auto"]),
                    mk_conv("auto-pinned", "✅ PR 3", meta_tags=["review-panel:auto"], pinned=True),
                    mk_conv("manual-ok", "✅ PR 4", ann_tags=["review-panel:manual"]),
                    mk_conv("auto-running", "✅ PR 5", meta_tags=["review-panel:auto"], run_state="RUN_STATE_RUNNING"),
                    mk_conv("auto-caution", "🔴 ✅ PR 6", meta_tags=["review-panel:auto"]),
                ],
                "nextPageToken": "tok-2",
            },
            {
                "conversations": [
                    mk_conv("auto-ok-ann", "✅ PR 7", ann_tags=["review-panel:auto"]),
                    mk_conv("untagged", "✅ PR 8"),
                ],
                "nextPageToken": "tok-2",
            },
        ]
        rc, calls, out, _ = run_cli(
            ["--state", "done", "--origin", "auto", "--archive-sweep", "--project-id", "proj-1", "--json"],
            get_resp={
                "metadata": {},
                "annotations": {"title": "⏳ Current", "tags": ["review-panel", "review-panel:auto"]},
                "state": {"runState": "RUN_STATE_RUNNING"},
            },
            list_pages=pages,
            fail_update_ids=("auto-fail",),
        )
        self.assertEqual(rc, 0)
        payload = json.loads(out)
        self.assertTrue(payload["archived"])
        self.assertEqual(payload["swept"], ["auto-ok-meta", "auto-ok-ann"])
        self.assertEqual(len(payload["errors"]), 1)
        list_calls = [c[1] for c in calls if c[0].endswith("/ListConversations")]
        self.assertEqual(
            list_calls,
            [
                {"pageSize": 100, "includeArchived": False, "projectId": "proj-1"},
                {"pageSize": 100, "includeArchived": False, "projectId": "proj-1", "pageToken": "tok-2"},
            ],
        )

        # Dry-run emits no UpdateConversation calls.
        rc, calls, out, _ = run_cli(["--archive-sweep", "--dry-run", "--json"], list_pages=pages)
        self.assertEqual(rc, 0)
        self.assertFalse(any(c[0].endswith("/UpdateConversation") for c in calls))
        self.assertEqual(json.loads(out)["swept"], ["conv-1", "auto-ok-meta", "auto-fail", "auto-ok-ann"])

        # ListConversations failure after sync succeeds still emits partial JSON and exits 1.
        rc, _, out, err = run_cli(
            ["--state", "done", "--origin", "auto", "--archive-sweep", "--json"],
            get_resp={
                "metadata": {},
                "annotations": {"title": "⏳ Current", "tags": ["review-panel", "review-panel:auto"]},
                "state": {"runState": "RUN_STATE_RUNNING"},
            },
            fail_list_at=0,
        )
        self.assertEqual(rc, 1)
        self.assertIn("ListConversations failed", err)
        partial = json.loads(out)
        self.assertTrue(partial["updated"])
        self.assertTrue(partial["archived"])
        self.assertTrue(any("list-conversations:" in e for e in partial["errors"]))

    def test_missing_env_vars_and_rejected_args(self):
        for missing_key in ("ANTIGRAVITY_LS_ADDRESS", "ANTIGRAVITY_CSRF_TOKEN"):
            partial = {k: v for k, v in BASE_ENV.items() if k != missing_key}
            rc, calls, _, _ = run_cli(["--state", "running", "--archive-sweep"], env=partial)
            self.assertEqual(rc, 0)
            self.assertEqual(calls, [])

        no_cid = {k: v for k, v in BASE_ENV.items() if k != "ANTIGRAVITY_CONVERSATION_ID"}
        rc, calls, _, _ = run_cli(["--state", "running"], env=no_cid)
        self.assertEqual(rc, 0)
        self.assertEqual(calls, [])

        rc, calls, out, _ = run_cli(
            ["--state", "running", "--archive-sweep", "--json"],
            env=no_cid,
            list_pages=[{"conversations": [mk_conv("auto-only", "✅ PR 9", ann_tags=["review-panel:auto"])]}],
        )
        self.assertEqual(rc, 0)
        self.assertEqual(json.loads(out)["swept"], ["auto-only"])
        self.assertFalse(any(c[0].endswith("/GetConversation") for c in calls))

        # --conversation-id override is rejected before any HTTP call.
        with mock.patch.object(sys, "stderr", io.StringIO()):
            with self.assertRaises(SystemExit) as ctx:
                run_cli(["--state", "running", "--conversation-id", "other"])
        self.assertEqual(ctx.exception.code, 2)

        # Invalid ANTIGRAVITY_CONVERSATION_ID env var exits 2 before HTTP calls.
        rc, calls, _, _ = run_cli(["--state", "running"], env={**BASE_ENV, "ANTIGRAVITY_CONVERSATION_ID": "bad/id"})
        self.assertEqual(rc, 2)
        self.assertEqual(calls, [])

        # Invalid state / empty args exit non-zero before HTTP calls.
        for bad_args in (["--state", "bogus"], ["--state", ""], []):
            try:
                rc, calls, _, _ = run_cli(bad_args)
            except SystemExit as exc:
                rc = exc.code if isinstance(exc.code, int) else 1
                calls = []
            self.assertNotEqual(rc, 0)
            self.assertEqual(calls, [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
