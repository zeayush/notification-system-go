#!/usr/bin/env bash
# Done-when checks so far: compose dev slice + migrate + API, then curl the
# Day 1 surface (users, preferences, auth, metrics), the Day 2 surface (the
# seeded templates and their preview), the Day 3 send path (accept,
# enqueue, replay, timeline) and the Day 4 worker (sink sends, retries).
# Needs Docker, Go and jq. Leaves the compose stack running. Each day appends
# its checks.
set -euo pipefail

cd "$(dirname "$0")/.."

API=http://127.0.0.1:18080
export HTTP_ADDR=127.0.0.1:18080
export DATABASE_URL=${DATABASE_URL:-postgres://notify:notify@localhost:5432/notify?sslmode=disable}
export LOG_FORMAT=text
export ADMIN_BOOTSTRAP_KEY=${ADMIN_BOOTSTRAP_KEY:-$(go run ./cmd/migrate keygen)}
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
/tmp/notify-sink -addr 127.0.0.1:18090 >/tmp/notify-sink.log 2>&1 &
PIDS+=($!)
for _ in $(seq 50); do curl -fsS "$SINK/healthz" >/dev/null 2>&1 && break; sleep 0.2; done
curl -fsS -X POST "$SINK/ledger/reset" >/dev/null

# Short backoff so the retry check below finishes quickly.
METRICS_ADDR=127.0.0.1:19091 SINK_URL=$SINK RETRY_BASE=200ms RETRY_CAP=1s SWEEP_INTERVAL=2s \
  /tmp/notify-worker >/tmp/notify-worker.log 2>&1 &
PIDS+=($!)

wfail() { echo "FAIL: $*" >&2; tail -50 /tmp/notify-worker.log >&2; exit 1; }
# email_status ID: the email delivery's status in the timeline.
email_status() {
  curl -fsS "$API/v1/notifications/$1" "${auth[@]}" | jq -r '.deliveries[] | select(.channel == "email") | .status'
}
wait_status() { # ID STATUS SECONDS
  for _ in $(seq $(($3 * 5))); do [[ $(email_status "$1") == "$2" ]] && return 0; sleep 0.2; done
  return 1
}

# The Day 3 send is picked up and sent.
wait_status "$id" SENT 15 || wfail "Day 3 email is $(email_status "$id"), want SENT"
curl -fsS "$SINK/ledger/summary" | jq -e '.received >= 1 and .duplicates == 0' >/dev/null \
  || wfail "sink ledger: $(curl -fsS "$SINK/ledger/summary")"

# Retries: the sink rejects everything, then recovers.
curl -fsS -X POST "$SINK/knobs/generic" -d '{"error_rate":1,"error_status":503}' >/dev/null
key2="smoke-retry-$(date +%s)-$RANDOM"
code=$(curl -sS -o /tmp/send4.json -w '%{http_code}' -X POST "$API/v1/notifications" "${auth[@]}" \
  -d '{"idempotency_key":"'"$key2"'","kind":"booking_confirmed","channels":["email"],
       "to":{"user_id":"guest_42","email":"asha@example.com"},
       "data":{"reservation_id":"R9","check_in":"2027-01-24","amount_paise":100}}')
[[ $code == 202 ]] || fail "retry send returned $code: $(cat /tmp/send4.json)"
id2=$(jq -r .id /tmp/send4.json)
wait_status "$id2" RETRY 10 || wfail "with the sink failing, email is $(email_status "$id2"), want RETRY"
curl -fsS -X POST "$SINK/knobs/generic" -d '{}' >/dev/null
wait_status "$id2" SENT 15 || wfail "after recovery, email is $(email_status "$id2"), want SENT"
curl -fsS "$API/v1/notifications/$id2" "${auth[@]}" \
  | jq -e '[.deliveries[] | select(.channel == "email") | .events[]?.type] | index("retry_scheduled") != null' >/dev/null \
  || wfail "no retry_scheduled event in the timeline"

curl -fsS "http://127.0.0.1:19091/metrics" | grep -q '^notif_deliveries_total{channel="email",provider="sink",result="sent"}' \
  || wfail "worker metric notif_deliveries_total missing"

echo "Day 4 smoke: OK"
