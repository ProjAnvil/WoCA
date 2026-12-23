#!/usr/bin/env bash
# Deletes every profile entry (kv + meta) from the Coffer vault repo.
# Destructive by design: run it only when starting the vault from scratch.
# Requires: gh (authenticated) — the token doubles as COFFER_TOKEN.
set -euo pipefail
cd "$(dirname "$0")/../.."

repo=$(awk '/^repo:/ {print $2; exit}' ~/.config/coffer/config.yaml)
: "${repo:?no repo in ~/.config/coffer/config.yaml}"

echo "vault: ${repo}"
echo "deleting:"
files=$(gh api "repos/${repo}/contents/" --jq '.[].name' | grep -E '\.(coffer|meta)$' || true)
if [ -z "$files" ]; then
  echo "(vault already empty)"
  exit 0
fi
count=0
for f in $files; do
  echo "  ${f}"
done
for f in $files; do
  sha=$(gh api "repos/${repo}/contents/${f}" --jq '.sha')
  gh api -X DELETE "repos/${repo}/contents/${f}" \
    -f message="coffer: reset — remove ${f}" -f sha="${sha}" >/dev/null
  count=$((count + 1))
done
echo "deleted ${count} entries"
