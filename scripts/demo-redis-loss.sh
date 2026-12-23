#!/usr/bin/env bash
# Redis is wiped in the middle of a broadcast, and nothing is lost (PLAN §19):
# Postgres is the source of truth and the sweeper rebuilds the queues (R4).
#
#   make bench && make demo-redis-loss               # USERS=200000 by default
#
# Redis runs with appendonly on a named volume, so `kill` + `up` would
# restore it from the AOF and prove nothing. The demo removes the container
# AND its volume: an empty Redis, as after a failover to a fresh replica.
#
# Pass: the broadcast COMPLETED; invariants green; cross-check 0 missing.
# The duplicate count is printed: at least once, not exactly once.
source "$(dirname "$0")/lib.sh"

USERS=${USERS:-200000}
AT=${AT:-30} # wipe when this % of chunks are done
TIMEOUT=${TIMEOUT:-3600}
PROJECT=${PROJECT:-notify} # the compose project name (deploy/docker-compose.yml)
require_stack

step "Seed $USERS users (skipped if already there); the template; a clean ledger"
ensure_seeded "$USERS"
ensure_template "$OFFER_TEMPLATE"
curl -fsS -X POST "$SINK/ledger/reset" >/dev/null

step "Start a broadcast to everyone (email + push)"
bid=$(broadcast_create "$(jq -nc --arg k "demo-redis-$(date +%s)" --argjson d "$OFFER_DATA" '{
  idempotency_key: $k, kind: "weekend_offer", channels: ["email", "push"], audience: {all: true}, data: $d}')")
info "broadcast $bid"
echo "$bid" >"$OUT/redis-loss-broadcast-id"

step "Wait until ${AT}% of the chunks are done"
reached() {
  local p
  p=$(api GET "/v1/broadcasts/$bid")
  progress "$bid" >&2
  jq -e --argjson at "$AT" '.chunks_total > 0 and .chunks_done * 100 >= .chunks_total * $at' <<<"$p" >/dev/null
}
wait_until "$TIMEOUT" reached || fail "the broadcast never reached ${AT}%"
echo
info "Redis now: $($COMPOSE exec -T redis redis-cli DBSIZE | tr -d '\r') keys"

step "Wipe Redis: remove the container and its volume, start an empty one"
$COMPOSE rm -sf redis >/dev/null
docker volume rm "${PROJECT}_redisdata" >/dev/null
$COMPOSE up -d redis >/dev/null
redis_up() { $COMPOSE exec -T redis redis-cli ping | grep -q PONG; }
wait_until 60 redis_up || fail "redis didn't come back"
info "Redis now: $($COMPOSE exec -T redis redis-cli DBSIZE | tr -d '\r') keys"

step "Wait for completion: workers reconnect, the sweeper rebuilds the queues from Postgres"
started=$SECONDS
wait_broadcast "$bid" COMPLETED "$TIMEOUT" || fail "broadcast is $(broadcast_status "$bid") after ${TIMEOUT}s"
info "completed $((SECONDS - started))s after the wipe"
info "sweeper rebuilds: $(metric notif_sweeper_rebuilds_total); deliveries requeued by R4: $(metric 'notif_sweeper_repairs_total{rule="R4_rebuild"}')"

step "Invariants"
invariants "$bid"

step "Cross-check against the sink's ledger"
crosscheck "$bid"
line=$(grep '^CROSSCHECK' "$OUT/crosscheck.txt")
info "$line"

pass "Redis lost everything mid-broadcast; Postgres had it all. ${line#CROSSCHECK }"
