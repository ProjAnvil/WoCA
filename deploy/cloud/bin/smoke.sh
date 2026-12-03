#!/usr/bin/env bash
# End-to-end smoke against the deployed edge + bridge (the netlab
# enterprise chain, on real cloud hosts):
#
#   P1  edge health on the public entry
#   P5  bridge registered + live in the edge inventory
#   P4  the SPA itself rides the tunnel (GET / parks until the bridge
#       answers with its frontend)
#   P2  login with the tenant key (bridge answers, core validates)
#   P7  one tunneled business API round trip (/api/sessions)
#
# Usage:
#   smoke.sh EDGE_URL TENANT_KEY_FILE

set -euo pipefail
. "$(dirname "$0")/lib.sh"

EDGE="${1:?usage: smoke.sh EDGE_URL TENANT_KEY_FILE}"
KEYFILE="${2:?}"
KEY="$(cat "$KEYFILE")"

JAR="$(mktemp)"; trap 'rm -f "$JAR"' EXIT
RC=0

retry() { # name tries_s command…
  local name="$1" tries="$2"; shift 2
  for i in $(seq 1 "$tries"); do
    if "$@"; then return 0; fi
    sleep 10
  done
  fail "${name}: gave up after ${tries} tries"
  return 1
}

# P1 — the published entry is alive.
retry "edge health" 30 bash -c "curl -sS -m 20 -o /dev/null -w '%{http_code}' '${EDGE}/api/health' | grep -q 200"
pass "P1 edge health on ${EDGE}"

# P5 — the bridge enrolled outbound and shows live at the edge.
retry "bridge live" 36 bash -c "
  body=\$(curl -sS -m 20 '${EDGE}/api/edge/bridges')
  echo \"\$body\" | grep -q '\"live\"[[:space:]]*:[[:space:]]*true'"
pass "P5 bridge registered + live at the edge"

# P4 — the SPA rides the tunnel back from the bridge.
retry "spa via tunnel" 24 bash -c "
  curl -sS -m 90 '${EDGE}/' | grep -qi '<html'"
pass "P4 SPA served through the edge tunnel"

# P2 — login with the tenant key (core-issued session).
code="$(curl -sS -m 90 -c "$JAR" -b "$JAR" -o /tmp/cloud-smoke.body -w '%{http_code}' \
  -H 'Content-Type: application/json' -d "{\"api_key\":\"${KEY}\"}" "${EDGE}/api/auth/login" 2>/dev/null || echo 000)"
body="$(cat /tmp/cloud-smoke.body 2>/dev/null || true)"
if [ "$code" = "200" ] && grep -q '"token"' <<<"$body"; then
  pass "P2 login with the tenant key (HTTP ${code})"
else
  fail "P2 login (HTTP ${code}, body: $(head -c 200 <<<"$body"))"; RC=1
fi

# P7 — one authenticated business call through the tunnel.
if [ "$RC" = "0" ]; then
  code="$(curl -sS -m 90 -b "$JAR" -o /tmp/cloud-smoke.body -w '%{http_code}' "${EDGE}/api/sessions" 2>/dev/null || echo 000)"
  body="$(cat /tmp/cloud-smoke.body 2>/dev/null || true)"
  if [ "$code" = "200" ]; then
    pass "P7 tunneled /api/sessions (HTTP ${code})"
  else
    fail "P7 /api/sessions (HTTP ${code}, body: $(head -c 200 <<<"$body"))"; RC=1
  fi
fi

if [ "$RC" = "0" ]; then
  pass "SMOKE OK — EE control plane + remote bridge chain green on ${EDGE}"
else
  die "SMOKE FAILED"
fi
exit "$RC"
