#!/usr/bin/env python3
"""Antigravity ConversationService lifecycle helper for review-panel.

Manages single-slot workflow status title prefixes, origin tagging
(`review-panel:manual` / `review-panel:auto`), and safe auto-archiving for
finished automated review conversations. Strictly stdlib-only and non-fatal
when ConversationService env vars are unset (e.g., `agy` TUI/CLI).

Keep state precedence, regexes, tags, sweep caps, timeouts, and response read
limits aligned with internal/autoworker/lifecycle.go and
internal/autoworker/ls.go (verified via scripts/testdata/lifecycle_parity.json).
"""

import argparse
import http.client
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Dict, Iterable, List, Optional, Tuple

STATE_ORDER = (
    "running",
    "clarify",
    "approval",
    "caution",
    "degraded",
    "warning",
    "clean",
    "done",
)

STATE_EMOJI: Dict[str, str] = {
    "running": "⏳",
    "clarify": "❓",
    "approval": "✋",
    "caution": "🔴",
    "degraded": "\u26a0\ufe0f",
    "warning": "🟡",
    "clean": "🟢",
    "done": "✅",
}

_STATE_RANK: Dict[str, int] = {name: idx for idx, name in enumerate(STATE_ORDER)}

STATE_ALIASES: Dict[str, str] = {
    # Canonical names
    "running": "running",
    "clarify": "clarify",
    "approval": "approval",
    "caution": "caution",
    "degraded": "degraded",
    "warning": "warning",
    "clean": "clean",
    "done": "done",
    # Readable aliases
    "busy": "running",
    "question": "clarify",
    "needs-decision": "clarify",
    "awaiting-approval": "approval",
    "confirm": "approval",
    "request-changes": "caution",
    "at-risk": "caution",
    "incomplete": "degraded",
    "comment": "warning",
    "needs-attention": "warning",
    "approve": "clean",
    "healthy": "clean",
    "resolved": "done",
    "closed": "done",
    # Emojis (including bare U+26A0 without variation selector)
    "⏳": "running",
    "❓": "clarify",
    "✋": "approval",
    "🔴": "caution",
    "\u26a0\ufe0f": "degraded",
    "\u26a0": "degraded",
    "🟡": "warning",
    "🟢": "clean",
    "✅": "done",
}

ARCHIVABLE_STATES = frozenset({"clean", "done"})
ACTIVE_RUN_STATES = frozenset({"RUN_STATE_RUNNING", "RUN_STATE_CANCELLING"})

TAG_ROOT = "review-panel"
TAG_MANUAL = "review-panel:manual"
TAG_AUTO = "review-panel:auto"

PREFIX_RE = re.compile(r"^(?:\s*(?:⏳|❓|✋|🔴|🟡|🟢|✅|\u26a0\ufe0f?))+\s*")
SINGLE_PREFIX_RE = re.compile(r"(?:⏳|❓|✋|🔴|🟡|🟢|✅|\u26a0\ufe0f?)")
CTRL_RE = re.compile(r"[\x00-\x1f\x7f]+")
VALID_CONV_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
LOOPBACK_HOSTS = frozenset({"localhost", "127.0.0.1", "::1"})

# Mirrored in internal/autoworker/lifecycle.go and internal/autoworker/ls.go.
MAX_SWEEP_PAGES = 50
DEFAULT_TIMEOUT = 10
DEFAULT_RESPONSE_LIMIT_BYTES = 1 << 20
LIST_RESPONSE_LIMIT_BYTES = 16 << 20

_SERVICE_ERRORS = (urllib.error.URLError, http.client.HTTPException, OSError, ValueError)


class _NoRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Refuse HTTP redirects so CSRF tokens are never forwarded elsewhere."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise urllib.error.HTTPError(
            req.full_url,
            code,
            f"refusing redirect ({code}) from ConversationService",
            headers,
            fp,
        )


def normalize_state(raw: str) -> str:
    """Normalize a state name, alias, or emoji into a canonical state name."""
    if not isinstance(raw, str):
        raise ValueError(f"invalid state: {raw!r}")
    token = raw.strip()
    if token in STATE_ALIASES:
        return STATE_ALIASES[token]
    low = token.lower().replace("_", "-")
    if low in STATE_ALIASES:
        return STATE_ALIASES[low]
    raise ValueError(f"invalid state: {raw!r}")


def resolve_precedence(states: Iterable[str]) -> str:
    """Return the single highest-precedence canonical state from states."""
    normalized = [normalize_state(s) for s in states]
    if not normalized:
        raise ValueError("at least one state is required")
    return min(normalized, key=lambda name: _STATE_RANK[name])


def extract_leading_state(title: str) -> Optional[str]:
    """Extract the highest-precedence leading lifecycle prefix state, if any."""
    if not isinstance(title, str):
        return None
    sanitized = CTRL_RE.sub(" ", title)
    match = PREFIX_RE.match(sanitized)
    if not match:
        return None
    emojis = SINGLE_PREFIX_RE.findall(match.group(0))
    if not emojis:
        return None
    return resolve_precedence(emojis)


def resolve_base_title(cur_title: str, summary: str, fallback: str = "") -> str:
    """Return the first non-empty candidate after stripping control chars and leading prefixes."""
    for candidate in (cur_title, summary, fallback):
        if not isinstance(candidate, str):
            continue
        cleaned = PREFIX_RE.sub("", CTRL_RE.sub(" ", candidate)).strip()
        if cleaned:
            return cleaned
    return ""


def normalize_tag_list(raw) -> List[str]:
    """Coerce a JSON tag field to a deduplicated list of non-empty strings."""
    if not isinstance(raw, list):
        return []
    out: List[str] = []
    seen = set()
    for item in raw:
        if not isinstance(item, str):
            continue
        tag = item.strip()
        if not tag or tag in seen:
            continue
        seen.add(tag)
        out.append(tag)
    return out


def resolve_origin(
    metadata_tags: Iterable[str],
    annotation_tags: Iterable[str],
    requested_origin: Optional[str],
) -> str:
    """Resolve effective origin ('manual' or 'auto'); manual protection always wins."""
    all_tags = set(metadata_tags) | set(annotation_tags)
    if TAG_MANUAL in all_tags or requested_origin == "manual":
        return "manual"
    if requested_origin == "auto" or TAG_AUTO in all_tags:
        return "auto"
    return "manual"


def merge_tags(
    metadata_tags: Iterable[str],
    annotation_tags: Iterable[str],
    requested_origin: Optional[str] = None,
) -> Tuple[List[str], str, bool]:
    """Merge review-panel root and origin tags while preserving existing annotation tags."""
    meta = normalize_tag_list(list(metadata_tags))
    ann = normalize_tag_list(list(annotation_tags))
    origin = resolve_origin(meta, ann, requested_origin)
    origin_tag = TAG_AUTO if origin == "auto" else TAG_MANUAL

    present = set(meta) | set(ann)
    merged = list(ann)
    for tag in (TAG_ROOT, origin_tag):
        if tag not in present:
            merged.append(tag)
            present.add(tag)
    return merged, origin, merged != ann


def is_auto_archive_eligible(
    conv: dict,
    effective_state: Optional[str] = None,
    check_run_state: bool = True,
) -> bool:
    """Return True only for unpinned, unstarred, non-manual review-panel:auto clean/done conversations."""
    if not isinstance(conv, dict):
        return False
    annotations = conv.get("annotations") if isinstance(conv.get("annotations"), dict) else {}
    metadata = conv.get("metadata") if isinstance(conv.get("metadata"), dict) else {}
    state_obj = conv.get("state") if isinstance(conv.get("state"), dict) else {}

    if annotations.get("archived") or annotations.get("pinned") or annotations.get("starred"):
        return False

    if check_run_state:
        run_state = state_obj.get("runState")
        if isinstance(run_state, str) and run_state.strip().upper() in ACTIVE_RUN_STATES:
            return False

    meta_tags = set(normalize_tag_list(metadata.get("tags")))
    ann_tags = set(normalize_tag_list(annotations.get("tags")))
    all_tags = meta_tags | ann_tags
    if TAG_AUTO not in all_tags or TAG_MANUAL in all_tags:
        return False

    if effective_state is not None:
        state = normalize_state(effective_state)
    else:
        raw_title = annotations.get("title")
        state = extract_leading_state(raw_title if isinstance(raw_title, str) else "")

    return state in ARCHIVABLE_STATES


def validate_conversation_id(conv_id: str) -> str:
    """Validate a conversation ID against the safe identifier pattern."""
    trimmed = conv_id.strip() if isinstance(conv_id, str) else ""
    if not trimmed or not VALID_CONV_ID_RE.match(trimmed):
        raise ValueError(f"invalid conversation ID: {conv_id!r}")
    return trimmed


def build_base_url(raw_addr: str) -> str:
    """Validate ANTIGRAVITY_LS_ADDRESS and return a normalized loopback base URL."""
    base = raw_addr.strip().rstrip("/") if isinstance(raw_addr, str) else ""
    if not base:
        raise ValueError("empty ANTIGRAVITY_LS_ADDRESS")
    if not base.startswith(("http://", "https://")):
        base = f"http://{base}"
    parsed = urllib.parse.urlparse(base)
    if parsed.scheme not in ("http", "https") or not parsed.netloc:
        raise ValueError(f"invalid ANTIGRAVITY_LS_ADDRESS: {raw_addr!r}")
    if parsed.path or parsed.query or parsed.fragment:
        raise ValueError(
            f"ANTIGRAVITY_LS_ADDRESS must not include path, query, or fragment: {raw_addr!r}"
        )
    host = (parsed.hostname or "").strip().lower()
    if host not in LOOPBACK_HOSTS:
        raise ValueError(f"refusing non-loopback ANTIGRAVITY_LS_ADDRESS host: {parsed.hostname!r}")
    return base


def _build_opener():
    return urllib.request.build_opener(
        urllib.request.ProxyHandler({}),
        _NoRedirectHandler(),
    )


def call_service(
    base_url: str,
    csrf: str,
    method: str,
    payload: dict,
    timeout: int = DEFAULT_TIMEOUT,
    max_bytes: int = DEFAULT_RESPONSE_LIMIT_BYTES,
) -> dict:
    """POST a Connect HTTP+JSON request to ConversationService/<method>."""
    if max_bytes <= 0:
        raise ValueError(f"invalid max_bytes: {max_bytes}")
    headers = {
        "Content-Type": "application/json",
        "Connect-Protocol-Version": "1",
        "x-antigravity-csrf-token": csrf,
    }
    req = urllib.request.Request(
        f"{base_url}/product.v1.ConversationService/{method}",
        data=json.dumps(payload).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    opener = _build_opener()
    with opener.open(req, timeout=timeout) as resp:
        raw = resp.read(max_bytes + 1)
    if len(raw) > max_bytes:
        raise ValueError(
            f"ConversationService/{method} response exceeded max size of {max_bytes} bytes"
        )
    data = json.loads(raw.decode("utf-8")) if raw else {}
    return data if isinstance(data, dict) else {}


def _unwrap_conversation(data: dict) -> dict:
    nested = data.get("conversation")
    return nested if isinstance(nested, dict) else data


def _parse_state_args(raw_states: List[str]) -> Optional[str]:
    tokens: List[str] = []
    for item in raw_states:
        for part in item.split(","):
            if part.strip():
                tokens.append(part.strip())
    if not tokens:
        return None
    return resolve_precedence(tokens)


def _sync_conversation(
    base_url: str,
    csrf: str,
    conv_id: str,
    target_state: str,
    fallback_title: str,
    requested_origin: Optional[str],
    no_auto_archive: bool,
    dry_run: bool,
    result: dict,
) -> bool:
    """Update title prefix, origin tags, and optional immediate auto-archive on conv_id."""
    try:
        data = call_service(base_url, csrf, "GetConversation", {"conversationId": conv_id})
        conv = _unwrap_conversation(data)
        annotations = conv.get("annotations") if isinstance(conv.get("annotations"), dict) else {}
        metadata = conv.get("metadata") if isinstance(conv.get("metadata"), dict) else {}
        state_obj = conv.get("state") if isinstance(conv.get("state"), dict) else {}

        raw_cur = annotations.get("title")
        cur_title = raw_cur if isinstance(raw_cur, str) else ""
        raw_sum = state_obj.get("summary")
        summary = raw_sum if isinstance(raw_sum, str) else ""

        base = resolve_base_title(cur_title, summary, fallback_title)
        emoji = STATE_EMOJI[target_state]
        new_title = f"{emoji} {base}" if base else ""

        meta_tags = normalize_tag_list(metadata.get("tags"))
        ann_tags = normalize_tag_list(annotations.get("tags"))
        merged_tags, origin, tags_changed = merge_tags(meta_tags, ann_tags, requested_origin)

        synthetic_conv = {
            "metadata": metadata,
            "annotations": {**annotations, "tags": merged_tags},
            "state": state_obj,
        }
        # Only auto-archive immediately when a non-empty updated title is available;
        # otherwise keep alignment with internal/autoworker/lifecycle.go.
        should_archive = (
            bool(new_title)
            and (not no_auto_archive)
            and is_auto_archive_eligible(
                synthetic_conv,
                effective_state=target_state,
                check_run_state=False,
            )
        )

        patch: dict = {}
        if new_title and new_title != cur_title:
            patch["title"] = new_title
        if tags_changed:
            patch["tags"] = merged_tags
        if should_archive:
            patch["archived"] = True

        result["conversation_id"] = conv_id
        result["state"] = target_state
        result["prefix"] = emoji
        result["origin"] = origin
        result["annotations"] = patch
        if new_title:
            result["title"] = new_title

        if patch:
            if not dry_run:
                call_service(
                    base_url,
                    csrf,
                    "UpdateConversation",
                    {"conversationId": conv_id, "annotations": patch},
                )
            result["updated"] = True
            result["archived"] = bool(patch.get("archived"))
        return True
    except _SERVICE_ERRORS as exc:
        msg = f"{conv_id}: {exc}"
        result["errors"].append(msg)
        print(f"error: conversation sync failed for {msg}", file=sys.stderr)
        return False


def _run_archive_sweep(
    base_url: str,
    csrf: str,
    project_id: str,
    exclude_id: str,
    dry_run: bool,
    result: dict,
) -> bool:
    """Paginate ListConversations (no server-side tags filter) and archive eligible auto threads."""
    page_token = ""
    seen_tokens = set()
    seen_ids = {exclude_id} if exclude_id else set()
    trimmed_project = project_id.strip()

    for _ in range(MAX_SWEEP_PAGES):
        list_req: dict = {"pageSize": 100, "includeArchived": False}
        if trimmed_project:
            list_req["projectId"] = trimmed_project
        if page_token:
            list_req["pageToken"] = page_token
        try:
            resp = call_service(
                base_url,
                csrf,
                "ListConversations",
                list_req,
                max_bytes=LIST_RESPONSE_LIMIT_BYTES,
            )
        except _SERVICE_ERRORS as exc:
            msg = f"list-conversations: {exc}"
            result["errors"].append(msg)
            print(f"error: archive-sweep ListConversations failed: {exc}", file=sys.stderr)
            return False

        convs = resp.get("conversations")
        if isinstance(convs, list):
            for conv in convs:
                if not isinstance(conv, dict):
                    continue
                raw_id = conv.get("id")
                if not isinstance(raw_id, str):
                    continue
                c_id = raw_id.strip()
                if not c_id or c_id in seen_ids or not VALID_CONV_ID_RE.match(c_id):
                    continue
                seen_ids.add(c_id)
                if not is_auto_archive_eligible(conv, check_run_state=True):
                    continue
                if dry_run:
                    result["swept"].append(c_id)
                    continue
                try:
                    call_service(
                        base_url,
                        csrf,
                        "UpdateConversation",
                        {"conversationId": c_id, "annotations": {"archived": True}},
                    )
                    result["swept"].append(c_id)
                except _SERVICE_ERRORS as exc:
                    msg = f"{c_id}: {exc}"
                    result["errors"].append(msg)
                    print(f"warn: archive-sweep failed for {msg}", file=sys.stderr)

        raw_next = resp.get("nextPageToken")
        next_token = raw_next.strip() if isinstance(raw_next, str) else ""
        if not next_token or next_token in seen_tokens:
            break
        seen_tokens.add(next_token)
        page_token = next_token

    return True


def _build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Manage Antigravity conversation lifecycle prefixes, tags, and auto-archiving."
    )
    parser.add_argument(
        "--state",
        action="append",
        default=[],
        help="Lifecycle state (repeatable or comma-separated; highest precedence wins).",
    )
    parser.add_argument(
        "--fallback-title",
        default="",
        help="Fallback base title when annotations.title and state.summary are empty.",
    )
    parser.add_argument(
        "--origin",
        choices=("manual", "auto"),
        default=None,
        help="Conversation origin tag to apply when not already tagged.",
    )
    parser.add_argument(
        "--no-auto-archive",
        action="store_true",
        help="Update title/tags without immediately archiving even if eligible.",
    )
    parser.add_argument(
        "--archive-sweep",
        action="store_true",
        help="Sweep idle unpinned unstarred review-panel:auto conversations in clean/done state.",
    )
    parser.add_argument(
        "--project-id",
        default="",
        help="Optional projectId filter passed to ListConversations during --archive-sweep.",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Compute intended updates without calling UpdateConversation.",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        dest="json_out",
        help="Emit structured JSON summary to stdout.",
    )
    return parser


def _emit_result(result: dict, as_json: bool) -> None:
    if as_json:
        print(json.dumps(result))


def main(argv: Optional[List[str]] = None) -> int:
    parser = _build_parser()
    args = parser.parse_args(argv)

    if not args.state and not args.archive_sweep:
        parser.error("at least one of --state or --archive-sweep is required")

    target_state: Optional[str] = None
    if args.state:
        try:
            target_state = _parse_state_args(args.state)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2
        if target_state is None:
            print("error: --state requires at least one non-empty state", file=sys.stderr)
            return 2

    raw_conv_id = os.environ.get("ANTIGRAVITY_CONVERSATION_ID", "")
    conv_id = ""
    if raw_conv_id.strip():
        try:
            conv_id = validate_conversation_id(raw_conv_id)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2

    addr = os.environ.get("ANTIGRAVITY_LS_ADDRESS", "").strip()
    csrf = os.environ.get("ANTIGRAVITY_CSRF_TOKEN", "").strip()
    if not (addr and csrf):
        _emit_result({"skipped": True, "reason": "missing LS env vars"}, args.json_out)
        return 0

    try:
        base_url = build_base_url(addr)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    result: dict = {
        "skipped": False,
        "dry_run": bool(args.dry_run),
        "updated": False,
        "archived": False,
        "swept": [],
        "errors": [],
    }

    ok = True
    handled_id = ""
    if target_state is not None:
        if not conv_id:
            if not args.archive_sweep:
                _emit_result({"skipped": True, "reason": "missing conversation ID"}, args.json_out)
                return 0
        else:
            handled_id = conv_id
            sync_ok = _sync_conversation(
                base_url=base_url,
                csrf=csrf,
                conv_id=conv_id,
                target_state=target_state,
                fallback_title=args.fallback_title,
                requested_origin=args.origin,
                no_auto_archive=args.no_auto_archive,
                dry_run=args.dry_run,
                result=result,
            )
            ok = ok and sync_ok

    if args.archive_sweep:
        sweep_ok = _run_archive_sweep(
            base_url=base_url,
            csrf=csrf,
            project_id=args.project_id,
            exclude_id=handled_id,
            dry_run=args.dry_run,
            result=result,
        )
        ok = ok and sweep_ok

    _emit_result(result, args.json_out)
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
