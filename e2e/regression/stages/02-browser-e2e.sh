#!/usr/bin/env bash
# Stage 02 — the browser E2E suite (Playwright, five client forms over the
# Go labs): personal, bridge, edge, relay, native shim. Skipped with
# REG_SKIP_E2E=1 (it needs bun + chromium and takes minutes).
set -u
source "$(dirname "$0")/../lib.sh"
stage "02-browser-e2e"
cd "$REPO_ROOT"

if [ "${REG_SKIP_E2E:-0}" = "1" ]; then
  echo "  SKIP  REG_SKIP_E2E=1"
  exit 0
fi

section "playwright install (idempotent)"
make e2e-install >"$LOGS/e2e-install.log" 2>&1 || die "e2e-install failed (see $LOGS/e2e-install.log)"
ok "dependencies ready"

section "make e2e"
# The hitl.spec "two parallel child approvals" case was quarantined as a UI
# flake; T5 root-caused it (the scripted model's turn detection mis-read the
# <relevant-memory> notices woca injects mid-run as a new user turn, so the
# fixture re-issued an already-answered gated call and the run wedged on the
# phantom re-ask). Fixed in the fixture's scriptFor; un-quarantined.
# Same proxy hygiene as the Makefile's E2E_ENV (see the note there): with
# HTTP_PROXY set, the webServer readiness probe reaches the proxy, gets a
# 502 and reports a free port as busy. Evidence is on (REG_EVIDENCE=0 turns
# it off): every test keeps its screenshot, video and trace, and the run
# leaves an HTML report and a JUnit XML beside the audit log.
rm -rf "$REPO_ROOT/e2e/playwright-report"
if (cd e2e && env -u HTTP_PROXY -u HTTPS_PROXY -u http_proxy -u https_proxy \
    NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost \
    WOCA_E2E_EVIDENCE="${REG_EVIDENCE:-1}" PLAYWRIGHT_JUNIT_OUTPUT_NAME="$LOGS/e2e-junit.xml" \
    npx playwright test --retries=1 --reporter=list,html,junit >"$LOGS/e2e.log" 2>&1); then
  ok "playwright suite green"
else
  tail -30 "$LOGS/e2e.log" >&2
  die "browser e2e failed (see $LOGS/e2e.log)"
fi

# What ran goes into the audit record: the JUnit root carries the counts.
junit_attr() { grep -o '<testsuites [^>]*' "$LOGS/e2e-junit.xml" | grep -o "$1=\"[^\"]*\"" | head -1 | cut -d'"' -f2; }
n_tests=$(junit_attr tests)
n_fail=$(junit_attr failures)
n_skip=$(junit_attr skipped)
n_flaky=$(junit_attr flaky)
if [ -n "$n_tests" ]; then
  ok "playwright: $n_tests tests, $n_fail failed, ${n_flaky:-0} flaky (green on retry), ${n_skip:-0} skipped — report e2e/playwright-report, $LOGS/e2e-junit.xml"
else
  fail "playwright counts" "no counts in $LOGS/e2e-junit.xml"
fi
