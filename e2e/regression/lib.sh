#!/usr/bin/env bash
# Shared helpers for the woca functional-regression stages.
# Sourced by stages/*.sh; never executed directly.
#
# Conventions:
#   - A stage is a sequence of checks; every check calls `check`/`ok`/`die`.
#   - Cross-stage facts live in $RUN/state.env (KEY=VALUE lines).
#   - Bash 3.2 compatible (macOS default shell): no mapfile, no assoc arrays.

# ── locations ─────────────────────────────────────────────────────────
REG_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"   # e2e/regression
REPO_ROOT="$(cd "$REG_ROOT/../.." && pwd)"
RUN="$REPO_ROOT/e2e/.runtime/regression"
BIN="$RUN/bin"
HOME_DIR="$RUN/home"          # WOCA_HOME for personal-form runs
WS="$RUN/ws"                  # personal regression workspace
LOGS="$RUN/logs"
STATE="$RUN/state.env"

REG_PORT_PERSONAL=13884        # personal `woca serve`
REG_PORT_FAKEMODEL=13885       # scripted anthropic fake (host)
REG_PORT_FAKEMODEL7=13886      # stage 07's own fake (its request log is asserted)
ENT_COMPOSE_FILE="$REPO_ROOT/deploy/selfhosted/docker-compose.dev.yml"
ENT_ENV_FILE="$REG_ROOT/ent.env"

# Coffer placeholders: ent.env carries coffer://<profile>/<field> values;
# ent_env loads them in memory (fetch+decrypt via the SDK, plaintext never
# written to disk) and exports them for compose interpolation. With an
# explicit --env-file, docker compose (v5) lets the FILE win over the
# process environment — so in placeholder mode ent_compose drops the flag
# and rides the injected environment instead.
ENT_PLACEHOLDER=0
[ -f "$ENT_ENV_FILE" ] && grep -q '^coffer://' "$ENT_ENV_FILE" 2>/dev/null && ENT_PLACEHOLDER=1

ent_env() {
  if [ "$ENT_PLACEHOLDER" = 1 ]; then
    eval "$("$BIN/woca-cofferenv" "$ENT_ENV_FILE")"
  fi
}

# Compose v5 interpolates ONLY from the env-file system (process env is
# ignored, stdin unsupported), so placeholder mode materializes the
# resolved values as a 0600 temp env-file, runs compose, and deletes it
# in the same call — plaintext lives on disk for the duration of one
# compose invocation and nowhere else.
ent_compose() {
  if [ "$ENT_PLACEHOLDER" = 1 ]; then
    local resolved
    resolved=$(mktemp "${TMPDIR:-/tmp}/woca-entenv.XXXXXX")
    chmod 600 "$resolved"
    trap 'rm -f "$resolved"' RETURN
    "$BIN/woca-cofferenv" "$ENT_ENV_FILE" >"$resolved"
    docker compose -f "$ENT_COMPOSE_FILE" --env-file "$resolved" "$@"
  else
    docker compose -f "$ENT_COMPOSE_FILE" --env-file "$ENT_ENV_FILE" "$@"
  fi
}

# The runtime tree must exist before the first ok()/fail() writes the audit
# log — stages and the orchestrator both source this file.
mkdir -p "$BIN" "$HOME_DIR" "$WS" "$LOGS" "$RUN/pids"

# ── output ────────────────────────────────────────────────────────────
_stage=""
_section=""

section() { _section="$1"; printf '\n== %s\n' "$1"; }
stage()   { _stage="$1"; _section=""; printf '\n# stage %s\n' "$1"; }

ok()   { printf '  PASS  %s\n' "${1:-$_section}"; echo "regression.pass $_stage ${1:-$_section}" >>"$RUN/audit.log"; }
fail() { printf '  FAIL  %s\n' "${1:-$_section}"; echo "regression.fail $_stage ${1:-$_section} :: ${2:-}" >>"$RUN/audit.log"; }

# check <name> <cmd...>: runs the command; PASS on zero exit.
check() {
  local name="$1"; shift
  if "$@" >/dev/null 2>&1; then ok "$name"; else fail "$name" "exit $?"; return 1; fi
}

die() { printf '  FATAL %s\n' "$1" >&2; echo "regression.fatal $_stage :: $1" >>"$RUN/audit.log"; exit 1; }

# skip <name> <why>: a check this run leaves out on purpose (an opt-in
# scenario without its environment). Neither pass nor fail.
skip() {
  printf '  SKIP  %s (%s)\n' "${1:-$_section}" "${2:-not configured}"
  echo "regression.skip $_stage ${1:-$_section} :: ${2:-}" >>"$RUN/audit.log"
}

# ── state (cross-stage facts) ─────────────────────────────────────────
state_set() { # key value — last write wins
  grep -v "^$1=" "$STATE" 2>/dev/null >"$STATE.tmp"; mv "$STATE.tmp" "$STATE"; echo "$1=$2" >>"$STATE"
}
state_get() { # key — prints value, empty when missing
  [ -f "$STATE" ] || return 0
  awk -F= -v k="$1" '$1==k{sub(/^[^=]*=/,""); print; exit}' "$STATE"
}

# ── environment ───────────────────────────────────────────────────────
need_cmd() { command -v "$1" >/dev/null 2>&1 || die "missing dependency: $1 (stage $_stage)"; }

port_free() { # port — true when nothing listens
  ! (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
}
wait_port() { # host port timeout_s
  local host="$1" port="$2" t="${3:-60}" i
  for ((i = 0; i < t * 4; i++)); do
    (exec 3<>"/dev/tcp/$host/$port") 2>/dev/null && return 0
    sleep 0.25
  done
  return 1
}
wait_http() { # url timeout_s [expected-status]
  local url="$1" t="${2:-60}" want="${3:-200}" i code
  for ((i = 0; i < t * 2; i++)); do
    code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$url" 2>/dev/null)
    [ "$code" = "$want" ] && return 0
    sleep 0.5
  done
  echo "wait_http: $url never returned $want (last=$code)" >&2
  return 1
}

# ── process registry (pidfiles under $RUN/pids) ───────────────────────
pids="$RUN/pids"
reg_pid() { echo "$2" >"$pids/$1"; }
stop_pid() { # name [signal]
  local f="$pids/$1"
  [ -f "$f" ] || return 0
  local pid; pid="$(cat "$f")"
  kill "${2:-TERM}" "$pid" 2>/dev/null
  for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$pid" 2>/dev/null || break; sleep 0.3; done
  kill -9 "$pid" 2>/dev/null
  rm -f "$f"
}

# ── SSE helpers ───────────────────────────────────────────────────────
# sse_wait <url> <output-file> <grep-pattern> <timeout-s> [curl-extra...]
# Streams the SSE endpoint into output-file until a line matches the
# pattern (the stream keeps running afterwards; it is killed here).
sse_wait() {
  local url="$1" out="$2" pat="$3" t="${4:-90}"; shift 4 || shift $#
  : >"$out"
  curl -sN --max-time "$((t + 30))" "$@" "$url" >"$out" 2>>"$RUN/logs/sse.err" &
  local cpid=$! i
  reg_pid "sse-$cpid" "$cpid" 2>/dev/null || true
  for ((i = 0; i < t * 4; i++)); do
    grep -q -- "$pat" "$out" 2>/dev/null && { kill "$cpid" 2>/dev/null; return 0; }
    sleep 0.25
  done
  kill "$cpid" 2>/dev/null
  return 1
}

# sse_json <file> <event-name> <jq-expr>: extract from the FIRST occurrence
# of `event: <name>` — applies jq to that event's data payload.
sse_json() {
  local file="$1" ev="$2" expr="$3"
  awk -v ev="$ev" '
    $0 == "event: " ev { grab = 1; next }
    grab && /^data: / { sub(/^data: /, ""); print; exit }
  ' "$file" | jq -r "$expr"
}

# sse_last_json <file> <event-name> <jq-expr>: same but the LAST occurrence.
sse_last_json() {
  local file="$1" ev="$2" expr="$3"
  awk -v ev="$ev" '
    $0 == "event: " ev { grab = 1; data = ""; next }
    grab && /^data: / { data = $0; grab = 0; next }
    END { if (data != "") { sub(/^data: /, "", data); print data } }
  ' "$file" | jq -r "$expr"
}

# ── json helpers ──────────────────────────────────────────────────────
jget() { # json key — prints value (string/number)
  printf '%s' "$1" | jq -r "$2 // empty"
}

# ── personal-form harness (stages 07 and 08) ───────────────────────────
# One real `woca serve` on scratch roots, with the scripted fake model on
# its own port (its request log is assertable). State lives in PH_*:
#   PH_ROOT  scratch root        PH_HOME  its WOCA_HOME — and HOME: the
#   personal form files sessions under $HOME/.woca/sessions, not WOCA_HOME
#   PH_WS    its workspace       PH_SESS  its session directory
#   PH_BASE  http base of serve  PH_FAKE  http base of the fake model
#   PH_FAKE_LOG  the fake's request log (one line per request)
#   PH_REAL  1 when REG_REAL_PROVIDER/MODEL/API_KEY name a real provider
REG_RUN_TIMEOUT="${REG_RUN_TIMEOUT:-900}"   # seconds one run may take

# ph_setup <scratch-name> <fake-pid-name> <fake-port>: fresh scratch roots,
# then the fake on its own port (skipped for a real provider).
ph_setup() {
  PH_ROOT="$RUN/$1"
  PH_HOME="$PH_ROOT/home"
  PH_WS="$PH_ROOT/ws"
  PH_SESS="$PH_ROOT/sessions"
  PH_BASE="http://127.0.0.1:$REG_PORT_PERSONAL"
  PH_FAKE_PID="$2"
  PH_FAKE="http://127.0.0.1:$3"
  PH_FAKE_LOG="$LOGS/fakemodel-$1.log"
  PH_BOOT_TAG="$1"   # names the serve logs
  PH_REAL=0
  if [ -n "${REG_REAL_PROVIDER:-}${REG_REAL_MODEL:-}${REG_REAL_API_KEY:-}" ]; then
    PH_REAL=1
    { [ -n "${REG_REAL_PROVIDER:-}" ] && [ -n "${REG_REAL_MODEL:-}" ] && [ -n "${REG_REAL_API_KEY:-}" ]; } \
      || die "a real provider needs REG_REAL_PROVIDER, REG_REAL_MODEL and REG_REAL_API_KEY together"
    case "$REG_REAL_PROVIDER" in
      anthropic | glm | deepseek) ;;
      *) die "REG_REAL_PROVIDER must be anthropic, glm or deepseek" ;;
    esac
  fi
  [ -x "$BIN/woca" ] || die "$BIN/woca is missing — run stage 01 first"
  [ "$PH_REAL" = 1 ] || [ -x "$BIN/reg-fakemodel" ] || die "$BIN/reg-fakemodel is missing — run stage 01 first"
  rm -rf "$PH_ROOT"
  mkdir -p "$PH_HOME" "$PH_WS" "$PH_SESS"
  port_free "$REG_PORT_PERSONAL" || die "port $REG_PORT_PERSONAL busy — a stale serve is running; stop it first"
  if [ "$PH_REAL" = 0 ]; then
    port_free "$3" || die "port $3 busy"
    "$BIN/reg-fakemodel" --addr "127.0.0.1:$3" >"$PH_FAKE_LOG" 2>&1 &
    reg_pid "$PH_FAKE_PID" $!
    disown %1 2>/dev/null
    wait_http "$PH_FAKE/healthz" 20 || die "fake model did not come up (see $PH_FAKE_LOG)"
    ok "model: scripted fake :$3"
  else
    ok "model: $REG_REAL_PROVIDER/$REG_REAL_MODEL (real provider, structural assertions)"
  fi
}

# ph_cleanup: what a stage's EXIT trap runs.
ph_cleanup() { stop_pid personal; stop_pid "$PH_FAKE_PID"; }

# ph_start_serve <boot-name> [flag...]: the serve on the harness roots, cwd
# = the workspace. The browser stays closed: a tab of the chat UI would file
# its own empty session in the store under test.
ph_start_serve() {
  local boot="$1"; shift
  port_free "$REG_PORT_PERSONAL" || die "port $REG_PORT_PERSONAL busy"
  (cd "$PH_WS" && HOME="$PH_HOME" WOCA_HOME="$PH_HOME" WOCA_SESSION_DIR="$PH_SESS" \
    exec "$BIN/woca" serve --no-browser --addr "127.0.0.1:$REG_PORT_PERSONAL" "$@") \
    >"$LOGS/personal-serve-$PH_BOOT_TAG-$boot.log" 2>&1 &
  reg_pid personal $!
  disown %1 2>/dev/null
  wait_http "$PH_BASE/api/settings" 40 || die "woca serve did not come up (see $LOGS/personal-serve-$PH_BOOT_TAG-$boot.log)"
}

ph_stop_serve() { stop_pid personal; }

# ph_status <path> [curl args...]: the HTTP status of a request.
ph_status() {
  local path="$1"; shift
  curl -s -o /dev/null -w '%{http_code}' "$@" "$PH_BASE$path"
}

# ph_json <path> [curl args...] | jq: GET <path>, body piped to jq -r.
ph_json() {
  local path="$1"; shift
  curl -s "$@" "$PH_BASE$path"
}

# ph_configure <model>: provider settings through PUT /api/settings. The key
# travels on stdin, never on a command line.
ph_configure() {
  local body code
  if [ "$PH_REAL" = 1 ]; then
    body=$(jq -n --arg p "$REG_REAL_PROVIDER" --arg m "$1" --arg key "$REG_REAL_API_KEY" \
      --arg kn "${REG_REAL_PROVIDER}_api_key" --arg bn "${REG_REAL_PROVIDER}_base_url" \
      --arg base "${REG_REAL_BASE_URL:-}" \
      '{provider:$p, model:$m} + {($kn):$key} + (if $base == "" then {} else {($bn):$base} end)')
  else
    body=$(jq -n --arg m "$1" --arg base "$PH_FAKE" \
      '{provider:"anthropic", model:$m, anthropic_api_key:"reg-dummy-key", anthropic_base_url:$base}')
  fi
  code=$(printf '%s' "$body" | curl -s -o /dev/null -w '%{http_code}' -X PUT "$PH_BASE/api/settings" \
    -H 'Content-Type: application/json' --data-binary @-)
  [ "$code" = "200" ] || die "PUT /api/settings (model $1) -> $code"
}

# ph_configure_glm <model>: the same, through the GLM provider slot (GLM rides
# the Anthropic-compatible endpoint, so the fake answers it too). Only the
# GLM slot names thinking-capable models.
ph_configure_glm() {
  local body code
  body=$(jq -n --arg m "$1" --arg base "$PH_FAKE" \
    '{provider:"glm", model:$m, glm_api_key:"reg-dummy-key", glm_base_url:$base}')
  code=$(printf '%s' "$body" | curl -s -o /dev/null -w '%{http_code}' -X PUT "$PH_BASE/api/settings" \
    -H 'Content-Type: application/json' --data-binary @-)
  [ "$code" = "200" ] || die "PUT /api/settings (glm model $1) -> $code"
}

# ph_prompt_file <path> <text>: a prompt file (no trailing newline).
ph_prompt_file() { printf '%s' "$2" >"$1"; }

# ph_prompt_words <path> <label> <words>: a prompt of roughly <words> tokens
# (the token estimate counts a word as one token).
ph_prompt_words() {
  { printf '%s: ' "$2"
    yes "alpha bravo charlie delta echo foxtrot golf hotel india juliet" | head -n $(($3 / 10)) | tr '\n' ' '
  } >"$1"
}

# ph_new_session: creates a session in the harness workspace; prints its id.
ph_new_session() {
  curl -s -X POST "$PH_BASE/api/sessions" -H 'Content-Type: application/json' \
    -d '{"workspace":"'"$PH_WS"'"}' | jq -r '.session_id // empty'
}

# ph_run_post <json-body>: POST /api/runs with a JSON body; prints the reply
# JSON (run_id, session_id, state, queue_position).
ph_run_post() {
  printf '%s' "$1" | curl -s -X POST "$PH_BASE/api/runs" -H 'Content-Type: application/json' \
    --data-binary @-
}

# ph_run_start <sid> <prompt>: POST /api/runs for the session with the
# prompt; prints the reply JSON.
ph_run_start() {
  ph_run_post "$(jq -n --arg sid "$1" --arg ws "$PH_WS" --arg p "$2" \
    '{session_id:$sid, workspace:$ws, prompt:$p}')"
}

# ph_wait_run <run-id> <sse-file>: captures a run's event stream until the
# terminal event (a late connection replays from the first event). Prints the
# run id; fails on an error event or a timeout.
ph_wait_run() {
  local rid="$1" sse="$2" i
  : >"$sse"
  curl -sN --max-time "$((REG_RUN_TIMEOUT + 30))" "$PH_BASE/api/runs/$rid/events" >"$sse" 2>>"$RUN/logs/sse.err" &
  local cpid=$!
  for ((i = 0; i < REG_RUN_TIMEOUT * 2; i++)); do
    if grep -q '^event: done' "$sse" 2>/dev/null; then kill "$cpid" 2>/dev/null; echo "$rid"; return 0; fi
    if grep -q '^event: error' "$sse" 2>/dev/null; then
      kill "$cpid" 2>/dev/null
      echo "run $rid errored: $(sse_last_json "$sse" error '.message // .')" >&2
      return 1
    fi
    sleep 0.5
  done
  kill "$cpid" 2>/dev/null
  echo "run $rid did not finish within ${REG_RUN_TIMEOUT}s (last events: $(grep '^event:' "$sse" | tail -3 | tr '\n' ' '))" >&2
  return 1
}

# ph_run_capture <sid> <prompt-file> <sse-file>: posts one run, then
# ph_wait_run on it.
ph_run_capture() {
  local sid="$1" pfile="$2" sse="$3" rid body
  body=$(jq -n --arg sid "$sid" --arg ws "$PH_WS" --rawfile p "$pfile" \
    '{session_id:$sid, workspace:$ws, prompt:$p}')
  rid=$(ph_run_post "$body" | jq -r '.run_id // empty')
  [ -n "$rid" ] || { echo "POST /api/runs gave no run_id" >&2; return 1; }
  ph_wait_run "$rid" "$sse"
}

# ph_assert <method> <path> <want-status> [curl args...]: the response body on
# stdout; dies when the status differs.
ph_assert() {
  local method="$1" path="$2" want="$3" out code
  shift 3
  out=$(curl -s -X "$method" -w '\n%{http_code}' "$@" "$PH_BASE$path")
  code=$(printf '%s' "$out" | tail -n 1)
  [ "$code" = "$want" ] \
    || die "$method $path -> $code (want $want): $(printf '%s' "$out" | sed '$d' | cut -c1-240)"
  printf '%s' "$out" | sed '$d'
}

# ph_urlencode <text>: percent-encoded for a query string.
ph_urlencode() { printf '%s' "$1" | jq -sRr @uri; }

# ph_wait_sse <file> <pattern> <timeout-s>: true once the captured stream
# holds a line matching the pattern.
ph_wait_sse() {
  local file="$1" pat="$2" t="$3" i
  for ((i = 0; i < t * 4; i++)); do
    grep -q -- "$pat" "$file" 2>/dev/null && return 0
    sleep 0.25
  done
  return 1
}

# ph_capture <path> <sse-file>: streams an SSE endpoint into the file in the
# background; prints the curl pid (the caller kills it).
ph_capture() {
  : >"$2"
  curl -sN --max-time "$((REG_RUN_TIMEOUT + 30))" "$PH_BASE$1" >"$2" 2>>"$RUN/logs/sse.err" &
  echo $!
}

# ph_session_json <sid> <jq-expr>: GET /api/sessions/{sid} through jq.
ph_session_json() { curl -s "$PH_BASE/api/sessions/$1" | jq -r "$2"; }

ph_session_title() { curl -s "$PH_BASE/api/sessions" | jq -r --arg id "$1" '.[] | select(.id == $id) | .title // empty'; }

ph_last_ai() { ph_session_json "$1" '[.messages[] | select(.role == "ai") | .content] | last // empty'; }

ph_session_shape() { ph_session_json "$1" '.messages | map(.role + ":" + (.content[:24] | gsub("\n"; " "))) | join(" | ")'; }

# ph_opens_with_summary <sid>: true when the transcript opens with the
# compaction summary and the kept context opens with a user message (the
# cut lands on a turn boundary).
ph_opens_with_summary() {
  curl -s "$PH_BASE/api/sessions/$1" | jq -e '
    (.messages | length) > 1
    and .messages[0].role == "system"
    and (.messages[0].content | startswith("<summary of earlier conversation>"))
    and .messages[1].role == "human"' >/dev/null 2>&1
}
