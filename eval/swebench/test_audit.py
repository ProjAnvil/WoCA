import json
import urllib.request
import unittest

from eval.swebench.audit import (
    RecordingServer,
    _nonstream_response_body,
    _sse_chunks,
    extract_prompt_parts,
    token_report,
)


class TestExtractPromptParts(unittest.TestCase):
    def test_system_and_tools(self):
        body = {
            "model": "m",
            "messages": [
                {"role": "system", "content": "You are woca."},
                {"role": "user", "content": "hi"},
            ],
            "tools": [{"type": "function", "function": {"name": "bash"}}],
        }
        system, tools = extract_prompt_parts(body)
        self.assertEqual(system, "You are woca.")
        self.assertEqual(len(tools), 1)

    def test_missing_system_and_tools(self):
        system, tools = extract_prompt_parts({"messages": [{"role": "user", "content": "hi"}]})
        self.assertEqual(system, "")
        self.assertEqual(tools, [])

    def test_content_block_list_form(self):
        body = {
            "messages": [
                {"role": "system", "content": [{"type": "text", "text": "a"}, {"type": "text", "text": "b"}]}
            ]
        }
        system, _ = extract_prompt_parts(body)
        self.assertEqual(system, "ab")


class _FakeTokenizer:
    def __init__(self, scale=1):
        self.scale = scale

    def encode(self, text):
        return [0] * max(1, len(text) // self.scale)


class TestTokenReport(unittest.TestCase):
    def test_counts_with_tokenizer(self):
        report = token_report("abcd", [{"x": 1}], tokenizer=_FakeTokenizer())
        self.assertEqual(report["system_tokens"], 4)
        self.assertGreater(report["tools_tokens"], 0)
        self.assertEqual(report["total_tokens"], report["system_tokens"] + report["tools_tokens"])

    def test_without_tokenizer_reports_bytes_with_note(self):
        report = token_report("abcd", [], tokenizer=None)
        self.assertIsNone(report["system_tokens"])
        self.assertEqual(report["system_bytes"], 4)
        self.assertTrue(report["note"])


class TestResponses(unittest.TestCase):
    def test_nonstream_body_shape(self):
        body = _nonstream_response_body("audit-mock")
        self.assertEqual(body["choices"][0]["finish_reason"], "stop")
        self.assertEqual(body["choices"][0]["message"]["content"], "OK")
        self.assertIn("usage", body)

    def test_sse_ends_with_done(self):
        payload = _sse_chunks("audit-mock")
        self.assertTrue(payload.endswith(b"data: [DONE]\n\n"))
        self.assertIn(b'"content": "OK"', payload)


class TestRecordingServer(unittest.TestCase):
    def test_records_chat_completion_request(self):
        server = RecordingServer(model_name="audit-mock")
        base = server.start()
        try:
            req = urllib.request.Request(
                base + "/chat/completions",
                data=json.dumps({"model": "audit-mock", "messages": []}).encode(),
                headers={"Content-Type": "application/json"},
                method="POST",
            )
            with urllib.request.urlopen(req, timeout=5) as resp:
                body = json.loads(resp.read())
                self.assertEqual(body["choices"][0]["message"]["content"], "OK")
            captured = server.first_chat_request()
            self.assertIsNotNone(captured)
            self.assertEqual(captured["body"]["model"], "audit-mock")
        finally:
            server.stop()


if __name__ == "__main__":
    unittest.main()
