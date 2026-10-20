"""Instruction template for SWE-bench generation runs."""

from __future__ import annotations

_TEMPLATE = """\
You are fixing a real issue in the repository checked out at /testbed.

Issue:

{problem_statement}

Rules:
- Work only inside /testbed.
- Run targeted tests to verify your change when useful; do not run the full test suite.
- Do not create git commits; leave your changes in the working tree.
- When you are done, reply with a short summary of the change.
"""


def build_instruction(problem_statement: str) -> str:
    if not problem_statement or not problem_statement.strip():
        raise ValueError("problem_statement must be non-empty")
    return _TEMPLATE.format(problem_statement=problem_statement.strip())
