#!/usr/bin/env bash
# Provision the edge/control-plane host with the docker-compose.edge.yml
# group (pg + nacos + server + ops + config + edge).
#
# Cloud-agnostic: takes an SSH target and a key. Layout on the host
# mirrors the repo so the compose file's relative build context
# (../../build/dist) resolves:
#
#   ~/woca/build/dist/{Dockerfile,<role>.tar.gz}
#   ~/woca/deploy/selfhosted/{docker-compose.edge.yml,.env}
#
# Usage:
#   provision-edge.sh USER HOST KEY
# Env: WOCA_PG_PASSWORD WOCA_CONSOLE_USER WOCA_CONSOLE_PASSWORD
#      EDGE_PUBLIC_PORT (default 8443)

set -euo pipefail
. "$(dirname "$0")/lib.sh"

USER_="${1:?usage: provision-edge.sh USER HOST KEY}"
HOST_="${2:?}"
KEY_="${3:?}"
PORT="${EDGE_PUBLIC_PORT:-8443}"
SSH_USER_HOST="${USER_}@${HOST_}"

: "${WOCA_PG_PASSWORD:?WOCA_PG_PASSWORD must come from the stack outputs}"
: "${WOCA_CONSOLE_USER:?WOCA_CONSOLE_USER must come from the stack outputs}"
: "${WOCA_CONSOLE_PASSWORD:?WOCA_CONSOLE_PASSWORD must come from the stack outputs}"

# ── payload: the five roles the edge group builds ──────────────────────────
ROLES=(woca-scheduler woca-ops woca-config woca-tenant woca-edge)
for r in "${ROLES[@]}"; do
  [ -f "$REPO_ROOT/build/dist/${r}.tar.gz" ] || die "build/dist/${r}.tar.gz missing — run: make dist-linux"
done

wait_ssh "$USER_" "$HOST_" "$KEY_"

log "syncing payload to ${SSH_USER_HOST}…"
sshx "$USER_" "$HOST_" "$KEY_" 'mkdir -p ~/woca/build/dist ~/woca/deploy/selfhosted'
rsync -az -e "ssh -i $KEY_ -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR" \
  --files-from <(printf '%s\n' Dockerfile "${ROLES[@]/%/.tar.gz}") \
  "$REPO_ROOT/build/dist/" "${SSH_USER_HOST}:~/woca/build/dist/"
rsync -az -e "ssh -i $KEY_ -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR" \
  "$REPO_ROOT/deploy/selfhosted/docker-compose.edge.yml" \
  "${SSH_USER_HOST}:~/woca/deploy/selfhosted/"

log "writing .env (secrets stay on the host, mode 0600)…"
sshx "$USER_" "$HOST_" "$KEY_" "cat > ~/woca/deploy/selfhosted/.env && chmod 600 ~/woca/deploy/selfhosted/.env" <<EOF
WOCA_PG_PASSWORD=${WOCA_PG_PASSWORD}
WOCA_CONSOLE_USER=${WOCA_CONSOLE_USER}
WOCA_CONSOLE_PASSWORD=${WOCA_CONSOLE_PASSWORD}
EDGE_PUBLIC_PORT=${PORT}
EOF

log "docker compose up (builds the role images on the host)…"
sshx "$USER_" "$HOST_" "$KEY_" \
  "cd ~/woca/deploy/selfhosted && sudo docker compose -f docker-compose.edge.yml -p woca-edge-cloud up -d --build"

log "edge group up: waiting for the published entry :${PORT}…"
wait_http "http://${HOST_}:${PORT}/api/health" 300
pass "edge control plane healthy at http://${HOST_}:${PORT}"
