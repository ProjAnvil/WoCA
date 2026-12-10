#!/usr/bin/env bash
# Tear the compose groups down on both hosts (best effort — the cloud
# resources themselves go away with `terraform destroy`, which is the
# authoritative cleanup).

set -euo pipefail
. "$(dirname "$0")/lib.sh"

USER_="${1:?usage: teardown.sh USER EDGE_HOST BRIDGE_HOST KEY}"
EDGE_="${2:?}"
BRIDGE_="${3:?}"
KEY_="${4:?}"

log "compose down on the bridge host…"
sshj "$USER_" "$BRIDGE_" "$KEY_" "${USER_}@${EDGE_}" \
  'cd ~/woca/deploy/selfhosted && sudo docker compose -f docker-compose.edge-bridge.yml -p woca-bridge-cloud down -v 2>/dev/null || true'

log "compose down on the edge host…"
sshx "$USER_" "$EDGE_" "$KEY_" \
  'cd ~/woca/deploy/selfhosted && sudo docker compose -f docker-compose.edge.yml -p woca-edge-cloud down -v 2>/dev/null || true'

pass "compose groups down (instances/volumes still need terraform destroy)"
