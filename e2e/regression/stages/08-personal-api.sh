#!/usr/bin/env bash
# Stage 08 — the personal form's HTTP surface beyond chat, black-box on the
# real `woca serve` binary with the scripted fake model (nothing here needs
# the network):
#   liveness, SPA fallback · agent controls (state, thinking level, quota,
#   stats, model presets) · sessions (list, delete) · run lifecycle (queueing
#   behind a busy session, cancel, SSE replay, steering, the global stream) ·
#   a denied approval · server-side commands (/undo, /redo) and the changes
#   review · truncation · workspace tree and file preview · the folder
#   browser · goal mode · the activity surface (background shell, scheduled
#   prompt, background task) · /btw · claude-env import · web-search
#   settings · memory · relay status · plugin install errors.
set -u
source "$(dirname "$0")/../lib.sh"
stage "08-personal-api"
cd "$REPO_ROOT"

section "prerequisites"
ph_setup p8 fakemodel "$REG_PORT_FAKEMODEL"
trap ph_cleanup EXIT
P8="$PH_ROOT"
JSON='Content-Type: application/json'

# Seeded before the serve boots: the claude-env import reads $HOME/.claude,
# the workspace tree and the folder browser read the workspace.
mkdir -p "$PH_HOME/.claude/skills/reg-claude-skill" "$PH_WS/src"
printf -- '---\nname: reg-claude-skill\ndescription: Regression skill imported from ~/.claude\n---\n\nDo what is asked.\n' \
  >"$PH_HOME/.claude/skills/reg-claude-skill/SKILL.md"
printf '{"mcpServers":{"regmcp":{"command":"true"}}}\n' >"$PH_HOME/.claude.json"
printf '# Regression workspace\n\nhello from the tree\n' >"$PH_WS/README.md"
printf 'package main\n\nfunc main() {}\n' >"$PH_WS/src/main.go"
printf '\x00\x01binary' >"$PH_WS/blob.bin"
ok "seeded ~/.claude (one skill, one MCP server) and the workspace (README.md, src/main.go, blob.bin)"

ph_start_serve boot1
ph_configure fake-claude
ph_assert POST /api/agent/permissions 200 -H "$JSON" -d '{"mode":"bypassPermissions"}' >/dev/null
ok "woca serve up; model = scripted fake; permission mode = bypassPermissions"

# ── helpers ───────────────────────────────────────────────────────────
new_sid() {
  local s
  s=$(ph_new_session)
  [ -n "$s" ] || die "session create failed"
  echo "$s"
}
# run_text <sid> <text> <sse>: one run with a literal prompt.
run_text() {
  ph_prompt_file "$P8/prompt.txt" "$2"
  ph_run_capture "$1" "$P8/prompt.txt" "$3" >/dev/null || die "run failed: $2"
}
# expect_json <name> <jq-expr> <json> [jq options...]: dies when the
# expression does not hold.
expect_json() {
  local name="$1" expr="$2" json="$3"
  shift 3
  printf '%s' "$json" | jq -e "$@" "$expr" >/dev/null 2>&1 \
    || die "$name: $(printf '%s' "$json" | cut -c1-300)"
}

# ── liveness, static UI, unknown routes ───────────────────────────────
section "liveness and the static UI"
body=$(ph_assert GET /api/health 200)
expect_json "health" '.ok == true' "$body"
ok "GET /api/health -> {ok:true}"

code=$(curl -s -o "$LOGS/p8-index.html" -w '%{http_code}' "$PH_BASE/")
grep -q 'id="app"' "$LOGS/p8-index.html" || die "the root does not serve the app shell"
[ "$code" = "200" ] || die "GET / -> $code"
ok "GET / serves the embedded app shell"

code=$(curl -s -o "$LOGS/p8-fallback.html" -w '%{http_code}' "$PH_BASE/sessions/no-such-session")
grep -q 'id="app"' "$LOGS/p8-fallback.html" || die "a deep link must fall back to the app shell"
[ "$code" = "200" ] || die "GET /sessions/no-such-session -> $code"
ok "a client-side route falls back to the app shell"

code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$PH_BASE/api/no/such/route")
[ "$code" = "404" ] || die "POST /api/no/such/route -> $code, want 404"
ok "an unknown API route is a 404"

# ── agent controls ────────────────────────────────────────────────────
section "agent state, thinking level, quota, stats, model presets"
body=$(ph_assert GET /api/agent 200)
expect_json "agent state" '.provider == "anthropic" and .model == "fake-claude" and .permission_mode == "bypassPermissions"' "$body"
ok "GET /api/agent names the live provider, model and permission mode"

# A model without thinking levels refuses the request (every Anthropic
# model id containing "claude" counts as capable, so the plain fake is used).
ph_configure fake-plain
body=$(ph_assert POST /api/agent/thinking 400 -H "$JSON" -d '{"level":"low"}')
case "$body" in *thinking*) ok "thinking on a model without levels -> 400 ($(printf '%s' "$body" | cut -c1-70))" ;; *) die "thinking refusal: $body" ;; esac

# A thinking-capable model takes the level, reports it, and takes it back off
# (thinking levels are decided per provider slot: GLM's, not the plain
# Anthropic slot the fake usually answers).
ph_configure_glm glm-4.6
body=$(ph_assert POST /api/agent/thinking 200 -H "$JSON" -d '{"level":"low"}')
expect_json "thinking level" '.ok == true and .level == "low" and .budget >= 1024' "$body"
body=$(ph_assert GET /api/agent 200)
expect_json "agent thinking" '.thinking.level == "low" and .thinking.budget >= 1024' "$body"
body=$(ph_assert POST /api/agent/thinking 200 -H "$JSON" -d '{"level":"off"}')
expect_json "thinking off" '.level == "off"' "$body"
ph_configure fake-claude
ok "thinking level low -> off on glm-4.6, reported by GET /api/agent"

body=$(ph_assert GET /api/quota 200)
expect_json "quota" 'has("quota") and (.session | has("requests") and has("cost_known"))' "$body"
ok "GET /api/quota -> provider block + session usage"

body=$(ph_assert GET /api/stats 200)
expect_json "stats" 'has("active_runs") and has("queued_runs") and has("background_tasks")' "$body"
ok "GET /api/stats -> run counters"

body=$(ph_assert GET /api/models 200)
expect_json "model presets" 'type == "array"' "$body"
ok "GET /api/models -> the preset catalog ($(printf '%s' "$body" | jq 'length') entries; presets are authored in the enterprise console)"
ph_assert POST /api/models/no-such-preset/apply 404 >/dev/null
ok "applying an unknown preset -> 404"

# ── sessions ──────────────────────────────────────────────────────────
section "sessions: list shape"
sid=$(new_sid)
body=$(ph_assert GET /api/sessions 200)
expect_json "session list" \
  'type == "array" and any(.[]; .id == $sid and .workspace == $ws and has("title") and has("message_count") and has("updated_at"))' \
  "$body" --arg sid "$sid" --arg ws "$PH_WS"
ok "GET /api/sessions lists the session with title, workspace, message_count"

# ── run lifecycle: queueing behind a busy session ─────────────────────
section "runs: a second run queues behind a busy session"
ph_prompt_file "$P8/slow.txt" "woca-reg:slow hold the reply"
first=$(ph_run_start "$sid" "woca-reg:slow hold the reply")
rid_a=$(printf '%s' "$first" | jq -r '.run_id')
expect_json "first run" '.state == "running"' "$first"
second=$(ph_run_start "$sid" "woca-reg:plain the queued one")
expect_json "second run" '.state == "queued" and .queue_position == 1' "$second"
rid_b=$(printf '%s' "$second" | jq -r '.run_id')
ph_wait_run "$rid_b" "$LOGS/p8-queued.sse" >/dev/null || die "the queued run never finished"
ph_wait_run "$rid_a" "$LOGS/p8-slow.sse" >/dev/null || die "the first run never finished"
grep -q '^event: run_queued' "$LOGS/p8-queued.sse" || die "the queued run's stream must open with run_queued"
n=$(ph_session_json "$sid" '.messages | length')
[ "$n" -eq 4 ] || die "two finished runs must leave four messages, got $n"
ok "POST /api/runs -> state queued, position 1; run_queued streamed; both runs completed in order"

# ── run lifecycle: cancel ─────────────────────────────────────────────
section "runs: cancel"
rid_c=$(ph_run_start "$sid" "woca-reg:slow cancel me" | jq -r '.run_id')
sleep 1
body=$(ph_assert POST "/api/runs/$rid_c/cancel" 200)
expect_json "cancel" '.ok == true' "$body"
ph_wait_run "$rid_c" "$LOGS/p8-cancel.sse" >/dev/null || die "the cancelled run never closed"
payload=$(sse_last_json "$LOGS/p8-cancel.sse" done '.')
expect_json "done payload" '.cancelled == true and .reason == "user_stop"' "$payload"
curl -s "$PH_BASE/api/sessions/$sid" | jq -e --arg rid "$rid_c" \
  '[.messages[] | select(.role == "human") | .content | select(startswith("<run-stopped"))] | last == ("<run-stopped run=\"" + $rid + "\" reason=\"user_stop\"/>")' >/dev/null \
  || die "the stop notice is missing or malformed: $(ph_session_shape "$sid")"
ok "cancel -> done {cancelled:true, reason:user_stop}; the stop notice is persisted"

# ── run lifecycle: SSE replay ─────────────────────────────────────────
section "runs: the event stream replays"
curl -sN --max-time 5 "$PH_BASE/api/runs/$rid_a/events" >"$LOGS/p8-replay-full.sse" 2>/dev/null
ids=$(grep '^id: ' "$LOGS/p8-replay-full.sse" | awk '{print $2}' | tr '\n' ' ')
case "$ids" in "1 "*) ;; *) die "a fresh connection must replay from event 1, got: $ids" ;; esac
grep -q '^event: done' "$LOGS/p8-replay-full.sse" || die "the replay must end with done"
curl -sN --max-time 5 -H 'Last-Event-ID: 2' "$PH_BASE/api/runs/$rid_a/events" >"$LOGS/p8-replay-tail.sse" 2>/dev/null
first_id=$(grep -m1 '^id: ' "$LOGS/p8-replay-tail.sse" | awk '{print $2}')
[ "$first_id" = "3" ] || die "Last-Event-ID: 2 must resume at event 3, got $first_id"
total=$(grep -c '^id: ' "$LOGS/p8-replay-full.sse")
tail_n=$(grep -c '^id: ' "$LOGS/p8-replay-tail.sse")
[ "$((tail_n + 2))" = "$total" ] || die "replay after id 2 gave $tail_n events, want $((total - 2))"
ok "full replay from event 1 ($total events); Last-Event-ID: 2 resumes at event 3 ($tail_n events)"

# ── run lifecycle: the global stream ──────────────────────────────────
section "runs: the global stream reports session state"
: >"$LOGS/p8-global.sse"
curl -sN --max-time 8 "$PH_BASE/api/events" >"$LOGS/p8-global.sse" 2>/dev/null &
gpid=$!
sleep 1
run_text "$sid" "woca-reg:global state please" "$LOGS/p8-global-run.sse"
sleep 1
kill "$gpid" 2>/dev/null
running=$(grep -c "\"session_id\":\"$sid\",\"status\":\"running\"" "$LOGS/p8-global.sse")
[ "$running" -ge 1 ] || die "no session_state {status:running} for the session on /api/events: $(grep '^data:' "$LOGS/p8-global.sse" | head -3 | tr '\n' ' ')"
ok "GET /api/events carried session_state {status:running} for the session ($running frame(s))"

# ── run lifecycle: steering ───────────────────────────────────────────
section "runs: input queued mid-run reaches the next run"
rid_d=$(ph_run_start "$sid" "woca-reg:slow steer me" | jq -r '.run_id')
sleep 1
body=$(ph_assert POST "/api/runs/$rid_d/input" 200 -H "$JSON" -d '{"text":"REG-STEER-TEXT and that is final"}')
expect_json "steer" '.ok == true and .queued >= 1' "$body"
ph_wait_run "$rid_d" "$LOGS/p8-steer-1.sse" >/dev/null || die "the steered run never finished"
run_text "$sid" "woca-reg:plain after the steer" "$LOGS/p8-steer-2.sse"
steers=$(ph_session_json "$sid" '[.messages[] | select(.role == "human") | .content | select(contains("REG-STEER-TEXT"))] | length')
[ "$steers" -ge 1 ] || die "the queued input never reached the transcript"
wrapped=$(ph_session_json "$sid" '[.messages[] | .content | select(contains("<queued-user-input>") and contains("REG-STEER-TEXT"))] | length')
[ "$wrapped" -eq 1 ] || die "the queued input must land once, wrapped in <queued-user-input>, got $wrapped"
ok "POST /api/runs/{id}/input -> {ok,queued}; the text rides the next run as a <queued-user-input> turn"

# ── sessions: delete ──────────────────────────────────────────────────
section "sessions: delete"
body=$(ph_assert DELETE "/api/sessions/$sid" 200)
expect_json "delete report" '.deleted == true and has("shells_killed") and has("tasks_stopped") and has("crons_deleted")' "$body"
[ ! -e "$PH_SESS/$sid.jsonl" ] || die "the transcript file survived the delete"
body=$(ph_assert GET /api/sessions 200)
expect_json "list after delete" 'all(.[]; .id != $sid)' "$body" --arg sid "$sid"
body=$(ph_assert GET "/api/sessions/$sid" 200)
expect_json "transcript after delete" '.messages | length == 0' "$body"
ok "DELETE /api/sessions/{id} -> teardown report; transcript file, list entry and history gone"

# ── a denied approval ─────────────────────────────────────────────────
section "approvals: a denied tool call never runs"
ph_assert POST /api/agent/permissions 200 -H "$JSON" -d '{"mode":"default"}' >/dev/null
sidd=$(new_sid)
rid=$(ph_run_start "$sidd" "woca-reg:chat write the file" | jq -r '.run_id')
cpid=$(ph_capture "/api/runs/$rid/events" "$LOGS/p8-deny.sse")
ph_wait_sse "$LOGS/p8-deny.sse" '^event: interrupt' 30 || die "the Write approval never parked the run"
ns=$(awk '
  $0 == "event: interrupt" { grab = 1; next }
  grab && /^data: / { line = $0; sub(/^data: /, "", line); print line; exit }
' "$LOGS/p8-deny.sse" | jq -r '.cards[0].ns // .cards[0].id // empty')
[ -n "$ns" ] || die "the Write approval card has no key: $(tail -3 "$LOGS/p8-deny.sse" | tr '\n' ' ')"
body=$(ph_assert POST "/api/runs/$rid/answer" 200 -H "$JSON" \
  -d '{"answers":[{"key":"'"$ns"'","value":{"approve":false}}]}')
expect_json "deny" '.ok == true' "$body"
ph_wait_sse "$LOGS/p8-deny.sse" '^event: done' 30 || die "the denied run never finished"
kill "$cpid" 2>/dev/null
grep -q '^event: interrupt_resolved' "$LOGS/p8-deny.sse" || die "an accepted answer must emit interrupt_resolved"
denied=$(ph_session_json "$sidd" '[.messages[] | select(.role == "tool") | .content | select(contains("permission denied by user"))] | length')
[ "$denied" -ge 1 ] || die "the denied call must leave a denial tool result: $(ph_session_shape "$sidd")"
[ ! -e "$PH_WS/out.txt" ] || die "the denied Write still created out.txt"
ph_assert POST /api/agent/permissions 200 -H "$JSON" -d '{"mode":"bypassPermissions"}' >/dev/null
ok "answer {approve:false} -> interrupt_resolved; 'permission denied by user' in the transcript; the file was never written"

# ── server-side commands and the changes review ───────────────────────
section "changes review, undo, /redo, /undo, truncate"
sidc=$(new_sid)
run_text "$sidc" "woca-reg:chat write the file" "$LOGS/p8-write.sse"
[ -f "$PH_WS/out.txt" ] || die "the Write round did not create out.txt"
body=$(ph_assert GET "/api/workspace/changes?workspace=$(ph_urlencode "$PH_WS")" 200)
expect_json "changes" '.files | length == 1 and .[0].path == "out.txt" and .[0].created == true' "$body"
ok "GET /api/workspace/changes lists out.txt as created"

body=$(ph_assert POST /api/workspace/undo 200 -H "$JSON" -d '{"workspace":"'"$PH_WS"'"}')
expect_json "undo all" '.applied == 1 and .undo_steps == 0 and .redo_steps == 1' "$body"
[ ! -e "$PH_WS/out.txt" ] || die "undo left out.txt on disk"
ok "POST /api/workspace/undo -> applied 1; file reverted; one redo step"

run_text "$sidc" "/redo" "$LOGS/p8-redo.sse"
reply=$(ph_last_ai "$sidc")
case "$reply" in Redid*) ok "/redo -> $reply" ;; *) die "/redo answered: $reply" ;; esac
[ -f "$PH_WS/out.txt" ] || die "/redo did not restore out.txt"
run_text "$sidc" "/undo" "$LOGS/p8-undo.sse"
reply=$(ph_last_ai "$sidc")
case "$reply" in Undid*) ok "/undo -> $reply" ;; *) die "/undo answered: $reply" ;; esac
[ ! -e "$PH_WS/out.txt" ] || die "/undo left out.txt on disk"
body=$(ph_assert GET "/api/workspace/changes?workspace=$(ph_urlencode "$PH_WS")" 200)
expect_json "changes after undo" '(.files | length) == 0' "$body"

n=$(ph_session_json "$sidc" '.messages | length')
body=$(ph_assert POST "/api/sessions/$sidc/truncate" 200 -H "$JSON" -d '{"keep":2}')
expect_json "truncate" ".kept == 2" "$body"
n2=$(ph_session_json "$sidc" '.messages | length')
[ "$n2" -eq 2 ] && [ "$n2" -lt "$n" ] || die "truncate keep=2 left $n2 of $n messages"
ok "/redo and /undo are command runs; POST /api/sessions/{id}/truncate keep=2 -> {kept:2}"

# ── workspace tree and file preview ───────────────────────────────────
section "workspace tree and file preview"
wsq="workspace=$(ph_urlencode "$PH_WS")"
body=$(ph_assert GET "/api/workspace?$wsq" 200)
expect_json "tree" '(.name | length) > 0 and (.children | map(.name) | index("README.md") != null and index("src") != null)' "$body"
src_kind=$(printf '%s' "$body" | jq -r '.children[] | select(.name == "src") | .kind')
[ "$src_kind" = "dir" ] || die "src must be a dir node, got $src_kind"
body=$(ph_assert GET "/api/workspace/file?$wsq&path=README.md" 200)
expect_json "file preview" '.name == "README.md" and (.content | contains("hello from the tree"))' "$body"
ph_assert GET "/api/workspace/file?$wsq&path=..%2F..%2Fetc%2Fpasswd" 404 >/dev/null
ph_assert GET "/api/workspace/file?$wsq&path=blob.bin" 415 >/dev/null
ph_assert GET "/api/workspace/file?$wsq&path=no-such.txt" 404 >/dev/null
ok "tree lists README.md and src/; preview returns content; traversal -> 404, non-previewable -> 415, missing -> 404"

# ── the folder browser ────────────────────────────────────────────────
section "folder browser"
pq="path=$(ph_urlencode "$PH_WS")"
body=$(ph_assert GET "/api/filesystem/list?$pq" 200)
expect_json "list" '(.dirs | map(.name) | index("src") != null) and (.path | length) > 0' "$body"
body=$(ph_assert GET "/api/filesystem/validate?$pq" 200)
expect_json "validate" '.exists == true and .isDir == true' "$body"
body=$(ph_assert POST /api/filesystem/mkdir 201 -H "$JSON" -d '{"parent":"'"$PH_WS"'","name":"made-by-e2e"}')
expect_json "mkdir" '.path == "'"${PH_WS}"'/made-by-e2e"' "$body"
[ -d "$PH_WS/made-by-e2e" ] || die "mkdir did not create the directory"
ph_assert POST /api/filesystem/mkdir 409 -H "$JSON" -d '{"parent":"'"$PH_WS"'","name":"made-by-e2e"}' >/dev/null
ph_assert POST /api/filesystem/mkdir 400 -H "$JSON" -d '{"parent":"'"$PH_WS"'","name":".."}' >/dev/null
: >"$LOGS/p8-watch.sse"
curl -sN --max-time 4 "$PH_BASE/api/filesystem/watch?$pq" >"$LOGS/p8-watch.sse" 2>/dev/null &
wpid=$!
ph_wait_sse "$LOGS/p8-watch.sse" '^event: ready' 5 || die "the watch stream must open with ready"
# The watcher fingerprints a directory's subdirectories (the folder picker's
# view), so a new subdirectory is the change it reports.
mkdir "$PH_WS/made-by-watch"
ph_wait_sse "$LOGS/p8-watch.sse" '^event: dir-changed' 8 \
  || die "the watch stream did not report the new subdirectory: $(cut -c1-120 "$LOGS/p8-watch.sse" | tr '\n' ' ')"
kill "$wpid" 2>/dev/null
ok "list, validate, mkdir (201; exists -> 409; bad name -> 400), watch (ready, dir-changed on a new subdirectory)"

# ── goal mode ─────────────────────────────────────────────────────────
section "goal mode"
sidg=$(new_sid)
body=$(ph_assert POST "/api/sessions/$sidg/goal" 200 -H "$JSON" \
  -d '{"command":"set --cycles 1 woca-reg objective: answer once","workspace":"'"$PH_WS"'"}')
expect_json "goal set" '.ok == true and (.goal.objective | contains("woca-reg objective")) and (.run_id | length) > 0' "$body"
ridg=$(printf '%s' "$body" | jq -r '.run_id')
ph_wait_run "$ridg" "$LOGS/p8-goal.sse" >/dev/null || die "the goal run never finished"
grep -q '^event: goal' "$LOGS/p8-goal.sse" || die "the goal run must stream goal events"
body=$(ph_assert GET "/api/sessions/$sidg/goal" 200)
expect_json "goal state" '.goal.status == "complete" and (.goal.progress | length) == 1 and .goal.progress[0].verdict == "complete"' "$body"
status=$(printf '%s' "$body" | jq -r '.goal.status')
body=$(ph_assert POST "/api/sessions/$sidg/goal" 200 -H "$JSON" -d '{"command":"status"}')
expect_json "goal status command" '.ok == true and (.output | length) > 0' "$body"
body=$(ph_assert POST "/api/sessions/$sidg/goal" 200 -H "$JSON" -d '{"command":"clear"}')
expect_json "goal clear" '.ok == true and .goal == null' "$body"
body=$(ph_assert GET "/api/sessions/$sidg/goal" 200)
expect_json "goal after clear" '.goal == null' "$body"
[ ! -e "$PH_SESS/$sidg.goal.json" ] || die "clear left the goal sidecar behind"
ok "set --cycles 1 -> goal run (goal events) -> $status; status; clear -> no goal"

# ── the activity surface ───────────────────────────────────────────────
section "activity: background shell, scheduled prompt, background task"
sida=$(new_sid)
run_text "$sida" "woca-reg:bgshell start it" "$LOGS/p8-bgshell.sse"
shell=$(ph_assert GET "/api/sessions/$sida/activity" 200 | jq -r '.shells[0].id // empty')
[ -n "$shell" ] || die "no background shell in the activity snapshot"
body=$(ph_assert GET "/api/sessions/$sida/background/shells/$shell/output?tail_bytes=1024" 200)
expect_json "shell output" '.id == $id and (.output | type) == "string" and has("total_bytes") and has("status")' "$body" --arg id "$shell"
body=$(ph_assert POST "/api/sessions/$sida/background/shells/$shell/kill" 200)
expect_json "shell kill" '.already_finished == false' "$body"
sleep 1
st=$(ph_assert GET "/api/sessions/$sida/activity" 200 | jq -r --arg id "$shell" '.shells[] | select(.id == $id) | .status')
[ "$st" = "stopped" ] || die "the killed shell is $st, want stopped"
body=$(ph_assert POST "/api/sessions/$sida/background/shells/$shell/kill" 200)
expect_json "shell kill again" '.already_finished == true' "$body"
ok "background shell: output tail, kill -> stopped, kill again -> already_finished"

# The fake routes on a conversation's first user message, so each scripted
# scenario gets its own session.
sidr=$(new_sid)
run_text "$sidr" "woca-reg:cron schedule it" "$LOGS/p8-cron.sse"
cron=$(ph_assert GET "/api/sessions/$sidr/activity" 200 | jq -r '.crons[0].id // empty')
[ -n "$cron" ] || die "no scheduled prompt in the activity snapshot"
body=$(ph_assert DELETE "/api/sessions/$sidr/background/crons/$cron" 200)
expect_json "cron delete" '.deleted == true' "$body"
n=$(ph_assert GET "/api/sessions/$sidr/activity" 200 | jq '.crons | length')
[ "$n" -eq 0 ] || die "$n crons left after the delete"
ok "scheduled prompt: listed, deleted"

sidt=$(new_sid)
run_text "$sidt" "woca-reg:bgtask start it" "$LOGS/p8-bgtask.sse"
task=$(ph_assert GET "/api/sessions/$sidt/activity" 200 | jq -r '.tasks[0].id // empty')
[ -n "$task" ] || die "no background task in the activity snapshot"
ph_assert GET "/api/sessions/$sidt/background/tasks/$task/output" 200 >/dev/null
body=$(ph_assert POST "/api/sessions/$sidt/background/tasks/$task/stop" 200)
expect_json "task stop" 'has("already_finished")' "$body"
st=$(ph_assert GET "/api/sessions/$sidt/activity" 200 | jq -r --arg id "$task" '.tasks[] | select(.id == $id) | .status')
case "$st" in stopped | completed | failed) ok "background task: output, stop -> $st" ;; *) die "the stopped task is $st" ;; esac

body=$(ph_assert GET "/api/sessions/$sida/background/shells/no-such/output" 404)
expect_json "unknown item" '.code == "S-B-0004"' "$body"
ok "an unknown background item -> 404 S-B-0004"

# ── /btw ──────────────────────────────────────────────────────────────
section "/btw side questions"
sidb=$(new_sid)
run_text "$sidb" "woca-reg:plain the main turn" "$LOGS/p8-btw-main.sse"
n=$(ph_session_json "$sidb" '.messages | length')
body=$(ph_assert POST "/api/sessions/$sidb/btw" 200 -H "$JSON" -d '{"prompt":"woca-reg:plain the side question","workspace":"'"$PH_WS"'"}')
ridbtw=$(printf '%s' "$body" | jq -r '.run_id')
[ -n "$ridbtw" ] || die "/btw gave no run id"
ph_wait_run "$ridbtw" "$LOGS/p8-btw-side.sse" >/dev/null || die "the side run never finished"
[ -n "$(sse_last_json "$LOGS/p8-btw-side.sse" delta '.text')" ] || die "the side run streamed no reply"
n2=$(ph_session_json "$sidb" '.messages | length')
[ "$n2" -eq "$n" ] || die "/btw leaked into the transcript: $n -> $n2 messages"
ok "POST /api/sessions/{id}/btw -> a run that streams a reply; the transcript is unchanged"

# ── claude-env import ─────────────────────────────────────────────────
section "claude-env import"
body=$(ph_assert GET /api/claude-env 200)
expect_json "claude env" '(.skills | map(.name) | index("reg-claude-skill") != null) and (.mcp | map(.name) | index("regmcp") != null)' "$body"
body=$(ph_assert PUT /api/claude-env 200 -H "$JSON" -d '{"skills":["reg-claude-skill"],"mcp":["regmcp"]}')
expect_json "claude env import" '.ok == true and .mcp_restart == true' "$body"
[ -L "$PH_HOME/.woca/skills/reg-claude-skill" ] || die "the skill was not linked into ~/.woca/skills"
jq -e '.mcpServers.regmcp.command == "true"' "$PH_HOME/.woca/mcp.json" >/dev/null || die "~/.woca/mcp.json was not written"
body=$(ph_assert GET "/api/completions?workspace=$(ph_urlencode "$PH_WS")" 200)
expect_json "imported skill listed" '(.skills | map(.name) | index("reg-claude-skill") != null)' "$body"
body=$(ph_assert GET /api/claude-env 200)
expect_json "claude env selected" '.selected.skills == ["reg-claude-skill"] and .selected.mcp == ["regmcp"]' "$body"
ok "GET lists ~/.claude; PUT links the skill, writes ~/.woca/mcp.json, the skill is listed in /api/completions"

# ── durable scheduled tasks ────────────────────────────────────────────
section "scheduled tasks"
sch_sid=$(ph_new_session)
[ -n "$sch_sid" ] || die "no session for the scheduled-task surface"
body=$(ph_assert POST /api/scheduled 201 -H "$JSON" \
  -d '{"session_id":"'"$sch_sid"'","name":"reg-nightly","prompt":"regression nightly check","spec":"0 3 * * *"}')
expect_json "scheduled create" '.task.spec == "0 3 * * *" and .task.enabled == true and (.task.next_fire_at | type) == "string"' "$body"
sch_id=$(printf '%s' "$body" | jq -r '.task.id')
[ -n "$sch_id" ] || die "create gave no task id: $body"
body=$(ph_assert GET /api/scheduled 200)
expect_json "scheduled list" '(.tasks | length) >= 1 and (.tasks | map(.id) | index("'"$sch_id"'") != null)' "$body"
body=$(ph_assert PATCH "/api/scheduled/$sch_id" 200 -H "$JSON" -d '{"enabled":false}')
expect_json "scheduled pause" '.task.enabled == false' "$body"
body=$(ph_assert PATCH "/api/scheduled/$sch_id" 200 -H "$JSON" -d '{"spec":"30 4 * * *"}')
expect_json "scheduled reschedule" '.task.spec == "30 4 * * *" and .task.enabled == false' "$body"
body=$(ph_assert POST /api/scheduled 400 -H "$JSON" \
  -d '{"session_id":"no-such-session","prompt":"x","spec":"* * * * *"}')
expect_json "scheduled unknown session" '.code == "S-B-0100"' "$body"
body=$(ph_assert POST /api/scheduled 400 -H "$JSON" \
  -d '{"session_id":"'"$sch_sid"'","prompt":"x","spec":"99 * * * *"}')
expect_json "scheduled bad spec" '.code == "S-B-0100"' "$body"
# A past-due one-shot fires on the loop's next tick (30s) and lands in the
# target session's transcript as a scheduled-task notification.
past_due=$(date -u -v-5M +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -d '5 minutes ago' +%Y-%m-%dT%H:%M:%SZ)
body=$(ph_assert POST /api/scheduled 201 -H "$JSON" \
  -d '{"session_id":"'"$sch_sid"'","name":"reg-once","prompt":"regression one-shot check","due_at":"'"$past_due"'"}')
once_id=$(printf '%s' "$body" | jq -r '.task.id')
[ -n "$once_id" ] || die "one-shot create gave no id: $body"
expect_json "one-shot spec" '.task.spec == "@once"' "$body"
fired=0
for i in $(seq 1 16); do
  sleep 5
  body=$(curl -s "$PH_BASE/api/scheduled")
  if printf '%s' "$body" | jq -e --arg id "$once_id" '(.tasks[] | select(.id == $id) | .enabled == false and (.last_fired_at | length > 0))' >/dev/null; then
    fired=1
    break
  fi
done
[ "$fired" = "1" ] || die "the past-due one-shot never fired (waited 80s)"
ok "one-shot fired and disabled itself"
body=$(ph_assert DELETE "/api/scheduled/$sch_id" 204)
body=$(ph_assert GET /api/scheduled 200)
expect_json "scheduled after delete" '(.tasks | map(.id) | index("'"$sch_id"'")) == null' "$body"
ph_assert DELETE "/api/scheduled/$once_id" 204 >/dev/null
ok "CRUD + one-shot fire: create/list/pause/reschedule/validation/fire/delete"

# ── web-search settings ───────────────────────────────────────────────
section "web-search settings"
body=$(ph_assert GET /api/websearch 200)
expect_json "websearch catalog" '(.providers | length) >= 4 and (.enabled | type) == "array"' "$body"
# providers is the enabled chain, as ids in failover order.
new_chain=$(printf '%s' "$body" | jq -c '{providers: ["ddg-lite"], searxng_endpoint, custom_endpoint, allowed_domains, denied_domains}')
body=$(ph_assert PUT /api/websearch 200 -H "$JSON" -d "$new_chain")
expect_json "websearch save" '.ok == true' "$body"
body=$(ph_assert GET /api/websearch 200)
expect_json "websearch after save" '.enabled == ["ddg-lite"]' "$body"
ok "PUT /api/websearch saves the chain; GET reports ddg-lite as the only enabled backend"

# ── memory ────────────────────────────────────────────────────────────
section "memory"
body=$(ph_assert GET "/api/memory/stats?workspace=$(ph_urlencode "$PH_WS")" 200)
expect_json "memory engine" '.engine == "ladym" and has("stats")' "$body"
body=$(ph_assert POST /api/memory 200 -H "$JSON" \
  -d '{"workspace":"'"$PH_WS"'","content":"woca-reg memory fact: the regression marker is reg-42","tags":["regression"]}')
mid=$(printf '%s' "$body" | jq -r '.id // empty')
[ -n "$mid" ] || die "remember gave no id: $body"
body=$(ph_assert GET "/api/memory?workspace=$(ph_urlencode "$PH_WS")&limit=100" 200)
expect_json "memory list" '.total >= 1 and (.items | map(.content) | map(contains("reg-42")) | any)' "$body"
ph_assert GET "/api/memory?workspace=$(ph_urlencode "$PH_WS")&q=reg-42" 200 >/dev/null
body=$(ph_assert DELETE "/api/memory/$mid" 200)
expect_json "memory forget" '.ok == true' "$body"
body=$(ph_assert GET "/api/memory?workspace=$(ph_urlencode "$PH_WS")&limit=100" 200)
expect_json "memory after forget" '(.items | map(.id) | index("'"$mid"'")) == null' "$body"
body=$(ph_assert GET "/api/memory/operations?resource=reg-42&workspace=$(ph_urlencode "$PH_WS")" 200)
expect_json "memory operations" '(.items | type) == "array"' "$body"
body=$(ph_assert GET /api/memory/dict 200)
expect_json "memory dict" '.engine == "ladym" and has("dict")' "$body"
ok "remember -> id; the list carries it; recall (q=) answers; forget removes it; operations and dict status answer"

# ── relay and plugins ─────────────────────────────────────────────────
section "relay status and plugin install errors"
body=$(ph_assert GET /api/relay/status 200)
expect_json "relay status" '.configured == false and .connected == false' "$body"
ph_assert POST /api/relay/disconnect 204 >/dev/null
ok "GET /api/relay/status -> not configured; POST /api/relay/disconnect -> 204"
body=$(ph_assert POST /api/plugins/no-such-plugin/install 404)
expect_json "unknown plugin" '.error | contains("unknown plugin")' "$body"
ok "installing an unknown plugin -> 404"

# ── teardown ──────────────────────────────────────────────────────────
section "stop"
ph_stop_serve
ok "woca serve stopped"
