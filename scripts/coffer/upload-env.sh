#!/usr/bin/env bash
# Uploads one .env file into the Coffer vault as a single profile with
# free-form fields (one field per env var). Values travel from the file to
# coffer's stdin through a pipe — never echoed, never written anywhere.
#
#   scripts/coffer/upload-env.sh e2e/regression/ent.env woca-e2e-ent
#
# Writes <envfile-dir>/coffer.yaml pinning the vault commit on success.
# Requires: gh (authenticated); the rebuilt coffer CLI with --fields.
set -euo pipefail
cd "$(dirname "$0")/../.."

envfile=${1:?usage: upload-env.sh <envfile> <profile>}
profile=${2:?usage: upload-env.sh <envfile> <profile>}
[ -f "$envfile" ] || { echo "no such file: $envfile" >&2; exit 1; }

repo=$(awk '/^repo:/ {print $2; exit}' ~/.config/coffer/config.yaml)
export COFFER_TOKEN
COFFER_TOKEN=$(gh auth token)

# Field list in file order; values in the same order.
keys=$(grep -E '^[A-Za-z_][A-Za-z_0-9]*=' "$envfile" | cut -d= -f1)
[ -n "$keys" ] || { echo "no keys in $envfile" >&2; exit 1; }
fields=$(echo "$keys" | paste -sd, -)
n=$(echo "$keys" | wc -l | tr -d ' ')
echo "uploading ${envfile} -> profile ${profile} (${n} fields)"

# Pipe: profile name, then one value per line, in field order. The values
# are read straight from the env file — no shell expansion, no logging.
{
  echo "$profile"
  grep -E '^[A-Za-z_][A-Za-z_0-9]*=' "$envfile" | cut -d= -f2-
} | coffer add --no-tui --fields "$fields"

head=$(gh api "repos/${repo}/commits/main" --jq '.sha')
dir=$(dirname "$envfile")
cat > "$dir/coffer.yaml" <<YAML
profile: ${profile}
repo: ${repo}
commit: ${head}
YAML
echo "pinned ${dir}/coffer.yaml at ${head}"
