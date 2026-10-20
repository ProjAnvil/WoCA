"""Token-efficiency audit for woca (stage 2 of the SWE-bench effort).

Runs woca once against a local mock OpenAI-compatible server, records the
first /chat/completions request, and reports the token counts of the system
prompt and the tool schemas — the same first-request / system+tools / sum
methodology public harness benchmarks use (o200k_base tokenization), so the
numbers are comparable across harnesses.

No real API quota is consumed: the mock answers with a one-word reply.

Usage:

    python -m eval.swebench.audit --binary build/woca-linux-amd64

Outputs land in eval/results/swebench/audit/:
- first_request.json  (the captured request body)
- token_report.json   (system / tools / total tokens)
- woca-output.txt     (woca's stream-json stdout + stderr)
"""

from __future__ import annotations

import argparse
import json
import shlex
import subprocess
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any


# ---------------------------------------------------------------------------
# Pure helpers (unit-tested)
# ---------------------------------------------------------------------------


def extract_prompt_parts(request_body: dict[str, Any]) -> tuple[str, list[Any]]:
    """Return (system message text, tools array) from an OpenAI request body.

    Missing pieces come back as ("", []). System message content may be a
    plain string or an OpenAI content-block list.
    """
    system = ""
    for message in request_body.get("messages") or []:
        if not isinstance(message, dict) or message.get("role") != "system":
            continue
        content = message.get("content")
        if isinstance(content, str):
            system = content
        elif isinstance(content, list):
            system = "".join(
                part.get("text", "") for part in content if isinstance(part, dict)
            )
    tools = request_body.get("tools") or []
    return system, tools


def token_report(
    system: str, tools: list[Any], tokenizer: Any = None
) -> dict[str, Any]:
    """Count tokens for the system prompt and the compact tool-schema JSON.

    With tokenizer=None (tiktoken missing or offline), fall back to byte
    counts and say so — byte counts are NOT comparable to token counts.
    """
    tools_json = (
        json.dumps(tools, separators=(",", ":"), ensure_ascii=False) if tools else ""
    )
    if tokenizer is None:
        return {
            "system_tokens": None,
            "tools_tokens": None,
            "total_tokens": None,
            "system_bytes": len(system.encode("utf-8")),
            "tools_bytes": len(tools_json.encode("utf-8")),
            "note": (
                "tiktoken unavailable (install it, or allow network for the one-time "
                "BPE download); byte counts shown instead and NOT comparable to "
                "o200k_base token counts"
            ),
        }
    system_tokens = len(tokenizer.encode(system))
    tools_tokens = len(tokenizer.encode(tools_json))
    return {
        "system_tokens": system_tokens,
        "tools_tokens": tools_tokens,
        "total_tokens": system_tokens + tools_tokens,
        "tokenizer": "o200k_base",
    }


def _nonstream_response_body(model: str) -> dict[str, Any]:
    return {
        "id": "chatcmpl-audit",
        "object": "chat.completion",
        "created": 0,
        "model": model,
        "choices": [
            {
                "index": 0,
                "message": {"role": "assistant", "content": "OK"},
                "finish_reason": "stop",
            }
        ],
        "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
    }


def _sse_chunks(model: str) -> bytes:
    def chunk(delta: dict[str, Any], finish: str | None) -> str:
        return json.dumps(
            {
                "id": "chatcmpl-audit",
                "object": "chat.completion.chunk",
                "created": 0,
                "model": model,
                "choices": [{"index": 0, "delta": delta, "finish_reason": finish}],
            }
        )

    parts = [
        chunk({"role": "assistant", "content": ""}, None),
        chunk({"content": "OK"}, None),
        chunk({}, "stop"),
        json.dumps(
            {
                "id": "chatcmpl-audit",
                "object": "chat.completion.chunk",
                "created": 0,
                "model": model,
                "choices": [],
                "usage": {
                    "prompt_tokens": 1,
                    "completion_tokens": 1,
                    "total_tokens": 2,
                },
            }
        ),
        "[DONE]",
    ]
    return ("\n\n".join(f"data: {part}" for part in parts) + "\n\n").encode("utf-8")


# ---------------------------------------------------------------------------
# Recording server
# ---------------------------------------------------------------------------


class _Handler(BaseHTTPRequestHandler):
    server_version = "WocaAuditMock/1"

    def log_message(self, *args: Any) -> None:  # silence request logging
        pass

    def _respond(self, status: int, body: bytes, content_type: str = "application/json") -> None:
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:  # noqa: N802 (http.server naming)
        if self.path.rstrip("/").endswith("/models"):
            body = json.dumps(
                {"object": "list", "data": [{"id": self.server.model_name}]}
            ).encode("utf-8")
            self._respond(200, body)
        else:
            self._respond(404, b'{"error": {"message": "not found"}}')

    def do_POST(self) -> None:  # noqa: N802 (http.server naming)
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length)
        try:
            body = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            body = {}
        self.server.requests.append({"path": self.path, "body": body})
        model = body.get("model") or self.server.model_name
        if body.get("stream"):
            self._respond(200, _sse_chunks(model), content_type="text/event-stream")
        else:
            payload = json.dumps(_nonstream_response_body(model)).encode("utf-8")
            self._respond(200, payload)


class RecordingServer:
    """Local OpenAI-compatible server that records every request it sees."""

    def __init__(self, model_name: str = "audit-mock"):
        self._httpd = ThreadingHTTPServer(("127.0.0.1", 0), _Handler)
        self._httpd.model_name = model_name  # type: ignore[attr-defined]
        self._httpd.requests = []  # type: ignore[attr-defined]
        self._thread = threading.Thread(target=self._httpd.serve_forever, daemon=True)

    def start(self) -> str:
        """Start serving; return the base URL (includes /v1)."""
        self._thread.start()
        host, port = self._httpd.server_address[:2]
        return f"http://{host}:{port}/v1"

    def first_chat_request(self) -> dict[str, Any] | None:
        for record in self._httpd.requests:  # type: ignore[attr-defined]
            if record["path"].rstrip("/").endswith("/chat/completions"):
                return record
        return None

    def stop(self) -> None:
        self._httpd.shutdown()
        self._httpd.server_close()


def _load_tokenizer() -> Any | None:
    try:
        import tiktoken

        return tiktoken.get_encoding("o200k_base")
    except Exception:
        return None


# ---------------------------------------------------------------------------
# CLI
# ---------------------------------------------------------------------------


def audit_main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="python -m eval.swebench.audit",
        description="measure woca's first-request system prompt + tool schema tokens",
    )
    parser.add_argument("--binary", default="woca", help="path to a woca binary")
    parser.add_argument("--model", default="audit-mock")
    parser.add_argument("--out-dir", default="eval/results/swebench/audit")
    parser.add_argument("--timeout", type=int, default=120)
    args = parser.parse_args(argv)

    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    server = RecordingServer(model_name=args.model)
    base_url = server.start()
    print(f"mock OpenAI endpoint: {base_url}")

    cmd = [
        args.binary,
        "-p",
        "Reply with exactly: OK",
        "--provider",
        "openai",
        "--model",
        args.model,
        "--base-url",
        base_url,
        "--api-key",
        "dummy",
        "--db",
        "none",
        "--output-format",
        "stream-json",
        "--permission-mode",
        "bypassPermissions",
        "--max-turns",
        "1",
    ]
    print("Running:", shlex.join(cmd))
    try:
        proc = subprocess.run(
            cmd, capture_output=True, text=True, timeout=args.timeout
        )
    except subprocess.TimeoutExpired:
        server.stop()
        print("ERROR: woca did not exit within the timeout.", file=sys.stderr)
        return 1

    (out_dir / "woca-output.txt").write_text(
        proc.stdout + "\n--- stderr ---\n" + proc.stderr, encoding="utf-8"
    )

    request = server.first_chat_request()
    server.stop()

    if request is None:
        print(
            "ERROR: no /chat/completions request captured. "
            f"woca exit={proc.returncode}; see {out_dir / 'woca-output.txt'}",
            file=sys.stderr,
        )
        return 1

    (out_dir / "first_request.json").write_text(
        json.dumps(request["body"], indent=2, ensure_ascii=False), encoding="utf-8"
    )
    system, tools = extract_prompt_parts(request["body"])
    report = token_report(system, tools, tokenizer=_load_tokenizer())
    report["n_tools"] = len(tools)
    (out_dir / "token_report.json").write_text(
        json.dumps(report, indent=2, ensure_ascii=False), encoding="utf-8"
    )
    print(json.dumps(report, indent=2, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    sys.exit(audit_main())
