#!/usr/bin/env bash
# A broadcast to a million users, with the OTP probe running alongside
# (PLAN §19).
#
#   make bench && make demo-broadcast              # USERS=100000 for a quick run
#
# Pass: the broadcast COMPLETED; invariants green; the cross-check found 0
# missing; the probe's end-to-end p99 during the broadcast is at most
# P99_FACTOR (2) times its p99 at idle. Results are in $OUT (demo-out).
#
# For the isolation experiment run it twice, the second time with
# PRIORITY_ISOLATION=false in the API and workers (docs/runbook.md).
source "$(dirname "$0")/lib.sh"

USERS=${USERS:-1000000}
IDLE_SECONDS=${IDLE_SECONDS:-30}
P99_FACTOR=${P99_FACTOR:-2}
TIMEOUT=${TIMEOUT:-3600}
LABEL=${LABEL:-isolation-${PRIORITY_ISOLATION:-true}}
require_stack
# A built binary, not go run: the probe is stopped with SIGTERM, which go run
# wouldn't pass on to it.
go build -o "$OUT/loadgen" ./cmd/loadgen
probe=("$OUT/loadgen" otp-probe -api "$API" -sink "$SINK" -key "$KEY" -out "$OUT")

step "Seed $USERS users (skipped if already there)"
ensure_seeded "$USERS"

step "The marketing template"
ensure_template "$OFFER_TEMPLATE"
curl -fsS -X POST "$SINK/ledger/reset" >/dev/null
info "sink ledger reset"

step "OTP probe at idle (${IDLE_SECONDS}s)"
"${probe[@]}" -label "$LABEL-idle" -duration "${IDLE_SECONDS}s" -settle 15s >"$OUT/$LABEL-idle.txt" \
  || fail "idle probe: $(cat "$OUT/$LABEL-idle.txt")"
cat "$OUT/$LABEL-idle.txt"

step "Start the probe for the broadcast"
"${probe[@]}" -label "$LABEL-during" -settle 60s >"$OUT/$LABEL-during.txt" 2>"$OUT/$LABEL-during.log" &
probe_pid=$!
trap 'kill "$probe_pid" 2>/dev/null || true' EXIT
sleep 3

step "POST /v1/broadcasts to everyone (email + push)"
body=$(jq -nc --arg k "demo-bc-$(date +%s)" --argjson d "$OFFER_DATA" '{
  idempotency_key: $k, kind: "weekend_offer", channels: ["email", "push"], audience: {all: true}, data: $d}')
accept=$(curl -sS -o "$OUT/last.json" -w '%{http_code} %{time_total}' -X POST "$API/v1/broadcasts" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d "$body")
[[ ${accept%% *} == 202 ]] || fail "broadcast returned ${accept%% *}: $(cat "$OUT/last.json")"
bid=$(jq -r .id "$OUT/last.json")
info "broadcast $bid accepted in ${accept#* }s, whatever the audience size"
echo "$bid" >"$OUT/$LABEL-broadcast-id"

step "Fan-out and delivery"
started=$SECONDS
wait_broadcast "$bid" COMPLETED "$TIMEOUT" || fail "broadcast is $(broadcast_status "$bid") after ${TIMEOUT}s"
took=$((SECONDS - started))
total=$(api GET "/v1/broadcasts/$bid" | jq '[.deliveries[]] | add')
info "$total deliveries in ${took}s ($((total / (took > 0 ? took : 1)))/s)"

step "Stop the probe"
kill -TERM "$probe_pid"
wait "$probe_pid" || fail "probe during the broadcast: $(cat "$OUT/$LABEL-during.txt" "$OUT/$LABEL-during.log")"
trap - EXIT
cat "$OUT/$LABEL-during.txt"

step "Invariants"
invariants "$bid"

step "Cross-check against the sink's ledger"
crosscheck "$bid"

step "OTP latency: idle vs during"
idle=$(jq .e2e.p99_ms "$OUT/$LABEL-idle.json")
during=$(jq .e2e.p99_ms "$OUT/$LABEL-during.json")
info "end-to-end p99: idle ${idle}ms, during ${during}ms (limit ${P99_FACTOR}×)"
awk -v d="$during" -v i="$idle" -v f="$P99_FACTOR" 'BEGIN { exit !(d <= i * f) }' \
  || fail "OTP p99 during the broadcast (${during}ms) is over ${P99_FACTOR}× idle (${idle}ms)"

pass "$total deliveries in ${took}s; nothing lost; OTP p99 ${idle}ms → ${during}ms"
