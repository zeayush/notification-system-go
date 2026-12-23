#!/usr/bin/env bash
# A user unsubscribes while a broadcast is going out, and gets nothing more
# (PLAN §19): the worker re-reads preferences when it claims a delivery, so
# rows planned before the opt-out are skipped too.
#
#   make bench && make demo-unsubscribe
#
# The sink's SMTP latency knob slows email down, so the broadcast is still
# in flight when the user clicks the one-click unsubscribe link from an
# earlier marketing email (RFC 8058, the same link a mail client uses).
#
# Pass: the user's broadcast email was PENDING when they unsubscribed, and
# ended SKIPPED opted_out; everyone else's was sent; invariants green.
source "$(dirname "$0")/lib.sh"

N=${N:-2000}
LATENCY_MS=${LATENCY_MS:-500}
COHORT=unsub_demo
LAST=$(printf 'demo_unsub_%04d' $((N - 1)))
require_stack
trap 'curl -fsS -X POST "$SINK/knobs/smtp" -d "{}" >/dev/null 2>&1 || true' EXIT

step "$N users in cohort $COHORT; $LAST is last in line"
psql_q "INSERT INTO users (id, name, email, attrs)
        SELECT format('demo_unsub_%s', lpad(i::text, 4, '0')), format('Guest %s', i),
               format('demo_unsub_%s@example.com', lpad(i::text, 4, '0')), '{\"cohort\":\"$COHORT\"}'
          FROM generate_series(0, $((N - 1))) i
        ON CONFLICT (id) DO NOTHING" >/dev/null
api PUT "/v1/users/$LAST/preferences" '{"marketing":{"email":true}}' >/dev/null
ensure_template "$OFFER_TEMPLATE"

step "An earlier marketing email to $LAST, for its unsubscribe link"
code=$(api_code POST /v1/notifications "$(jq -nc --arg k "demo-unsub-first-$(date +%s)" --arg u "$LAST" \
  --argjson d "$OFFER_DATA" '{idempotency_key: $k, kind: "weekend_offer", channels: ["email"], to: {user_id: $u}, data: $d}')")
[[ $code == 202 ]] || fail "send returned $code: $(cat "$OUT/last.json")"
first=$(jq -r .id "$OUT/last.json")
wait_sent "$first" email 30 || fail "first email is $(delivery_of "$first" email status)"
did=$(delivery_of "$first" email id)
unsub=$(curl -fsS "$SINK/smtp/messages/$did" | jq -r '.headers["List-Unsubscribe"]' | tr -d '<>')
[[ $unsub == http* ]] || fail "no List-Unsubscribe URL on the first email"
info "unsubscribe link: ${unsub%%/u/*}/u/…"

step "Slow email down (sink SMTP latency ${LATENCY_MS}ms) and broadcast to the cohort"
curl -fsS -X POST "$SINK/knobs/smtp" -d "{\"latency_ms\":$LATENCY_MS}" >/dev/null
bid=$(broadcast_create "$(jq -nc --arg k "demo-unsub-$(date +%s)" --arg c "$COHORT" --argjson d "$OFFER_DATA" '{
  idempotency_key: $k, kind: "weekend_offer", channels: ["email"], audience: {attrs: {cohort: $c}}, data: $d}')")
info "broadcast $bid"

step "Once the first emails are out, $LAST clicks unsubscribe"
sending() { api GET "/v1/broadcasts/$bid" | jq -e '(.deliveries.SENT // 0) >= 50' >/dev/null; }
wait_until 120 sending || fail "the broadcast didn't start sending"
before=$(psql_q "SELECT status FROM deliveries WHERE notification_id = '$bid' AND user_id = '$LAST' AND channel = 'email'")
info "$LAST's broadcast email is $before"
[[ $before == PENDING ]] || fail "$LAST's email was already $before: raise N or LATENCY_MS"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$unsub" -d 'List-Unsubscribe=One-Click')
assert_eq "one-click unsubscribe" "$code" 200
info "marketing email for $LAST: $(api GET "/v1/users/$LAST/preferences" | jq .preferences.marketing.email)"

step "Wait for the broadcast"
wait_broadcast "$bid" COMPLETED 600 || fail "broadcast is $(broadcast_status "$bid")"
after=$(psql_q "SELECT status || ' ' || coalesce(skip_reason, '') FROM deliveries
                 WHERE notification_id = '$bid' AND user_id = '$LAST' AND channel = 'email'")
assert_eq "$LAST's broadcast email" "$after" "SKIPPED opted_out"
others=$(psql_q "SELECT count(*) FROM deliveries WHERE notification_id = '$bid' AND user_id <> '$LAST'
                  AND status NOT IN ('SENT', 'DELIVERED', 'OPENED', 'CLICKED')")
assert_eq "other cohort emails not sent" "$others" 0

step "Invariants (includes: nothing sent after an opt-out)"
invariants "$bid"

pass "$LAST unsubscribed mid-broadcast and received nothing more"
