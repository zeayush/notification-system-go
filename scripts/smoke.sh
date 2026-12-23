#!/usr/bin/env bash
# Done-when checks so far: compose dev slice + migrate + API, then curl the
# Day 1 surface (users, preferences, auth, metrics), the Day 2 surface (the
# seeded templates and their preview), the Day 3 send path (accept,
# enqueue, replay, timeline), the Day 4 worker (sink sends, retries), Day 5
# email tracking (open, click, unsubscribe), Day 6 push (the sink's FCM
# fake, dead tokens, push receipts), Day 7 SMS (delivery reports, the
# reconciler, chaos, failover and the circuit breaker), Day 8 (expiry,
# send_at, dead letters and redrive, metrics, degraded /readyz) and Day 9
# (broadcasts: accept, replay, complete, empty audience, cancel).
# Needs Docker, Go and jq. Leaves the compose stack running. Each day appends
# its checks.
set -euo pipefail

cd "$(dirname "$0")/.."

API=http://127.0.0.1:18080
export HTTP_ADDR=127.0.0.1:18080
export DATABASE_URL=${DATABASE_URL:-postgres://notify:notify@localhost:5432/notify?sslmode=disable}
export LOG_FORMAT=text
export ADMIN_BOOTSTRAP_KEY=${ADMIN_BOOTSTRAP_KEY:-$(go run ./cmd/migrate keygen)}
# Tracking links point at this API; the API and the worker share the key.
export PUBLIC_URL=$API
export TRACKING_KEYS=${TRACKING_KEYS:-1:$(head -c 32 /dev/urandom | base64 | tr -d '\n')}
# The SMS delivery-report webhooks: the API verifies, the sink's fakes call.
export MSG91_WEBHOOK_SECRET=smoke-dlr-$RANDOM$RANDOM
export TWILIO_AUTH_TOKEN=smoke-twilio-$RANDOM$RANDOM
KEY=$ADMIN_BOOTSTRAP_KEY

docker compose -f deploy/docker-compose.yml up -d --wait postgres redis
go run ./cmd/migrate

go build -o /tmp/notify-api ./cmd/api
/tmp/notify-api >/tmp/notify-api.log 2>&1 &
PIDS=($!)
trap 'kill "${PIDS[@]}" 2>/dev/null || true' EXIT

for _ in $(seq 50); do
  curl -fsS "$API/readyz" >/dev/null 2>&1 && break
  sleep 0.2
done
curl -fsS "$API/readyz" | jq -e '.status == "ready"' >/dev/null

auth=(-H "Authorization: Bearer $KEY")
fail() { echo "FAIL: $*" >&2; cat /tmp/notify-api.log >&2; exit 1; }

user=$(curl -fsS -X PUT "$API/v1/users/guest_42" "${auth[@]}" \
  -d '{"name":"Asha","email":"Asha@Example.com","phone":"+919812345678"}')
echo "$user" | jq -e '.email == "asha@example.com" and .phone == "+919812345678"' >/dev/null \
  || fail "user upsert: $user"

prefs=$(curl -fsS -X PUT "$API/v1/users/guest_42/preferences" "${auth[@]}" -d '{"marketing":{"sms":true}}')
echo "$prefs" | jq -e '.preferences.marketing.sms == true and .mandatory == ["security"]' >/dev/null \
  || fail "preferences: $prefs"

code=$(curl -s -o /dev/null -w '%{http_code}' -X PUT "$API/v1/users/guest_42/preferences" "${auth[@]}" \
  -d '{"security":{"sms":false}}')
[[ $code == 400 ]] || fail "mandatory category change returned $code, want 400"

code=$(curl -s -o /dev/null -w '%{http_code}' "$API/v1/users/guest_42")
[[ $code == 401 ]] || fail "unauthenticated request returned $code, want 401"

curl -fsS "$API/metrics" | grep -q 'notif_api_requests_total{code="200",route="PUT /v1/users/{id}"}' \
  || fail "route-labelled metric missing"

echo "Day 1 smoke: OK"

# --- Day 2: templates --------------------------------------------------------

tmpl=$(curl -fsS "$API/v1/templates/booking_confirmed" "${auth[@]}")
echo "$tmpl" | jq -e '.active_version >= 1 and (.versions | length) >= 1' >/dev/null \
  || fail "seeded template: $tmpl"

# The PLAN's done-when payload: every channel renders, with no errors.
preview=$(curl -fsS -X POST "$API/v1/templates/booking_confirmed/preview" "${auth[@]}" \
  -d '{"locale":"en","data":{"reservation_id":"R1","check_in":"2027-01-24","amount_paise":845000}}')
echo "$preview" | jq -e '
  (.channels | map(.channel) | sort) == ["email","push","sms"]
  and all(.channels[]; .error == null)
  and (.channels[] | select(.channel == "sms") | .rendered.body | contains("Rs. 8,450.00"))
  and (.channels[] | select(.channel == "email") | .rendered.html | contains("₹8,450.00"))
' >/dev/null || fail "preview: $preview"

# Missing data is reported per channel, still 200.
preview=$(curl -fsS -X POST "$API/v1/templates/booking_confirmed/preview" "${auth[@]}" \
  -d '{"data":{"reservation_id":"R1"}}')
echo "$preview" | jq -e '.channels[] | select(.channel == "sms") | .error | contains("check_in")' >/dev/null \
  || fail "preview with missing data: $preview"

code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/v1/templates/booking_confirmed/preview" \
  -H "Authorization: Bearer $(go run ./cmd/migrate keygen)" -d '{}')
[[ $code == 401 ]] || fail "preview with an unknown key returned $code, want 401"

echo "Day 2 smoke: OK"

# --- Day 3: the send path ----------------------------------------------------

# The stack outlives the script, so keys are unique per run and stream
# lengths are compared before and after (no worker consumes them yet).
xlen() { docker compose -f deploy/docker-compose.yml exec -T redis redis-cli XLEN "$1" | tr -d '\r'; }
key="smoke-$(date +%s)-$RANDOM"
send_body='{"idempotency_key":"'"$key"'","kind":"booking_confirmed","channels":["email","whatsapp","push"],
  "to":{"user_id":"guest_42","email":"asha@example.com"},
  "data":{"reservation_id":"R1","check_in":"2027-01-24","amount_paise":845000}}'
email_before=$(xlen q:email:high)

code=$(curl -sS -o /tmp/send1.json -D /tmp/send1.h -w '%{http_code}' -X POST "$API/v1/notifications" \
  "${auth[@]}" -d "$send_body")
[[ $code == 202 ]] || fail "send returned $code: $(cat /tmp/send1.json)"
jq -e '
  [.deliveries[] | {channel, status, reason}] == [
    {"channel":"email","status":"PENDING","reason":null},
    {"channel":"whatsapp","status":"SKIPPED","reason":"unsupported_channel"},
    {"channel":"push","status":"SKIPPED","reason":"no_device"}]
' /tmp/send1.json >/dev/null || fail "send body: $(cat /tmp/send1.json)"
[[ $(xlen q:email:high) == $((email_before + 1)) ]] || fail "q:email:high did not grow by one"

# Replay: 200, the header, and the same bytes (A8).
code=$(curl -sS -o /tmp/send2.json -D /tmp/send2.h -w '%{http_code}' -X POST "$API/v1/notifications" \
  "${auth[@]}" -d "$send_body")
[[ $code == 200 ]] || fail "replay returned $code"
grep -qi '^Idempotent-Replayed: true' /tmp/send2.h || fail "replay header missing"
cmp -s /tmp/send1.json /tmp/send2.json || fail "replay body differs: $(cat /tmp/send1.json) vs $(cat /tmp/send2.json)"
[[ $(xlen q:email:high) == $((email_before + 1)) ]] || fail "the replay enqueued again"

# Same key, different body.
code=$(curl -s -o /tmp/send3.json -w '%{http_code}' -X POST "$API/v1/notifications" "${auth[@]}" \
  -d "${send_body/R1/R2}")
[[ $code == 422 ]] && jq -e '.code == "idempotency_key_reused"' /tmp/send3.json >/dev/null \
  || fail "reused key returned $code: $(cat /tmp/send3.json)"

# Timeline and history.
id=$(jq -r .id /tmp/send1.json)
timeline=$(curl -fsS "$API/v1/notifications/$id" "${auth[@]}")
echo "$timeline" | jq -e '(.deliveries | length) == 3 and .kind == "booking_confirmed"
  and (.deliveries[] | select(.channel == "email") | .address | contains("asha@") | not)' >/dev/null \
  || fail "timeline: $timeline"
history=$(curl -fsS "$API/v1/users/guest_42/deliveries?limit=2" "${auth[@]}")
echo "$history" | jq -e '(.deliveries | length) == 2 and (.next_cursor | length) > 0' >/dev/null \
  || fail "history: $history"

echo "Day 3 smoke: OK"

# --- Day 4: the worker -------------------------------------------------------

SINK=http://127.0.0.1:18090
go build -o /tmp/notify-sink ./cmd/sink
go build -o /tmp/notify-worker ./cmd/worker
/tmp/notify-sink -addr 127.0.0.1:18090 -smtp-addr 127.0.0.1:12525 \
  -msg91-dlr-url "$API/webhooks/msg91/$MSG91_WEBHOOK_SECRET" -twilio-token "$TWILIO_AUTH_TOKEN" \
  >/tmp/notify-sink.log 2>&1 &
PIDS+=($!)
for _ in $(seq 50); do curl -fsS "$SINK/healthz" >/dev/null 2>&1 && break; sleep 0.2; done
curl -fsS -X POST "$SINK/ledger/reset" >/dev/null

# Short backoff, breaker and reconciler periods so the checks below finish
# quickly. Every provider is one of the sink's fakes.
METRICS_ADDR=127.0.0.1:19091 SINK_URL=$SINK RETRY_BASE=200ms RETRY_CAP=1s SWEEP_INTERVAL=2s \
  SMTP_HOST=127.0.0.1 SMTP_PORT=12525 SMTP_TLS=none \
  FCM_ENDPOINT=$SINK FCM_PROJECT_ID=smoke \
  MSG91_BASE_URL=$SINK TWILIO_BASE_URL=$SINK BREAKER_OPEN_FOR=2s RECONCILE_EVERY=1s SWEEP_ENQUEUE_GRACE=1s \
  FANOUT_PLAN_POLL=200ms FANOUT_FINALISE_EVERY=1s \
  /tmp/notify-worker >/tmp/notify-worker.log 2>&1 &
PIDS+=($!)

wfail() { echo "FAIL: $*" >&2; tail -50 /tmp/notify-worker.log >&2; exit 1; }
# status_of ID [CHANNEL]: that channel's delivery status in the timeline
# (default email).
status_of() {
  curl -fsS "$API/v1/notifications/$1" "${auth[@]}" \
    | jq -r --arg ch "${2:-email}" '.deliveries[] | select(.channel == $ch) | .status'
}
email_status() { status_of "$1" email; }
wait_status() { # ID STATUS SECONDS [CHANNEL]
  for _ in $(seq $(($3 * 5))); do [[ $(status_of "$1" "${4:-email}") == "$2" ]] && return 0; sleep 0.2; done
  return 1
}

# The Day 3 send is picked up and sent.
wait_status "$id" SENT 15 || wfail "Day 3 email is $(email_status "$id"), want SENT"
curl -fsS "$SINK/ledger/summary" | jq -e '.received >= 1 and .duplicates == 0' >/dev/null \
  || wfail "sink ledger: $(curl -fsS "$SINK/ledger/summary")"

# Retries: the sink's SMTP server rejects everything with a 4xx, then
# recovers. (A 5xx would be permanent: FAILED, not RETRY.)
curl -fsS -X POST "$SINK/knobs/smtp" -d '{"error_rate":1,"error_status":451}' >/dev/null
key2="smoke-retry-$(date +%s)-$RANDOM"
code=$(curl -sS -o /tmp/send4.json -w '%{http_code}' -X POST "$API/v1/notifications" "${auth[@]}" \
  -d '{"idempotency_key":"'"$key2"'","kind":"booking_confirmed","channels":["email"],
       "to":{"user_id":"guest_42","email":"asha@example.com"},
       "data":{"reservation_id":"R9","check_in":"2027-01-24","amount_paise":100}}')
[[ $code == 202 ]] || fail "retry send returned $code: $(cat /tmp/send4.json)"
id2=$(jq -r .id /tmp/send4.json)
wait_status "$id2" RETRY 10 || wfail "with the sink failing, email is $(email_status "$id2"), want RETRY"
curl -fsS -X POST "$SINK/knobs/smtp" -d '{}' >/dev/null
wait_status "$id2" SENT 15 || wfail "after recovery, email is $(email_status "$id2"), want SENT"
curl -fsS "$API/v1/notifications/$id2" "${auth[@]}" \
  | jq -e '[.deliveries[] | select(.channel == "email") | .events[]?.type] | index("retry_scheduled") != null' >/dev/null \
  || wfail "no retry_scheduled event in the timeline"

curl -fsS "http://127.0.0.1:19091/metrics" | grep -q '^notif_deliveries_total{channel="email",provider="smtp",result="sent"}' \
  || wfail "worker metric notif_deliveries_total missing"

echo "Day 4 smoke: OK"

# --- Day 5: email tracking ----------------------------------------------------

# booking_held has a CTA link ("Pay now"); its category, transactional, can
# be unsubscribed from.
pay_link='https://hotel.example/pay/R5?src=email&step=2'
key3="smoke-track-$(date +%s)-$RANDOM"
code=$(curl -sS -o /tmp/send5.json -w '%{http_code}' -X POST "$API/v1/notifications" "${auth[@]}" \
  -d '{"idempotency_key":"'"$key3"'","kind":"booking_held","channels":["email"],
       "to":{"user_id":"guest_42","email":"asha@example.com"},
       "data":{"reservation_id":"R5","check_in":"2027-01-24","check_out":"2027-01-26","amount_paise":845000,
               "hold_expires_at":"2027-01-10T18:30:00Z","pay_link":"'"$pay_link"'"}}')
[[ $code == 202 ]] || fail "tracked send returned $code: $(cat /tmp/send5.json)"
id3=$(jq -r .id /tmp/send5.json)
wait_status "$id3" SENT 15 || wfail "tracked email is $(email_status "$id3"), want SENT"
did=$(curl -fsS "$API/v1/notifications/$id3" "${auth[@]}" | jq -r '.deliveries[] | select(.channel == "email") | .id')

# The message as the sink's SMTP server received it.
curl -fsS "$SINK/smtp/messages/$did" >/tmp/msg5.json || wfail "the sink has no message for $did"
jq -e --arg mid "<$did@notify.local>" '
  .message_id == $mid
  and .headers["List-Unsubscribe-Post"] == "List-Unsubscribe=One-Click"
  and .headers["Auto-Submitted"] == "auto-generated"
  and (.headers["List-Unsubscribe"] | startswith("<'"$API"'/u/"))
' /tmp/msg5.json >/dev/null || wfail "message headers: $(jq -c '{message_id, headers}' /tmp/msg5.json)"
html=$(jq -r .html /tmp/msg5.json)
pixel=$(grep -oE "$API/t/o/[A-Za-z0-9_-]+\.gif" <<<"$html" | head -1)
click=$(grep -oE "href=\"$API/t/c/[^\"]+\"" <<<"$html" | head -1 | sed -e 's/^href="//' -e 's/"$//' -e 's/&amp;/\&/g')
unsub=$(jq -r '.headers["List-Unsubscribe"]' /tmp/msg5.json | tr -d '<>')
[[ -n $pixel && -n $click ]] || wfail "no pixel or tracked link in: $html"
# The layout's unsubscribe link is the header's URL, not click-tracked.
grep -qF "href=\"$unsub\"" <<<"$html" || wfail "footer unsubscribe link differs from List-Unsubscribe"

# Open: the pixel is a GIF, and the delivery moves to OPENED.
ct=$(curl -fsS -o /dev/null -w '%{content_type}' "$pixel")
[[ $ct == image/gif ]] || fail "pixel content type $ct"
wait_status "$id3" OPENED 5 || fail "after the pixel, email is $(email_status "$id3"), want OPENED"
# A bad token still gets the GIF, and records nothing.
code=$(curl -s -o /dev/null -w '%{http_code}' "$API/t/o/not-a-token.gif")
[[ $code == 200 ]] || fail "bad pixel token returned $code, want 200"

# Click: a 302 to the original link, and CLICKED.
read -r code location < <(curl -s -o /dev/null -w '%{http_code} %{redirect_url}\n' "$click")
[[ $code == 302 && $location == "$pay_link" ]] || fail "click returned $code → $location, want 302 → $pay_link"
wait_status "$id3" CLICKED 5 || fail "after the click, email is $(email_status "$id3"), want CLICKED"
curl -fsS "$API/v1/notifications/$id3" "${auth[@]}" \
  | jq -e '[.deliveries[] | select(.channel == "email") | .events[]?.type] as $t
           | ($t | index("opened")) != null and ($t | index("clicked")) != null' >/dev/null \
  || fail "no opened/clicked events in the timeline"

# A tampered target: 400 and no redirect.
headers=$(curl -s -o /dev/null -D - "${click/hotel.example/evil.example}")
grep -q '^HTTP/[0-9.]* 400' <<<"$headers" || fail "tampered click: $(head -1 <<<"$headers")"
grep -qi '^location:' <<<"$headers" && fail "tampered click redirected"

# Unsubscribe: GET only shows the page; the RFC 8058 POST unsubscribes.
pref() { curl -fsS "$API/v1/users/guest_42/preferences" "${auth[@]}" | jq -r '.preferences.transactional.email'; }
curl -fsS "$unsub" | grep -q '<form method="post">' || fail "unsubscribe page has no form"
[[ $(pref) == true ]] || fail "GET unsubscribed (transactional email is $(pref))"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$unsub" -d 'List-Unsubscribe=One-Click')
[[ $code == 200 ]] || fail "one-click unsubscribe returned $code"
[[ $(pref) == false ]] || fail "after unsubscribe, transactional email is $(pref), want false"

# Restore it, so the next run starts from the same state.
curl -fsS -X PUT "$API/v1/users/guest_42/preferences" "${auth[@]}" -d '{"transactional":{"email":true}}' >/dev/null

echo "Day 5 smoke: OK"

# --- Day 6: push --------------------------------------------------------------

# Two browsers for guest_42: one live, one whose token FCM no longer knows
# (the sink's FCM fake answers UNREGISTERED for "dead*").
live="ok-smoke-$RANDOM$RANDOM"
dead="dead-smoke-$RANDOM$RANDOM"
for tok in "$live" "$dead"; do
  curl -fsS -X POST "$API/v1/users/guest_42/devices" "${auth[@]}" -d '{"platform":"web","token":"'"$tok"'"}' >/dev/null \
    || fail "register device $tok"
done

key4="smoke-push-$(date +%s)-$RANDOM"
code=$(curl -sS -o /tmp/send6.json -w '%{http_code}' -X POST "$API/v1/notifications" "${auth[@]}" \
  -d '{"idempotency_key":"'"$key4"'","kind":"booking_held","channels":["push"],
       "to":{"user_id":"guest_42"},
       "data":{"reservation_id":"R6","check_in":"2027-01-24","check_out":"2027-01-26","amount_paise":845000,
               "hold_expires_at":"2027-01-10T18:30:00Z","pay_link":"'"$pay_link"'"}}')
[[ $code == 202 ]] || fail "push send returned $code: $(cat /tmp/send6.json)"
id4=$(jq -r .id /tmp/send6.json)
# One live device is enough for SENT; the dead one is disabled on the way.
wait_status "$id4" SENT 15 push || wfail "push is $(status_of "$id4" push), want SENT"
did4=$(curl -fsS "$API/v1/notifications/$id4" "${auth[@]}" | jq -r '.deliveries[] | select(.channel == "push") | .id')
curl -fsS "$API/v1/notifications/$id4" "${auth[@]}" \
  | jq -e '[.deliveries[] | select(.channel == "push") | .events[]?.type] | index("token_invalidated") != null' >/dev/null \
  || wfail "no token_invalidated event for the dead device"

# What FCM received for the live device: web pushes are data-only, with a
# receipt token and a click-tracked link.
curl -fsS "$SINK/fcm/messages/$did4" >/tmp/push6.json || wfail "the sink has no push for $did4"
msg=$(jq -c --arg t "$live" '.[] | select(.token == $t) | .message' /tmp/push6.json)
jq -e '.notification == null and .data.title == "Your room is on hold" and .webpush.headers.Urgency == "high"' <<<"$msg" >/dev/null \
  || wfail "push message: $msg"
rt=$(jq -r .data.rt <<<"$msg")
plink=$(jq -r .data.link <<<"$msg")
[[ $plink == "$API/t/c/"* ]] || wfail "push link is not click-tracked: $plink"
jq -e --arg t "$dead" 'map(select(.token == $t)) | length == 0' /tmp/push6.json >/dev/null \
  || wfail "the sink accepted the dead token"

# Receipts from the device: delivered, then opened. A bad token is a 400.
receipt() { curl -s -o /dev/null -w '%{http_code}' -X POST "$API/v1/receipts/push" -d '{"rt":"'"$1"'","event":"'"$2"'"}'; }
[[ $(receipt "$rt" delivered) == 204 ]] || fail "delivered receipt"
wait_status "$id4" DELIVERED 5 push || fail "after delivered, push is $(status_of "$id4" push)"
[[ $(receipt "$rt" opened) == 204 ]] || fail "opened receipt"
wait_status "$id4" OPENED 5 push || fail "after opened, push is $(status_of "$id4" push)"
[[ $(receipt "${rt}x" opened) == 400 ]] || fail "a bad receipt token was not refused"
[[ $(receipt "$rt" clicked) == 400 ]] || fail "an unknown receipt event was not refused"

# The tap opens the tracked link: a 302 to the pay link, and CLICKED.
read -r code location < <(curl -s -o /dev/null -w '%{http_code} %{redirect_url}\n' "$plink")
[[ $code == 302 && $location == "$pay_link" ]] || fail "push click returned $code → $location"
wait_status "$id4" CLICKED 5 push || fail "after the click, push is $(status_of "$id4" push)"

curl -fsS "http://127.0.0.1:19091/metrics" | grep -q '^notif_deliveries_total{channel="push",provider="fcm",result="sent"}' \
  || wfail "no push sent through fcm in the worker metrics"

# Leave guest_42 with no live devices, so the next run starts the same.
curl -fsS -o /dev/null -X DELETE "$API/v1/users/guest_42/devices/$live" "${auth[@]}"

echo "Day 6 smoke: OK"

# --- Day 7: SMS, delivery reports, failover, breaker ---------------------------

admin_auth=(-H "Authorization: Bearer $KEY")
sms_send() { # KEY → the notification ID
  curl -fsS -X POST "$API/v1/notifications" "${auth[@]}" \
    -d '{"idempotency_key":"'"$1"'","kind":"booking_confirmed","channels":["sms"],
         "to":{"user_id":"guest_42","phone":"+919812345678"},
         "data":{"reservation_id":"R7","check_in":"2027-01-24","amount_paise":100}}' | jq -r .id
}
sms_field() { # ID FIELD
  curl -fsS "$API/v1/notifications/$1" "${auth[@]}" | jq -r --arg f "$2" '.deliveries[] | select(.channel == "sms") | .[$f]'
}
breaker() { # PROVIDER → the msg91/twilio breaker gauge
  curl -fsS "http://127.0.0.1:19091/metrics" | awk -v p="$1" '$1 == "notif_breaker_state{provider=\""p"\"}" {print $2}'
}

# The receipt race: the sink's MSG91 reports delivery the moment it accepts,
# usually before the worker has stored the request ID. The DLR is parked and
# the reconciler applies it: DELIVERED, with exactly one delivered event.
run7=$(date +%s)-$RANDOM
id7=$(sms_send "smoke-sms-$run7")
wait_status "$id7" DELIVERED 15 sms || wfail "sms is $(status_of "$id7" sms), want DELIVERED"
[[ $(sms_field "$id7" provider) == msg91 ]] || wfail "sms went through $(sms_field "$id7" provider), want msg91"
curl -fsS "$API/v1/notifications/$id7" "${auth[@]}" \
  | jq -e '[.deliveries[] | select(.channel == "sms") | .events[]? | select(.type == "delivered")] | length == 1' >/dev/null \
  || fail "want exactly one delivered event"

# A forged Twilio callback: 403.
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/webhooks/twilio/status?d=$id7" \
  -H 'X-Twilio-Signature: forged' -d 'MessageStatus=failed')
[[ $code == 403 ]] || fail "forged Twilio callback returned $code, want 403"
# A wrong MSG91 secret: 404, as if there were no such route.
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/webhooks/msg91/wrong" -d '[]')
[[ $code == 404 ]] || fail "wrong MSG91 secret returned $code, want 404"

# Failover: MSG91 fails every send (chaos, through Redis, to every worker).
# SMS goes out through Twilio within the same attempt, and Twilio's signed
# callback makes it DELIVERED.
curl -fsS -X POST "$API/admin/chaos/msg91" "${admin_auth[@]}" -d '{"error_rate":1}' >/dev/null
curl -fsS "$API/admin/chaos" "${admin_auth[@]}" | jq -e '.msg91.error_rate == 1 and .twilio.error_rate == 0' >/dev/null \
  || fail "chaos settings: $(curl -fsS "$API/admin/chaos" "${admin_auth[@]}")"
sleep 1.5 # workers cache chaos settings for a second
ids=()
for i in $(seq 6); do ids+=("$(sms_send "smoke-failover-$run7-$i")"); done
for i in "${ids[@]}"; do
  wait_status "$i" DELIVERED 15 sms || wfail "failover sms is $(status_of "$i" sms), want DELIVERED"
  [[ $(sms_field "$i" provider) == twilio ]] || wfail "failover sms went through $(sms_field "$i" provider)"
done
curl -fsS "$API/v1/notifications/${ids[0]}" "${auth[@]}" \
  | jq -e '[.deliveries[] | select(.channel == "sms") | .events[]?.type] | index("failover") != null' >/dev/null \
  || wfail "no failover event"
# Five failures in a row opened MSG91's breaker; Twilio's is closed.
[[ $(breaker msg91) == 2 && $(breaker twilio) == 0 ]] \
  || wfail "breakers: msg91 $(breaker msg91) twilio $(breaker twilio); want 2 and 0"

# Recovery: chaos off; after BREAKER_OPEN_FOR one probe goes to MSG91 and
# closes the breaker.
curl -fsS -X POST "$API/admin/chaos/msg91" "${admin_auth[@]}" -d '{}' >/dev/null
sleep 3
id8=$(sms_send "smoke-recovered-$run7")
wait_status "$id8" DELIVERED 15 sms || wfail "after recovery sms is $(status_of "$id8" sms)"
[[ $(sms_field "$id8" provider) == msg91 && $(breaker msg91) == 0 ]] \
  || wfail "after recovery: provider $(sms_field "$id8" provider), msg91 breaker $(breaker msg91)"

echo "Day 7 smoke: OK"

# --- Day 8: time rules, dead letters, metrics, degraded mode -------------------

email_send() { # KEY [EXTRA JSON FIELDS] → the response file /tmp/send8.json; prints the HTTP code
  curl -sS -o /tmp/send8.json -D /tmp/send8.headers -w '%{http_code}' -X POST "$API/v1/notifications" "${auth[@]}" \
    -d '{"idempotency_key":"'"$1"'","kind":"booking_confirmed","channels":["email"],
         "to":{"user_id":"guest_42","email":"asha@example.com"},
         "data":{"reservation_id":"R8","check_in":"2027-01-24","amount_paise":100}'"${2:+,$2}"'}'
}
run8=$(date +%s)-$RANDOM

# An OTP-like send that can't get through before it expires: EXPIRED, not
# FAILED and not retried after its expiry.
curl -fsS -X POST "$SINK/knobs/smtp" -d '{"error_rate":1,"error_status":451}' >/dev/null
code=$(email_send "smoke-expiry-$run8" '"expires_at":"'"$(jq -nr 'now + 3 | todate')"'"')
[[ $code == 202 ]] || fail "expiring send returned $code: $(cat /tmp/send8.json)"
id9=$(jq -r .id /tmp/send8.json)
wait_status "$id9" EXPIRED 10 || wfail "expiring email is $(email_status "$id9"), want EXPIRED"
curl -fsS -X POST "$SINK/knobs/smtp" -d '{}' >/dev/null

# send_at in 4s: not sent before it, sent after it.
send_at=$(jq -nr 'now + 4 | todate')
code=$(email_send "smoke-sendat-$run8" '"send_at":"'"$send_at"'"')
[[ $code == 202 ]] || fail "scheduled send returned $code: $(cat /tmp/send8.json)"
id10=$(jq -r .id /tmp/send8.json)
sleep 2
[[ $(email_status "$id10") == PENDING ]] || wfail "2s before send_at the email is $(email_status "$id10"), want PENDING"
wait_status "$id10" SENT 10 || wfail "scheduled email is $(email_status "$id10"), want SENT"

# Dead letters: a permanent SMTP failure (554) is FAILED; it is listed, and a
# redrive sends it once the sink recovers. Redriving a SENT delivery is 409.
curl -fsS -X POST "$SINK/knobs/smtp" -d '{"error_rate":1,"error_status":554}' >/dev/null
code=$(email_send "smoke-dlq-$run8")
[[ $code == 202 ]] || fail "dead-letter send returned $code"
id11=$(jq -r .id /tmp/send8.json)
wait_status "$id11" FAILED 10 || wfail "email is $(email_status "$id11"), want FAILED"
curl -fsS -X POST "$SINK/knobs/smtp" -d '{}' >/dev/null
did11=$(curl -fsS "$API/v1/notifications/$id11" "${auth[@]}" | jq -r '.deliveries[] | select(.channel == "email") | .id')
curl -fsS "$API/admin/deliveries?status=FAILED&channel=email&limit=50" "${admin_auth[@]}" \
  | jq -e --arg d "$did11" '[.deliveries[] | select(.id == $d and .provider == "smtp" and (.last_error | length) > 0)] | length == 1' >/dev/null \
  || fail "dead letter $did11 not listed"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/admin/deliveries/$did11/retry" "${admin_auth[@]}")
[[ $code == 202 ]] || fail "redrive returned $code"
wait_status "$id11" SENT 15 || wfail "redriven email is $(email_status "$id11"), want SENT"
curl -fsS "$API/v1/notifications/$id11" "${auth[@]}" \
  | jq -e '[.deliveries[] | select(.channel == "email") | .events[]?.type] | index("redriven") != null' >/dev/null \
  || fail "no redriven event"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/admin/deliveries/$did11/retry" "${admin_auth[@]}")
[[ $code == 409 ]] || fail "redrive of a SENT delivery returned $code, want 409"

# Metrics from every package are scraped.
api_metrics=$(curl -fsS "$API/metrics")
worker_metrics=$(curl -fsS "http://127.0.0.1:19091/metrics")
for m in notif_api_requests_total notif_accepted_total; do
  grep -q "^$m" <<<"$api_metrics" || fail "API metric $m missing"
done
for m in 'notif_queue_depth{stream="q:email:high"}' notif_delayed_size 'notif_sms_segments_total{' \
         notif_tokens_invalidated_total notif_deliveries_total notif_breaker_state notif_loop_duration_seconds; do
  grep -qF "$m" <<<"$worker_metrics" || wfail "worker metric $m missing"
done
code=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:19091/readyz")
[[ $code == 200 ]] || wfail "worker /readyz returned $code"

# Degraded mode: Redis down, the API stays ready (200 "degraded") and still
# accepts sends (deferred); when Redis is back the sweeper enqueues them.
docker compose -f deploy/docker-compose.yml stop redis >/dev/null
sleep 1.2 # past the /readyz cache
ready=$(curl -sS -w ' %{http_code}' "$API/readyz")
[[ $ready == *'"status":"degraded"'*' 200' ]] || fail "with Redis down /readyz is: $ready"
code=$(email_send "smoke-degraded-$run8")
[[ $code == 202 ]] || fail "send with Redis down returned $code"
grep -qi '^Notification-Queue: deferred' /tmp/send8.headers || fail "no Notification-Queue: deferred header"
id12=$(jq -r .id /tmp/send8.json)
docker compose -f deploy/docker-compose.yml up -d --wait redis >/dev/null
wait_status "$id12" SENT 30 || wfail "deferred email is $(email_status "$id12"), want SENT"
sleep 1.2
curl -fsS "$API/readyz" | jq -e '.status == "ready"' >/dev/null || fail "/readyz not ready after Redis is back"

echo "Day 8 smoke: OK"

# --- Day 9: broadcasts -------------------------------------------------------------

run9=$(date +%s)-$RANDOM
bc_users=()
for i in 1 2 3 4 5; do
  curl -fsS -X PUT "$API/v1/users/bc_$i" "${auth[@]}" -d '{"email":"bc'"$i"'@example.com"}' >/dev/null
  bc_users+=("\"bc_$i\"")
done
bc_ids=$(IFS=,; echo "${bc_users[*]}")

broadcast() { # KEY AUDIENCE [EXTRA JSON FIELDS] → the response file /tmp/bc9.json; prints the HTTP code
  curl -sS -o /tmp/bc9.json -w '%{http_code}' -X POST "$API/v1/broadcasts" "${admin_auth[@]}" \
    -d '{"idempotency_key":"'"$1"'","kind":"booking_confirmed","channels":["email"],"audience":'"$2"',
         "data":{"reservation_id":"B9","check_in":"2027-01-24","amount_paise":100}'"${3:+,$3}"'}'
}
bc_status() { curl -fsS "$API/v1/broadcasts/$1" "${auth[@]}" | jq -r .status; }
wait_broadcast() { # ID STATUS SECONDS
  for _ in $(seq $(($3 * 5))); do [[ $(bc_status "$1") == "$2" ]] && return 0; sleep 0.2; done
  return 1
}

# Accepted at once (202, ACCEPTED), replayed with the same key (200), then
# planned, expanded, sent and completed by the worker.
code=$(broadcast "smoke-bc-$run9" '{"user_ids":['"$bc_ids"']}')
[[ $code == 202 ]] && jq -e '.status == "ACCEPTED"' /tmp/bc9.json >/dev/null || fail "broadcast returned $code: $(cat /tmp/bc9.json)"
bc=$(jq -r .id /tmp/bc9.json)
code=$(broadcast "smoke-bc-$run9" '{"user_ids":['"$bc_ids"']}')
[[ $code == 200 && $(jq -r .id /tmp/bc9.json) == "$bc" ]] || fail "broadcast replay returned $code"
wait_broadcast "$bc" COMPLETED 30 || wfail "broadcast is $(bc_status "$bc"), want COMPLETED"
curl -fsS "$API/v1/broadcasts/$bc" "${auth[@]}" \
  | jq -e '.chunks_total == 1 and .chunks_done == 1 and .deliveries.SENT == 5' >/dev/null \
  || wfail "broadcast progress: $(curl -fsS "$API/v1/broadcasts/$bc" "${auth[@]}")"

# Nobody in the audience: done at once, with no deliveries.
code=$(broadcast "smoke-bc-empty-$run9" '{"user_ids":["nobody_'"$RANDOM"'"]}')
[[ $code == 202 ]] || fail "empty broadcast returned $code"
bc_empty=$(jq -r .id /tmp/bc9.json)
wait_broadcast "$bc_empty" COMPLETED 15 || wfail "empty broadcast is $(bc_status "$bc_empty"), want COMPLETED"

# Cancel a broadcast scheduled a minute ahead: 202 CANCELLING, then CANCELLED;
# cancelling again is 409.
code=$(broadcast "smoke-bc-cancel-$run9" '{"user_ids":['"$bc_ids"']}' '"send_at":"'"$(jq -nr 'now + 60 | todate')"'"')
[[ $code == 202 ]] || fail "scheduled broadcast returned $code"
bc_cancel=$(jq -r .id /tmp/bc9.json)
curl -fsS -X POST "$API/v1/broadcasts/$bc_cancel/cancel" "${admin_auth[@]}" | jq -e '.status == "CANCELLING"' >/dev/null \
  || fail "cancel did not return CANCELLING"
wait_broadcast "$bc_cancel" CANCELLED 15 || wfail "cancelled broadcast is $(bc_status "$bc_cancel"), want CANCELLED"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/v1/broadcasts/$bc_cancel/cancel" "${admin_auth[@]}")
[[ $code == 409 ]] || fail "second cancel returned $code, want 409"

worker_metrics=$(curl -fsS "http://127.0.0.1:19091/metrics")
for m in notif_fanout_rows_total notif_fanout_chunks_total notif_broadcasts_planned_total; do
  grep -q "^$m" <<<"$worker_metrics" || wfail "worker metric $m missing"
done

echo "Day 9 smoke: OK"
