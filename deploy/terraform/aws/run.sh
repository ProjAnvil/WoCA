#!/usr/bin/env bash
# Edge-bridge lab run book for the merged terraform tree: drives the
# enable_edgebridge profile (enable_full=false) plus the generic
# deployment scripts in deploy/cloud/bin.
#
#   run.sh up       terraform apply (lab profile) → dist tars →
#                   provision edge → mint credentials → provision bridge
#   run.sh test     the smoke chain against the public edge entry
#   run.sh down     compose down + terraform destroy (everything goes)
#   run.sh outputs  the addresses/secrets of the running stack
#
# Env:
#   ADMIN_CIDR   SSH allow-list (default: this machine's current IP /32)
#   SKIP_DIST=1  don't (re)build the linux role packages
#   SKIP_APPLY=1 up-phase only provisions (infra already applied)

set -euo pipefail
. "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../cloud/bin" && pwd)/lib.sh"

TF_DIR="$REPO_ROOT/deploy/terraform/aws"
LAB_VARS=(-var 'enable_full=false' -var 'enable_edgebridge=true')

tf() { (cd "$TF_DIR" && terraform "$@"); }

admin_cidr() {
  if [ -n "${ADMIN_CIDR:-}" ]; then echo "$ADMIN_CIDR"; return; fi
  local ip
  ip="$(curl -sS -m 8 https://checkip.amazonaws.com || true)"
  [ -n "$ip" ] || die "cannot determine the admin CIDR — set ADMIN_CIDR=<ip>/32"
  echo "${ip}/32"
}

ensure_dist() {
  [ "${SKIP_DIST:-0}" = "1" ] && return 0
  local need=0 r
  for r in woca-scheduler woca-ops woca-config woca-tenant woca-edge woca-bridge; do
    [ -f "build/dist/${r}.tar.gz" ] || need=1
  done
  if [ "$need" = "1" ]; then
    log "building linux role packages (make dist-linux)…"
    make dist-linux
  else
    log "dist packages present (set SKIP_DIST=1 to skip this check)"
  fi
}

lab_output() { tf output -raw "$1"; }

# Outputs may carry paths relative to the terraform dir; run.sh works
# from the repo root.
resolve_path() {
  case "$1" in /*) echo "$1" ;; *) echo "$TF_DIR/$1" ;; esac
}

phase_up() {
  if [ "${SKIP_APPLY:-0}" != "1" ]; then
    log "terraform apply (edgebridge lab profile)…"
    tf init -input=false >/dev/null
    tf apply -auto-approve -input=false "${LAB_VARS[@]}" -var "admin_cidr=$(admin_cidr)"
  fi

  local edge bridge keypath
  edge="$(lab_output edgebridge_edge_ip)"
  bridge="$(lab_output edgebridge_bridge_ip)"
  keypath="$(resolve_path "$(lab_output edgebridge_ssh_key_path)")"
  export WOCA_PG_PASSWORD="$(lab_output edgebridge_pg_password)"
  export WOCA_CONSOLE_USER="$(lab_output edgebridge_console_user)"
  export WOCA_CONSOLE_PASSWORD="$(lab_output edgebridge_console_password)"

  ensure_dist

  deploy/cloud/bin/provision-edge.sh ec2-user "$edge" "$keypath"
  deploy/cloud/bin/mint.sh ec2-user "$edge" "$keypath"

  local token edge_url="http://${edge}:8443"
  token="$(cat "$SECRETS_DIR/enroll.token")"
  deploy/cloud/bin/provision-bridge.sh ec2-user "$bridge" "$keypath" \
    "ec2-user@${edge}" "$edge_url" "$token"

  log ""
  log "lab up:"
  log "  edge entry : ${edge_url}"
  log "  ops console: ssh -i ${keypath} -L 19091:127.0.0.1:9091 ec2-user@${edge} → http://127.0.0.1:19091 (${WOCA_CONSOLE_USER})"
  log "  smoke      : make cloud-aws-test"
}

phase_test() {
  local edge
  edge="$(lab_output edgebridge_edge_ip)"
  [ -f "$SECRETS_DIR/tenant.key" ] || die "no tenant key minted — run the up phase first"
  deploy/cloud/bin/smoke.sh "http://${edge}:8443" "$SECRETS_DIR/tenant.key"
}

phase_down() {
  local edge bridge keypath rc=0
  edge="$(tf output -raw edgebridge_edge_ip 2>/dev/null || true)"
  if [ -n "$edge" ]; then
    bridge="$(tf output -raw edgebridge_bridge_ip 2>/dev/null || true)"
    keypath="$(resolve_path "$(tf output -raw edgebridge_ssh_key_path 2>/dev/null || true)")"
    if [ -n "$bridge" ] && [ -n "$keypath" ] && [ "$keypath" != "(var.key_name in use)" ]; then
      deploy/cloud/bin/teardown.sh ec2-user "$edge" "$bridge" "$keypath" || rc=1
    fi
  fi
  log "terraform destroy (lab profile)…"
  tf destroy -auto-approve -input=false "${LAB_VARS[@]}" -var "admin_cidr=$(admin_cidr)"
  rm -f "$SECRETS_DIR"/enroll.token "$SECRETS_DIR"/tenant.key "$SECRETS_DIR"/mint.cookies
  pass "lab destroyed (verify: aws ec2 describe-vpcs — the woca-private VPC is gone)"
  exit "$rc"
}

phase_outputs() {
  tf output
}

case "${1:?usage: run.sh up|test|down|outputs}" in
  up)      phase_up ;;
  test)    phase_test ;;
  down)    phase_down ;;
  outputs) phase_outputs ;;
  *) die "unknown phase: $1" ;;
esac
