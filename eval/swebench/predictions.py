"""predictions.jsonl writer for the official SWE-bench evaluation harness.

The harness expects one JSON object per line with exactly three fields:
instance_id, model_name_or_path, model_patch. Empty patches are legal and
are counted as 'empty_patch' (unresolved) — we write them honestly instead
of dropping failed instances.
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from pathlib import Path


@dataclass
class PredictionEntry:
    instance_id: str
    model_name_or_path: str
    model_patch: str

    def validate(self) -> None:
        if not self.instance_id or not self.instance_id.strip():
            raise ValueError("instance_id must be non-empty")
        if not self.model_name_or_path or not self.model_name_or_path.strip():
            raise ValueError("model_name_or_path must be non-empty")
        if not isinstance(self.model_patch, str):
            raise ValueError("model_patch must be a string")

    def to_json_line(self) -> str:
        self.validate()
        return json.dumps(
            {
                "instance_id": self.instance_id,
                "model_name_or_path": self.model_name_or_path,
                "model_patch": self.model_patch,
            },
            ensure_ascii=False,
        )


def write_predictions(path: str | Path, entries: list[PredictionEntry]) -> Path:
    out = Path(path)
    out.parent.mkdir(parents=True, exist_ok=True)
    with out.open("w", encoding="utf-8") as fh:
        for entry in entries:
            fh.write(entry.to_json_line() + "\n")
    return out
