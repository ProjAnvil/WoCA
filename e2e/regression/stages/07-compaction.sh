#!/usr/bin/env bash
# Stage 07 — context compaction, black-box on the real `woca serve` binary:
#   auto-compaction at run start (SSE `compaction` event ahead of the first
#   model output, the summary persisted with the transcript, the title
#   kept) · manual /compact · manual /compact with instructions (the focus
#   directive reaching the summarizer prompt) · its single-turn refusal ·
#   the derived default threshold when the model is switched to a smaller
#   context window.
#
# The model is the scripted fake unless a real provider is configured:
#   REG_REAL_PROVIDER=anthropic|glm|deepseek   REG_REAL_MODEL=<name>
#   REG_REAL_API_KEY=<key>   [REG_REAL_BASE_URL=<url>  — empty: the official endpoint]
# Against a real provider every assertion is structural (no reply text is
# matched). The model-switch scenario feeds about 110k tokens of history
# through the provider (roughly 0.45M input tokens); it runs when
# REG_REAL_SWITCH_MODEL names the smaller-window model to switch to, and
# needs the starting model's context window to be larger than that model's,
# or unknown.
set -u
source "$(dirname "$0")/../lib.sh"
stage "07-compaction"
cd "$REPO_ROOT"

# The personal-form harness (lib.sh): scratch home/workspace/session dir and
# the fake model on its own port — its request log is asserted below, so it
# must not be shared with another stage's output.
section "prerequisites"
ph_setup p7 fakemodel7 "$REG_PORT_FAKEMODEL7"
trap ph_cleanup EXIT
PERSONAL="$PH_BASE"
REAL="$PH_REAL"
FAKE_LOG="$PH_FAKE_LOG"
P7="$PH_ROOT"   # prompt files land beside the scratch roots

# ── A. auto-compaction at run start ───────────────────────────────────
section "auto-compaction at run start (threshold pinned to 1500 tokens)"
ph_start_serve boot1 --auto-compact 1500
ph_configure fake-claude
sid=$(ph_new_session)
[ -n "$sid" ] || die "session create failed"

# Turns of ~700 tokens: two of them stay under the threshold, the third
# pushes the history over it before the run's first model request.
compacted_at=0
title_before=""
for n in 1 2 3 4; do
  ph_prompt_words "$P7/filler-$n.txt" "filler turn $n" 700
  title_before=$(ph_session_title "$sid")
  ph_run_capture "$sid" "$P7/filler-$n.txt" "$LOGS/p7-auto-$n.sse" >/dev/null || die "filler run $n failed"
  if grep -q '^event: compaction' "$LOGS/p7-auto-$n.sse"; then compacted_at=$n; break; fi
done
[ "$compacted_at" -ge 2 ] || die "auto-compaction did not trip within four ~700-token turns"
[ "$REAL" = 1 ] || [ "$compacted_at" -eq 3 ] || die "auto-compaction tripped at turn $compacted_at; the fake model's turn sizes put it at turn 3"
ok "auto-compaction tripped at turn $compacted_at"

sse="$LOGS/p7-auto-$compacted_at.sse"
first_comp=$(grep -n '^event: compaction' "$sse" | head -1 | cut -d: -f1)
first_out=$(grep -n -E '^event: (delta|tool_call|reasoning)' "$sse" | head -1 | cut -d: -f1)
{ [ -n "$first_out" ] && [ "$first_comp" -lt "$first_out" ]; } \
  || die "the compaction event must precede the model's first output (compaction=$first_comp output=$first_out)"
before=$(sse_json "$sse" compaction '.before')
after=$(sse_json "$sse" compaction '.after')
{ [ "${before:-0}" -gt 1500 ] && [ "${after:-0}" -lt "$before" ]; } || die "compaction payload before=$before after=$after"
ok "compaction event precedes the first model output (~$before -> ~$after tokens)"

ph_opens_with_summary "$sid" || die "the transcript must open with the summary and go on with a user message: $(ph_session_shape "$sid")"
if [ "$REAL" = 0 ]; then
  summary=$(ph_session_json "$sid" '.messages[0].content')
  case "$summary" in *'woca-reg:summary'*) ;; *) die "the persisted summary is not the summarizer's reply: $summary" ;; esac
else
  # A real summary's length is the model's call; what the harness guarantees
  # is a body behind the marker.
  body_len=$(ph_session_json "$sid" '.messages[0].content | sub("^<summary of earlier conversation>\n"; "") | length')
  [ "$body_len" -gt 0 ] || die "the persisted summary has no body behind its marker"
fi
count=$(ph_session_json "$sid" '.messages | length')
[ "$count" -lt $((compacted_at * 2)) ] || die "the summarized turns must be gone ($count messages)"
title_after=$(ph_session_title "$sid")
{ [ -n "$title_before" ] && [ "$title_after" = "$title_before" ]; } \
  || die "the title changed across the compaction: '$title_before' -> '$title_after'"
ok "summary persisted with the transcript ($count messages, was $((compacted_at * 2))); title kept"

ph_prompt_words "$P7/filler-after.txt" "filler turn after the compaction" 20
ph_run_capture "$sid" "$P7/filler-after.txt" "$LOGS/p7-auto-after.sse" >/dev/null || die "the run after the compaction failed"
! grep -q '^event: compaction' "$LOGS/p7-auto-after.sse" || die "the compacted context compacted again on the very next run"
ph_opens_with_summary "$sid" || die "the summary must survive the next run: $(ph_session_shape "$sid")"
reply=$(ph_last_ai "$sid")
[ -n "$reply" ] || die "no reply after the compaction"
if [ "$REAL" = 0 ]; then
  case "$reply" in *'woca-reg:plain reply'*) ;; *) die "reply after the compaction: $reply" ;; esac
fi
ok "the conversation continues on the compacted context"

# ── B. manual /compact ────────────────────────────────────────────────
section "manual /compact"
printf 'say ok (first)' >"$P7/ask1.txt"
printf 'say ok (second)' >"$P7/ask2.txt"
printf '/compact' >"$P7/compact.txt"
sidb=$(ph_new_session)
[ -n "$sidb" ] || die "session create failed"
ph_run_capture "$sidb" "$P7/ask1.txt" "$LOGS/p7-manual-1.sse" >/dev/null || die "run 1 failed"
ph_run_capture "$sidb" "$P7/ask2.txt" "$LOGS/p7-manual-2.sse" >/dev/null || die "run 2 failed"
title_before=$(ph_session_title "$sidb")
ph_run_capture "$sidb" "$P7/compact.txt" "$LOGS/p7-manual-3.sse" >/dev/null || die "the /compact run failed"
reply=$(ph_last_ai "$sidb")
case "$reply" in
  '<context-compacted before="'*) ok "/compact answered: $reply" ;;
  *) die "/compact answered: $reply" ;;
esac
curl -s "$PERSONAL/api/sessions/$sidb" | jq -e --arg ask "$(cat "$P7/ask2.txt")" '
  (.messages | length) == 5
  and .messages[0].role == "system"
  and (.messages[0].content | startswith("<summary of earlier conversation>"))
  and .messages[1].role == "human" and .messages[1].content == $ask
  and .messages[2].role == "ai"
  and .messages[3].role == "human" and .messages[3].content == "/compact"
  and .messages[4].role == "ai"
  and (.messages[4].content | startswith("<context-compacted before=\""))' >/dev/null \
  || die "the transcript after /compact must be summary + the latest turn + the command turn: $(ph_session_shape "$sidb")"
title_after=$(ph_session_title "$sidb")
[ "$title_after" = "$title_before" ] || die "the title changed across /compact: '$title_before' -> '$title_after'"
ok "transcript = summary + the latest turn + the command turn; title kept"

# ── C. /compact with instructions ─────────────────────────────────────
section "manual /compact with instructions"
printf '/compact the api redesign and its open questions' >"$P7/compact-instr.txt"
sidci=$(ph_new_session)
[ -n "$sidci" ] || die "session create failed"
ph_run_capture "$sidci" "$P7/ask1.txt" "$LOGS/p7-instr-1.sse" >/dev/null || die "run 1 failed"
ph_run_capture "$sidci" "$P7/ask2.txt" "$LOGS/p7-instr-2.sse" >/dev/null || die "run 2 failed"
[ "$REAL" = 0 ] && log_offset=$(wc -l <"$FAKE_LOG")
ph_run_capture "$sidci" "$P7/compact-instr.txt" "$LOGS/p7-instr-3.sse" >/dev/null || die "the /compact-with-instructions run failed"
reply=$(ph_last_ai "$sidci")
case "$reply" in
  '<context-compacted before="'*) ok "/compact with instructions answered: $reply" ;;
  *) die "/compact with instructions answered: $reply" ;;
esac
if [ "$REAL" = 0 ]; then
  # The fake model logs one line per request with its first user message,
  # so the summarizer prompt is on record: the instruction text must ride
  # it as a trailing directive, and the /compact run must make no other
  # model request.
  tail -n +"$((log_offset + 1))" "$FAKE_LOG" >"$LOGS/p7-instr-requests.log"
  [ "$(wc -l <"$LOGS/p7-instr-requests.log" | tr -d ' ')" = 1 ] \
    || die "the /compact run must only call the summarizer: $(cut -c1-120 "$LOGS/p7-instr-requests.log" | tr '\n' ' ')"
  grep -q 'first-user="You are performing a context compaction' "$LOGS/p7-instr-requests.log" \
    || die "the single request is not the summarizer's: $(cut -c1-120 "$LOGS/p7-instr-requests.log")"
  grep -qF 'Focus the summary on: the api redesign and its open questions' "$LOGS/p7-instr-requests.log" \
    || die "the summarizer prompt missed the instructions: $(cut -c1-160 "$LOGS/p7-instr-requests.log")"
  ok "the instructions reached the summarizer prompt (its only model request)"
fi
curl -s "$PERSONAL/api/sessions/$sidci" | jq -e --arg ask "$(cat "$P7/ask2.txt")" --arg cmd "$(cat "$P7/compact-instr.txt")" '
  (.messages | length) == 5
  and .messages[0].role == "system"
  and (.messages[0].content | startswith("<summary of earlier conversation>"))
  and .messages[1].role == "human" and .messages[1].content == $ask
  and .messages[2].role == "ai"
  and .messages[3].role == "human" and .messages[3].content == $cmd
  and .messages[4].role == "ai"
  and (.messages[4].content | startswith("<context-compacted before=\""))' >/dev/null \
  || die "the transcript after /compact with instructions must be summary + the latest turn + the command turn (args kept): $(ph_session_shape "$sidci")"
ok "transcript = summary + the latest turn + the command turn (args kept)"

# ── D. /compact on a single turn ──────────────────────────────────────
section "/compact on a single turn"
sidc=$(ph_new_session)
[ -n "$sidc" ] || die "session create failed"
ph_run_capture "$sidc" "$P7/ask1.txt" "$LOGS/p7-single-1.sse" >/dev/null || die "run 1 failed"
ph_run_capture "$sidc" "$P7/compact.txt" "$LOGS/p7-single-2.sse" >/dev/null || die "the /compact run failed"
reply=$(ph_last_ai "$sidc")
case "$reply" in
  'nothing to compact (the conversation is a single turn, ~'*) ok "/compact on a single turn: $reply" ;;
  *) die "/compact on a single turn answered: $reply" ;;
esac
curl -s "$PERSONAL/api/sessions/$sidc" | jq -e --arg ask "$(cat "$P7/ask1.txt")" '
  (.messages | length) == 4
  and .messages[0].role == "human" and .messages[0].content == $ask
  and .messages[1].role == "ai"
  and .messages[2].content == "/compact"
  and .messages[3].role == "ai"' >/dev/null \
  || die "a refused /compact must leave the history alone: $(ph_session_shape "$sidc")"
ok "the history is left alone"
ph_stop_serve

# ── E. the derived default across a model switch ──────────────────────
section "derived default: a switch to a smaller context window compacts before the first request"
start_model="glm-4.6"      # 200k window: the 80% share is 160k tokens
switch_model="glm-4.5"     # 128k window: the 80% share is 102.4k tokens
[ "$REAL" = 1 ] && start_model="$REG_REAL_MODEL" && switch_model="${REG_REAL_SWITCH_MODEL:-}"
if [ -z "$switch_model" ]; then
  skip "model switch" "set REG_REAL_SWITCH_MODEL to run it against the provider"
else
  ph_start_serve boot2
  ph_configure "$start_model"
  sidd=$(ph_new_session)
  [ -n "$sidd" ] || die "session create failed"
  # Five turns of ~22k tokens: ~110k of history, under the starting
  # threshold, over the switch model's.
  for n in 1 2 3 4 5; do
    ph_prompt_words "$P7/seed-$n.txt" "seed turn $n" 22000
    ph_run_capture "$sidd" "$P7/seed-$n.txt" "$LOGS/p7-switch-$n.sse" >/dev/null || die "seed run $n failed"
    ! grep -q '^event: compaction' "$LOGS/p7-switch-$n.sse" || die "compacted under the starting model $start_model"
  done
  ctx=$(curl -s "$PERSONAL/api/sessions/$sidd/context")
  total=$(jget "$ctx" '.estimated_total')
  threshold=$(jget "$ctx" '.compact_threshold')
  { [ "${total:-0}" -gt 102400 ] && { [ "${threshold:-0}" -eq 0 ] || [ "$threshold" -gt "$total" ]; }; } \
    || die "history ~$total tokens against threshold $threshold under $start_model: the scenario needs a larger or unknown starting window"
  if [ "$REAL" = 0 ]; then
    [ "$threshold" = 160000 ] && [ "$(jget "$ctx" '.context_window')" = 200000 ] \
      || die "threshold under $start_model = $threshold, want 160000; context: $(cut -c1-300 <<<"$ctx")"
  fi
  ok "no compaction under $start_model (history ~$total tokens, threshold $threshold)"

  ph_configure "$switch_model"
  ctx=$(curl -s "$PERSONAL/api/sessions/$sidd/context")
  threshold2=$(jget "$ctx" '.compact_threshold')
  { [ "${threshold2:-0}" -gt 0 ] && [ "$total" -gt "$threshold2" ]; } \
    || die "threshold under $switch_model = $threshold2 for ~$total tokens of history: the switch would not compact"
  if [ "$REAL" = 0 ]; then
    [ "$threshold2" = 102400 ] && [ "$(jget "$ctx" '.context_window')" = 128000 ] \
      || die "threshold under $switch_model = $threshold2, want 102400; context: $(cut -c1-300 <<<"$ctx")"
  fi
  ok "the threshold follows the live model: $threshold -> $threshold2"

  [ "$REAL" = 0 ] && log_offset=$(wc -l <"$FAKE_LOG")
  printf 'say ok after the model switch' >"$P7/after.txt"
  ph_run_capture "$sidd" "$P7/after.txt" "$LOGS/p7-switch-after.sse" >/dev/null || die "the run after the switch failed"
  sse="$LOGS/p7-switch-after.sse"
  grep -q '^event: compaction' "$sse" || die "no compaction event on the first run after the switch"
  before=$(sse_json "$sse" compaction '.before')
  after=$(sse_json "$sse" compaction '.after')
  { [ "${before:-0}" -gt "$threshold2" ] && [ "${after:-0}" -lt "$before" ]; } || die "compaction payload before=$before after=$after"
  ok "the first run after the switch compacted (~$before -> ~$after tokens)"

  if [ "$REAL" = 0 ]; then
    # The fake logs one line per request with its first user message: the
    # summarizer's call comes first, and the run's own request no longer
    # opens with the first seed turn.
    tail -n +"$((log_offset + 1))" "$FAKE_LOG" >"$LOGS/p7-switch-requests.log"
    summary_line=$(grep -n 'first-user="You are performing a context compaction' "$LOGS/p7-switch-requests.log" | head -1 | cut -d: -f1)
    main_line=$(grep -n 'first-user="seed turn' "$LOGS/p7-switch-requests.log" | head -1 | cut -d: -f1)
    { [ -n "$summary_line" ] && [ -n "$main_line" ] && [ "$summary_line" -lt "$main_line" ]; } \
      || die "the summarizer request must precede the run's request: $(cut -c1-120 "$LOGS/p7-switch-requests.log" | tr '\n' ' ')"
    ! grep -q 'first-user="seed turn 1:' "$LOGS/p7-switch-requests.log" \
      || die "the request after the switch still opens with the first seed turn"
    ok "summarizer called first; the run's request opens with a later seed turn"
  fi

  ph_opens_with_summary "$sidd" || die "the transcript must open with the summary and go on with a user message: $(ph_session_shape "$sidd")"
  count=$(ph_session_json "$sidd" '.messages | length')
  [ "$count" -lt 11 ] || die "the summarized turns must be gone ($count messages)"
  case "$(ph_session_json "$sidd" '.messages[1].content[:11]')" in
    'seed turn 1'*) die "the kept context still opens with the first seed turn" ;;
    'seed turn '*) ;;
    *) die "the kept context must open with a seed turn: $(ph_session_shape "$sidd")" ;;
  esac
  ok "the compacted context is persisted ($count messages, was 12); it opens with a later seed turn"
fi

# ── teardown ──────────────────────────────────────────────────────────
section "stop"
ph_stop_serve
# The scratch home holds the real provider key (encrypted at rest).
if [ "$REAL" = 1 ] && [ "${REG_KEEP:-0}" != "1" ]; then rm -rf "$PH_HOME"; fi
ok "woca serve stopped"
