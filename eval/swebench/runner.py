"""SWE-bench Verified runner for woca: prepare / generate / grade.

Three subcommands (full runbook in eval/swebench/README.md):

    python -m eval.swebench.runner prepare
    python -m eval.swebench.runner generate --run-id smoke-1 \
        --binary build/woca-linux-amd64 --provider openai --model gpt-5
    python -m eval.swebench.runner grade --run-id smoke-1

generate runs one official SWE-bench eval container per pinned instance,
drives the statically linked woca binary headless inside it, and extracts a
model_patch from the working tree (git diff against base_commit). Scoring is
delegated verbatim to the official swebench.harness.run_evaluation.

Design notes (docs/superpowers/specs/2026-10-20-swebench-runner-design.md):
- the agent script (instruction + API key embedded with shell-safe quoting)
  reaches the container via stdin (`docker exec -i ... sh -s`), so neither
  appears in any argv or logged command line;
- instances run sequentially, one container at a time;
- timeouts and failures produce honest empty patches (counted as empty_patch
  by the official harness), never silent retries.
"""

from __future__ import annotations

import argparse
import json
import os
import platform
import re
import shlex
import subprocess
import sys
import time
from pathlib import Path
from typing import Any

from eval.swebench.extract import normalize_patch, parse_result_event, usage_from_result
from eval.swebench.instruction import build_instruction
from eval.swebench.instances import DEFAULT_INSTANCES_FILE, load_instances
from eval.swebench.predictions import PredictionEntry, write_predictions

DATASET_NAME = "princeton-nlp/SWE-bench_Verified"
DEFAULT_NAMESPACE = "swebench"
DEFAULT_ARCH = "x86_64"
DEFAULT_DATA_DIR = "eval/results/swebench"

_ARCH_PLATFORM = {
    "x86_64": "linux/amd64",
    "arm64": "linux/arm64",
}

# provider -> conventional API key env var (same mapping as eval/woca_agent.py)
_KEY_ENV = {
    "openai": "OPENAI_API_KEY",
    "anthropic": "ANTHROPIC_API_KEY",
    "deepseek": "DEEPSEEK_API_KEY",
    "glm": "ZAI_API_KEY",
}


# ---------------------------------------------------------------------------
# Pure command builders (unit-tested; no docker involved)
# ---------------------------------------------------------------------------


def resolve_image(namespace: str, arch: str, instance_id: str) -> str:
    """Official eval image name; empty namespace means locally built images."""
    image = f"sweb.eval.{arch}.{instance_id}"
    if namespace:
        image = f"{namespace}/{image}"
    return f"{image}:latest"


def build_agent_script(
    *,
    provider: str,
    model: str,
    instruction: str,
    api_key: str | None = None,
    base_url: str | None = None,
    max_turns: int = 50,
) -> str:
    """Container-side shell script that runs woca headless.

    The instruction and API key live in script-local (never exported) shell
    variables, embedded via shlex.quote, so they reach the woca process only
    through CLI flags and appear in no argv. The script itself travels over
    stdin, not the command line.
    """
    lines = [f"WOCA_INSTRUCTION={shlex.quote(instruction)}"]
    if api_key:
        lines.append(f"WOCA_API_KEY={shlex.quote(api_key)}")

    parts = [
        "woca",
        '-p "$WOCA_INSTRUCTION"',
        f"--provider {shlex.quote(provider)}",
        f"--model {shlex.quote(model)}",
    ]
    if base_url:
        parts.append(f"--base-url {shlex.quote(base_url)}")
    if api_key:
        parts.append('--api-key "$WOCA_API_KEY"')
    parts += [
        "--output-format stream-json",
        "--db none",
        "--permission-mode bypassPermissions",
        f"--max-turns {int(max_turns)}",
    ]
    lines.append(" ".join(parts))
    return "\n".join(lines) + "\n"


def build_diff_command(base_commit: str) -> str:
    """Collect the full working-tree change set against base_commit.

    ``git add -A`` first so untracked new files are included; the diff base
    is the pinned base_commit (not HEAD), so an agent that (against the
    instructions) committed still gets its changes captured.
    """
    base = shlex.quote(base_commit)
    return f"git add -A && git -c color.ui=never diff {base}"


def build_grade_command(
    *,
    predictions_path: str | Path,
    run_id: str,
    max_workers: int = 4,
    local_images: bool = False,
) -> list[str]:
    """Command line for the official swebench evaluation harness.

    The entrypoint module is ``swebench.harness.run_evaluation`` (NOT
    ``swebench.run_evaluation``) and ``--run_id`` is required by argparse.
    ``--namespace ''`` makes the harness build images locally instead of
    pulling the default x86 Docker Hub namespace (needed on ARM hosts).
    """
    cmd = [
        sys.executable,
        "-m",
        "swebench.harness.run_evaluation",
        "--dataset_name",
        DATASET_NAME,
        "--predictions_path",
        str(predictions_path),
        "--run_id",
        run_id,
        "--max_workers",
        str(int(max_workers)),
    ]
    if local_images:
        cmd += ["--namespace", ""]
    return cmd


# ---------------------------------------------------------------------------
# Docker plumbing (integration path; requires docker + images + API key)
# ---------------------------------------------------------------------------


def _sanitize_name(name: str) -> str:
    return re.sub(r"[^a-zA-Z0-9_.-]", "-", name)


def _docker(args: list[str], check: bool = True, **kwargs: Any) -> subprocess.CompletedProcess:
    return subprocess.run(["docker", *args], check=check, **kwargs)


def _wait_running(container: str, attempts: int = 30) -> None:
    for _ in range(attempts):
        proc = subprocess.run(
            ["docker", "inspect", "-f", "{{.State.Running}}", container],
            capture_output=True,
            text=True,
        )
        if proc.returncode == 0 and proc.stdout.strip() == "true":
            return
        time.sleep(1)
    raise RuntimeError(f"container {container} did not reach running state")


def load_instance_meta(data_dir: str | Path) -> dict[str, dict[str, Any]]:
    """Load instances.jsonl written by the prepare subcommand."""
    path = Path(data_dir) / "instances.jsonl"
    if not path.is_file():
        return {}
    meta: dict[str, dict[str, Any]] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line:
            continue
        row = json.loads(line)
        meta[row["instance_id"]] = row
    return meta


def _generate_one(
    iid: str,
    meta: dict[str, Any],
    *,
    run_id: str,
    binary: Path,
    provider: str,
    model: str,
    base_url: str | None,
    api_key: str | None,
    label: str,
    max_turns: int,
    timeout: int,
    arch: str,
    namespace: str,
    network: str,
    logs_dir: Path,
) -> tuple[PredictionEntry, dict[str, Any]]:
    image = resolve_image(namespace, arch, iid)
    container = _sanitize_name(f"woca-swe-{iid}-{run_id}")
    status = "ok"
    stdout_text = ""
    t0 = time.monotonic()
    try:
        _docker(["pull", "-q", image])
        run_cmd = ["run", "-d", "--name", container]
        platform_tag = _ARCH_PLATFORM.get(arch)
        if platform_tag:
            run_cmd += ["--platform", platform_tag]
        if network == "none":
            run_cmd += ["--network", "none"]
        run_cmd += ["-w", "/testbed", image, "sleep", "infinity"]
        _docker(run_cmd)
        _wait_running(container)
        _docker(["cp", str(binary), f"{container}:/usr/local/bin/woca"])
        _docker(["exec", container, "chmod", "755", "/usr/local/bin/woca"])

        script = build_agent_script(
            provider=provider,
            model=model,
            instruction=build_instruction(meta["problem_statement"]),
            api_key=api_key,
            base_url=base_url,
            max_turns=max_turns,
        )
        try:
            proc = subprocess.run(
                ["docker", "exec", "-i", "-w", "/testbed", container, "sh", "-s"],
                input=script.encode("utf-8"),
                capture_output=True,
                text=True,
                timeout=timeout,
            )
            stdout_text = proc.stdout
            if proc.returncode != 0:
                status = f"woca-exit-{proc.returncode}"
        except subprocess.TimeoutExpired:
            status = "timeout"

        # Extract the patch even after a timeout: the agent may have made
        # valid changes before running out of budget.
        diff_proc = _docker(
            ["exec", "-w", "/testbed", container, "sh", "-c", build_diff_command(meta["base_commit"])],
            check=False,
            capture_output=True,
            text=True,
        )
        if diff_proc.returncode == 0:
            patch = normalize_patch(diff_proc.stdout)
        else:
            patch = ""
            if status == "ok":
                status = "diff-failed"
    except subprocess.CalledProcessError as exc:
        status = f"docker-error (exit {exc.returncode})"
        patch = ""
    finally:
        subprocess.run(["docker", "rm", "-f", container], capture_output=True)

    wall = round(time.monotonic() - t0, 1)
    log_file = logs_dir / f"{iid}.txt"
    log_file.write_text(stdout_text, encoding="utf-8")
    usage = usage_from_result(parse_result_event(stdout_text))
    metric = {
        "instance_id": iid,
        "status": status,
        "wall_seconds": wall,
        "patch_bytes": len(patch.encode("utf-8")),
        **usage,
    }
    return PredictionEntry(iid, label, patch), metric


# ---------------------------------------------------------------------------
# Subcommands
# ---------------------------------------------------------------------------


def cmd_prepare(args: argparse.Namespace) -> int:
    from datasets import load_dataset  # heavy dep; import lazily

    ids = load_instances(args.instances)
    ds = load_dataset(DATASET_NAME, split="test")
    by_id = {row["instance_id"]: row for row in ds}
    missing = [iid for iid in ids if iid not in by_id]
    if missing:
        print(f"ERROR: instances not in {DATASET_NAME}: {missing}", file=sys.stderr)
        return 2
    data_dir = Path(args.data)
    data_dir.mkdir(parents=True, exist_ok=True)
    out = data_dir / "instances.jsonl"
    with out.open("w", encoding="utf-8") as fh:
        for iid in ids:
            fh.write(json.dumps(dict(by_id[iid]), ensure_ascii=False, default=str) + "\n")
    print(f"wrote {len(ids)} instances to {out}")
    return 0


def cmd_generate(args: argparse.Namespace) -> int:
    data_dir = Path(args.data)
    meta_by_id = load_instance_meta(data_dir)
    ids = load_instances(args.instances)
    missing = [iid for iid in ids if iid not in meta_by_id]
    if missing:
        print(
            f"ERROR: {len(missing)} pinned instances missing from "
            f"{data_dir / 'instances.jsonl'}: {missing}\nRun 'prepare' first.",
            file=sys.stderr,
        )
        return 2

    binary = Path(args.binary)
    if not binary.is_file():
        print(
            f"ERROR: woca binary not found at {binary}. Build it with `make eval-binary`.",
            file=sys.stderr,
        )
        return 2

    key_env = args.api_key_env or _KEY_ENV.get(args.provider, "OPENAI_API_KEY")
    api_key = os.environ.get(key_env)
    if not api_key and not args.allow_no_key:
        print(
            f"ERROR: no API key. Set ${key_env} (or pass --api-key-env, or --allow-no-key "
            "for providers that need none).",
            file=sys.stderr,
        )
        return 2

    run_dir = data_dir / args.run_id
    logs_dir = run_dir / "woca-logs"
    logs_dir.mkdir(parents=True, exist_ok=True)

    entries: list[PredictionEntry] = []
    metrics: list[dict[str, Any]] = []
    for index, iid in enumerate(ids, start=1):
        print(f"[{index}/{len(ids)}] {iid}", flush=True)
        entry, metric = _generate_one(
            iid,
            meta_by_id[iid],
            run_id=args.run_id,
            binary=binary,
            provider=args.provider,
            model=args.model,
            base_url=args.base_url,
            api_key=api_key,
            label=args.label,
            max_turns=args.max_turns,
            timeout=args.timeout,
            arch=args.arch,
            namespace=args.namespace,
            network=args.network,
            logs_dir=logs_dir,
        )
        entries.append(entry)
        metrics.append(metric)
        print(
            f"    status={metric['status']} wall={metric['wall_seconds']}s "
            f"patch={metric['patch_bytes']}B tokens={metric['input_tokens']}/"
            f"{metric['output_tokens']} cost=${metric['cost_usd']}",
            flush=True,
        )

    preds_path = write_predictions(run_dir / "predictions.jsonl", entries)
    with (run_dir / "metrics.jsonl").open("w", encoding="utf-8") as fh:
        for metric in metrics:
            fh.write(json.dumps(metric, ensure_ascii=False) + "\n")

    solved_ish = sum(1 for m in metrics if m["status"] == "ok" and m["patch_bytes"] > 0)
    print(
        f"\nwrote {len(entries)} predictions to {preds_path} "
        f"({solved_ish} with patches, {len(entries) - solved_ish} empty)"
    )
    print(f"metrics: {run_dir / 'metrics.jsonl'}")
    return 0


def cmd_grade(args: argparse.Namespace) -> int:
    data_dir = Path(args.data)
    preds = data_dir / args.run_id / "predictions.jsonl"
    if not preds.is_file():
        print(f"ERROR: {preds} not found. Run 'generate' first.", file=sys.stderr)
        return 2

    local_images = args.local_images
    if not local_images and platform.machine() == "arm64":
        local_images = True
        print("note: arm64 host detected -> passing --namespace '' (local image builds)")

    cmd = build_grade_command(
        predictions_path=preds,
        run_id=args.run_id,
        max_workers=args.max_workers,
        local_images=local_images,
    )
    print("Running:", shlex.join(cmd), flush=True)
    return subprocess.call(cmd)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="python -m eval.swebench.runner",
        description="SWE-bench Verified runner for the woca harness",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    prep = sub.add_parser("prepare", help="download pinned instance metadata to instances.jsonl")
    prep.add_argument("--instances", default=str(DEFAULT_INSTANCES_FILE))
    prep.add_argument("--data", default=DEFAULT_DATA_DIR)
    prep.set_defaults(func=cmd_prepare)

    gen = sub.add_parser("generate", help="run woca in official eval containers, emit predictions.jsonl")
    gen.add_argument("--run-id", required=True)
    gen.add_argument("--instances", default=str(DEFAULT_INSTANCES_FILE))
    gen.add_argument("--data", default=DEFAULT_DATA_DIR)
    gen.add_argument("--binary", default="build/woca-linux-amd64")
    gen.add_argument("--provider", default="openai", choices=sorted(_KEY_ENV))
    gen.add_argument("--model", required=True)
    gen.add_argument("--base-url", default=None)
    gen.add_argument("--api-key-env", default=None)
    gen.add_argument("--allow-no-key", action="store_true")
    gen.add_argument("--label", default="woca")
    gen.add_argument("--max-turns", type=int, default=50)
    gen.add_argument("--timeout", type=int, default=1800, help="per-instance wall budget in seconds")
    gen.add_argument("--arch", default=DEFAULT_ARCH, choices=sorted(_ARCH_PLATFORM))
    gen.add_argument("--namespace", default=DEFAULT_NAMESPACE)
    gen.add_argument("--network", default="", choices=["", "none"])
    gen.set_defaults(func=cmd_generate)

    grade = sub.add_parser("grade", help="invoke the official swebench evaluation harness")
    grade.add_argument("--run-id", required=True)
    grade.add_argument("--data", default=DEFAULT_DATA_DIR)
    grade.add_argument("--max-workers", type=int, default=4)
    grade.add_argument("--local-images", action="store_true")
    grade.set_defaults(func=cmd_grade)

    args = parser.parse_args(argv)
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())
