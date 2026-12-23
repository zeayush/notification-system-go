-- Day 8: the retention job's bookkeeping, and the indexes behind retention
-- and the dead-letter list.

-- +goose Up

-- One row per maintenance job: when it last finished, so a restart doesn't
-- run a daily job twice.
CREATE TABLE maintenance (
  job         TEXT PRIMARY KEY,
  last_run_at TIMESTAMPTZ NOT NULL
);

-- Retention clears stored responses older than the idempotency window. Rows
-- leave the index once cleared, so it stays the size of the window.
CREATE INDEX notifications_response_held ON notifications (created_at)
  WHERE response IS NOT NULL;

-- GET /admin/deliveries: dead letters, newest first. Small: FAILED is rare.
CREATE INDEX deliveries_failed ON deliveries (updated_at DESC, id DESC)
  WHERE status = 'FAILED';

-- +goose Down

DROP INDEX deliveries_failed;
DROP INDEX notifications_response_held;
DROP TABLE maintenance;
