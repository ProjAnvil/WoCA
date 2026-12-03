#!/usr/bin/env bash
# Shared helpers for the cloud test harness. Cloud-agnostic: every
# script talks to plain SSH hosts and HTTP endpoints — the cloud-specific
# layer (deploy/cloud/aws) only supplies addresses and credentials.
#
# All scripts run from the repo root.

set -euo pipefail

CLOUD_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_ROOT="$(cd "$CLOUD_DIR/../.." && pwd)"
SECRETS_DIR="${CLOUD_DIR}/.secrets"
mkdir -p "$SECRETS_DIR"

log()  { printf '\033[1;34m[cloud]\033[0m %s\n' "$*" >&2; }
pass() { printf '\033[1;32m[PASS]\033[0m %s\n' "$*" >&2; }
fail() { printf '\033[1;31m[FAIL]\033[0m %s\n' "$*" >&2; }
die()  { fail "$*"; exit 1; }

# The -o options do NOT propagate into a -J (ProxyJump) child ssh, which
# then fails host-key verification in BatchMode — so jump connections are
# expressed as an explicit ProxyCommand that carries the full option set.
jump_pc() { # KEY JUMP → prints the ProxyCommand value
  printf 'ssh -i %s -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=15 -W %%h:%%p %s' "$1" "$2"
}

# wait_ssh USER HOST KEY [JUMP] — SSH answers AND cloud-init finished.
wait_ssh() {
  local user="$1" host="$2" key="$3" jump="${4:-}"
  local pc=()
  [ -n "$jump" ] && pc=(-o ProxyCommand="$(jump_pc "$key" "$jump")")
  log "waiting for ssh ${user}@${host} (cloud-init)…"
  for _ in $(seq 1 60); do
    # shellcheck disable=SC2068 — ${a[@]+…} keeps empty-array expansion
    # safe under set -u on macOS's bash 3.2.
    if ssh -i "$key" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o ConnectTimeout=5 -o BatchMode=yes ${pc[@]+"${pc[@]}"} \
        "${user}@${host}" 'cloud-init status --wait >/dev/null 2>&1 || true; echo ok' \
        >/dev/null 2>&1; then
      log "ssh ready: ${user}@${host}"
      return 0
    fi
    sleep 5
  done
  die "ssh never became ready on ${host}"
}

# sshx — direct ssh (USER HOST KEY CMD...).
sshx() {
  local user="$1" host="$2" key="$3"; shift 3
  ssh -i "$key" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
      -o LogLevel=ERROR "${user}@${host}" "$@"
}

# sshj — ssh through a jump host (USER HOST KEY JUMP CMD...).
sshj() {
  local user="$1" host="$2" key="$3" jump="$4"; shift 4
  ssh -i "$key" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
      -o LogLevel=ERROR -o ProxyCommand="$(jump_pc "$key" "$jump")" \
      "${user}@${host}" "$@"
}

# wait_http URL TIMEOUT_S GREP — poll until curl returns 200 and the
# body matches GREP (plain string, grep -i).
wait_http() {
  local url="$1" timeout="$2" want="${3:-}"
  local deadline=$(( $(date +%s) + timeout )) body
  log "waiting for ${url} …"
  while [ "$(date +%s)" -lt "$deadline" ]; do
    body="$(curl -sS -m 20 -w '\n%{http_code}' "$url" 2>/dev/null || true)"
    local code="${body##*$'\n'}"
    body="${body%$'\n'*}"
    if [ "$code" = "200" ] && { [ -z "$want" ] || grep -qi "$want" <<<"$body"; }; then
      return 0
    fi
    sleep 5
  done
  die "timeout waiting for ${url}"
}

# json_field JSON KEY — minimal extraction without jq dependency on the
# caller side (jq is used when available).
json_field() {
  if command -v jq >/dev/null 2>&1; then
    jq -r ".$2 // empty" <<<"$1"
  else
    sed -n "s/.*\"$2\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" <<<"$1" | head -1
  fi
}
