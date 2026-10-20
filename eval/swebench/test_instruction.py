import unittest

from eval.swebench.instruction import build_instruction


class TestBuildInstruction(unittest.TestCase):
    def test_deterministic(self):
        a = build_instruction("QuerySet.exists() returns wrong result.")
        b = build_instruction("QuerySet.exists() returns wrong result.")
        self.assertEqual(a, b)

    def test_contains_problem_statement_verbatim(self):
        ps = "Fix the `repr` of `Float` when `evaluate=False`."
        out = build_instruction(ps)
        self.assertIn(ps, out)

    def test_mentions_testbed(self):
        self.assertIn("/testbed", build_instruction("anything"))

    def test_forbids_commits(self):
        self.assertIn("Do not create git commits", build_instruction("anything"))

    def test_rejects_empty_statement(self):
        with self.assertRaises(ValueError):
            build_instruction("   \n ")


if __name__ == "__main__":
    unittest.main()
