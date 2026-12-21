# Notification System: Implementation Plan

**Go · PostgreSQL · Redis (Streams) · FCM · SMTP · MSG91 (faked) · Docker**. No WhatsApp Business API and no paid services (see §0 and §1).

> **Schedule:** Month 5, Weeks 1–2. 2 weeks (see `9_Month_Implementation_Plan.docx`, Vol 1 Ch 10).
> **Goal:** A multi-channel notification system (push, email, SMS) that can broadcast to 1M users without blocking, never loses an accepted notification, and keeps OTPs fast while a broadcast is running.
> **Headline demos:** (1) one `curl` makes your phone buzz, sends an SMS and delivers an email; (2) a 1M-user broadcast whose API call returns in milliseconds, survives Redis being wiped halfway through, and ends with an exact invariant check.

> **Who calls this system**
> - **Hotel reservation system** (already planned): it defined `notify.Notifier` as the contract this system must satisfy. §14 shows the mapping, and `pkg/client` makes its `notify/http.go` adapter about 40 lines.
> - **Distributed Email Service (Weeks 3–4):** it builds on this repo's email channel, templates, suppressions and event table. §23 lists the handoff seams.
> - **Booking system and the Month 8 monitoring platform:** they consume this system as a client and a scrape target respectively.

---

## Table of contents

0. [Scope: what changed from the docx](#0-scope-what-changed-from-the-docx)
1. [Before Day 1: accounts (all free)](#1-before-day-1-accounts-all-free)
2. [Core idea and guarantees](#2-core-idea-and-guarantees)
3. [Architecture](#3-architecture)
4. [Domain model and state machines](#4-domain-model-and-state-machines)
5. [Project layout and dependencies](#5-project-layout-and-dependencies)
6. [Database schema](#6-database-schema)
7. [Queues on Redis](#7-queues-on-redis-internalqueue)
8. [Transactional send path](#8-transactional-send-path-internaldispatch)
9. [Fan-out engine (broadcasts)](#9-fan-out-engine-internalfanout)
10. [Channel workers, retries and the repair sweeper](#10-channel-workers-retries-and-the-repair-sweeper-internalworker)
11. [Channels: push, email, SMS](#11-channels)
12. [Template engine](#12-template-engine-internaltemplate)
13. [Contacts and preferences](#13-contacts-and-preferences-internalprefs)
14. [Delivery receipts and event tracking](#14-delivery-receipts-and-event-tracking)
15. [REST API](#15-rest-api)
16. [Go client and hotel compatibility](#16-go-client-and-hotel-compatibility-pkgclient)
17. [Config](#17-config-env-vars)
18. [Testing strategy](#18-testing-strategy)
19. [Docker, demos, benchmark and metrics](#19-docker-demos-benchmark-and-metrics)
20. [Fourteen-day schedule](#20-fourteen-day-schedule)
21. [Blog post outline](#21-blog-post-outline)
22. [Edge cases checklist](#22-edge-cases-checklist)
23. [Deliverables and handoff](#23-deliverables-and-handoff)
24. [Low-level design](#24-low-level-design)

---

## 0. Scope: what changed from the docx

| Docx feature | This plan |
|---|---|
| WhatsApp Business API, first-class channel | **Dropped.** The `whatsapp` channel name is still *accepted* by the API (the hotel contract uses it) and returns `SKIPPED: unsupported_channel` per delivery. It doesn't fail the request. The provider interface stays open, so adding WhatsApp later means one new `channel/whatsapp` package. |
| Firebase Cloud Messaging (Android + iOS) | **Kept.** FCM HTTP v1. Android and web push are demoed. iOS is wired through FCM but needs an APNs key (paid Apple Developer account), so it is config-only. |
| Email via SMTP with open and click tracking | **Kept.** Pooled SMTP, open pixel, signed click redirects, one-click unsubscribe. Bounce/DSN/DKIM work belongs to Weeks 3–4. |
| SMS via MSG91 with automatic failover | **Kept, but MSG91 is faked.** MSG91 primary (its client runs against the `cmd/sink` fake, because real MSG91 needs paid credits and DLT registration), Twilio secondary (free trial), circuit breaker, chaos switch for the demo. |
| Fan-out to 1M users without blocking | **Kept, and it is the centrepiece.** Chunked, resumable, back-pressured, with priority isolation from transactional traffic. |
| Per-user channel preferences in PostgreSQL | **Kept.** Per category × channel, with mandatory categories (OTP and security). |
| Template engine with variable substitution | **Kept.** Versioned, per channel and locale, required-variable validation, preview endpoint. |
| Retry queue with exponential backoff in Redis | **Kept.** A Redis sorted set as a delay queue plus a Lua mover. Full jitter, `Retry-After` honoured. |
| Delivery receipts per message per channel | **Kept.** Monotonic status per delivery plus an append-only event log. |
| Demo: "send yourself a WhatsApp message" | **Replaced** by the two headline demos above. |

---

## 1. Before Day 1: accounts (all free)

**Nothing in this plan costs money.** About 30 minutes of setup in total, and no card is needed for any of it.

| What | Why | Effort |
|---|---|---|
| **Firebase project** (free Spark plan): enable Cloud Messaging, download a service-account JSON, create a Web app and a VAPID key | Push channel and the web demo client | ~10 min |
| **Gmail app password** (needs 2-Step Verification on your Google account) | Optional real email for the demo video. Dev, tests and benchmarks all use Mailpit. | ~5 min |
| **Twilio trial** (free trial credit, no card), with your own number verified | Optional real SMS on the secondary provider. If it doesn't deliver to your Indian number, run Twilio against the sink as well. | ~10 min |
| **`cloudflared` quick tunnel** (no account: `cloudflared tunnel --url http://localhost:8080`) | Your phone needs HTTPS for web push; the Twilio status webhook needs to reach your laptop | ~2 min |
| Android phone with Chrome | Real push on the demo video | None |

**Excluded because they cost money or take a lot of effort:**

| Item | Why it's out | What replaces it |
|---|---|---|
| **MSG91 + DLT registration** | DLT entity registration has a fee, MSG91 needs paid SMS credits, and approval can take weeks with business documents | The MSG91 client is still built against its documented API, but it only ever talks to the MSG91 fake in `cmd/sink`. The failover demo works the same way (§11.3). |
| **iOS push (APNs)** | Needs a paid Apple Developer account | Android and web push only. iOS is config-only. |
| **Paid SMTP relays / AWS SES** | Need a card | Mailpit plus an optional Gmail app password |

---

## 2. Core idea and guarantees

**PostgreSQL is the source of truth. Redis is a fast, disposable index of the work that is due.** Every accepted notification is committed to Postgres before the API returns `202`. Redis Streams carry only delivery IDs. If Redis is wiped, the repair sweeper rebuilds the queues from Postgres. That's the property the chaos demo proves, and it's the thesis of the blog post.

| Guarantee | Mechanism | Can it fail? |
|---|---|---|
| An accepted request is never lost | The Postgres commit happens before `202`; the sweeper re-enqueues anything stuck in `PENDING`/`RETRY`/`SENDING` | Only if Postgres loses committed data |
| A client retry doesn't create a second notification | `UNIQUE (client_id, idempotency_key)` + a request hash; replays return the original response | No |
| A user never gets two delivery rows for one notification and channel | `UNIQUE (notification_id, user_id, channel)`, and fan-out inserts with `ON CONFLICT DO NOTHING` | No |
| Only one worker sends a given delivery at a time | A conditional claim `UPDATE` with a lease (`locked_until`) | A lease can expire under a long GC pause or stall. That widens the duplicate window below |
| Every delivery reaches the provider **at least once** | Retries + lease expiry + sweeper | **Exactly-once is impossible** when providers have no idempotency key (FCM, SMTP). The window is: the provider accepted, then we crashed before persisting `SENT`. It is measured and reported in §19, not hidden |
| An OTP isn't stuck behind a broadcast | Separate `high`/`bulk` streams per channel with **dedicated worker pools** | No, as long as the high pool isn't itself saturated |
| An SMS provider outage doesn't stop SMS | Per-provider circuit breaker + failover to the secondary | If both providers are down, it falls back to retry with backoff |
| An opted-out user never receives a message | Preferences are checked when the delivery is planned **and again at send time** | No |
| Receipt status never goes backwards | Rank-guarded updates (`DELIVERED` can't overwrite `CLICKED`) | No |

**Lesson for the blog:** the queue is an optimisation, and the database is what makes the system correct. It's the same shape of argument as the hotel chapter's "the lock is efficiency, the version check is correctness."

---

## 3. Architecture

This follows SDI Vol 1 Ch 10: API servers, a notification log, per-channel queues, workers and third-party providers. Added on top: priority isolation, a repair sweeper, and a fan-out planner.

```
                   ┌──────────────────────────── cmd/api (N replicas) ───────────────────────────┐
 client ──HTTP──►  │ auth → idempotency → validate → resolve recipient → prefs → plan deliveries │
 (hotel, curl,     │          │  one PG tx: notifications + deliveries rows                      │
  pkg/client)      │          └─► XADD delivery ids ─────────┐                                    │
                   │ /t/o /t/c /u  (tracking, unsubscribe)   │  /webhooks/* (DLRs)                │
                   └─────────────────────────────────────────┼───────────────────────────────────┘
                                                             ▼
          Redis   q:push:high  q:push:bulk  q:email:high  q:email:bulk  q:sms:high  q:sms:bulk
                  q:fanout (broadcast chunks)      q:delayed (ZSET: retries + scheduled)
                                                             │
                   ┌──────────────────────── cmd/worker (N replicas, roles via flags) ───────────┐
                   │ fanout pool: chunk → load users+prefs → bulk INSERT deliveries → XADD bulk   │
                   │ channel pools (per channel × priority):                                      │
                   │   XREADGROUP → batch claim in PG → re-check prefs/expiry → render → send     │
                   │   → batched result writer (status + events) → XACK/XDEL                      │
                   │ mover (250ms): q:delayed due items → streams   (Lua, atomic)                 │
                   │ sweeper (30s, pg advisory lock): rebuild lost queue entries from PG          │
                   │ reconciler (10s): match early receipts to deliveries                         │
                   └───────────────┬───────────────────────┬──────────────────────┬──────────────┘
                                   ▼                       ▼                      ▼
                          FCM HTTP v1 (OAuth2)     SMTP pool (relay)     MSG91 ─breaker─► Twilio
                                   │                       │                      │
                   (client receipt POST)       (pixel/click hit API)       (DLR webhooks)
```

`cmd/sink` is a fake FCM, MSG91, Twilio and SMTP server with knobs for latency and errors. The benchmark and the tests point the **real provider clients** at it, so the HTTP and SMTP code paths are exercised end to end at 1M scale without sending a million real messages.

The component-level design (packages, interfaces, concurrency model, sequence diagrams, Redis key and SQL query catalogues) is in [§24](#24-low-level-design).

---

## 4. Domain model and state machines

```
ApiClient 1──* Notification 1──* Delivery 1──* DeliveryEvent
                    │ (type = transactional | broadcast)
                    └──* BroadcastChunk            (broadcast only)
User 1──* Device          User 1──* UserPreference(category × channel)
Template 1──* TemplateVersion(version × channel × locale)      Category 1──* Template
Suppression(channel, address)        PendingReceipt (receipt that arrived before its delivery was matched)
```

- **Notification:** one logical request. For a transactional send it covers one user. For a broadcast it covers an audience.
- **Delivery:** one (notification, user, channel). This is the unit that is queued, retried, sent and tracked. A push delivery fans out to all the user's active devices inside a single provider call.

### Delivery state machine

```
 SCHEDULED ──(send_at within horizon)──► PENDING ──claim──► SENDING ──ok──► SENT ──► DELIVERED ──► OPENED ──► CLICKED
     │                                     ▲  │              │  │                 (receipts; monotonic by rank)
     │                                     │  │              │  └─retryable─► RETRY ──(due)──► PENDING
     │                                     │  │              └─permanent / max attempts──► FAILED
     └──cancel──► CANCELLED ◄──cancel──────┘  ├─opted out / no address / suppressed / unsupported──► SKIPPED
                                              └─past expires_at──► EXPIRED
```

- **Worker transitions** use an explicit `WHERE status = 'X'` (claim: `PENDING|RETRY → SENDING`; result: `SENDING → SENT|RETRY|FAILED`).
- **Receipt transitions** use the rank guard: `WHERE delivery_rank(status) < delivery_rank($new)`. A carrier `failed` DLR may move `SENT → FAILED`.
- **Terminal:** `FAILED`, `SKIPPED`, `EXPIRED`, `CANCELLED`, plus anything at `SENT` or above that is done retrying.

### Notification (broadcast) state machine

`ACCEPTED → PLANNING → FANNING_OUT → DISPATCHED → COMPLETED`, plus `CANCELLING → CANCELLED` from any state before `COMPLETED`. A transactional notification goes `ACCEPTED → DISPATCHED` in the same transaction.

---

## 5. Project layout and dependencies

```
notification-system-go/
├── cmd/
│   ├── api/main.go                # HTTP API, tracking endpoints, webhooks, /demo page
│   ├── worker/main.go             # --roles=fanout,push,email,sms,mover,sweeper,reconciler (default: all)
│   ├── sink/main.go               # fake FCM + MSG91 + Twilio + SMTP; counts receipts per delivery id
│   ├── seed/main.go               # 1M users via COPY, devices, preference mix
│   └── loadgen/main.go            # transactional RPS load + OTP latency probe during broadcasts
├── internal/
│   ├── config/                    # env parsing, defaults, validation
│   ├── platform/                  # clock, uuidv7, slog, metrics registry, pg/redis setup, tx helper
│   ├── domain/                    # types, statuses + ranks, errors, channel/priority enums (pure)
│   ├── store/postgres/            # users, devices, prefs, templates, notifications, deliveries,
│   │                              # events, broadcasts, suppressions, receipts, idempotency
│   ├── queue/
│   │   ├── streams.go             # XADD/XREADGROUP/XACK/XAUTOCLAIM wrappers, stream naming
│   │   ├── delayed.go             # ZADD + Lua mover
│   │   └── backpressure.go        # XLEN high/low watermarks
│   ├── dispatch/                  # transactional send path: resolve → prefs → plan → persist → enqueue
│   ├── fanout/                    # planner, chunk worker, cancel
│   ├── worker/
│   │   ├── loop.go                # generic consumer: read → claim → send → record
│   │   ├── claim.go               # batch claim SQL
│   │   ├── results.go             # batched result writer (UPDATE … FROM unnest)
│   │   ├── retry.go               # backoff policy, error classification → next state
│   │   ├── sweeper.go             # repair loop (advisory-locked)
│   │   └── reclaim.go             # XAUTOCLAIM of idle pending entries
│   ├── provider/
│   │   ├── provider.go            # Sender interface, Message, Result, error kinds
│   │   ├── breaker.go             # per-provider circuit breaker
│   │   ├── chaos.go               # decorator: injected latency/errors, toggled via admin API
│   │   └── ratelimit.go           # per-provider token bucket
│   ├── channel/
│   │   ├── push/fcm.go            # FCM HTTP v1 over net/http + oauth2 token source
│   │   ├── email/                 # smtp pool, MIME builder, tracking rewrite, unsubscribe headers
│   │   └── sms/                   # msg91.go, twilio.go, failover.go, segments.go, phone.go
│   ├── template/                  # store, render (text/html), funcs, locale fallback, cache
│   ├── prefs/                     # resolution: requested ∩ template ∩ addressable ∩ allowed ∩ !suppressed
│   ├── tracking/                  # HMAC tokens, pixel, click redirect, unsubscribe handlers
│   ├── receipts/                  # DLR webhooks, push receipts, reconciler
│   └── httpapi/                   # router (Go 1.22+ patterns), handlers, middleware, errors
├── pkg/client/                    # public Go SDK used by the hotel system and others
├── web/demo/                      # index.html + firebase-messaging-sw.js (registers web push token)
├── migrations/                    # goose, embedded via embed.FS
├── deploy/                        # docker-compose.yml, prometheus.yml, grafana/ (stretch)
├── scripts/                       # demo-*.sh, invariants.sql
├── docs/blog/
├── Dockerfile (multi-stage, distroless) · Makefile
```

**Dependencies (keep them few):**

- `github.com/jackc/pgx/v5` (pgxpool, `CopyFrom`, arrays for `unnest`)
- `github.com/redis/go-redis/v9`
- `github.com/pressly/goose/v3` (migrations, embedded)
- `github.com/google/uuid` (v7 IDs, same as the hotel repo)
- `github.com/prometheus/client_golang`
- `golang.org/x/oauth2/google` (FCM access tokens; **no Firebase Admin SDK**, so the endpoint stays configurable for the sink)
- `github.com/wneessen/go-mail` (SMTP client and MIME)
- `golang.org/x/net/html` (click-tracking link rewrite)
- `github.com/nyaruka/phonenumbers` (E.164 validation)
- `golang.org/x/time/rate` (per-provider token bucket; swap in your Month 2 rate limiter if it's published)
- `github.com/emersion/go-smtp` (`cmd/sink` SMTP server only)
- `github.com/testcontainers/testcontainers-go` (tests only)

The standard library covers routing (`net/http` method patterns), logging (`log/slog`), templates (`text/template`, `html/template`) and HMAC. No framework.

---

## 6. Database schema

`migrations/0001_init.up.sql`:

```sql
CREATE TABLE api_clients (
  id          UUID PRIMARY KEY,
  name        TEXT NOT NULL UNIQUE,
  key_hash    BYTEA NOT NULL UNIQUE,                  -- sha256(api key); key shown once at creation
  scopes      TEXT[] NOT NULL DEFAULT '{send}',       -- send | admin
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  disabled_at TIMESTAMPTZ
);

CREATE TABLE users (
  id          TEXT PRIMARY KEY,                       -- caller's user id (e.g. hotel guest id)
  seq         BIGINT GENERATED ALWAYS AS IDENTITY UNIQUE,  -- dense integer for fan-out chunking
  name        TEXT,
  email       TEXT,
  phone_e164  TEXT,
  locale      TEXT NOT NULL DEFAULT 'en',
  timezone    TEXT NOT NULL DEFAULT 'Asia/Kolkata',
  attrs       JSONB NOT NULL DEFAULT '{}',            -- segment filters: {"city":"BLR","tier":"gold"}
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX users_attrs_gin ON users USING gin (attrs jsonb_path_ops);

CREATE TABLE devices (
  id              UUID PRIMARY KEY,
  user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  platform        TEXT NOT NULL CHECK (platform IN ('android','ios','web')),
  token           TEXT NOT NULL UNIQUE,               -- re-registering a token moves it to the new user
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_seen_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  disabled_at     TIMESTAMPTZ,
  disabled_reason TEXT                                -- 'unregistered' | 'sender_mismatch' | 'user_removed'
);
CREATE INDEX devices_active_by_user ON devices (user_id) WHERE disabled_at IS NULL;

CREATE TABLE categories (
  name      TEXT PRIMARY KEY,                         -- security | transactional | reminders | marketing
  mandatory BOOLEAN NOT NULL DEFAULT false            -- security: preferences cannot disable it
);

CREATE TABLE category_defaults (
  category TEXT NOT NULL REFERENCES categories(name),
  channel  TEXT NOT NULL CHECK (channel IN ('push','email','sms')),
  enabled  BOOLEAN NOT NULL,
  PRIMARY KEY (category, channel)                     -- e.g. marketing/sms = false by default
);

CREATE TABLE user_preferences (
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  category   TEXT NOT NULL REFERENCES categories(name),
  channel    TEXT NOT NULL CHECK (channel IN ('push','email','sms')),
  enabled    BOOLEAN NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, category, channel)            -- absent row → category_defaults
);

CREATE TABLE suppressions (
  channel    TEXT NOT NULL CHECK (channel IN ('email','sms')),
  address    TEXT NOT NULL,                           -- lower(email) | E.164
  reason     TEXT NOT NULL,                           -- 'unsubscribed' | 'invalid' | (Weeks 3–4: 'bounced','complaint')
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (channel, address)
);

CREATE TABLE templates (
  key              TEXT PRIMARY KEY,                  -- = hotel's Kind, e.g. 'booking_confirmed'
  category         TEXT NOT NULL REFERENCES categories(name),
  default_channels TEXT[] NOT NULL,
  active_version   INT,                               -- NULL until first publish
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE template_versions (                      -- immutable once inserted
  template_key  TEXT NOT NULL REFERENCES templates(key),
  version       INT  NOT NULL,
  channel       TEXT NOT NULL CHECK (channel IN ('push','email','sms')),
  locale        TEXT NOT NULL DEFAULT 'en',
  subject       TEXT,                                 -- email
  body_text     TEXT NOT NULL,                        -- email text part | push body | sms body
  body_html     TEXT,                                 -- email
  push_title    TEXT,
  link          TEXT,                                 -- push click-through / CTA (templated)
  provider_params JSONB NOT NULL DEFAULT '{}',        -- {"msg91":{"template_id":"…","vars":{"var1":"{{.name}}"}}}
  required_vars TEXT[] NOT NULL DEFAULT '{}',
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (template_key, version, channel, locale)
);

CREATE TABLE notifications (
  id               UUID PRIMARY KEY,                  -- uuidv7
  client_id        UUID NOT NULL REFERENCES api_clients(id),
  type             TEXT NOT NULL CHECK (type IN ('transactional','broadcast')),
  idempotency_key  TEXT NOT NULL,
  request_hash     BYTEA NOT NULL,                    -- sha256 of canonical request body
  template_key     TEXT NOT NULL REFERENCES templates(key),
  template_version INT  NOT NULL,                     -- pinned at accept time
  category         TEXT NOT NULL,
  priority         TEXT NOT NULL CHECK (priority IN ('high','bulk')),
  channels         TEXT[],                            -- requested; NULL = template defaults
  data             JSONB NOT NULL DEFAULT '{}',
  audience         JSONB,                             -- broadcast only: {"all":true} | {"attrs":{…}} | {"user_ids":[…]}
  status           TEXT NOT NULL,
  send_at          TIMESTAMPTZ,
  expires_at       TIMESTAMPTZ,                       -- e.g. OTP: now()+5m; worker → EXPIRED after this
  response         JSONB,                             -- cached 202 body for idempotent replay
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (client_id, idempotency_key)
);

CREATE TABLE deliveries (
  id               UUID PRIMARY KEY,
  notification_id  UUID NOT NULL REFERENCES notifications(id),
  user_id          TEXT NOT NULL,
  channel          TEXT NOT NULL CHECK (channel IN ('push','email','sms','whatsapp')),
  priority         TEXT NOT NULL,
  status           TEXT NOT NULL CHECK (status IN ('SCHEDULED','PENDING','SENDING','RETRY','SENT',
                     'DELIVERED','OPENED','CLICKED','FAILED','SKIPPED','EXPIRED','CANCELLED')),
  skip_reason      TEXT,                              -- opted_out | no_address | no_device | suppressed | unsupported_channel | frequency_cap
  address          TEXT,                              -- snapshot of email / phone at plan time (push resolves devices at send)
  attempts         INT NOT NULL DEFAULT 0,
  max_attempts     INT NOT NULL,
  next_attempt_at  TIMESTAMPTZ,
  locked_until     TIMESTAMPTZ,
  enqueued_at      TIMESTAMPTZ,
  provider         TEXT,                              -- which provider actually sent it (failover visible)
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
CREATE INDEX deliveries_active ON deliveries (status, next_attempt_at)
  WHERE status IN ('SCHEDULED','PENDING','SENDING','RETRY');          -- sweeper
CREATE INDEX deliveries_provider_msg ON deliveries (provider, provider_msg_id)
  WHERE provider_msg_id IS NOT NULL;                                  -- DLR lookup
CREATE INDEX deliveries_progress ON deliveries (notification_id, status);
CREATE INDEX deliveries_user ON deliveries (user_id, created_at DESC);

CREATE TABLE delivery_events (                         -- append-only audit trail
  id          BIGSERIAL PRIMARY KEY,
  delivery_id UUID NOT NULL,
  type        TEXT NOT NULL,                          -- sent | attempt_failed | retry_scheduled | failed | skipped |
                                                      -- delivered | opened | clicked | unsubscribed | expired |
                                                      -- cancelled | failover | token_invalidated | breaker_open
  provider    TEXT,
  meta        JSONB NOT NULL DEFAULT '{}',
  at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX delivery_events_by_delivery ON delivery_events (delivery_id, at);

CREATE TABLE broadcast_chunks (
  notification_id UUID NOT NULL REFERENCES notifications(id),
  chunk_no        INT NOT NULL,
  start_seq       BIGINT NOT NULL,
  end_seq         BIGINT NOT NULL,                    -- inclusive users.seq range
  status          TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','DONE')),
  rows_created    INT,
  done_at         TIMESTAMPTZ,
  PRIMARY KEY (notification_id, chunk_no)
);

CREATE TABLE pending_receipts (                       -- receipt arrived before provider_msg_id was persisted
  id              BIGSERIAL PRIMARY KEY,
  provider        TEXT NOT NULL,
  provider_msg_id TEXT NOT NULL,
  event           TEXT NOT NULL,
  payload         JSONB NOT NULL,
  received_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  attempts        INT NOT NULL DEFAULT 0
);

CREATE FUNCTION delivery_rank(s TEXT) RETURNS INT IMMUTABLE LANGUAGE sql AS $$
  SELECT CASE s WHEN 'SCHEDULED' THEN 0 WHEN 'PENDING' THEN 1 WHEN 'RETRY' THEN 1
                WHEN 'SENDING' THEN 2 WHEN 'SENT' THEN 3 WHEN 'DELIVERED' THEN 4
                WHEN 'OPENED' THEN 5 WHEN 'CLICKED' THEN 6 ELSE 100 END $$;
```

The seed migration inserts the four categories, `category_defaults`, and the hotel's ten template keys with English email/push/SMS versions.

**Retention job** (worker, nightly): delete `delivery_events` older than 30 days and `pending_receipts` older than 7 days. Clear `notifications.response` older than 7 days; the idempotency window is 7 days and is documented in the API reference.

---

## 7. Queues on Redis (`internal/queue`)

### Streams

| Key | Contents | Consumer group |
|---|---|---|
| `q:{channel}:high` | `d=<delivery_id>` for transactional/OTP traffic | `workers` |
| `q:{channel}:bulk` | `d=<delivery_id>` for broadcast traffic | `workers` |
| `q:fanout` | `n=<notification_id> c=<chunk_no>` | `fanout` |
| `q:delayed` (ZSET) | member `"q:sms:high\|<delivery_id>"`, score = due time in ms | (mover) |

- **Only IDs go in Redis.** The payload is in Postgres. That keeps Redis memory small (about 100 B per entry) and makes rebuilding the queues trivial.
- Redis runs with `appendonly yes`. That reduces how often the sweeper has to do repair work, but correctness doesn't depend on it.
- After a delivery is processed: `XACK` + `XDEL` in one pipeline, so `XLEN` equals the real backlog. That number drives both backpressure and the queue-depth metric.

### Delayed queue mover (every 250ms, one Lua call)

```lua
-- KEYS[1] = q:delayed ; ARGV[1] = now_ms ; ARGV[2] = batch
local items = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, ARGV[2])
for _, m in ipairs(items) do
  local stream, id = string.match(m, '^(.-)|(.+)$')
  redis.call('XADD', stream, '*', 'd', id)
  redis.call('ZREM', KEYS[1], m)
end
return #items
```

The script is atomic, so two mover replicas can't double-move. It touches undeclared keys, which is fine on a single Redis node. Put a comment in the code saying that Redis Cluster would need hash-tagged keys.

### Stuck entries (`reclaim.go`, every 15s)

`XAUTOCLAIM q:… workers <me> 60000 0-0 COUNT 100` takes over entries whose consumer died. The Postgres claim decides whether the delivery still needs sending.

### Backpressure (`backpressure.go`)

The fan-out worker checks the `XLEN` of its target bulk streams before each chunk. Above `FANOUT_HIGH_WATERMARK` (default 200k) it sleeps until the backlog drops below `FANOUT_LOW_WATERMARK` (50k). Redis memory stays bounded however large the audience is.

---

## 8. Transactional send path (`internal/dispatch`)

`POST /v1/notifications`. Target: **p99 < 20 ms** with no provider in the path.

1. **Auth:** bearer API key → `api_clients` (sha256 lookup, cached for 60s).
2. **Validate:** template exists and has an active version; `channels ⊆ {push,email,sms,whatsapp}`; `priority` is `high` (default) or `bulk`; `send_at`/`expires_at` are sane; `data` contains every `required_vars` entry of every channel version that will be used. If not: `422 template_data_invalid`, which the client treats as **permanent**.
3. **Idempotency:** `INSERT … ON CONFLICT (client_id, idempotency_key) DO NOTHING RETURNING`. On conflict, load the row. If the hash matches, return the cached `response` with `200` and `Idempotent-Replayed: true`. If it doesn't, return `422 idempotency_key_reused`.
4. **Resolve the recipient:** `to.user_id` is required. Inline `name`/`email`/`phone` are **upserted** into `users`. The phone is normalised to E.164; an invalid phone makes the SMS delivery `SKIPPED: invalid_address`, not the whole request.
5. **Plan deliveries:** apply `prefs.Resolve` (§13) to each channel in `channels ?? template.default_channels`. Each channel gets `PENDING` (or `SCHEDULED` if `send_at` > now + 1h), or `SKIPPED` with a reason.
6. **Persist:** one transaction writes the `notifications` row (status `DISPATCHED`) and all the `deliveries` rows.
7. **Enqueue:** `XADD` each `PENDING` delivery to `q:{channel}:{priority}`. If `send_at` is within the hour, `ZADD q:delayed` instead. Then set `enqueued_at`. **If Redis is down, still return `202`.** The rows are committed, and the sweeper enqueues them when Redis is back. The response then carries `"queue":"deferred"`.
8. **Respond `202`** with per-channel results. The same body is stored in `notifications.response` for replay.

---

## 9. Fan-out engine (`internal/fanout`)

`POST /v1/broadcasts` returns in **under 50 ms for any audience size**, because it only inserts one `notifications` row (`type=broadcast`, `status=ACCEPTED`, `priority=bulk`).

### Planner (worker role `fanout`; claims `ACCEPTED` broadcasts with `FOR UPDATE SKIP LOCKED`)

1. Set the status to `PLANNING`.
2. Walk the audience's `users.seq` values with keyset pagination: `SELECT seq FROM users WHERE <audience filter> AND seq > $cursor ORDER BY seq LIMIT 1 OFFSET 999`. Each step gives one chunk boundary. For 1M users that is about 1,000 index-only reads, which takes seconds.
3. Insert the `broadcast_chunks` rows, set the status to `FANNING_OUT`, and `XADD q:fanout` for each chunk.

### Chunk worker

1. Check backpressure (§7) and whether the broadcast is `CANCELLING`. If it is, mark the chunk `DONE` with `rows_created = 0`.
2. In **one query**, load the users in `[start_seq, end_seq]` that match the filter. Include their preference overrides (aggregated as JSON) and `EXISTS(active device)`.
3. Run `prefs.Resolve` in Go for each user and channel. Skipped deliveries are written too, so "why didn't user X get it?" has an answer.
4. In **one transaction:** `INSERT INTO deliveries SELECT * FROM unnest($1::uuid[], $2::text[], …) ON CONFLICT DO NOTHING`, then mark the chunk `DONE`. Using `unnest` rather than `COPY` keeps `ON CONFLICT`, so a re-processed chunk after a crash is a no-op.
5. Pipeline an `XADD` for every new `PENDING` delivery to `q:{channel}:bulk`. A crash between commit and `XADD` is repaired by the sweeper.
6. When the last chunk is done, the broadcast becomes `DISPATCHED`. A periodic check flips it to `COMPLETED` once it has no non-terminal deliveries.

### Rendering at 1M scale

Templates are rendered **at send time** in the channel worker, not at fan-out. Versions are immutable and pinned on the notification, so re-rendering is deterministic, and 1M rendered bodies never get stored. Parsed templates are cached by `(key, version, channel, locale)`.

### Cancel

`POST /v1/broadcasts/{id}/cancel` sets `CANCELLING` and then runs `UPDATE deliveries SET status='CANCELLED' WHERE notification_id=$1 AND status IN ('SCHEDULED','PENDING','RETRY')`. Workers' claims skip `CANCELLED` rows, so IDs already in Redis become no-ops. Deliveries in `SENDING` finish; that is documented.

### Progress

`GET /v1/broadcasts/{id}` returns `chunks_done/total`, plus `SELECT status, count(*) … GROUP BY status` from the `deliveries_progress` index. That's fine at 1M rows; Redis counters are a later optimisation.

### Why not FCM topics?

FCM topics would push the fan-out work onto Google, and you would lose per-user preferences, receipts, cancellation and multi-channel. That's a paragraph for the blog.

---

## 10. Channel workers, retries and the repair sweeper (`internal/worker`)

### Pools

There is one pool per (channel, priority). The defaults are `push:high=16, push:bulk=64, email:high=8, email:bulk=32, sms:high=8, sms:bulk=16` goroutines, configurable. **High pools never read bulk streams.** That is the whole priority-isolation story: an OTP never waits behind 1M marketing pushes.

### Loop (`loop.go`)

```go
for ctx.Err() == nil {
    msgs := xreadgroup(stream, group, consumer, count=50, block=2s)
    ids := deliveryIDs(msgs)
    claimed := store.ClaimBatch(ctx, ids, lease)         // §claim below; unclaimed = already handled
    for _, d := range claimed {                           // bounded concurrency inside the pool
        switch {
        case d.ExpiresAt.Before(now):     results.Expire(d)
        case !prefs.StillAllowed(d):      results.Skip(d, "opted_out")      // user unsubscribed mid-broadcast
        default:
            msg, err := render(d)                         // render error → permanent
            res, err := sender.Send(ctx, msg)             // provider chain: ratelimit → chaos → breaker/failover → client
            results.Record(d, res, err)                   // classify → SENT | RETRY(backoff) | FAILED
        }
    }
    ackAndDel(stream, msgs)                               // ack everything: PG decides truth, sweeper repairs
}
```

### Batch claim (`claim.go`)

```sql
UPDATE deliveries d
SET status='SENDING', attempts=attempts+1, locked_until=now()+$2::interval, updated_at=now()
FROM notifications n
WHERE d.id = ANY($1) AND n.id = d.notification_id
  AND (d.status IN ('PENDING','RETRY') OR (d.status='SENDING' AND d.locked_until < now()))
RETURNING d.*, n.template_key, n.template_version, n.data, n.expires_at, n.category;
```

A row that isn't returned was cancelled, is already done, or is held by another worker. It is acked and dropped.

### Batched result writer (`results.go`)

Outcomes are buffered and flushed every `RESULT_FLUSH_MS` (bulk: 100 ms, high: 0 = immediate) or every 500 rows. Each flush is one `UPDATE deliveries … FROM unnest(...) WHERE d.status='SENDING'` plus one `INSERT INTO delivery_events SELECT … FROM unnest(...)`.

**Trade-off to document:** a crash before a flush leaves rows in `SENDING`. The lease expires, the delivery is resent, and the message is duplicated. Batching widens the at-least-once window by up to the flush interval. That's why high priority flushes immediately.

### Error classification (`retry.go`)

| Provider error kind | Next state | Notes |
|---|---|---|
| `nil` | `SENT` | Store `provider`, `provider_msg_id`, `sent_at` |
| `Retryable(retryAfter)` (5xx, 429, timeout, connection reset) | `RETRY` | `next_attempt_at` = max(Retry-After, backoff) |
| `Permanent` (4xx validation, auth misconfig, render error) | `FAILED` | No retry |
| `InvalidAddress` (FCM `UNREGISTERED`, invalid number) | `FAILED` / per-device disable | Push: disable that token. If every token is dead: `FAILED: no_valid_device` |
| attempts ≥ `max_attempts` | `FAILED` | `max_attempts`: push 5, sms 4, email 8 |

**Backoff:** full jitter, `delay = rand(0, min(cap, base·2^attempt))`, with `base = 2s` and `cap = 10m`. It's written to `next_attempt_at` and `ZADD q:delayed`.

**Ambiguous failure:** a timeout after the request was sent counts as `Retryable` and may cause a duplicate. Add it to the edge-case list and the blog.

**Redrive:** `POST /admin/deliveries/{id}/retry` resets `FAILED` to `PENDING` with `attempts=0`. The "DLQ" is simply `GET /admin/deliveries?status=FAILED`. Postgres is the dead-letter store.

### Repair sweeper (`sweeper.go`, every 30s, guarded by `pg_try_advisory_lock`)

| Finds | Action |
|---|---|
| `PENDING` with `enqueued_at IS NULL OR enqueued_at < now()-60s` | Re-`XADD`, set `enqueued_at=now()` |
| `SENDING` with `locked_until < now()` | Set to `RETRY` with `next_attempt_at=now()` (worker crashed) |
| `RETRY` with `next_attempt_at < now()-60s` | Re-`XADD` (the delayed entry was lost) |
| `SCHEDULED` with `send_at < now()+1h` | Set to `PENDING` + `ZADD q:delayed` at `send_at` |

Batch size is 5,000 per pass, using keyset pagination over the `deliveries_active` partial index. A duplicate enqueue is harmless because the claim is idempotent. **This loop is what makes Redis disposable.**

---

## 11. Channels

### Provider interface (`internal/provider/provider.go`)

```go
type Message struct {
    DeliveryID string
    Channel    domain.Channel
    Priority   domain.Priority
    Email      *EmailContent   // To, Subject, Text, HTML, Headers (List-Unsubscribe …)
    Push       *PushContent    // Tokens []Device, Title, Body, Link, Data map[string]string, TTL
    SMS        *SMSContent     // To (E.164), Body, ProviderParams map[string]map[string]string
    ExpiresAt  time.Time
}

type Result struct {
    Provider      string
    ProviderMsgID string
    Devices       []DeviceResult // push only: per-token outcome
}

type Sender interface {
    Name() string
    Send(ctx context.Context, m Message) (Result, error)
}

// Errors are wrapped so retry.go can classify without knowing providers:
func Retryable(err error, after time.Duration) error
func Permanent(err error) error
func InvalidAddress(err error) error
```

Each **provider** gets its own chain, outermost first: **breaker → chaos → rate limit → client**. The breaker sits outside chaos so injected failures open it. For SMS, a failover wrapper sits above the two provider chains. See §24.5.

### 11.1 Push: FCM HTTP v1 (`channel/push/fcm.go`)

- Send with `POST {FCM_ENDPOINT}/v1/projects/{project}/messages:send`. Get a bearer token from `google.CredentialsFromJSON(…, "https://www.googleapis.com/auth/firebase.messaging")`; the token source caches and refreshes it. Use one HTTP/2 client with `MaxConnsPerHost` tuned.
- One call per device token. Send a user's devices concurrently. The delivery counts as `SENT` if **at least one** device accepted it, and per-device results go into the event `meta`.
- **Payload:** `notification{title, body}`, `data{delivery_id, rt}` where `rt` is an HMAC receipt token, `android{ttl, priority}` (high → `HIGH`), `webpush{fcm_options{link}}`, and `apns{headers{apns-expiration}}`. The link goes through the click-tracking redirect, so push gets **click tracking** too.
- **Errors:** `UNREGISTERED` (404) → disable the token, `InvalidAddress`. `INVALID_ARGUMENT` / `SENDER_ID_MISMATCH` → `Permanent`. `QUOTA_EXCEEDED` (429) and `UNAVAILABLE` / `INTERNAL` → `Retryable`, honouring `Retry-After`.
- **Demo client (`web/demo`):** a page served at `/demo` that loads the Firebase JS SDK, asks for permission, gets a token with the VAPID key, and calls `POST /v1/users/{id}/devices`. The service worker shows notifications and posts `delivered` receipts. Open it on Android Chrome through the tunnel.
- **Receipts:** FCM gives the server no delivery receipts. The client app posts `POST /v1/receipts/push {delivery_id, rt, event: delivered|opened}`. Document that this is the only honest way to get them.

### 11.2 Email: SMTP (`channel/email`)

- **Pool:** `SMTP_POOL_SIZE` persistent connections (go-mail clients). Each connection sends up to `SMTP_MAX_PER_CONN` (100) messages, then reconnects. A connection idle for 30s gets a `NOOP` check. A `421` or broken pipe discards the connection, and the message is `Retryable`.
- **Responses:** `5xx` on `RCPT` → `InvalidAddress` (suppression reason `invalid`). Other `5xx` → `Permanent`. `4xx` → `Retryable`.
- **MIME:** `multipart/alternative` with a text part and an HTML part. Set `Message-ID: <delivery_id@SMTP_MSGID_DOMAIN>`, which is the `provider_msg_id` the bounce handling in Weeks 3–4 will match on.
- **Open tracking:** inject `<img src="{PUBLIC_URL}/t/o/{token}.gif" width=1 height=1 alt="">` before `</body>`. `token = base64url(delivery_id ‖ HMAC-SHA256(key, delivery_id)[:16])`.
- **Click tracking:** parse the HTML with `x/net/html` and rewrite every `http(s)` `href` (not `mailto:` and not the unsubscribe link) to `{PUBLIC_URL}/t/c/{token}?u={url}&s={HMAC(delivery_id‖url)}`. The handler verifies the HMAC **before** redirecting, so there's no open redirect.
- **Unsubscribe:** send `List-Unsubscribe: <{PUBLIC_URL}/u/{token}>` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click` (RFC 8058). A `POST` disables (category, email) for the user. A `GET` shows a confirm page. Mandatory categories carry no unsubscribe header.
- **Dev:** Mailpit in compose (SMTP `:1025`, UI `:8025`). **Bench:** the `cmd/sink` SMTP server.
- **Caveats for the README and blog:** Apple Mail Privacy Protection pre-fetches pixels, which inflates opens, and corporate link scanners pre-click links. Record the `User-Agent` in event `meta`.

### 11.3 SMS: MSG91 + Twilio failover (`channel/sms`)

- **MSG91 (always against the sink):** write the client against MSG91's documented Flow API (`POST /api/v5/flow`, `authkey` header). Send `template_id` and the variables from `provider_params.msg91.vars`, rendered with the same data. **In the real API MSG91 renders the text, not us.** `cmd/sink` implements the same endpoint, response shape and DLR callback, so `MSG91_BASE_URL` points at the sink. Copy the request and response shapes from MSG91's public docs on Day 7; you don't need an account. Say this plainly in the README.
- **Twilio:** `POST /2010-04-01/Accounts/{sid}/Messages.json` with the body **we** render from `body_text`. Set `StatusCallback={PUBLIC_URL}/webhooks/twilio/status?d={delivery_id}&s={hmac}`. Carrying the delivery ID in the callback sidesteps the receipt race.
- **Failover (`failover.go`):** try the primary unless its breaker is open. On `Retryable` or a transport error, try the secondary **within the same attempt** and record a `failover` event. A `Permanent` or `InvalidAddress` error **doesn't** fail over, because an invalid number is invalid everywhere.
- **Breaker (`provider/breaker.go`):** the breaker opens when ≥ 50% of at least 20 requests in a 30s window fail, or after 5 consecutive transport errors. It stays open for 30s, then goes half-open with one probe. State is exported as `notif_breaker_state{provider}`.
- **Chaos (`provider/chaos.go`):** `POST /admin/chaos/{provider} {"error_rate":1.0,"latency_ms":0}`. The setting is stored in Redis so every worker picks it up. It works in front of **real** providers, which is how the failover demo runs live.
- **Segments (`segments.go`):** GSM-7 allows 160 characters (153 per part); UCS-2 allows 70 (67 per part); Hindi forces UCS-2. The preview endpoint warns about the segment count, and `notif_sms_segments_total` estimates cost.
- **Phone (`phone.go`):** E.164 via `phonenumbers`. Store it normalised and reject invalid numbers at plan time.
- **Real SMS** comes only from Twilio's trial to your verified number. If the trial won't deliver to India, both providers run against the sink, and the failover demo is unchanged.

---

## 12. Template engine (`internal/template`)

- **Model:** a key (for example `booking_confirmed`) → versions → a row for each `(channel, locale)`. Publishing sets `templates.active_version`. Notifications pin the version when they are accepted, so editing a template mid-broadcast doesn't change it.
- **Rendering:** `text/template` for SMS, push and the email text part. `html/template` for the email HTML part, which escapes user data automatically. Both use `Option("missingkey=error")`.
- **Variables:** `data` merged with `user` (`.user.name`, `.user.locale`) and `meta` (`.meta.unsubscribe_url`, `.meta.delivery_id`).
- **Funcs:** `money` (paise → `₹1,234.50`), `date "2 Jan 2006" .check_in` (in the user's timezone), `default`, `upper`, `truncate`.
- **Locale fallback:** the user's locale → `en`. A version missing for a channel means that channel is `SKIPPED: no_template`.
- **Validation:** when a version is created, every template is parsed and `required_vars` is checked against the variables the template actually references (walk the parse tree). Push title/body lengths and the SMS segment count are checked too.
- **Email layout:** a shared `base.html` layout with `{{block "content"}}`. Each template supplies the content block.
- **Cache:** `sync.Map` keyed by `(key, version, channel, locale)`. It is safe without invalidation because versions are immutable.
- **Preview:** `POST /v1/templates/{key}/preview {version?, locale, data}` returns the rendered output for each channel, plus warnings (segments, lengths, missing vars).

---

## 13. Contacts and preferences (`internal/prefs`)

**Categories:** `security` (mandatory: OTP, password reset), `transactional` (bookings, receipts), `reminders`, `marketing`. Every template belongs to exactly one.

`Resolve(user, template, requested) → map[channel]Decision`:

```
for ch in (requested ?? template.default_channels):
  ch == whatsapp                                → SKIPPED unsupported_channel
  no template version for ch                    → SKIPPED no_template
  no address (email/phone) | no active device   → SKIPPED no_address | no_device
  address suppressed                            → SKIPPED suppressed
  !category.mandatory && !enabled(user,cat,ch)  → SKIPPED opted_out
  otherwise                                     → PENDING
```

`enabled` = the user's override if present, else `category_defaults`.

**Re-check at send time:** the claim query joins the current preference, so an unsubscribe during a broadcast takes effect immediately.

**APIs:** `PUT /v1/users/{id}` (contact upsert); `POST` and `DELETE /v1/users/{id}/devices`; `GET` and `PUT /v1/users/{id}/preferences` (`{"marketing":{"sms":false}}`); `DELETE /v1/users/{id}`, which removes contact info and devices and keeps the anonymised delivery history.

**Cut-list extras:** quiet hours (bulk deliveries in the user's local quiet window are rescheduled to its end) and frequency caps (≤ N marketing messages per user per day, using your Month 2 rate limiter).

---

## 14. Delivery receipts and event tracking

| Channel | Event | Source | Lookup |
|---|---|---|---|
| all | `sent`, `attempt_failed`, `retry_scheduled`, `failed`, `skipped`, `expired`, `cancelled` | Workers | Delivery ID |
| push | `delivered`, `opened` | `POST /v1/receipts/push` (HMAC `rt`) | Delivery ID |
| push, email | `clicked` | `GET /t/c/{token}` | Delivery ID in the token |
| email | `opened` | `GET /t/o/{token}.gif` (always returns the 43-byte GIF, even for a bad token) | Delivery ID in the token |
| email | `unsubscribed` | `POST /u/{token}` | Delivery ID in the token |
| sms | `delivered`, `failed` | MSG91 DLR webhook | `(provider, provider_msg_id)` |
| sms | `delivered`, `failed` | Twilio status callback | Delivery ID in the callback URL |

- **Monotonic updates:** `UPDATE deliveries SET status=$new, delivered_at=… WHERE id=$1 AND delivery_rank(status) < delivery_rank($new)`. The event is **always** appended, even when the status doesn't move. An `opened` that arrives before `delivered` still sets `OPENED`, and `delivered_at` is back-filled.
- **The race:** an MSG91 DLR can arrive before the worker has flushed `provider_msg_id`. If the lookup misses, the handler inserts into `pending_receipts` and returns `200`, so the provider doesn't retry forever. The reconciler retries the match every 10s for up to 10 minutes, then logs and drops it. This is good blog material.
- **Webhook auth:** Twilio uses `X-Twilio-Signature` (HMAC-SHA1 over the URL and parameters). MSG91 uses a shared secret in the URL path, plus an IP allowlist if MSG91 publishes one. Duplicate webhooks are harmless because of the rank guard.
- **History:** `GET /v1/notifications/{id}` returns the deliveries with their full event timelines. `GET /v1/users/{id}/deliveries?limit=50` gives a user's history.

---

## 15. REST API

All routes are under `/v1`, use JSON, and authenticate with `Authorization: Bearer nsk_…`. Admin routes need the `admin` scope.

### Send

| Method | Path | Notes |
|---|---|---|
| `POST` | `/v1/notifications` | Transactional send → `202` |
| `GET` | `/v1/notifications/{id}` | Deliveries + timeline |
| `POST` | `/v1/broadcasts` | Admin → `202` immediately |
| `GET` | `/v1/broadcasts/{id}` | Progress + status counts |
| `POST` | `/v1/broadcasts/{id}/cancel` | Admin |

### Contacts

`PUT/GET/DELETE /v1/users/{id}` · `POST /v1/users/{id}/devices` · `DELETE /v1/users/{id}/devices/{token}` · `GET/PUT /v1/users/{id}/preferences` · `GET /v1/users/{id}/deliveries`

### Templates (admin)

`POST /v1/templates` · `POST /v1/templates/{key}/versions` · `POST /v1/templates/{key}/publish {version}` · `GET /v1/templates/{key}` · `POST /v1/templates/{key}/preview`

### Unauthenticated (HMAC-protected)

`GET /t/o/{token}.gif` · `GET /t/c/{token}` · `GET|POST /u/{token}` · `POST /v1/receipts/push` · `POST /webhooks/msg91/{secret}` · `POST /webhooks/twilio/status` · `GET /demo`

### Ops (admin)

`GET /admin/deliveries?status=FAILED` · `POST /admin/deliveries/{id}/retry` · `POST /admin/chaos/{provider}` · `/healthz` · `/readyz` (pings PG and Redis; Redis down → **ready**, flagged as degraded) · `/metrics`

### Send example (the hotel's `booking_confirmed`)

```http
POST /v1/notifications
Authorization: Bearer nsk_hotel_…
Content-Type: application/json

{
  "idempotency_key": "0193f1c2-…",              // hotel: scheduled_notifications.id
  "kind": "booking_confirmed",                  // template key
  "channels": ["email", "whatsapp", "push"],    // optional; default = template defaults
  "to": { "user_id": "guest_42", "name": "Asha", "email": "asha@example.com", "phone": "+919812345678" },
  "data": { "reservation_id": "…", "check_in": "2027-01-24", "amount_paise": 845000 },
  "priority": "high",                           // optional
  "send_at": null,                              // optional RFC 3339
  "expires_at": null                            // optional; OTPs should set it
}
```

```http
202 Accepted
{
  "id": "0193f1c3-…",
  "deliveries": [
    { "channel": "email",    "id": "…", "status": "PENDING" },
    { "channel": "whatsapp", "id": "…", "status": "SKIPPED", "reason": "unsupported_channel" },
    { "channel": "push",     "id": "…", "status": "SKIPPED", "reason": "no_device" }
  ]
}
```

A request where every channel is `SKIPPED` is still `202`. It isn't an error, because the caller asked and the system decided.

### Error codes

| HTTP | `code` | Client should |
|---|---|---|
| 400 | `invalid_request` | Treat as permanent |
| 401/403 | `unauthorized` / `forbidden` | Treat as permanent (misconfiguration) |
| 404 | `template_not_found` | Treat as permanent |
| 422 | `template_data_invalid`, `idempotency_key_reused`, `invalid_recipient` | Treat as permanent |
| 429 | `rate_limited` (+ `Retry-After`) | Retry |
| 5xx | `internal` / `unavailable` | Retry with the **same** idempotency key |

---

## 16. Go client and hotel compatibility (`pkg/client`)

```go
c := client.New(baseURL, apiKey, client.WithHTTPClient(hc), client.WithTimeout(5*time.Second))
resp, err := c.Send(ctx, client.Notification{
    IdempotencyKey: n.IdempotencyKey,
    Kind:           string(n.Kind),
    Channels:       channels,
    To:             client.Recipient{UserID: …, Name: …, Email: …, Phone: …},
    Data:           n.Data,
})
// errors.Is(err, client.ErrPermanent) for 4xx except 429; any other error is retryable.
```

The hotel's `notify.Notifier` maps onto this field for field. Its `notify/http.go` wraps `c.Send` and translates `client.ErrPermanent` to `notify.ErrPermanent`. Add a **contract test** here (`pkg/client/contract_test.go`) that sends all ten hotel kinds against a test server and asserts they're accepted. The hotel's template keys are seeded by migration.

**Hotel follow-up** (in that repo, later): replace `ChannelWhatsApp` with `ChannelSMS` in its kinds table, or leave it and accept `SKIPPED: unsupported_channel`.

---

## 17. Config (env vars)

| Var | Default | Notes |
|---|---|---|
| `HTTP_ADDR` | `:8080` | |
| `PUBLIC_URL` | `http://localhost:8080` | Base for tracking, unsubscribe and callback URLs (the tunnel URL in demos) |
| `DATABASE_URL` / `PG_MAX_CONNS` | — / `40` | |
| `REDIS_URL` | `redis://localhost:6379/0` | |
| `WORKER_ROLES` | `all` | `fanout,push,email,sms,mover,sweeper,reconciler` |
| `POOL_{CHANNEL}_{PRIORITY}` | see §10 | Goroutines per pool |
| `CLAIM_BATCH` / `LEASE` | `50` / `60s` | |
| `RESULT_FLUSH_MS_HIGH` / `_BULK` | `0` / `100` | |
| `RETRY_BASE` / `RETRY_CAP` | `2s` / `10m` | |
| `MAX_ATTEMPTS_PUSH/EMAIL/SMS` | `5/8/4` | |
| `FANOUT_CHUNK` / `FANOUT_HIGH_WATERMARK` / `_LOW_` | `1000` / `200000` / `50000` | |
| `SWEEP_INTERVAL` / `SCHEDULE_HORIZON` | `30s` / `1h` | |
| `TRACKING_HMAC_KEY` | **required** | 32 bytes, base64 |
| `FCM_PROJECT_ID` / `FCM_CREDENTIALS_FILE` / `FCM_ENDPOINT` | — / — / `https://fcm.googleapis.com` | The sink overrides the endpoint |
| `FCM_RPS` | `500` | Per worker replica |
| `SMTP_HOST/PORT/USER/PASS/FROM` | Mailpit | |
| `SMTP_POOL_SIZE` / `SMTP_MAX_PER_CONN` / `SMTP_MSGID_DOMAIN` | `8` / `100` / `notify.local` | |
| `SMS_PRIMARY` / `SMS_SECONDARY` | `msg91` / `twilio` | `sink` is allowed for either |
| `MSG91_AUTHKEY` / `MSG91_BASE_URL` / `MSG91_WEBHOOK_SECRET` | `dummy` / sink URL / random | Always points at `cmd/sink` (no real MSG91 account) |
| `TWILIO_SID` / `TWILIO_TOKEN` / `TWILIO_FROM` / `TWILIO_BASE_URL` | | Free trial credentials, or the sink URL |
| `BREAKER_WINDOW` / `BREAKER_MIN_REQ` / `BREAKER_FAIL_RATIO` / `BREAKER_OPEN_FOR` | `30s` / `20` / `0.5` / `30s` | |
| `ADMIN_BOOTSTRAP_KEY` | | Creates the first admin client on startup if none exists |

---

## 18. Testing strategy

### Unit tests (no I/O)

- Preference resolution, as a table covering every skip reason, mandatory categories and defaults.
- Template rendering: missing variables, HTML escaping, locale fallback, `money`/`date` funcs, parse-tree variable extraction.
- SMS segment counting (GSM-7 edge characters such as `€`, `[`, `^`; Devanagari), E.164 normalisation.
- Backoff bounds (jitter is never above the cap; `Retry-After` wins).
- Error classification for each provider, using **recorded real responses** (FCM error JSON, MSG91 responses copied from its public docs, Twilio errors, SMTP reply codes).
- HMAC tokens: tamper and truncation are rejected. Click rewrite: `mailto:`, anchors and the unsubscribe link are untouched; relative URLs are left alone.
- Status rank: no regressions, and `opened` before `delivered`.
- Breaker state transitions with a fake clock.

### Integration (testcontainers: Postgres 17 + Redis 7)

- Claim idempotency: two workers claim the same IDs concurrently, and each delivery is claimed exactly once (run with `-race`).
- Lease expiry: a worker claims and then "dies" (never writes a result); after the lease the sweeper → retry → sent once.
- Mover: due items move once, even with two movers racing.
- XAUTOCLAIM: a consumer reads and never acks; another consumer reclaims after the idle timeout.
- **Redis wipe:** enqueue 10k deliveries → `FLUSHALL` → the sweeper restores everything → all are `SENT`, and the sink reports zero lost.
- Broadcast crash-resume: kill the chunk worker after the commit and before the XADD; the final delivery count is exact and there are no duplicate rows.
- Cancel mid-broadcast: no delivery reaches `SENT` after cancel, except ones that were in `SENDING`.
- Unsubscribe mid-broadcast: after the preference change, that user's later deliveries are `SKIPPED: opted_out`.
- Idempotent replay: the same key and body gives the identical response; the same key with a different body gives `422`.
- Receipt race: a DLR before `provider_msg_id` lands in `pending_receipts`, and the reconciler matches it.

### Provider contract tests (`httptest` servers)

FCM, MSG91 and Twilio fakes return scripted sequences (`503, 503, 200`; `404 UNREGISTERED`; `429` with `Retry-After`). SMTP runs against Mailpit in testcontainers, covering pooling, a `421` mid-session and reconnect.

### End to end (`make e2e`)

Compose with sink providers. Send all ten hotel kinds through `pkg/client` and assert the final statuses and the event timelines.

### Load (`cmd/loadgen`)

Covered in §19.

---

## 19. Docker, demos, benchmark and metrics

### `deploy/docker-compose.yml`

`postgres:17`, `redis:7.4` (AOF on), `mailpit`, `api` ×2, `worker` ×2, `sink`, `prometheus`, and `grafana` (stretch). The `bench` profile swaps every provider endpoint to `sink`.

### Demos (`make` targets; each is a script in `scripts/`)

| Target | What it shows |
|---|---|
| `make demo` | Seeds you as a user. Open `/demo` on your phone to register push. One `curl` → phone push + SMS (Twilio trial, or the sink) + email (Mailpit, or Gmail). `GET /v1/notifications/{id}` shows the timeline filling in: `sent → delivered → opened → clicked`. |
| `make demo-failover` | Chaos sets MSG91 `error_rate=1` → send 30 SMS → the logs show `failover` events, the provider column says `twilio`, and the breaker metric goes `open`. Chaos off → after 30s the breaker goes half-open and traffic returns to MSG91. |
| `make demo-broadcast` | `cmd/seed` loads 1M users. `POST /v1/broadcasts` returns in about 30 ms. The progress bar drains, and `loadgen` fires OTPs throughout and prints their p50/p99 **during** the broadcast versus at idle. |
| `make demo-redis-loss` | Mid-broadcast: `docker compose kill redis` → start it with an empty dataset → the sweeper logs repairs → completion. `scripts/invariants.sql` and the sink report: **1,000,000 users accounted for, 0 lost, N duplicates** (N is expected to be small and nonzero; explain why). |
| `make demo-unsubscribe` | Start a broadcast → click unsubscribe in Mailpit → that user's remaining deliveries are skipped. |

### `scripts/invariants.sql`

- Every audience user has exactly one delivery row for each resolved channel.
- No delivery is non-terminal after completion.
- No `CLICKED` without `sent_at`.
- No `SENT` rows for opted-out users after the preference change timestamp.

The sink cross-check compares sink receipt counts per delivery ID with `SENT` rows: missing = 0 is required, and duplicates are reported.

### Benchmark matrix (numbers for the README and blog; measure, don't promise)

| Measurement | Starting target on a laptop |
|---|---|
| `POST /v1/notifications` throughput, p99 | ≥ 3k rps, p99 < 20 ms |
| `POST /v1/broadcasts` latency for 1M | < 50 ms |
| Fan-out insert rate (delivery rows/s) | ≥ 50k/s |
| End-to-end drain with sink at 50 ms provider latency | ≥ 5k deliveries/s |
| OTP p99, idle vs. during a 1M broadcast | Within 2× of idle |
| Same with **priority isolation off** (`POOL_*_HIGH=0`, everything on bulk) | The before/after chart for the blog |
| Effect of `CLAIM_BATCH` 1 / 10 / 50 / 200 and of the flush interval | Tuning chart |

### Metrics (Prometheus)

- `notif_api_requests_total{route,code}`
- `notif_api_duration_seconds{route}`
- `notif_deliveries_total{channel,provider,result}`
- `notif_send_duration_seconds{channel,provider}`
- `notif_end_to_end_seconds{channel,priority}` (`created_at` → `sent_at`)
- `notif_queue_depth{stream}`
- `notif_queue_pending{stream}`
- `notif_delayed_size`
- `notif_retries_total{channel,reason}`
- `notif_breaker_state{provider}`
- `notif_failovers_total{from,to}`
- `notif_fanout_rows_total`
- `notif_sweeper_repairs_total{kind}`
- `notif_tokens_invalidated_total`
- `notif_sms_segments_total{provider}`

The Month 8 monitoring platform scrapes these.

### Logging and shutdown

**Logging:** slog JSON with `notification_id`, `delivery_id`, `channel`, `provider` and `attempt` on every worker line. Addresses are logged **masked** (`a***@example.com`, `+9198******78`).

**Shutdown:** `SIGTERM` → stop reading streams → finish in-flight sends (25s deadline) → flush the result writer → exit. Unflushed or unacked work is recovered by the lease and the sweeper.

---

## 20. Fourteen-day schedule

| Day | Build | Done when |
|---|---|---|
| **0** | §1 free accounts (about 30 min) | Keys exist in `.env` |
| **1** | `internal/domain` + the consumer-side interfaces from §24 (write them before any implementation), scaffold, config, slog, compose (pg, redis, mailpit), migrations + seed data, API keys + auth middleware, users/devices/preferences CRUD, error mapping | `curl` creates a user and preferences in compose |
| **2** | Templates: store, versions, publish, render (text/html), funcs, locale fallback, variable extraction, preview endpoint, hotel's 10 templates seeded | `preview` renders `booking_confirmed` for all 3 channels; unit tests pass |
| **3** | Send path: idempotency, recipient upsert, `prefs.Resolve`, deliveries, per-channel response; `queue/streams.go`; `GET /v1/notifications/{id}` | `POST` → rows in PG + IDs in Redis; replay and `422` cases tested |
| **4** | Worker framework: loop, batch claim, result writer, classification, backoff, delayed zset + Lua mover, XAUTOCLAIM, **sweeper**; `cmd/sink` (HTTP fakes + SMTP) | Send → sink receives; kill a worker mid-batch → still delivered; **Redis-wipe integration test passes** |
| **5** | Email: SMTP pool, MIME, open pixel, click rewrite, unsubscribe (RFC 8058), tracking handlers, event writes | Email in Mailpit; opening and clicking moves the status to `CLICKED` |
| **6** | Push: FCM v1 client, OAuth, error mapping, token invalidation, multi-device, `/demo` web client + service worker, push receipts | **`curl` → your phone buzzes**; a dead token gets disabled |
| **7** | SMS: MSG91 + Twilio clients, failover, breaker, chaos decorator, segments, E.164, DLR/status webhooks, `pending_receipts` + reconciler | `demo-failover` works against the sink; a real SMS reaches your phone via the Twilio trial (if it delivers to India) |
| **8** | Scheduled sends (`send_at`, horizon promotion), `expires_at`, receipt rank guard everywhere, metrics across all components, `/readyz` degraded mode | An OTP with `expires_at` in the past → `EXPIRED`; `send_at` +2h fires on time |
| **9** | Fan-out: broadcasts API, planner, chunks, chunk worker with `unnest` insert, backpressure, cancel, progress | A 10k-user broadcast completes; cancel mid-way works |
| **10** | `cmd/seed` (1M via COPY), high/bulk pool isolation, `cmd/loadgen`, first 1M run, tune batch sizes/pools/PG pool | **1M broadcast completes with invariants green** |
| **11** | Chaos: `demo-redis-loss`, worker kill, sweeper advisory lock, unsubscribe mid-broadcast; finish the integration suite; `-race` everywhere | **All `make demo-*` targets work** |
| **12** | `pkg/client` + contract test with the hotel's 10 kinds; real-provider pass (FCM to your phone, Gmail SMTP, Twilio trial); Grafana (stretch) | E2E green; real demo recorded |
| **13** | Benchmark matrix (including isolation off/on), README (architecture diagram, run guide, demo GIFs, honest guarantees section) | Numbers in the README |
| **14** | Blog post, repo public; buffer | Published |

**Day 4 is the riskiest day.** If it slips, take time from Day 8. The sweeper and the claim are the core; everything after Day 4 is a channel or a feature.

### Cut list if you fall behind (cut from the top)

1. Grafana dashboard (Prometheus alone is fine)
2. Quiet hours and frequency caps (already extras)
3. Attribute-based broadcast segments: keep `all` and `user_ids`
4. Locales beyond `en`
5. Push `opened` receipts: keep `delivered` and `clicked`
6. Real Twilio and Gmail: everything runs on the sink and Mailpit
7. Template preview warnings: keep basic preview

**Never cut:** Postgres-as-truth + sweeper, the idempotent claim, retry with backoff, priority isolation, the 1M broadcast with invariants, `demo-redis-loss`, `demo-failover`.

---

## 21. Blog post outline

Title idea: **"I built a notification system that survives losing its queue."**

1. The problem: one API, three channels, a million users, and the OTP that must not wait.
2. Architecture diagram (§3). Why Postgres is the source of truth and Redis is just the index of due work.
3. The claim query and the lease: at-least-once, and **why exactly-once to FCM or SMTP is impossible**. Show the measured duplicate count from the Redis-loss demo.
4. Fan-out at 1M: chunking by `seq`, `unnest … ON CONFLICT`, backpressure, rendering at send time, and why not FCM topics.
5. Priority isolation: the OTP p99 chart with isolation on versus off.
6. Failover: the breaker state graph during the MSG91 chaos demo.
7. Receipts are messy: the DLR race, monotonic ranks, Apple MPP opens, link scanners.
8. What I'd do at real scale: partitioned `deliveries`, Kafka or your Month 6 queue instead of Streams, per-tenant quotas, ClickHouse for events (Weeks 3–4).
9. Benchmark table and links.

---

## 22. Edge cases checklist

- [ ] Client retries with the same key during the first request (concurrent duplicate): the unique constraint means one wins and the other replays the stored response.
- [ ] Same key, different body → `422`.
- [ ] Redis down at accept time → `202` with `queue: deferred`; the sweeper enqueues later.
- [ ] Redis wiped mid-broadcast → nothing lost (demo).
- [ ] Worker crash after the provider accepted but before the flush → a duplicate is sent; it's counted and documented.
- [ ] Provider timeout after the request was sent (ambiguous) → retried; a possible duplicate is documented.
- [ ] A GC pause longer than the lease → two senders are possible; the result writer's `WHERE status='SENDING'` makes only one write win, and the duplicate send is documented.
- [ ] A user unsubscribes mid-broadcast → the remaining deliveries are skipped (send-time re-check).
- [ ] A user is deleted mid-broadcast → claim join misses → `SKIPPED: no_address`.
- [ ] A template is edited mid-broadcast → no effect (pinned version).
- [ ] An OTP past `expires_at` → `EXPIRED` and never sent.
- [ ] `send_at` in the past → treated as now. `send_at` more than 30 days out → `400`.
- [ ] A push user with 0 devices → `SKIPPED: no_device`. 3 devices, 1 dead → `SENT` and the dead token is disabled. All dead → `FAILED`.
- [ ] The same FCM token registered by a different user → it moves to the new user (unique token).
- [ ] An invalid phone → SMS `SKIPPED: invalid_address`; the other channels still go.
- [ ] Hindi SMS → UCS-2 segment count, and the preview warns.
- [ ] Both SMS providers down → retries with backoff, and the breaker probes recover.
- [ ] A DLR arrives before `provider_msg_id` is persisted → `pending_receipts` → reconciled.
- [ ] Duplicate or out-of-order webhooks → rank guard, events still appended.
- [ ] A tampered click URL → `400`, no redirect (no open redirect).
- [ ] An unsubscribe link for a mandatory category → not present. A forged token → rejected.
- [ ] A broadcast is cancelled while chunks are still planning → the planner stops and chunk workers no-op.
- [ ] A fan-out chunk is re-processed after a crash → `ON CONFLICT DO NOTHING`, exact counts.
- [ ] Backpressure: Redis memory stays flat during a 1M broadcast.
- [ ] `whatsapp` requested → `SKIPPED: unsupported_channel`, and the request still returns `202`.
- [ ] The sweeper runs on two replicas → the advisory lock means only one runs at a time.
- [ ] `SIGTERM` mid-batch → graceful drain, and the rest is recovered by the lease.
- [ ] PII: addresses are masked in logs, and `DELETE /v1/users/{id}` removes contact data.

---

## 23. Deliverables and handoff

### Deliverables

- [ ] Public GitHub repo: README with an architecture diagram, a run guide, demo GIFs, an **honest guarantees section** (at-least-once, the measured duplicate window), and benchmark tables
- [ ] `docker compose up` brings everything up; `make demo`, `demo-failover`, `demo-broadcast`, `demo-redis-loss` and `demo-unsubscribe` all work
- [ ] `pkg/client` published as a Go module (`pkg.go.dev`)
- [ ] CI: `go vet`, `staticcheck`, unit + integration (testcontainers) + `-race`
- [ ] Blog post (§21) and a demo video: phone push + SMS + email from one call, then the 1M broadcast surviving a Redis kill

### Handoff to the Distributed Email Service (Weeks 3–4)

The docx describes that chapter as "Email + WhatsApp unified API". **Without WhatsApp, it becomes Email + SMS (+ push) behind the same API.** These seams are already in place:

| Seam here | What Weeks 3–4 adds |
|---|---|
| `Message-ID: <delivery_id@…>` and `provider_msg_id` | DSN bounce parsing → match → `suppressions(reason='bounced')` |
| `suppressions` table, checked in `prefs.Resolve` | Feedback-loop complaints, automatic suppression |
| `delivery_events` | Ship to ClickHouse for analytics; outbound customer **webhooks** for every event |
| `channel/email` pool and `provider.Sender` | Own SMTP relay with DKIM signing, SPF/DMARC guide, per-domain throttling |
| `template_versions` (HTML email + SMS with provider params) | The "HTML email and WhatsApp templates" docx item becomes HTML email + SMS templates |
| `provider/ratelimit.go` | Reputation-aware bulk rate limiting (warm-up schedules) |

### Later (once those systems exist)

- [ ] Hotel repo: add `notify/http.go` using `pkg/client`, set `NOTIFIER=http`, and swap `ChannelWhatsApp` for `ChannelSMS`
- [ ] Booking system (Month 9): reminders through `pkg/client` with `send_at`
- [ ] Month 6 message queue: an optional `queue` backend behind the same interface as Redis Streams
- [ ] Month 8 monitoring: scrape `/metrics`, add alerts on breaker open, delayed-queue growth and sweeper repairs
- [ ] Optional: WhatsApp as a new `channel/whatsapp` package, if that decision is ever reversed

---

## 24. Low-level design

This section is the code-level design. Write `internal/domain` and the interfaces in §24.3 on Day 1, before any implementation. Every later day then fills in one side of an interface that already exists.

### 24.1 Package layering and dependency rules

```
 cmd/api  cmd/worker  cmd/sink  cmd/seed  cmd/loadgen      wiring only: config → construct → run. No logic.
    │          │
    ▼          ▼
 httpapi   worker   fanout   receipts   tracking            drivers: turn HTTP / stream entries into service calls
    │        │        │         │          │
    └──► dispatch ◄───┘         │          │                application services
             │  prefs  template ◄──────────┘
             ▼
   consumer-side interfaces  (each service declares the narrow interface it needs)
             ▲
   store/postgres   queue   provider + channel/*   platform  infra: implement those interfaces
             │
             ▼
          domain                                            pure types, statuses, transitions, errors
```

Rules (check them in review):

1. `domain` imports only the standard library and `uuid`. It does no I/O and has no `context`.
2. Infra packages (`store/postgres`, `queue`, `channel/*`) never import a service package.
3. **Interfaces live where they are consumed.** `worker` declares `deliveryStore` with the two methods it calls. One `*postgres.Store` satisfies every service's interface. Don't create a shared `interfaces` package.
4. No package-level state. The metrics registry, clock and ID generator are injected. `cmd/*` is the only place that knows concrete types.
5. Every call that can block takes a `context.Context` as its first argument. Every goroutine is owned by an `errgroup` that is cancelled on shutdown.
6. JSON DTOs live in `httpapi` and `pkg/client`. Domain types carry no `json` tags. That keeps the API's shape separate from the code's.

### 24.2 Domain types (`internal/domain`)

```go
type Channel string            // "push" | "email" | "sms" | "whatsapp" (accepted, always skipped)
type Priority string           // "high" | "bulk"
type Status string             // delivery status, §4
type NotificationStatus string // ACCEPTED | PLANNING | FANNING_OUT | DISPATCHED | COMPLETED | CANCELLING | CANCELLED
type SkipReason string         // opted_out | no_address | no_device | suppressed | unsupported_channel |
                               // no_template | invalid_address | frequency_cap
type EventType string          // §6 delivery_events.type

func (s Status) Rank() int      // mirrors SQL delivery_rank(); a unit test asserts the two agree
func (s Status) Terminal() bool // FAILED, SKIPPED, EXPIRED, CANCELLED (and SENT+ once retries end)
func (s Status) Active() bool   // SCHEDULED, PENDING, SENDING, RETRY

type User struct {
    ID, Name, Email, PhoneE164, Locale, Timezone string
    Attrs map[string]string
}

type Device struct {
    ID       uuid.UUID
    UserID   string
    Platform string // android | ios | web
    Token    string
}

type Notification struct {
    ID, ClientID      uuid.UUID
    Type              string // transactional | broadcast
    IdempotencyKey    string
    RequestHash       [32]byte
    TemplateKey       string
    TemplateVersion   int
    Category          string
    Priority          Priority
    Channels          []Channel // nil = template defaults
    Data              map[string]any
    Audience          *Audience // broadcast only
    Status            NotificationStatus
    SendAt, ExpiresAt *time.Time
    CreatedAt         time.Time
}

type Audience struct {
    All     bool
    Attrs   map[string]string
    UserIDs []string
}

type Delivery struct {
    ID, NotificationID         uuid.UUID
    UserID                     string
    Channel                    Channel
    Priority                   Priority
    Status                     Status
    SkipReason                 SkipReason
    Address                    string // email / E.164 snapshot; empty for push
    Attempts, MaxAttempts      int
    NextAttemptAt, LockedUntil *time.Time
}

// ClaimedDelivery is everything a worker needs, loaded by the claim (§24.10).
type ClaimedDelivery struct {
    Delivery
    TemplateKey     string
    TemplateVersion int
    Category        string
    Data            map[string]any
    ExpiresAt       *time.Time
    User            *User    // nil if the user was deleted after planning
    Allowed         bool     // current preference (or mandatory category), evaluated at claim time
    Suppressed      bool     // address is in suppressions now
    Devices         []Device // push only: active devices now
}

// Outcome is what processing one delivery produced; the result writer persists it.
type Outcome struct {
    DeliveryID    uuid.UUID
    StreamID      string // Redis entry to ack after the outcome is durable
    Next          Status // SENT | RETRY | FAILED | SKIPPED | EXPIRED
    SkipReason    SkipReason
    Provider      string
    ProviderMsgID string
    NextAttemptAt time.Time // RETRY only
    LastError     string
    Events        []Event
    DisableTokens []string // push tokens the provider reported dead
}

type Event struct {
    DeliveryID uuid.UUID
    Type       EventType
    Provider   string
    Meta       map[string]any
    At         time.Time
}
```

**Errors.** `httpapi/errors.go` maps these, and nothing else is exposed:

```go
var (
    ErrNotFound             = errors.New("not found")
    ErrTemplateNotFound     = errors.New("template not found")
    ErrIdempotencyKeyReused = errors.New("idempotency key reused with a different body")
    ErrForbidden            = errors.New("forbidden")
)

type ValidationError struct{ Field, Msg string }       // → 400 invalid_request
type TemplateDataError struct{ Missing []string }      // → 422 template_data_invalid
type InvalidRecipientError struct{ Field, Msg string } // → 422 invalid_recipient (only when user_id is missing)
```

Unknown errors map to `500 internal`. Pool exhaustion and Postgres down map to `503 unavailable`. Both are retryable for the client.

### 24.3 Consumer-side interfaces

```go
// internal/dispatch
type dispatchStore interface {
    WithTx(ctx context.Context, fn func(tx DispatchTx) error) error
}
type DispatchTx interface {
    // inserted=false → existing holds the row that owns the key (for the replay / 422 decision)
    InsertNotification(ctx context.Context, n *domain.Notification) (inserted bool, existing *domain.Notification, err error)
    UpsertUser(ctx context.Context, u domain.User) (domain.User, error)
    RecipientState(ctx context.Context, userID, category string) (prefs.State, error) // overrides, defaults, devices, suppressions
    InsertDeliveries(ctx context.Context, ds []domain.Delivery) error
    SaveResponse(ctx context.Context, notificationID uuid.UUID, body []byte) error
}
type enqueuer interface {
    Enqueue(ctx context.Context, items []queue.Item) error
    Delay(ctx context.Context, items []queue.DelayedItem) error
}
type templateCatalog interface {
    Active(ctx context.Context, key string) (template.Meta, error) // category, default channels, version, per-channel required vars
}

// internal/worker
type deliveryStore interface {
    ClaimBatch(ctx context.Context, ids []uuid.UUID, lease time.Duration) ([]domain.ClaimedDelivery, error)
    ApplyOutcomes(ctx context.Context, outs []domain.Outcome) error // one tx: statuses + events + token disables
}
type sweepStore interface {
    TryAdvisoryLock(ctx context.Context, key int64) (unlock func(), ok bool, err error)
    StalePending(ctx context.Context, before time.Time, limit int) ([]queue.Item, error)
    ExpireLeases(ctx context.Context, now time.Time, limit int) (int, error) // SENDING → RETRY(now)
    OverdueRetries(ctx context.Context, before time.Time, limit int) ([]queue.Item, error)
    PromoteScheduled(ctx context.Context, horizon time.Time, limit int) ([]queue.DelayedItem, error)
    MarkEnqueued(ctx context.Context, ids []uuid.UUID, at time.Time) error
}

// internal/fanout
type broadcastStore interface {
    ClaimAccepted(ctx context.Context) (*domain.Notification, error) // FOR UPDATE SKIP LOCKED, → PLANNING; nil if none
    NextBoundary(ctx context.Context, a domain.Audience, afterSeq int64, size int) (endSeq int64, ok bool, err error)
    InsertChunks(ctx context.Context, id uuid.UUID, cs []Chunk) error
    SetStatus(ctx context.Context, id uuid.UUID, from, to domain.NotificationStatus) (bool, error)
    ChunkRecipients(ctx context.Context, n *domain.Notification, c Chunk) ([]prefs.Recipient, error)
    CommitChunk(ctx context.Context, id uuid.UUID, chunkNo int, ds []domain.Delivery) (pending []queue.Item, err error)
    CancelPending(ctx context.Context, id uuid.UUID) (int64, error)
}

// internal/receipts
type receiptStore interface {
    AdvanceByID(ctx context.Context, id uuid.UUID, to domain.Status, ev domain.Event) (moved bool, err error)
    AdvanceByProviderMsg(ctx context.Context, provider, msgID string, to domain.Status, ev domain.Event) (found bool, err error)
    SavePendingReceipt(ctx context.Context, r PendingReceipt) error
    PendingReceipts(ctx context.Context, limit int) ([]PendingReceipt, error)
    ResolvePendingReceipt(ctx context.Context, id int64, matched bool) error // matched → delete; else attempts++
}

// internal/template
type templateStore interface {
    Version(ctx context.Context, key string, version int, ch domain.Channel, locale string) (template.Source, error)
}
```

Not listed: users, devices, preferences and template CRUD. They are thin `httpapi → store` calls with no service layer.

### 24.4 Queue package (`internal/queue`)

```go
type Item struct {
    Stream     string // StreamFor(ch, prio)
    DeliveryID uuid.UUID
}
type DelayedItem struct {
    Item
    Due time.Time
}
type Msg struct {
    StreamID   string
    DeliveryID uuid.UUID
}

func StreamFor(ch domain.Channel, p domain.Priority) string // "q:sms:high"

type Queue struct {
    rdb   *redis.Client
    mover *redis.Script // §7 Lua, loaded once, run with EVALSHA
}

func (q *Queue) EnsureGroups(ctx context.Context) error                // XGROUP CREATE … $ MKSTREAM; ignore BUSYGROUP
func (q *Queue) Enqueue(ctx context.Context, items []Item) error      // pipelined XADD, chunks of 500
func (q *Queue) Delay(ctx context.Context, items []DelayedItem) error // ZADD q:delayed
func (q *Queue) Read(ctx context.Context, stream, consumer string, n int, block time.Duration) ([]Msg, error)
func (q *Queue) AckDel(ctx context.Context, stream string, streamIDs []string) error // XACK + XDEL, one pipeline
func (q *Queue) Reclaim(ctx context.Context, stream, consumer string, minIdle time.Duration, n int) ([]Msg, error)
func (q *Queue) MoveDue(ctx context.Context, now time.Time, batch int) (int, error)
func (q *Queue) Depth(ctx context.Context, stream string) (int64, error) // XLEN
```

The consumer name is `{hostname}-{pid}-{pool}`. It is stable for the life of the process, so `XAUTOCLAIM` can tell when a dead process's entries are idle.

### 24.5 Provider layer (`internal/provider`, `internal/channel/*`)

**Error model.** This is the only thing `worker/retry.go` looks at:

```go
type Kind uint8

const (
    KindRetryable Kind = iota
    KindPermanent
    KindInvalidAddress
)

type Error struct {
    Kind       Kind
    Code       string        // provider code: "UNREGISTERED", "smtp_550", "msg91_418" …
    RetryAfter time.Duration // 0 = use backoff
    Err        error
}

func (e *Error) Error() string
func (e *Error) Unwrap() error

// Classify: *Error → its Kind; context.DeadlineExceeded / net errors → Retryable (ambiguous, §22);
// ErrOpen (breaker) → Retryable with RetryAfter = remaining open time; anything else → Retryable.
func Classify(err error) (Kind, time.Duration)
```

**Composition** (in `cmd/worker`, via the `channels.Build` helper):

```go
type Middleware func(Sender) Sender

// Chain(c, a, b, d) == d(b(a(c))): the first middleware listed is innermost.
func Chain(s Sender, mws ...Middleware) Sender

msg91 := provider.Chain(sms.NewMSG91(cfg.MSG91, hc),
    provider.RateLimit(cfg.MSG91.RPS),
    provider.Chaos(chaosCfg, "msg91"),
    provider.Breaker(cfg.Breaker, "msg91", clock, m))
twilio := provider.Chain(sms.NewTwilio(cfg.Twilio, hc) /* , same three */)
smsSender := sms.NewFailover(msg91, twilio, m)

pushSender := provider.Chain(push.NewFCM(cfg.FCM, hc, tokenSource),
    provider.RateLimit(cfg.FCM.RPS),
    provider.Chaos(chaosCfg, "fcm"),
    provider.Breaker(cfg.Breaker, "fcm", clock, m))

emailSender := provider.Chain(email.NewSMTPPool(cfg.SMTP),
    provider.Chaos(chaosCfg, "smtp"),
    provider.Breaker(cfg.Breaker, "smtp", clock, m))
```

**Rate limit:** a `rate.Limiter` per provider per process, at `RPS / worker replicas`. `Wait(ctx)` blocks the sending goroutine. That is the intended backpressure, because the pool's in-flight semaphore (§24.6) stops reading.

**Chaos:** reads the `chaos:{provider}` hash (`error_rate`, `latency_ms`) and caches it in-process for 1s. It injects `&Error{Kind: KindRetryable, Code: "chaos"}`.

**Breaker:**

```go
type breaker struct {
    mu            sync.Mutex
    state         State      // Closed | Open | HalfOpen
    buckets       [30]bucket // 1s buckets {ok, fail}, ring-indexed by unix second
    consecutive   int
    openedAt      time.Time
    probeInFlight bool
    clock         clock.Clock
}
// Send: allow() → if !ok return ErrOpen (no network call) → next.Send → record(Classify(err))
```

- **Only `KindRetryable` counts as a failure.** A permanent error means the provider is healthy and the request was bad. Counting it would let a batch of invalid numbers open the breaker.
- Breaker state is **per process**, so two worker replicas trip independently. That is acceptable, and documented. The metric is labelled with the instance.

**Failover:**

```go
func (f *Failover) Send(ctx context.Context, m Message) (Result, error) {
    res, err := f.primary.Send(ctx, m)
    if err == nil {
        return res, nil
    }
    if k, _ := provider.Classify(err); k != provider.KindRetryable {
        return res, err // an invalid number is invalid everywhere
    }
    res2, err2 := f.secondary.Send(ctx, m)
    if err2 == nil {
        res2.FailoverFrom = f.primary.Name() // → "failover" event + metric
        return res2, nil
    }
    return res2, errors.Join(err, err2) // both down → Retryable → backoff
}
```

An open breaker returns `ErrOpen` straight away, so failover costs nothing while the primary is down.

**Message builders** turn a `ClaimedDelivery` plus a `Rendered` into a `provider.Message`:

```go
type Builder interface {
    Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error)
}
```

- **email:** injects the pixel, rewrites links and adds the List-Unsubscribe headers. Needs `tracking.Signer` and `PUBLIC_URL`.
- **push:** adds `data{delivery_id, rt}`, a tracked link and a TTL from `expires_at`.
- **sms:** takes E.164 from the snapshot and passes `ProviderParams` through.

**Template renderer** (`internal/template`):

```go
type Key struct {
    Template string
    Version  int
    Channel  domain.Channel
    Locale   string
}
type Vars struct {
    Data map[string]any
    User UserVars // name, locale, timezone
    Meta MetaVars // delivery_id, unsubscribe_url
}
type Rendered struct {
    Subject, Text, HTML, Title, Body, Link string
    ProviderParams map[string]map[string]string
    Segments       int // SMS only
}

func (r *Renderer) Render(ctx context.Context, k Key, v Vars) (Rendered, error) // locale fallback, sync.Map cache of compiled sources
```

### 24.6 Worker pool concurrency model (`internal/worker`)

There is one `Pool` per (channel, priority):

```
           ┌──────────────── Pool{channel: sms, priority: high, size: N} ────────────────┐
 Redis ──► │ reader (1 goroutine)                                                       │
           │   sem.Acquire(CLAIM_BATCH)              in-flight ≤ 2 × CLAIM_BATCH          │
           │   Read(n=CLAIM_BATCH, block=2s) ─► ClaimBatch (1 round trip)               │
           │      claimed   ─► jobs   (chan, cap CLAIM_BATCH)                           │
           │      unclaimed ─► acks   (already handled → ack, release sem)              │
           │ reclaimer (1 goroutine, 15s): Reclaim(minIdle 60s) ─► same claim path      │
           │                                                                            │
           │ senders (N goroutines): Processor.Process(job) ─► outcomes (chan)          │
           │                                                                            │
           │ writer (1 goroutine): buffer outcomes; flush when len ≥ 500 or timer fires │
           │   ApplyOutcomes (1 tx) ─► Delay(RETRY items) ─► AckDel(streamIDs) ─► sem.Release
           │   flush error → keep buffer, retry with backoff; rows stay SENDING and the │
           │   lease + sweeper are the backstop                                         │
           └────────────────────────────────────────────────────────────────────────────┘
```

- **Ack after the outcome is durable**, never before. The ordering is PG → ZADD → XACK. A crash at any point leaves the system in a state the sweeper (§10) repairs.
- `sem` is a `golang.org/x/sync/semaphore.Weighted`. When providers are slow, the reader stops reading, so Redis keeps the backlog. Memory and the claimed-but-unsent window stay bounded.
- High-priority pools set `RESULT_FLUSH_MS=0`: the writer flushes after every outcome.

**Processor** (the only place with per-delivery decisions; table-tested with a fake clock and a fake sender):

```go
func (p *Processor) Process(ctx context.Context, d domain.ClaimedDelivery) domain.Outcome {
    now := p.clock.Now()
    switch {
    case d.ExpiresAt != nil && now.After(*d.ExpiresAt):
        return expired(d, now)
    case d.User == nil:
        return skipped(d, domain.SkipNoAddress, now)
    case !d.Allowed:
        return skipped(d, domain.SkipOptedOut, now)
    case d.Suppressed:
        return skipped(d, domain.SkipSuppressed, now)
    case d.Channel == domain.ChannelPush && len(d.Devices) == 0:
        return skipped(d, domain.SkipNoDevice, now)
    }
    r, err := p.renderer.Render(ctx, keyFor(d), varsFor(d, p.meta))
    if err != nil {
        return failed(d, "render: "+err.Error(), now) // permanent
    }
    msg, err := p.builders[d.Channel].Build(d, r)
    if err != nil {
        return failed(d, err.Error(), now)
    }
    // SIGTERM must not abort an HTTP call already on the wire: detach from the shutdown ctx.
    sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.sendTimeout)
    defer cancel()
    res, err := p.sender.Send(sendCtx, msg)
    p.metrics.ObserveSend(d.Channel, res.Provider, err, p.clock.Since(now))
    return p.policy.Decide(d, res, err, p.clock.Now())
}
```

**Retry policy** (`retry.go`, pure):

```go
type Policy struct {
    Base, Cap time.Duration
    Rand      func() float64
}

// Decide: nil → SENT (+ DisableTokens from res.Devices, + failover event if res.FailoverFrom != "")
//         Permanent / InvalidAddress → FAILED
//         Retryable && d.Attempts < d.MaxAttempts → RETRY at now + max(retryAfter, backoff(d.Attempts))
//         otherwise → FAILED "max_attempts"
// d.Attempts was already incremented by the claim.
func (p Policy) Decide(d domain.ClaimedDelivery, res provider.Result, err error, now time.Time) domain.Outcome

func (p Policy) backoff(attempt int) time.Duration // full jitter: Rand() * min(Cap, Base << attempt), overflow-safe
```

**Shutdown order** (one `errgroup` per pool):

1. The context is cancelled.
2. The reader and reclaimer return.
3. `close(jobs)`.
4. Senders drain `jobs` and finish in-flight sends (detached context, `sendTimeout`).
5. `close(outcomes)`.
6. The writer does a final flush and acks.
7. The pool returns. `cmd/worker` waits for all pools with a 25s ceiling, then exits.

### 24.7 Other background loops

| Loop | Package | Cadence | Concurrency guard | Body |
|---|---|---|---|---|
| Mover | `queue` | 250ms | Lua atomicity | `MoveDue(now, 500)`; repeat immediately while it returns 500 |
| Sweeper | `worker` | 30s | `pg_try_advisory_lock(hash('sweeper'))` | The four repair rules of §10, each in keyset pages of 5,000 |
| Planner | `fanout` | 1s poll | `FOR UPDATE SKIP LOCKED` on the notification | §9 planner |
| Chunk worker | `fanout` | stream `q:fanout` | Chunk `PENDING → DONE` in the commit tx | §9 chunk worker, back-pressured |
| Completion check | `fanout` | 10s | Conditional `SetStatus(DISPATCHED → COMPLETED)` | `NOT EXISTS` active deliveries |
| Reconciler | `receipts` | 10s | `FOR UPDATE SKIP LOCKED` on `pending_receipts` | Retry the match; drop after 10 min |
| Retention | `worker` | nightly | Advisory lock | §6 retention deletes, in batches of 10k |
| Broadcast cancel | `fanout` | on request | Conditional status update | `CancelPending` in batches of 10k until 0 rows |

Every loop is `func(ctx) error` built on one helper, `platform.Every(ctx, interval, fn)`. The helper logs errors, increments `notif_loop_errors_total{loop}` and never panics the process.

### 24.8 Sequence diagrams

**A. Transactional send** (§8)

```
Client            API (dispatch)                         Postgres                    Redis
  │ POST /v1/notifications │                                │                          │
  │───────────────────────►│ auth (in-process cache 60s)    │                          │
  │                        │ validate; templates.Active ───►│                          │
  │                        │ BEGIN ────────────────────────►│                          │
  │                        │ InsertNotification ───────────►│ ON CONFLICT DO NOTHING   │
  │                        │   conflict? hash equal → replay 200, else 422 (ROLLBACK)  │
  │                        │ UpsertUser, RecipientState ───►│                          │
  │                        │ prefs.Resolve (pure)           │                          │
  │                        │ InsertDeliveries, SaveResponse►│                          │
  │                        │ COMMIT ───────────────────────►│                          │
  │                        │ Enqueue / Delay ──────────────────────────────────────────►│ XADD / ZADD
  │                        │   error? log, response.queue = "deferred" (sweeper repairs)│
  │                        │ MarkEnqueued (best effort) ───►│                          │
  │◄──────── 202 ──────────│                                │                          │
```

**B. Worker send that fails once, then succeeds** (§10)

```
Worker            Postgres                Sender chain        Writer                      Redis
  │ Read ──────────────────────────────────────────────────────────────────────────────────►│ XREADGROUP
  │ ClaimBatch ──────►│ PENDING→SENDING, attempts=1                                         │
  │ Processor ───────────────────────────►│ 503 → Retryable                                 │
  │                                        └─► Decide: RETRY @ now+jitter ─► writer          │
  │                    │◄──────────────────────────────── ApplyOutcomes: SENDING→RETRY      │
  │                                                         Delay ──────────────────────────►│ ZADD q:delayed
  │                                                         AckDel ─────────────────────────►│ XACK + XDEL
  │                      … mover moves the due item back into q:sms:high …                  │
  │ Read → ClaimBatch ►│ RETRY→SENDING, attempts=2                                          │
  │ Processor ───────────────────────────►│ 200 {msg_id}                                    │
  │                                        └─► SENT ─► writer                                │
  │                    │◄──────────────────────────────── ApplyOutcomes: SENT, provider_msg_id
  │                                                         AckDel ─────────────────────────►│
```

**C. Broadcast to 1M** (§9)

```
Admin         API                 Planner (worker)                Chunk workers ×K             PG / Redis
  │ POST /v1/broadcasts ─►│ INSERT notification (ACCEPTED) ─────────────────────────────────────►│ PG
  │◄── 202 (~30 ms) ──────│                                                                     │
                          │ ClaimAccepted → PLANNING                                            │
                          │ NextBoundary(1000) ×1000 → InsertChunks → FANNING_OUT               │
                          │ XADD q:fanout ×1000 ───────────────────────────────────────────────►│ Redis
                          │                          backpressure check (XLEN of bulk streams)  │
                          │                          ChunkRecipients(seq range) ───────────────►│ PG
                          │                          prefs.Resolve ×1000 (pure)                 │
                          │                          CommitChunk (unnest ON CONFLICT + DONE) ──►│ PG
                          │                          Enqueue bulk ─────────────────────────────►│ XADD q:*:bulk
                          │ last chunk → DISPATCHED; completion check → COMPLETED               │
```

**D. SMS during an MSG91 outage** (§11.3)

```
Processor      Failover        msg91 chain (breaker → chaos → rl → client)      twilio chain
  │ Send ───────►│ ────────────►│ breaker Closed; chaos injects an error        │
  │              │◄─ Retryable ─│ record failure (window: 11 of 20 failed)      │
  │              │ ──────────────────────────────────────────────────────────────►│ 201 SM…
  │◄── SENT (provider=twilio, FailoverFrom=msg91) ────────────────────────────────│
  │   … failure ratio ≥ 0.5 over ≥ 20 requests → breaker Open …                   │
  │ Send ───────►│ ────────────►│ Open → ErrOpen (no network call, ~µs)          │
  │              │ ──────────────────────────────────────────────────────────────►│ 201
  │   … 30s later: HalfOpen, one probe allowed; success → Closed …                │
```

**E. A DLR that beats `provider_msg_id`** (§14)

```
MSG91 (sink)          API receipts               Postgres                 Reconciler (10s)
  │ POST /webhooks/msg91 ─►│ AdvanceByProviderMsg ───►│ 0 rows (writer hasn't flushed yet)
  │                        │ SavePendingReceipt ─────►│
  │◄──────── 200 ──────────│                          │
  │                        │        … writer flushes SENT + provider_msg_id …
  │                        │                          │◄── PendingReceipts
  │                        │                          │◄── AdvanceByProviderMsg → 1 row, SENT→DELIVERED
  │                        │                          │◄── ResolvePendingReceipt(matched)
```

### 24.9 Redis key catalogue

| Key | Type | Written by | Read by | Bounded by |
|---|---|---|---|---|
| `q:{push,email,sms}:{high,bulk}` | Stream (`d`) | dispatch, fanout, mover, sweeper | Worker pools | XDEL on ack + fan-out backpressure |
| `q:fanout` | Stream (`n`, `c`) | Planner | Chunk workers | ≤ number of chunks in flight |
| `q:delayed` | ZSET | Writer (retries), dispatch/sweeper (scheduled) | Mover | 1h scheduling horizon + retry cap |
| `chaos:{provider}` | Hash (`error_rate`, `latency_ms`) | `POST /admin/chaos` | Chaos middleware (1s cache) | One per provider |

Nothing else lives in Redis. No locks (Postgres advisory locks and row claims do that), no counters and no caches. **That is why `FLUSHALL` is survivable.**

### 24.10 SQL query catalogue

| Store method | Shape | Index used |
|---|---|---|
| `InsertNotification` | `INSERT … ON CONFLICT (client_id, idempotency_key) DO NOTHING RETURNING id` | Unique `(client_id, idempotency_key)` |
| `RecipientState` | `users` + `user_preferences` + `category_defaults` + `count(devices)` + `suppressions`, one round trip | PKs, `devices_active_by_user` |
| `InsertDeliveries` | Multi-row `INSERT` (≤ 4 rows) | — |
| `ClaimBatch` | §10 claim `UPDATE … RETURNING`, then one `SELECT` joining `users`, the current preference, suppression and `json_agg(devices)` for the returned IDs | PK, `devices_active_by_user` |
| `ApplyOutcomes` | `UPDATE deliveries d SET … FROM unnest($ids, $status, $provider, …) u WHERE d.id = u.id AND d.status = 'SENDING'`, then `INSERT INTO delivery_events SELECT … FROM unnest(…)`, then `UPDATE devices SET disabled_at = now() WHERE token = ANY($tokens)`; one tx | PK, `devices.token` unique |
| `AdvanceByID` / `AdvanceByProviderMsg` | `UPDATE … WHERE <key> AND delivery_rank(status) < delivery_rank($to)` + an event insert, one tx | PK / `deliveries_provider_msg` |
| `StalePending` / `OverdueRetries` / `PromoteScheduled` / `ExpireLeases` | Keyset over `(status, next_attempt_at, id)`, `LIMIT 5000` | `deliveries_active` (partial) |
| `NextBoundary` | `SELECT seq … WHERE seq > $1 AND <filter> ORDER BY seq OFFSET $size-1 LIMIT 1` | `users.seq` unique (+ GIN `attrs`) |
| `ChunkRecipients` | `users WHERE seq BETWEEN …` `LEFT JOIN LATERAL` preference overrides + `EXISTS` devices + suppressions | `users.seq`, PKs |
| `CommitChunk` | `INSERT … SELECT FROM unnest(…) ON CONFLICT DO NOTHING RETURNING id, channel, status` + `UPDATE broadcast_chunks SET status = 'DONE'`, one tx | Unique `(notification_id, user_id, channel)` |
| `CancelPending` | `UPDATE … SET status = 'CANCELLED' WHERE id IN (SELECT id … LIMIT 10000)`, looped | `deliveries_progress` |
| Progress | `SELECT status, count(*) … WHERE notification_id = $1 GROUP BY status` | `deliveries_progress` (index-only) |

**Pool sizing:** the total of `PG_MAX_CONNS` across replicas must stay under Postgres `max_connections` (default 100). Plan for 2 API × 15 + 2 workers × 30 = 90. Worker pools share the process pool; claims and flushes are short transactions, and nothing holds a connection across a provider call.

### 24.11 HTTP layer (`internal/httpapi`)

**Middleware, outermost first:**

1. `recover`
2. `requestID` (`X-Request-ID`, or generate one)
3. `accessLog` (slog)
4. `metrics`
5. `bodyLimit(64 KB)`
6. `timeout(5s)`
7. `auth(scope)`, per route group. Tracking, unsubscribe, receipt and webhook routes skip it and verify an HMAC or signature in the handler.

**Handler shape** (every handler looks like this):

```go
func (h *Handlers) sendNotification(w http.ResponseWriter, r *http.Request) {
    var req SendRequest // DTO with json tags
    if err := decodeStrict(r, &req); err != nil { // DisallowUnknownFields
        writeError(w, r, err)
        return
    }
    cmd, err := req.toCommand() // DTO → dispatch.SendCommand, field validation
    if err != nil {
        writeError(w, r, err)
        return
    }
    res, err := h.dispatch.Send(r.Context(), clientFrom(r), cmd)
    if err != nil {
        writeError(w, r, err)
        return
    }
    if res.Replayed {
        w.Header().Set("Idempotent-Replayed", "true")
    }
    writeJSON(w, res.HTTPStatus, res.Body) // body is the stored JSON on replay: byte-identical
}
```

`writeError` is a single `switch` with `errors.As` / `errors.Is` over the domain errors in §24.2. It writes `{"code", "message", "request_id"}`.

### 24.12 Testing seams

| Seam | Production | Test double |
|---|---|---|
| `clock.Clock` (`Now`, `Since`, `NewTicker`) | Real time | Manual clock, for the breaker, backoff, expiry and the scheduler |
| `ids.Gen` | uuidv7 | Sequential, for golden-file assertions |
| `provider.Sender` | Real clients | Scripted fake (`[]result`), plus `cmd/sink` for e2e and benchmarks |
| Store | `postgres.Store` | **Real Postgres via testcontainers.** The SQL is the logic, so it isn't mocked |
| Queue | `queue.Queue` | **Real Redis via testcontainers** |
| `Rand` in `Policy` | `rand.Float64` | Fixed values, to assert the backoff bounds exactly |

Only external providers and time are faked. Everything that encodes a correctness guarantee (claims, rank guards, `ON CONFLICT`, Lua) is tested against the real engine.

### 24.13 Wiring (`cmd/worker/main.go`, abridged)

```go
func main() {
    cfg := config.MustLoad()
    ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
    defer stop()

    deps := platform.MustOpen(ctx, cfg) // pgxpool, redis, slog, metrics registry, clock, ids
    st := postgres.New(deps.PG)
    q := queue.New(deps.Redis)
    must(q.EnsureGroups(ctx))

    rnd := template.NewRenderer(st)
    senders := channels.Build(cfg, deps) // map[domain.Channel]provider.Sender (§24.5)
    builders := channels.Builders(cfg, tracking.NewSigner(cfg.TrackingKey))
    policy := worker.Policy{Base: cfg.RetryBase, Cap: cfg.RetryCap, Rand: rand.Float64}

    g, gctx := errgroup.WithContext(ctx)
    for _, role := range cfg.WorkerRoles {
        switch role {
        case "push", "email", "sms":
            for _, prio := range []domain.Priority{domain.High, domain.Bulk} {
                p := worker.NewPool(role, prio, cfg.PoolSize(role, prio), st, q, rnd,
                    senders[domain.Channel(role)], builders, policy, deps)
                g.Go(func() error { return p.Run(gctx) })
            }
        case "fanout":
            g.Go(func() error { return fanout.New(st, q, cfg, deps).Run(gctx) })
        case "mover":
            g.Go(func() error { return platform.Every(gctx, 250*time.Millisecond, q.MoveDueOnce) })
        case "sweeper":
            g.Go(func() error { return worker.NewSweeper(st, q, cfg, deps).Run(gctx) })
        case "reconciler":
            g.Go(func() error { return receipts.NewReconciler(st, deps).Run(gctx) })
        }
    }
    go deps.ServeMetrics(gctx, cfg.MetricsAddr)
    if err := g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
        slog.Error("worker exited", "err", err)
        os.Exit(1)
    }
}
```
