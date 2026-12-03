#!/usr/bin/env bash
# Mint credentials on the running control plane through the ops console:
# one-time enrollment token + one tenant-admin key. The consoles are
# loopback-published (dev posture), so this opens an SSH tunnel to the
# edge host first — the operator equivalent of browsing 127.0.0.1:9091.
#
# Usage:
#   mint.sh USER HOST KEY
# Env:  WOCA_CONSOLE_USER WOCA_CONSOLE_PASSWORD (empty = open console)
# Writes: deploy/cloud/.secrets/{enroll.token,tenant.key}

set -euo pipefail
. "$(dirname "$0")/lib.sh"

USER_="${1:?usage: mint.sh USER HOST KEY}"
HOST_="${2:?}"
KEY_="${3:?}"

LOCAL_PORT="${MINT_LOCAL_PORT:-19091}"
BASE="http://127.0.0.1:${LOCAL_PORT}"
JAR="$SECRETS_DIR/mint.cookies"; : > "$JAR"; chmod 600 "$JAR"

# ── tunnel: local 19091 → the server container's :8090 listener ────────────
# The compose file publishes the ops console on the host loopback
# (127.0.0.1:9091), but this docker-on-AL2023 never binds loopback
# publishes; tunnel straight to the server container instead (same
# listener the netlab e2e drives, pageless management API).
SERVER_IP="$(sshx "$USER_" "$HOST_" "$KEY_" \
  "sudo docker inspect woca-edge-dev-server --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}'")"
[ -n "$SERVER_IP" ] || die "cannot resolve the server container IP on ${HOST_}"
log "opening tunnel 127.0.0.1:${LOCAL_PORT} → ${SERVER_IP}:8090…"
ssh -i "$KEY_" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
    -o ExitOnForwardFailure=yes -f -N -L "${LOCAL_PORT}:${SERVER_IP}:8090" \
    "${USER_}@${HOST_}"
TUNNEL_PID="$(pgrep -f "ssh .*-L ${LOCAL_PORT}:${SERVER_IP}:8090 .*${HOST_}" | head -1 || true)"
trap '[ -n "$TUNNEL_PID" ] && kill "$TUNNEL_PID" 2>/dev/null || true' EXIT

# The ops facade proxies the server's :8090 listener; a 502 means the
# upstream role is still warming up. Wait for a real 200 (the gated
# console still answers /api/health unauthenticated), bounded.
mint_deadline=$(( $(date +%s) + 180 ))
until [ "$(curl -sS -m 5 -o /dev/null -w '%{http_code}' "$BASE/api/health" 2>/dev/null || echo 000)" = "200" ]; do
  [ "$(date +%s)" -ge "$mint_deadline" ] && die "ops console never became healthy through the tunnel"
  sleep 2
done

# ── console sign-in (only when the gate is configured) ─────────────────────
if [ -n "${WOCA_CONSOLE_USER:-}" ] && [ -n "${WOCA_CONSOLE_PASSWORD:-}" ]; then
  log "console login (${WOCA_CONSOLE_USER})…"
  code="$(curl -sS -m 15 -c "$JAR" -o /dev/null -w '%{http_code}' \
    -H 'Content-Type: application/json' \
    -d "{\"username\":\"${WOCA_CONSOLE_USER}\",\"password\":\"${WOCA_CONSOLE_PASSWORD}\"}" \
    "$BASE/api/console/login")"
  [ "$code" = "200" ] || die "console login failed: HTTP $code"
fi

# ── enrollment token (one-time, 12h) ────────────────────────────────────────
log "issuing enrollment token…"
raw="$(curl -sS -m 15 -b "$JAR" -X POST -H 'Content-Type: application/json' -d '' "$BASE/api/gw/enrollments")"
token="$(json_field "$raw" enrollment_token)"
[ -n "$token" ] || die "no enrollment_token in: $raw"
printf '%s' "$token" > "$SECRETS_DIR/enroll.token"; chmod 600 "$SECRETS_DIR/enroll.token"

# ── tenant-admin key (shown exactly once) ───────────────────────────────────
log "issuing tenant-admin key…"
raw="$(curl -sS -m 15 -b "$JAR" -X POST -H 'Content-Type: application/json' \
  -d '{"remark":"cloud-test","role":"tenant-admin"}' "$BASE/api/tenant/users")"
key="$(json_field "$raw" key)"
[ -n "$key" ] || die "no key in: $raw"
printf '%s' "$key" > "$SECRETS_DIR/tenant.key"; chmod 600 "$SECRETS_DIR/tenant.key"

pass "enroll token: ${token:0:14}…  tenant key: ${key:0:10}…  (deploy/cloud/.secrets/)"
