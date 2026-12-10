import re
import tempfile
import unittest
from pathlib import Path

from eval.swebench.instances import load_instances

PINNED = Path(__file__).with_name("instances.txt")


class TestPinnedInstances(unittest.TestCase):
    def test_exactly_ten(self):
        self.assertEqual(len(load_instances(PINNED)), 10)

    def test_id_format(self):
        pattern = re.compile(r"^[A-Za-z0-9_.\-]+__[A-Za-z0-9_.\-]+-\d+$")
        for iid in load_instances(PINNED):
            self.assertRegex(iid, pattern, msg=f"bad instance id: {iid}")

    def test_unique(self):
        ids = load_instances(PINNED)
        self.assertEqual(len(ids), len(set(ids)))

    def test_repo_diversity(self):
        repos = {iid.split("__", 1)[0] for iid in load_instances(PINNED)}
        self.assertGreaterEqual(len(repos), 6, msg=f"only {len(repos)} repos: {repos}")


class TestLoadInstances(unittest.TestCase):
    def test_skips_comments_and_blank_lines(self):
        with tempfile.NamedTemporaryFile("w", suffix=".txt", delete=False) as fh:
            fh.write("# comment\n\n  \nsympy__sympy-13974\n# another\ndjango__django-14122\n")
            path = fh.name
        try:
            self.assertEqual(load_instances(path), ["sympy__sympy-13974", "django__django-14122"])
        finally:
            Path(path).unlink()

    def test_strips_whitespace(self):
        with tempfile.NamedTemporaryFile("w", suffix=".txt", delete=False) as fh:
            fh.write("  sympy__sympy-13974  \n")
            path = fh.name
        try:
            self.assertEqual(load_instances(path), ["sympy__sympy-13974"])
        finally:
            Path(path).unlink()


if __name__ == "__main__":
    unittest.main()
