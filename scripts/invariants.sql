-- The proof that a broadcast lost and duplicated nothing (PLAN §19).
--
--   psql -v bid=<broadcast id> -f scripts/invariants.sql
--   docker compose -f deploy/docker-compose.yml exec -T postgres \
--     psql -U notify -d notify -v bid=<id> < scripts/invariants.sql
--
-- Every check counts its violations; the script prints them all, then exits
-- non-zero if any is above zero. Run it after the broadcast is COMPLETED (or
-- CANCELLED): checks that only hold once it has finished say so.

\set ON_ERROR_STOP on
\if :{?bid}
\else
  -- \quit can't set an exit code; a failing statement under ON_ERROR_STOP can.
  DO $$ BEGIN RAISE EXCEPTION 'usage: psql -v bid=<broadcast id> -f scripts/invariants.sql'; END $$;
\endif

CREATE TEMP TABLE inv (no int, check_name text, violations bigint);

-- The broadcast and its deliveries, once.
CREATE TEMP TABLE b AS
SELECT id, status, category, audience FROM notifications WHERE id = :'bid' AND type = 'broadcast';

DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM b) THEN RAISE EXCEPTION 'no broadcast with that id'; END IF;
END $$;

CREATE TEMP TABLE d AS
SELECT d.* FROM deliveries d WHERE d.notification_id = :'bid';
ANALYZE d;

-- 1. One row per (user, channel): the unique constraint, checked anyway.
INSERT INTO inv
SELECT 1, 'one row per user and channel', count(*)
  FROM (SELECT 1 FROM d GROUP BY user_id, channel HAVING count(*) > 1) x;

-- 2. Every audience member has rows. The audience is the users in the planned
-- seq range (users created later aren't in it) that match the filter.
INSERT INTO inv
SELECT 2, 'every audience user covered', count(*)
  FROM users u
  CROSS JOIN b
  CROSS JOIN (SELECT min(start_seq) lo, max(end_seq) hi FROM broadcast_chunks
               WHERE notification_id = :'bid') r
 WHERE u.seq BETWEEN r.lo AND r.hi
   AND CASE
         WHEN b.audience ? 'attrs'    THEN u.attrs @> (b.audience -> 'attrs')
         WHEN b.audience ? 'user_ids' THEN u.id IN (SELECT jsonb_array_elements_text(b.audience -> 'user_ids'))
         ELSE true
       END
   AND b.status IN ('DISPATCHED', 'COMPLETED')
   AND NOT EXISTS (SELECT 1 FROM d WHERE d.user_id = u.id);

-- 3. Chunk accounting: the rows the chunks say they created are the rows
-- there are, and a dispatched broadcast has every chunk ENQUEUED.
INSERT INTO inv
SELECT 3, 'chunk rows_created = deliveries',
       abs(coalesce((SELECT sum(rows_created) FROM broadcast_chunks WHERE notification_id = :'bid'), 0)
           - (SELECT count(*) FROM d));
INSERT INTO inv
SELECT 4, 'every chunk ENQUEUED once dispatched', count(*)
  FROM broadcast_chunks c CROSS JOIN b
 WHERE c.notification_id = :'bid' AND c.status <> 'ENQUEUED'
   AND b.status IN ('DISPATCHED', 'COMPLETED');

-- 4. Nothing active after completion.
INSERT INTO inv
SELECT 5, 'nothing active after COMPLETED', count(*)
  FROM d CROSS JOIN b
 WHERE b.status = 'COMPLETED' AND d.status IN ('SCHEDULED', 'PENDING', 'SENDING', 'RETRY');

-- 5. A receipt implies a send.
INSERT INTO inv
SELECT 6, 'receipts imply sent_at', count(*)
  FROM d WHERE d.status IN ('DELIVERED', 'OPENED', 'CLICKED') AND d.sent_at IS NULL;

-- 6. A send carries the provider's message ID (receipts are matched on it).
INSERT INTO inv
SELECT 7, 'sends carry provider_msg_id', count(*)
  FROM d WHERE d.status IN ('SENT', 'DELIVERED', 'OPENED', 'CLICKED') AND d.provider_msg_id IS NULL;

-- 7. Attempts are bounded.
INSERT INTO inv
SELECT 8, 'attempts <= max_attempts', count(*) FROM d WHERE d.attempts > d.max_attempts;

-- 8. Opt-outs are respected: nothing was sent on a channel the user had
-- turned off for a non-mandatory category before the send.
INSERT INTO inv
SELECT 9, 'opt-outs respected', count(*)
  FROM d
  CROSS JOIN b
  JOIN categories cat ON cat.name = b.category AND NOT cat.mandatory
  JOIN user_preferences up
    ON up.user_id = d.user_id AND up.category = b.category AND up.channel = d.channel
 WHERE NOT up.enabled AND d.sent_at IS NOT NULL AND up.updated_at < d.sent_at;

-- 9. Suppressed addresses got nothing.
INSERT INTO inv
SELECT 10, 'suppressions respected', count(*)
  FROM d
  JOIN suppressions s ON s.channel = d.channel AND s.address = d.address AND s.created_at < d.sent_at
 WHERE d.sent_at IS NOT NULL;

\echo
SELECT b.id AS broadcast, b.status,
       (SELECT count(*) FROM d) AS deliveries,
       (SELECT count(*) FROM broadcast_chunks WHERE notification_id = :'bid') AS chunks
  FROM b;
SELECT no, check_name, violations, CASE WHEN violations = 0 THEN 'ok' ELSE 'FAIL' END AS result
  FROM inv ORDER BY no;
SELECT status, count(*) FROM d GROUP BY status ORDER BY count(*) DESC;

DO $$
DECLARE bad text;
BEGIN
  SELECT string_agg(check_name || ' (' || violations || ')', ', ' ORDER BY no) INTO bad
    FROM inv WHERE violations > 0;
  IF bad IS NOT NULL THEN
    RAISE EXCEPTION 'invariants violated: %', bad;
  END IF;
  RAISE NOTICE 'invariants: all green';
END $$;
