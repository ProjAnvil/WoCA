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

Coupling model (docs/superpowers/specs/2026-10-20-swebench-runner-design.md §7):
- scoring side runs the official pip package as-is (pinned in
  pyproject.toml, locked in uv.lock) — zero re-implementation, upgrades
  are version bumps;
- generation side is ours by the benchmark's own design ("the harness never
  asks how you produced it");
- the single real coupling point — the eval image name — is read verbatim
  from the official dataset's `image` column, so official renames flow
  through prepare automatically.

Design notes:
- the agent script (instruction + API key embedded with shell-safe quoting)
  reaches the container via stdin (`docker exec -i ... sh -s`), so neither
  appears in any argv or logged command line;
- instances run sequentially, one container at a time;
- timeouts and failures produce honest empty patches (the official 5.x
  harness filters empty patches out of the report denominator), never
  silent retries.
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
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from eval.swebench.extract import normalize_patch, parse_result_event, usage_from_result
from eval.swebench.instruction import build_instruction
from eval.swebench.instances import DEFAULT_INSTANCES_FILE, load_instances
from eval.swebench.predictions import PredictionEntry, write_predictions

# The SWE-bench org dataset (NOT princeton-nlp/...): since swebench 5.x the
# harness is self-contained and requires the enriched columns — image,
# eval_script, log_parser, eval_type — which only this version carries.
# Grading against princeton-nlp/SWE-bench_Verified crashes in make_test_spec.
DATASET_NAME = "SWE-bench/SWE-bench_Verified"
DEFAULT_DATA_DIR = "eval/results/swebench"

# provider -> conventional API key env var (same mapping as eval/woca_agent.py)
_KEY_ENV = {
    "openai": "OPENAI_API_KEY",
    "anthropic": "ANTHROPIC_API_KEY",
    "deepseek": "DEEPSEEK_API_KEY",
    "glm": "ZAI_API_KEY",
}


# ---------------------------------------------------------------------------
# Pure helpers (unit-tested; no docker involved)
# ---------------------------------------------------------------------------


def instance_image(meta: dict[str, Any]) -> str:
    """Official eval image for an instance, read verbatim from the dataset.

    swebench 5.x embeds the image name in the dataset's ``image`` column
    (e.g. ``swebench/sweb.eval.x86_64.astropy_1776_astropy-12907:latest`` —
    note the version segment; it is NOT derivable from instance_id by simple
    concatenation). Reading the field verbatim keeps us in lockstep with
    official naming by construction.
    """
    image = meta.get("image")
    if not image:
        raise ValueError(
            "instance metadata has no 'image' field — re-run 'prepare' "
            f"against the enriched dataset ({DATASET_NAME}, swebench >= 5)"
        )
    return str(image)


def platform_for_image(image: str) -> str | None:
    """Docker --platform for an official eval image, derived from its name.

    Returns None when the name carries no recognizable arch segment; the
    caller then lets docker pick (native host platform).
    """
    name = image.split("/")[-1]
    if "x86_64" in name:
        return "linux/amd64"
    if "arm64" in name or "aarch64" in name:
        return "linux/arm64"
    return None


def build_pull_command(image: str, platform_tag: str | None) -> list[str]:
    """docker pull argv for an official eval image.

    On arm64 hosts the platform MUST be requested explicitly: the images
    are amd64-only, and a default pull 404s with "no matching manifest for
    linux/arm64" — which the official harness then reports as "image not
    found". Pre-pulling with --platform lands the amd64 image locally, and
    the harness's local-image check (`client.images.get`) succeeds.
    """
    cmd = ["pull", "-q"]
    if platform_tag:
        cmd += ["--platform", platform_tag]
    cmd.append(image)
    return cmd


def build_agent_script(
    *,
    provider: str,
    model: str,
    instruction: str,
    api_key: str | None = None,
    base_url: str | None = None,
    max_turns: int = 50,
    thinking_budget: int = 0,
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
    if thinking_budget > 0:
        parts.append(f"--thinking-budget {int(thinking_budget)}")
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
    predictions_path: str | Path | None,
    run_id: str,
    max_workers: int = 4,
    gold: bool = False,
    instance_ids: list[str] | None = None,
) -> list[str]:
    """Command line for the official swebench evaluation harness.

    The entrypoint module is ``swebench.harness.run_evaluation`` (NOT
    ``swebench.run_evaluation``) and ``--run_id`` is required by argparse.
    Verified against swebench 5.x: there is NO --namespace / --arch CLI
    flag (image names come from the dataset), and --instance_ids is
    nargs="+" (space-separated).
    """
    cmd = [
        sys.executable,
        "-m",
        "swebench.harness.run_evaluation",
        "--dataset_name",
        DATASET_NAME,
        "--predictions_path",
        "gold" if gold else str(predictions_path),
        "--run_id",
        run_id,
        "--max_workers",
        str(int(max_workers)),
    ]
    if instance_ids:
        cmd += ["--instance_ids", *instance_ids]
    return cmd


def _swebench_version() -> str | None:
    try:
        from importlib.metadata import version

        return version("swebench")
    except Exception:
        return None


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
    thinking_budget: int = 0,
    platform_override: str | None,
    network: str,
    logs_dir: Path,
) -> tuple[PredictionEntry, dict[str, Any]]:
    image = instance_image(meta)
    container = _sanitize_name(f"woca-swe-{iid}-{run_id}")
    status = "ok"
    stdout_text = ""
    t0 = time.monotonic()
    try:
        platform_tag = platform_override or platform_for_image(image)
        _docker(build_pull_command(image, platform_tag))
        run_cmd = ["run", "-d", "--name", container]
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
            thinking_budget=thinking_budget,
        )
        try:
            proc = subprocess.run(
                ["docker", "exec", "-i", "-w", "/testbed", container, "sh", "-s"],
                input=script,  # text mode encodes; bytes input breaks py3.14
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
        "image": image,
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
    no_image = [iid for iid in ids if not meta_by_id[iid].get("image")]
    if no_image:
        print(
            f"ERROR: {len(no_image)} instances lack the 'image' field (old dataset?). "
            f"Re-run 'prepare' against {DATASET_NAME}: {no_image}",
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

    manifest = {
        "run_id": args.run_id,
        "dataset_name": DATASET_NAME,
        "swebench_version": _swebench_version(),
        "woca_binary": str(binary),
        "provider": args.provider,
        "model": args.model,
        "base_url": args.base_url,
        "label": args.label,
        "max_turns": args.max_turns,
        "timeout": args.timeout,
        "platform_override": args.platform,
        "network": args.network,
        "instances_file": str(args.instances),
        "generated_at": datetime.now(timezone.utc).isoformat(),
    }
    (run_dir / "run.json").write_text(
        json.dumps(manifest, indent=2, ensure_ascii=False) + "\n", encoding="utf-8"
    )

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
            thinking_budget=getattr(args, "thinking_budget", 0),
            platform_override=args.platform,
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


def _pull_with_retry(
    image: str, platform_tag: str | None, attempts: int = 3, timeout: int = 2400
) -> bool:
    """docker pull with per-attempt timeout.

    A stalled TCP connection can hang a pull indefinitely; killing the CLI
    is safe — the daemon keeps downloading and the next attempt attaches
    to the in-progress layers and resumes. The timeout must tolerate
    genuinely slow (throttled) downloads of ~4GB images, not just stalls:
    2400s covers 4GB at ~1.7MB/s.
    """
    for attempt in range(1, attempts + 1):
        try:
            proc = subprocess.run(
                ["docker", *build_pull_command(image, platform_tag)],
                capture_output=True,
                text=True,
                timeout=timeout,
            )
        except subprocess.TimeoutExpired:
            print(f"    pull timed out after {timeout}s (attempt {attempt}/{attempts})")
            continue
        if proc.returncode == 0:
            return True
        print(
            f"    pull failed (attempt {attempt}/{attempts}): "
            f"{proc.stderr.strip()[-160:]}"
        )
    return False


def _prepull_images(
    data_dir: Path, instances_file: str, platform_override: str | None
) -> tuple[int, int]:
    """Pre-pull the official eval images with an explicit --platform.

    Required on arm64 hosts (see build_pull_command); harmless on amd64.
    Returns (pulled, failed).
    """
    meta = load_instance_meta(data_dir)
    pulled = failed = 0
    for iid in load_instances(instances_file):
        image = (meta.get(iid) or {}).get("image")
        if not image:
            print(f"  {iid}: no image metadata — run 'prepare' first", file=sys.stderr)
            failed += 1
            continue
        tag = platform_override or platform_for_image(image)
        if _pull_with_retry(image, tag):
            pulled += 1
            print(f"  {iid}: pulled")
        else:
            failed += 1
            print(f"  {iid}: pull FAILED after retries", file=sys.stderr)
    return pulled, failed


def cmd_grade(args: argparse.Namespace) -> int:
    data_dir = Path(args.data)
    instance_ids = None
    if args.gold:
        predictions_path: str | Path | None = None
        instance_ids = load_instances(args.instances)
    else:
        predictions_path = data_dir / args.run_id / "predictions.jsonl"
        if not predictions_path.is_file():
            print(f"ERROR: {predictions_path} not found. Run 'generate' first.", file=sys.stderr)
            return 2

    if not args.skip_pull:
        print("pre-pulling official eval images (--platform pinned for ARM hosts)...")
        pulled, failed = _prepull_images(data_dir, args.instances, args.platform)
        if pulled == 0 and failed > 0:
            print("ERROR: no images could be pulled — is Docker running?", file=sys.stderr)
            return 2
    elif platform.machine() == "arm64":
        print("note: --skip-pull on arm64 requires images to already exist locally")

    if platform.machine() == "arm64":
        print("note: arm64 host — official eval images are x86_64; Docker runs them under emulation (slow)")

    cmd = build_grade_command(
        predictions_path=predictions_path,
        run_id=args.run_id,
        max_workers=args.max_workers,
        gold=args.gold,
        instance_ids=instance_ids,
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
    gen.add_argument("--thinking-budget", type=int, default=0)
    gen.add_argument("--timeout", type=int, default=1800, help="per-instance wall budget in seconds")
    gen.add_argument(
        "--platform",
        default=None,
        help="override docker --platform (default: derived from the official image name)",
    )
    gen.add_argument("--network", default="", choices=["", "none"])
    gen.set_defaults(func=cmd_generate)

    grade = sub.add_parser("grade", help="invoke the official swebench evaluation harness")
    grade.add_argument("--run-id", required=True)
    grade.add_argument("--instances", default=str(DEFAULT_INSTANCES_FILE))
    grade.add_argument("--data", default=DEFAULT_DATA_DIR)
    grade.add_argument("--max-workers", type=int, default=4)
    grade.add_argument(
        "--gold",
        action="store_true",
        help="grade gold patches (also warms/pulls the official eval images for generate)",
    )
    grade.add_argument(
        "--skip-pull",
        action="store_true",
        help="skip pre-pulling eval images (offline re-grades)",
    )
    grade.add_argument(
        "--platform",
        default=None,
        help="override docker --platform for pre-pulls (default: derived from the image name)",
    )
    grade.set_defaults(func=cmd_grade)

    live = sub.add_parser(
        "live",
        help="one-shot trigger driven by eval/swebench/.env: generate + grade",
    )
    live.add_argument("--binary", default="build/woca-linux-amd64")
    live.add_argument("--label", default="woca")
    live.set_defaults(func=cmd_live)

    args = parser.parse_args(argv)
    return args.func(args)




# ---------------------------------------------------------------------------
# live: the .env-driven one-shot trigger (generate + grade)
# ---------------------------------------------------------------------------

ENV_FILE = Path(__file__).resolve().parent / ".env"

_EVAL_ENV_KEYS = (
    "WOCA_EVAL_PROVIDER",
    "WOCA_EVAL_MODEL",
    "WOCA_EVAL_BASE_URL",
    "WOCA_EVAL_API_KEY_ENV",
    "WOCA_EVAL_MAX_TURNS",
    "WOCA_EVAL_TIMEOUT",
    "WOCA_EVAL_INSTANCE_IDS",
    "WOCA_EVAL_MAX_WORKERS",
    "WOCA_EVAL_RUN_ID",
    "WOCA_EVAL_THINKING_BUDGET",
)


def load_env_file(path: Path = ENV_FILE) -> dict[str, str]:
    """Load KEY=VALUE lines from the trigger file into os.environ.

    Real environment variables always win (the engine smoke suite's dotenv
    convention): a key already present in the environment is never
    overridden, so an exported credential bypasses the file. Returns the
    keys that were applied.
    """
    if not path.is_file():
        return {}
    applied: dict[str, str] = {}
    for raw in path.read_text().splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export "):]
        key, sep, value = line.partition("=")
        key = key.strip()
        if not sep or not key or " " in key:
            continue
        value = value.strip().strip('"').strip("'")
        if key not in os.environ:
            os.environ[key] = value
            applied[key] = value
    return applied


def _report_summary(run_id: str) -> str | None:
    """One-line resolved/total from the official harness's report files."""
    resolved = total = 0
    for report in sorted(Path("logs/run_evaluation", run_id).glob("*/report.json")):
        for per_instance in json.load(open(report)).values():
            total += 1
            resolved += 1 if per_instance.get("resolved") else 0
    if total == 0:
        return None
    return f"{resolved} resolved / {total} total"


def cmd_live(args: argparse.Namespace) -> int:
    if not ENV_FILE.is_file():
        print(
            f"ERROR: {ENV_FILE} not found.\n"
            "Trigger a live run by copying the template and filling ONE provider block:\n"
            "  cp eval/swebench/.env.template eval/swebench/.env\n"
            "Then re-run 'live' (or make eval-swebench-live).",
            file=sys.stderr,
        )
        return 2
    applied = load_env_file()
    provider = os.environ.get("WOCA_EVAL_PROVIDER", "").strip()
    model = os.environ.get("WOCA_EVAL_MODEL", "").strip()
    if not provider or not model:
        print(
            "ERROR: WOCA_EVAL_PROVIDER and WOCA_EVAL_MODEL must be set "
            "(in eval/swebench/.env or the environment).",
            file=sys.stderr,
        )
        return 2
    key_env = os.environ.get("WOCA_EVAL_API_KEY_ENV", "").strip() or _KEY_ENV.get(provider, "")
    if key_env and not os.environ.get(key_env):
        print(
            f"ERROR: {key_env} is not set — fill the {provider} block in "
            "eval/swebench/.env (or export it; the environment wins over the file).",
            file=sys.stderr,
        )
        return 2
    if applied:
        shown = ", ".join(sorted(applied))
        print(f"loaded {ENV_FILE.name}: {shown} (environment wins over the file)")

    run_id = os.environ.get("WOCA_EVAL_RUN_ID", "").strip() or time.strftime("live-%Y%m%d-%H%M")
    instance_ids = os.environ.get("WOCA_EVAL_INSTANCE_IDS", "").split() or None
    gen_ns = argparse.Namespace(
        run_id=run_id,
        instances=str(DEFAULT_INSTANCES_FILE),
        data=DEFAULT_DATA_DIR,
        binary=args.binary,
        provider=provider,
        model=model,
        base_url=(os.environ.get("WOCA_EVAL_BASE_URL", "").strip() or None),
        api_key_env=(os.environ.get("WOCA_EVAL_API_KEY_ENV", "").strip() or None),
        allow_no_key=False,
        label=args.label,
        max_turns=int(os.environ.get("WOCA_EVAL_MAX_TURNS", "50")),
        timeout=int(os.environ.get("WOCA_EVAL_TIMEOUT", "1800")),
        platform=None,
        network="",
        thinking_budget=int(os.environ.get("WOCA_EVAL_THINKING_BUDGET", "0")),
    )
    if instance_ids:
        print(
            "ERROR: WOCA_EVAL_INSTANCE_IDS subsets are not wired into live — "
            "use 'generate --run-id ... --instances <file>' for subsets.",
            file=sys.stderr,
        )
        return 2
    print(f"live run {run_id}: provider={provider} model={model} binary={args.binary}")
    if cmd_generate(gen_ns) != 0:
        return 1
    grade_ns = argparse.Namespace(
        run_id=run_id,
        instances=str(DEFAULT_INSTANCES_FILE),
        data=DEFAULT_DATA_DIR,
        max_workers=int(os.environ.get("WOCA_EVAL_MAX_WORKERS", "4")),
        gold=False,
        skip_pull=True,  # generate just warmed every image it used
        platform=None,
    )
    if cmd_grade(grade_ns) != 0:
        return 1
    summary = _report_summary(run_id)
    print(f"\nlive run {run_id}: {summary or 'no report parsed (see logs/run_evaluation/)'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
