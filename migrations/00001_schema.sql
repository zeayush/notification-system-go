-- PLAN.md §6 with amendments A2, A4, A10, A19, A20 and A22 (IMPLEMENTATION_PLAN.md).

-- +goose Up

CREATE TABLE api_clients (
  id          UUID PRIMARY KEY,
  name        TEXT NOT NULL UNIQUE,
  key_hash    BYTEA NOT NULL UNIQUE CHECK (length(key_hash) = 32), -- sha256(api key); the key is shown once
  scopes      TEXT[] NOT NULL DEFAULT '{send}' CHECK (scopes <@ ARRAY['send','admin']::TEXT[]),
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  disabled_at TIMESTAMPTZ
);

CREATE TABLE users (
  id          TEXT PRIMARY KEY,                           -- the caller's user ID (e.g. a hotel guest ID)
  seq         BIGINT GENERATED ALWAYS AS IDENTITY UNIQUE, -- dense integer for fan-out chunking; COPY must omit it
  name        TEXT,
  email       TEXT,                                       -- stored lower-cased
  phone_e164  TEXT,
  locale      TEXT NOT NULL DEFAULT 'en',
  timezone    TEXT NOT NULL DEFAULT 'Asia/Kolkata',
  attrs       JSONB NOT NULL DEFAULT '{}',                -- segment filters: {"city":"BLR","tier":"gold"}
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX users_attrs_gin ON users USING gin (attrs jsonb_path_ops);

CREATE TABLE devices (
  id              UUID PRIMARY KEY,
  user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  platform        TEXT NOT NULL CHECK (platform IN ('android','ios','web')),
  token           TEXT NOT NULL UNIQUE,                   -- re-registering a token moves it to the new user
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_seen_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  disabled_at     TIMESTAMPTZ,
  disabled_reason TEXT                                    -- 'unregistered' | 'sender_mismatch' | 'user_removed'
);
CREATE INDEX devices_active_by_user ON devices (user_id) WHERE disabled_at IS NULL;

CREATE TABLE categories (
  name      TEXT PRIMARY KEY,                             -- security | transactional | reminders | marketing
  mandatory BOOLEAN NOT NULL DEFAULT false                -- security: preferences cannot disable it
);

CREATE TABLE category_defaults (
  category TEXT NOT NULL REFERENCES categories(name),
  channel  TEXT NOT NULL CHECK (channel IN ('push','email','sms')),
  enabled  BOOLEAN NOT NULL,
  PRIMARY KEY (category, channel)
);

CREATE TABLE user_preferences (
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  category   TEXT NOT NULL REFERENCES categories(name),
  channel    TEXT NOT NULL CHECK (channel IN ('push','email','sms')),
  enabled    BOOLEAN NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, category, channel)                -- absent row → category_defaults
);

CREATE TABLE suppressions (
  channel    TEXT NOT NULL CHECK (channel IN ('email','sms')),
  address    TEXT NOT NULL,                               -- lower(email) | E.164
  reason     TEXT NOT NULL,                               -- 'unsubscribed' | 'invalid'
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (channel, address)
);

CREATE TABLE templates (
  key              TEXT PRIMARY KEY,                      -- = the hotel's Kind, e.g. 'booking_confirmed'
  category         TEXT NOT NULL REFERENCES categories(name),
  default_channels TEXT[] NOT NULL,
  active_version   INT,                                   -- NULL until the first publish
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE template_versions (                          -- immutable once inserted
  template_key    TEXT NOT NULL REFERENCES templates(key),
  version         INT  NOT NULL,
  channel         TEXT NOT NULL CHECK (channel IN ('push','email','sms')),
  locale          TEXT NOT NULL DEFAULT 'en',
  subject         TEXT,                                   -- email
  body_text       TEXT NOT NULL,                          -- email text part | push body | sms body
  body_html       TEXT,                                   -- email
  push_title      TEXT,
  link            TEXT,                                   -- push click-through / CTA (templated)
  provider_params JSONB NOT NULL DEFAULT '{}',
  required_vars   TEXT[] NOT NULL DEFAULT '{}',
  optional_vars   TEXT[] NOT NULL DEFAULT '{}',           -- A20
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (template_key, version, channel, locale)
);

CREATE TABLE notifications (
  id               UUID PRIMARY KEY,                      -- UUIDv7
  client_id        UUID NOT NULL REFERENCES api_clients(id),
  type             TEXT NOT NULL CHECK (type IN ('transactional','broadcast')),
  idempotency_key  TEXT NOT NULL,
  request_hash     BYTEA NOT NULL,                        -- sha256 of the canonical request body
  template_key     TEXT NOT NULL REFERENCES templates(key),
  template_version INT  NOT NULL,                         -- pinned at accept time
  category         TEXT NOT NULL,
  priority         TEXT NOT NULL CHECK (priority IN ('high','bulk')),
  channels         TEXT[],                                -- requested; NULL = template defaults
  data             JSONB NOT NULL DEFAULT '{}',
  audience         JSONB,                                 -- broadcast only
  status           TEXT NOT NULL CHECK (status IN ('ACCEPTED','FANNING_OUT','DISPATCHED','COMPLETED',
                                                   'CANCELLING','CANCELLED')),  -- A10, A19: no PLANNING
  send_at          TIMESTAMPTZ,
  expires_at       TIMESTAMPTZ,                           -- e.g. OTP: now()+5m; the worker → EXPIRED after it
  -- The stored 202 body, replayed byte for byte (A8). BYTEA, not JSONB: JSONB
  -- reorders keys and rewrites whitespace, so the replay would differ from the
  -- original. The body is opaque here; it is never queried into.
  response         BYTEA,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (client_id, idempotency_key)
);

CREATE TABLE deliveries (
  id               UUID PRIMARY KEY,
  notification_id  UUID NOT NULL REFERENCES notifications(id),
  -- Deliberately no foreign key to users: delivery history survives user
  -- deletion (A12 scrubs the address instead), and a 1M-row fan-out insert
  -- skips 1M foreign-key lookups. Don't "fix" this.
  user_id          TEXT NOT NULL,
  channel          TEXT NOT NULL CHECK (channel IN ('push','email','sms','whatsapp')),
  priority         TEXT NOT NULL CHECK (priority IN ('high','bulk')),               -- A10
  status           TEXT NOT NULL CHECK (status IN ('SCHEDULED','PENDING','SENDING','RETRY','SENT',
                     'DELIVERED','OPENED','CLICKED','FAILED','SKIPPED','EXPIRED','CANCELLED')),
  skip_reason      TEXT,
  address          TEXT,                                  -- email / E.164 snapshot at plan time; NULL for push
  attempts         INT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  max_attempts     INT NOT NULL CHECK (max_attempts > 0),
  next_attempt_at  TIMESTAMPTZ NOT NULL,                  -- A2: not-before for SCHEDULED/PENDING/RETRY
  locked_until     TIMESTAMPTZ,
  enqueued_at      TIMESTAMPTZ,
  provider         TEXT,                                  -- which provider actually sent it (failover is visible)
  provider_msg_id  TEXT,
  last_error       TEXT,
  sent_at          TIMESTAMPTZ,
  delivered_at     TIMESTAMPTZ,
  opened_at        TIMESTAMPTZ,
  clicked_at       TIMESTAMPTZ,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (notification_id, user_id, channel)
);
-- Partial: only rows the sweeper cares about, so it is small again once a broadcast settles.
CREATE INDEX deliveries_active ON deliveries (status, next_attempt_at, id)            -- A10
  WHERE status IN ('SCHEDULED','PENDING','SENDING','RETRY');
CREATE INDEX deliveries_never_enqueued ON deliveries (next_attempt_at)                -- A3 rule R1
  WHERE enqueued_at IS NULL AND status IN ('PENDING','RETRY');
CREATE INDEX deliveries_provider_msg ON deliveries (provider, provider_msg_id)        -- DLR lookup
  WHERE provider_msg_id IS NOT NULL;
CREATE INDEX deliveries_progress ON deliveries (notification_id, status);
CREATE INDEX deliveries_user ON deliveries (user_id, created_at DESC);

CREATE TABLE delivery_events (                            -- append-only audit trail
  id          BIGSERIAL PRIMARY KEY,
  -- No foreign key, for insert throughput (same reason as deliveries.user_id).
  delivery_id UUID NOT NULL,
  type        TEXT NOT NULL,                              -- domain.EventType
  provider    TEXT,
  meta        JSONB NOT NULL DEFAULT '{}',                -- never an address (A12)
  at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX delivery_events_by_delivery ON delivery_events (delivery_id, at);

CREATE TABLE broadcast_chunks (                           -- A4
  notification_id UUID NOT NULL REFERENCES notifications(id),
  chunk_no        INT NOT NULL,
  start_seq       BIGINT NOT NULL,                        -- inclusive users.seq range
  end_seq         BIGINT NOT NULL,
  status          TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','COMMITTED','ENQUEUED')),
  rows_created    INT,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  enqueued_at     TIMESTAMPTZ,                            -- when its q:fanout entry was written (R6)
  committed_at    TIMESTAMPTZ,                            -- deliveries inserted (R7 keys on this)
  done_at         TIMESTAMPTZ,                            -- deliveries XADDed (status ENQUEUED)
  PRIMARY KEY (notification_id, chunk_no),
  CHECK (start_seq <= end_seq)
);
CREATE INDEX broadcast_chunks_open ON broadcast_chunks (status, created_at)
  WHERE status <> 'ENQUEUED';

CREATE TABLE pending_receipts (                           -- receipts waiting for the worker's outcome (A22)
  id              BIGSERIAL PRIMARY KEY,
  provider        TEXT NOT NULL,
  delivery_id     UUID,                                   -- parked by delivery ID (row still owned by a worker)
  provider_msg_id TEXT,                                   -- parked by provider message ID (DLR before it was stored)
  event           TEXT NOT NULL,
  payload         JSONB NOT NULL,
  received_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  attempts        INT NOT NULL DEFAULT 0,
  CHECK (delivery_id IS NOT NULL OR provider_msg_id IS NOT NULL)
);
CREATE INDEX pending_receipts_by_age ON pending_receipts (received_at);

-- Rank for receipt updates: a receipt may only move a row to a higher rank.
-- Must equal domain.Status.Rank(); TestRankMatchesSQL checks it.
-- +goose StatementBegin
CREATE FUNCTION delivery_rank(s TEXT) RETURNS INT
  LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT CASE s WHEN 'SCHEDULED' THEN 0 WHEN 'PENDING' THEN 1 WHEN 'RETRY' THEN 1
                WHEN 'SENDING' THEN 2 WHEN 'SENT' THEN 3 WHEN 'DELIVERED' THEN 4
                WHEN 'OPENED' THEN 5 WHEN 'CLICKED' THEN 6 ELSE 100 END
$$;
-- +goose StatementEnd

-- +goose Down

DROP FUNCTION IF EXISTS delivery_rank(TEXT);
DROP TABLE IF EXISTS
  pending_receipts, broadcast_chunks, delivery_events, deliveries, notifications,
  template_versions, templates, suppressions, user_preferences, category_defaults,
  categories, devices, users, api_clients;
