import json
import tempfile
import unittest
from pathlib import Path

from eval.swebench.predictions import PredictionEntry, write_predictions


class TestPredictionEntry(unittest.TestCase):
    def test_exactly_three_keys(self):
        entry = PredictionEntry("sympy__sympy-13974", "woca", "diff --git a/x b/x\n")
        obj = json.loads(entry.to_json_line())
        self.assertEqual(set(obj.keys()), {"instance_id", "model_name_or_path", "model_patch"})
        self.assertEqual(obj["instance_id"], "sympy__sympy-13974")

    def test_empty_patch_is_allowed(self):
        PredictionEntry("sympy__sympy-13974", "woca", "").validate()

    def test_blank_instance_id_rejected(self):
        with self.assertRaises(ValueError):
            PredictionEntry("", "woca", "x").validate()

    def test_blank_label_rejected(self):
        with self.assertRaises(ValueError):
            PredictionEntry("sympy__sympy-13974", "", "x").validate()


class TestWritePredictions(unittest.TestCase):
    def test_roundtrip(self):
        entries = [
            PredictionEntry("a__a-1", "woca", "diff a\n"),
            PredictionEntry("b__b-2", "woca", ""),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "predictions.jsonl"
            write_predictions(path, entries)
            lines = path.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(lines), 2)
            first = json.loads(lines[0])
            self.assertEqual(first, {"instance_id": "a__a-1", "model_name_or_path": "woca", "model_patch": "diff a\n"})

    def test_creates_parent_dirs(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "nested" / "dir" / "predictions.jsonl"
            write_predictions(path, [PredictionEntry("a__a-1", "woca", "")])
            self.assertTrue(path.is_file())


if __name__ == "__main__":
    unittest.main()
