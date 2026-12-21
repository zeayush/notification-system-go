#!/usr/bin/env bash
# Day 1 done-when check: compose dev slice + migrate + API + curl a user and
# preferences. Needs Docker, Go and jq. Leaves the compose stack running.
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
