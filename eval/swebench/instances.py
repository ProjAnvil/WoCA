"""Pinned SWE-bench Verified instance list.

See instances.txt for the selection rule. Pinning keeps runs comparable
across time: the dataset itself is frozen, and the subset choice is explicit.
"""

from __future__ import annotations

from pathlib import Path

DEFAULT_INSTANCES_FILE = Path(__file__).with_name("instances.txt")


def load_instances(path: str | Path | None = None) -> list[str]:
    """Load instance ids, skipping blank lines and '#' comments."""
    file = Path(path) if path is not None else DEFAULT_INSTANCES_FILE
    ids: list[str] = []
    for line in file.read_text(encoding="utf-8").splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        ids.append(stripped)
    return ids
