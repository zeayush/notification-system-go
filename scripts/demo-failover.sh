#!/usr/bin/env bash
# SMS failover and the circuit breaker (PLAN §19): MSG91 fails every send,
# SMS keeps going out through Twilio, the breaker opens; MSG91 recovers, a
# half-open probe closes the breaker, and SMS goes back to MSG91.
#
#   make bench && make demo-failover
#
# Pass: every SMS in the outage was sent by twilio with a failover event;
# notif_breaker_state{provider="msg91"} reached 2 (open); after recovery the
# last five SMS were sent by msg91.
source "$(dirname "$0")/lib.sh"

BATCH=${BATCH:-30}
OPEN_FOR=${BREAKER_OPEN_FOR_SECONDS:-30} # BREAKER_OPEN_FOR in the workers
USER_ID=demo_failover
run=$(date +%s)
require_stack
trap 'api POST /admin/chaos/msg91 "{}" >/dev/null 2>&1 || true' EXIT

# sms N PREFIX: sends one hold_expiring SMS; prints the notification ID.
sms() {
  local body code
  body=$(jq -nc --arg u "$USER_ID" --arg k "$2-$run-$1" --arg ex "$(date -u -d '+1 hour' +%FT%TZ 2>/dev/null || date -u -v+1H +%FT%TZ)" '{
    idempotency_key: $k, kind: "hold_expiring", channels: ["sms"], priority: "high",
    to: {user_id: $u},
    data: {reservation_id: "R-FO", pay_link: "https://hotel.example/pay/R-FO", hold_expires_at: $ex}}')
  code=$(api_code POST /v1/notifications "$body")
  [[ $code == 202 ]] || fail "send $2 $1 returned $code: $(cat "$OUT/last.json")"
  jq -r .id "$OUT/last.json"
}

step "A user with a phone; chaos off"
upsert_user "$USER_ID" '{"name":"Failover demo","phone":"+919812300001"}'
api POST /admin/chaos/msg91 '{}' >/dev/null
sleep 1.5 # workers cache chaos settings for a second
info "breaker msg91 = $(metric 'notif_breaker_state{provider="msg91"}')"

step "MSG91 fails every send (chaos error_rate=1); $BATCH SMS"
api POST /admin/chaos/msg91 '{"error_rate":1}' >/dev/null
sleep 1.5
ids=()
for i in $(seq "$BATCH"); do ids+=("$(sms "$i" outage)"); done
for id in "${ids[@]}"; do
  wait_sent "$id" sms 60 || fail "outage SMS $id is $(delivery_of "$id" sms status): $(delivery_of "$id" sms last_error)"
done
twilio=0 failovers=0
for id in "${ids[@]}"; do
  [[ $(delivery_of "$id" sms provider) == twilio ]] && twilio=$((twilio + 1))
  api GET "/v1/notifications/$id" | jq -e '[.deliveries[] | select(.channel == "sms") | .events[]?.type] | index("failover") != null' \
    >/dev/null && failovers=$((failovers + 1))
done
assert_eq "SMS sent by twilio" "$twilio" "$BATCH"
info "$failovers of $BATCH timelines show a failover event (the rest went straight to twilio: the breaker was open)"
((failovers > 0)) || fail "no failover events"
state=$(metric 'notif_breaker_state{provider="msg91"}')
assert_eq "breaker msg91 (2 = open)" "$state" 2

step "MSG91 recovers (chaos off); wait out the open period (${OPEN_FOR}s)"
api POST /admin/chaos/msg91 '{}' >/dev/null
sleep $((OPEN_FOR + 5))

step "Warm up: one SMS at a time until each worker's half-open probe has closed its breaker"
consecutive=0
for i in $(seq 20); do
  id=$(sms "$i" warmup)
  wait_sent "$id" sms 30 || fail "warm-up SMS $id is $(delivery_of "$id" sms status)"
  if [[ $(delivery_of "$id" sms provider) == msg91 ]]; then consecutive=$((consecutive + 1)); else consecutive=0; fi
  ((consecutive >= 4)) && break
done
((consecutive >= 4)) || fail "MSG91 didn't take traffic back within 20 SMS"
info "breaker msg91 = $(metric 'notif_breaker_state{provider="msg91"}')"

step "Five more SMS"
for i in 1 2 3 4 5; do
  id=$(sms "$i" after)
  wait_sent "$id" sms 30 || fail "SMS $id is $(delivery_of "$id" sms status)"
  assert_eq "SMS $i provider" "$(delivery_of "$id" sms provider)" msg91
done

pass "SMS survived a full MSG91 outage through Twilio, and returned to MSG91 once it recovered"
