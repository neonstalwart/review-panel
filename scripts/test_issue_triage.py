#!/usr/bin/env python3
"""Unit tests for the inline Python script in .github/workflows/reusable-issue-triage.yml."""

from __future__ import annotations

import http.client
import io
import json
import pathlib
import re
import textwrap
import types
import unittest
import urllib.error
from unittest import mock

ROOT = pathlib.Path(__file__).resolve().parent.parent
WORKFLOW_PATH = ROOT / ".github" / "workflows" / "reusable-issue-triage.yml"


def load_triage_module() -> types.ModuleType:
    raw = WORKFLOW_PATH.read_text(encoding="utf-8")
    match = re.search(r"python3 - <<'PY'\n(.*?)\n          PY", raw, re.DOTALL)
    if not match:
        raise AssertionError("Could not locate inline python block in workflow")
    source = textwrap.dedent(match.group(1))
    mod = types.ModuleType("reusable_issue_triage")
    exec(compile(source, str(WORKFLOW_PATH), "exec"), mod.__dict__)
    return mod


TRIAGE = load_triage_module()


class _FakeResponse:
    def __init__(self, payload: dict):
        self._body = json.dumps(payload).encode("utf-8")

    def read(self) -> bytes:
        return self._body

    def __enter__(self) -> _FakeResponse:
        return self

    def __exit__(self, *args: object) -> None:
        return None


def _http_error(code: int, message: str) -> urllib.error.HTTPError:
    return urllib.error.HTTPError(
        url="https://example.test",
        code=code,
        msg="err",
        hdrs=None,  # type: ignore[arg-type]
        fp=io.BytesIO(message.encode("utf-8")),
    )


class IssueTriageTest(unittest.TestCase):
    def test_validate_issue_number(self) -> None:
        self.assertEqual(TRIAGE.validate_issue_number("42"), "42")
        self.assertEqual(TRIAGE.validate_issue_number(" 7 "), "7")
        for bad in ["", "0", "#25", "12/comments", "abc", "-1"]:
            with self.assertRaises(ValueError):
                TRIAGE.validate_issue_number(bad)

    def test_validate_model(self) -> None:
        self.assertEqual(TRIAGE.validate_model(""), TRIAGE.DEFAULT_MODEL)
        self.assertEqual(TRIAGE.validate_model("gemini-3.5-flash"), "gemini-3.5-flash")
        for bad in ["../other", "a/b", "model?x=1", "model#frag"]:
            with self.assertRaises(ValueError):
                TRIAGE.validate_model(bad)

    def test_has_open_questions(self) -> None:
        self.assertFalse(
            TRIAGE.has_open_questions(
                "### Open Questions / Decisions Needed\nNone — ready to implement.\n\n### Suggested Verification\n`go test`"
            )
        )
        self.assertFalse(
            TRIAGE.has_open_questions("### Open Questions / Decisions Needed\n- None.\n")
        )
        self.assertTrue(
            TRIAGE.has_open_questions(
                "### Open Questions / Decisions Needed\n- Should we use YAML or JSON?\n"
            )
        )
        self.assertTrue(
            TRIAGE.has_open_questions(
                "### Open Questions / Decisions Needed\nClarify target package.\n"
            )
        )
        self.assertTrue(TRIAGE.has_open_questions("### Scope & Affected Areas\n- a.go"))

    def test_extract_candidate_text_empty_and_normal(self) -> None:
        self.assertEqual(TRIAGE.extract_candidate_text({}), ("", ""))
        self.assertEqual(TRIAGE.extract_candidate_text({"candidates": []}), ("", ""))
        text, reason = TRIAGE.extract_candidate_text(
            {
                "candidates": [
                    {
                        "finishReason": "MAX_TOKENS",
                        "content": {
                            "parts": [
                                {"text": "internal", "thought": True},
                                {"text": "visible"},
                            ]
                        },
                    }
                ]
            }
        )
        self.assertEqual((text, reason), ("visible", "MAX_TOKENS"))

    def test_get_file_tree_truncation_and_error(self) -> None:
        with mock.patch.object(
            TRIAGE.subprocess,
            "check_output",
            return_value="a.go\nb.go\nc.go\n",
        ):
            self.assertEqual(
                TRIAGE.get_file_tree(max_lines=2, max_chars=100),
                "a.go\nb.go\n... [1 more files omitted]",
            )
        with mock.patch.object(
            TRIAGE.subprocess,
            "check_output",
            side_effect=OSError("no git"),
        ):
            self.assertEqual(TRIAGE.get_file_tree(), "(unavailable)")

    def test_resolve_issue_override_and_pr_rejection(self) -> None:
        self.assertEqual(
            TRIAGE.resolve_issue("o/r", "tok", "5", "5", "Event Title", "Event Body"),
            ("Event Title", "Event Body"),
        )
        with mock.patch.object(
            TRIAGE,
            "gh_req",
            return_value={"title": "Fetched", "body": "Body"},
        ) as m_gh:
            self.assertEqual(
                TRIAGE.resolve_issue("o/r", "tok", "9", "5", "Event Title", "Event Body"),
                ("Fetched", "Body"),
            )
            m_gh.assert_called_once()
        with mock.patch.object(
            TRIAGE,
            "gh_req",
            return_value={"title": "PR", "pull_request": {"url": "..."}},
        ):
            with self.assertRaises(ValueError):
                TRIAGE.resolve_issue("o/r", "tok", "12", "", "", "")

    def test_gh_req_retries_transient_error(self) -> None:
        with (
            mock.patch.object(
                TRIAGE.urllib.request,
                "urlopen",
                side_effect=[
                    _http_error(503, "unavailable"),
                    _FakeResponse({"ok": True}),
                ],
            ),
            mock.patch.object(TRIAGE.time, "sleep"),
        ):
            self.assertEqual(TRIAGE.gh_req("o/r", "tok", "/issues/1"), {"ok": True})

        with (
            mock.patch.object(
                TRIAGE.urllib.request,
                "urlopen",
                side_effect=_http_error(404, "not found"),
            ),
            mock.patch.object(TRIAGE.time, "sleep"),
        ):
            with self.assertRaises(RuntimeError) as ctx:
                TRIAGE.gh_req("o/r", "tok", "/issues/999", max_attempts=2)
            self.assertIn("404", str(ctx.exception))

    def test_call_gemini_thinking_fallback_and_transport_retry(self) -> None:
        seen_payloads: list[dict] = []

        def fake_urlopen(req, timeout=120):
            seen_payloads.append(json.loads(req.data.decode("utf-8")))
            call_num = len(seen_payloads)
            if call_num == 1:
                raise _http_error(400, "thinkingConfig is not supported")
            if call_num == 2:
                raise http.client.RemoteDisconnected("closed")
            return _FakeResponse({"candidates": []})

        with (
            mock.patch.object(TRIAGE.urllib.request, "urlopen", side_effect=fake_urlopen),
            mock.patch.object(TRIAGE.time, "sleep"),
        ):
            res = TRIAGE.call_gemini("k", "gemini-3.5-flash-lite", "hi", "LOW")
        self.assertEqual(res, {"candidates": []})
        self.assertIn("thinkingConfig", seen_payloads[0]["generationConfig"])
        self.assertNotIn("thinkingConfig", seen_payloads[1]["generationConfig"])


if __name__ == "__main__":
    unittest.main()
