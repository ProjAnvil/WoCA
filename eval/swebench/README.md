# SWE-bench Verified evaluation (official harness, route B)

This directory runs the woca harness against
[SWE-bench Verified](https://huggingface.co/datasets/princeton-nlp/SWE-bench_Verified)
through the **official** evaluation pipeline:

1. **prepare** — download metadata for the pinned 10-instance smoke set
   (`instances.txt`) into `instances.jsonl`;
2. **generate** — per instance: start the official eval container, run the
   statically linked woca binary headless inside `/testbed`, extract
   `git diff <base_commit>` as `model_patch`, and write
   `predictions.jsonl` + per-instance `metrics.jsonl`;
3. **grade** — delegate verbatim to
   `python -m swebench.harness.run_evaluation`.

Design spec: `docs/superpowers/specs/2026-10-20-swebench-runner-design.md`.
Nothing here submits results anywhere; all artifacts stay in this repo.

## One-time setup

```bash
make eval-binary                 # -> build/woca-linux-amd64 (~61 MB static)
(cd eval/swebench && uv sync)    # resolve uv.lock -> eval/swebench/.venv
```

uv is the only tool needed — it manages the Python interpreter and all
dependencies. Dependencies are declared in `eval/swebench/pyproject.toml`;
the exact resolution is locked in `eval/swebench/uv.lock` (committed), so
every machine gets identical versions.

**Update path**: edit `pyproject.toml`, run `uv sync`, commit the refreshed
`uv.lock`. That is the whole workflow — no pip, no manual venv.

## Live trigger (the agent-driven workflow)

The whole run is driven by one file — copy the template, fill ONE
provider block, and everything else (binary build, generate, official
grade, result summary) is one command:

```bash
cp eval/swebench/.env.template eval/swebench/.env   # fill a provider block
make eval-swebench-live
```

`runner live` loads the file (real environment variables always win over
it — the engine smoke suite's dotenv convention), stamps a
`live-YYYYMMDD-HHMM` run id, generates patches, grades through the
official harness, and prints the resolved/total summary. Without the file
it refuses with the copy-and-fill instruction. `WOCA_EVAL_*` knobs
(base-url, max-turns, timeout, workers, run id) are documented in the
template.

## Run

All commands run from the repo root. `uv run --project eval/swebench`
auto-syncs the environment before running (slower on first use, zero
surprises). Alternatively call the venv python directly:
`eval/swebench/.venv/bin/python -m …`.

```bash
# 1. pinned instance metadata (needs network to Hugging Face)
uv run --project eval/swebench python -m eval.swebench.runner prepare

# 2. warm + validate the official eval images with gold patches
#    (pulls the exact images generate will reuse; also sanity-checks
#    the official harness itself — expect 10/10 resolved)
uv run --project eval/swebench python -m eval.swebench.runner grade \
    --run-id warm --gold --max-workers 2

# 3. generate patches (needs Docker + model API key)
export OPENAI_API_KEY=...      # or --provider deepseek + DEEPSEEK_API_KEY, ...
uv run --project eval/swebench python -m eval.swebench.runner generate \
    --run-id smoke-1 --binary build/woca-linux-amd64 --provider openai --model gpt-5

# 4. official scoring
uv run --project eval/swebench python -m eval.swebench.runner grade --run-id smoke-1
```

## Relationship to the official codebase

The coupling to official SWE-bench code is deliberately minimal:

| Piece | Who owns it | Drift risk |
|---|---|---|
| Scoring (`swebench.harness.run_evaluation`) | official pip package, pinned `swebench==5.0.2` in pyproject.toml (locked in uv.lock) | none — upgrades are a version bump |
| Dataset + eval image names | official dataset `SWE-bench/SWE-bench_Verified` (`image` column, read verbatim) | none — official renames flow through `prepare` |
| Patch generation (headless woca in the container) | this repo — free zone by the benchmark's own design ("the harness never asks how you produced it") | none — official changes never touch it |

The only file-level contract with the official world is `predictions.jsonl`
(three fields per line: instance_id / model_name_or_path / model_patch),
which has been stable across all swebench major versions.

Artifacts land under `eval/results/swebench/` (gitignored):

| File | Content |
|---|---|
| `instances.jsonl` | pinned instance metadata (problem_statement, base_commit, image, …) |
| `<run-id>/run.json` | run manifest (dataset, swebench version, model, flags, timestamp) |
| `<run-id>/predictions.jsonl` | official scoring input (instance_id / label / patch) |
| `<run-id>/woca-logs/<iid>.txt` | full stream-json log per instance |
| `<run-id>/metrics.jsonl` | status, wall seconds, tokens, cost, patch bytes per instance |

## Notes

- **Use the SWE-bench org dataset** (`SWE-bench/SWE-bench_Verified`), not
  `princeton-nlp/...`: since swebench 5.x the harness is self-contained and
  requires the enriched columns (`image`, `eval_script`, `log_parser`).
  Grading against the princeton-nlp dataset crashes in `make_test_spec`.
  The runner pins the right name; this note is for manual invocations.
- **Official image names are not derivable from instance_id**: e.g.
  `swebench/sweb.eval.x86_64.astropy_1776_astropy-12907:latest` (note the
  version segment). The runner reads them verbatim from the dataset's
  `image` column — never reconstruct them by string concatenation.
- **ARM / Apple Silicon**: official eval images are x86_64 and their
  manifests have no arm64 entry — a plain `docker pull` 404s on arm64
  ("no matching manifest"), which the official harness reports as "image
  not found". Both `generate` and `grade` therefore pre-pull every image
  with `--platform linux/amd64` (derived from the image name) before the
  official code runs; `grade --skip-pull` skips this for offline
  re-grades. Pulls retry with a per-attempt timeout — Docker Hub
  throttling can stall multi-GB image downloads mid-stream. Once local,
  the images run under Docker emulation (OrbStack/Rosetta is fast; gold
  eval of all 10 instances takes ~3 minutes). There is no
  `--namespace`/`--arch` flag to pass: swebench 5.x removed those CLI
  args.
- **Empty patches are honest**: timeouts and failures still emit a
  (possibly empty) prediction. The official 5.x harness filters empty
  patches out of the report denominator (older docs describe an
  `empty_patch` unresolved count). No silent retries either way.
- **Secrets**: the API key and the (long) problem statement reach the
  container via stdin (`docker exec -i … sh -s`), never via argv; the woca
  process itself gets the key only through `--api-key "$WOCA_API_KEY"`.
- **Scale-up**: `instances.txt` is the smoke set (10 instances, 8 repos).
  For SWE-bench Lite (300) or full Verified (500) runs, point
  `--instances` at a bigger pinned list; everything else is size-agnostic.
- **Unit tests** (offline, zero dependencies):
  `make eval-swebench-test`.

## Token-efficiency audit (stage 2)

Measures woca's first-request system prompt + tool-schema token counts
(o200k_base) against a local mock server — no API quota consumed. This is
the same first-request / system+tools / sum methodology public harness
benchmarks use, so the numbers are comparable.

```bash
uv run --project eval/swebench python -m eval.swebench.audit --binary build/woca-linux-amd64
# or against a locally built binary:
uv run --project eval/swebench python -m eval.swebench.audit --binary ./woca
```

Outputs land in `eval/results/swebench/audit/` (`first_request.json`,
`token_report.json`, `woca-output.txt`). Context for the comparison
baseline: OpenHuman reports 4.6k tokens (system + 20 tool schemas), the
median of six other harnesses is 7.7k.
