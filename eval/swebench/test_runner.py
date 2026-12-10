import shlex
import os
import tempfile
import unittest
from pathlib import Path

from eval.swebench import runner
from eval.swebench.runner import (
    build_agent_script,
    build_diff_command,
    build_grade_command,
    build_pull_command,
    instance_image,
    platform_for_image,
)


class TestBuildPullCommand(unittest.TestCase):
    def test_platform_included(self):
        # arm64 hosts MUST request the amd64 manifest explicitly — the
        # default pull 404s ("no matching manifest for linux/arm64") and
        # the official harness reports it as "image not found".
        self.assertEqual(
            build_pull_command("img:latest", "linux/amd64"),
            ["pull", "-q", "--platform", "linux/amd64", "img:latest"],
        )

    def test_no_platform(self):
        self.assertEqual(
            build_pull_command("img:latest", None),
            ["pull", "-q", "img:latest"],
        )


class TestInstanceImage(unittest.TestCase):
    def test_uses_dataset_image_field_verbatim(self):
        # Real value from SWE-bench/SWE-bench_Verified row 0 — note the
        # version segment, which the old naming convention cannot derive.
        image = "swebench/sweb.eval.x86_64.astropy_1776_astropy-12907:latest"
        meta = {"instance_id": "astropy__astropy-12907", "image": image}
        self.assertEqual(instance_image(meta), image)

    def test_missing_image_field_raises_with_prepare_hint(self):
        with self.assertRaises(ValueError) as ctx:
            instance_image({"instance_id": "astropy__astropy-12907"})
        self.assertIn("prepare", str(ctx.exception))


class TestPlatformForImage(unittest.TestCase):
    def test_x86_64(self):
        self.assertEqual(
            platform_for_image("swebench/sweb.eval.x86_64.astropy_1776_astropy-12907:latest"),
            "linux/amd64",
        )

    def test_arm64_variants(self):
        self.assertEqual(platform_for_image("swebench/sweb.eval.arm64.x-1:latest"), "linux/arm64")
        self.assertEqual(platform_for_image("swebench/sweb.eval.aarch64.x-1:latest"), "linux/arm64")

    def test_unknown_returns_none(self):
        self.assertIsNone(platform_for_image("some/other-image:latest"))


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
        # swebench 5.x requires the enriched SWE-bench org dataset (the
        # princeton-nlp original lacks the image/eval_script columns).
        self.assertIn("SWE-bench/SWE-bench_Verified", cmd)
        self.assertIn("--predictions_path", cmd)
        self.assertIn("/tmp/preds.jsonl", cmd)

    def test_never_passes_namespace_or_arch(self):
        # swebench 5.x has no such CLI flags; image names come from the
        # dataset. Passing them would crash with "unrecognized arguments".
        for cmd in (
            build_grade_command(predictions_path="/tmp/p", run_id="r"),
            build_grade_command(predictions_path="/tmp/p", run_id="r", max_workers=1),
            build_grade_command(predictions_path=None, run_id="r", gold=True, instance_ids=["a__a-1"]),
        ):
            self.assertNotIn("--namespace", cmd)
            self.assertNotIn("--arch", cmd)

    def test_gold_mode_uses_gold_and_instance_ids(self):
        cmd = build_grade_command(
            predictions_path=None, run_id="warm", gold=True, instance_ids=["a__a-1", "b__b-2"]
        )
        i = cmd.index("--predictions_path")
        self.assertEqual(cmd[i + 1], "gold")
        j = cmd.index("--instance_ids")
        # nargs="+" — each id is its own argv element, not one comma string
        self.assertEqual(cmd[j + 1], "a__a-1")
        self.assertEqual(cmd[j + 2], "b__b-2")

    def test_normal_mode_has_no_instance_ids(self):
        cmd = build_grade_command(predictions_path="/tmp/p", run_id="r")
        self.assertNotIn("--instance_ids", cmd)


if __name__ == "__main__":
    unittest.main()


class LoadEnvFileTest(unittest.TestCase):
    """The .env trigger loader: dotenv never overrides the real env."""

    def _write(self, path, body):
        path.write_text(body, encoding="utf-8")

    def test_missing_file_is_noop(self):
        self.assertEqual(runner.load_env_file(Path("/nonexistent/.env")), {})

    def test_applies_unset_keys_and_skips_comments(self):
        with tempfile.TemporaryDirectory() as td:
            f = Path(td) / ".env"
            self._write(f, "# comment\n\nPROBE_A=1\nexport PROBE_B='2'\nBAD LINE\nPROBE_C=\"3\"\n")
            applied = runner.load_env_file(f)
        self.assertEqual(applied, {"PROBE_A": "1", "PROBE_B": "2", "PROBE_C": "3"})

    def test_environment_wins_over_file(self):
        os.environ["PROVE_REAL"] = "real"
        try:
            with tempfile.TemporaryDirectory() as td:
                f = Path(td) / ".env"
                self._write(f, "PROVE_REAL=file\nPROVE_NEW=file\n")
                applied = runner.load_env_file(f)
            self.assertNotIn("PROVE_REAL", applied)
            self.assertEqual(os.environ["PROVE_REAL"], "real")
            self.assertEqual(applied, {"PROVE_NEW": "file"})
        finally:
            del os.environ["PROVE_REAL"]
            os.environ.pop("PROVE_NEW", None)

    def test_live_without_env_file_instructs(self):
        # Isolated from any real eval/swebench/.env (a filled trigger file
        # must never turn a unit test into a live run).
        real = runner.ENV_FILE
        runner.ENV_FILE = Path("/nonexistent/.env")
        try:
            rc = runner.main(["live"])
        finally:
            runner.ENV_FILE = real
        self.assertEqual(rc, 2)


