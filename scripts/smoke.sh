#!/usr/bin/env bash
# Done-when checks so far: compose dev slice + migrate + API, then curl the
# Day 1 surface (users, preferences, auth, metrics), the Day 2 surface (the
# seeded templates and their preview) and the Day 3 send path (accept,
# enqueue, replay, timeline). Needs Docker, Go and jq. Leaves the compose
# stack running. Each day appends its checks.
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
API_PID=$!
trap 'kill "$API_PID" 2>/dev/null || true' EXIT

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

