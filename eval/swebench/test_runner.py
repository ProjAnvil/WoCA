import shlex
import unittest

from eval.swebench.runner import (
    build_agent_script,
    build_diff_command,
    build_grade_command,
    resolve_image,
)


class TestResolveImage(unittest.TestCase):
    def test_default_namespace(self):
        self.assertEqual(
            resolve_image("swebench", "x86_64", "sympy__sympy-13974"),
            "swebench/sweb.eval.x86_64.sympy__sympy-13974:latest",
        )

    def test_empty_namespace_means_local_build(self):
        self.assertEqual(
            resolve_image("", "x86_64", "sympy__sympy-13974"),
            "sweb.eval.x86_64.sympy__sympy-13974:latest",
        )


class TestBuildAgentScript(unittest.TestCase):
    def _script(self, **overrides):
        kwargs = dict(
            provider="openai",
            model="gpt-5",
            instruction="Fix the bug in /testbed. `rm -rf` won't run.",
            api_key="sk-secret-123",
            max_turns=50,
        )
        kwargs.update(overrides)
        return build_agent_script(**kwargs)

    def test_woca_flags_present(self):
        script = self._script()
        for flag in (
            "--db none",
            "--permission-mode bypassPermissions",
            "--output-format stream-json",
            "--max-turns 50",
        ):
            self.assertIn(flag, script)

    def test_api_key_not_on_woca_command_line(self):
        script = self._script()
        woca_line = next(line for line in script.splitlines() if line.lstrip().startswith("woca "))
        self.assertNotIn("sk-secret-123", woca_line)
        self.assertIn('--api-key "$WOCA_API_KEY"', script)

    def test_key_and_instruction_survive_shell_quoting(self):
        nasty = "fix `this`; rm -rf / && echo 'done' \"$(cat /etc/passwd)\""
        script = self._script(instruction=nasty)
        # Round-trip the WOCA_INSTRUCTION assignment through a POSIX shell
        # word list to prove the value cannot escape its quoting.
        assignment = next(
            line for line in script.splitlines() if line.startswith("WOCA_INSTRUCTION=")
        )
        words = shlex.split(assignment)
        self.assertEqual(words[0].split("=", 1)[1] if "=" in words[0] else words[1], nasty)

    def test_no_key_when_omitted(self):
        script = self._script(api_key=None)
        self.assertNotIn("--api-key", script)

    def test_base_url_included_when_given(self):
        script = self._script(base_url="http://127.0.0.1:8123/v1")
        self.assertIn("--base-url", script)
        script2 = self._script()
        self.assertNotIn("--base-url", script2)


class TestBuildDiffCommand(unittest.TestCase):
    def test_against_base_commit_with_color_off(self):
        cmd = build_diff_command("abc123def")
        self.assertIn("git add -A", cmd)
        self.assertIn("git -c color.ui=never diff", cmd)
        self.assertIn("abc123def", cmd)

    def test_base_commit_quoted(self):
        cmd = build_diff_command("a; rm -rf /")
        self.assertNotIn("a; rm -rf / ", cmd)


class TestBuildGradeCommand(unittest.TestCase):
    def test_official_entrypoint_and_required_args(self):
        cmd = build_grade_command(
            predictions_path="/tmp/preds.jsonl", run_id="smoke-1", max_workers=4
        )
        self.assertIn("swebench.harness.run_evaluation", cmd)
        self.assertIn("--run_id", cmd)
        self.assertIn("smoke-1", cmd)
        self.assertIn("--dataset_name", cmd)
        self.assertIn("princeton-nlp/SWE-bench_Verified", cmd)
        self.assertIn("--predictions_path", cmd)
        self.assertIn("/tmp/preds.jsonl", cmd)

    def test_local_images_adds_empty_namespace(self):
        cmd = build_grade_command(
            predictions_path="/tmp/p", run_id="r", max_workers=1, local_images=True
        )
        i = cmd.index("--namespace")
        self.assertEqual(cmd[i + 1], "")

    def test_default_has_no_namespace(self):
        cmd = build_grade_command(predictions_path="/tmp/p", run_id="r")
        self.assertNotIn("--namespace", cmd)


if __name__ == "__main__":
    unittest.main()
