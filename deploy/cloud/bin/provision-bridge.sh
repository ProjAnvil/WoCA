#!/usr/bin/env bash
# Provision the bridge host with the docker-compose.edge-bridge.yml group
# — the NAT-hidden side: the bridge registers outbound against the edge
# entry with a one-time enrollment token.
#
# Usage:
#   provision-bridge.sh USER BRIDGE_HOST KEY EDGE_JUMP EDGE_URL TOKEN
#     EDGE_JUMP   USER@EDGE_HOST (the ssh -J jump; the bridge host has no
#                 public address)
#     EDGE_URL    http://<edge public ip>:8443
#     TOKEN       woca_enroll_… from the ops console

set -euo pipefail
. "$(dirname "$0")/lib.sh"

USER_="${1:?usage: provision-bridge.sh USER BRIDGE_HOST KEY EDGE_JUMP EDGE_URL TOKEN}"
HOST_="${2:?}"
KEY_="${3:?}"
JUMP_="${4:?}"
EDGE_URL_="${5:?}"
TOKEN_="${6:?}"

[ -f "$REPO_ROOT/build/dist/woca-bridge.tar.gz" ] || die "build/dist/woca-bridge.tar.gz missing — run: make dist-linux"

wait_ssh "$USER_" "$HOST_" "$KEY_" "$JUMP_"

# ProxyCommand (not -J): the jump child ssh must carry the full option
# set, or host-key verification fails in BatchMode (see lib.sh).
BRIDGE_RSYNC_SSH="ssh -i $KEY_ -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ProxyCommand=\"ssh -i $KEY_ -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=15 -W %h:%p $JUMP_\""

log "syncing payload to ${USER_}@${HOST_} (via ${JUMP_})…"
sshj "$USER_" "$HOST_" "$KEY_" "$JUMP_" 'mkdir -p ~/woca/build/dist ~/woca/deploy/selfhosted ~/woca/edge-workspace'
rsync -az -e "$BRIDGE_RSYNC_SSH" \
  --files-from <(printf '%s\n' Dockerfile woca-bridge.tar.gz) \
  "$REPO_ROOT/build/dist/" "${USER_}@${HOST_}:~/woca/build/dist/"
rsync -az -e "$BRIDGE_RSYNC_SSH" \
  "$REPO_ROOT/deploy/selfhosted/docker-compose.edge-bridge.yml" \
  "${USER_}@${HOST_}:~/woca/deploy/selfhosted/"

log "writing .env…"
sshj "$USER_" "$HOST_" "$KEY_" "$JUMP_" "cat > ~/woca/deploy/selfhosted/.env && chmod 600 ~/woca/deploy/selfhosted/.env" <<EOF
EDGE_URL=${EDGE_URL_}
EDGE_ENROLL_TOKEN=${TOKEN_}
EDGE_BRIDGE_PORT=3490
EDGE_WORKSPACE_DIR=/home/${USER_}/woca/edge-workspace
EOF

log "docker compose up (enrolls on first boot)…"
sshj "$USER_" "$HOST_" "$KEY_" "$JUMP_" \
  "cd ~/woca/deploy/selfhosted && sudo docker compose -f docker-compose.edge-bridge.yml -p woca-bridge-cloud up -d --build"

pass "bridge group started (outbound enrollment to ${EDGE_URL_})"
