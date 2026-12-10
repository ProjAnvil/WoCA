"""Extract usage metrics from woca stream-json output and normalize patches."""

from __future__ import annotations

import json
from typing import Any


def parse_result_event(text: str) -> dict[str, Any] | None:
    """Return the last ``{"type": "result"}`` line of a stream-json log.

    woca's ``--output-format stream-json`` emits a Claude-Code-compatible
    result envelope as the final stream line. Tolerate non-JSON noise around
    it (version banners, blank lines, tool output bleed-through).
    """
    result: dict[str, Any] | None = None
    for line in text.splitlines():
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        if isinstance(event, dict) and event.get("type") == "result":
            result = event
    return result


def usage_from_result(event: dict[str, Any] | None) -> dict[str, Any]:
    """Pull input/output tokens and cost out of a result envelope."""
    if not event:
        return {"input_tokens": 0, "output_tokens": 0, "cost_usd": 0.0}
    usage = event.get("usage") or {}

    def _int(*keys: str) -> int:
        for key in keys:
            value = usage.get(key)
            if isinstance(value, (int, float)):
                return int(value)
        return 0

    cost = event.get("total_cost_usd")
    return {
        "input_tokens": _int("input_tokens", "prompt_tokens"),
        "output_tokens": _int("output_tokens", "completion_tokens"),
        "cost_usd": float(cost) if isinstance(cost, (int, float)) else 0.0,
    }


def normalize_patch(diff: str) -> str:
    """Normalize a git diff into a stable model_patch string.

    Only the overall trailing newlines are normalized: exactly one trailing
    ``\\n`` (or "" for empty patches). Per-line trailing whitespace is part
    of patch semantics — a source line may legitimately end in whitespace —
    and must never be touched here.
    """
    if not diff or not diff.strip():
        return ""
    return diff.rstrip("\n") + "\n"
