#!/usr/bin/env bash
# Compares what Postgres says a notification sent with what the provider
# (the sink) actually received (PLAN §19).
#
#   scripts/crosscheck.sh <notification or broadcast id>
#
#   missing      SENT+ deliveries the sink never received. Must be 0.
#   never_sent   deliveries still SCHEDULED/PENDING/SENDING/RETRY. Must be 0
#                once the broadcast is COMPLETED.
#   duplicates   extra copies the sink received (count - 1 per ledger key).
#                Expected small and non-zero after chaos: at least once, not
#                exactly once. stale_outcomes (A1) is printed next to it to
#                explain where they came from.
#   unknown      ledger IDs that aren't deliveries at all. Must be 0.
#
# Needs every provider pointed at the sink (the bench override) and a sink
# ledger reset before the run. Push ledger keys are delivery_id:token, so a
# push delivery to two devices is two keys. Prints one machine-readable line,
#   CROSSCHECK missing=0 never_sent=0 duplicates=N unknown=0 stale_outcomes=M
# and exits non-zero if missing, never_sent or unknown is above zero.
set -euo pipefail

cd "$(dirname "$0")/.."
id=${1:?usage: scripts/crosscheck.sh <notification id>}
SINK=${SINK:-http://127.0.0.1:8090}
COMPOSE=${COMPOSE:-docker compose -f deploy/docker-compose.yml}

ledger=$(mktemp)
trap 'rm -f "$ledger"' EXIT
curl -fsS "$SINK/ledger/export" >"$ledger"

# One psql session reads the script and the ledger from stdin: \copy FROM
# STDIN takes the data rows that follow it, up to \.
{
  cat <<'SQL'
\set ON_ERROR_STOP on
CREATE TEMP TABLE ledger (key text PRIMARY KEY, n int NOT NULL);
\copy ledger FROM STDIN WITH (FORMAT csv, HEADER true)
SQL
  cat "$ledger"
  printf '\\.\n'
  cat <<'SQL'
CREATE TEMP TABLE got AS
SELECT split_part(key, ':', 1) AS delivery_id, sum(n) AS n, sum(n - 1) AS extra
  FROM ledger GROUP BY 1;

CREATE TEMP TABLE d AS
SELECT id::text AS id, status FROM deliveries WHERE notification_id = :'nid';

CREATE TEMP TABLE res AS
SELECT
  (SELECT count(*) FROM d
    WHERE status IN ('SENT', 'DELIVERED', 'OPENED', 'CLICKED')
      AND NOT EXISTS (SELECT 1 FROM got WHERE got.delivery_id = d.id))           AS missing,
  (SELECT count(*) FROM d WHERE status IN ('SCHEDULED', 'PENDING', 'SENDING', 'RETRY')) AS never_sent,
  (SELECT coalesce(sum(extra), 0) FROM got JOIN d ON d.id = got.delivery_id)  AS duplicates,
  (SELECT count(*) FROM got
    WHERE NOT EXISTS (SELECT 1 FROM deliveries x WHERE x.id::text = got.delivery_id)) AS unknown,
  (SELECT count(*) FROM delivery_events e JOIN d ON d.id = e.delivery_id::text
    WHERE e.type = 'stale_outcome')                                             AS stale_outcomes,
  (SELECT count(*) FROM d)                                                      AS deliveries;

\pset footer off
SELECT * FROM res;
\t on
\pset format unaligned
SELECT format('CROSSCHECK missing=%s never_sent=%s duplicates=%s unknown=%s stale_outcomes=%s',
              missing, never_sent, duplicates, unknown, stale_outcomes) FROM res;
\t off
\pset format aligned

DO $$
BEGIN
  IF (SELECT missing + never_sent + unknown FROM res) > 0 THEN
    RAISE EXCEPTION 'crosscheck failed: missing, never_sent or unknown above zero';
  END IF;
END $$;
SQL
} | $COMPOSE exec -T postgres psql -X -q -U notify -d notify -v nid="$id"
