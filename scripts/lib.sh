# shellcheck shell=bash
# Shared helpers for the demo scripts (scripts/demo-*.sh). Source it:
#
#   source "$(dirname "$0")/lib.sh"
#
# The demos run against the compose stack (make bench for the ones that
# count messages in the sink's ledger). Each demo narrates its steps, waits
# for the system, and exits 0 only if its pass condition held.
#
# Environment: ADMIN_BOOTSTRAP_KEY (required; the Makefile exports .env),
# API, SINK, WORKER_METRICS (space-separated), COMPOSE, OUT.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

API=${API:-http://127.0.0.1:8080}
SINK=${SINK:-http://127.0.0.1:8090}
WORKER_METRICS=${WORKER_METRICS:-http://127.0.0.1:9090 http://127.0.0.1:9092}
COMPOSE=${COMPOSE:-docker compose -f deploy/docker-compose.yml -f deploy/compose.bench.yml}
OUT=${OUT:-demo-out}
KEY=${ADMIN_BOOTSTRAP_KEY:?ADMIN_BOOTSTRAP_KEY must be set (it is in .env; run through make)}
mkdir -p "$OUT"

for tool in curl jq docker; do
  command -v "$tool" >/dev/null || { echo "missing: $tool" >&2; exit 2; }
done

if [[ -t 1 ]]; then
  _bold=$'\e[1m' _green=$'\e[32m' _red=$'\e[31m' _dim=$'\e[2m' _reset=$'\e[0m'
else
  _bold='' _green='' _red='' _dim='' _reset=''
fi
_step=0

# step "text": a numbered, highlighted step.
step() {
  _step=$((_step + 1))
  printf '\n%s%d. %s%s\n' "$_bold" "$_step" "$*" "$_reset"
}

# info "text": a dimmed detail line.
info() { printf '   %s%s%s\n' "$_dim" "$*" "$_reset"; }

pass() {
  printf '\n%sPASS%s %s\n' "$_green" "$_reset" "$*"
  exit 0
}

fail() {
  printf '\n%sFAIL%s %s\n' "$_red" "$_reset" "$*" >&2
  exit 1
}

# api METHOD PATH [BODY]: the response body; fails the demo on a non-2xx.
api() {
  local args=(-sS --fail-with-body -X "$1" "$API$2" -H "Authorization: Bearer $KEY")
  [[ $# -ge 3 ]] && args+=(-H 'Content-Type: application/json' -d "$3")
  curl "${args[@]}" || fail "$1 $2"
}

# api_code METHOD PATH [BODY]: prints the status; the body is in $OUT/last.json.
api_code() {
  local args=(-sS -o "$OUT/last.json" -w '%{http_code}' -X "$1" "$API$2" -H "Authorization: Bearer $KEY")
  [[ $# -ge 3 ]] && args+=(-H 'Content-Type: application/json' -d "$3")
  curl "${args[@]}"
}

# wait_until TIMEOUT_SECONDS COMMAND...: runs COMMAND every second until it
# succeeds; returns 1 on timeout.
wait_until() {
  local deadline=$((SECONDS + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < deadline)) || return 1
    sleep 1
  done
}

# assert_eq NAME GOT WANT
assert_eq() {
  [[ $2 == "$3" ]] || fail "$1: got $2, want $3"
  info "$1 = $2"
}

# psql_q SQL: one unaligned, tuples-only result from the compose Postgres.
psql_q() {
  $COMPOSE exec -T postgres psql -X -q -A -t -U notify -d notify -v ON_ERROR_STOP=1 -c "$1"
}

# metric SERIES: the largest value of one exact series, e.g.
# 'notif_breaker_state{provider="msg91"}', across the workers' /metrics
# (breaker state is per process). 0 if no worker reports it.
metric() {
  local url
  for url in $WORKER_METRICS; do
    curl -fsS "$url/metrics" 2>/dev/null | awk -v s="$1" '$1 == s {print $2}' || true
  done | sort -g | tail -1 | grep . || echo 0
}

require_stack() {
  curl -fsS "$API/readyz" >/dev/null 2>&1 || fail "the API isn't ready on $API: run make bench first"
  curl -fsS "$SINK/healthz" >/dev/null 2>&1 || fail "the sink isn't up on $SINK"
}

# upsert_user ID JSON
upsert_user() { api PUT "/v1/users/$1" "$2" >/dev/null; }

# ensure_template FILE: creates and publishes the template in FILE (key,
# category, default_channels, sources) unless it already has an active
# version, then waits until the catalog serves it.
ensure_template() {
  local file=$1 key active version wait
  key=$(jq -r .key "$file")
  if [[ $(api_code GET "/v1/templates/$key") == 200 ]] && [[ $(jq -r .active_version "$OUT/last.json") -gt 0 ]]; then
    return 0
  fi
  if [[ $(api_code GET "/v1/templates/$key") != 200 ]]; then
    api POST /v1/templates "$(jq -c '{key, category, default_channels}' "$file")" >/dev/null
  fi
  version=$(api POST "/v1/templates/$key/versions" "$(jq -c '{sources}' "$file")" | jq -r .version)
  wait=$(api POST "/v1/templates/$key/publish" "{\"version\":$version}" | jq -r .effective_within_seconds)
  info "published $key v$version; the catalog serves it within ${wait}s"
  sleep "$wait"
  active=$(api GET "/v1/templates/$key" | jq -r .active_version)
  [[ $active == "$version" ]] || fail "$key: active version $active, want $version"
}

# ensure_seeded N: at least N seed_ users, or reseed (--truncate) to N.
ensure_seeded() {
  local have
  have=$(psql_q "SELECT count(*) FROM users WHERE starts_with(id, 'seed_')")
  if ((have >= $1)); then
    info "$have seeded users already"
    return 0
  fi
  info "seeding $1 users (cmd/seed --truncate)"
  go run ./cmd/seed --users "$1" --truncate
}

# broadcast_create BODY: prints the broadcast ID.
broadcast_create() {
  local code
  code=$(api_code POST /v1/broadcasts "$1")
  [[ $code == 202 ]] || fail "POST /v1/broadcasts returned $code: $(cat "$OUT/last.json")"
  jq -r .id "$OUT/last.json"
}

broadcast_status() { api GET "/v1/broadcasts/$1" | jq -r .status; }

# progress ID: one line, rewritten in place on a terminal.
progress() {
  local p
  p=$(api GET "/v1/broadcasts/$1")
  printf '\r   %s  chunks %s/%s  %s   ' \
    "$(jq -r .status <<<"$p")" "$(jq -r .chunks_done <<<"$p")" "$(jq -r .chunks_total <<<"$p")" \
    "$(jq -r '.deliveries | to_entries | map("\(.key)=\(.value)") | join(" ")' <<<"$p")"
}

# wait_broadcast ID STATUS TIMEOUT_SECONDS: shows progress while waiting.
wait_broadcast() {
  local deadline=$((SECONDS + $3)) s
  while :; do
    progress "$1"
    s=$(broadcast_status "$1")
    [[ $s == "$2" ]] && { echo; return 0; }
    ((SECONDS < deadline)) || { echo; return 1; }
    sleep 2
  done
}

# delivery_of NOTIFICATION_ID CHANNEL FIELD: one field of that channel's
# delivery in the timeline.
delivery_of() {
  api GET "/v1/notifications/$1" | jq -r --arg ch "$2" --arg f "$3" '.deliveries[] | select(.channel == $ch) | .[$f]'
}

# wait_delivery NOTIFICATION_ID CHANNEL STATUS TIMEOUT_SECONDS
wait_delivery() {
  local deadline=$((SECONDS + $4))
  until [[ $(delivery_of "$1" "$2" status) == "$3" ]]; do
    ((SECONDS < deadline)) || return 1
    sleep 0.5
  done
}

# wait_sent NOTIFICATION_ID CHANNEL TIMEOUT_SECONDS: SENT or any later state.
wait_sent() {
  local deadline=$((SECONDS + $3))
  until [[ $(delivery_of "$1" "$2" status) =~ ^(SENT|DELIVERED|OPENED|CLICKED)$ ]]; do
    ((SECONDS < deadline)) || return 1
    sleep 0.5
  done
}

# invariants BID / crosscheck BID: both print their tables and fail the demo
# on a violation.
invariants() {
  $COMPOSE exec -T postgres psql -X -q -U notify -d notify -v bid="$1" <scripts/invariants.sql \
    || fail "invariants violated for $1"
}

crosscheck() {
  SINK=$SINK COMPOSE=$COMPOSE bash scripts/crosscheck.sh "$1" | tee "$OUT/crosscheck.txt" \
    || fail "cross-check failed for $1"
}

# The demos' marketing template: a broadcast to the seeded users, whose
# opt-outs (cmd/seed) are for the marketing category.
OFFER_TEMPLATE=scripts/templates/weekend_offer.json
OFFER_DATA='{"hotel_name":"Seaview Residency","offer":"20% off this weekend","offer_link":"https://hotel.example/offers/weekend"}'
