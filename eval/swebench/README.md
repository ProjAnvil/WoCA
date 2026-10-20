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
make eval-binary                # -> build/woca-linux-amd64 (~61 MB static)
python3 -m venv .cache/eval-venv
.cache/eval-venv/bin/pip install -r eval/swebench/requirements.txt
PY=.cache/eval-venv/bin/python
```

## Run

```bash
# 1. pinned instance metadata (needs network to Hugging Face)
PYTHONPATH=. $PY -m eval.swebench.runner prepare

# 2. warm + validate the official eval images with gold patches
#    (builds/pulls the exact images generate will reuse; also sanity-checks
#    the harness itself)
$PY -m swebench.harness.run_evaluation --predictions_path gold \
    --run_id warm --max_workers 2 \
    --instance_ids $(paste -sd, eval/swebench/instances.txt)

# 3. generate patches (needs Docker + model API key)
export OPENAI_API_KEY=...      # or --provider deepseek + DEEPSEEK_API_KEY, ...
PYTHONPATH=. $PY -m eval.swebench.runner generate --run-id smoke-1 \
    --binary build/woca-linux-amd64 --provider openai --model gpt-5

# 4. official scoring
PYTHONPATH=. $PY -m eval.swebench.runner grade --run-id smoke-1
```

Artifacts land under `eval/results/swebench/` (gitignored):

| File | Content |
|---|---|
| `instances.jsonl` | pinned instance metadata (problem_statement, base_commit, …) |
| `<run-id>/predictions.jsonl` | official scoring input (instance_id / label / patch) |
| `<run-id>/woca-logs/<iid>.txt` | full stream-json log per instance |
| `<run-id>/metrics.jsonl` | status, wall seconds, tokens, cost, patch bytes per instance |

## Notes

- **ARM / Apple Silicon**: official eval images are x86_64. `generate` runs
  them under `--platform linux/amd64` emulation (slow — raise `--timeout`,
  default 1800 s). `grade` auto-passes `--namespace ''` on arm64 hosts so the
  harness builds images locally.
- **Empty patches are honest**: timeouts and failures still emit a
  (possibly empty) prediction; the official harness counts those as
  `empty_patch` (unresolved). No silent retries.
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
PYTHONPATH=. $PY -m eval.swebench.audit --binary build/woca-linux-amd64
# or against a locally built binary:
PYTHONPATH=. $PY -m eval.swebench.audit --binary ./woca
```

Outputs land in `eval/results/swebench/audit/` (`first_request.json`,
`token_report.json`, `woca-output.txt`). Context for the comparison
baseline: OpenHuman reports 4.6k tokens (system + 20 tool schemas), the
median of six other harnesses is 7.7k.
