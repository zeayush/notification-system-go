# notification-system-go

[![CI](https://github.com/zeayush/notification-system-go/actions/workflows/ci.yml/badge.svg)](https://github.com/zeayush/notification-system-go/actions/workflows/ci.yml) ![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go) ![License](https://img.shields.io/badge/license-MITNC--1.0-blue)

Multi-channel notification service in Go: push, email and SMS behind one API, with idempotent sends, retries, SMS provider failover, delivery tracking, and broadcasts that don't delay one-time passwords. Postgres is the source of truth. Redis only holds the queue, and can be wiped mid-broadcast without losing a message.

Part of a distributed systems portfolio implementing every system from Alex Xu's *System Design Interview* (Vol. 1 & 2). This covers **Volume 1, Chapter 10 — Design a Notification System**.

---

## Features

| Feature | Detail |
|---|---|
| **Three channels** | Push (FCM HTTP v1), email (pooled SMTP), SMS (MSG91, then Twilio) |
| **Idempotent sends** | A retry with the same key gets the original response back, byte for byte, and sends nothing twice |
| **Priority isolation** | Separate `high` and `bulk` streams and worker pools per channel, so an OTP never queues behind a broadcast |
| **Broadcasts** | `202` at once whatever the audience size. Expanded in chunks of 1,000 users, with back-pressure, progress and cancel |
| **Retries** | Exponential backoff with full jitter, `Retry-After` honoured, dead letters with redrive |
| **SMS failover** | A circuit breaker per provider. If MSG91 fails, Twilio is tried within the same attempt |
| **Preferences** | Per user, category and channel, checked when a delivery is planned and again when it is claimed for sending |
| **Tracking** | Delivered, opened and clicked, from provider webhooks and HMAC-signed links. One-click unsubscribe (RFC 8058) |
| **Templates** | Versioned, per channel and locale, with required-variable checks and a preview endpoint |
| **Scheduling** | `send_at` up to 30 days ahead, and `expires_at` for messages that are useless when late |
| **Go SDK** | [`pkg/client`](pkg/client), its own module, standard library only |

---

## Architecture

```
 client ──HTTP──►  cmd/api
                   auth → idempotency → validate → preferences → plan deliveries
                      │
                      ├─ 1. one transaction ──────────► Postgres (truth)
                      │                                 notifications, deliveries, events
                      └─ 2. after commit, IDs only ──► Redis (disposable)
                                                        q:{push,email,sms}:{high,bulk}   streams
                                                        q:fanout    broadcast chunks
                                                        q:delayed   retries, near-future sends
                                                          │
                   cmd/worker                             ▼
                   ├─ fanout      chunk → users + preferences → INSERT deliveries → enqueue
                   ├─ pools       claim in Postgres → render → send → store outcome → ack
                   ├─ mover       q:delayed → streams when due       (every 250 ms, Lua)
                   ├─ sweeper     re-queues anything Redis lost      (every 30 s)
                   └─ reconciler  applies receipts that came early   (every 10 s)
                      │
                      ├──► FCM
                      ├──► SMTP relay
                      └──► MSG91 ──(breaker open or retryable error)──► Twilio

 receipts: MSG91 / Twilio webhooks, open pixel, click redirects, push receipts ──► cmd/api
```

**Send path.** The notification, its deliveries and the response body commit in one transaction, and only then do the delivery IDs go to Redis. If Redis is down the API still answers `202`, with the header `Notification-Queue: deferred`, and the sweeper queues the deliveries later.

**Worker path.** A stream entry is only a hint. The worker claims the row in Postgres with a conditional `UPDATE` that sets a 60 s lease and increments `attempts`, which doubles as a fencing token: a worker that stalls past its lease can't overwrite a newer attempt's result. Duplicate stream entries find nothing to claim and are acked.

**Broadcast path.** `POST /v1/broadcasts` inserts one row. The planner splits the audience into chunks, and chunk workers expand each one into deliveries idempotently, so a chunk can be re-run after a crash. Workers pause when the bulk streams reach 200,000 entries and resume at 50,000.

### Delivery states

```
SCHEDULED ──► PENDING ──► SENDING ──► SENT ──► DELIVERED ──► OPENED ──► CLICKED
                 ▲           │
                 │           ├─ retryable ──► RETRY ──(due)──► SENDING
                 │           └─ permanent, or out of attempts ──► FAILED
                 └── redrive ◄──────────────────────────────────────┘

Also final: SKIPPED (with a reason) · EXPIRED (past expires_at) · CANCELLED (broadcast cancelled)
```

Receipts can only move a delivery forward, so a late `DELIVERED` never overwrites `CLICKED`.

---

## Guarantees

| Guarantee | How | Limits |
|---|---|---|
| An accepted request isn't lost | Postgres commits before the `202`. The sweeper re-queues anything stuck | Only as durable as Postgres |
| A client retry doesn't send again | Unique `(client, idempotency_key)` plus a request hash | Responses are kept for 7 days. After that a replay is `409`, never a second send |
| One worker at a time per delivery | Conditional claim with a lease | A send that outlives its lease can be repeated |
| Each message reaches the provider **at least once** | Retries, lease expiry, sweeper | **Not exactly once.** If a worker dies after the provider accepts but before the result is stored, the message goes out again |
| A broadcast doesn't delay OTPs | Dedicated `high` streams and pools | Holds while the high pools have capacity |
| An SMS provider outage doesn't stop SMS | Breaker and failover | A timeout also fails over, so the user may get the SMS twice. If both providers fail, it is retried |
| Opt-outs are respected | Preferences are re-read at claim time | A message already being sent still goes out |

Mandatory categories (`security`) ignore opt-outs, but not suppressions: an address that hard-bounced is skipped even for an OTP.

---

## Tech Stack

| Layer | Choice |
|---|---|
| Language | Go 1.26 (stdlib `net/http` routing) |
| Database | PostgreSQL 17 via [pgx](https://github.com/jackc/pgx), migrations with [goose](https://github.com/pressly/goose) |
| Queue | Redis 7.4 (Streams, a sorted set, Lua) via [go-redis](https://github.com/redis/go-redis) |
| Load balancer | Caddy |
| Monitoring | Prometheus with alert rules, Grafana dashboard |
| Tests | [testcontainers-go](https://github.com/testcontainers/testcontainers-go), fuzzing, end-to-end tests through the SDK |

---

## Quick Start

You need Docker, Go, `curl` and `jq`. No provider accounts: `cmd/sink` stands in for FCM, MSG91 and Twilio, and Mailpit catches the email.

```bash
git clone https://github.com/zeayush/notification-system-go
cd notification-system-go
cp .env.example .env
make key            # paste into .env as ADMIN_BOOTSTRAP_KEY
make tracking-key   # paste into .env as TRACKING_KEYS
make up-all
```

This starts two APIs behind a load balancer, two workers, Postgres, Redis and:

| Address | What |
|---|---|
| `localhost:8080` | API |
| `localhost:8025` | Mailpit, the inbox for every email sent |
| `localhost:8090` | Sink, the fake providers |
| `localhost:9091` | Prometheus |

All ports bind to `127.0.0.1`. `make down-all` stops everything and **deletes the data volumes**.

### Try the API

```bash
KEY="Authorization: Bearer <your ADMIN_BOOTSTRAP_KEY>"

# Send an email and an SMS
curl -s -X POST localhost:8080/v1/notifications -H "$KEY" -d '{
  "idempotency_key": "booking-R1-confirmed",
  "kind": "booking_confirmed",
  "channels": ["email", "sms"],
  "to": {"user_id": "guest_42", "name": "Asha", "email": "asha@example.com", "phone": "+919812345678"},
  "data": {"reservation_id": "R1", "check_in": "2027-01-24", "amount_paise": 845000}
}' | tee /tmp/send.json | jq
# {
#   "id": "01a2b11f-...",
#   "deliveries": [
#     {"channel": "email", "id": "...", "status": "PENDING"},
#     {"channel": "sms",   "id": "...", "status": "PENDING"}
#   ]
# }

# Follow it: status, attempts and an event timeline per channel
curl -s localhost:8080/v1/notifications/$(jq -r .id /tmp/send.json) -H "$KEY" | jq

# Opt the user out of reminder emails
curl -s -X PUT localhost:8080/v1/users/guest_42/preferences -H "$KEY" -d '{"reminders": {"email": false}}' | jq
```

Run the first command again and you get the same body back with `200` and `Idempotent-Replayed: true`. The email is in Mailpit.

### Watch SMS fail over

```bash
# Make MSG91 fail every send, then send with a new idempotency_key:
# the timeline shows provider "twilio" and a "failover" event
curl -s -X POST localhost:8080/admin/chaos/msg91 -H "$KEY" -d '{"error_rate": 1}'

# Back to normal
curl -s -X POST localhost:8080/admin/chaos/msg91 -H "$KEY" -d '{}'
```

---

## API

`/v1` and `/admin` routes need `Authorization: Bearer <key>`. A `send` key only sees its own client's notifications. An `admin` key can do everything a `send` key can, and sees every client's.

| Method & path | Scope | Description |
|---|---|---|
| `POST /v1/notifications` | send | Send to one user → `202`, or `200` for a replay |
| `GET /v1/notifications/{id}` | send | Status and event timeline per channel |
| `PUT` · `GET` · `DELETE /v1/users/{id}` | send | Contact details, locale, timezone, attributes |
| `POST /v1/users/{id}/devices` | send | Register a push token |
| `DELETE /v1/users/{id}/devices/{token}` | send | Remove a push token |
| `GET` · `PUT /v1/users/{id}/preferences` | send | Opt in or out, per category and channel |
| `GET /v1/users/{id}/deliveries` | send | Delivery history, paged with `limit` and `before` |
| `POST /v1/broadcasts` | admin | Send to an audience → `202` |
| `GET /v1/broadcasts/{id}` | send | Chunks done, and deliveries by status |
| `POST /v1/broadcasts/{id}/cancel` | admin | Cancel everything not yet sent |
| `POST /v1/templates` | admin | Create a template |
| `GET /v1/templates/{key}` | admin | A template and its versions |
| `POST /v1/templates/{key}/versions` · `/publish` · `/preview` | admin | Add a version, make it live, render it with test data |
| `GET /admin/deliveries` | admin | Dead letters |
| `POST /admin/deliveries/{id}/retry` | admin | Redrive a dead letter |
| `GET /admin/chaos` · `POST /admin/chaos/{provider}` | admin | Inject provider errors and latency |
| `GET /healthz` · `/readyz` · `/metrics` | — | `/readyz` stays `200` (`degraded`) without Redis, and is `503` without Postgres |

Tracking links (`/t/o`, `/t/c`, `/u`), push receipts and provider webhooks take no API key. They are authenticated by signed tokens, Twilio's request signature, or a secret in the MSG91 webhook path.

### Send fields

| Field | Notes |
|---|---|
| `idempotency_key` | In the body or the `Idempotency-Key` header. Use one stable key per business event |
| `kind` | The template key |
| `channels` | Defaults to the template's channels. `whatsapp` is accepted but always `SKIPPED` |
| `to` | `user_id`, plus optional `name`, `email`, `phone`, `locale`, which update the stored user |
| `data` | Template variables. A missing required one is a `422` |
| `priority` | `high` (default) or `bulk` |
| `send_at` · `expires_at` | RFC 3339 times |

A broadcast takes the same `idempotency_key`, `kind`, `channels`, `data` and `send_at`, plus exactly one `audience`: `{"all": true}`, `{"attrs": {"city": "Pune"}}` or `{"user_ids": [...]}`.

### Errors

Every error is `{"code", "message", "request_id"}`. Retry a `5xx` with the **same** idempotency key. A `4xx` is permanent.

| Status | Code | Meaning |
|---|---|---|
| 422 | `idempotency_key_reused` | Same key, different request |
| 409 | `idempotency_window_expired` | The stored response is gone. Nothing was sent again |
| 422 | `template_data_invalid` | Required variables are missing |
| 503 | `unavailable` | Postgres is unreachable or slow |

### Go SDK

```go
c, err := client.New("https://notify.example.com", os.Getenv("NOTIFY_API_KEY"))
if err != nil {
	return err
}
res, err := c.Send(ctx, client.Notification{
	IdempotencyKey: "booking-R1-confirmed",
	Kind:           "booking_confirmed",
	To:             client.Recipient{UserID: "guest_42"},
	Data:           map[string]any{"reservation_id": "R1", "check_in": "2027-01-24", "amount_paise": 845000},
})
if errors.Is(err, client.ErrPermanent) {
	// Don't retry. On any other error, retry later with the same key.
}
```

The client never retries by itself, so it can sit behind an outbox without multiplying retries.

---

## Configuration

All settings come from environment variables. [.env.example](.env.example) documents every one; these matter most:

| Variable | Default | Description |
|---|---|---|
| `DATABASE_URL` | — | **Required.** Postgres DSN |
| `TRACKING_KEYS` | — | **Required.** Signs tracking and unsubscribe links. Supports rotation |
| `REDIS_URL` | `redis://localhost:6379/0` | Single node only: the Lua mover doesn't support Redis Cluster |
| `PUBLIC_URL` | `http://localhost:8080` | Base for links in messages |
| `WORKER_ROLES` | `all` | Any of `push`, `email`, `sms`, `mover`, `sweeper`, `reconciler`, `fanout` |
| `POOL_{PUSH,EMAIL,SMS}_{HIGH,BULK}` | 8–64 | Concurrent sends per pool |
| `MAX_ATTEMPTS_{PUSH,EMAIL,SMS}` | `5` / `8` / `4` | Attempts before a delivery is `FAILED` |
| `LEASE` / `SEND_TIMEOUT` | `60s` / `10s` | The lease must be more than twice the timeout |
| `FANOUT_CHUNK` / `FANOUT_WORKERS` | `1000` / `4` | Users per chunk, and chunks expanded at once |
| `SMS_PRIMARY` / `SMS_SECONDARY` | `msg91` / `twilio` | `SMS_SECONDARY=none` turns failover off |

**Real providers.** The defaults never send anything real. To change that, set `FCM_*`, `SMTP_*`, `MSG91_*` or `TWILIO_*` and run the apps on the host with `make up`, `make migrate`, `make run-api` and `make run-worker`. The [runbook](docs/runbook.md) covers this, including web push to a real phone. The MSG91 client has only been run against the sink, because real MSG91 needs paid credits and sender registration in India.

---

## Numbers

Measured on an Apple M1 laptop, with the whole stack and the load generator sharing it, and every provider replaced by the sink. They describe this pipeline, not real provider latency.

**OTP latency while a broadcast runs.** A probe sent one high-priority email every 200 ms, first at idle, then during a broadcast that created 200,002 deliveries (email and push). The broadcast finished within the probe's 61 s run.

| | p50 | p90 | p99 | Probes |
|---|---|---|---|---|
| Accept, idle | 11.2 ms | 13.1 ms | 19.0 ms | 150 |
| Accept, during broadcast | 5.6 ms | 11.1 ms | 21.4 ms | 304 |
| Accept → provider, idle | 49.3 ms | 51.5 ms | **55.9 ms** | 150 |
| Accept → provider, during broadcast | 44.2 ms | 50.8 ms | **74.7 ms** | 304 |

**Failure tests.** Each one breaks something mid-broadcast, then checks the result. *Invariants* are ten SQL checks, such as every audience member covered and opt-outs respected. The *cross-check* compares Postgres with what the sink received.

| Scenario | Deliveries | Result |
|---|---|---|
| No fault | 200,002 | Cross-check: 0 missing, 0 duplicates |
| Redis container and volume deleted | 400,000 | Cross-check: 0 missing, 0 duplicates |
| Postgres restarted | 120,002 | Invariants pass. Cross-check: 0 missing, 0 duplicates |
| Worker `kill -9` | 120,002 | Invariants pass |
| Worker `SIGTERM` | 120,002 | Invariants pass |

Zero duplicates is what these runs produced, not a promise: delivery is at least once. The tooling defaults to 1M users, but **no 1M run or isolation-off comparison has been recorded yet**.

Reproduce them with `make bench`, then:

```bash
USERS=100000 make demo-broadcast   # OTP probe alongside a broadcast (default 1M users)
make demo-redis-loss               # delete Redis mid-broadcast
make demo-failover                 # MSG91 outage and recovery
make demo-unsubscribe              # opt out while a broadcast is going out
```

Each demo exits 0 only if its checks pass. The other failure tests are in the [runbook](docs/runbook.md#chaos-matrix).

---

## Testing

```bash
make test-unit     # unit tests, no Docker
make test          # adds integration tests against real Postgres and Redis (testcontainers)
make test-client   # the SDK module on its own
make smoke         # every feature with curl, against a local stack
make e2e           # the whole system in compose, driven through the SDK
```

CI runs all of these, plus linting, `govulncheck` and checks on the compose and Prometheus config. The e2e job runs on `main` and nightly.

---

## Key Design Decisions

**Postgres is the truth, Redis is an index.** Streams carry only delivery IDs, so losing Redis costs time, not messages. The sweeper detects an empty Redis and rebuilds every queue from Postgres.

**Enqueue after commit, never inside the transaction.** A worker could otherwise read an ID before its row is visible, find nothing and ack it. The opposite failure, a commit with no enqueue, is one the sweeper can repair.

**Skipped deliveries are stored too.** Each opted-out or unreachable recipient gets a `SKIPPED` row with a reason, so "why didn't this user get it?" has an answer. The cost is more rows per broadcast.

**Render at send time.** Template versions are immutable and pinned when a request is accepted, so a retry renders the same message and a broadcast doesn't store a body per user.

**Fail over on timeouts.** The first SMS provider may have accepted the message before timing out, so the user can get it twice. For an OTP, late is worse than twice.

**Only retryable errors trip the breaker.** A rejected phone number means the provider is working. Counting it would let one bad list take a healthy provider out of rotation.

**Opens are approximate.** Apple Mail Privacy Protection loads tracking pixels in advance and corporate link scanners click links, so both counts run high.

---

## Project Structure

```
notification-system-go/
├── cmd/
│   ├── api/                 # HTTP API
│   ├── worker/              # Pools, fan-out, mover, sweeper, reconciler
│   ├── migrate/             # Migrations, admin key, seed templates, keygen
│   ├── sink/                # Fake FCM, MSG91, Twilio and SMTP, with a ledger
│   ├── seed/                # Loads up to millions of users for benchmarks
│   └── loadgen/             # Open-loop load and the OTP latency probe
├── internal/
│   ├── domain/              # Types, statuses and errors shared by every package
│   ├── dispatch/            # Transactional send path, redrive
│   ├── fanout/              # Broadcast planner, chunk workers, finaliser
│   ├── worker/              # Claim → send → outcome, retry policy, sweeper, retention
│   ├── queue/               # Every Redis key: streams, delayed set, back-pressure
│   ├── channel/             # email, push, sms (and failover)
│   ├── provider/            # Breaker, rate limit, chaos, error classification
│   ├── receipts/            # Webhooks and early-receipt reconciler
│   ├── tracking/            # Signed links, open pixel
│   ├── template/            # Engine, versions, seed templates
│   ├── prefs/               # Who gets what, as one pure function
│   ├── httpapi/             # Routes, auth, handlers
│   └── store/postgres/      # All SQL
├── pkg/client/              # Go SDK (separate module)
├── migrations/              # SQL migrations
├── deploy/                  # Compose files, Caddy, Prometheus, Grafana
├── scripts/                 # Demos, smoke test, invariants, cross-check
├── test/e2e/                # End-to-end tests
├── web/demo/                # Web push demo page
└── docs/runbook.md          # Demos, tuning, failure tests
```

---

## References

- [System Design Interview Vol. 1, Ch. 10 — Design a Notification System](https://www.amazon.com/System-Design-Interview-insiders-Second/dp/B08CMF2CQF)
- [FCM HTTP v1 API](https://firebase.google.com/docs/reference/fcm/rest/v1/projects.messages)
- [RFC 8058 — One-Click Unsubscribe](https://www.rfc-editor.org/rfc/rfc8058)
- [Redis Streams](https://redis.io/docs/latest/develop/data-types/streams/)
- [Exponential Backoff and Jitter — AWS Architecture Blog](https://aws.amazon.com/blogs/architecture/exponential-backoff-and-jitter/)

---

## License

[MIT + NO CLAUDE (MITNC-1.0)](LICENSE)
