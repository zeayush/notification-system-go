-- Day 9: the index behind the broadcast planner and finaliser.

-- +goose Up

-- The planner claims the oldest due ACCEPTED broadcast; the finaliser scans
-- FANNING_OUT, DISPATCHED and CANCELLING ones. Settled broadcasts leave the
-- index, so it holds only the handful in flight.
CREATE INDEX notifications_broadcast_open ON notifications (status, created_at)
  WHERE type = 'broadcast' AND status NOT IN ('COMPLETED','CANCELLED');

-- +goose Down

DROP INDEX notifications_broadcast_open;
