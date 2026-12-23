#!/usr/bin/env bash
# Rewrites one .env file's values as Coffer expressions:
#   KEY=value  ->  KEY=${coffer:KEY}
# (single-segment key = the profile pinned by coffer.yaml beside the env
# file; the SDK also accepts explicit ${coffer:<profile>.<KEY>} forms).
# The plaintext original is kept beside it as <file>.plain. Idempotent:
# already-rewritten lines pass through unchanged.
set -euo pipefail
cd "$(dirname "$0")/../.."

envfile=${1:?usage: rewrite-env.sh <envfile> <profile>}
profile=${2:?usage: rewrite-env.sh <envfile> <profile>}
[ -f "$envfile" ] || { echo "no such file: $envfile" >&2; exit 1; }

if ! grep -q '${coffer:' "$envfile"; then
  cp "$envfile" "${envfile}.plain"
fi

awk -v profile="$profile" '
  /^[A-Za-z_][A-Za-z_0-9]*=/ {
    key = substr($0, 1, index($0, "=") - 1)
    print key "=${coffer:" key "}"
    next
  }
  { print }
' "$envfile" > "${envfile}.tmp" && mv "${envfile}.tmp" "$envfile"
echo "rewrote ${envfile} (${profile}); plaintext backup: ${envfile}.plain"
