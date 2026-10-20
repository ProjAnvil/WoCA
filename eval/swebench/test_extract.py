import unittest

from eval.swebench.extract import normalize_patch, parse_result_event, usage_from_result


class TestParseResultEvent(unittest.TestCase):
    def test_finds_last_result_event(self):
        text = (
            '{"type":"system","subtype":"init"}\n'
            '{"type":"assistant","message":{}}\n'
            '{"type":"result","usage":{"input_tokens":10},"total_cost_usd":0.1}\n'
            '{"type":"result","usage":{"input_tokens":20},"total_cost_usd":0.2}\n'
        )
        event = parse_result_event(text)
        self.assertEqual(event["usage"]["input_tokens"], 20)

    def test_tolerates_non_json_lines(self):
        text = (
            "woca v1.2.3\n"
            "\n"
            "not json at all\n"
            '{"type":"result","usage":{"input_tokens":5},"total_cost_usd":0.01}\n'
        )
        event = parse_result_event(text)
        self.assertIsNotNone(event)

    def test_returns_none_without_event(self):
        self.assertIsNone(parse_result_event('{"type":"system"}\nnothing else\n'))

    def test_returns_none_on_empty(self):
        self.assertIsNone(parse_result_event(""))


class TestUsageFromResult(unittest.TestCase):
    def test_extracts_usage_and_cost(self):
        event = {
            "type": "result",
            "usage": {"input_tokens": 100, "output_tokens": 7},
            "total_cost_usd": 0.0042,
        }
        usage = usage_from_result(event)
        self.assertEqual(usage["input_tokens"], 100)
        self.assertEqual(usage["output_tokens"], 7)
        self.assertEqual(usage["cost_usd"], 0.0042)

    def test_prompt_tokens_fallback(self):
        event = {"type": "result", "usage": {"prompt_tokens": 11, "completion_tokens": 3}}
        usage = usage_from_result(event)
        self.assertEqual(usage["input_tokens"], 11)
        self.assertEqual(usage["output_tokens"], 3)
        self.assertEqual(usage["cost_usd"], 0.0)

    def test_missing_usage(self):
        usage = usage_from_result({"type": "result"})
        self.assertEqual(usage["input_tokens"], 0)
        self.assertEqual(usage["cost_usd"], 0.0)


class TestNormalizePatch(unittest.TestCase):
    def test_empty_patch(self):
        self.assertEqual(normalize_patch(""), "")
        self.assertEqual(normalize_patch("   \n\n  \n"), "")

    def test_exactly_one_trailing_newline(self):
        self.assertEqual(normalize_patch("diff --git a/x b/x\n+\n"), "diff --git a/x b/x\n+\n")
        self.assertEqual(normalize_patch("diff --git a/x b/x\n+\n\n\n"), "diff --git a/x b/x\n+\n")

    def test_no_trailing_newline_gets_one(self):
        self.assertEqual(normalize_patch("diff --git a/x b/x\n+hello"), "diff --git a/x b/x\n+hello\n")

    def test_preserves_line_content_verbatim(self):
        # Trailing whitespace inside patch lines changes patch semantics
        # (a source line may legitimately end in whitespace). It must not
        # be touched.
        patch = "diff --git a/x b/x\n+trailing space \n"
        self.assertEqual(normalize_patch(patch), patch)


if __name__ == "__main__":
    unittest.main()
