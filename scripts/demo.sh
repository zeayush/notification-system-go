#!/usr/bin/env bash
# The headline demo: one send reaches a phone (web push), an SMS and an
# email (PLAN §19).
#
#   ME_EMAIL=you@example.com ME_PHONE=+9198xxxxxxxx make demo
#
# Runs against whatever stack is up. For the real thing the worker needs real
# providers (FCM credentials, SMTP, MSG91 or Twilio) and PUBLIC_URL must be
# the HTTPS tunnel URL the phone opens (docs/runbook.md, "The live demo").
# Against the sink it still passes, except that nothing marks push
# DELIVERED; set PUSH_DELIVERED=0 then.
#
# Pass: push, SMS and email all SENT, and push DELIVERED (the service
# worker's receipt).
COMPOSE=${COMPOSE:-docker compose -f deploy/docker-compose.yml}
source "$(dirname "$0")/lib.sh"

ME=${ME:-demo_me}
ME_EMAIL=${ME_EMAIL:?set ME_EMAIL to your address}
ME_PHONE=${ME_PHONE:?set ME_PHONE to your number, E.164}
PUSH_DELIVERED=${PUSH_DELIVERED:-1}
require_stack

step "Create the user $ME"
upsert_user "$ME" "$(jq -nc --arg e "$ME_EMAIL" --arg p "$ME_PHONE" '{name: "Demo", email: $e, phone: $p}')"
info "email and phone stored; push needs a device"

step "Open the demo page on your phone and enable notifications for $ME"
info "${PUBLIC_URL:-$API}/demo/  (user ID: $ME)"
devices() { psql_q "SELECT count(*) FROM devices WHERE user_id = '$ME' AND disabled_at IS NULL"; }
has_device() { (($(devices) > 0)); }
wait_until 300 has_device || fail "no device registered for $ME within 5 minutes"
info "$(devices) device(s) registered"

step "One send: push + SMS + email"
in3days=$(date -u -d '+3 days' +%F 2>/dev/null || date -u -v+3d +%F)
in5days=$(date -u -d '+5 days' +%F 2>/dev/null || date -u -v+5d +%F)
expires=$(date -u -d '+2 hours' +%FT%TZ 2>/dev/null || date -u -v+2H +%FT%TZ)
body=$(jq -nc --arg me "$ME" --arg ci "$in3days" --arg co "$in5days" --arg ex "$expires" --arg k "demo-$(date +%s)" '{
  idempotency_key: $k, kind: "waitlist_offer", channels: ["push", "sms", "email"],
  to: {user_id: $me},
  data: {check_in: $ci, check_out: $co, hotel_name: "Seaview Residency",
         offer_link: "https://hotel.example/offer/DEMO", offer_expires_at: $ex}}')
code=$(api_code POST /v1/notifications "$body")
[[ $code == 202 ]] || fail "send returned $code: $(cat "$OUT/last.json")"
id=$(jq -r .id "$OUT/last.json")
info "notification $id"

step "Watch the timeline"
for ch in push sms email; do
  wait_sent "$id" "$ch" 60 || fail "$ch is $(delivery_of "$id" "$ch" status) ($(delivery_of "$id" "$ch" last_error))"
  info "$ch: $(delivery_of "$id" "$ch" status) via $(delivery_of "$id" "$ch" provider)"
done
if ((PUSH_DELIVERED)); then
  pushed() { [[ $(delivery_of "$id" push status) =~ ^(DELIVERED|OPENED|CLICKED)$ ]]; }
  wait_until 60 pushed || fail "push is $(delivery_of "$id" push status), want DELIVERED (is the page's service worker running?)"
  info "push: $(delivery_of "$id" push status) (the phone's receipt)"
fi
api GET "/v1/notifications/$id" | jq '[.deliveries[] | {channel, status, provider, events: [.events[]?.type]}]'

pass "one send reached the phone, the SMS inbox and the mailbox"
