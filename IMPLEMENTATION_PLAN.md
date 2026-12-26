# Implementation plan: file by file

[PLAN.md](PLAN.md) says **what** the system does and **why**. This document goes through the repository **file by file**: what each file contains, its exported API, the non-obvious implementation details (SQL, Lua, concurrency), what breaks if you get it wrong, the tests it needs, and what it teaches.

The files are grouped the way they sit in the repository (directory by directory), so you can open this next to the code and find the entry for any file. Each entry is tagged with the **day** it's built on (from PLAN.md §20), and the [build order](#build-order) table lists the files in the order to write them.

## Contents

1. [How to use this document](#how-to-use-this-document)
2. [Build order](#build-order)
3. [Repository tree](#repository-tree)
4. [Design changes to PLAN.md](#design-changes-to-planmd)
5. [Conventions](#conventions)
6. [Files](#files), directory by directory
7. [Runbook: tuning and chaos](#runbook-tuning-and-chaos-days-1011)

## How to use this document

1. Read [Design changes to PLAN.md](#design-changes-to-planmd) first. It lists 22 places where PLAN.md has a correctness bug or a gap, and the fix. Every file entry already uses the corrected design, and marks where it differs with a tag like **(A3)**.
2. Read [Conventions](#conventions) once. It holds the rules that apply to every file, so the entries don't repeat them.
3. Build in the order of the [build order](#build-order) table. Each file is written after everything it imports, and each day ends with something you can demo.
4. Commit one file (or a small group that only makes sense together) at a time, with the path in the message (`worker: add retry policy (policy.go)`), and one PR per day. Then `git log` doubles as your learning journal.

**Format of an entry.** Each file entry uses the headings it needs from this list:

| Heading | Meaning |
|---|---|
| **Built** | The day it's written, and any day it's extended |
| **Purpose** | Why the file exists, in one sentence |
| **API** | The exported surface, as Go signatures |
| **Implementation** | The non-obvious parts, numbered; SQL, Lua and concurrency spelled out |
| **Gotchas** | What breaks if you get it wrong |
| **Tests** | The test file and the cases it must cover |
| **Learn** | The concept the file teaches, and what to read |

The code sketches are **designs, not finished code**: signatures, SQL and control flow. Writing the bodies is where the learning happens. The heavy files (claim, outcomes, pool, writer, sweeper, planner, chunker, breaker) get the fullest sketches, because their correctness is the point of the project.

## Build order

| Day | Files, in the order to write them | Done when |
|---|---|---|
| 1 | `go.mod` · `Makefile` · `.golangci.yml` · `.env.example` · `deploy/docker-compose.yml` · `Dockerfile` · `.dockerignore` · `internal/domain/channel.go` · `internal/domain/status.go` · `internal/domain/reasons.go` · `internal/domain/events.go` · `internal/domain/user.go` · `internal/domain/notification.go` · `internal/domain/delivery.go` · `internal/domain/errors.go` · `internal/domain/*_test.go` · `internal/platform/clock/clock.go` · `internal/platform/clock/manual.go` · `internal/platform/ids/ids.go` · `internal/platform/logging/logging.go` · `internal/platform/logging/redact.go` · `internal/platform/run/every.go` · `internal/platform/pg/pg.go` · `internal/platform/redisx/redisx.go` · `internal/config/config.go` · `internal/config/env.go` · `migrations/embed.go` · `migrations/00001_schema.sql` · `migrations/00002_reference_data.sql` · `internal/testutil/pgtest/pgtest.go` · `internal/testutil/redistest/redistest.go` · `internal/store/postgres/store.go` · `internal/store/postgres/errors.go` · `internal/store/postgres/clients.go` · `internal/apikey/apikey.go` · `internal/store/postgres/users.go` · `internal/store/postgres/devices.go` · `internal/store/postgres/preferences.go` · `internal/phone/phone.go` · `internal/httpapi/server.go` · `internal/httpapi/middleware.go` · `internal/httpapi/auth.go` · `internal/httpapi/json.go` · `internal/httpapi/errors.go` · `internal/httpapi/health.go` · `internal/httpapi/users.go` · `cmd/migrate/main.go` · `cmd/api/main.go` | `docker compose up` + `make migrate`; `curl` creates a user and preferences |
| 2 | `internal/smsenc/segments.go` · `internal/template/types.go` · `internal/template/ports.go` · `internal/template/funcs.go` · `internal/template/validate.go` · `internal/template/layouts/base.html` · `internal/template/renderer.go` · `internal/template/catalog.go` · `internal/template/admin.go` · `internal/store/postgres/templates.go` · `internal/template/seed/seed.go` · `internal/template/seed/hotel/*` · `internal/httpapi/templates.go` | Preview renders `booking_confirmed` for push, email and SMS; every seed template validates in a unit test |
| 3 | `internal/prefs/prefs.go` · `internal/queue/queue.go` · `internal/queue/streams.go` · `internal/queue/epoch.go` · `internal/dispatch/ports.go` · `internal/dispatch/command.go` · `internal/dispatch/plan.go` · `internal/dispatch/service.go` · `internal/store/postgres/notifications.go` · `internal/store/postgres/deliveries.go` · `internal/httpapi/notifications.go` | `POST /v1/notifications` writes rows and stream IDs; replay is byte-identical; same key + different body → `422`; Redis down → `202` + `Notification-Queue: deferred` |
| 4 | `internal/queue/delayed.go` · `internal/queue/mover.lua` · `internal/provider/provider.go` · `internal/provider/errors.go` · `internal/provider/providertest/scripted.go` · `internal/worker/ports.go` · `internal/worker/policy.go` · `internal/worker/processor.go` · `internal/worker/writer.go` · `internal/worker/pool.go` · `internal/worker/sweeper.go` · `internal/store/postgres/claim.go` · `internal/store/postgres/outcomes.go` · `internal/store/postgres/sweep.go` · `internal/store/postgres/locks.go` · `internal/channel/sinksender/sender.go` · `internal/worker/basebuilder.go` · `cmd/sink/` · `cmd/worker/main.go` · `cmd/worker/senders.go` · `internal/worker/integration_test.go` | Sends reach the sink; killing a worker mid-batch still delivers; **`TestRedisWipe` passes** |
| 5 | `internal/tracking/signer.go` · `internal/tracking/links.go` · `internal/tracking/pixel.go` · `internal/channel/email/mime.go` · `internal/channel/email/pool.go` · `internal/channel/email/errors.go` · `internal/channel/email/builder.go` · `internal/receipts/ports.go` · `internal/receipts/service.go` · `internal/store/postgres/receipts.go` · `internal/httpapi/tracking.go` | Email in Mailpit; open + click → `CLICKED`; unsubscribe works; tampered click → `400` |
| 6 | `internal/channel/push/fcm.go` · `internal/channel/push/errors.go` · `internal/channel/push/builder.go` · `internal/receipts/push.go` · `internal/httpapi/receipts.go` · `web/embed.go` · `web/demo/*` · `internal/httpapi/demo.go` | `curl` → your phone buzzes; receipts move the status; dead tokens are disabled |
| 7 | `internal/provider/breaker.go` · `internal/provider/chaos.go` · `internal/queue/chaos.go` · `internal/provider/ratelimit.go` · `internal/channel/sms/msg91.go` · `internal/channel/sms/twilio.go` · `internal/channel/sms/failover.go` · `internal/channel/sms/builder.go` · `internal/receipts/msg91.go` · `internal/receipts/twilio.go` · `internal/receipts/reconciler.go` · `internal/httpapi/receipts.go` · `internal/httpapi/admin.go` · `cmd/worker/main.go` · `cmd/worker/senders.go` | `demo-failover` works; an early DLR is matched by the reconciler |
| 8 | `internal/worker/schedule_test.go` · `<package>/metrics.go (one per package)` · `internal/queue/collector.go` · `internal/httpapi/health.go` · `internal/httpapi/admin.go` · `internal/worker/retention.go` · `internal/store/postgres/retention.go` · `deploy/prometheus.yml` · `deploy/rules.yml` | Expired OTP → `EXPIRED`; `send_at` +2h fires on time; all metrics scraped; degraded `/readyz`; DLQ redrive |
| 9 | `internal/fanout/ports.go` · `internal/fanout/types.go` · `internal/fanout/service.go` · `internal/fanout/planner.go` · `internal/queue/backpressure.go` · `internal/fanout/chunker.go` · `internal/fanout/finaliser.go` · `internal/store/postgres/broadcasts.go` · `internal/httpapi/broadcasts.go` · `internal/fanout/integration_test.go` | 10k broadcast exact; cancel works; Redis wipe mid-fan-out still completes |
| 10 | `cmd/seed/main.go` · `cmd/loadgen/` · `scripts/invariants.sql` · `scripts/crosscheck.sh` · `deploy/docker-compose.yml` | 1M broadcast completes; `invariants.sql` green; cross-check 0 missing |
| 11 | `scripts/lib.sh` · `scripts/demo-*.sh` · runbook (chaos matrix) | Every `make demo-*` passes unattended |
| 12 | `pkg/client/go.mod` · `pkg/client/doc.go` · `pkg/client/types.go` · `pkg/client/errors.go` · `pkg/client/client.go` · `pkg/client/client_test.go` · `pkg/client/example_test.go` · `test/e2e/` · `.github/workflows/ci.yml` · `deploy/grafana/` | `pkg/client` usable from an empty module; e2e + hotel contract green; CI green |
| 13 | `README.md` | README with guarantees, measured numbers and limitations |
| 14 | `docs/blog/` | Blog post published |

**Day 4 is the riskiest day** (PLAN.md §20). If it slips, take time from Day 8. Don't move past Day 4 until `TestRedisWipe` is green.

## Repository tree

```
notification-system-go/
├── go.mod · go.sum · Makefile · .golangci.yml · .env.example
├── Dockerfile · .dockerignore · README.md
├── .github/workflows/ci.yml
├── cmd/
│   ├── api/main.go                     HTTP API, tracking, webhooks, /demo
│   ├── worker/main.go, senders.go      pools, fan-out, mover, sweeper, reconciler, retention
│   ├── migrate/main.go                 goose up + bootstrap admin key + seed templates (one-shot)
│   ├── sink/                           fake FCM / MSG91 / Twilio / SMTP + ledger + knobs
│   ├── seed/main.go                    1M users via COPY
│   └── loadgen/                        open-loop load + OTP latency probe
├── internal/
│   ├── domain/                         channel, status, reasons, events, user, notification, delivery, errors
│   ├── config/                         config.go, env.go
│   ├── platform/                       clock/, ids/, logging/, run/, pg/, redisx/
│   ├── apikey/  phone/  smsenc/        leaf helpers
│   ├── store/postgres/                 store, errors, clients, users, devices, preferences, templates,
│   │                                   notifications, deliveries, claim, outcomes, sweep, locks,
│   │                                   receipts, broadcasts, retention
│   ├── queue/                          queue, streams, epoch, delayed + mover.lua, backpressure,
│   │                                   collector, chaos
│   ├── prefs/                          prefs.go
│   ├── template/                       types, ports, funcs, validate, renderer, catalog, admin,
│   │                                   layouts/base.html, seed/
│   ├── dispatch/                       ports, command, plan, service
│   ├── worker/                         ports, policy, processor, writer, pool, sweeper, retention,
│   │                                   basebuilder
│   ├── fanout/                         ports, types, service, planner, chunker, finaliser
│   ├── provider/                       provider, errors, breaker, chaos, ratelimit, providertest/
│   ├── channel/                        sinksender/, email/, push/, sms/
│   ├── tracking/                       signer, links, pixel
│   ├── receipts/                       ports, service, push, msg91, twilio, reconciler
│   ├── httpapi/                        server, middleware, auth, json, errors, health, users,
│   │                                   templates, notifications, broadcasts, tracking, receipts,
│   │                                   admin, demo
│   └── testutil/                       pgtest/, redistest/
├── migrations/                         embed.go, 00001_schema.sql, 00002_reference_data.sql
├── pkg/client/                         go.mod (own module), doc, types, errors, client, tests
├── test/e2e/                           compose-backed e2e + hotel contract test
├── web/                                embed.go, demo/ (index.html, app.js, firebase-messaging-sw.js)
├── deploy/                             docker-compose.yml, compose.bench.yml, Caddyfile,
│                                       prometheus.yml, rules.yml, grafana/
├── scripts/                            lib.sh, demo-*.sh, invariants.sql, crosscheck.sh
└── docs/blog/
```

Every package also gets a `metrics.go` where it records metrics (see [Metrics files](#metrics-files-one-per-package)), and `*_test.go` files next to the code.

## Design changes to PLAN.md

A review of PLAN.md before writing any code. Each change states the problem, a concrete failure scenario, the fix, and the files it lands in. PLAN.md itself is unchanged; where the two disagree, this section wins.

Rows marked **Correctness** are bugs: as written, PLAN.md would lose, duplicate or mis-time messages, or fail its own headline demo. The rest are gaps, security hardening and hygiene.

| ID | Severity | One line |
|---|---|---|
| [A1](#a1-fence-worker-results-with-the-attempt-number) | Correctness | A stale worker's result can overwrite a newer attempt |
| [A2](#a2-next_attempt_at-is-the-not-before-time-for-every-queued-state) | Correctness | The sweeper sends `send_at` notifications early |
| [A3](#a3-sweeper-detect-a-redis-wipe-instead-of-guessing-from-age) | Correctness / scale | The sweeper floods the streams during any large backlog |
| [A4](#a4-fan-out-must-be-repairable-too) | Correctness | A Redis wipe during fan-out stalls the broadcast for ever |
| [A5](#a5-consumer-groups-start-at-0-and-are-recreated-after-a-wipe) | Correctness | After a wipe, workers fail with `NOGROUP`, then skip entries |
| [A6](#a6-retries-zadd-before-the-outcome-commits) | Correctness | A crash between commit and `ZADD` strands a retry |
| [A7](#a7-cancel-and-chunk-commit-must-serialise) | Correctness | A chunk can commit `PENDING` rows after cancel has run |
| [A8](#a8-idempotent-replay-must-be-byte-identical) | API contract | `"queue":"deferred"` breaks the byte-identical replay |
| [A9](#a9-advisory-locks-need-a-dedicated-connection) | Correctness | Session advisory locks through a pool unlock the wrong session |
| [A10](#a10-schema-fixes) | Hygiene | Missing index column, missing `CHECK`, wrong migration file format |
| [A11](#a11-one-clock-for-comparisons-tolerance-for-app-computed-times) | Correctness | App/DB clock skew makes a due retry unclaimable |
| [A12](#a12-user-deletion-must-scrub-delivery-snapshots) | Privacy | `DELETE /v1/users/{id}` leaves addresses in `deliveries` |
| [A13](#a13-tenancy-checks) | Security | Any client can read any notification by ID |
| [A14](#a14-package-placement) | Design | A few packages are in the wrong layer |
| [A15](#a15-pkgclient-is-its-own-module) | Design | Hotel would inherit testcontainers and pgx via `go.mod` |
| [A16](#a16-hmac-tokens-purpose-separation-and-key-rotation) | Security | One token opens the pixel, the click redirect and unsubscribe |
| [A17](#a17-http-server-hardening) | Security / ops | No header timeout; `http.TimeoutHandler` buffers responses |
| [A18](#a18-replace-terminal-with-active-and-settled) | Clarity | `Status.Terminal()` has an ambiguous definition |
| [A19](#a19-planning-a-broadcast-is-one-transaction) | Simplification | Drop the `PLANNING` state; crash recovery becomes free |
| [A20](#a20-optional-template-variables) | Correctness | `missingkey=error` makes `default` unusable, so optional fields fail sends |
| [A21](#a21-seed-templates-through-the-validator) | Design | Templates seeded by raw SQL skip the validator |
| [A22](#a22-receipts-never-advance-a-row-the-worker-still-owns) | Correctness | A fast receipt moves a row out of `SENDING` and the worker's `SENT` is lost |

---

### A1. Fence worker results with the attempt number

**Problem.** The result writer updates `WHERE d.status = 'SENDING'`. A lease can expire while worker A is still sending (GC pause, slow provider). Worker B then reclaims the row, which is still `SENDING`.

**Failure scenario.**
1. A claims, `attempts = 1`, and stalls.
2. The lease expires. B claims: `attempts = 2`, status `SENDING`, B sends.
3. A wakes with a timeout and writes `RETRY WHERE status = 'SENDING'`. **It matches.** The row is now `RETRY`.
4. B writes `SENT WHERE status = 'SENDING'`. It matches nothing. B's success and its `provider_msg_id` are lost.
5. The row is retried and sent a third time. The DLR for B's message lands in `pending_receipts` and is eventually dropped.

PLAN.md §22 says "only one write wins". The first write wins, and it's the wrong one.

**Fix.** This is the classic fencing token. The claim already increments `attempts`, so use it:

```sql
UPDATE deliveries d SET ...
FROM unnest(...) AS u(id, attempt, ...)
WHERE d.id = u.id AND d.status = 'SENDING' AND d.attempts = u.attempt
```

`domain.Outcome` gains `Attempt int`, copied from the claimed row. Outcomes that match no row are not silently dropped: their events are written with type `stale_outcome` (original type in `meta`). That gives you a **measured** count of lease-expiry duplicates for the blog, instead of an estimate.

**Lands in:** `domain/delivery.go`, `store/postgres/outcomes.go`, `worker/processor.go`.
**Read:** Martin Kleppmann, *How to do distributed locking* (2016), the section on fencing tokens.

---

### A2. `next_attempt_at` is the not-before time for every queued state

**Problem.** A notification with `send_at` 30 minutes away is written as `PENDING` and `ZADD`ed to `q:delayed`. The sweeper rule "`PENDING` with `enqueued_at < now() - 60s` → re-`XADD`" fires after 60 seconds and pushes it straight into the stream. The claim accepts any `PENDING` row. **The notification is sent 29 minutes early.** The same applies to a `SCHEDULED` row promoted by the sweeper.

**Fix.** One rule for every state that waits in a queue:

- `next_attempt_at` is **"not before"** for `SCHEDULED`, `PENDING` and `RETRY`. Planning sets it to `coalesce(send_at, now())`.
- The claim only takes rows that are due: `status IN ('PENDING','RETRY') AND next_attempt_at <= now() + $skew` (see A11).
- Every sweeper rule filters on `next_attempt_at`, never on `send_at` directly.

A row that isn't due when a stray stream entry reaches it isn't claimed, so it's acked and dropped. Its real entry is still in `q:delayed`.

**Lands in:** `00001_schema.sql`, `dispatch/plan.go`, `store/postgres/claim.go`, `store/postgres/sweep.go`.

---

### A3. Sweeper: detect a Redis wipe instead of guessing from age

**Problem.** PLAN.md's sweeper re-`XADD`s any `PENDING` row whose `enqueued_at` is more than 60 seconds old. During a 1M broadcast, the bulk streams hold up to 200k entries by design (the high watermark). At a few thousand sends per second, a healthy entry routinely waits more than 60 seconds. The sweeper can't tell "lost" from "waiting", so every pass re-adds up to 5,000 healthy entries. That bumps `XLEN`, which triggers backpressure, which slows fan-out, which makes the backlog older. The repair loop fights the system it is repairing.

**Fix.** Split "was it ever enqueued?" from "did Redis lose it?", and stop using age as a proxy for loss.

| Rule | Detects | Query condition | Threshold |
|---|---|---|---|
| **R1 never enqueued** | Crash between commit and `XADD`; Redis down at accept time | `status IN (PENDING, RETRY) AND enqueued_at IS NULL AND next_attempt_at <= now() - 30s` | 30 s (fast, so OTPs recover quickly) |
| **R2 expired lease** | Worker died mid-send | `status = SENDING AND locked_until < now()` → `RETRY`, `next_attempt_at = now()`, then `XADD` | Lease |
| **R3 promote scheduled** | `send_at` entered the horizon | `status = SCHEDULED AND next_attempt_at < now() + horizon` → `PENDING` + `ZADD` at `next_attempt_at` | Horizon (1 h) |
| **R4 epoch rebuild** | **Redis lost its data** (`FLUSHALL`, restart without AOF, new instance) | Key `q:epoch` is missing → re-`XADD` every due `PENDING`/`RETRY`, `ZADD` every not-yet-due one, re-`XADD` every unfinished chunk (A4), and only then set a new epoch. A present epoch with a new value just means another replica already rebuilt | Next pass (≤ 30 s) |
| **R5 backstop** | Anything else (partial AOF loss, a bug) | `status IN (PENDING, RETRY) AND greatest(enqueued_at, next_attempt_at) < now() - STALE_AFTER`, then set `enqueued_at = now()` | `STALE_AFTER` = 15 min, well above any healthy backlog age |

`q:epoch` is a random UUID that the sweeper `SET NX`s after a rebuild. It's the only non-queue key, and it's disposable too: its absence is exactly the signal that Redis is empty. Wipe Redis and the next sweeper pass (≤ 30 s) sees no epoch and rebuilds everything, with no guessing. Duplicate entries from a rebuild racing live traffic are harmless because the claim is idempotent.

**Lands in:** `queue/epoch.go`, `worker/sweeper.go`, `store/postgres/sweep.go`, config `SWEEP_STALE_AFTER`.

---

### A4. Fan-out must be repairable too

**Problem.** The sweeper rules in PLAN.md §10 cover only `deliveries`. The `q:fanout` stream (one entry per chunk) has no repair path. `make demo-redis-loss` kills Redis **mid-broadcast**, which loses the un-processed chunk entries. Those chunks stay `PENDING` for ever, the broadcast never reaches `DISPATCHED`, and the invariant check fails. There's also a second gap: a crash after `CommitChunk` and before the bulk `XADD` leaves that chunk's 1,000 deliveries `PENDING` with nobody to enqueue them. PLAN.md says "the sweeper repairs it", but its rule would only notice after the age threshold (and see A3).

**Fix.**
- `broadcast_chunks` gains `enqueued_at TIMESTAMPTZ` (when the chunk's `q:fanout` entry was written) and a third status: `PENDING → COMMITTED → ENQUEUED`.
  - `COMMITTED`: delivery rows are inserted (same transaction as the insert).
  - `ENQUEUED`: the chunk's `PENDING` deliveries were `XADD`ed to the bulk streams.
- Delivery rows from fan-out are inserted with `enqueued_at = now()`, so R1 ignores them. Their repair is per chunk, which costs 1 row update per chunk instead of 1,000.
- New sweeper rules:
  - **R6:** chunk `PENDING` with `enqueued_at IS NULL` for more than 30 seconds (the planner crashed between its commit and the `XADD q:fanout`), or R4 fired → re-`XADD q:fanout`. **Not** "entry older than N minutes": during a 1M broadcast, the last chunks legitimately wait behind backpressure for most of the run, and an age rule would re-add them over and over, which is A3's flooding problem again. A 1-hour backstop on `enqueued_at` covers partial AOF loss.
  - **R7:** chunk `COMMITTED` for more than 30 seconds (`committed_at`) → load its `PENDING` deliveries (join `users.seq BETWEEN start_seq AND end_seq`), re-`XADD` them, set the chunk to `ENQUEUED`.
- Completion: the planner's "last chunk done" check becomes "no chunk below `ENQUEUED`".

**Lands in:** `00001_schema.sql`, `fanout/chunker.go`, `store/postgres/broadcasts.go`, `store/postgres/sweep.go`, `worker/sweeper.go`.

---

### A5. Consumer groups start at `0` and are recreated after a wipe

**Problem 1.** PLAN.md §24.4 creates groups with `XGROUP CREATE … $ MKSTREAM`. `$` means "only entries added after now". After a wipe, the API keeps `XADD`ing (which recreates the stream without a group). When a worker later creates the group at `$`, every entry added in between is **invisible to the group for ever**. The sweeper's R5 backstop eventually catches them, 15 minutes later.

**Problem 2.** After `FLUSHALL`, `XREADGROUP` returns a `NOGROUP` error. Workers that treat it as a generic error spin in an error loop until restarted.

**Fix.**
- Create groups at ID `0`. Because every processed entry is `XDEL`ed, the stream only ever holds unprocessed work, so "deliver everything in the stream" is the right semantics, and it's harmless on first creation.
- `Queue.Read` recognises `NOGROUP` (`strings.HasPrefix(err.Error(), "NOGROUP")`), recreates that group at `0`, and retries the read once.

**Lands in:** `queue/streams.go`.

---

### A6. Retries: `ZADD` before the outcome commits

**Problem.** PLAN.md orders the writer as `ApplyOutcomes` (commit `RETRY`) → `ZADD q:delayed` → `XACK`. A crash between the commit and the `ZADD` leaves a `RETRY` row that nothing will ever move. In PLAN.md's sweeper, the 60-second overdue rule catches it; with A3 it would wait for the 15-minute backstop.

**Fix.** Order it `Delay` → `ApplyOutcomes` → `AckDel`.

| Crash after… | State | Recovery |
|---|---|---|
| `ZADD`, before commit | Row still `SENDING` (lease held); a delayed entry exists | The delayed entry fires, the claim skips the row (lease valid), it's acked. The lease expires → R2 → `RETRY` + `XADD`. Nothing lost. |
| Commit, before `XACK` | Row `RETRY`, delayed entry exists, stream entry pending | The stream entry is reclaimed by `XAUTOCLAIM`, the claim skips it (not due), it's acked. The delayed entry fires on time. Nothing lost. |

Writing to the disposable store first, then the source of truth, is the general rule: **a spurious queue entry is free, a missing one is a lost message.** Dispatch can't use this order (a worker could claim before the commit is visible, skip, and ack), which is why dispatch keeps commit → `XADD` → `MarkEnqueued` and relies on R1.

**Lands in:** `worker/writer.go`.

---

### A7. Cancel and chunk commit must serialise

**Problem.** Cancel sets `CANCELLING`, then loops `UPDATE … SET status = 'CANCELLED' WHERE status IN (…) LIMIT 10000`. A chunk worker that checked the status *before* the cancel, and commits *after* the cancel loop has passed, inserts 1,000 `PENDING` rows that no one cancels. They get sent.

**Fix.** `CommitChunk` locks the notification row `FOR SHARE` as the first statement of its transaction and re-reads the status. If it's `CANCELLING` or `CANCELLED`, it inserts nothing and marks the chunk `ENQUEUED` with `rows_created = 0`. Cancel's `UPDATE notifications SET status = 'CANCELLING'` takes a row lock that conflicts with `FOR SHARE`, so every chunk transaction is either entirely before the status change (and its rows are visible to the cancel loop that runs after it) or entirely after (and sees `CANCELLING`). Both cases are correct.

**Lands in:** `store/postgres/broadcasts.go`.

---

### A8. Idempotent replay must be byte-identical

**Problem 1.** PLAN.md stores the `202` body in `notifications.response` inside the transaction, then adds `"queue":"deferred"` to the live response if Redis is down. The replay returns the stored body without the field. The same request now has two different bodies, which breaks the guarantee in §24.11.

**Fix 1.** Report deferral as a response **header**, `Notification-Queue: deferred`, never in the body. The body is computed once, stored, and returned byte for byte.

**Problem 2.** PLAN.md validates `required_vars` against "every channel version that will be used", which depends on the recipient's preferences (resolved later, inside the transaction). Whether the caller's payload is valid would then depend on whether this guest has opted out of SMS.

**Fix 2.** Validate against every requested channel that has a template version. The answer depends only on the request and the pinned template version. It's deterministic and caller-debuggable.

**Lands in:** `dispatch/service.go`, `httpapi/notifications.go`.

---

### A9. Advisory locks need a dedicated connection

**Problem.** `pg_try_advisory_lock` is **session-scoped**. Through `pgxpool`, the lock and the unlock can run on different connections. The unlock then silently fails (`false`), and the lock stays held by an idle pooled connection until that connection is recycled. The sweeper then never runs again on any replica.

**Fix.** `TryAdvisoryLock` does `pool.Acquire()`, takes the lock on that `*pgxpool.Conn`, and returns an `unlock` func that unlocks and releases **that** connection. A crashed holder's connection closes, which releases the lock automatically. That's the property you want.

**Lands in:** `store/postgres/locks.go`.

---

### A10. Schema fixes

- `deliveries_active` must be `(status, next_attempt_at, id)`. The sweeper's keyset pagination orders by all three (PLAN.md §24.10 says so; the index in §6 has only two).
- `deliveries.priority` needs `CHECK (priority IN ('high','bulk'))`.
- `notifications.status` needs a `CHECK` listing the notification states (A19 removes `PLANNING`).
- **Goose file format.** PLAN.md names the file `0001_init.up.sql`, which is golang-migrate's convention. Goose uses one file per version with `-- +goose Up` / `-- +goose Down` sections, and needs `-- +goose StatementBegin/End` around the `$$`-quoted function body.
- Add `broadcast_chunks.enqueued_at`, the `COMMITTED`/`ENQUEUED` statuses (A4), and an index for R6/R7: `CREATE INDEX broadcast_chunks_open ON broadcast_chunks (status) WHERE status <> 'ENQUEUED'`.
- Mark `delivery_rank` `PARALLEL SAFE` as well as `IMMUTABLE`.

**Lands in:** `migrations/00001_schema.sql`.

---

### A11. One clock for comparisons; tolerance for app-computed times

**Problem.** Backoff times are computed in Go (`now + jitter`) and the mover moves entries at app time, but the claim compares with Postgres `now()`. If the database clock is 300 ms behind the worker's, the mover delivers the entry, the claim says "not due" (A2), the entry is acked, and the retry is lost until R5 runs.

**Fix.**
- All **comparisons** happen in SQL with `now()`, never with a Go timestamp passed in, except where the value is a duration.
- The claim allows a tolerance: `next_attempt_at <= now() + $skew`, with `CLAIM_SKEW` defaulting to `2s`. Sending a retry up to 2 seconds early doesn't matter; losing it does.
- Go-side `now` is used only to *compute* future times (backoff, `expires_at`), and goes through the injected `clock.Clock`.

**Lands in:** `store/postgres/claim.go`, config.

---

### A12. User deletion must scrub delivery snapshots

**Problem.** PLAN.md stores `deliveries.address` (email or phone) as a plan-time snapshot and promises that `DELETE /v1/users/{id}` "removes contact info". The snapshot survives the delete.

**Fix.** `DeleteUser` runs, in one transaction: delete devices, delete preferences (cascade), `UPDATE deliveries SET address = NULL WHERE user_id = $1`, delete the user. Deliveries that are still active become `SKIPPED: no_address` at claim time, because the user join misses. Rule for every event writer: **never put an address in `delivery_events.meta`.** Use a masked form, or nothing.

**Lands in:** `store/postgres/users.go`.

---

### A13. Tenancy checks

**Problem.** `GET /v1/notifications/{id}` returns any notification to any client with the `send` scope. UUIDv7s are time-ordered, so they are partly guessable.

**Fix.** Read endpoints filter by `client_id = $caller` unless the caller has the `admin` scope. A miss is `404`, not `403`, so the response doesn't confirm that the ID exists.

**Documented limitation, not changed:** `users.id` is one global namespace. Two clients that both use `guest_42` share a user. A multi-tenant version would key users by `(client_id, external_id)`. It goes in the README's limitations section, because it's a deliberate scope cut, not an oversight.

**Lands in:** `store/postgres/notifications.go`, `httpapi/notifications.go`.

---

### A14. Package placement

PLAN.md's layering rule says infrastructure never imports a service package. A few placements in §5 break it or blur it:

| PLAN.md | Amended | Why |
|---|---|---|
| SQL in `worker/claim.go`, `worker/results.go` | `store/postgres/claim.go`, `outcomes.go` | All SQL lives in the store; `worker` only declares the interface |
| `channel/sms/segments.go`, used by the template preview | `internal/smsenc` (leaf, pure) | `template` would otherwise import a provider package |
| `channel/sms/phone.go`, used by dispatch and httpapi | `internal/phone` (leaf, pure) | Same reason |
| `tracking/` holds HTTP handlers | `tracking/` is pure (tokens, link rewrite, pixel bytes); handlers live in `httpapi/tracking.go` and call `receipts` | One place for HTTP; `tracking` is importable by the email builder without pulling in a store |
| `channels.Build` helper package | `cmd/worker/senders.go` | Only `cmd/*` knows concrete types (§24.1 rule 4) |
| Migrations run by `cmd/api` | `cmd/migrate`, a one-shot compose service; `api` and `worker` wait for it with `service_completed_successfully` | Two API replicas shouldn't race migrations, and the API shouldn't need DDL privileges |
| "Write every §24.3 interface on Day 1" | Each service package's first file is `ports.go`, written first, on the day that package is built | Same principle (interface before implementation) without Day-1 stubs for types that don't exist yet |

---

### A15. `pkg/client` is its own module

**Problem.** If `pkg/client` lives in the root module, the hotel repo's `go.mod` gets a `require` on the root module, and through it a graph that includes pgx, go-redis, testcontainers and the Prometheus client. Module graph pruning keeps them out of the build, but they still show up in `go.sum`, in dependency scanners, and in version conflicts.

**Fix.** `pkg/client/go.mod` (`module github.com/zeayush/notification-system-go/pkg/client`), **standard library only**. The root module requires it with a `replace => ./pkg/client` for local development. It's tagged separately (`pkg/client/v0.1.0`). The hotel contract test lives in the root module (`test/e2e`), because it needs to start the real server.

**Lands in:** `pkg/client/go.mod`, root `go.mod`, `test/e2e/` (Day 12).

---

### A16. HMAC tokens: purpose separation and key rotation

**Problem.** PLAN.md uses one token, `delivery_id ‖ HMAC(key, delivery_id)[:16]`, for the open pixel, the click redirect and the unsubscribe link. Anyone who has the pixel URL from an email (for example a mail log or a forwarded message) can unsubscribe the recipient. Rotating the key also invalidates every link in every email ever sent.

**Fix.**
- Token = `version(1 byte) ‖ kid(1 byte) ‖ purpose(1 byte) ‖ delivery_id(16 bytes) ‖ HMAC-SHA256(key[kid], version‖kid‖purpose‖delivery_id)[:16]`, base64url. That's 35 bytes, about 47 characters.
- Purposes: `open`, `click`, `unsubscribe`, `push_receipt`. A token made for one purpose fails verification for any other.
- Config holds `TRACKING_KEYS` (`kid:base64,...`) and `TRACKING_ACTIVE_KID`. You sign with the active key and verify with any listed key. Rotation means: add the new key, switch the active kid, and remove the old key after the retention window.
- Compare with `hmac.Equal`, never `==` or `bytes.Equal`.

**Lands in:** `tracking/signer.go`, config.

---

### A17. HTTP server hardening

- `http.Server{ReadHeaderTimeout: 5s, ReadTimeout: 10s, WriteTimeout: 15s, IdleTimeout: 60s, MaxHeaderBytes: 16 KB}`. Without `ReadHeaderTimeout`, a client that sends headers byte by byte holds a connection for ever (Slowloris). `gosec` rule G112, run through golangci-lint, flags it.
- PLAN.md's `timeout(5s)` middleware should **not** be `http.TimeoutHandler`. It buffers the whole response and hides the handler's own errors. Use `context.WithTimeout` on the request context. Handlers, the store and Redis already respect the context.
- Graceful shutdown: on `SIGTERM`, flip `/readyz` to `503`, wait `SHUTDOWN_DRAIN` (default 5 s) so the load balancer stops sending traffic, then `srv.Shutdown(ctx)` with a 20-second deadline.

**Lands in:** `httpapi/server.go`, `httpapi/middleware.go`, `cmd/api`.

---

### A18. Replace `Terminal()` with `Active()` and `Settled()`

PLAN.md defines `Terminal()` as "FAILED, SKIPPED, EXPIRED, CANCELLED (and SENT+ once retries end)". The parenthetical makes it depend on context, so callers can't use it reliably.

- `Active()`: `SCHEDULED`, `PENDING`, `SENDING`, `RETRY`. The system still owes work on this delivery.
- `Settled()`: `!Active()`. Used by broadcast completion and the invariant checks.
- `Rank()`: unchanged. A test asserts that Go and SQL agree for every status.

**Lands in:** `domain/status.go`.

---

### A19. Planning a broadcast is one transaction

PLAN.md's planner sets `PLANNING`, computes chunk boundaries, inserts chunks, sets `FANNING_OUT`, and then `XADD`s. A crash midway leaves the broadcast stuck in `PLANNING`, and nothing reclaims it.

**Fix.** Claim the `ACCEPTED` row `FOR UPDATE SKIP LOCKED`, compute every boundary (one window-function query, see `internal/fanout/planner.go`), insert every chunk and set `FANNING_OUT` — **all in one transaction**. A crash rolls everything back, the row is `ACCEPTED` again, and another planner picks it up. The `PLANNING` state is never visible to anyone, so it's removed. The `XADD q:fanout` happens after the commit, and A4's R6 repairs a crash between the two.

The state machine becomes `ACCEPTED → FANNING_OUT → DISPATCHED → COMPLETED`, plus `CANCELLING → CANCELLED`.

**Lands in:** `fanout/planner.go`, `store/postgres/broadcasts.go`, `domain/status.go`.

---

### A20. Optional template variables

**Problem.** PLAN §12 renders with `Option("missingkey=error")` and also offers a `default` function. With `missingkey=error`, evaluating `.coupon_code` on a map that lacks the key fails **before** `default` is called, so `{{default "none" .coupon_code}}` can never work. The only way to have an optional field is to omit `missingkey=error`, which turns every typo into a silent `<no value>` in a customer's inbox.

**Fix.**
- `template_versions` gains `optional_vars TEXT[] NOT NULL DEFAULT '{}'`.
- The validator (`internal/template/validate.go`) requires every top-level variable the template references to be in `required_vars ∪ optional_vars ∪ {user, meta}`, and warns about declared variables that are never referenced.
- Before executing, the renderer adds every missing optional var to the data map with a `nil` value. `missingkey=error` then fires only for names nobody declared, which the validator already rejected, so a render-time missing key means a bug in the validator.
- `user` and `meta` are reserved: a request whose `data` contains either key is rejected with `400`.

**Lands in:** `00001_schema.sql`, `template/validate.go`, `template/renderer.go`, `dispatch/command.go`.

---

### A21. Seed templates through the validator

**Problem.** PLAN §6 seeds the hotel's ten templates with an SQL migration. SQL can't run the template parser or the variable check, so a typo in a seeded template ships and is discovered when the first booking confirmation fails to render.

**Fix.** Seed templates are embedded files (`internal/template/seed/hotel/*.json` + `*.html`) loaded by `cmd/migrate` through `template.Admin.CreateVersion`, the same validated path the API uses. Seeding is idempotent: an existing template key is skipped. A unit test loads and validates every seed file, so a broken template fails CI, not a guest's booking.

**Lands in:** `template/seed`, `cmd/migrate`.

---

### A22. Receipts never advance a row the worker still owns

**Problem.** The rank guard lets a receipt move a delivery to any higher rank. `SENDING` has rank 2 and `DELIVERED` rank 4, so a receipt can move a row that is still `SENDING`. That happens in normal operation: a web-push device posts its `delivered` receipt within milliseconds, while the bulk result writer flushes every 100 ms.

**Failure scenario.**
1. A worker sends a push; FCM accepts; the outcome `SENT` sits in the writer's buffer.
2. The device posts `delivered`. The rank guard moves the row `SENDING → DELIVERED`.
3. The writer flushes `SENT … WHERE status = 'SENDING' AND attempts = 1`. It matches nothing, so `sent_at`, `provider` and `provider_msg_id` are never written, and the outcome is counted as stale.
4. A later MSG91 DLR for an SMS in the same state can't be matched by `provider_msg_id` at all.

A second, smaller hole: a carrier `failed` DLR arriving after a `delivered` one (out-of-order webhooks) would move `DELIVERED → FAILED`, because `FAILED` has rank 100.

**Fix.**
- Receipts only advance rows whose status is `SENT` or above (`SENT`, `DELIVERED`, `OPENED`, `CLICKED`). If the row is still `PENDING`, `SENDING` or `RETRY`, the receipt is **parked** in `pending_receipts` and the reconciler applies it once the worker's outcome lands. The event is appended immediately either way.
- `pending_receipts` gains `delivery_id UUID NULL`; `provider_msg_id` becomes nullable; a `CHECK` requires one of the two. Parked receipts keyed by delivery ID are matched by ID; DLRs that arrive before `provider_msg_id` is known are matched by `(provider, provider_msg_id)` as before.
- A receipt-driven `FAILED` is accepted only from `SENT`. After `DELIVERED`, a `failed` DLR is recorded as an event and doesn't change the status.

**Lands in:** `00001_schema.sql`, `store/postgres/receipts.go`, `receipts/service.go`, `receipts/reconciler.go`.

## Conventions

These rules apply to every file. The per-file entries don't repeat them, so review every PR against this page as well as against the entry. When a rule and convenience disagree, the rule wins; when a rule is wrong, change this page in its own PR.

### 1. Toolchain

- **Go 1.26** (`go 1.26.x` in `go.mod`, with the patch release: CI installs exactly that version, so bump it for standard library security fixes). It provides `testing/synctest` (fake time for whole goroutine trees), `sync.WaitGroup.Go`, `t.Context()`, `b.Loop()`, `omitzero` JSON tags, `http.Request.Pattern`, and `context.WithoutCancel`.
- **golangci-lint v2** with the config in 1.3. CI fails on any finding. No `//nolint` without a reason after it (`//nolint:gosec // token compared with hmac.Equal above`).
- `gofumpt` + `goimports` formatting (enforced by the linter config).
- Postgres 17 and Redis 7.4, pinned to the same image tags in compose and in testcontainers, so tests run against what you deploy.

### 2. Package design

1. **Layering** (PLAN.md §24.1, plus A14): `cmd` → drivers (`httpapi`, `worker`, `fanout`, `receipts`) → services (`dispatch`, `prefs`, `template`) → infra (`store/postgres`, `queue`, `provider`, `channel/*`) → `domain`. Leaves (`phone`, `smsenc`, `tracking`, `platform/*`) can be imported from anywhere above `domain`. An import that points upwards is a design bug, not a style nit.
2. **Interfaces are declared by the consumer**, in a file called `ports.go`, and contain only the methods that package calls. One concrete `*postgres.Store` satisfies many small interfaces. There is no `interfaces` package and no interface with a single implementation "for mocking". Postgres and Redis are tested for real (§7).
3. **Accept interfaces, return concrete types.** Constructors are `New(...) *T`. Return an interface only when there are several implementations chosen at run time (`provider.Sender`).
4. **No package-level mutable state.** No `init()` that registers anything; no global logger, metrics, clock or random source. Everything is passed in.
5. **Small packages with names that say what they hold.** Never `util`, `common`, `helpers`, `models`. Avoid stutter: `queue.Queue` and `template.Renderer` are fine, `queue.QueueItem` is not.
6. **Domain types carry no tags.** JSON tags exist only on DTOs in `httpapi` and `pkg/client`; `db` tags don't exist at all (scan explicitly).
7. **Unexported by default.** Export only what another package actually calls. Every exported identifier has a doc comment that starts with its name and says what it guarantees, not what it is.

### 3. Errors

- **Wrap with what you were doing**, lower case, no "failed to": `fmt.Errorf("claim batch of %d: %w", len(ids), err)`. The chain then reads like a stack: `apply outcomes: insert events: ERROR: …`.
- **Handle an error once.** Either return it (wrapped) or log it and carry on; never both. Logging happens at the top of a request or loop iteration, by the code that decides what happens next.
- **Sentinel errors** (`domain.ErrNotFound`) for conditions callers branch on; **typed errors** (`*domain.ValidationError`, `*provider.Error`) when the caller needs data from them. Check with `errors.Is` / `errors.As`, never by string, except `NOGROUP` from Redis (A5), which is documented at its single use.
- The store translates driver errors (`pgx.ErrNoRows`, unique violations) into domain errors in **one** function (`store/postgres/errors.go`). No `pgconn` import outside the store.
- `panic` only for programmer errors that can't happen with valid wiring (a nil dependency in a constructor). The HTTP recover middleware and `run.Every` turn a panic into a logged error and a metric, never a crash loop.

### 4. Context and concurrency

- `ctx context.Context` is the first parameter of anything that does I/O or can block. It is never stored in a struct.
- **Every goroutine has an owner** that waits for it: an `errgroup.Group` or a `sync.WaitGroup` in the type that started it. `go func()` without an owner is rejected in review.
- **Channels are closed by the sender**, exactly once, and only when the sender knows no more values come. Receivers `range` over them.
- **Every buffer is bounded.** Channels have a capacity tied to a config value; in-memory batches have a max size; reads from Redis are limited by a semaphore. Name the bound in a comment if it isn't obvious.
- Every blocking `select` has a `case <-ctx.Done()`.
- Provider calls that are already on the wire run with `context.WithoutCancel(ctx)` + their own timeout, so `SIGTERM` doesn't turn a sent message into an ambiguous one (PLAN.md §24.6).
- Mutexes protect fields, not code. Put the mutex directly above the fields it guards, and keep critical sections free of I/O.
- Run every test with `-race`. A data race is a failed build.

### 5. Logging, metrics, PII

- `log/slog`, JSON handler in compose, text handler for `make run`. The logger is injected; `slog.Default()` is set once in `main` for third-party libraries only.
- **Attribute keys are constants** in `platform/logging` (`logging.KeyDeliveryID = "delivery_id"`), so dashboards and grep don't drift.
- **Addresses are never logged raw.** `domain.EmailAddress` and `domain.Phone` don't exist as types; instead `logging.Email(s)` and `logging.Phone(s)` return `slog.Attr`s with masked values (`a***@example.com`, `+9198******78`). Secrets in config use a `config.Secret` type whose `String()` and `LogValue()` return `[redacted]`.
- Log levels: `Debug` per message (off in compose), `Info` per state change of the process or a broadcast, `Warn` for recoverable degradation (Redis down, breaker open), `Error` for anything that needs a human.
- **Metrics** are defined in the package that records them (`worker/metrics.go`), constructed from a `prometheus.Registerer`, and recorded through methods (`m.observeSend(ch, provider, err, d)`), never through raw `With(...)` calls scattered in logic. Label values are bounded sets: channel, priority, provider, result, route **pattern** (`r.Pattern`, never the raw path).

### 6. SQL and Redis

- All SQL is in `internal/store/postgres`, as a `const` next to the single method that runs it. The comment above names the index the query is meant to use. That's the review hook: when you change a query, check the comment.
- Hand-written SQL with pgx, no ORM and no sqlc. The interesting queries (`unnest` batches, data-modifying CTEs, rank guards) are exactly what code generators handle worst, and writing them is the point of the project.
- Batch writes use `unnest($1::uuid[], $2::text[], …)`, one round trip per batch. Never loop single-row `INSERT`s.
- Every multi-statement change runs in one transaction via `store.WithTx` / `pgx.BeginFunc`. No transaction is held open across a network call to a provider.
- Timestamps compared in SQL use `now()` (A11). Go computes only future times.
- Redis: only keys from the catalogue in PLAN.md §24.9 (plus `q:epoch`, A3). A new key needs a catalogue entry in the same PR. Pipelines for multi-key writes; Lua only where atomicity is required (the mover).

### 7. Tests

| Layer | How | Speed |
|---|---|---|
| Pure logic (`domain`, `prefs`, `policy`, `smsenc`, `tracking`, `template`) | Table tests, `t.Parallel()`, no I/O. Fuzz tests for parsers and tokens | ms |
| Store and queue | **Real Postgres and Redis** via testcontainers, one container per package (`TestMain`), one fresh database per test cloned from a migrated template database | ~50 ms per test |
| Providers | `httptest.Server` scripted with recorded real responses (`testdata/*.json`) | ms |
| Time-dependent loops (breaker, mover, sweeper cadence, writer flush timer) | `testing/synctest` bubbles, or the injected `clock.Manual` | ms |
| End to end | `test/e2e`, build tag `e2e`, against `docker compose` with sink providers | minutes |

Rules:

- Test names describe behaviour: `TestClaimBatch_SkipsRowsWithLiveLease`, not `TestClaimBatch2`.
- Each test sets up exactly the rows it needs through small builder helpers (`pgtest.InsertDelivery(t, db, pgtest.Delivery{Status: "RETRY"})`), never a shared fixture file that every test depends on.
- Assert on **observable state**: rows, stream lengths, sink ledger. Not on which internal method was called.
- `go test -race -shuffle=on -count=1 ./...` is the CI command. A test that fails under shuffle has hidden shared state.
- Golden files (`testdata/*.golden`, regenerated with `-update`) for rendered templates and MIME output.

### 8. HTTP

- Go 1.22+ `ServeMux` patterns (`POST /v1/notifications`, `GET /v1/notifications/{id}`); no router library.
- Decode with `DisallowUnknownFields` and a size limit; reject trailing data after the JSON value.
- One error envelope: `{"code": "...", "message": "...", "request_id": "..."}`, produced only by `writeError`.
- DTO → command conversion (`req.toCommand()`) does syntactic validation; services do semantic validation. A handler is under 30 lines; if it's longer, logic is leaking into the driver.

### 9. Configuration

- Read once in `main` into a typed `config.Config`, validated with every error reported at once (`errors.Join`), then split into sub-configs (`cfg.SMTP`, `cfg.Breaker`) passed to the packages that need them. No package reads `os.Getenv`.
- Every knob has a default that works with `docker compose up`, except secrets, which are required and fail start-up loudly.

### 10. Review checklist (paste into every PR description)

```
- [ ] Imports point down the layer diagram (Conventions §2.1)
- [ ] Every goroutine has an owner; every channel has one closer; every buffer is bounded
- [ ] Errors wrapped once with context; no log-and-return
- [ ] Every SQL statement names its index; batch writes use unnest
- [ ] No address or secret in logs, events or error messages
- [ ] Tests cover the failure paths listed in the entry, under -race
- [ ] Amendment tags (A1…A19) honoured where the entry lists them
- [ ] Exported identifiers documented; nothing exported that isn't used outside
```

### 11. Definition of done for an entry

1. It compiles, and `golangci-lint run` is clean.
2. The tests listed in the entry exist and pass with `-race -shuffle=on`.
3. Exported identifiers have doc comments.
4. The entry's **Gotchas** are either handled in code or covered by a test.
5. No `TODO` without a linked issue or a pointer to the later entry that resolves it (`// TODO(chunker.go): honour CANCELLING`).

---

# Files

## Repository root

Build and tooling files. Each later entry assumes these exist.

### `go.mod`

**Built:** Day 1

**Purpose:** module identity and the dependency allow-list.

```
module github.com/zeayush/notification-system-go

go 1.26.12   // the current patch release; bump it for security fixes

require (
    github.com/jackc/pgx/v5
    github.com/redis/go-redis/v9
    github.com/pressly/goose/v3
    github.com/google/uuid
    github.com/prometheus/client_golang
    golang.org/x/sync          // errgroup, semaphore
    github.com/testcontainers/testcontainers-go           // + modules/postgres, modules/redis
)
```

Add the rest **on the day that first needs them**, so every dependency arrives in a PR that justifies it: `x/oauth2` (Day 6), `x/net/html` (Day 5; the email channel uses the standard library's `net/smtp` instead of `go-mail`, see `internal/channel/email/mime.go`), `nyaruka/phonenumbers` (`internal/phone/phone.go`), `x/time/rate` (Day 7), `emersion/go-smtp` (`cmd/sink/`).

**Gotchas:** run `go mod tidy` in CI and fail if it changes anything. That catches a missing or unused dependency.

**Learn:** minimal version selection and module graph pruning. Read `go help modules` and the "Module graph pruning" section of the Go modules reference. It's also why `pkg/client` becomes its own module (A15).

### `Makefile`

**Built:** Day 1

**Purpose:** the single entry point for every workflow, so the README and CI never use raw commands.

Targets (each a one-liner that calls `go`, `docker compose` or a script):

| Target | Does |
|---|---|
| `up` / `down` / `logs` | `docker compose -f deploy/docker-compose.yml …` |
| `migrate` | `go run ./cmd/migrate` against `$DATABASE_URL` |
| `run-api` / `run-worker` / `run-sink` | `go run ./cmd/<x>` with `.env` loaded |
| `test` | `go test -race -shuffle=on -count=1 ./...` (starts containers) |
| `test-unit` | Same with `-short`; integration tests call `testutil.Integration(t)`, which skips under `-short` |
| `lint` | `golangci-lint run` |
| `e2e` | compose with the `bench` profile, then `go test -tags e2e ./test/e2e/...` |
| `seed` / `loadgen` / `bench` | Day 10 |
| `demo`, `demo-failover`, `demo-broadcast`, `demo-redis-loss`, `demo-unsubscribe` | `scripts/demo-*.sh` |
| `key` | Prints a fresh `nsk_…` key and its hash (handy for `.env`) |

**Gotchas:** declare every target `.PHONY`. Make the default target `help`, which prints the targets with their `##` comments, so `make` with no argument never does something destructive.

### `.golangci.yml`

**Built:** Day 1

**Purpose:** the conventions in the Conventions section, enforced by a machine.

golangci-lint **v2** config. Enable on top of the defaults: `errorlint` (wrapping and `errors.Is`), `wrapcheck` limited to the store and queue packages, `contextcheck`, `noctx` (HTTP requests without a context), `bodyclose`, `sqlclosecheck` / `rowserrcheck`, `gosec`, `revive` (exported doc comments), `nilerr`, `exhaustive` (switches over `Status`, `Channel`, `Kind`), `gocritic`, `misspell`, `unparam`, `usestdlibvars`, `depguard`.

`depguard` encodes the layering rules from Conventions §2.1. For example:
- `internal/domain` may import only the standard library and `github.com/google/uuid`.
- Nothing outside `internal/store/postgres` and `internal/platform/pg` may import `github.com/jackc/pgx/v5/pgconn`.
- Nothing outside `cmd/` may import `internal/channel/...` except `internal/worker` tests.

**Learn:** turning architectural rules into lint rules is how a codebase keeps its shape after the person who designed it stops reviewing every PR. `exhaustive` alone catches the classic bug of adding a new `Status` and forgetting one `switch`.

### `.env.example`

**Built:** Day 1

**Purpose:** documents every variable from `config`, with the compose defaults, and marks the required ones. Real secrets go in `.env`, which `.gitignore` already excludes.

Group it by component with a comment per group (core, Postgres, Redis, worker pools, retry, fan-out, tracking, FCM, SMTP, SMS, breaker). Generate `TRACKING_KEYS` with `openssl rand -base64 32` and document that in a comment.

### `Dockerfile` + `.dockerignore`

**Built:** Day 1

**Purpose:** one multi-stage build that produces every binary.

```dockerfile
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY pkg/client/go.mod pkg/client/   # nested module (A15)
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG CMD
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/app ./cmd/${CMD}

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
```

Compose builds it with `args: {CMD: api}` (or `worker`, `migrate`, `sink`, …).

`.dockerignore`: `.git`, `docs`, `**/*_test.go`, `**/testdata`, `.env`, `deploy/grafana`.

**Gotchas:** distroless has no shell, so compose healthchecks for `api` must hit HTTP through a tiny `/app healthcheck` subcommand (implemented in `cmd/api`, `cmd/api/main.go`), not `curl`.

### `.github/workflows/ci.yml`

**Built:** Day 12

| Job | Steps |
|---|---|
| `lint` | `actions/setup-go` (from `go.mod`), `golangci/golangci-lint-action` (v2 config), `go mod tidy && git diff --exit-code` for both modules |
| `unit` | `go test -short -race -shuffle=on ./...` |
| `integration` | `go test -race -shuffle=on -count=1 ./...` (GitHub's Ubuntu runners have Docker, so testcontainers works) |
| `client` | `cd pkg/client && go test -race ./...` with `GOFLAGS=-mod=mod` and **no** replace: proves the module builds standalone |
| `vuln` | `govulncheck ./...` |
| `e2e` | On `main` and nightly only: `make e2e`, upload compose logs on failure |

Cache the module and build caches (`setup-go` does it by default). Add `concurrency: {group: ci-${{ github.ref }}, cancel-in-progress: true}` so a new push cancels the previous run.

**Release:** tag `v0.1.0` for the service and `pkg/client/v0.1.0` for the SDK (nested modules are tagged with their directory prefix). Request the pkg.go.dev page once by visiting it.

### `README.md`

**Built:** Day 13

Write it for an engineer deciding in two minutes whether this project is serious. Sections:

1. **One paragraph and the demo GIF** (phone buzz + SMS + email from one `curl`).
2. **Architecture**: the diagram from PLAN §3 and the sentence "Postgres is the source of truth; Redis is a disposable index of due work."
3. **Guarantees, honestly**: the table from PLAN §2, each row linked to the test or demo that proves it (see the evidence map below). Include the measured duplicate count from `demo-redis-loss` and the explanation (A1's `stale_outcome` events, ambiguous timeouts, failover after a timeout).
4. **Numbers**: the benchmark matrix (PLAN §19) with the hardware it ran on, and the OTP p99 with isolation on and off.
5. **Run it**: `make up`, `make demo`, prerequisites from PLAN §1.
6. **Design notes**: link to PLAN.md, this folder, and especially [Design changes](#design-changes-to-planmd). "Here are the bugs I found in my own design before writing it" is a stronger signal than a design without visible bugs.
7. **Limitations**: one global user namespace (A13); push "delivered" is device-reported and best effort; a push delivery counts as sent if one device accepted; breaker state per process; MSG91 runs against a fake; quiet hours and frequency caps not built (if cut).

**Evidence map** (put it in the README, keep it true):

| Guarantee (PLAN §2) | Evidence |
|---|---|
| Accepted request never lost | `TestRedisWipe` (`internal/worker/integration_test.go`), `demo-redis-loss`, `invariants.sql`, cross-check "missing = 0" |
| Client retry doesn't duplicate | `service_test.go` concurrent duplicates + replay after expiry (`internal/dispatch/service.go`) |
| One row per notification × user × channel | Unique constraint; `invariants.sql` check 1; `TestChunkCrashAfterCommit` (`internal/fanout/integration_test.go`) |
| One sender at a time | `claim_test.go` concurrent claim; `TestStaleOutcomeIsFenced` (A1) |
| At least once, duplicates measured | Cross-check duplicates + `stale_outcome` count |
| OTP not stuck behind a broadcast | `loadgen` OTP p99, isolation on vs off |
| SMS outage doesn't stop SMS | `demo-failover`; `failover_test.go`; `breaker_test.go` |
| Opted-out users never receive | `TestUnsubscribeMidBroadcast`; `invariants.sql` opt-out check |
| Receipt status never goes backwards | `receipts_test.go` (incl. A22 parking) |

## `cmd/`: binaries

Wiring only (PLAN §24.1): read config, construct concrete types, run. No business logic lives here, and only `cmd/*` knows concrete types.

### `cmd/migrate/main.go`

**Built:** Day 1

**Purpose:** schema migration + bootstrap admin client, as a one-shot job. **(A14)**

1. `config.Load(os.Getenv)` (only the PG and bootstrap parts are needed).
2. `goose.SetBaseFS(migrations.FS)`, `goose.SetDialect("postgres")`, `goose.UpContext(ctx, db, ".")`. Use goose's Postgres session locker so two concurrent runs serialise instead of racing.
3. If `ADMIN_BOOTSTRAP_KEY` is set and `HasAdminClient` is false: create client `admin` with scopes `{send, admin}` and the **hash** of that key. If it's not set and no admin exists: generate a key, print it **once** to stdout with a warning, and create the client.
4. Seed templates (A21): `template.Seed(ctx, admin, seed.Hotel)` (`internal/template/seed/seed.go`). It skips keys that already exist, so the job is safe to re-run.
5. Exit 0.

**Gotchas:** goose needs a `*sql.DB`; use `stdlib.OpenDBFromPool` from pgx so you don't open a second driver.

### `cmd/api/main.go`

**Built:** Day 1

**Purpose:** wiring only (PLAN §24.1). Grows each day as services are added.

```go
func main() { os.Exit(run()) }

func run() int {
    cfg, err := config.Load(os.Getenv)            // print all errors, return 2
    log := logging.New(os.Stdout, cfg.LogFormat, cfg.LogLevel)
    ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
    defer stop()
    pool, err := pg.Open(ctx, cfg.PG)             // fatal
    rdb, rerr := redisx.Open(ctx, cfg.RedisURL)   // non-fatal: log Warn, keep going
    st := postgres.New(pool, ids.V7{})
    reg := prometheus.NewRegistry()
    srv := httpapi.New(cfg.HTTPAddr, httpapi.Deps{ /* … */ })
    if err := srv.Run(ctx, cfg.ShutdownDrain); err != nil { log.Error(...); return 1 }
    return 0
}
```

Also handle `os.Args[1] == "healthcheck"`: GET `http://127.0.0.1:$PORT/healthz`, exit 0/1, for the distroless compose healthcheck (`Dockerfile`).

**Gotchas:** `run() int` instead of `log.Fatal` inside `main`, so deferred cleanups (`pool.Close()`, `stop()`) actually run.

**Done-when check for Day 1:**

```bash
make up && make migrate            # prints the admin key once
export KEY=nsk_...
curl -sS -X PUT localhost:8080/v1/users/guest_42 -H "Authorization: Bearer $KEY" \
     -d '{"name":"Asha","email":"Asha@Example.com","phone":"+919812345678"}'
curl -sS -X PUT localhost:8080/v1/users/guest_42/preferences -H "Authorization: Bearer $KEY" \
     -d '{"marketing":{"sms":true}}'
curl -sS localhost:8080/v1/users/guest_42/preferences -H "Authorization: Bearer $KEY"
```

### `cmd/sink/`

**Built:** Day 4 (grows on Days 5–7)

**Purpose:** a fake FCM, MSG91, Twilio and SMTP server with failure knobs and a ledger of what it received (PLAN §3). The benchmarks and the chaos demos rely on its ledger for the "0 lost, N duplicates" claim.

| File | Contents |
|---|---|
| `main.go` | Flags: HTTP addr, SMTP addr, callback base URL, Twilio auth token (to sign callbacks); starts both servers |
| `ledger.go` | `map[deliveryID]count` behind a mutex; `GET /ledger/summary` → `{received, unique, duplicates}`; `GET /ledger/export` → CSV `delivery_id,count`; `POST /ledger/reset` |
| `knobs.go` | `POST /knobs/{provider}` `{latency_ms, error_rate, error_status}`; applied per request with `math/rand/v2` |
| `generic.go` | `POST /generic/{channel}` for the sink sender (`internal/channel/sinksender/sender.go`) |
| `fcm.go` | Day 6: `POST /v1/projects/{p}/messages:send`; tokens starting `dead-` → 404 `UNREGISTERED` (FCM error JSON shape); delivery ID from `message.data.delivery_id` |
| `msg91.go` | Day 7: `POST /api/v5/flow`; returns `{"type":"success","message":"<request id>"}`; after `dlr_delay_ms` posts a DLR to the API's webhook. `dlr_delay_ms=0` reproduces the receipt race (PLAN §24.8 E) |
| `twilio.go` | Day 7: `POST /2010-04-01/Accounts/{sid}/Messages.json` → 201 `{"sid":"SM…"}`; posts a signed status callback to the `StatusCallback` URL |
| `smtp.go` | Day 5: `emersion/go-smtp` backend; delivery ID from the `Message-ID` header; recipients containing `bounce` → `550`; knob for `421` |

Build the endpoints on the days that need them; `generic.go` and the ledger come on Day 4.

**Gotchas:** the ledger is the evidence for the blog's numbers, so be precise about what it counts: only requests the sink answered with **success**. A request it rejected through a knob wasn't delivered, and counting it would hide lost messages. Write that rule in the ledger's doc comment.

### `cmd/worker/main.go` + `cmd/worker/senders.go`

**Built:** Day 4, extended Day 7

#### Day 4: first version (sink sender for every channel)

**Purpose:** wiring (PLAN §24.13), with the amendments.

`main.go` follows PLAN §24.13, with these differences:
- `q.EnsureGroups` at start (A5 also recreates them lazily).
- The mover role runs `q.RunMover(ctx, 250ms, 500)`.
- Each pool gets a `Processor` with `builders` from `senders.go` and `meta` = a no-op `MetaFunc` until Day 5.
- Shutdown: `ctx` cancelled by the signal → `g.Wait()` with a 25-second ceiling (`time.AfterFunc` that logs and exits 1 if exceeded).
- Serves `/metrics` and `/healthz` on `METRICS_ADDR`.

`senders.go`:

```go
// buildSenders returns one fully decorated Sender per channel (PLAN §24.5 composition).
func buildSenders(cfg config.Config, deps deps) (map[domain.Channel]provider.Sender, error)
func buildBuilders(cfg config.Config, deps deps) map[domain.Channel]worker.Builder
```

On Day 4 every channel maps to `sinksender.New(...)` and `worker.BaseBuilder`. Days 5–7 replace one channel each, and Day 7 adds the breaker, chaos and rate-limit middlewares.

#### Day 7: full provider chains

Replace the SMS sink sender with the real chain (PLAN §24.5), and wrap push and email chains in breaker + chaos too:

```go
msg91 := provider.Chain(sms.NewMSG91(cfg.SMS.MSG91, hc),
    provider.RateLimit(cfg.SMS.MSG91.RPS, 10),
    provider.Chaos(chaosSrc, time.Second, rand.Float64, m),
    provider.Breaker(cfg.Breaker, clock.Real{}, m))
twilio := provider.Chain(sms.NewTwilio(cfg.SMS.Twilio, hc), /* same three */)
senders[domain.ChannelSMS] = sms.NewFailover(msg91, twilio, m)
```

`SMS_PRIMARY` / `SMS_SECONDARY` choose among `msg91`, `twilio` and `sink` (PLAN §17), so the bench profile can route everything to the sink sender.

**Done-when check for Day 7 (`scripts/demo-failover.sh`, finished on Day 11):**

```bash
curl -X POST localhost:8080/admin/chaos/msg91 -H "Authorization: Bearer $KEY" -d '{"error_rate":1}'
for i in $(seq 30); do curl … send an OTP over sms with idempotency key otp-$i …; done
# logs: failover events; GET /v1/notifications/{id}: provider = twilio
curl localhost:9090/metrics | grep notif_breaker_state   # msg91 → 2 (open)
curl -X POST localhost:8080/admin/chaos/msg91 -H "Authorization: Bearer $KEY" -d '{"error_rate":0}'
# ~30 s later: half-open probe succeeds → 0 (closed); new SMS go through msg91 again
```

### `cmd/seed/main.go`

**Built:** Day 10

**Purpose:** load 1M realistic users fast and reproducibly (PLAN §19 `demo-broadcast`).

Flags: `--users 1000000`, `--seed 42`, `--truncate`, `--batch 50000`.

**Implementation:**
1. A deterministic generator (`math/rand/v2` with `rand.NewPCG(seed, seed)`): the same seed gives the same data, so benchmark runs are comparable.
2. Mix (make each a flag so you can test edge distributions):
   - 85% have an email, 60% a phone, 30% one or two devices; 1% of device tokens start with `dead-` (the sink returns `UNREGISTERED`, exercising token invalidation at scale).
   - 10% opted out of marketing email, 3% of marketing push; 1% of emails suppressed.
   - `attrs`: `city` from 8 cities with a skewed distribution, `tier` from gold/silver/basic.
3. `pgx.CopyFrom` for `users` (**omit `seq`**: it's an identity column), then `devices`, `user_preferences`, `suppressions`, each streamed with a `pgx.CopyFromFunc` source so memory stays flat.
4. After loading: `VACUUM (ANALYZE) users, devices, user_preferences`. The `ANALYZE` gives the planner real statistics; the `VACUUM` sets the visibility map, which is what lets the boundaries query (`internal/fanout/planner.go`) be an **index-only** scan. Skip it and the first broadcast after seeding reads the whole heap.

**Gotchas:** `COPY` fails the whole batch on one bad row. Validate in the generator, not in the database.

**Learn:** why `COPY` is an order of magnitude faster than batched `INSERT`s (one statement, a streamed binary protocol, no per-row parse/plan), and why the fan-out still uses `INSERT … unnest … ON CONFLICT` (`internal/store/postgres/broadcasts.go`).

### `cmd/loadgen/`

**Built:** Day 10

**Purpose:** transactional load and the OTP latency probe (PLAN §19).

| File | Contents |
|---|---|
| `main.go` | Subcommands `rps` and `otp-probe`; flags for rate, duration, concurrency cap, API URL, key |
| `rps.go` | **Open-loop** load at a fixed arrival rate |
| `probe.go` | One OTP every 200 ms to a dedicated probe user; measures accept latency and end-to-end latency |
| `report.go` | Percentiles (p50/p90/p99/p99.9/max) and a CSV per run for the blog's charts |

**Open loop, not closed loop.** A closed-loop generator (N goroutines, each sending the next request when the previous returns) slows down exactly when the server does, so it under-reports latency in the moments that matter. This is *coordinated omission*. Schedule requests at fixed intended times, run each in its own goroutine (bounded by a semaphore that **counts** drops instead of blocking), and measure latency from the **intended** start time, not the actual one.

**End-to-end latency for the probe:** the sink records the first-received time per delivery ID (`GET /ledger/{id}` on the sink). The probe subtracts its send time. That measures what the OTP user experiences: API + queue + worker + provider.

**Output:** the same OTP percentiles **at idle** and **during** a 1M broadcast, side by side (PLAN §19, the blog's priority-isolation chart). Run it again with isolation disabled (see the runbook at the end).

**Tests:** `report_test.go` (percentiles on a known distribution); the scheduler's intended-time math in a `synctest` bubble.

**Learn:** Gil Tene's talk *How NOT to Measure Latency*. It's the origin of the coordinated-omission term, and it'll change how you read every benchmark.

**Deviation (as built, Day 10):**
- `cmd/seed`:
  - It adds `--prefix seed_` and refuses to load over an existing prefix without `--truncate`.
  - Opt-outs apply to `--optout-category` (`marketing`).
  - Each batch is one transaction of four COPYs.
  - Each user comes from its own generator seeded with `(seed, splitmix64(i))`, so every table regenerates the same users without holding them in memory.
- `cmd/loadgen`:
  - The probe defaults to **email** with `hold_expiring`, high priority. It must share a channel with the broadcast, which is email + push; SMS would be rate limited and isolated anyway.
  - The sink's ledger gained `GET /ledger/{id}` with `first_received_at`.
  - Results go to `<out>/<label>.csv` and `.json`.
  - The scheduler is `openLoop.run`, tested in `synctest`.

## `internal/domain/`: pure types

No I/O, no `context`, no JSON tags; standard library and `uuid` only (enforced by `depguard`). Every other package speaks these types.

### `internal/domain/channel.go`

**Built:** Day 1

**Purpose:** the channel and priority enums.

```go
type Channel string

const (
    ChannelPush     Channel = "push"
    ChannelEmail    Channel = "email"
    ChannelSMS      Channel = "sms"
    ChannelWhatsApp Channel = "whatsapp" // accepted by the API, always SKIPPED (PLAN §0)
)

func ParseChannel(s string) (Channel, error)  // returns *ValidationError on unknown
func (c Channel) Deliverable() bool           // push, email, sms
func DeliverableChannels() []Channel          // fresh slice each call: no shared mutable global

type Priority string

const (
    PriorityHigh Priority = "high"
    PriorityBulk Priority = "bulk"
)

func ParsePriority(s string) (Priority, error) // "" → PriorityHigh
```

**Gotchas:** don't make `DeliverableChannels` a package `var` slice; a caller that appends to it mutates everyone's copy.

**Tests:** `channel_test.go`, round-trip parse of every constant, unknown input, the empty-priority default.

### `internal/domain/status.go`

**Built:** Day 1

**Purpose:** the delivery and notification state machines (PLAN §4, amended by A2, A18, A19).

```go
type Status string

const (
    StatusScheduled Status = "SCHEDULED"
    StatusPending   Status = "PENDING"
    StatusSending   Status = "SENDING"
    StatusRetry     Status = "RETRY"
    StatusSent      Status = "SENT"
    StatusDelivered Status = "DELIVERED"
    StatusOpened    Status = "OPENED"
    StatusClicked   Status = "CLICKED"
    StatusFailed    Status = "FAILED"
    StatusSkipped   Status = "SKIPPED"
    StatusExpired   Status = "EXPIRED"
    StatusCancelled Status = "CANCELLED"
)

// Rank orders statuses for receipt updates. It must equal SQL delivery_rank().
func (s Status) Rank() int
// Active reports whether the system still owes work on the delivery. (A18)
func (s Status) Active() bool  // SCHEDULED, PENDING, SENDING, RETRY
func (s Status) Settled() bool // !Active()
// Receipt reports whether s can be set by a receipt (DELIVERED, OPENED, CLICKED, FAILED).
func (s Status) Receipt() bool

type NotificationStatus string

const (
    NotificationAccepted   NotificationStatus = "ACCEPTED"
    NotificationFanningOut NotificationStatus = "FANNING_OUT" // A19: no PLANNING
    NotificationDispatched NotificationStatus = "DISPATCHED"
    NotificationCompleted  NotificationStatus = "COMPLETED"
    NotificationCancelling NotificationStatus = "CANCELLING"
    NotificationCancelled  NotificationStatus = "CANCELLED"
)
```

**Implementation:** implement `Rank` as a `switch` (the `exhaustive` linter then forces you to handle new statuses), with `FAILED`, `SKIPPED`, `EXPIRED` and `CANCELLED` at 100, exactly as the SQL function.

**Gotchas:** the rank of `RETRY` equals `PENDING` (1). A receipt never moves a row into or out of `RETRY`; only workers do, with explicit `WHERE status = …` predicates.

**Tests:** `status_test.go`.
- Every constant has a rank, and `Active`/`Settled` partition the set.
- `TestRankMatchesSQL` is an **integration** test (it lives in `store/postgres`, `internal/store/postgres/store.go`) that runs `SELECT delivery_rank($1)` for every status and compares. Put a comment here pointing to it.

**Learn:** encoding a state machine as data (ranks and predicates) instead of scattering `if` chains. Compare with the explicit transition table you'll write for workers in 4.12.

### `internal/domain/reasons.go` + `internal/domain/events.go`

**Built:** Day 1

**Purpose:** the enums that end up in `deliveries.skip_reason` and `delivery_events.type`.

```go
type SkipReason string // opted_out | no_address | no_device | suppressed | unsupported_channel |
                       // no_template | invalid_address | frequency_cap

type EventType string  // sent | attempt_failed | retry_scheduled | failed | skipped | delivered |
                       // opened | clicked | unsubscribed | expired | cancelled | failover |
                       // token_invalidated | stale_outcome (A1)

type Event struct {
    DeliveryID uuid.UUID
    Type       EventType
    Provider   string
    Meta       map[string]any // never an address (A12)
    At         time.Time
}
```

One file per enum keeps diffs readable when you add a value.

### `internal/domain/user.go`

**Built:** Day 1

```go
type User struct {
    ID, Name, Email, PhoneE164, Locale, Timezone string
    Attrs map[string]string
}

type Platform string // android | ios | web

type Device struct {
    ID       uuid.UUID
    UserID   string
    Platform Platform
    Token    string
}

type Category struct {
    Name      string
    Mandatory bool // security: preferences cannot disable it
}
```

**Gotchas:** `Email` is stored lower-cased (suppressions match on `lower(email)`); normalise in the store's upsert, not in every caller.

### `internal/domain/notification.go`

**Built:** Day 1

```go
type NotificationType string // transactional | broadcast

type Notification struct {
    ID, ClientID      uuid.UUID
    Type              NotificationType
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

func (a Audience) Validate() error // exactly one of All / Attrs / UserIDs; ≤ 10k user IDs
```

### `internal/domain/delivery.go`

**Built:** Day 1

**Purpose:** the unit of work and the worker's result type. **(A1)**

```go
type Delivery struct {
    ID, NotificationID         uuid.UUID
    UserID                     string
    Channel                    Channel
    Priority                   Priority
    Status                     Status
    SkipReason                 SkipReason
    Address                    string     // email / E.164 snapshot; empty for push
    Attempts, MaxAttempts      int
    NextAttemptAt              time.Time  // not-before for SCHEDULED/PENDING/RETRY (A2)
    LockedUntil                *time.Time
    EnqueuedAt                 *time.Time
    CreatedAt                  time.Time
}

// ClaimedDelivery is everything a worker needs, loaded by one claim query (`internal/store/postgres/claim.go`).
type ClaimedDelivery struct {
    Delivery                   // Attempts is the value AFTER the claim's increment: the fencing token
    TemplateKey     string
    TemplateVersion int
    Category        string
    Mandatory       bool       // category is mandatory: no unsubscribe link (`internal/channel/email/builder.go`)
    Data            map[string]any
    ExpiresAt       *time.Time
    User            *User      // nil if the user was deleted after planning
    Allowed         bool       // current preference or mandatory category, evaluated at claim time
    Suppressed      bool
    Devices         []Device   // push only
    StreamID        string     // set by the pool, not the store
}

// Outcome is the result of processing one claimed delivery.
type Outcome struct {
    DeliveryID    uuid.UUID
    Attempt       int        // fencing token: must equal deliveries.attempts to apply (A1)
    StreamID      string
    Next          Status     // SENT | RETRY | FAILED | SKIPPED | EXPIRED
    SkipReason    SkipReason
    Provider      string
    ProviderMsgID string
    NextAttemptAt time.Time  // RETRY only
    LastError     string     // truncated to 1 KB by the writer
    Events        []Event
    DisableTokens []string
    Suppress      bool       // add (channel, address) to suppressions with reason 'invalid'
    CreatedAt     time.Time  // for the end-to-end latency metric
}
```

**Gotchas:** `LastError` comes from provider error messages, which can contain addresses (SMTP `550 <a@b.com> unknown`). The writer passes it through `logging.Scrub` (`internal/platform/logging/logging.go`) before storing.

### `internal/domain/errors.go`

**Built:** Day 1

**Purpose:** the only errors that cross the service → HTTP boundary (PLAN §24.2).

```go
var (
    ErrNotFound             = errors.New("not found")
    ErrTemplateNotFound     = errors.New("template not found")
    ErrIdempotencyKeyReused = errors.New("idempotency key reused with a different body")
    ErrForbidden            = errors.New("forbidden")
    ErrConflict             = errors.New("conflict")     // e.g. publish of a missing version
    ErrUnavailable          = errors.New("unavailable")  // PG down / pool exhausted → 503
)

type ValidationError struct{ Field, Msg string }        // → 400 invalid_request
type TemplateDataError struct{ Missing []string }       // → 422 template_data_invalid
type InvalidRecipientError struct{ Field, Msg string }  // → 422 invalid_recipient
```

Each typed error implements `Error()` with a stable, client-safe message. `TemplateDataError.Missing` is sorted so the response is deterministic.

### `internal/domain/*_test.go`

**Built:** Day 1

`status_test.go`, `channel_test.go`, `notification_test.go` (`Audience.Validate` table). Pure, parallel, sub-millisecond.

## `internal/config/`

### `internal/config/config.go` + `internal/config/env.go`

**Built:** Day 1

**Purpose:** every env var from PLAN §17 (plus `CLAIM_SKEW`, `SWEEP_STALE_AFTER`, `TRACKING_KEYS`, `TRACKING_ACTIVE_KID`, `SHUTDOWN_DRAIN`, `METRICS_ADDR`), parsed once into typed structs.

```go
type Config struct {
    HTTPAddr, PublicURL, MetricsAddr string
    LogFormat string; LogLevel slog.Level
    PG       pg.Config
    RedisURL string
    Roles    []Role                  // worker only
    Pools    map[PoolKey]int         // {push,high} → 16 …
    Claim    ClaimConfig             // Batch, Lease, Skew
    Flush    map[domain.Priority]time.Duration
    Retry    RetryConfig             // Base, Cap, MaxAttempts map[Channel]int
    Fanout   FanoutConfig            // Chunk, HighWatermark, LowWatermark
    Sweep    SweepConfig             // Interval, StaleAfter, Horizon
    Tracking TrackingConfig          // Keys map[byte]Secret, ActiveKID byte
    FCM      FCMConfig
    SMTP     SMTPConfig
    SMS      SMSConfig               // Primary, Secondary, MSG91, Twilio
    Breaker  BreakerConfig
    AdminBootstrapKey Secret
    ShutdownDrain     time.Duration
}

type Secret string
func (Secret) String() string           { return "[redacted]" }
func (Secret) LogValue() slog.Value     { return slog.StringValue("[redacted]") }
func (s Secret) Reveal() string         { return string(s) }

func Load(getenv func(string) string) (Config, error) // getenv injected: tests pass a map
```

`env.go` holds tiny typed readers that **collect** errors instead of returning on the first:

```go
type reader struct{ get func(string) string; errs []error }
func (r *reader) str(key, def string) string
func (r *reader) required(key string) string
func (r *reader) int(key string, def int) int
func (r *reader) dur(key string, def time.Duration) time.Duration
func (r *reader) float(key string, def float64) float64
func (r *reader) list(key, def string) []string
func (r *reader) err() error { return errors.Join(r.errs...) }
```

**Implementation:** after parsing, `validate()` checks cross-field rules: `LowWatermark < HighWatermark`; `Claim.Lease > send timeout × 2`; `ReadTimeout > block`; every tracking key decodes to 32 bytes and the active kid exists; `PublicURL` parses and is absolute; pool sizes ≥ 0.

**Gotchas:** never `os.Getenv` anywhere else (lint-enforced with `forbidigo`). Mistyped durations like `30` (no unit) must be an error, not 30 ns.

**Tests:** `config_test.go`: defaults with an empty env; every required var missing gives **all** errors in one message; bad duration; watermark ordering; `fmt.Sprintf("%v", cfg)` contains no secret.

**Learn:** "parse, don't validate". After `Load` returns, the rest of the program can't see an invalid config.

## `internal/platform/`: cross-cutting helpers

Small, separate packages with no business meaning, so importing one doesn't drag in the others.

### `internal/platform/clock/clock.go` + `internal/platform/clock/manual.go`

**Built:** Day 1

**Purpose:** injectable time for **pure** logic (breaker, retry policy, processor expiry).

```go
type Clock interface{ Now() time.Time }

type Real struct{}
func (Real) Now() time.Time { return time.Now() }

// Manual is safe for concurrent use.
type Manual struct{ mu sync.Mutex; t time.Time }
func NewManual(t time.Time) *Manual
func (m *Manual) Now() time.Time
func (m *Manual) Advance(d time.Duration)
func (m *Manual) Set(t time.Time)
```

**Deviation from PLAN §24.12:** no `NewTicker` on the interface. Loops use real `time.Ticker` and are tested inside `testing/synctest` bubbles, where time is virtual. That's less code and it tests the real ticker behaviour.

**Learn:** `testing/synctest`. Read the package doc and the Go blog post that introduced it. Understand "durably blocked" — it decides when the bubble's clock advances.

### `internal/platform/ids/ids.go`

**Built:** Day 1

```go
type Gen interface{ New() uuid.UUID }

type V7 struct{}
func (V7) New() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// Seq yields 00000000-0000-7000-8000-000000000001, …; for golden files.
type Seq struct{ n atomic.Uint64 }
```

**Learn:** why UUIDv7 (time-ordered) keeps B-tree inserts at the right edge of the index, while v4 scatters them and causes page splits. It matters at 1M rows per broadcast.

### `internal/platform/logging/logging.go` + `internal/platform/logging/redact.go`

**Built:** Day 1

**Purpose:** logger construction, attribute keys, PII masking.

```go
func New(w io.Writer, format string, level slog.Level) *slog.Logger // "json" | "text"

const (
    KeyNotificationID = "notification_id"
    KeyDeliveryID     = "delivery_id"
    KeyChannel        = "channel"
    KeyProvider       = "provider"
    KeyAttempt        = "attempt"
    KeyStream         = "stream"
    KeyRequestID      = "request_id"
)

func Email(addr string) slog.Attr  // "a***@example.com"
func Phone(e164 string) slog.Attr  // "+9198******78"
func Scrub(s string) string        // masks anything that looks like an email or a long digit run
```

**Implementation:** `Scrub` uses two precompiled regexps. It's a safety net for provider error strings, not a substitute for never logging addresses.

**Tests:** table tests for masking (short local parts, no `@`, non-E.164 input, empty string); fuzz `Scrub` to prove it never panics and never returns the input's full email.

### `internal/platform/run/every.go`

**Built:** Day 1

**Purpose:** the one helper every background loop uses (PLAN §24.7).

```go
type Metrics struct{ errors *prometheus.CounterVec; duration *prometheus.HistogramVec }
func NewMetrics(reg prometheus.Registerer) *Metrics

// Every runs fn every interval until ctx is done. The first run starts after a random
// delay in [0, interval) so replicas don't synchronise. A returned error or a panic is
// logged and counted; the loop continues. Returns nil when ctx is cancelled.
func Every(ctx context.Context, name string, interval time.Duration,
    log *slog.Logger, m *Metrics, fn func(context.Context) error) error
```

**Implementation:**
1. `time.NewTicker`, `defer t.Stop()`.
2. Each iteration calls `safe(fn)`, which `recover()`s and converts the panic (with `debug.Stack()`) into an error.
3. Labels: `loop=name`. Metrics `notif_loop_errors_total{loop}` and `notif_loop_duration_seconds{loop}`.

**Gotchas:** if `fn` takes longer than `interval`, `Ticker` drops ticks rather than queueing them, which is the behaviour you want. Write it in the doc comment.

**Tests:** in a `synctest` bubble: it runs about N times in N intervals; a panic in `fn` doesn't stop the loop and increments the counter; cancellation returns `nil` promptly.

### `internal/platform/pg/pg.go`

**Built:** Day 1

```go
type Config struct {
    URL              string
    MaxConns         int32
    StatementTimeout time.Duration // api 5s, worker 60s (the fan-out planner scans the users index)
    AppName          string        // "notify-api" / "notify-worker": visible in pg_stat_activity
}

func Open(ctx context.Context, c Config) (*pgxpool.Pool, error) // parse, set runtime params, connect, ping
```

**Implementation:** `pgxpool.ParseConfig`; set `ConnConfig.RuntimeParams["application_name"]` and `["statement_timeout"]`; `MaxConnIdleTime = 5m`; `HealthCheckPeriod = 30s`. Ping with a 5-second timeout and return a wrapped error rather than retrying for ever. Compose's `depends_on` handles start order.

**Learn:** `statement_timeout` is your last line of defence against a runaway query holding locks. A per-role value is cheap insurance.

### `internal/platform/redisx/redisx.go`

**Built:** Day 1

```go
func Open(ctx context.Context, url string) (*redis.Client, error)
```

`redis.ParseURL`, then `DialTimeout 2s`, `ReadTimeout 3s` (it must be longer than the `XREADGROUP` block of 2 s, or every blocking read times out), `WriteTimeout 2s`, `PoolSize` from config. Ping; on failure return the client **and** the error, because the API must start even when Redis is down (PLAN §8 step 7) — the caller decides.

**Gotchas:** that `ReadTimeout` vs block-time relationship is a classic go-redis footgun. Put it in a comment and a constant.

## Leaf packages: `internal/phone/`, `internal/smsenc/`

Pure helpers used across layers (moved out of `channel/sms` by A14 so `template` and `dispatch` don't import a provider package).

### `internal/phone/phone.go`

**Built:** Day 1

**Purpose:** E.164 normalisation used by dispatch and the users API (A14).

```go
// Normalize returns the E.164 form of raw. defaultRegion is used when raw has no
// country code ("IN"). Invalid numbers return an error that wraps ErrInvalid.
func Normalize(raw, defaultRegion string) (string, error)
var ErrInvalid = errors.New("invalid phone number")
```

**Implementation:** `phonenumbers.Parse` then `IsValidNumber` then `Format(num, phonenumbers.E164)`.

**Tests:** `+91 98123 45678`, `098123 45678` with region IN, a too-short number, letters, an empty string, a US number with region IN. Fuzz it to prove it never panics (the library has had panics on odd input in the past).

### `internal/smsenc/segments.go`

**Built:** Day 2

**Purpose:** count SMS segments the way carriers bill them (A14 moved it here so `template` can use it without importing a provider).

```go
type Encoding uint8

const (
    GSM7 Encoding = iota
    UCS2
)

// Count reports the encoding s needs, its length in that encoding's units
// (septets for GSM-7, UTF-16 code units for UCS-2), and the number of segments.
func Count(s string) (enc Encoding, units, segments int)
```

**Implementation:**
1. GSM-7 basic set: a `[128]bool` lookup for ASCII plus a small `map[rune]bool` for the non-ASCII basic characters (`£ ¥ è é ù ì ò Ç Ø ø Å å Δ _ Φ Γ Λ Ω Π Ψ Σ Θ Ξ Æ æ ß É ¤ ¡ Ä Ö Ñ Ü § ¿ ä ö ñ ü à`).
2. Extension set (costs 2 septets: escape + char): `^ { } \ [ ~ ] | €` and form feed.
3. One rune outside both sets switches the whole message to UCS-2.
4. Limits: GSM-7 160 single / 153 per part; UCS-2 70 single / 67 per part.
5. **Multi-part counting is not `ceil(units / 153)`.** An escape pair can't be split across parts, and neither can a UTF-16 surrogate pair (emoji). Walk the message and start a new part when the next character doesn't fit whole.

**Tests:** `segments_test.go` table.
- Exactly 160 GSM chars → 1; 161 → 2; 153 × 2 = 306 → 2; 307 → 3.
- `€` counts 2; 159 chars + `€` → 2 segments.
- One `é` stays GSM-7; one `ă` switches to UCS-2.
- Hindi (`आपका OTP 123456 है`) → UCS-2.
- 66 chars + an emoji at the part boundary → the emoji moves to part 2.
- Fuzz: `segments ≥ 1` for non-empty input, never panics on invalid UTF-8.

**Learn:** GSM 03.38. It's why a single curly quote pasted from Word halves your SMS capacity and doubles the bill, and why the preview warns about it.

## `internal/store/postgres/`: every SQL statement

All SQL in the system lives here, as a `const` next to the one method that runs it, with a comment naming the index it relies on. Services never import this package; they declare small interfaces in their own `ports.go`, and `cmd/*` passes `*postgres.Store` in.

### `internal/store/postgres/store.go`

**Built:** Day 1

**Purpose:** the `Store` type and the plumbing every query method uses.

```go
type Store struct {
    pool *pgxpool.Pool
    ids  ids.Gen
}

func New(pool *pgxpool.Pool, ids ids.Gen) *Store

// querier is satisfied by *pgxpool.Pool, *pgxpool.Conn and pgx.Tx, so each query is
// written once and works inside or outside a transaction.
type querier interface {
    Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
    Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
    QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Tx exposes the methods that must run inside a caller-controlled transaction.
// Defined here, satisfied structurally by each service's port (e.g. dispatch.Tx, `internal/dispatch/ports.go`).
type Tx struct{ s *Store; tx pgx.Tx }

func (s *Store) WithTx(ctx context.Context, fn func(*Tx) error) error // pgx.BeginFunc; maps errors
func (s *Store) Ping(ctx context.Context) error
```

**Implementation:** every exported method is a thin wrapper: `func (s *Store) GetUser(ctx, id) { return getUser(ctx, s.pool, id) }`, and the `Tx` version calls the same unexported function with `t.tx`. One SQL string, two entry points.

**Gotchas:** `WithTx` must not swallow `fn`'s error or wrap it twice; return `mapErr(err)` (`internal/store/postgres/errors.go`) only for driver errors and pass domain errors through untouched.

**Tests:** `store_test.go` with `TestMain(m) { pgtest.Main(m) }`; `TestRankMatchesSQL` (see `internal/domain/status.go`); `TestMigrationsUpDownUp` (see `migrations/00001_schema.sql`).

### `internal/store/postgres/errors.go`

**Built:** Day 1

```go
// mapErr converts driver errors into domain errors. Called once, at the method boundary.
func mapErr(err error) error
```

| Driver error | Domain error |
|---|---|
| `pgx.ErrNoRows` | `domain.ErrNotFound` |
| `*pgconn.PgError` code `23505` (unique) | `domain.ErrConflict` (call sites that expect it, like idempotency, check it first) |
| `23503` (foreign key) | `domain.ErrNotFound` with the constraint name in the wrapped message |
| `57014` (statement timeout), connection refused, pool closed, `context.DeadlineExceeded` from acquire | `domain.ErrUnavailable` |
| anything else | returned wrapped, becomes `500` |

Preserve the original with `fmt.Errorf("%w: %w", domain.ErrX, err)` (Go 1.20 multi-`%w`), so logs keep the Postgres detail while `errors.Is` sees the domain error.

### `internal/store/postgres/clients.go` + `internal/apikey/apikey.go`

**Built:** Day 1

**Purpose:** API key generation and lookup.

```go
// internal/apikey (leaf package)
func Generate() (raw string, hash [32]byte)   // raw = "nsk_" + base32(32 random bytes), no padding
func Hash(raw string) [32]byte                // sha256

// store
type Client struct{ ID uuid.UUID; Name string; Scopes []string; Disabled bool }
func (s *Store) CreateClient(ctx context.Context, name string, scopes []string, hash [32]byte) (Client, error)
func (s *Store) ClientByKeyHash(ctx context.Context, hash [32]byte) (Client, error)
func (s *Store) HasAdminClient(ctx context.Context) (bool, error)
```

**Gotchas:** looking up by hash means there's no secret comparison in Go, so there's no timing side channel to defend. Never log the raw key; `Generate` is the only place it exists, and `cmd/migrate` prints it once.

**Learn:** why API keys are hashed with plain SHA-256 and not bcrypt. They're 256-bit random values, so there's nothing to brute-force, and a slow hash on every request would cost latency for no security gain. Passwords are low-entropy, which is why they need slow hashes.

### `internal/store/postgres/users.go`

**Built:** Day 1

```go
func (s *Store) UpsertUser(ctx context.Context, u domain.User) (domain.User, error)
func (s *Store) GetUser(ctx context.Context, id string) (domain.User, error)
func (s *Store) DeleteUser(ctx context.Context, id string) error   // A12
func (t *Tx)    UpsertUser(ctx context.Context, u domain.User) (domain.User, error)
```

**Implementation:**
- Upsert: `INSERT … ON CONFLICT (id) DO UPDATE SET name = coalesce(EXCLUDED.name, users.name), …, updated_at = now() RETURNING …`. **Partial update semantics:** a field omitted by the caller (empty string → `NULLIF($n, '')`) keeps its stored value. The hotel sends name/email/phone inline on every request, and a request without a phone must not erase the phone.
- Delete (A12), one transaction:
  1. `DELETE FROM devices WHERE user_id = $1`
  2. `UPDATE deliveries SET address = NULL WHERE user_id = $1 AND address IS NOT NULL`
  3. `DELETE FROM users WHERE id = $1` (preferences cascade)

**Tests:** upsert inserts; upsert with empty fields keeps old values; email lower-cased; delete scrubs delivery addresses and leaves the delivery rows; delete of a missing user is `ErrNotFound`.

### `internal/store/postgres/devices.go`

**Built:** Day 1

```go
func (s *Store) RegisterDevice(ctx context.Context, d domain.Device) (domain.Device, error)
func (s *Store) RemoveDevice(ctx context.Context, userID, token string) error
```

**Implementation:** `INSERT … ON CONFLICT (token) DO UPDATE SET user_id = EXCLUDED.user_id, platform = EXCLUDED.platform, last_seen_at = now(), disabled_at = NULL, disabled_reason = NULL`. Re-registering a token moves it to the new user and re-enables it (PLAN §22: "the same FCM token registered by a different user → it moves").

**Gotchas:** remove is a soft delete (`disabled_reason = 'user_removed'`), so a late FCM `UNREGISTERED` for that token still matches a row.

### `internal/store/postgres/preferences.go`

**Built:** Day 1

```go
type Preferences map[string]map[domain.Channel]bool // category → channel → enabled (effective)

func (s *Store) GetPreferences(ctx context.Context, userID string) (Preferences, error)
func (s *Store) SetPreferences(ctx context.Context, userID string, p Preferences) error
```

**Implementation:**
- `Get` returns **effective** values (override, or category default), plus `mandatory` categories marked so the API can show them as locked: `category_defaults LEFT JOIN user_preferences`.
- `Set` is one statement: `INSERT … SELECT * FROM unnest($cats, $chans, $enabled) ON CONFLICT (user_id, category, channel) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now()`.
- Setting a mandatory category returns `*domain.ValidationError{Field: "security", Msg: "mandatory category cannot be changed"}`. Reject; don't silently ignore.

**Tests:** defaults with no overrides; override wins; mandatory rejected; unknown category → `ErrNotFound` (via the FK).

### `internal/store/postgres/templates.go`

**Built:** Day 2

**Purpose:** template SQL.

| Method | SQL shape |
|---|---|
| `CreateTemplate` | `INSERT INTO templates … ` ; unique violation → `domain.ErrConflict` |
| `CreateVersion` | In one tx: `SELECT … FROM templates WHERE key = $1 FOR UPDATE` (serialises concurrent version creation), `SELECT coalesce(max(version), 0) + 1 FROM template_versions WHERE template_key = $1`, then one `INSERT … SELECT FROM unnest(...)` for all sources |
| `Publish` | `UPDATE templates SET active_version = $2 WHERE key = $1 AND EXISTS (SELECT 1 FROM template_versions WHERE template_key = $1 AND version = $2)`; 0 rows → `ErrNotFound` |
| `ActiveMeta` | One query: `templates JOIN categories` + `json_agg` of `(channel, locale, required_vars)` for the active version |
| `Source` | PK lookup on `(template_key, version, channel, locale)` |

**Gotchas:** `CreateVersion` without the `FOR UPDATE` would let two admins create "version 3" at the same time; the PK rejects one with an unhelpful unique-violation error. The row lock makes the second one wait and get version 4.

**Tests:** concurrent `CreateVersion` (two goroutines) → versions N and N+1, no error; publish of a non-existent version → `ErrNotFound`; `ActiveMeta` before any publish → `ErrTemplateNotFound`.

### `internal/store/postgres/notifications.go`

**Built:** Day 3

| Method | SQL | Index |
|---|---|---|
| `FindByIdempotencyKey` | `SELECT request_hash, response FROM notifications WHERE client_id = $1 AND idempotency_key = $2` | unique `(client_id, idempotency_key)` |
| `Tx.InsertNotification` | `INSERT … ON CONFLICT (client_id, idempotency_key) DO NOTHING RETURNING id`; on no row, the same `SELECT` as above | same |
| `Tx.SaveResponse` | `UPDATE notifications SET response = $2 WHERE id = $1` | PK |
| `GetNotification` | `SELECT … WHERE id = $1 AND ($2::uuid IS NULL OR client_id = $2)` (A13) | PK |
| `NotificationTimeline` | deliveries of the notification + their events, one query with `json_agg` ordered by `at` | `deliveries_progress`, `delivery_events_by_delivery` |

**Gotchas:**
- `request_hash` is `BYTEA`; scan into `[]byte` and copy into `[32]byte`, checking the length.
- `GetNotification` for a **broadcast** must not return a million-row timeline. The handler (`internal/httpapi/notifications.go`) returns `409` with a pointer to `/v1/broadcasts/{id}` when `type = broadcast`.

**Tests:** tenancy filter (other client → `ErrNotFound`, admin → found); `InsertNotification` conflict returns the existing hash and response.

### `internal/store/postgres/deliveries.go`

**Built:** Day 3

| Method | SQL shape |
|---|---|
| `Tx.InsertDeliveries` | `INSERT INTO deliveries (…) SELECT * FROM unnest($1::uuid[], $2::uuid[], $3::text[], …)` |
| `Tx.RecipientState` | One query (below) |
| `MarkEnqueued` | `UPDATE deliveries SET enqueued_at = now() WHERE id = ANY($1) AND enqueued_at IS NULL` |
| `UserDeliveries` | Keyset page: `WHERE user_id = $1 AND (created_at, id) < ($2, $3) ORDER BY created_at DESC, id DESC LIMIT $4` on `deliveries_user` |

`RecipientState`, one round trip:

```sql
SELECT u.email, u.phone_e164,
       (SELECT count(*) FROM devices d
         WHERE d.user_id = u.id AND d.disabled_at IS NULL)                          AS devices,
       (SELECT jsonb_object_agg(cd.channel, coalesce(up.enabled, cd.enabled))
          FROM category_defaults cd
          LEFT JOIN user_preferences up
            ON up.user_id = u.id AND up.category = cd.category AND up.channel = cd.channel
         WHERE cd.category = $2)                                                     AS enabled,
       EXISTS (SELECT 1 FROM suppressions s WHERE s.channel = 'email' AND s.address = u.email)      AS email_suppressed,
       EXISTS (SELECT 1 FROM suppressions s WHERE s.channel = 'sms'   AND s.address = u.phone_e164) AS sms_suppressed
FROM users u
WHERE u.id = $1
```

**Gotchas:** pgx encodes Go slices into Postgres arrays, but nullable columns need nullable element types. Use `[]pgtype.Text` (or `[]*string`) for `skip_reason` and `address`; a plain `[]string` would store `''` where you meant `NULL`.

**Tests:** insert 4 rows in one call; `RecipientState` with overrides, defaults, two devices of which one is disabled, a suppressed email; `MarkEnqueued` doesn't overwrite an existing timestamp.

### `internal/store/postgres/claim.go`

**Built:** Day 4

**Purpose:** claim a batch and load everything a send needs, in **one round trip** (PLAN §10, §24.10, with A1, A2, A11).

```sql
WITH claimed AS (
  UPDATE deliveries d
     SET status = 'SENDING', attempts = d.attempts + 1,
         locked_until = now() + $2::interval, updated_at = now()
   WHERE d.id = ANY($1::uuid[])
     AND (   (d.status IN ('PENDING','RETRY') AND d.next_attempt_at <= now() + $3::interval)  -- A2, A11
          OR (d.status = 'SENDING' AND d.locked_until < now()))                                -- lease expired
  RETURNING d.*
)
SELECT c.id, c.notification_id, c.user_id, c.channel, c.priority, c.address,
       c.attempts, c.max_attempts, c.created_at,
       n.template_key, n.template_version, n.category, cat.mandatory, n.data, n.expires_at,
       u.id IS NOT NULL                                            AS user_exists,
       u.name, u.locale, u.timezone,
       cat.mandatory OR coalesce(up.enabled, cd.enabled, false)    AS allowed,
       s.address IS NOT NULL                                       AS suppressed,
       coalesce(dev.devices, '[]'::json)                           AS devices
  FROM claimed c
  JOIN notifications n   ON n.id = c.notification_id
  JOIN categories cat    ON cat.name = n.category
  LEFT JOIN users u      ON u.id = c.user_id
  LEFT JOIN user_preferences up
         ON up.user_id = c.user_id AND up.category = n.category AND up.channel = c.channel
  LEFT JOIN category_defaults cd
         ON cd.category = n.category AND cd.channel = c.channel
  LEFT JOIN suppressions s
         ON s.channel = c.channel AND s.address = c.address
  LEFT JOIN LATERAL (
         SELECT json_agg(json_build_object('id', dv.id, 'platform', dv.platform, 'token', dv.token)) AS devices
           FROM devices dv
          WHERE c.channel = 'push' AND dv.user_id = c.user_id AND dv.disabled_at IS NULL
       ) dev ON true
```

**Implementation:** scan into `domain.ClaimedDelivery`. `c.attempts` is the post-increment value, the fencing token (A1). `n.data` is `JSONB`; decode it with `UseNumber`.

**Gotchas:**
- A data-modifying CTE runs exactly once, and the outer `SELECT` sees its `RETURNING` rows, not the table. That's what makes "claim and load" a single atomic statement.
- Two workers claiming the same IDs concurrently: the second `UPDATE` blocks on the first's row locks, then re-evaluates the `WHERE` against the committed row (`SENDING`, valid lease) and skips it. That's Postgres's `READ COMMITTED` update re-check, and it's the whole basis of "only one worker sends a delivery".
- `ANY($1::uuid[])` with up to 200 IDs uses the PK index. Check with `EXPLAIN`.

**Tests:** `claim_test.go`.
- **Concurrent claim:** 20 goroutines claim the same 100 IDs → every ID claimed exactly once in total (run with `-race`).
- Not due (`next_attempt_at` in the future beyond skew) → not claimed. Within skew → claimed.
- `SENDING` with live lease → not claimed; expired → claimed, attempts incremented.
- `CANCELLED`, `SENT`, `FAILED` → not claimed.
- `allowed` with override false / default true / mandatory; `suppressed`; devices only for push, disabled ones excluded; deleted user → `user_exists = false`.

### `internal/store/postgres/outcomes.go`

**Built:** Day 4

**Purpose:** persist a batch of outcomes in one transaction, fenced. **(A1)**

```sql
-- 1. statuses, fenced by attempt number
WITH u AS (
  SELECT * FROM unnest($1::uuid[], $2::int[], $3::text[], $4::text[], $5::text[], $6::text[],
                       $7::timestamptz[], $8::text[])
         AS u(id, attempt, status, skip_reason, provider, provider_msg_id, next_attempt_at, last_error)
)
UPDATE deliveries d SET
       status          = u.status,
       skip_reason     = u.skip_reason,
       provider        = coalesce(u.provider, d.provider),
       provider_msg_id = coalesce(u.provider_msg_id, d.provider_msg_id),
       next_attempt_at = coalesce(u.next_attempt_at, d.next_attempt_at),
       last_error      = u.last_error,
       sent_at         = CASE WHEN u.status = 'SENT' THEN now() ELSE d.sent_at END,
       enqueued_at     = CASE WHEN u.status = 'RETRY' THEN now() ELSE d.enqueued_at END,  -- A6: ZADD already done
       locked_until    = NULL,
       updated_at      = now()
  FROM u
 WHERE d.id = u.id AND d.status = 'SENDING' AND d.attempts = u.attempt
RETURNING d.id;

-- 2. events (Go rewrites the type of unapplied outcomes' events to 'stale_outcome', original in meta)
INSERT INTO delivery_events (delivery_id, type, provider, meta, at)
SELECT * FROM unnest($1::uuid[], $2::text[], $3::text[], $4::jsonb[], $5::timestamptz[]);

-- 3. dead push tokens (applied even for stale outcomes: a dead token is dead)
UPDATE devices SET disabled_at = now(), disabled_reason = 'unregistered'
 WHERE token = ANY($1::text[]) AND disabled_at IS NULL;

-- 4. invalid email / phone addresses (Outcome.Suppress), also applied for stale outcomes
INSERT INTO suppressions (channel, address, reason)
SELECT channel, address, 'invalid' FROM deliveries
 WHERE id = ANY($1::uuid[]) AND address IS NOT NULL AND channel IN ('email','sms')
ON CONFLICT (channel, address) DO NOTHING;
```

**Gotchas:**
- Within one batch, the same delivery can't appear twice (a pool processes each claimed row once), but assert it: duplicate IDs in an `UPDATE … FROM` make Postgres apply an arbitrary one.
- `$4::jsonb[]`: encode each `meta` map with `json.Marshal` into a `[]byte` slice element.

**Tests:** `outcomes_test.go`.
- **The A1 regression test:** claim (attempts 1), force the lease to expire, claim again (attempts 2), apply an outcome for attempt 1 → not applied, its events stored as `stale_outcome`; apply for attempt 2 → applied.
- `SENT` sets `sent_at` and `provider_msg_id`; `RETRY` sets `next_attempt_at` and `enqueued_at`; tokens disabled.
- 500 outcomes in one call → one transaction (check with a statement counter or just timing).

### `internal/store/postgres/sweep.go`

**Built:** Day 4

The SQL for each sweeper rule (A3). All use `deliveries_active` or `deliveries_never_enqueued`, `LIMIT $n`, and `FOR UPDATE SKIP LOCKED` where they modify rows, so they never wait on a worker.

| Rule | SQL shape |
|---|---|
| R1 `NeverEnqueued` | `SELECT id, channel, priority FROM deliveries WHERE enqueued_at IS NULL AND status IN ('PENDING','RETRY') AND next_attempt_at <= now() - $1::interval ORDER BY next_attempt_at, id LIMIT $2` |
| R2 `ExpireLeases` | `UPDATE deliveries SET status = 'RETRY', next_attempt_at = now(), locked_until = NULL, enqueued_at = NULL, updated_at = now() WHERE id IN (SELECT id FROM deliveries WHERE status = 'SENDING' AND locked_until < now() ORDER BY locked_until LIMIT $1 FOR UPDATE SKIP LOCKED) RETURNING id, channel, priority` |
| R3 `PromoteScheduled` | `UPDATE … SET status = 'PENDING', enqueued_at = NULL WHERE id IN (SELECT id … WHERE status = 'SCHEDULED' AND next_attempt_at < now() + $1::interval … FOR UPDATE SKIP LOCKED) RETURNING id, channel, priority, next_attempt_at` |
| R4 `ActivePage` | `SELECT id, channel, priority, status, next_attempt_at, next_attempt_at <= now() AS due FROM deliveries WHERE status IN ('PENDING','RETRY') AND (status, next_attempt_at, id) > ($1, $2, $3) ORDER BY status, next_attempt_at, id LIMIT $4` |
| R5 `Stale` | `UPDATE … SET enqueued_at = now() WHERE id IN (SELECT id … WHERE status IN ('PENDING','RETRY') AND next_attempt_at < now() - $1::interval AND coalesce(enqueued_at, '-infinity') < now() - $1::interval LIMIT $2 FOR UPDATE SKIP LOCKED) RETURNING id, channel, priority` |

R2 also inserts an `attempt_failed` event with `{"reason":"lease_expired"}` for each row, in the same statement via a CTE.

**Tests:** one per rule, asserting both what is returned and what is **not** (the A2 case: a future `PENDING` row is never returned by R1 or R5).

### `internal/store/postgres/locks.go`

**Built:** Day 4

**Purpose:** advisory locks on a dedicated connection. **(A9)**

```go
const (
    LockSweeper   int64 = … // fnv64a("notify:sweeper")
    LockRetention int64 = …
    LockCompletion int64 = …
)

func (s *Store) TryAdvisoryLock(ctx context.Context, key int64) (unlock func(), ok bool, err error) {
    conn, err := s.pool.Acquire(ctx)
    // SELECT pg_try_advisory_lock($1) on conn
    // !ok → conn.Release(); return nil, false, nil
    // ok  → unlock = func() { pg_advisory_unlock($1) on conn with a fresh 5s ctx; conn.Release() }
}
```

**Tests:** two concurrent callers → exactly one gets the lock; after `unlock`, the other succeeds; **closing the holder's connection** (`conn.Conn().Close`) releases the lock (simulates a crashed worker).

**Learn:** session-scoped vs transaction-scoped advisory locks (`pg_try_advisory_xact_lock`). The transaction form would also work, but it would hold a transaction open across Redis calls for the whole pass.

### `internal/store/postgres/receipts.go`

**Built:** Day 5

**Purpose:** the rank-guarded update (PLAN §14, with A22).

```sql
-- AdvanceByID, one statement; Go maps the result to an Advance value
WITH cur AS (
  SELECT id, status FROM deliveries WHERE id = $1 FOR UPDATE
), upd AS (
  UPDATE deliveries d SET
         status       = $2,
         delivered_at = CASE WHEN delivery_rank($2) >= 4 THEN coalesce(d.delivered_at, now()) ELSE d.delivered_at END,
         opened_at    = CASE WHEN delivery_rank($2) >= 5 THEN coalesce(d.opened_at, now())    ELSE d.opened_at    END,
         clicked_at   = CASE WHEN $2 = 'CLICKED'          THEN coalesce(d.clicked_at, now())   ELSE d.clicked_at   END,
         updated_at   = now()
    FROM cur
   WHERE d.id = cur.id
     AND cur.status IN ('SENT','DELIVERED','OPENED','CLICKED')                      -- A22: worker no longer owns it
     AND (   ($2 = 'FAILED' AND cur.status = 'SENT')                               -- A22: FAILED only from SENT
          OR ($2 <> 'FAILED' AND delivery_rank(cur.status) < delivery_rank($2)))
  RETURNING d.id
)
SELECT (SELECT status FROM cur) AS before, EXISTS (SELECT 1 FROM upd) AS moved;
-- then, same tx: INSERT INTO delivery_events … (always, even when not moved)
```

`before` NULL → `NotFound`; `moved` → `Moved`; `before` in `PENDING/SENDING/RETRY/SCHEDULED` → `NotYetSent`; otherwise `NotAhead`.

**`Unsubscribe`:** in one transaction, load the delivery's user, category and channel; if the category is mandatory, return a `ValidationError` (the link shouldn't exist, but a forged-but-valid token for an OTP must still do nothing); upsert `user_preferences (user, category, 'email', false)`; insert the `unsubscribed` event. Idempotent.

**Tests:** `receipts_test.go`.
- `SENT → DELIVERED → OPENED → CLICKED` in order: all moved, timestamps set.
- `CLICKED` first, then `OPENED` → `NotAhead`, status stays `CLICKED`, both events stored; `delivered_at` and `opened_at` back-filled by the click.
- **A22:** row `SENDING`, receipt `DELIVERED` → `NotYetSent`, status unchanged, event stored.
- `FAILED` DLR on `SENT` → moved; on `DELIVERED` → `NotAhead`.
- `FAILED`/`SKIPPED` rows are never moved by a receipt.
- Unsubscribe twice → one preference row, two events; mandatory → error, no preference change.

### `internal/store/postgres/broadcasts.go`

**Built:** Day 9

| Method | SQL shape | Notes |
|---|---|---|
| `CreateBroadcast` | `INSERT … ON CONFLICT (client_id, idempotency_key) DO NOTHING` | Same pattern as `internal/store/postgres/notifications.go` |
| `PlanRunner` (via `WithPlan`) | `SELECT … FROM notifications WHERE type = 'broadcast' AND status = 'ACCEPTED' AND coalesce(send_at, created_at) <= now() ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED` | A19 |
| `Boundaries` | Window query (`internal/fanout/planner.go`) | `users.seq` / GIN |
| `InsertChunks` | `INSERT … SELECT FROM unnest($nos, $starts, $ends)` | |
| `ChunkRecipients` | Below | `users.seq`, PKs |
| `CommitChunk` | Below | A7 |
| `FinishChunk` | `UPDATE broadcast_chunks SET status = 'ENQUEUED', done_at = now() WHERE … AND status = 'COMMITTED'`, then `NOT EXISTS` a chunk below `ENQUEUED` → `SetStatus(FANNING_OUT → DISPATCHED)`, one tx | |
| `Progress` | Chunk counts + `SELECT status, count(*) … GROUP BY status` | `deliveries_progress` (index-only) |
| `CancelPendingBatch` | `WITH c AS (UPDATE deliveries SET status = 'CANCELLED' WHERE id IN (SELECT id … LIMIT $2) RETURNING id) INSERT INTO delivery_events SELECT id, 'cancelled', … FROM c` | `deliveries_progress` |
| Sweeper **R6** | Chunks `PENDING` with `enqueued_at IS NULL AND created_at < now() − 30s`, or `enqueued_at < now() − 1h` | `broadcast_chunks_open` |
| Sweeper **R7** | Chunks `COMMITTED` with `committed_at < now() − 30s` → their `PENDING` deliveries via `JOIN users ON seq BETWEEN …` | `broadcast_chunks_open` |

`ChunkRecipients`:

```sql
SELECT u.id, u.email, u.phone_e164,
       EXISTS (SELECT 1 FROM devices d WHERE d.user_id = u.id AND d.disabled_at IS NULL) AS has_device,
       coalesce(p.overrides, '{}'::jsonb)                                                  AS overrides,
       se.address IS NOT NULL                                                              AS email_suppressed,
       ss.address IS NOT NULL                                                              AS sms_suppressed
  FROM users u
  LEFT JOIN LATERAL (SELECT jsonb_object_agg(up.channel, up.enabled) AS overrides
                       FROM user_preferences up
                      WHERE up.user_id = u.id AND up.category = $3) p ON true
  LEFT JOIN suppressions se ON se.channel = 'email' AND se.address = u.email
  LEFT JOIN suppressions ss ON ss.channel = 'sms'   AND ss.address = u.phone_e164
 WHERE u.seq BETWEEN $1 AND $2
   AND <audience filter>
 ORDER BY u.seq
```

Category defaults are loaded once per broadcast (`CategoryDefaults`, cached) and merged in Go: `Enabled[ch] = overrides[ch] ?? defaults[ch]`. That keeps this query to per-user data only.

`CommitChunk`, one transaction:

```
SELECT status FROM notifications WHERE id = $1 FOR SHARE                      -- A7: serialises with cancel
SELECT status FROM broadcast_chunks WHERE notification_id = $1 AND chunk_no = $2 FOR UPDATE
  notification CANCELLING/CANCELLED → chunk ENQUEUED, rows_created 0 → Skipped
  chunk ENQUEUED                    → Skipped
  chunk COMMITTED                   → Pending = SELECT d.id, d.channel FROM deliveries d JOIN users u ON u.id = d.user_id
                                                 WHERE d.notification_id = $1 AND d.status = 'PENDING'
                                                   AND u.seq BETWEEN start AND end
  chunk PENDING → INSERT INTO deliveries (…) SELECT * FROM unnest(…)
                    ON CONFLICT (notification_id, user_id, channel) DO NOTHING
                    RETURNING id, channel, status
                  UPDATE broadcast_chunks SET status = 'COMMITTED', committed_at = now(), rows_created = $n
```

**Gotchas:**
- `unnest` rather than `COPY` keeps `ON CONFLICT`, which is what makes a re-processed chunk a no-op (PLAN §9). `COPY` is faster but can't skip conflicts; it's the right tool for the seed (`cmd/seed/main.go`), not here.
- Fourteen parallel arrays of 3,000 elements each is fine for pgx. Build them in one pass over the deliveries, preallocated.

**Tests:** each method; the A7 interleaving with two connections (begin `CommitChunk` up to the `FOR SHARE`, run `RequestCancel` on another connection — it blocks — commit the chunk, then the cancel proceeds and `CancelPendingBatch` cancels the new rows); `CommitChunk` called three times (`PENDING`, `COMMITTED`, `ENQUEUED`) returns rows, the same pending items, and `Skipped`.

## `internal/queue/`: everything in Redis

Owns every Redis key in the catalogue (PLAN §24.9, plus `q:epoch` from A3 and the chaos hash). Only IDs live in Redis; Postgres is the source of truth.

### `internal/queue/queue.go`

**Built:** Day 3

**Purpose:** the `Queue` type, key names, and the value types the rest of the system passes around (PLAN §24.4, §24.9).

```go
const (
    GroupWorkers = "workers"
    GroupFanout  = "fanout"
    StreamFanout = "q:fanout"
    KeyDelayed   = "q:delayed"
    KeyEpoch     = "q:epoch"      // A3
    fieldDelivery = "d"
)

func StreamFor(ch domain.Channel, p domain.Priority) string // "q:sms:high"
func DeliveryStreams() []string                            // all six, for EnsureGroups and metrics

type Item struct {
    Stream     string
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

type Queue struct {
    rdb   redis.UniversalClient
    mover *redis.Script
    log   *slog.Logger
}

func New(rdb redis.UniversalClient, log *slog.Logger) *Queue
```

**Gotchas:** put the Redis Cluster note here (PLAN §7): the mover's Lua touches keys it doesn't declare, which only works on a single node. Cluster would need every queue key in one hash slot (`{q}:sms:high`), which defeats sharding, or one mover per stream.

### `internal/queue/streams.go`

**Built:** Day 3

**Purpose:** the stream operations. **(A5)**

```go
// EnsureGroups creates the consumer groups at ID 0 (A5), ignoring BUSYGROUP.
func (q *Queue) EnsureGroups(ctx context.Context) error

// Enqueue XADDs items, pipelined in chunks of 500.
func (q *Queue) Enqueue(ctx context.Context, items []Item) error

// Read is XREADGROUP > with COUNT n and BLOCK block. On NOGROUP it recreates the group and retries once.
func (q *Queue) Read(ctx context.Context, stream, group, consumer string, n int, block time.Duration) ([]Msg, error)

// AckDel acks and deletes entries in one pipeline, so XLEN equals the real backlog.
func (q *Queue) AckDel(ctx context.Context, stream, group string, ids []string) error

// Reclaim takes over entries idle longer than minIdle (XAUTOCLAIM), up to n.
func (q *Queue) Reclaim(ctx context.Context, stream, group, consumer string, minIdle time.Duration, n int) ([]Msg, error)

func (q *Queue) Depth(ctx context.Context, stream string) (int64, error)   // XLEN
func (q *Queue) Pending(ctx context.Context, stream, group string) (int64, error) // XPENDING summary
```

**Implementation:**
1. `EnsureGroups`: `XGROUP CREATE <stream> <group> 0 MKSTREAM`. Treat an error starting with `BUSYGROUP` as success.
2. `Read`: `redis.Nil` (block timed out) → `nil, nil`. An error starting with `NOGROUP` → `XGROUP CREATE … 0 MKSTREAM` and retry once. Parse each entry's `d` field; an entry with a missing or malformed ID is **poison**: log it with the stream ID, ack+delete it, and don't return it.
3. `AckDel`: `XACK` then `XDEL` in one `Pipelined`. Ack an empty slice → no-op without a round trip.
4. `Reclaim`: loop `XAUTOCLAIM` with the returned cursor until it returns `0-0` or `n` entries were collected. In Redis 7 it also returns the IDs of entries that were deleted while pending; just ack those.

**Gotchas:**
- The `BLOCK` duration must be shorter than the go-redis `ReadTimeout` (`internal/platform/redisx/redisx.go`), or every idle read returns a timeout error.
- `XREADGROUP` with `>` only returns never-delivered entries. Entries already delivered to a consumer that died are only reachable through `Reclaim`. That's why the pool runs a reclaimer (`internal/worker/pool.go`).

**Tests:** `streams_test.go` against real Redis (`redistest`).
- Enqueue 1,200 items → `XLEN` 1,200 (chunking works).
- Read 50 → 50 msgs with correct IDs; `AckDel` → `XLEN` 1,150 and `XPENDING` 0.
- `FLUSHALL` then `Read` → no error (NOGROUP recovered) and entries `XADD`ed after the flush are returned (group created at 0, not `$`). **This is the A5 regression test.**
- A poison entry (`d=not-a-uuid`) is skipped and removed.
- Reclaim: consumer A reads and never acks; after `minIdle` (use 10 ms in tests), consumer B's `Reclaim` returns those entries.

**Learn:** Redis Streams consumer groups: the PEL (pending entries list), the difference between `>` and an explicit ID in `XREADGROUP`, and `XAUTOCLAIM`. Read the Redis "Streams" data type documentation end to end; it's one of the best docs Redis has.

### `internal/queue/epoch.go`

**Built:** Day 3

**Purpose:** detect that Redis lost its data. **(A3)**

```go
// Epoch returns the current epoch, or ok=false if the key is missing (Redis was wiped or is new).
func (q *Queue) Epoch(ctx context.Context) (epoch string, ok bool, err error)

// InitEpoch sets a new epoch if none exists and returns the value now stored.
func (q *Queue) InitEpoch(ctx context.Context, candidate string) (string, error) // SET NX, then GET
```

**Gotchas:** only the sweeper calls `InitEpoch`, and only **after** a rebuild completes. If it set the epoch first and then crashed mid-rebuild, the next sweeper would see a valid epoch and skip the rebuild.

**Tests:** missing → `ok=false`; `InitEpoch` twice with different candidates → both return the first.

### `internal/queue/delayed.go` + `internal/queue/mover.lua`

**Built:** Day 4

**Purpose:** retries and near-future scheduled sends wait in a sorted set; a Lua script moves due items into their streams atomically (PLAN §7).

```go
//go:embed mover.lua
var moverSrc string

// Delay ZADDs items to q:delayed. Member "stream|id", score = due time in Unix ms.
// Re-adding the same member updates its score, so a delivery has at most one delayed entry.
func (q *Queue) Delay(ctx context.Context, items []DelayedItem) error

// MoveDue moves up to batch due items into their streams and reports how many moved.
func (q *Queue) MoveDue(ctx context.Context, now time.Time, batch int) (int, error)

// RunMover calls MoveDue every interval, and again immediately while a full batch moved.
func (q *Queue) RunMover(ctx context.Context, interval time.Duration, batch int) error
```

`mover.lua` is PLAN §7's script, with `ZRANGE … BYSCORE` (the non-deprecated form) and a guard against malformed members:

```lua
-- KEYS[1] = q:delayed ; ARGV[1] = now_ms ; ARGV[2] = batch
-- Single-node only: XADD targets keys not declared in KEYS (see queue.go).
local items = redis.call('ZRANGE', KEYS[1], '-inf', ARGV[1], 'BYSCORE', 'LIMIT', 0, tonumber(ARGV[2]))
for _, m in ipairs(items) do
  local stream, id = string.match(m, '^(.-)|(.+)$')
  if stream then redis.call('XADD', stream, '*', 'd', id) end
  redis.call('ZREM', KEYS[1], m)
end
return #items
```

**Implementation:** `redis.NewScript(moverSrc)` once in `New`; `Run` uses `EVALSHA` and falls back to `EVAL` on `NOSCRIPT` (go-redis does that for you). This matters after a wipe: the script cache is gone too.

**Gotchas:**
- The mover moves at **app** time while the claim checks **database** time. That's what A11's `CLAIM_SKEW` absorbs.
- A full batch means there may be more due items. Loop immediately instead of waiting 250 ms, but cap the loop (say 20 batches) so one call can't monopolise Redis.

**Tests:** `delayed_test.go` with real Redis.
- An item due in the past moves; one due in the future doesn't.
- Same member delayed twice → one entry with the later score.
- **Two movers racing:** 5,000 due items, 8 goroutines calling `MoveDue` concurrently → total `XLEN` across streams is exactly 5,000. That's the atomicity claim, tested.
- A malformed member is removed and doesn't abort the batch.

**Learn:** why Lua scripts are atomic in Redis (single-threaded command execution), and what that costs: a long script blocks every other client. That's why the batch is capped at 500.

### `internal/queue/collector.go`

**Built:** Day 8

**Purpose:** queue depth metrics computed at scrape time (PLAN §19).

```go
// Collector reports XLEN and XPENDING for every stream and ZCARD of q:delayed.
type Collector struct{ q *Queue; timeout time.Duration }

func (c *Collector) Describe(ch chan<- *prometheus.Desc)
func (c *Collector) Collect(ch chan<- prometheus.Metric) // one pipeline, 1s timeout
```

**Gotchas:**
- Register it only in processes with the `mover` role. Every replica would otherwise report the same numbers, and a dashboard that `sum()`s them shows double the backlog.
- On a Redis error, emit nothing (not zeros). A gap in the graph is honest; a drop to zero during an outage is a lie that looks like recovery.

### `internal/queue/backpressure.go`

**Built:** Day 9

**Purpose:** keep Redis memory bounded however large the audience (PLAN §7).

```go
type Watermark struct {
    q         *Queue
    streams   []string // the bulk streams
    high, low int64    // 200k / 50k
    poll      time.Duration
}

// Wait returns at once if every stream is at or below high. Otherwise it blocks until every
// stream is below low, and reports how long it waited.
func (w Watermark) Wait(ctx context.Context) (time.Duration, error)
```

**Gotchas:** two thresholds, not one, is **hysteresis**. With a single threshold, fan-out would stop and start on every chunk around 200k, and each restart would immediately push back over it. With high/low, it stops at 200k and resumes only once workers have drained to 50k, in long efficient runs. If Redis is unreachable, `Wait` returns the error; the chunk worker treats it like any other transient error (retry the chunk later).

**Tests:** `synctest` + a fake depth source: below high → no wait; above high → waits until below low, not just below high.

## `internal/prefs/`

### `internal/prefs/prefs.go`

**Built:** Day 3

**Purpose:** the single decision function used by both dispatch and fan-out (PLAN §13). Pure, so the whole preference model is unit-testable in milliseconds.

```go
// State is everything Resolve needs to know about one recipient, loaded in one query.
type State struct {
    UserExists    bool
    Email         string                  // lower-cased; "" if none
    Phone         string                  // E.164; "" if none
    PhoneInvalid  bool                    // the request carried a phone that failed normalisation
    ActiveDevices int
    Enabled       map[domain.Channel]bool // effective: user override, else category default
    Suppressed    map[domain.Channel]bool // address is in suppressions
}

type Input struct {
    Channels  []domain.Channel        // requested, or the template defaults; may contain whatsapp
    Category  domain.Category
    HasSource map[domain.Channel]bool // the pinned template version has a source for the channel
    State     State
}

type Decision struct {
    Channel domain.Channel
    Status  domain.Status     // PENDING or SKIPPED
    Reason  domain.SkipReason // set when SKIPPED
    Address string            // snapshot for email / sms; "" for push
}

// Resolve returns one decision per distinct channel, in the order given.
func Resolve(in Input) []Decision

// Recipient pairs a user with its state, for fan-out chunks.
type Recipient struct {
    UserID string
    State  State
}
```

**Implementation:** for each channel, first match wins:

| # | Condition | Result |
|---|---|---|
| 1 | `whatsapp` (not deliverable) | `SKIPPED unsupported_channel` |
| 2 | `!HasSource[ch]` | `SKIPPED no_template` |
| 3 | email and `Email == ""` | `SKIPPED no_address` |
| 3 | sms and `PhoneInvalid` | `SKIPPED invalid_address` |
| 3 | sms and `Phone == ""` | `SKIPPED no_address` |
| 3 | push and `ActiveDevices == 0` | `SKIPPED no_device` |
| 4 | `Suppressed[ch]` | `SKIPPED suppressed` |
| 5 | `!Category.Mandatory && !Enabled[ch]` | `SKIPPED opted_out` |
| 6 | otherwise | `PENDING` with the address snapshot |

**Gotchas:**
- **Mandatory overrides preferences, not suppressions.** A preference is the user's choice; a suppression is a fact about the address (it bounced, or it's legally unsubscribed). An OTP to a hard-bounced address is still pointless. Write this rule as a comment above step 4; it's the kind of thing a later "fix" breaks.
- A missing key in `Enabled` means "no default row exists" → treat as disabled, and log nothing: the reference data defines every pair, and a test asserts that.

**Tests:** `prefs_test.go`, one table row per line of the table above, plus: mandatory + opted out → `PENDING`; mandatory + suppressed → `SKIPPED suppressed`; duplicate channels in input → one decision; order preserved; `Enabled` missing → opted out.

**Learn:** keeping the decision pure and loading its inputs in one query is what lets fan-out run it a million times in Go without a million queries.

## `internal/template/`

A template **key** (`booking_confirmed`) has **versions**. A version is immutable and has one **source** per `(channel, locale)`. Publishing points `templates.active_version` at a version. A notification pins the active version when it is accepted, and the worker renders that pinned version at send time. Because a version never changes, a compiled template can be cached for ever; only `active_version` is mutable, and the catalog caches it for a few seconds.

### `internal/template/types.go`

**Built:** Day 2

**Purpose:** the value types the rest of the system uses. No logic.

```go
// Key identifies one compiled source.
type Key struct {
    Template string
    Version  int
    Channel  domain.Channel
    Locale   string
}

// Source is one row of template_versions.
type Source struct {
    Key
    Subject, BodyText, BodyHTML, PushTitle, Link string
    ProviderParams map[string]map[string]string // {"msg91":{"template_id":"…","var1":"{{.name}}"}}
    RequiredVars   []string
    OptionalVars   []string                     // A20
}

// Meta is what dispatch needs at accept time (via the catalog).
type Meta struct {
    Key             string
    Category        domain.Category
    DefaultChannels []domain.Channel
    ActiveVersion   int
    Channels        map[domain.Channel]ChannelMeta // only channels that have a source in the active version
}

type ChannelMeta struct {
    RequiredVars []string   // union across locales
    Locales      []string
}

// Vars is the data a render sees: Data at the top level, plus .user and .meta.
type Vars struct {
    Data map[string]any
    User UserVars // Name, Locale, Timezone
    Meta MetaVars // DeliveryID, UnsubscribeURL
}

// Rendered is the output for one channel.
type Rendered struct {
    Subject, Text, HTML, Title, Body, Link string
    ProviderParams map[string]map[string]string
    Segments       int        // SMS only
    Encoding       smsenc.Encoding
}

type Warning struct{ Channel domain.Channel; Locale, Code, Msg string }

var ErrNoTemplate = errors.New("no template for channel") // → SKIPPED: no_template
```

**Gotchas:** keep `Vars` a struct, not a `map[string]any`, until the moment of execution (`internal/template/renderer.go`). The struct documents exactly what a template can reference.

### `internal/template/ports.go`

**Built:** Day 2

```go
type sourceStore interface {
    // Source returns the exact (template, version, channel, locale) row or domain.ErrNotFound.
    Source(ctx context.Context, k Key) (Source, error)
}

type metaStore interface {
    ActiveMeta(ctx context.Context, key string) (Meta, error) // ErrTemplateNotFound if no active version
}

type adminStore interface {
    CreateTemplate(ctx context.Context, key, category string, defaults []domain.Channel) error
    CreateVersion(ctx context.Context, key string, srcs []Source) (version int, err error)
    Publish(ctx context.Context, key string, version int) error
    Template(ctx context.Context, key string) (TemplateInfo, error)
    VersionSources(ctx context.Context, key string, version int) ([]Source, error)
}
```

### `internal/template/funcs.go`

**Built:** Day 2

**Purpose:** the template function library (PLAN §12).

```go
// Funcs returns a fresh FuncMap; the same map is used for text and html templates.
func Funcs() map[string]any
```

| Func | Signature | Behaviour |
|---|---|---|
| `money` | `money(paise any) (string, error)` | Integer paise → `₹8,450.00`. Uses **Indian digit grouping** (`₹1,00,000.00`), because the currency is INR. Accepts `int`, `int64`, `float64` with no fractional part, and `json.Number`; anything else is an error |
| `date` | `date(layout string, v any, tz ...string) (string, error)` | `v` is `time.Time` or an RFC 3339 / `2006-01-02` string. A date-only string is formatted as is. A timestamp is converted to `tz` (usually `.user.timezone`) if given |
| `default` | `default(def, v any) any` | `v` if it's non-zero, else `def`. Works for optional vars because of A20 |
| `upper` | `strings.ToUpper` | |
| `truncate` | `truncate(n int, s string) string` | Rune-safe; appends `…` |

**Gotchas:**
- `encoding/json` decodes numbers into `float64` by default. `845000.0` is fine; `8450.5` paise is a caller bug and must error, not round. Dispatch decodes `data` with `UseNumber()` (`internal/dispatch/command.go`) so large integers keep their precision.
- Template authors pass the timezone explicitly. That's slightly more verbose, but a function that secretly reads `.user` would need a per-render `Clone()` of the template, which costs an allocation per send at 1M scale.

**Tests:** `funcs_test.go`: money at 0, 99 paise, 1 lakh, 1 crore, negative (refund), a float with fraction (error), `json.Number`; date with a date-only string, a timestamp across the IST boundary, an invalid tz; truncate with multibyte text.

### `internal/template/validate.go`

**Built:** Day 2

**Purpose:** reject bad templates when a version is **created**, not when a guest's booking confirmation fails. **(A20)**

```go
// Validate parses every field of src, checks its variables against the declared
// ones, and returns warnings for things that are legal but probably wrong.
func Validate(src Source) ([]Warning, error)

// referencedVars returns the top-level variable names a parsed template uses.
func referencedVars(trees ...*parse.Tree) map[string]struct{}
```

**Implementation:**
1. Parse every non-empty field: `Subject`, `BodyText`, `PushTitle`, `Link`, each `ProviderParams` value with `text/template`; `BodyHTML` with `html/template` **associated with the base layout** (`internal/template/layouts/base.html`), so a missing `{{define "content"}}` is caught.
2. Walk each tree (`parse.ListNode`, `ActionNode`, `IfNode`, `RangeNode`, `WithNode`, `TemplateNode`, `PipeNode`, `CommandNode`, `FieldNode`, `ChainNode`, `VariableNode`).
   - At **top-level dot**, a `FieldNode` `.check_in` references `check_in`, and `.user.name` references `user`.
   - Inside a `range` or `with` body, dot is rebound. There, only `$.x` (a `VariableNode` named `$` with field `x`) references a top-level var. Track a "dot is top-level" flag as you recurse.
3. Rules:
   - `referenced \ {user, meta}` ⊆ `RequiredVars ∪ OptionalVars`, else **error** listing the undeclared names.
   - `RequiredVars ∩ OptionalVars = ∅`, else error.
   - Declared but unreferenced → **warning** `unused_var`.
   - `user` or `meta` declared as a var → error (reserved).
4. Per-channel checks:
   - email: `Subject` and `BodyText` required; `BodyHTML` optional; the HTML must define `content`.
   - push: `PushTitle` ≤ 65 runes and body ≤ 240 runes after rendering **sample data** → warning (FCM truncates on the device; the payload limit is 4 KB).
   - sms: render with sample data, count segments; > 3 → warning `sms_segments`; UCS-2 → warning `sms_ucs2`.
5. Sample data for checks: every declared var set to a 10-character placeholder string. It's a heuristic for warnings only, never for errors.

**Tests:** `validate_test.go`.
- Undeclared var → error naming it.
- `{{range .items}}{{.name}}{{end}}` with `items` declared → OK (`name` is inside range, not top-level).
- `{{range .items}}{{$.hotel}}{{end}}` → `hotel` must be declared.
- `{{with .x}}{{.y}}{{end}}` → only `x` referenced.
- Unused declared var → warning only.
- Reserved name → error.
- HTML without `content` → error.
- Hindi SMS body → `sms_ucs2` warning.

**Learn:** `text/template/parse`. Walking an AST is a skill you'll use again (linters, code generators). The `range`/`with` scoping rule is the subtle part; write that test first.

### `internal/template/layouts/base.html`

**Built:** Day 2

**Purpose:** the shared email layout (PLAN §12).

```html
<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>{{block "title" .}}{{end}}</title></head>
<body style="margin:0;padding:0;background:#f6f6f6;">
  <table role="presentation" width="100%" cellpadding="0" cellspacing="0"><tr><td align="center">
    <table role="presentation" width="600" style="background:#fff;font-family:Arial,sans-serif;">
      <tr><td style="padding:24px;">{{block "content" .}}{{end}}</td></tr>
      {{if .meta.unsubscribe_url}}
      <tr><td style="padding:12px 24px;font-size:12px;color:#888;">
        <a href="{{.meta.unsubscribe_url}}">Unsubscribe</a></td></tr>
      {{end}}
    </table>
  </td></tr></table>
</body></html>
```

Embedded with `//go:embed layouts/base.html` in `renderer.go`.

**Gotchas:**
- Email clients ignore `<style>` blocks inconsistently, so the layout uses inline styles and tables. That's ugly but correct.
- The unsubscribe link is in the layout, not in each template, so a template author can't forget it, and it disappears for mandatory categories because `meta.unsubscribe_url` is empty (`internal/channel/email/builder.go`).
- The open pixel is **not** in the layout. It's injected after rendering by the email builder (`internal/channel/email/builder.go`), so previews don't record opens.

### `internal/template/renderer.go`

**Built:** Day 2

**Purpose:** render a pinned version for one delivery, fast, at 1M scale (PLAN §9 "Rendering at 1M scale", §24.5).

```go
type Renderer struct {
    store sourceStore
    base  *htmltemplate.Template      // parsed once from the embedded layout
    cache sync.Map                    // Key → *compiled (or errNoSource sentinel entry)
    sf    singleflight.Group          // collapses concurrent cold-cache loads of the same Key
}

func NewRenderer(store sourceStore) (*Renderer, error)

// Render tries k.Locale, then "en". It returns ErrNoTemplate if neither exists.
func (r *Renderer) Render(ctx context.Context, k Key, v Vars) (Rendered, error)

type compiled struct {
    src                       Source
    subject, text, title, link *texttemplate.Template
    html                      *htmltemplate.Template // nil if no HTML part
    params                    map[string]map[string]*texttemplate.Template
}
```

**Implementation:**
1. **Lookup** `load(ctx, k)`: check the cache; on a miss, `sf.Do(k.String(), …)` fetches `store.Source(ctx, k)`, compiles every field with `Option("missingkey=error")` and `Funcs(Funcs())`, and stores the result. A `domain.ErrNotFound` is cached as a **negative entry**. That's safe because versions are immutable: a locale can't be added to an existing version.
2. **Locale fallback:** `load(k)`; if negative and `k.Locale != "en"`, `load(k with Locale "en")`; if still negative → `ErrNoTemplate`.
3. **Data map:** build `map[string]any` once per render: copy `v.Data`, set every missing `OptionalVars` entry to `nil` (A20), then add `"user"` and `"meta"` as `map[string]any`.
4. **Execute** each non-nil template into a `strings.Builder`. HTML: `html.Clone()` is **not** needed per render; templates are safe for concurrent `Execute` once parsed. Only `Clone` before *adding* definitions (done at compile time: `base.Clone()` then `Parse(body)`).
5. SMS: `Body = Text`, then `smsenc.Count(Body)` fills `Segments` and `Encoding`.
6. Errors from `Execute` are wrapped as `fmt.Errorf("render %s/%d/%s/%s: %w", …)`. The processor treats any render error as **permanent** (PLAN §10).

**Gotchas:**
- `singleflight` matters at broadcast start: 64 bulk goroutines all miss the cache for the same key in the same millisecond. Without it, that's 64 identical queries per channel per locale.
- The context passed into `sf.Do` belongs to the first caller. If that caller is cancelled, every waiter gets its error. Use `context.WithoutCancel(ctx)` + a short timeout for the load.
- Never cache a *transient* error (Postgres down) as negative; only `ErrNotFound`.

**Tests:** `renderer_test.go` with an in-memory fake `sourceStore` (this is pure logic; the SQL is tested in `internal/store/postgres/templates.go`).
- Golden files per channel (`testdata/booking_confirmed.email.html.golden`, `-update` flag).
- HTML escaping: `data.name = "<script>"` is escaped in HTML and left as is in text.
- Missing required var → error; missing optional var → renders empty or with `default`.
- Locale `hi` falls back to `en`; neither exists → `ErrNoTemplate`.
- 100 concurrent renders of a cold key → `store.Source` called exactly once (counting fake).
- A transient store error is not cached.
- Benchmark: `BenchmarkRenderEmail` with `b.Loop()`; record allocs per op. Expect it in the low tens of microseconds; if it's slower, look at the data-map building first.

**Learn:** why `html/template` is contextually aware (it escapes differently inside an attribute, a URL and a `<script>`). Read the package doc's "Contexts" section, then try putting `{{.link}}` in an `href` with a `javascript:` value and watch it become `#ZgotmplZ`.

### `internal/template/catalog.go`

**Built:** Day 2

**Purpose:** the accept-time view of a template: which version is active, which channels exist, which vars are required.

```go
type Catalog struct {
    store metaStore
    ttl   time.Duration // 5s
    clock clock.Clock
    mu    sync.RWMutex
    cache map[string]catalogEntry
}

func NewCatalog(store metaStore, ttl time.Duration, c clock.Clock) *Catalog
func (c *Catalog) Active(ctx context.Context, key string) (Meta, error)
```

**Gotchas:** this cache **is** invalidated by time, because `active_version` changes on publish. A 5-second TTL means a publish takes effect within 5 seconds on every API replica. Document that in the publish endpoint's response (`"effective_within_seconds": 5`). Don't cache `ErrTemplateNotFound`: a client that creates a template and sends immediately would otherwise get 404s for 5 seconds.

**Tests:** hit within TTL doesn't call the store; expiry refetches (Manual clock); not-found isn't cached.

### `internal/template/admin.go`

**Built:** Day 2

**Purpose:** the small service behind the template admin API: create, version, publish, preview.

```go
type Admin struct {
    store    adminStore
    renderer *Renderer
}

func (a *Admin) CreateTemplate(ctx context.Context, key, category string, defaults []domain.Channel) error
func (a *Admin) CreateVersion(ctx context.Context, key string, srcs []Source) (int, []Warning, error)
func (a *Admin) Publish(ctx context.Context, key string, version int) error
func (a *Admin) Preview(ctx context.Context, key string, version int, locale string, data map[string]any) ([]Preview, error)

type Preview struct {
    Channel  domain.Channel
    Rendered Rendered
    Warnings []Warning
    Err      string // render error for this channel, e.g. a missing required var
}
```

**Implementation:**
- `CreateVersion`: `Validate` every source; collect warnings; on any error return `*domain.ValidationError` naming the channel and locale. Each `(channel, locale)` must appear once. All sources must declare the **same** required vars per channel across locales, or the accept-time check (`internal/dispatch/command.go`) would depend on the user's locale.
- `Preview`: version 0 means the active version. Renders through the real `Renderer`, so preview and send can't diverge. Missing vars are reported per channel in `Err`, not as a request failure: the point of preview is to show what's wrong.

**Tests:** inconsistent required vars across locales → error; preview with missing data → per-channel `Err`, HTTP 200.

### `internal/template/seed/seed.go` + `internal/template/seed/hotel/*`

**Built:** Day 2 · **Amendments:** A21

**Purpose:** the hotel's ten templates, validated at seed time and in CI.

```go
package seed

//go:embed hotel/*.json hotel/*.html
var Hotel embed.FS

type File struct {
    Key             string           `json:"key"`
    Category        string           `json:"category"`
    DefaultChannels []string         `json:"default_channels"`
    Sources         []FileSource     `json:"sources"`  // body_html_file points at a sibling .html
}

// Load parses every file in fsys into Sources.
func Load(fsys fs.FS) ([]File, error)
```

`template.Seed(ctx, admin *Admin, fsys fs.FS) error`: for each file, create the template if missing (skip on `ErrConflict`), create version 1, publish it.

**The ten keys must match the hotel repo's `Kind` constants exactly.** Copy them from that repo's kinds table; don't invent them. As an illustration of shape, a typical set is booking confirmed / cancelled / modified, payment received / failed, check-in and check-out reminders, a review request, and two `security` kinds (OTP, password reset). Each needs an English push, email and SMS source.

**Tests:** `seed_test.go`: `Load(Hotel)` succeeds and every source passes `Validate` with **no errors**. This runs in `make test-unit`, so a broken seed template fails CI.

## `internal/dispatch/`: the transactional send path

PLAN §8 and sequence diagram A in §24.8, with A8 (byte-identical replay) and the idempotency-before-time-validation rule.

### `internal/dispatch/ports.go`

**Built:** Day 3

**Purpose:** everything dispatch needs from the outside, and nothing more.

```go
// Tx is the work done inside the accept transaction. *postgres.Tx satisfies it structurally.
type Tx interface {
    InsertNotification(ctx context.Context, n *domain.Notification) (inserted bool, existing Existing, err error)
    UpsertUser(ctx context.Context, u domain.User) (domain.User, error)
    RecipientState(ctx context.Context, userID, category string) (prefs.State, error)
    InsertDeliveries(ctx context.Context, ds []domain.Delivery) error
    SaveResponse(ctx context.Context, id uuid.UUID, body []byte) error
}

type Existing struct {
    RequestHash [32]byte
    Response    []byte
}

// TxRunner runs fn in one transaction. cmd/api adapts *postgres.Store to it (see below).
type TxRunner func(ctx context.Context, fn func(Tx) error) error

type store interface {
    FindByIdempotencyKey(ctx context.Context, clientID uuid.UUID, key string) (Existing, bool, error)
    MarkEnqueued(ctx context.Context, ids []uuid.UUID) error
}

type enqueuer interface {
    Enqueue(ctx context.Context, items []queue.Item) error
    Delay(ctx context.Context, items []queue.DelayedItem) error
}

type catalog interface {
    Active(ctx context.Context, key string) (template.Meta, error)
}
```

**The transaction adapter.** `*postgres.Store` has `WithTx(ctx, func(*postgres.Tx) error)`. Go won't treat that as `func(dispatch.Tx) error`, even though `*postgres.Tx` implements `dispatch.Tx`. `cmd/api` bridges it in three lines:

```go
runTx := dispatch.TxRunner(func(ctx context.Context, fn func(dispatch.Tx) error) error {
    return st.WithTx(ctx, func(tx *postgres.Tx) error { return fn(tx) })
})
```

That keeps `dispatch` free of any `store/postgres` import, and its unit tests can pass a fake `TxRunner`.

**Learn:** why Go interface satisfaction doesn't extend to function-parameter types (no variance), and the adapter idiom that solves it.

### `internal/dispatch/command.go`

**Built:** Day 3

**Purpose:** the validated input of a send, and its canonical hash.

```go
type SendCommand struct {
    IdempotencyKey string
    TemplateKey    string
    Channels       []domain.Channel // nil = template defaults
    To             Recipient
    Data           map[string]any   // decoded with UseNumber
    Priority       domain.Priority
    SendAt         *time.Time
    ExpiresAt      *time.Time
}

type Recipient struct{ UserID, Name, Email, Phone, Locale string }

// Validate checks everything that doesn't depend on the clock or on stored state.
func (c SendCommand) Validate() error

// Hash is sha256 over a canonical encoding of the command.
func (c SendCommand) Hash() [32]byte
```

**Implementation:**
- `Validate` (time-independent only):
  - `IdempotencyKey` 1–255 printable chars; `TemplateKey` `^[a-z0-9_]{1,64}$`; `To.UserID` as in 1.40.
  - Channels parse and contain no duplicates.
  - `To.Email`, if present, parses with `net/mail.ParseAddress` and is a bare address (no display name).
  - `Data` has no `user` or `meta` key (A20) and is at most 32 KB once encoded.
  - `ExpiresAt` after `SendAt` when both are set.
  - The **phone is not validated here.** An invalid phone makes SMS `SKIPPED: invalid_address`, not the whole request (PLAN §8 step 4).
- `Hash`: `json.Marshal` a private struct with the fields in a fixed order and normalised values (lower-cased email, channels as given, times in UTC RFC 3339 with nanoseconds). `encoding/json` sorts map keys, so `Data` is canonical too. Prefix the encoding with a version byte (`0x01`) so you can change the canonical form later without every old key reporting "reused".

**Gotchas:**
- **Time-dependent rules don't belong in `Validate`.** "`send_at` more than 30 days out" and "`expires_at` already passed" are checked by the service **after** the idempotency lookup (`internal/dispatch/service.go`). Otherwise a client that retries an OTP request after it expired gets `400` instead of its original `202`, which violates the idempotency contract.
- `Hash` must not include anything the server adds (defaults, resolved template version), or a default change between the original request and the retry turns into `422 idempotency_key_reused`.

**Tests:** `command_test.go`: every validation rule; `Hash` is stable across map iteration order (run it 100 times); key order in the JSON body doesn't change the hash; a changed `Data` value changes it.

### `internal/dispatch/plan.go`

**Built:** Day 3

**Purpose:** turn decisions into delivery rows and queue items. Pure. **(A2)**

```go
type planned struct {
    deliveries []domain.Delivery
    now        []queue.Item        // XADD now
    later      []queue.DelayedItem // ZADD q:delayed
}

func plan(n *domain.Notification, ds []prefs.Decision, now time.Time, horizon time.Duration,
    maxAttempts map[domain.Channel]int, gen ids.Gen) planned
```

**Implementation:** for each decision:
- `SKIPPED` → status `SKIPPED`, reason, `NextAttemptAt = now` (the column is `NOT NULL`), no queue item.
- `PENDING`:
  - `notBefore = now`, or `*n.SendAt` if that's later.
  - `notBefore > now + horizon` → `SCHEDULED`, no queue item; the sweeper's R3 promotes it.
  - `notBefore > now` → `PENDING` + a `DelayedItem` due at `notBefore`.
  - otherwise → `PENDING` + an `Item`.
  - `NextAttemptAt = notBefore` in all three cases. **This is A2:** the claim won't take the row before that time, whoever enqueues it.
- `Priority = n.Priority`, `MaxAttempts = maxAttempts[ch]`, `Address = decision.Address`.

**Tests:** `plan_test.go` table: send now; `send_at` in 10 min; `send_at` in 2 h (SCHEDULED); `send_at` in the past (treated as now); all skipped (no items); `NextAttemptAt` set on every row.

### `internal/dispatch/service.go`

**Built:** Day 3

**Purpose:** the transactional send (PLAN §8, sequence diagram A in §24.8, plus A8).

```go
type Config struct {
    Horizon     time.Duration
    MaxAttempts map[domain.Channel]int
    MaxSendAt   time.Duration                         // 30 days
    Encode      func(Accepted) ([]byte, error)        // supplied by httpapi: the JSON shape lives there
}

type Service struct { /* runTx, store, queue, catalog, clock, ids, log, metrics, cfg */ }

func New(runTx TxRunner, st store, q enqueuer, cat catalog, c clock.Clock, gen ids.Gen,
    log *slog.Logger, m *Metrics, cfg Config) *Service

type Accepted struct {
    ID         uuid.UUID
    Deliveries []AcceptedDelivery // {Channel, ID, Status, Reason}
}

type Result struct {
    HTTPStatus int    // 202, or 200 on replay
    Body       []byte // byte-identical on replay (A8)
    Replayed   bool
    Deferred   bool   // Redis unavailable; the sweeper will enqueue (header, not body: A8)
}

func (s *Service) Send(ctx context.Context, clientID uuid.UUID, cmd SendCommand) (Result, error)
```

**Implementation** (the order is the design):

```
1  hash := cmd.Hash()
2  fast path: existing, found := store.FindByIdempotencyKey(clientID, cmd.IdempotencyKey)
      found && hash == existing.RequestHash  → return replay(existing.Response)
      found                                  → return ErrIdempotencyKeyReused
3  time rules (now from clock): SendAt > now+MaxSendAt → ValidationError; SendAt < now → nil (= now);
      ExpiresAt <= now → ValidationError
4  meta := catalog.Active(cmd.TemplateKey)                  → ErrTemplateNotFound
5  channels := cmd.Channels ?? meta.DefaultChannels
   required := ∪ meta.Channels[ch].RequiredVars for ch in channels   (A8: not prefs-dependent)
   missing := required \ keys(cmd.Data) → TemplateDataError{sorted}
6  normalise phone: phone.Normalize(cmd.To.Phone, "IN") → e164 or phoneInvalid
7  n := &domain.Notification{… TemplateVersion: meta.ActiveVersion, Status: DISPATCHED …}
8  runTx:
      inserted, existing := tx.InsertNotification(n)
      !inserted → (lost a concurrent race) same replay / reused decision as step 2, return
      tx.UpsertUser(user without the phone if phoneInvalid)
      state := tx.RecipientState(userID, meta.Category.Name); state.PhoneInvalid = phoneInvalid
      ds := prefs.Resolve(...)
      p := plan(n, ds, now, horizon, …)
      tx.InsertDeliveries(p.deliveries)
      body := cfg.Encode(accepted(n, p))
      tx.SaveResponse(n.ID, body)
9  after commit: enqueue p.now (XADD), p.later (ZADD)
      ok   → store.MarkEnqueued(ids) (best effort: an error is logged, R1 would re-add)
      fail → log Warn, metric notif_enqueue_deferred_total++, Result.Deferred = true
10 return Result{202, body, false, deferred}
```

**Gotchas:**
- Step 2 is an optimisation **and** the correctness fix for time-dependent validation. Step 8's `ON CONFLICT` is the authoritative check, for the race where two identical requests arrive within milliseconds.
- In step 8, a concurrent duplicate's `INSERT … ON CONFLICT DO NOTHING` **waits** for the first transaction to commit or roll back (the unique index entry is locked). After a commit, the follow-up `SELECT` sees the row and its response, because both were written in the same transaction. After a rollback, the second insert succeeds. Both outcomes are correct without any application-level locking; explain this in a comment.
- Never enqueue inside the transaction: a worker could read the ID, claim before the commit is visible, find nothing, and ack the entry. That's a lost message until R1.
- `MarkEnqueued` failing after a successful `XADD` leaves `enqueued_at IS NULL`, so R1 re-adds the entry 30 seconds later. That's a duplicate entry, which is harmless (the claim is idempotent). It's the right side to fail on.

**Tests:** `service_test.go` is an **integration** test (real Postgres + Redis), because the transaction semantics are the thing under test.
- Happy path: one notification, three deliveries, two stream entries, `enqueued_at` set.
- Replay: identical body bytes, `HTTPStatus 200`, no new rows.
- Same key, different data → `ErrIdempotencyKeyReused`.
- **Concurrent duplicates:** 10 goroutines send the same command → exactly one notification row; all 10 results have identical bodies.
- **Replay after expiry:** send with `expires_at = now+1s`, advance the Manual clock 1 minute, resend → replay, not `400`.
- `whatsapp` → `SKIPPED unsupported_channel`, other channels pending, still `202`.
- Invalid phone → SMS `SKIPPED invalid_address`; the stored phone is unchanged.
- Missing required var → `TemplateDataError` listing it.
- `send_at` +10 min → `PENDING`, a `q:delayed` entry with that score, no stream entry.
- `send_at` +2 h → `SCHEDULED`, nothing in Redis.
- **Redis down:** close the Redis client → `Deferred = true`, rows committed, `enqueued_at IS NULL`.

## `internal/worker/`: pools, retries, repair

PLAN §10 and §24.6, with A1 (fencing), A2 (not-before), A3 (sweeper rules), A6 (write order) and A11 (clock skew). This package and its SQL in `store/postgres` are the core of the project; Day 4 is the riskiest day.

### `internal/worker/ports.go`

**Built:** Day 4

```go
type deliveryStore interface {
    // ClaimBatch moves due rows to SENDING and returns them with everything a send needs.
    ClaimBatch(ctx context.Context, ids []uuid.UUID, lease, skew time.Duration) ([]domain.ClaimedDelivery, error)
    // ApplyOutcomes persists outcomes whose fencing token still matches (A1) and returns their IDs.
    ApplyOutcomes(ctx context.Context, outs []domain.Outcome) (applied []uuid.UUID, err error)
}

type streams interface {
    Read(ctx context.Context, stream, group, consumer string, n int, block time.Duration) ([]queue.Msg, error)
    Reclaim(ctx context.Context, stream, group, consumer string, minIdle time.Duration, n int) ([]queue.Msg, error)
    AckDel(ctx context.Context, stream, group string, ids []string) error
    Delay(ctx context.Context, items []queue.DelayedItem) error
}

type renderer interface {
    Render(ctx context.Context, k template.Key, v template.Vars) (template.Rendered, error)
}

// Builder turns a claimed delivery and its rendered content into a provider message.
// Implemented per channel (BaseBuilder here; tracking-aware builders in Days 5–7).
type Builder interface {
    Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error)
}

// MetaFunc supplies per-delivery template metadata (unsubscribe URL, …); Day 5 provides it.
type MetaFunc func(d domain.ClaimedDelivery) template.MetaVars

type sweepStore interface { /* see `internal/worker/sweeper.go` */ }
```

### `internal/worker/policy.go`

**Built:** Day 4

**Purpose:** pure decision from a send result to the next state (PLAN §10 error table, §24.6).

```go
type Policy struct {
    Base, Cap time.Duration
    Rand      func() float64 // rand.Float64 in production; fixed in tests
}

// Decide maps a send result to an Outcome. d.Attempts already includes this attempt.
func (p Policy) Decide(d domain.ClaimedDelivery, res provider.Result, err error, now time.Time) domain.Outcome

// backoff returns a full-jitter delay: Rand() × min(Cap, Base × 2^attempt), overflow-safe.
func (p Policy) backoff(attempt int) time.Duration
```

**Decide:**

| Input | Outcome |
|---|---|
| `err == nil` | `SENT`, provider and message ID; event `sent` (meta: per-device results for push); event `failover` if `res.FailoverFrom != ""`; `DisableTokens` = devices with an `InvalidAddress` error, each with a `token_invalidated` event |
| `err == nil` but every push device failed | Not possible: the FCM client returns an error in that case (`internal/channel/push/fcm.go`). Assert it in a test |
| `KindPermanent` | `FAILED`, `last_error`; event `failed` |
| `KindInvalidAddress` | `FAILED`; event `failed`; push: `DisableTokens` from the error's device list; email/SMS: `Suppress = true` |
| `KindRetryable` and `d.Attempts < d.MaxAttempts` | `RETRY` at `now + max(retryAfter, backoff(d.Attempts))`; events `attempt_failed` + `retry_scheduled` |
| `KindRetryable` and attempts exhausted | `FAILED` with `last_error = "max_attempts: " + err`; event `failed` |

Every outcome copies `Attempt = d.Attempts` (A1), `StreamID`, `CreatedAt`.

**`backoff` without overflow:**

```go
func (p Policy) backoff(attempt int) time.Duration {
    ceiling := p.Cap
    if attempt < 30 { // Base << 30 overflows int64 nanoseconds for Base ≥ ~8.6s
        if d := p.Base << attempt; d > 0 && d < p.Cap {
            ceiling = d
        }
    }
    return time.Duration(p.Rand() * float64(ceiling))
}
```

**Tests:** `policy_test.go`.
- Each row of the table.
- `Rand = func() float64 { return 0.999 }` → backoff never exceeds `Cap` for attempts 0..100.
- `Retry-After` larger than backoff wins; smaller loses.
- Attempts exactly at max → `FAILED`.
- Fuzz `backoff` with arbitrary `attempt` and `Base` → always in `[0, Cap]`.

**Learn:** the AWS Architecture Blog post *Exponential Backoff and Jitter*. It shows with simulations why "full jitter" beats both plain exponential backoff and "equal jitter" at spreading retries from many clients.

### `internal/worker/processor.go`

**Built:** Day 4

**Purpose:** the only place with per-delivery decisions (PLAN §24.6). **(A1)**

```go
type Processor struct {
    clock       clock.Clock
    renderer    renderer
    builders    map[domain.Channel]Builder
    sender      provider.Sender     // already the full chain for this channel
    policy      Policy
    meta        MetaFunc
    sendTimeout time.Duration
    metrics     *Metrics
}

func (p *Processor) Process(ctx context.Context, d domain.ClaimedDelivery) domain.Outcome
```

The body is PLAN §24.6's sketch, plus:
- The `skipped`/`expired`/`failed` helpers set `Attempt: d.Attempts` and `StreamID`, exactly like `Policy.Decide`.
- `varsFor(d, p.meta(d))` builds `template.Vars` from the claimed user (`Name`, `Locale`, `Timezone`) and the notification `Data`.
- The render key uses `d.User.Locale`, and the renderer falls back to `en`.
- `template.ErrNoTemplate` → `SKIPPED no_template` (a locale or channel source missing at send time), not `FAILED`.

**Gotchas:**
- `context.WithoutCancel(ctx)` for the send (PLAN §24.6): on `SIGTERM`, an HTTP call already on the wire finishes, so its result is recorded instead of becoming an ambiguous retry.
- `Process` never returns an error. Every path ends in an `Outcome`. That's what lets the pool treat processing as infallible and keeps error handling in one place.

**Tests:** `processor_test.go`, table-driven with the Manual clock, a fake renderer and a `providertest.Scripted` sender: expired, deleted user, opted out, suppressed, push with no devices, render error, builder error, success, retryable, permanent, and "context cancelled before send still sends" (the send uses a detached context).

### `internal/worker/writer.go`

**Built:** Day 4

**Purpose:** batch outcomes into few transactions, then make retries visible and ack the stream entries. **(A6)**

```go
type writer struct {
    store      deliveryStore
    streams    streams
    stream     string
    flushEvery time.Duration // 0 = flush every outcome (high priority)
    maxBatch   int           // 500
    release    func(n int)   // returns semaphore permits to the reader
    log        *slog.Logger
    metrics    *Metrics
}

// run consumes outcomes until in is closed, then flushes what's left.
func (w *writer) run(ctx context.Context, in <-chan domain.Outcome) error
```

**Flush, in this order:**

```
1 Delay(RETRY outcomes)          ZADD first: a spurious delayed entry is harmless (A6)
2 ApplyOutcomes(batch)           one tx: statuses (fenced) + events + token disables
3 AckDel(stream IDs of batch)    ack only after the outcome is durable
4 release(len(batch))
5 metrics: per outcome, notif_deliveries_total{channel,provider,result},
           notif_end_to_end_seconds for SENT, notif_stale_outcomes_total for unapplied
```

**Loop:**

```go
timer := time.NewTimer(w.flushEvery) // not started when flushEvery == 0
for {
    select {
    case o, ok := <-in:
        if !ok { return w.finalFlush() }       // detached ctx, 10s deadline
        buf = append(buf, o)
        if w.flushEvery == 0 || len(buf) >= w.maxBatch { w.flushWithRetry(ctx, &buf) }
    case <-timer.C:
        w.flushWithRetry(ctx, &buf); timer.Reset(w.flushEvery)
    }
}
```

**Gotchas:**
- **Flush failure keeps the buffer** and retries with backoff (100 ms doubling to 5 s). While it retries, the writer doesn't read `in`, the senders block on a full `outcomes` channel, the reader can't acquire permits, and Redis keeps the backlog. Backpressure propagates without any extra code. Write that chain in a comment.
- If the database stays down longer than the lease, other workers may reclaim these rows. The fenced update (A1) then rejects this writer's stale outcomes, and they're counted, not misapplied.
- `finalFlush` uses `context.WithoutCancel` + a deadline, because the pool's context is already cancelled at shutdown.
- Truncate `LastError` to 1 KB and pass it through `logging.Scrub` before it reaches the store.

**Tests:** `writer_test.go` with fakes, inside a `synctest` bubble.
- `flushEvery = 0` → one `ApplyOutcomes` per outcome.
- `flushEvery = 100ms` → 10 outcomes within 50 ms produce one flush.
- 500 outcomes → flush without waiting for the timer.
- `ApplyOutcomes` fails twice, then succeeds → one ack, permits released once.
- Call order is `Delay` → `ApplyOutcomes` → `AckDel` (recorded by the fake).
- Closing `in` flushes the remainder.

### `internal/worker/pool.go`

**Built:** Day 4

**Purpose:** one pool per (channel, priority): a reader, a reclaimer, N senders and a writer (PLAN §24.6 diagram).

```go
type PoolConfig struct {
    Channel                  domain.Channel
    Priority                 domain.Priority
    Size                     int           // sender goroutines
    Batch                    int           // CLAIM_BATCH
    Block                    time.Duration // 2s
    Lease, Skew              time.Duration
    ReclaimEvery, ReclaimIdle time.Duration // 15s, 60s
    FlushEvery               time.Duration
}

type Pool struct { /* cfg, consumer name, store, streams, processor, log, metrics */ }

func NewPool(cfg PoolConfig, consumer string, st deliveryStore, s streams, p *Processor,
    log *slog.Logger, m *Metrics) *Pool

func (p *Pool) Run(ctx context.Context) error
```

**Run:**

```go
func (p *Pool) Run(ctx context.Context) error {
    jobs := make(chan domain.ClaimedDelivery, p.cfg.Batch)
    outcomes := make(chan domain.Outcome, p.cfg.Batch)
    sem := semaphore.NewWeighted(int64(2 * p.cfg.Batch)) // in-flight ≤ 2 × batch

    var intake, senders sync.WaitGroup
    intake.Go(func() { p.readLoop(ctx, sem, jobs) })    // stop on ctx
    intake.Go(func() { p.reclaimLoop(ctx, sem, jobs) }) // stop on ctx
    for range p.cfg.Size {
        senders.Go(func() {
            for d := range jobs {
                outcomes <- p.proc.Process(ctx, d)
            }
        })
    }
    w := p.newWriter(func(n int) { sem.Release(int64(n)) })
    done := make(chan error, 1)
    go func() { done <- w.run(ctx, outcomes) }()        // owned: we wait on done below

    intake.Wait();  close(jobs)                          // 1-3 of PLAN §24.6 shutdown order
    senders.Wait(); close(outcomes)                      // 4-5
    return <-done                                        // 6
}
```

**Read loop (one iteration):**

```
1 sem.Acquire(ctx, Batch)                          ctx cancelled → return
2 msgs := Read(stream, "workers", consumer, Batch, Block)
     error → sem.Release(Batch); log Warn; sleep with backoff (ctx-aware); continue
3 sem.Release(Batch - len(msgs))
4 claimed := ClaimBatch(ids(msgs), Lease, Skew)
     error → release len(msgs); DON'T ack (the entries stay pending; reclaim retries them); continue
5 for each msg: claimed? → jobs <- d (with StreamID set)
                otherwise → collect for ack
6 AckDel(unclaimed); sem.Release(len(unclaimed))
```

**Gotchas:**
- A stream can hold the same delivery ID twice (sweeper duplicates, A3). The claim returns one row; match it to the **first** message with that ID and treat the second as unclaimed, so it's acked.
- `ReclaimIdle` must be comfortably larger than claim + send + flush for a healthy entry, or two pools keep stealing each other's in-flight entries. The claim makes that harmless (the second claim fails while the lease is valid), but it's wasted work. 60 s against a 10 s send timeout is plenty.
- The consumer name is `{hostname}-{pid}-{channel}-{priority}` (PLAN §24.4). Stable for the process's life, unique across restarts.
- **High pools never read bulk streams.** It's enforced by construction (one stream per pool), not by a check. That's the priority-isolation guarantee.

**Tests:** in `integration_test.go`, because the pool's value is in its interaction with real Redis and Postgres. A unit test with fakes covers the duplicate-ID case and the "claim error doesn't ack" case.

**Learn:** bounded concurrency with a weighted semaphore, and graceful shutdown by closing channels in dependency order. Draw the goroutine diagram yourself before writing the code; if you can't say who closes each channel, the code will leak.

### `internal/worker/sweeper.go`

**Built:** Day 4

**Purpose:** rebuild lost queue state from Postgres. **This loop is what makes Redis disposable.** (PLAN §10 as redesigned by A3 and A4.)

```go
type sweepStore interface {
    TryAdvisoryLock(ctx context.Context, key int64) (unlock func(), ok bool, err error) // A9
    NeverEnqueued(ctx context.Context, olderThan time.Duration, limit int) ([]queue.Item, error)     // R1
    ExpireLeases(ctx context.Context, limit int) ([]queue.Item, error)                               // R2
    PromoteScheduled(ctx context.Context, horizon time.Duration, limit int) ([]queue.DelayedItem, error) // R3
    ActivePage(ctx context.Context, after Cursor, limit int) ([]ActiveRow, Cursor, error)            // R4
    Stale(ctx context.Context, staleAfter time.Duration, limit int) ([]queue.Item, error)            // R5
    MarkEnqueued(ctx context.Context, ids []uuid.UUID) error
    // R6, R7 (fan-out chunks) are added in Day 9 (`internal/store/postgres/broadcasts.go`)
}

type sweepQueue interface {
    Enqueue(ctx context.Context, items []queue.Item) error
    Delay(ctx context.Context, items []queue.DelayedItem) error
    Epoch(ctx context.Context) (string, bool, error)
    InitEpoch(ctx context.Context, candidate string) (string, error)
}

type Sweeper struct { /* store, queue, cfg (Interval, StaleAfter, Horizon, Batch, PassBudget), log, metrics, ids */ }

func (s *Sweeper) Run(ctx context.Context) error // run.Every(ctx, "sweeper", Interval, …, s.pass)
```

**One pass:**

```
unlock, ok := TryAdvisoryLock(lockKeySweeper)     not ok → return nil (another replica sweeps)
defer unlock()
_, present, err := Epoch()                        err → return err (Redis down: nothing to repair into)
if !present:
    R4 rebuild: page through ActivePage (status PENDING/RETRY, keyset on (status, next_attempt_at, id))
                due rows → Enqueue; future rows → Delay at next_attempt_at
                (Day 9: + every chunk below ENQUEUED)
    InitEpoch(new uuid)                           only after the rebuild finished
    metrics: notif_sweeper_rebuilds_total++
R2 ExpireLeases  → Enqueue → MarkEnqueued        before R1, so expired rows are re-queued this pass
R1 NeverEnqueued → Enqueue → MarkEnqueued
R3 PromoteScheduled → Delay → MarkEnqueued
R5 Stale         → Enqueue (Stale already bumped enqueued_at in its UPDATE)
each rule: loop pages of Batch (5,000) until a short page or PassBudget (50,000 rows) is spent
metrics: notif_sweeper_repairs_total{rule}
```

**Gotchas:**
- The pass must be **idempotent**. Running it twice in a row, or on two replicas at once (if the lock were broken), may create duplicate stream entries but never a wrong state. Every rule is "make sure an entry exists", never "move this row on the assumption that nothing else will".
- `PassBudget` bounds one pass, so a huge repair can't hold the advisory lock, and its connection, for minutes. The next pass continues where the keyset left off.
- Lock key: a constant `int64` derived from a string (`fnv64("notify:sweeper")`), defined once in `store/postgres/locks.go` so nobody else reuses it by accident.

**Tests:** integration (`internal/worker/integration_test.go`) for each rule in isolation (insert rows in the shape the rule detects, run one pass, assert stream or ZSET contents and row state), plus:
- A `PENDING` row with `next_attempt_at` 30 minutes ahead and `enqueued_at` an hour ago is **not** re-added by any rule (the A2/A3 regression test).
- Epoch missing → rebuild → epoch set; second pass → no rebuild.

### `internal/worker/integration_test.go`

**Built:** Day 4

**Purpose:** prove the guarantees in PLAN §2 against real Postgres and Redis, with an `httptest` sink (a tiny in-test ledger) behind the sink sender.

| Test | Steps | Asserts |
|---|---|---|
| `TestSendsEachDeliveryOnce` | 1,000 `PENDING` deliveries enqueued; two pools on the same stream | all `SENT`; ledger 1,000 unique, 0 duplicates |
| `TestRetryThenSuccess` | Sender script `503, 503, 200` | `attempts = 3`, `SENT`, events `attempt_failed ×2, retry_scheduled ×2, sent` |
| `TestWorkerDiesAfterClaim` | Claim directly via the store with a 1 s lease and never write an outcome; run one sweeper pass after 1 s; run a pool | `SENT`, attempts 2, ledger 1 |
| `TestStaleOutcomeIsFenced` | A1 scenario end to end with a sender that blocks past the lease | one `SENT`, one `stale_outcome` event; ledger shows 2 (the measured duplicate) |
| `TestRedisWipe` | 10,000 deliveries enqueued; pools stopped; `FLUSHALL`; one sweeper pass; pools started | all `SENT`; ledger missing = 0; `notif_sweeper_rebuilds_total = 1` |
| `TestScheduledNotSentEarly` | `PENDING` with `next_attempt_at = now+2s` and a stray stream entry | not sent before 2 s; sent after the mover delivers it |
| `TestCancelledIsNotSent` | Row `CANCELLED` while its ID is in the stream | entry acked; ledger 0 |
| `TestShutdownDrains` | Sender with 500 ms latency; cancel the pool's ctx mid-batch | in-flight sends complete and are `SENT`; nothing left `SENDING` |
| `TestXAutoClaim` | Consumer A reads and never acks; pool B with `ReclaimIdle = 100ms` | `SENT` by B |

Run with `-race`. `TestRedisWipe` is the Day 4 exit criterion; don't move on until it's green.

**Learn:** this suite is your evidence for the blog's guarantees table. Each row of PLAN §2's table should map to at least one test here or in Day 9/10. Write that mapping in a comment at the top of the file.

### `internal/worker/schedule_test.go`

**Built:** Day 8

**What already exists:** `plan` sets `next_attempt_at` from `send_at` and chooses `SCHEDULED` / delayed / immediate (`internal/dispatch/plan.go`); the sweeper promotes `SCHEDULED` rows into the delayed queue (R3, `internal/worker/sweeper.go`); the claim refuses rows that aren't due (A2, `internal/store/postgres/claim.go`); the processor expires deliveries whose `expires_at` has passed (`internal/worker/processor.go`).

**What this entry adds:**

1. **Don't schedule a retry past expiry.** In `Policy.Decide` (`internal/worker/policy.go`): if the retry time computed for a `RETRY` is after `d.ExpiresAt`, return `EXPIRED` now instead. Without it, a 5-minute OTP that fails at minute 4 is retried at minute 7, claimed, and only then expired; with it, the outcome is honest immediately and the queue carries less dead work.
2. **Expired before promotion.** R3 (`PromoteScheduled`) skips rows whose notification has already expired and marks them `EXPIRED` in the same statement (join `notifications`, `expires_at < now()`).
3. **Edge cases from PLAN §22:** `send_at` in the past is treated as now (`internal/dispatch/service.go`); more than 30 days out → `400` (`internal/dispatch/service.go`); `expires_at` before `send_at` → `400` (`internal/dispatch/command.go`).

**Tests:** `test/e2e` style integration in `internal/worker/schedule_test.go`, using real Postgres, Redis, mover and sweeper with short intervals:

| Case | Expect |
|---|---|
| `expires_at = now − 1s` at claim time | `EXPIRED`, sink ledger 0 |
| Sender script `503` forever, `expires_at = now + 3s`, backoff base 2 s | ends `EXPIRED` within ~3 s, never `FAILED max_attempts` |
| `send_at = now + 3s` | `PENDING` with a delayed entry; not sent at +2 s; sent by +4 s |
| `send_at = now + 2h` with `SCHEDULE_HORIZON = 2s` for the test | `SCHEDULED` → promoted by R3 → sent at `send_at` |
| Stray stream entry for a future `send_at` (A2) | not sent early |

### `internal/worker/retention.go` + `internal/store/postgres/retention.go`

**Built:** Day 8

**Purpose:** keep the event log and idempotency data bounded (PLAN §6 "Retention job").

```go
type Retention struct { /* store, cfg (EventsTTL 30d, ReceiptsTTL 7d, ResponseTTL 7d, Batch 10k), log */ }
func (r *Retention) Run(ctx context.Context) error // run.Every(ctx, "retention", 1h, …); work only if ≥ 24h since the last run
```

Each step deletes in batches with a short pause between them, so retention never holds long locks or floods the WAL:

```sql
DELETE FROM delivery_events
 WHERE id IN (SELECT id FROM delivery_events WHERE at < now() - $1::interval LIMIT $2);
```

The same for `pending_receipts`, and `UPDATE notifications SET response = NULL WHERE created_at < now() - $1 AND response IS NOT NULL` in batches. Guarded by `LockRetention` (`internal/store/postgres/locks.go`). The last-run time is stored in a one-row `maintenance` table, so a restart doesn't run it twice in a day.

**Idempotency after the window.** Once `response` is cleared, a replay can't return the stored body. Define the behaviour explicitly: same key and same hash → `409 idempotency_window_expired`; different hash → `422 idempotency_key_reused` as before. Add the code to the error table in PLAN §15 and to `pkg/client` (treated as permanent).

**Deviation (as built):**
- **Where it runs.** Retention runs in the process with the `sweeper` role, so there's no new `WORKER_ROLES` value. It checks hourly and runs when the `maintenance` row is more than 24h old.
- **Old events.** `delivery_events` has no index on `at`, and adding one would cost insert throughput. So old events are found by id: the boundary is the first id newer than the cutoff, found by walking the primary key from the oldest row, and everything below it goes. That's exact to within the few seconds between an event's `at` and its insert.
- **Responses.** Cleared through a new partial index, `notifications_response_held` (migration `00004`).
- **Config.** `RETENTION_EVENTS` (default 720h), `RETENTION_RECEIPTS` (168h), `RETENTION_RESPONSES` (168h, the idempotency window) and `RETENTION_BATCH` (10000). Each must be at least 24h.
- **Client error code.** `pkg/client` must treat `409 idempotency_window_expired` as permanent (Day 12).

**Learn:** at real scale you'd partition `delivery_events` by month and drop old partitions, which is instant and produces no dead tuples. Batched `DELETE` is the right tool at this size; note the crossover in the blog's "what I'd do at real scale" section (PLAN §21).

## `internal/fanout/`: broadcasts

State machine (A19): `ACCEPTED → FANNING_OUT → DISPATCHED → COMPLETED`, plus `CANCELLING → CANCELLED`. Chunks: `PENDING → COMMITTED → ENQUEUED` (A4).

### `internal/fanout/ports.go`

**Built:** Day 9

```go
// PlanTx is the work done inside the planning transaction (A19).
type PlanTx interface {
    Boundaries(ctx context.Context, a domain.Audience, size int) ([]Chunk, error)
    InsertChunks(ctx context.Context, id uuid.UUID, cs []Chunk) error
    SetStatus(ctx context.Context, id uuid.UUID, from, to domain.NotificationStatus) (bool, error)
}

// PlanRunner claims one due ACCEPTED broadcast (FOR UPDATE SKIP LOCKED) and runs fn in that
// transaction. found=false when there is nothing to plan.
type PlanRunner func(ctx context.Context, fn func(tx PlanTx, n *domain.Notification) error) (found bool, err error)

type store interface {
    CreateBroadcast(ctx context.Context, n *domain.Notification, body func(id uuid.UUID) ([]byte, error)) (inserted bool, existing dispatch.Existing, err error)
    MarkChunksFanoutEnqueued(ctx context.Context, id uuid.UUID, chunkNos []int) error
    Broadcast(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (*domain.Notification, error)
    CategoryDefaults(ctx context.Context, category string) (map[domain.Channel]bool, error)
    ChunkRecipients(ctx context.Context, n *domain.Notification, c Chunk) ([]prefs.Recipient, error)
    CommitChunk(ctx context.Context, id uuid.UUID, chunkNo int, ds []domain.Delivery) (CommitResult, error) // A7
    FinishChunk(ctx context.Context, id uuid.UUID, chunkNo int) (lastChunk bool, err error)
    Progress(ctx context.Context, id uuid.UUID) (Progress, error)
    RequestCancel(ctx context.Context, id uuid.UUID) (domain.NotificationStatus, error)
    // finaliser (`internal/fanout/finaliser.go`)
    CancelPendingBatch(ctx context.Context, id uuid.UUID, limit int) (int64, error)
    Finalise(ctx context.Context) (Finalised, error)
}

type catalog interface {
    Active(ctx context.Context, key string) (template.Meta, error)
    Version(ctx context.Context, key string, version int) (template.Meta, error) // immutable: cached for ever
}
```

**Note:** `catalog.Version` is new. Chunk workers need the **pinned** version's channels, not the currently active one. Add it to `template.Catalog` (`internal/template/catalog.go`) with an unbounded cache, which is safe because versions are immutable.

### `internal/fanout/types.go`

**Built:** Day 9

```go
type Chunk struct {
    No               int
    StartSeq, EndSeq int64 // inclusive users.seq range
}

type CommitResult struct {
    Pending []queue.Item // PENDING deliveries to XADD (empty when cancelled or already enqueued)
    Created int
    Skipped bool         // chunk was already ENQUEUED, or the broadcast is cancelling
}

type Progress struct {
    Status                  domain.NotificationStatus
    ChunksTotal, ChunksDone int
    ByStatus                map[domain.Status]int64
}

type BroadcastCommand struct {
    IdempotencyKey string
    TemplateKey    string
    Channels       []domain.Channel
    Audience       domain.Audience
    Data           map[string]any
    SendAt         *time.Time
}
```

`q:fanout` entries carry `n=<notification id>` and `c=<chunk no>`; add `queue.FanoutItem` and `Read`/`AckDel` support for that shape to `queue/streams.go`.

### `internal/fanout/service.go`

**Built:** Day 9

**Purpose:** the API side: create, read progress, cancel (PLAN §9).

```go
func (s *Service) Create(ctx context.Context, clientID uuid.UUID, cmd BroadcastCommand) (dispatch.Result, error)
func (s *Service) Progress(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (Progress, error)
func (s *Service) Cancel(ctx context.Context, id uuid.UUID) (domain.NotificationStatus, error)
```

**Create:** the same idempotency pattern as dispatch (`internal/dispatch/service.go`): fast-path lookup, validation, then `INSERT … ON CONFLICT` with the response body saved in the same statement. One row, status `ACCEPTED`, priority `bulk`. **No user is touched**, which is why the latency is independent of audience size.

- Validate the audience (`Audience.Validate`, `internal/domain/notification.go`) and the template; required vars are checked against `data` only. Broadcast data is the same for every recipient, so per-user values come from `.user` in the template, never from `data`.
- `send_at` is supported: the planner only claims broadcasts whose `coalesce(send_at, created_at) <= now()`. Scheduled broadcasts fall out of the design for free.

**Cancel** is **asynchronous** (a deviation from PLAN §24.7's "on request"): it sets `CANCELLING` and returns `202`. Cancelling a million rows in batches of 10k takes many seconds, more than an HTTP request should hold; the finaliser (`internal/fanout/finaliser.go`) does the batches. `RequestCancel` on a `COMPLETED` or `CANCELLED` broadcast returns `409`.

### `internal/fanout/planner.go`

**Built:** Day 9

**Purpose:** split an audience into chunks, in one transaction (A19).

```go
type Planner struct { /* runPlan PlanRunner, store, queue, cfg (Chunk 1000, Poll 1s), log, metrics */ }

func (p *Planner) Run(ctx context.Context) error // run.Every(Poll): planOne until it returns false
func (p *Planner) planOne(ctx context.Context) (bool, error)
```

**planOne:**

```
found := runPlan(func(tx, n):
    chunks := tx.Boundaries(n.Audience, Chunk)
    if len(chunks) == 0 { tx.SetStatus(ACCEPTED → DISPATCHED); return }   // empty audience
    tx.InsertChunks(n.ID, chunks)
    tx.SetStatus(ACCEPTED → FANNING_OUT))
after commit:
    queue.Enqueue(fanout items for every chunk)
    store.MarkChunksFanoutEnqueued(id, all chunk numbers)    // R6 repairs a crash before this (A4)
```

**Boundaries: one query instead of PLAN's 1,000.** PLAN §9 walks the index with one `OFFSET 999` query per chunk. A window function computes every boundary in one pass:

```sql
SELECT chunk_no, min(seq) AS start_seq, max(seq) AS end_seq
  FROM (SELECT seq, (row_number() OVER (ORDER BY seq) - 1) / $1 AS chunk_no
          FROM users
         WHERE <audience filter>) t
 GROUP BY chunk_no
 ORDER BY chunk_no
```

For `all`, Postgres reads the `users.seq` unique index in order (an index-only scan once the visibility map is set), so the window needs no sort. Check with `EXPLAIN (ANALYZE, BUFFERS)` on the 1M seed in Day 10. The audience filter is built from a fixed set of shapes, never by string concatenation of user input:
- `all`: no filter.
- `attrs`: `attrs @> $2::jsonb` (uses the GIN index, then sorts the matches).
- `user_ids`: `id = ANY($2::text[])`.

**Gotchas:**
- A chunk is a **range of `seq`** containing at most `Chunk` matching users. The chunk worker re-applies the same filter within the range, so filtered audiences work with no extra state.
- Users created after planning have a larger `seq` than any chunk, so they're excluded. Broadcasts are a snapshot of the audience at planning time. Write that in the API doc.
- The transaction holds a row lock on the notification for the duration of the boundaries query (sub-second at 1M). A cancel request in that window waits for it, which is fine.

**Tests:** 2,500 users and chunk size 1,000 → 3 chunks covering exactly those users; `attrs` filter; `user_ids` with unknown IDs (ignored); empty audience → `DISPATCHED` with no chunks; a broadcast with a future `send_at` isn't planned; two planners racing → each broadcast planned once; a planner error mid-transaction → status still `ACCEPTED`, no chunks (A19).

### `internal/fanout/chunker.go`

**Built:** Day 9

**Purpose:** turn one chunk into delivery rows and queue entries, idempotently (PLAN §9 "Chunk worker", A4, A7).

```go
type Chunker struct { /* store, queue, watermark, catalog, clock, ids, cfg (Workers 4, MaxAttempts), log, metrics */ }

func (c *Chunker) Run(ctx context.Context) error // Workers goroutines reading q:fanout (group "fanout"), plus a reclaimer
func (c *Chunker) process(ctx context.Context, id uuid.UUID, chunk int) error
```

**process:**

```
1 watermark.Wait(ctx)                                   backpressure
2 n := store.Broadcast(id)    (cached ~1 min per id)    CANCELLING/CANCELLED → CommitChunk will skip; fine
3 meta := catalog.Version(n.TemplateKey, n.TemplateVersion); defaults := CategoryDefaults(category) (cached)
4 recipients := store.ChunkRecipients(n, chunk)         one query, ≤ 1000 users
5 for each recipient: prefs.Resolve → deliveries
      PENDING rows: NextAttemptAt = now, EnqueuedAt = now (A4: repair is per chunk), Priority bulk
      SKIPPED rows are inserted too: "why didn't user X get it?" has an answer (PLAN §9)
6 res := store.CommitChunk(id, chunk, deliveries)       one tx (below)
7 queue.Enqueue(res.Pending)                            crash here → chunk stays COMMITTED → R7
8 last := store.FinishChunk(id, chunk)                  COMMITTED → ENQUEUED; last chunk → FANNING_OUT → DISPATCHED
9 AckDel the q:fanout entry
```

**Crash table** (every row must end with exact counts):

| Crash after | State | Recovery |
|---|---|---|
| Step 1–5 | Chunk `PENDING`, entry pending in `q:fanout` | `XAUTOCLAIM` → re-run from step 1 |
| Step 6 | Chunk `COMMITTED`, rows inserted | Reclaimed entry re-runs: `CommitChunk` sees `COMMITTED`, inserts nothing, **returns the chunk's current `PENDING` items** → step 7. Or R7 does the same. |
| Step 7 | Chunk `COMMITTED`, entries in streams | Same as above; duplicate stream entries are harmless |
| Step 8 | Chunk `ENQUEUED` | Re-run: `CommitChunk` returns `Skipped`; just ack |

**Gotchas:**
- Step 5 runs `prefs.Resolve` up to 3,000 times per chunk in Go: microseconds. Doing the same in SQL would be faster still but would duplicate the preference logic in two languages. One implementation of the rules is worth the CPU.
- Use the template meta from the **pinned** version (step 3). A template republished mid-broadcast must not change which channels later chunks get (PLAN §22).
- With `Workers = 4` and 1,000-user chunks, four chunks are in flight at most. That bounds memory and Postgres load; tune it in Day 10.

**Tests:** in 9.10.

### `internal/fanout/finaliser.go`

**Built:** Day 9

**Purpose:** the slow, periodic state transitions (PLAN §24.7 "Completion check" and "Broadcast cancel").

```go
type Finaliser struct { /* store, lock, cfg (Interval 10s, CancelBatch 10k), log, metrics */ }
func (f *Finaliser) Run(ctx context.Context) error // run.Every, guarded by LockCompletion
```

Each pass, for broadcasts only:
1. **Cancel:** for each `CANCELLING` broadcast, `CancelPendingBatch` in batches of 10k (`SCHEDULED`, `PENDING`, `RETRY` → `CANCELLED`, plus a `cancelled` event per row via a CTE) until a batch returns 0, then `CANCELLING → CANCELLED`. Deliveries already `SENDING` finish (PLAN §9).
2. **Dispatched fallback:** `FANNING_OUT` broadcasts with no chunk below `ENQUEUED` → `DISPATCHED` (in case the worker that finished the last chunk crashed before step 8).
3. **Complete:** `DISPATCHED` broadcasts with no active delivery → `COMPLETED`, using `deliveries_progress`:
   ```sql
   UPDATE notifications n SET status = 'COMPLETED'
    WHERE n.type = 'broadcast' AND n.status = 'DISPATCHED'
      AND NOT EXISTS (SELECT 1 FROM deliveries d
                       WHERE d.notification_id = n.id
                         AND d.status IN ('SCHEDULED','PENDING','SENDING','RETRY'))
   ```

**Gotchas:** why cancellation is safe against in-flight chunks is A7; link it in the doc comment rather than re-explaining.

### `internal/fanout/integration_test.go`

**Built:** Day 9

Real Postgres + Redis, the planner, chunker, finaliser, sweeper and a worker pool with the sink sender.

| Test | Asserts |
|---|---|
| `TestBroadcast10k` | 10,000 users × resolved channels = exact row count; no duplicates (`GROUP BY notification_id, user_id, channel HAVING count(*) > 1` is empty); status `COMPLETED`; ledger = number of `SENT` rows |
| `TestChunkCrashAfterCommit` | A queue double that fails `Enqueue` once → chunk stays `COMMITTED` → R7 repairs → exact counts |
| `TestCancelMidBroadcast` | Cancel after ~30% sent → final state `CANCELLED`; no delivery has `sent_at` after the cancel timestamp unless it was `SENDING` at that moment |
| `TestUnsubscribeMidBroadcast` | Disable marketing/email for user X mid-run → X's later deliveries `SKIPPED opted_out` (claim-time re-check) |
| `TestRedisWipeDuringFanout` | `FLUSHALL` after half the chunks → completes, exact counts (**A4 regression**) |
| `TestTemplatePublishedMidBroadcast` | Publish v2 with different channels mid-run → every delivery uses v1's channels |
| `TestEmptyAudience` / `TestAttrsAudience` / `TestUserIDsAudience` | Correct audiences |
| `TestBackpressure` | High watermark 500 → `XLEN` of bulk streams never exceeds ~500 + one chunk during the run |

**Deviation (as built, Day 9):**
- **Types live in `domain`.** `Chunk`, `ChunkRef`, `ChunkRecipient`, `ChunkCommit` (was `CommitResult`), `BroadcastProgress` and `Finalised` are in `internal/domain/broadcast.go`, so the store returns domain values and never imports `fanout`. `ChunkCommit.Pending` is `[]domain.QueuedRef`; the chunker turns it into `queue.Item`s.
- **No `CategoryDefaults`.** `ChunkRecipients` computes the effective preference in SQL with the same expression as `RecipientState`, so there is one rule in one place and no per-broadcast cache. The cost is a subquery per user over the category's three default rows.
- **`Chunk(ref)`.** The `q:fanout` entry carries only `n` and `c`, so the chunker reads the chunk's seq range with one primary-key lookup.
- **Fan-out rows use the database clock.** `next_attempt_at` and `enqueued_at` are both `now()` in the insert (A11); the chunker doesn't set them.
- **Back-pressure is checked before the read**, not after. An entry held while the streams drain would sit pending and be reclaimed by another worker.
- **`FinishChunk` doesn't lock the notification.** Two workers finishing the last two chunks at once can each see the other's chunk still `COMMITTED`, and neither moves the broadcast to `DISPATCHED`. Locking the row would serialise every finish with every in-flight `CommitChunk`. Instead, the finaliser's fallback (step 2) makes the move within one interval.
- **Cancel settles only when idle.** `MarkCancelled` moves `CANCELLING → CANCELLED` only once no delivery is active. A `SENDING` row whose attempt fails becomes `RETRY`, and the next pass must still cancel it. It also closes the broadcast's open chunks, so R6 and R7 stop repairing them.
- **R7 bumps `committed_at`** as it takes a chunk, so a repair that fails is retried after the grace period rather than on every pass. R6 is a plain select followed by `MarkChunksFanoutEnqueued`, like R1.
- **The R4 rebuild** also rewrites every `PENDING` chunk's `q:fanout` entry (`PendingChunks`, a keyset over the primary key). `COMMITTED` chunks need nothing: `ActivePage` already restores their deliveries, and R7 finishes them.
- **Index.** `notifications_broadcast_open (status, created_at) WHERE type = 'broadcast' AND status NOT IN ('COMPLETED','CANCELLED')`, in migration `00005`, serves the planner and the finaliser.
- **Role and config.** A new `WORKER_ROLES` value, `fanout`, runs the planner, chunker and finaliser. The config keys are `FANOUT_CHUNK`, `FANOUT_WORKERS`, `FANOUT_PLAN_POLL`, `FANOUT_HIGH_WATERMARK`, `FANOUT_LOW_WATERMARK`, `FANOUT_FINALISE_EVERY`, `FANOUT_CANCEL_BATCH`, `FANOUT_CHUNK_GRACE` and `FANOUT_CHUNK_REQUEUE`.
- **Routes.** Creating and cancelling a broadcast need the admin scope. `GET /v1/broadcasts/{id}` works with a send key and is scoped to the caller's own client (A13).
- **Tests not written as integration tests.** `TestUnsubscribeMidBroadcast` is covered by the worker's claim-time opt-out check (`processor_test.go`), and the audience tests by the store tests (`broadcasts_test.go`). The fan-out integration tests settle deliveries with SQL instead of running worker pools.

## `internal/provider/`: the sender contract and its middlewares

Each provider gets its own chain, outermost first: **breaker → chaos → rate limit → client**. The breaker sits outside chaos so injected failures open it; the rate limiter sits inside so a request the breaker rejects doesn't consume a token. For SMS, `Failover` sits above the two provider chains. Composition happens in `cmd/worker/senders.go`.

### `internal/provider/provider.go`

**Built:** Day 4

**Purpose:** the interface every channel client implements and every decorator wraps (PLAN §11, §24.5).

```go
type Message struct {
    DeliveryID string
    Channel    domain.Channel
    Priority   domain.Priority
    Email      *EmailContent
    Push       *PushContent
    SMS        *SMSContent
    ExpiresAt  *time.Time
}

type EmailContent struct {
    To, Subject, Text, HTML string
    Headers                 map[string]string // List-Unsubscribe, …
}

type PushContent struct {
    Devices     []domain.Device
    Title, Body string
    Link        string
    Data        map[string]string
    TTL         time.Duration
}

type SMSContent struct {
    To             string                       // E.164
    Body           string                       // used by providers that take text (Twilio)
    ProviderParams map[string]map[string]string // used by providers that render (MSG91)
}

type DeviceResult struct {
    Token string
    Err   error // nil = accepted
}

type Result struct {
    Provider      string
    ProviderMsgID string
    Devices       []DeviceResult // push only
    FailoverFrom  string         // set by sms.Failover
}

type Sender interface {
    Name() string
    Send(ctx context.Context, m Message) (Result, error)
}

type Middleware func(Sender) Sender

// Chain(c, a, b, d) == d(b(a(c))): the first middleware listed is innermost.
func Chain(s Sender, mws ...Middleware) Sender
```

**Gotchas:** a decorator must preserve `Name()` of what it wraps, or metrics label everything `breaker`. Write a test that `Chain(fake, mw1, mw2).Name() == fake.Name()`.

### `internal/provider/errors.go`

**Built:** Day 4

**Purpose:** the error model, the only thing the retry policy looks at (PLAN §24.5).

```go
type Kind uint8

const (
    KindRetryable Kind = iota
    KindPermanent
    KindInvalidAddress
)

type Error struct {
    Kind       Kind
    Code       string        // "UNREGISTERED", "smtp_550", "http_503", "chaos" …
    RetryAfter time.Duration
    Err        error
}

func (e *Error) Error() string
func (e *Error) Unwrap() error

func Retryable(code string, after time.Duration, err error) error
func Permanent(code string, err error) error
func InvalidAddress(code string, err error) error

// OpenError is returned by the breaker without a network call.
type OpenError struct{ Provider string; Remaining time.Duration }

// Classify maps any error to a Kind and a minimum retry delay.
func Classify(err error) (Kind, time.Duration)

// FromHTTP builds an error from a non-2xx response: 429 and 5xx are retryable
// (honouring Retry-After as seconds or an HTTP date), other 4xx are permanent.
func FromHTTP(status int, header http.Header, body []byte) error
```

**`Classify` rules, in order:**
1. `nil` → not called (the caller checks).
2. `errors.As(*OpenError)` → Retryable, `Remaining`.
3. `errors.As(*Error)` → its `Kind`, its `RetryAfter`.
4. `context.DeadlineExceeded`, `context.Canceled`, any `net.Error`, `io.ErrUnexpectedEOF`, `syscall.ECONNRESET` → Retryable, 0. **These are ambiguous**: the provider may have accepted the request before the connection died. Retrying may duplicate (PLAN §22). Comment it here, where the decision is made.
5. Anything else → Retryable, 0. Unknown errors are retried because "permanent" is a claim you should only make when the provider told you so.

**Gotchas:** with `errors.Join(err1, err2)` (failover, `internal/channel/sms/failover.go`), `errors.As` finds the **first** match in the tree. If the primary's `*Error` is retryable and the secondary's is permanent, the joined error classifies as retryable. That's the behaviour you want ("both providers failed; try again later"), but write a test that pins it.

**Tests:** table for every rule; `FromHTTP` with `Retry-After: 120`, with an HTTP date, with garbage (ignored), with no header; 400, 401, 404, 429, 500, 503.

### `internal/provider/providertest/scripted.go`

**Built:** Day 4

**Purpose:** a scripted fake sender for tests across packages.

```go
type Step struct {
    Res   provider.Result
    Err   error
    Delay time.Duration
}

type Scripted struct {
    name  string
    mu    sync.Mutex
    steps []Step  // consumed in order; the last step repeats
    calls []provider.Message
}

func New(name string, steps ...Step) *Scripted
func (s *Scripted) Calls() []provider.Message
```

`Send` honours `ctx` during `Delay`, so tests can check timeout handling.

### `internal/provider/breaker.go`

**Built:** Day 7

**Purpose:** stop calling a provider that is failing, and probe it before trusting it again (PLAN §11.3, §24.5).

```go
type BreakerConfig struct {
    Window      time.Duration // 30s
    MinRequests int           // 20
    FailRatio   float64       // 0.5
    Consecutive int           // 5
    OpenFor     time.Duration // 30s
}

type State int8 // Closed, Open, HalfOpen

func Breaker(cfg BreakerConfig, c clock.Clock, m *Metrics) Middleware

type breaker struct {
    next  Sender
    cfg   BreakerConfig
    clock clock.Clock

    mu            sync.Mutex      // guards everything below
    state         State
    buckets       []bucket        // len = Window in seconds; ring indexed by unix second
    consecutive   int
    openedAt      time.Time
    probeInFlight bool
}

type bucket struct {
    sec       int64
    ok, fail  int
}
```

**Send:**

```go
func (b *breaker) Send(ctx context.Context, m Message) (Result, error) {
    probe, err := b.allow()           // under mu; no I/O
    if err != nil {
        return Result{Provider: b.next.Name()}, err // *OpenError{Remaining}: no network call
    }
    res, sendErr := b.next.Send(ctx, m)
    b.record(probe, sendErr)          // under mu; always runs, so a probe slot can't leak
    return res, sendErr
}
```

**State machine:**

| State | `allow` | `record(ok)` | `record(fail)` |
|---|---|---|---|
| Closed | allow | count ok, `consecutive = 0` | count fail, `consecutive++`; trip if `consecutive ≥ Consecutive` or (`total ≥ MinRequests` and `fail/total ≥ FailRatio`) |
| Open | if `now − openedAt ≥ OpenFor` → HalfOpen + this call is the probe; else `*OpenError{Remaining}` | n/a | n/a |
| HalfOpen | allow only if no probe in flight | → Closed, reset buckets | → Open, `openedAt = now` |

**What counts as a failure:** only `KindRetryable` (PLAN §24.5). A `Permanent` or `InvalidAddress` error means the provider answered and judged the request; counting it would let a batch of invalid phone numbers open the breaker on a healthy provider. `context.Canceled` from our own shutdown counts as neither.

**Gotchas:**
- Sum only buckets whose `sec` is within the window; a ring slot left from 40 seconds ago must be ignored, not added.
- State is **per process** (PLAN §24.5). Two replicas trip independently; the metric carries the instance label.
- Never call `next.Send` while holding `mu`. The breaker would serialise every send to the provider.

**Metrics:** `notif_breaker_state{provider}` gauge (0 closed, 1 half-open, 2 open); `notif_breaker_transitions_total{provider,to}`.

**Tests:** `breaker_test.go` with the Manual clock and a scripted sender.
- 19 failures out of 19 → still closed (below `MinRequests`); the 20th trips it.
- 5 consecutive transport failures trip it regardless of ratio.
- Permanent errors never trip it.
- Open → `*OpenError` without calling `next`; `Remaining` decreases as the clock advances.
- After `OpenFor`, exactly one concurrent caller gets through (run 50 goroutines; count calls on the fake).
- Probe success → closed with a clean window; probe failure → open with a fresh `openedAt`.
- Failures older than the window don't count.

**Learn:** Michael Nygard's *Release It!* chapter on circuit breakers, and compare this design with `sony/gobreaker` after writing your own. Notice the decisions: what counts as failure, per-process state, the single half-open probe.

### `internal/provider/chaos.go` + `internal/queue/chaos.go`

**Built:** Day 7

**Purpose:** inject latency and errors into a provider chain at run time, from an admin endpoint, across all workers (PLAN §11.3).

```go
type ChaosSettings struct {
    ErrorRate float64       // 0..1
    Latency   time.Duration
}

type ChaosSource interface {
    Chaos(ctx context.Context, provider string) (ChaosSettings, error)
}

func Chaos(src ChaosSource, ttl time.Duration, rnd func() float64, m *Metrics) Middleware
```

`internal/queue/chaos.go` implements `ChaosSource` over the `chaos:{provider}` hash (`HGETALL`), plus `SetChaos` for the admin endpoint. It lives in `queue` because that package owns every Redis key in the catalogue (PLAN §24.9).

**Implementation:** cache the settings per provider for `ttl` (1 s) behind a mutex. On `Send`: sleep `Latency` (ctx-aware), then with probability `ErrorRate` return `provider.Retryable("chaos", 0, errChaos)` without calling `next`. A Redis error **disables** chaos (returns zero settings) and logs once per minute. Chaos must never be the reason sends fail when Redis is down.

**Tests:** fake source; `ErrorRate = 1` → never calls next; `0` → always; latency honours ctx cancellation; source error → no chaos; cache hit within TTL.

### `internal/provider/ratelimit.go`

**Built:** Day 7

**Purpose:** stay under each provider's rate limit (PLAN §24.5).

```go
// RateLimit allows rps requests per second per process, with the given burst.
func RateLimit(rps float64, burst int) Middleware
```

`rate.NewLimiter(rate.Limit(rps), burst)`; `Send` calls `Wait(ctx)`. `Wait` returns an error at once if the context deadline is sooner than the next token; wrap it as `provider.Retryable("local_rate_limit", 0, err)`.

**Gotchas:** the configured value is the **per-replica** share (`FCM_RPS` is per replica, PLAN §17). Document that in `.env.example`; a distributed limiter (your Month 2 project) would make it global.

**Tests:** `synctest` bubble: 10 rps, burst 1 → 11 sends take ≈ 1 s of virtual time; deadline too short → retryable error without sending.

## `internal/channel/`: provider clients and message builders

One package per channel, each with a client implementing `provider.Sender` and a builder implementing `worker.Builder`. On Day 4 every channel sends through `sinksender`; Days 5–7 replace one channel each.

### `internal/channel/sinksender/sender.go` + `internal/worker/basebuilder.go`

**Built:** Day 4

**Purpose:** a provider that posts the whole `provider.Message` as JSON to `cmd/sink`. It lets Day 4 run end to end before any real channel exists, and it stays as the `sink` provider option (PLAN §17) for benchmarks that should measure the pipeline, not a provider's HTTP format.

```go
func New(name, baseURL string, hc *http.Client) *Sender   // POST {base}/generic/{channel}
```

Errors via `provider.FromHTTP`; the response `{"id": "..."}` becomes `ProviderMsgID`.

Also add `worker.BaseBuilder` (in `worker/basebuilder.go`): the channel-agnostic mapping from `ClaimedDelivery + Rendered` to `provider.Message` (address, subject, text, HTML, title, body, devices, provider params, TTL from `expires_at`). Days 5–7's builders call it first and then add tracking.

### `internal/channel/email/mime.go`

**Built:** Day 5

**Deviation from PLAN §11.2 (as built):** no `go-mail`. The pool drives `net/smtp` itself (MAIL, RCPT, DATA), so every reply's stage is known exactly and `errors.go` classifies `*textproto.Error` by code and RFC 3463 enhanced status, with no dependence on a library's error fields. MIME is written with `mime/multipart` and `mime/quotedprintable` (`buildMessage`), deterministic under test. A `5xx` on `RCPT` suppresses the address only for an addressing status (`5.1.x`, or `550/551/553` without an enhanced code): a policy rejection such as `5.7.1 relay denied` is `Permanent`, so a relay misconfiguration can't suppress recipients. The sketches below show the original go-mail shapes.

**Purpose:** build the MIME message (PLAN §11.2).

```go
// buildMsg produces a multipart/alternative message (text + HTML) with our headers.
func buildMsg(from string, m provider.Message, msgIDDomain string) (*mail.Msg, error)
```

Headers:
- `Message-ID: <{delivery_id}@{SMTP_MSGID_DOMAIN}>`. This is the `provider_msg_id` that bounce processing in Weeks 3–4 matches on (PLAN §23).
- `List-Unsubscribe` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click`, when the builder set them.
- `Auto-Submitted: auto-generated` (RFC 3834), so auto-responders don't reply to notifications.
- `X-Notify-Delivery-ID` for debugging in Mailpit.

**Gotchas:** go-mail generates its own `Message-ID` by default. Set yours explicitly with its message-ID setter and assert the header in the golden test, or the bounce correlation silently breaks. Check the exact method names against the go-mail version you pin.

**Tests:** golden test of the serialised message, with the MIME boundary and `Date` normalised by a regexp before comparison.

### `internal/channel/email/pool.go`

**Built:** Day 5

**Purpose:** a fixed-size pool of persistent SMTP connections (PLAN §11.2).

```go
type Config struct {
    Host string; Port int; User string; Pass config.Secret; From string
    PoolSize, MaxPerConn int
    IdleCheck time.Duration // 30s
    MsgIDDomain string
}

type Pool struct {
    cfg   Config
    slots chan struct{}  // capacity PoolSize: limits open connections
    idle  chan *conn     // capacity PoolSize: connections ready for reuse
    dial  func(ctx context.Context) (*mail.Client, error)
}

type conn struct {
    c        *mail.Client
    sent     int
    lastUsed time.Time
}

func NewPool(cfg Config) *Pool
func (p *Pool) Name() string { return "smtp" }
func (p *Pool) Send(ctx context.Context, m provider.Message) (provider.Result, error)
func (p *Pool) Close() error
```

**Send:**

```
1 acquire: take from idle, or (if a slot is free) dial a new one; else wait on ctx
2 if idle > IdleCheck: RSET as a liveness probe; failure → discard, dial a new one
3 msg := buildMsg(...); err := conn.c.Send(msg)
4 err == nil → conn.sent++; sent ≥ MaxPerConn ? close : return to idle
  err != nil → classify (`internal/channel/email/errors.go`); a connection-level error (421, EOF, broken pipe) → discard
5 Result{Provider: "smtp", ProviderMsgID: "<id@domain>"}
```

**Gotchas:**
- A discarded connection must release its slot, or the pool shrinks to zero after `PoolSize` errors. Put slot release in one `discard` method and test it.
- `Close` drains `idle` and quits each connection; `cmd/worker` calls it after the pools have stopped.
- Per-connection message limits exist because many relays (Gmail included) cap messages per session. Reconnecting every 100 messages stays under them.

**Tests:** against Mailpit in testcontainers (PLAN §18): 200 messages through a pool of 4 → 200 in Mailpit, at most 4 concurrent connections (Mailpit's API reports them, or count dials); a server that returns `421` mid-session (use the sink's SMTP knob, `cmd/sink/`) → that message retryable, connection discarded, next message succeeds on a new connection.

### `internal/channel/email/errors.go`

**Built:** Day 5

**Purpose:** SMTP reply → provider error kind (PLAN §11.2).

| Condition | Kind | Code |
|---|---|---|
| `5xx` on `RCPT TO` | `InvalidAddress`; the policy sets `Outcome.Suppress`, so `ApplyOutcomes` adds `suppressions (email, address, 'invalid')` in the same transaction (PLAN §11.2) | `smtp_5xx_rcpt` |
| other `5xx` | `Permanent` | `smtp_5xx` |
| `4xx` (incl. `421`) | `Retryable` | `smtp_4xx` |
| dial error, TLS error, EOF, timeout | `Retryable` (ambiguous if after `DATA`) | `smtp_conn` |

Use go-mail's `*mail.SendError` (`errors.As`), which reports whether the error is temporary and which SMTP stage failed. Map from those fields, not from the error string.

**Tests:** one recorded reply per row (store them in `testdata/smtp_replies.txt`).

### `internal/channel/email/builder.go`

**Built:** Day 5

**Purpose:** add tracking to the base message (PLAN §11.2, §24.5 "Message builders").

```go
type Builder struct {
    Signer    *tracking.Signer
    PublicURL string
}

func (b Builder) Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error)

// UnsubscribeURL is "" for mandatory categories. cmd/worker uses it as the worker.MetaFunc
// so the template's {{.meta.unsubscribe_url}} and the header always agree.
func (b Builder) UnsubscribeURL(d domain.ClaimedDelivery) string
```

**Build:**
1. `m := worker.BaseBuilder{}.Build(d, r)`.
2. HTML: `RewriteLinks(html, b.trackClick(d.ID))`, then `InjectPixel(html, PublicURL + "/t/o/" + Token(open) + ".gif")`.
3. Unless `d.Mandatory`: `List-Unsubscribe: <{PublicURL}/u/{Token(unsubscribe)}>` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click`.
4. The text part is left alone. Rewriting URLs in plain text is fragile, and clicks from text-only clients are rare.

`trackClick` returns `{PublicURL}/t/c/{Token(click)}?u={url.QueryEscape(target)}&s={LinkSig(id, target)}`.

**Gotchas:** the meta function (`UnsubscribeURL`) and step 3 must use the same rule, which is why both live here. A template that prints an unsubscribe link on an OTP email would be a bug users notice.

**Tests:** mandatory delivery → no `List-Unsubscribe` header, no footer link; non-mandatory → both, with matching URLs; every rewritten link verifies with `VerifyLink`.

### `internal/channel/push/fcm.go`

**Built:** Day 6

**Purpose:** send one push delivery to every active device of the user (PLAN §11.1).

```go
type Config struct {
    ProjectID   string
    Endpoint    string        // https://fcm.googleapis.com, or the sink
    Credentials []byte        // service-account JSON; empty → static token (sink only)
    Concurrency int           // per-delivery device fan-out, default 4
    Timeout     time.Duration // per HTTP call
}

type FCM struct {
    cfg    Config
    hc     *http.Client
    tokens oauth2.TokenSource
}

func NewFCM(ctx context.Context, cfg Config, hc *http.Client) (*FCM, error)
func (f *FCM) Name() string { return "fcm" }
func (f *FCM) Send(ctx context.Context, m provider.Message) (provider.Result, error)
```

**Implementation:**
1. **Token source:** `google.CredentialsFromJSON(ctx, cfg.Credentials, "https://www.googleapis.com/auth/firebase.messaging")`, then `oauth2.ReuseTokenSource` (the credentials' source already caches; the wrapper makes it explicit). With empty credentials and a sink endpoint, use `oauth2.StaticTokenSource` with a dummy token, and **refuse** that combination when the endpoint is Google's (fail at start-up).
2. **HTTP client:** one shared `*http.Client` with a tuned `http.Transport`: `ForceAttemptHTTP2: true`, `MaxIdleConnsPerHost: 100`, `IdleConnTimeout: 90s`. HTTP/2 multiplexes many requests on few connections, which is what FCM wants.
3. **Per device:** `POST {Endpoint}/v1/projects/{ProjectID}/messages:send` with:
   ```json
   {"message":{
     "token":"…",
     "notification":{"title":"…","body":"…"},
     "data":{"delivery_id":"…","rt":"<push receipt token>","link":"<tracked link>"},
     "android":{"priority":"HIGH|NORMAL","ttl":"300s"},
     "webpush":{"headers":{"TTL":"300","Urgency":"high"},"fcm_options":{"link":"<tracked link>"}},
     "apns":{"headers":{"apns-expiration":"<unix>","apns-priority":"10"}}}}
   ```
   `priority` and `Urgency` come from the delivery priority; TTL from `expires_at` (capped at 4 weeks, FCM's maximum).
4. **Devices concurrently** with an `errgroup` limited to `Concurrency`. Collect a `DeviceResult` per token.
5. **Aggregate** (PLAN §11.1: `SENT` if at least one device accepted):
   - ≥ 1 accepted → `Result{Devices: all results, ProviderMsgID: first accepted message name}`, `err = nil`. Dead tokens are in `Devices` and get disabled by the policy (`internal/worker/policy.go`).
   - 0 accepted, all `InvalidAddress` → `provider.InvalidAddress("no_valid_device", …)` carrying the device results (so tokens are still disabled).
   - 0 accepted, any retryable → `Retryable` with the largest `Retry-After` seen.
   - otherwise → `Permanent`.

**Gotchas:**
- A user with 3 devices where 1 accepted and 2 timed out counts as `SENT`, and those 2 aren't retried. That's PLAN's rule and it's a reasonable product call (the user got it somewhere). Document it in the README guarantees section, because it's a place where "at least once" is per delivery, not per device.
- Don't log the token: it's a credential that can send pushes to that device. Log the device ID.
- Close response bodies on every path, including error paths (`bodyclose` lint catches some of this).

**Tests:** `fcm_test.go` with an `httptest.Server` replaying recorded FCM responses from `testdata/` (copy the error JSON shapes from FCM's REST reference): 200 success; 404 `UNREGISTERED`; 400 `INVALID_ARGUMENT`; 403 `SENDER_ID_MISMATCH`; 429 `QUOTA_EXCEEDED` with `Retry-After`; 503 `UNAVAILABLE`; a mixed 3-device user (one of each); the request body matches a golden file; the `Authorization` header carries the token.

**Learn:** OAuth2 service-account flow (a signed JWT exchanged for a short-lived access token), and why FCM v1 replaced the legacy server-key API (keys that never expire are a liability).

### `internal/channel/push/errors.go`

**Built:** Day 6

**Purpose:** FCM error response → provider error (PLAN §11.1).

FCM errors look like `{"error":{"code":404,"status":"NOT_FOUND","message":"…","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`. Map on `details[].errorCode` first, and fall back to the HTTP status:

| `errorCode` | Kind |
|---|---|
| `UNREGISTERED` | `InvalidAddress` (disable token) |
| `INVALID_ARGUMENT` | `Permanent` (but if it names the token field, `InvalidAddress`) |
| `SENDER_ID_MISMATCH` | `InvalidAddress` (the token belongs to another Firebase project) |
| `THIRD_PARTY_AUTH_ERROR` | `Permanent` (APNs/web-push credentials misconfigured) |
| `QUOTA_EXCEEDED` | `Retryable` + `Retry-After` |
| `UNAVAILABLE`, `INTERNAL` | `Retryable` + `Retry-After` |
| 401 (token expired mid-flight) | `Retryable`, and invalidate the cached token |

**Tests:** one recorded body per row.

### `internal/channel/push/builder.go`

**Built:** Day 6

**Purpose:** add receipt and click tracking to the push message (PLAN §24.5).

```go
type Builder struct {
    Signer    *tracking.Signer
    PublicURL string
}

func (b Builder) Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error)
```

`BaseBuilder` first, then `Data["delivery_id"]`, `Data["rt"] = Token(PurposePushReceipt, id)`, and `Link` replaced by the tracked click URL (`internal/channel/email/builder.go`'s `trackClick`), so push gets click tracking too. A delivery with no rendered link gets no `link` field.

### `internal/channel/sms/msg91.go`

**Built:** Day 7

**Purpose:** a client for MSG91's Flow API, run against the sink only (PLAN §0, §11.3).

```go
type MSG91Config struct {
    BaseURL string        // the sink
    AuthKey config.Secret
}

func NewMSG91(cfg MSG91Config, hc *http.Client) *MSG91
func (c *MSG91) Name() string { return "msg91" }
func (c *MSG91) Send(ctx context.Context, m provider.Message) (provider.Result, error)
```

**Implementation:**
- `POST {BaseURL}/api/v5/flow` with header `authkey`, JSON body with `template_id` and one recipient: `mobiles` (E.164 without the `+`) plus the rendered variables from `ProviderParams["msg91"]` (everything except `template_id`).
- **MSG91 renders the text, not us** (PLAN §11.3). Our `body_text` is ignored on this path; only the template ID and variables are sent.
- Response JSON `{"type":"success","message":"<request id>"}` → `ProviderMsgID = request id`. `{"type":"error",…}` is an error **even with HTTP 200**: map on `type`, not only on the status code.
- Also send the delivery ID as an extra recipient variable named `ref`, so the sink's ledger can count per delivery. Mark it in a comment as sink-specific; check MSG91's docs before ever pointing this at the real API.

**Gotchas:** copy the request and response shapes from MSG91's public API docs on the day (PLAN §11.3) and keep them as `testdata/msg91_*.json`. If their docs disagree with this sketch, the docs win.

**Tests:** recorded success; `type: error` with HTTP 200 → `Permanent` (or `InvalidAddress` when the message says the number is invalid); 5xx → retryable; request body golden file; the auth header is sent and never logged.

### `internal/channel/sms/twilio.go`

**Built:** Day 7

**Purpose:** Twilio's Messages API, with our own rendered body (PLAN §11.3).

```go
type TwilioConfig struct {
    BaseURL      string          // https://api.twilio.com or the sink
    AccountSID   string
    AuthToken    config.Secret
    From         string
    CallbackBase string          // PUBLIC_URL
}

func NewTwilio(cfg TwilioConfig, hc *http.Client) *Twilio
func (c *Twilio) Name() string { return "twilio" }
```

**Implementation:**
- `POST {BaseURL}/2010-04-01/Accounts/{sid}/Messages.json`, form-encoded `To`, `From`, `Body`, `StatusCallback={CallbackBase}/webhooks/twilio/status?d={delivery_id}`; HTTP basic auth `sid:token`.
- `201` → `ProviderMsgID = sid` from the JSON.
- Errors: Twilio returns `{"code":…, "message":…, "status":…}`. Map by code first: `21211` (invalid `To`) → `InvalidAddress`; `21610` (recipient replied STOP) → `InvalidAddress` (and a suppression in Weeks 3–4); `21608` (trial account, unverified number) → `Permanent`; `20429` or HTTP 429 → `Retryable` with `Retry-After`; 5xx → `Retryable`. Verify the codes against Twilio's error reference when you record the test fixtures.

**Deviation from PLAN §11.3:** PLAN adds `&s={hmac}` to the callback URL. Twilio already signs every callback (`X-Twilio-Signature`, `internal/receipts/twilio.go`), so the extra signature adds nothing; leave it out.

**Tests:** recorded responses per row; form body golden; basic auth header set.

### `internal/channel/sms/failover.go`

**Built:** Day 7

**Purpose:** primary → secondary within one attempt (PLAN §11.3, §24.5 sketch).

```go
func NewFailover(primary, secondary provider.Sender, m *Metrics) *Failover
func (f *Failover) Name() string { return "sms" } // the real provider is in Result.Provider
```

The body is PLAN §24.5's sketch. Metric `notif_failovers_total{from,to}`; the `failover` event is added by the policy from `Result.FailoverFrom` (`internal/worker/policy.go`).

**Gotchas:**
- A **timeout** on the primary is retryable, so it fails over, but the primary may have accepted the message before the connection died. The user can get the OTP twice, once from each provider. That's the right trade for an OTP (late is worse than twice), and it's another entry for the duplicates section of the README.
- With the primary's breaker open, `Send` returns `*OpenError` in microseconds, so the failover path costs nothing while the primary is down (PLAN §24.8 D).

**Tests:** primary ok → secondary not called; primary retryable → secondary result with `FailoverFrom`; primary permanent → secondary not called; both retryable → joined error classifies as retryable (pins the `internal/provider/errors.go` gotcha); primary `*OpenError` → secondary called.

**Deviation (as built):** a template with no `provider_params.msg91.template_id` can't go through MSG91 at all. That's neither "the provider is struggling" nor "the message is bad". MSG91 returns a `Permanent` error wrapping `provider.ErrUnsupported`; the failover tries the secondary on it, and only the secondary's verdict counts. The breaker counts it as an answer. The seed SMS templates now carry `msg91` params with placeholder template IDs (`hotel_<key>`): replace them with your DLT-registered IDs before using real MSG91. The provider list the chaos switch accepts is `config.ProviderNames()`, which a test in `cmd/worker` checks against the senders' names.

### `internal/channel/sms/builder.go`

**Built:** Day 7

`BaseBuilder`, then `SMS.To = d.Address` (the E.164 snapshot) and `SMS.ProviderParams = r.ProviderParams`. Warn-level log (with a masked phone) if the body is UCS-2 and over 3 segments: the template validator should have caught it, so it means someone changed a template without looking at the warning.

## `internal/tracking/`: tokens, links, pixel (pure)

No HTTP handlers here (A14): the handlers live in `httpapi/tracking.go` and call `receipts`. That keeps this package importable by the email builder without pulling in a store.

### `internal/tracking/signer.go`

**Built:** Day 5

**Purpose:** HMAC tokens with purpose separation and key rotation. **(A16)**

```go
type Purpose byte

const (
    PurposeOpen        Purpose = 'o'
    PurposeClick       Purpose = 'c'
    PurposeUnsubscribe Purpose = 'u'
    PurposePushReceipt Purpose = 'r'
    purposeLink        Purpose = 'l' // signs (delivery_id, url) for click redirects
)

type Signer struct {
    keys   map[byte][]byte // kid → 32-byte key
    active byte
}

func NewSigner(keys map[byte][]byte, active byte) (*Signer, error)

// Token = base64url(v ‖ kid ‖ purpose ‖ id[16] ‖ HMAC-SHA256(key, v‖kid‖purpose‖id)[:16]), 35 bytes.
func (s *Signer) Token(p Purpose, id uuid.UUID) string
func (s *Signer) Verify(p Purpose, token string) (uuid.UUID, error)

// LinkSig signs a click target so /t/c can't be used as an open redirect.
func (s *Signer) LinkSig(id uuid.UUID, target string) string
func (s *Signer) VerifyLink(id uuid.UUID, target, sig string) bool

var ErrBadToken = errors.New("bad token")
```

**Implementation:**
- `Verify` decodes, checks the length is exactly 35, the version byte, that `kid` is known, and that the purpose byte equals `p`; recomputes the MAC with `keys[kid]`; compares with `hmac.Equal`.
- Return the same `ErrBadToken` for every failure. Distinct errors ("unknown kid", "bad mac") tell an attacker which part to vary.
- `LinkSig` is a separate MAC over `purposeLink ‖ id ‖ target`, truncated to 16 bytes, signed with the active key and carrying its `kid` as the first byte.

**Tests:** `signer_test.go`.
- Round trip for each purpose.
- A token for `open` fails `Verify(PurposeUnsubscribe, …)` (the A16 regression test).
- Flip each byte of a valid token → rejected. Truncate it, extend it → rejected.
- Rotation: sign with kid 1; create a signer with keys {1, 2}, active 2 → still verifies; a signer with only key 2 → rejected.
- Fuzz `Verify` with arbitrary strings: never panics, never accepts.

**Learn:** why truncating an HMAC to 128 bits is fine (forgery is still 2⁻¹²⁸ per attempt), why `hmac.Equal` is constant-time and `bytes.Equal` isn't, and what "domain separation" means: the purpose byte makes each token type a different function of the same key.

### `internal/tracking/links.go`

**Built:** Day 5

**Purpose:** rewrite `href`s for click tracking and inject the open pixel, without reformatting the email.

```go
// RewriteLinks rewrites every absolute http(s) href for which fn returns ok.
// It preserves every other byte of the input.
func RewriteLinks(htmlSrc string, fn func(href string) (string, bool)) (string, error)

// InjectPixel inserts <img src=… width="1" height="1" alt=""> before the last </body>,
// or appends it if there is no </body>.
func InjectPixel(htmlSrc, pixelURL string) string
```

**Implementation:** use `golang.org/x/net/html`'s **tokenizer**, not `html.Parse` + `html.Render`. Parse-and-render normalises the document (adds `<tbody>`, re-quotes attributes, moves elements), which breaks email-client-specific markup such as Outlook conditional comments. The tokenizer lets you copy `z.Raw()` for every token you don't change, and re-serialise only `<a>` start tags you do change.

Rewrite rules (the caller's `fn` decides, the email builder supplies it):
- Only `http://` and `https://` absolute URLs.
- Skip `mailto:`, `tel:`, `#anchors`, relative URLs, and any link with a `data-notrack` attribute.
- Skip the unsubscribe URL (it's already a tracked endpoint).

**Gotchas:** attribute values in the HTML are entity-encoded (`&amp;`). Decode before passing to `fn` (the tokenizer does it for `Token().Attr`) and encode when writing back, or query strings break.

**Tests:** `links_test.go` with golden files: plain links rewritten; `mailto:` and anchors untouched; relative links untouched; `data-notrack` respected; Outlook conditional comments (`<!--[if mso]>…<![endif]-->`) byte-identical; `&amp;` round-trips; pixel injected before `</BODY>` (case-insensitive), appended when absent. Fuzz `RewriteLinks` with the identity function → output equals input.

### `internal/tracking/pixel.go`

**Built:** Day 5

```go
// GIF is a 1×1 transparent GIF (43 bytes). Read-only.
var GIF = []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, /* … */}
```

A test asserts the length and that `image/gif.Decode` reads it as 1×1.

## `internal/receipts/`: status changes after `SENT`

One service for every receipt source: opens, clicks and unsubscribes (Day 5), push receipts (Day 6), SMS delivery reports (Day 7). Rank-guarded, with A22 parking.

### `internal/receipts/ports.go` + `internal/receipts/service.go`

**Built:** Day 5

**Purpose:** one service for every source of status changes after `SENT`: opens, clicks, unsubscribes now; push receipts in Day 6; DLRs in Day 7. **(A22)**

```go
type Advance int

const (
    Moved      Advance = iota // status changed
    NotAhead                  // already at or past the new rank: event only
    NotYetSent                // row is PENDING/SENDING/RETRY: parked for the reconciler (A22)
    NotFound
)

type store interface {
    AdvanceByID(ctx context.Context, id uuid.UUID, to domain.Status, ev domain.Event) (Advance, error)
    AdvanceByProviderMsg(ctx context.Context, provider, msgID string, to domain.Status, ev domain.Event) (Advance, error)
    Park(ctx context.Context, r PendingReceipt) error
    Unsubscribe(ctx context.Context, deliveryID uuid.UUID, ev domain.Event) error
    // reconciler methods: Day 7 (`internal/receipts/reconciler.go`)
}

type Service struct { /* store, clock, log, metrics */ }

func (s *Service) Opened(ctx context.Context, id uuid.UUID, meta Meta) error
func (s *Service) Clicked(ctx context.Context, id uuid.UUID, target string, meta Meta) error
func (s *Service) Unsubscribed(ctx context.Context, id uuid.UUID, meta Meta) error

type Meta struct{ UserAgent, IP string } // IP truncated to /24 (v4) or /48 (v6) before storing
```

**Implementation:** each method builds the event (`opened`, `clicked` with the target's host only, `unsubscribed`), calls `AdvanceByID`, and on `NotYetSent` calls `Park` with the delivery ID. `NotFound` is logged at `Debug` and returns `nil`: tracking endpoints must never tell the caller whether an ID exists.

**Gotchas:** keep the full click target out of the event. Query strings in links can carry personal data (password-reset tokens, emails). The host is enough for analytics.

### `internal/receipts/push.go`

**Built:** Day 6

**Purpose:** client-posted push receipts (PLAN §11.1, §14).

```go
func (s *Service) PushReceipt(ctx context.Context, id uuid.UUID, event string, meta Meta) error
```

`event` is `delivered` or `opened`; anything else is a `ValidationError`. Same `AdvanceByID` path as email, so A22 parking applies; this is the path where it matters most.

**Gotchas:** FCM gives the server **no** delivery receipts. A receipt from the device is the only honest signal, and it's best effort: a device that's off doesn't report. Say so in the README; "delivered" for push means "the device told us", nothing more.

### `internal/receipts/msg91.go`

**Built:** Day 7

**Purpose:** parse MSG91 DLR webhooks (PLAN §14).

```go
// ParseMSG91 extracts (request id, status) pairs from a DLR payload. One webhook can carry several.
func ParseMSG91(body []byte) ([]ProviderReceipt, error)

type ProviderReceipt struct {
    MsgID  string
    Status domain.Status // DELIVERED or FAILED; zero for intermediate states (event only)
    Raw    map[string]any
}

func (s *Service) ProviderReceipts(ctx context.Context, provider string, rs []ProviderReceipt) error
```

`ProviderReceipts` calls `AdvanceByProviderMsg` for each; `NotFound` → `Park` with `(provider, msg id)`: this is the receipt race (PLAN §24.8 E). Map MSG91's report statuses per its DLR documentation: delivered → `DELIVERED`; failed, rejected, DND-blocked → `FAILED`; anything else → event only.

**Auth:** the shared secret is a path segment (`/webhooks/msg91/{secret}`), compared with `subtle.ConstantTimeCompare`. Always return `200` once authenticated, even if a receipt couldn't be matched, so MSG91 doesn't retry for ever (PLAN §14).

### `internal/receipts/twilio.go`

**Built:** Day 7

**Purpose:** verify and parse Twilio status callbacks.

```go
// VerifyTwilio checks X-Twilio-Signature: base64(HMAC-SHA1(authToken, url + sorted(k+v for each POST param))).
func VerifyTwilio(authToken, fullURL string, form url.Values, signature string) bool
```

Status mapping: `queued`, `sending`, `sent` → event only; `delivered` → `DELIVERED`; `undelivered`, `failed` → `FAILED` (with `ErrorCode` in the event meta). The delivery ID comes from the `d` query parameter, so this path uses `AdvanceByID` and A22 parking, and never hits the provider-message-ID race.

**Gotchas:** `fullURL` must be **exactly** the URL Twilio called, including scheme, host and query string. Behind the tunnel or a proxy, `r.Host` and `r.URL` are the internal ones. Rebuild it as `PUBLIC_URL + r.URL.RequestURI()`. This is the most common reason Twilio signature checks fail.

**Tests:** Twilio's documented example (URL, params, token, expected signature) as a fixture; a changed param → false; a reordered form still verifies (params are sorted).

**Deviation (as built):** the test computes the expected signature by spelling out the concatenation, not from Twilio's documented example, which was written without the docs at hand: add that fixture when verifying against them. `TwilioSignature` is exported so the sink signs its fake callbacks with it. `TWILIO_AUTH_TOKEN` has no default, and the API serves `/webhooks/twilio/status` only when it is set (likewise `/webhooks/msg91/{secret}` with `MSG91_WEBHOOK_SECRET`): a well-known default token would let anyone forge callbacks. The MSG91 DLR shape (`[{requestId, report: [{number, status, desc}]}]`, as JSON or a form field `data`) is the sink's; check it against MSG91's docs before relying on it.

### `internal/receipts/reconciler.go`

**Built:** Day 7

**Purpose:** apply parked receipts once their delivery has caught up (PLAN §14, §24.7, A22).

```go
type Reconciler struct { /* store, cfg (Interval 10s, Batch 500, MaxAge 10m), log, metrics */ }

func (r *Reconciler) Run(ctx context.Context) error // run.Every
```

**One pass** (store method `ReconcilePending`, one transaction per batch):

```sql
SELECT id, delivery_id, provider, provider_msg_id, event, received_at
  FROM pending_receipts
 ORDER BY received_at
 LIMIT $1
   FOR UPDATE SKIP LOCKED
```

For each row: advance by delivery ID or by `(provider, msg id)` **without** appending another event (it was appended when the receipt arrived); `Moved` or `NotAhead` → delete the row; `NotYetSent` or `NotFound` → `attempts = attempts + 1`; older than `MaxAge` → delete and count `notif_receipts_dropped_total{provider}`.

**Tests:** integration: park a DLR for an unknown message ID, then write `SENT` with that `provider_msg_id`, run a pass → `DELIVERED`, row deleted, exactly one `delivered` event; an old unmatched receipt is dropped and counted; two reconcilers in parallel don't process the same row (`SKIP LOCKED`).

**Deviation (as built):** "without appending another event" holds only for receipts whose delivery was found when they arrived (`NotYetSent`). A DLR that matched nothing (`NotFound`) recorded no event, because there was no delivery to attach it to. So a parked receipt carries `recorded` (`domain.PendingReceipt.EventRecorded`), and the reconciler records the event when it first finds the delivery. Intermediate DLR states (queued, sent, submitted) are ignored rather than stored as events: no event type fits them, and they move nothing.

## `internal/httpapi/`: the HTTP layer

Go 1.22+ `ServeMux` patterns, no router library. DTOs with JSON tags live here and nowhere else. Handlers stay under ~30 lines; logic belongs in the services.

### `internal/httpapi/server.go`

**Built:** Day 1

**Purpose:** the `http.Server`, route table and lifecycle. **(A17)**

```go
type Deps struct {
    Log      *slog.Logger
    Metrics  prometheus.Registerer
    Auth     authStore      // ports, declared in auth.go
    Users    userStore
    // later days add: Dispatch, Templates, Broadcasts, Receipts, Tracking, Admin, Health
}

type Server struct{ srv *http.Server; ready atomic.Bool; log *slog.Logger }

func New(addr string, d Deps) *Server
func (s *Server) Run(ctx context.Context, drain time.Duration) error // serve until ctx done, then drain + Shutdown
```

**Implementation:**
1. `routes()` builds one `*http.ServeMux` and registers every route **in one function**, so the whole API surface is readable in one place:
   ```go
   api := chain(s.mw.auth(scopeSend))
   admin := chain(s.mw.auth(scopeAdmin))
   mux.Handle("PUT /v1/users/{id}", api(h.putUser))
   ...
   return s.mw.outer(mux) // recover → requestID → accessLog → metrics → bodyLimit → timeout
   ```
2. Timeouts as in A17.
3. `Run`: start `ListenAndServe` in an errgroup; on `ctx.Done()` set `ready=false`, sleep `drain`, then `Shutdown` with a 20-second context.

**Tests:** `server_test.go`: shutdown waits for an in-flight request; after cancel, `/readyz` returns 503 before the listener closes.

### `internal/httpapi/middleware.go`

**Built:** Day 1

PLAN §24.11's chain, with A17:

| Middleware | Notes |
|---|---|
| `recover` | Logs the panic with the stack and the request ID, returns `500 internal`, increments `notif_api_panics_total` |
| `requestID` | Uses `X-Request-ID` if it is ≤ 64 chars of `[A-Za-z0-9-]`, else generates a UUIDv7; sets the response header; stores it in the context |
| `accessLog` | One line per request: method, `r.Pattern`, status, bytes, duration, request ID, client name. Wraps `ResponseWriter` to capture the status. **Not** the query string (tracking tokens live there) |
| `metrics` | `notif_api_requests_total{route,code}`, `notif_api_duration_seconds{route}` with `route = r.Pattern` (bounded cardinality) |
| `bodyLimit` | `http.MaxBytesReader(w, r.Body, 64<<10)` |
| `timeout` | `context.WithTimeout(r.Context(), 5s)`; **not** `http.TimeoutHandler` (A17) |

**Gotchas:**
- `r.Pattern` is set by the mux on the request **it** receives. Any middleware between the outer layer and the mux that calls `r.WithContext(...)` (the timeout and request-ID middleware both do) hands the mux a shallow copy, so the outer layer's `r.Pattern` stays empty. Fix: the outermost middleware puts a `*routeInfo` in the context, and the mux-level wrapper that every route goes through (`api(...)`, `admin(...)`, `public(...)`) writes `info.Pattern = r.Pattern` into it. Logging and metrics read `info.Pattern` after `next.ServeHTTP` returns. Write a test that fails if the label is empty.
- The status-capturing wrapper must forward `http.Flusher` via `http.NewResponseController` compatibility (implement `Unwrap() http.ResponseWriter`).

### `internal/httpapi/auth.go`

**Built:** Day 1

```go
type authStore interface {
    ClientByKeyHash(ctx context.Context, hash [32]byte) (postgres.Client, error)
}

type authenticator struct {
    store authStore
    ttl   time.Duration          // 60s
    mu    sync.Mutex
    cache map[[32]byte]cacheEntry // bounded: evict oldest above 10k entries
}

func (a *authenticator) require(scope string) func(http.Handler) http.Handler
func clientFrom(ctx context.Context) Client
```

**Implementation:** parse `Authorization: Bearer nsk_…`; hash; cache hit within TTL or store lookup; disabled → 401; missing scope → 403. Only **positive** results are cached, so random keys can't grow the cache.

**Gotchas:** to keep `httpapi` free of a store import, declare a local `Client` struct and have `cmd/api` adapt, *or* accept the import of the `postgres.Client` value type. Prefer the local type; it keeps the dependency arrow pointing down.

**Tests:** missing header, wrong prefix, unknown key, disabled client, scope mismatch, cache hit doesn't call the store (counting fake), cache expiry after TTL (Manual clock).

### `internal/httpapi/json.go`

**Built:** Day 1

```go
func decodeStrict(r *http.Request, dst any) error // DisallowUnknownFields; rejects trailing data; maps
                                                  // *http.MaxBytesError → 413, syntax → 400 with offset
func writeJSON(w http.ResponseWriter, status int, v any)
func writeRawJSON(w http.ResponseWriter, status int, body []byte) // for idempotent replay (A8)
```

**Gotchas:** after `Decode`, call `dec.Decode(&struct{}{})` and require `io.EOF`. Otherwise `{"a":1}{"b":2}` is accepted.

### `internal/httpapi/errors.go`

**Built:** Day 1

**Purpose:** the only place that turns errors into HTTP responses (PLAN §15 error table).

```go
func writeError(w http.ResponseWriter, r *http.Request, err error)
```

One `switch` with `errors.As`/`errors.Is`, ordered most specific first. Unknown errors are logged at `Error` with the request ID and returned as `500 internal` with a generic message, so internals never leak to clients.

**Tests:** a table with one row per domain error → status + code; a wrapped error still maps; an unknown error doesn't leak its message.

### `internal/httpapi/health.go`

**Built:** Day 1, extended Day 8

#### Day 1

`GET /healthz`: the process is alive, always 200. `GET /readyz`: 503 while draining; pings Postgres (required) and Redis (optional). Day 8 (`internal/httpapi/health.go`) adds the degraded flag; for now return `{"postgres":"ok","redis":"ok|down"}`.

#### Day 8: degraded mode

**Purpose:** let the load balancer keep the API in rotation when Redis is down, because the API still accepts sends (PLAN §8 step 7, §15).

| Condition | API `/readyz` | Body |
|---|---|---|
| Draining (shutdown) | `503` | `{"status":"draining"}` |
| Postgres unreachable | `503` | `{"status":"unavailable","postgres":"down"}` |
| Redis unreachable | `200` | `{"status":"degraded","postgres":"ok","redis":"down"}` |
| Both fine | `200` | `{"status":"ready",…}` |

Pings run with a 500 ms timeout each and are cached for 1 second, so a load balancer polling every 100 ms doesn't become a load test. The worker's `/readyz` (on `METRICS_ADDR`) is `503` without Postgres and `200` otherwise.

**As built:** the two pings run in parallel and are detached from the request's context. The result is shared, so a client that hangs up mustn't cache "down" for everyone else.

### `internal/httpapi/users.go`

**Built:** Day 1

**Purpose:** users, devices and preferences endpoints (PLAN §13), a thin layer over the store.

| Route | Handler | Notes |
|---|---|---|
| `PUT /v1/users/{id}` | `putUser` | DTO `{name, email, phone, locale, timezone, attrs}`; phone normalised (invalid → 422 `invalid_recipient`); timezone checked with `time.LoadLocation` |
| `GET /v1/users/{id}` | `getUser` | |
| `DELETE /v1/users/{id}` | `deleteUser` | 204; A12 |
| `POST /v1/users/{id}/devices` | `registerDevice` | `{platform, token}` |
| `DELETE /v1/users/{id}/devices/{token}` | `removeDevice` | 204 |
| `GET` / `PUT /v1/users/{id}/preferences` | `getPrefs` / `putPrefs` | `{"marketing":{"sms":false}}` |

`GET /v1/users/{id}/deliveries` arrives in `internal/httpapi/notifications.go`, once deliveries exist.

**Gotchas:** user IDs come from the caller; constrain them (`^[A-Za-z0-9_.:-]{1,128}$`) at the DTO layer so nothing odd reaches logs, Redis or URLs.

**Tests:** `users_test.go` with `httptest` and a fake `userStore` covering DTO validation and status codes. The SQL behaviour is already covered by the store tests.

### `internal/httpapi/templates.go`

**Built:** Day 2

**Purpose:** admin template endpoints (PLAN §15).

| Route | Body | Response |
|---|---|---|
| `POST /v1/templates` | `{key, category, default_channels}` | 201 |
| `POST /v1/templates/{key}/versions` | `{sources: [{channel, locale, subject, body_text, body_html, push_title, link, provider_params, required_vars, optional_vars}]}` | 201 `{version, warnings}` |
| `POST /v1/templates/{key}/publish` | `{version}` | 200 `{active_version, effective_within_seconds}` |
| `GET /v1/templates/{key}` | | template, active version, version list |
| `POST /v1/templates/{key}/preview` | `{version?, locale, data}` | 200 `{channels: [{channel, rendered, warnings, error}]}` |

All admin-scoped. Template bodies can be large: this route group gets a 256 KB body limit instead of 64 KB.

**Done-when check for Day 2:**

```bash
curl -sS -X POST localhost:8080/v1/templates/booking_confirmed/preview \
  -H "Authorization: Bearer $KEY" \
  -d '{"locale":"en","data":{"reservation_id":"R1","check_in":"2027-01-24","amount_paise":845000}}' | jq
```

### `internal/httpapi/notifications.go`

**Built:** Day 3

**Purpose:** the send endpoint, the notification timeline, and a user's delivery history.

```go
type sendRequest struct {
    IdempotencyKey string          `json:"idempotency_key"`
    Kind           string          `json:"kind"`               // = template key (hotel naming)
    Channels       []string        `json:"channels,omitempty"`
    To             recipientDTO    `json:"to"`
    Data           json.RawMessage `json:"data"`               // decoded with UseNumber in toCommand
    Priority       string          `json:"priority,omitempty"`
    SendAt         *time.Time      `json:"send_at,omitempty"`
    ExpiresAt      *time.Time      `json:"expires_at,omitempty"`
}

func (r sendRequest) toCommand() (dispatch.SendCommand, error)

// encodeAccepted is passed to dispatch.Config.Encode: the 202 body shape lives here (PLAN §24.1 rule 6).
func encodeAccepted(a dispatch.Accepted) ([]byte, error)
```

| Route | Notes |
|---|---|
| `POST /v1/notifications` | 202, or 200 + `Idempotent-Replayed: true`; `Notification-Queue: deferred` when Redis was down (A8). Body written with `writeRawJSON` |
| `GET /v1/notifications/{id}` | Timeline; tenancy-filtered (A13); `409 use_broadcast_endpoint` for broadcasts |
| `GET /v1/users/{id}/deliveries?limit=50&before=<cursor>` | Opaque base64 cursor of `(created_at, id)` |

**Gotchas:** the idempotency key comes from the body (PLAN §15). Also accept the `Idempotency-Key` header, since that's the de-facto convention (Stripe and the IETF draft); if both are present and differ, return `400`.

**Tests:** DTO table tests (unknown field → 400, bad channel → 400, `data` not an object → 400); a handler test with a fake dispatch service asserting the replay headers and raw body passthrough.

**Done-when check for Day 3:**

```bash
curl -sS -i -X POST localhost:8080/v1/notifications -H "Authorization: Bearer $KEY" -d '{
  "idempotency_key":"k1","kind":"booking_confirmed","channels":["email","whatsapp","push"],
  "to":{"user_id":"guest_42","email":"asha@example.com"},
  "data":{"reservation_id":"R1","check_in":"2027-01-24","amount_paise":845000}}'
docker compose exec redis redis-cli XLEN q:email:high      # 1
# run the same curl again → 200 + Idempotent-Replayed: true, identical body
```

### `internal/httpapi/tracking.go`

**Built:** Day 5

**Purpose:** the public tracking endpoints (PLAN §14, §15 "Unauthenticated").

| Route | Behaviour |
|---|---|
| `GET /t/o/{file}` | `file` must end in `.gif`; strip it, `Verify(open)`; valid → `receipts.Opened` with a 2-second detached timeout. **Always** returns the GIF with `200`, `Content-Type: image/gif`, `Cache-Control: no-store, max-age=0`, even for a bad token or a store error |
| `GET /t/c/{token}?u=&s=` | `Verify(click)` and `VerifyLink(id, u, s)` and `u` is `http`/`https` → `302 Location: u`, then record the click. Any failure → `400` with a plain message, **no redirect** |
| `GET /u/{token}` | A small confirm page (`html/template`) with a POST form. **Never unsubscribes on GET**: mail security scanners fetch every link in an email, and a GET-unsubscribe would unsubscribe every recipient behind one |
| `POST /u/{token}` | Accepts the RFC 8058 body `List-Unsubscribe=One-Click` (from mail clients) or the confirm form; `Verify(unsubscribe)` → `receipts.Unsubscribed` → `200` "You're unsubscribed". A bad token → `400` |

**Gotchas:**
- Order: record the click first (bounded by a 2-second detached timeout), then redirect. A recording failure is logged and counted, and the redirect still happens. The user's click must never depend on the database being up.
- Rate-limit these routes per IP (a simple in-process token bucket keyed by /24) to keep a pixel-scraping bot from hammering the database. Cut-list material if time is short.
- These routes skip `auth` and the 64 KB body limit doesn't matter (no bodies), but they keep `recover`, `requestID`, `accessLog` (without the query string, `internal/httpapi/middleware.go`) and `metrics`.

**Tests:** handler tests with a real `Signer` and a fake receipts service: valid open → GIF + recorded; bad open token → GIF + not recorded; tampered `u` → 400 and no `Location` header; `javascript:` target with a valid signature → 400; GET unsubscribe → page only, no call; POST → call.

**Done-when check for Day 5:** send `booking_confirmed` with `channels: ["email"]`, open Mailpit at `localhost:8025`, open the message (Mailpit loads the pixel), click the CTA, then check `GET /v1/notifications/{id}`: `SENT → OPENED → CLICKED`, with `delivered_at` back-filled. Click "Unsubscribe" in Mailpit's header view and check `GET /v1/users/{id}/preferences`.

### `internal/httpapi/receipts.go`

**Built:** Day 6, extended Day 7

#### Day 6: push receipts

`POST /v1/receipts/push` `{delivery_id, rt, event}`. No bearer auth (the device has no API key). `Verify(PurposePushReceipt, rt)` must return `delivery_id`, else `400`. Respond `204`. CORS: allow `POST` from `PUBLIC_URL`'s origin only (the demo page), with a preflight handler.

**Tests:** valid receipt → 204 + service called; `rt` for a different delivery → 400; CORS preflight returns the right headers; a disallowed origin gets no CORS headers.

**Deviation (as built):** the body is `{rt, event}`. The signed `rt` already names the delivery, so a separate `delivery_id` could only disagree with it. There's no CORS either: the demo page is served by the API itself (`/demo/`), so its calls are same-origin. Add CORS only if a page on another origin ever needs to post receipts.

#### Day 7: SMS delivery-report webhooks

| Route | Notes |
|---|---|
| `POST /webhooks/msg91/{secret}` | Constant-time secret check → `ParseMSG91` → `ProviderReceipts` → `200` |
| `POST /webhooks/twilio/status` | `VerifyTwilio` (bad → `403`) → parse form → service → `200` with an empty body |

**Tests:** wrong MSG91 secret → `404` (don't confirm the route exists); a valid Twilio signature built with the documented algorithm → `200` and the service called; a tampered parameter → `403`.

### `internal/httpapi/demo.go`

**Built:** Day 6

- `GET /demo` → renders `index.html` with `html/template`, injecting the Firebase config, VAPID key and demo key from config.
- `GET /firebase-messaging-sw.js` → the service worker with `Content-Type: text/javascript` and `Service-Worker-Allowed: /`, with the Firebase config injected the same way.
- Both disabled (404) unless `DEMO_ENABLED=true`, so production-like runs don't expose a page with a key in it.

**Deviation (as built):** everything lives under `/demo/`: `/demo/` (the page), `/demo/app.js`, `/demo/sw.js` and `/demo/config.js`. The service worker's scope is `/demo/`, which covers the page, so nothing is registered at the site root. The config is one generated script (`self.NOTIFY_DEMO = {…}`, built with `json.Marshal`) that both the page and the worker load (`importScripts`), instead of templating it into two files. `cmd/api` passes `web.Demo()` in as an `fs.FS`, so `httpapi` doesn't import `web`. The demo key may register devices only for user IDs starting `demo_` (`domain.DemoUserPrefix`). Without that, a public key could attach a stranger's browser to a real guest.

**Done-when check for Day 6:**

```bash
cloudflared tunnel --url http://localhost:8080        # → https://<random>.trycloudflare.com
# set PUBLIC_URL to that URL, restart api + worker
# on the phone: open https://<random>.trycloudflare.com/demo, user "me", enable notifications
curl -sS -X POST "$PUBLIC_URL/v1/notifications" -H "Authorization: Bearer $KEY" -d '{
  "idempotency_key":"push-1","kind":"booking_confirmed","channels":["push"],
  "to":{"user_id":"me"},"data":{"reservation_id":"R1","check_in":"2027-01-24","amount_paise":845000}}'
# phone buzzes; tap it; GET /v1/notifications/{id} shows sent → delivered → opened → clicked
```

### `internal/httpapi/admin.go`

**Built:** Day 7, extended Day 8

#### Day 7: chaos switch

| Route | Notes |
|---|---|
| `POST /admin/chaos/{provider}` | `{"error_rate":1.0,"latency_ms":0}` → `queue.SetChaos`; admin scope; validate the provider name against the configured set |
| `GET /admin/chaos` | Current settings for every provider |

#### Day 8: dead letters and redrive

**Purpose:** Postgres is the dead-letter store (PLAN §10 "Redrive").

| Route | Behaviour |
|---|---|
| `GET /admin/deliveries?status=FAILED&channel=sms&since=…&limit=100&cursor=…` | Keyset pagination on `(updated_at, id)`; returns `last_error`, `provider`, `attempts` |
| `POST /admin/deliveries/{id}/retry` | `FAILED` → `PENDING`, `attempts = 0`, `next_attempt_at = now()`, `enqueued_at = NULL`, `last_error = NULL`, event `redriven`; then enqueue and mark. A delivery that isn't `FAILED` → `409` |

Store method `Redrive(ctx, id) (queue.Item, error)` runs the conditional `UPDATE … WHERE status = 'FAILED' RETURNING …` and the event insert in one transaction. Add `redriven` to `domain.EventType` (`internal/domain/events.go`).

**Gotchas:** a redriven delivery re-checks preferences and expiry at claim time like any other, so redriving an expired OTP produces `EXPIRED`, not a late OTP. That's correct; say so in the endpoint doc.

**Deviation (as built):** `attempts` is **not** reset to 0. It's the fencing token (A1): setting it back would let a long-stalled worker's attempt-1 outcome match the redrive's first claim. Instead `max_attempts = attempts + max_attempts`, which gives the redrive a full set of attempts. The store method is `Redrive` in `internal/store/postgres/deadletters.go`, and the commit-then-enqueue step is `dispatch.Redriver` (`internal/dispatch/redrive.go`), so httpapi still imports no store. The list accepts only `status=FAILED`, uses `?before=` with the same cursor format as user history, and is backed by a new partial index `deliveries_failed` (migration `00004_retention_dlq.sql`). Retry answers `202 {"id","status":"PENDING"}`.

### `internal/httpapi/broadcasts.go`

**Built:** Day 9

| Route | Body / response |
|---|---|
| `POST /v1/broadcasts` (admin) | `{idempotency_key, kind, channels?, audience: {all: true} \| {attrs: {…}} \| {user_ids: […]}, data, send_at?}` → `202 {"id", "status":"ACCEPTED"}` |
| `GET /v1/broadcasts/{id}` | `{"status", "chunks_total", "chunks_done", "deliveries": {"PENDING": n, "SENT": n, …}, "created_at"}` |
| `POST /v1/broadcasts/{id}/cancel` (admin) | `202 {"status":"CANCELLING"}`; `409` if already finished |

## `internal/testutil/`: test harnesses

Postgres and Redis are tested for real, never mocked (PLAN §24.12).

### `internal/testutil/pgtest/pgtest.go`

**Built:** Day 1

**Purpose:** fast, isolated, real-Postgres tests.

```go
// Main starts one Postgres container for the package, migrates a template database,
// runs the tests and tears the container down. Call it from TestMain.
func Main(m *testing.M)

// New returns a pool on a fresh database cloned from the migrated template.
// The database is dropped when the test ends.
func New(t testing.TB) *pgxpool.Pool

func Integration(t testing.TB) // t.Skip under -short
```

**Implementation:**
1. `TestMain` → `postgres.Run(ctx, "postgres:17", postgres.WithDatabase("tmpl"), …)` with `-c fsync=off -c synchronous_commit=off -c full_page_writes=off` (test-only speed-ups).
2. Run goose on `tmpl`, then **close every connection to it** (`CREATE DATABASE … TEMPLATE` fails if the template has connections).
3. `New(t)`: `CREATE DATABASE t_<random> TEMPLATE tmpl` (≈ 20 ms), open a pool, `t.Cleanup` closes it and runs `DROP DATABASE … WITH (FORCE)`.

Plus row builders the store tests use:

```go
type DeliveryRow struct{ /* every column, zero = sensible default */ }
func InsertNotification(t testing.TB, db *pgxpool.Pool, n NotificationRow) uuid.UUID
func InsertDelivery(t testing.TB, db *pgxpool.Pool, d DeliveryRow) uuid.UUID
func InsertUser(t testing.TB, db *pgxpool.Pool, u UserRow) string
func Status(t testing.TB, db *pgxpool.Pool, deliveryID uuid.UUID) string
```

**Gotchas:** builders write raw SQL, not store methods. A store bug must not be able to hide itself by building its own fixtures.

**Learn:** template databases make per-test isolation nearly free. Compare with truncating tables between tests (order-dependent, no parallelism) and with one container per test (seconds each).

### `internal/testutil/redistest/redistest.go`

**Built:** Day 1

```go
func Main(m *testing.M)                    // one redis:7.4 container per package
func New(t testing.TB) *redis.Client       // a client on a leased logical DB (0–15), FLUSHDB on cleanup
```

**Implementation:** a buffered channel of the 16 DB indices acts as a semaphore. `New` takes one (blocking if all are in use) and returns it on cleanup. Parallel tests get isolation without a container each.

## Metrics files (one per package)

### `<package>/metrics.go (one per package)`

**Built:** Day 8

**Purpose:** every metric in PLAN §19, defined next to the code that records it (Conventions §5).

| File | Metrics | Labels | Notes |
|---|---|---|---|
| `httpapi/metrics.go` | `notif_api_requests_total`, `notif_api_duration_seconds`, `notif_api_panics_total` | `route`, `code` | `route` from the pattern (`internal/httpapi/middleware.go`) |
| `dispatch/metrics.go` | `notif_accepted_total`, `notif_enqueue_deferred_total`, `notif_idempotent_replays_total` | `priority` | |
| `worker/metrics.go` | `notif_deliveries_total`, `notif_send_duration_seconds`, `notif_end_to_end_seconds`, `notif_retries_total`, `notif_stale_outcomes_total`, `notif_sweeper_repairs_total`, `notif_sweeper_rebuilds_total`, `notif_pool_inflight` | `channel`, `priority`, `provider`, `result`, `rule` | `result` ∈ sent/retry/failed/skipped/expired |
| `provider/metrics.go` | `notif_breaker_state`, `notif_breaker_transitions_total`, `notif_failovers_total`, `notif_chaos_injected_total` | `provider`, `from`, `to` | |
| `channel/push/metrics.go` | `notif_tokens_invalidated_total` | | |
| `channel/sms/metrics.go` | `notif_sms_segments_total` | `provider`, `encoding` | cost estimate (PLAN §11.3) |
| `receipts/metrics.go` | `notif_receipts_total`, `notif_receipts_parked_total`, `notif_receipts_dropped_total` | `source`, `result` | |
| `fanout/metrics.go` (Day 9) | `notif_fanout_rows_total`, `notif_fanout_chunk_seconds`, `notif_fanout_backpressure_seconds_total` | | |
| `platform/run` | `notif_loop_errors_total`, `notif_loop_duration_seconds` | `loop` | |
| `queue/collector.go` | `notif_queue_depth`, `notif_queue_pending`, `notif_delayed_size` | `stream` | |

**Histogram buckets** (pick them deliberately; the defaults are wrong for most of these):
- API duration: `.001, .0025, .005, .01, .02, .05, .1, .25, .5, 1` (the target is p99 < 20 ms).
- Send duration: `.01, .025, .05, .1, .25, .5, 1, `internal/template/validate.go`, 5, 10, 30`.
- End to end: `.05, .1, .25, .5, 1, `internal/template/validate.go`, 5, 10, 30, 60, 300, 600` (broadcast deliveries legitimately take minutes).

**Gotchas:** every label value comes from a closed set. `provider` is one of the configured names; `result` and `rule` are constants. A delivery ID, user ID or error string in a label would create a new time series per value and eventually take Prometheus down.

**Deviation (as built):** most of the table already existed by Day 7, under the names in the code. Day 8 added the following:
- `notif_tokens_invalidated_total` lives in `worker/metrics.go`, counted from applied outcomes. There's no `channel/push/metrics.go`, because the worker is where the token is actually disabled.
- `notif_sms_segments_total{encoding}` lives in `channel/sms/metrics.go`. It's counted per built attempt, with no `provider` label, because the builder runs before failover picks one.
- `notif_queue_depth`, `notif_queue_pending{stream}` and `notif_delayed_size` come from `queue/collector.go`, which is registered only with the mover role.
- `notif_retention_rows_total{kind}` is new.

Send duration is `notif_provider_send_seconds{channel,provider,kind}`, and retries are `notif_deliveries_total{result="retry"}`. There's no separate counter for retries.

**Tests:** for each package, one test that records through the method and reads the value back with `prometheus/testutil.ToFloat64`. Plus a `lint`-style test that registers every package's metrics in one registry, which fails if two packages define the same name.

## `migrations/`

Goose migrations, embedded and run by `cmd/migrate`.

### `migrations/embed.go`

**Built:** Day 1

```go
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
```

### `migrations/00001_schema.sql`

**Built:** Day 1

**Purpose:** PLAN §6 with A2, A4, A10, A19, A20 and A22 applied.

Differences from PLAN §6, in order (everything else is copied as is):

```sql
-- +goose Up
-- (all PLAN §6 tables …)

-- notifications: status CHECK (A10, A19)
  status TEXT NOT NULL CHECK (status IN ('ACCEPTED','FANNING_OUT','DISPATCHED','COMPLETED',
                                         'CANCELLING','CANCELLED')),

-- api_clients
  scopes TEXT[] NOT NULL DEFAULT '{send}' CHECK (scopes <@ ARRAY['send','admin']),

-- deliveries
  priority        TEXT NOT NULL CHECK (priority IN ('high','bulk')),           -- A10
  next_attempt_at TIMESTAMPTZ NOT NULL,   -- A2: not-before for SCHEDULED/PENDING/RETRY; NOT NULL

CREATE INDEX deliveries_active ON deliveries (status, next_attempt_at, id)     -- A10
  WHERE status IN ('SCHEDULED','PENDING','SENDING','RETRY');
CREATE INDEX deliveries_never_enqueued ON deliveries (next_attempt_at)         -- A3 rule R1
  WHERE enqueued_at IS NULL AND status IN ('PENDING','RETRY');

-- broadcast_chunks (A4)
CREATE TABLE broadcast_chunks (
  notification_id UUID NOT NULL REFERENCES notifications(id),
  chunk_no        INT  NOT NULL,
  start_seq       BIGINT NOT NULL,
  end_seq         BIGINT NOT NULL,
  status          TEXT NOT NULL DEFAULT 'PENDING'
                    CHECK (status IN ('PENDING','COMMITTED','ENQUEUED')),
  rows_created    INT,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  enqueued_at     TIMESTAMPTZ,              -- when its q:fanout entry was written
  committed_at    TIMESTAMPTZ,              -- deliveries inserted (sweeper R7 keys on this)
  done_at         TIMESTAMPTZ,              -- deliveries XADDed (status ENQUEUED)
  PRIMARY KEY (notification_id, chunk_no)
);
CREATE INDEX broadcast_chunks_open ON broadcast_chunks (status, created_at)
  WHERE status <> 'ENQUEUED';

-- template_versions (A20)
  optional_vars TEXT[] NOT NULL DEFAULT '{}',

-- pending_receipts (A22): a receipt can be parked by delivery ID or by provider message ID
  delivery_id     UUID,
  provider_msg_id TEXT,                          -- now nullable
  CHECK (delivery_id IS NOT NULL OR provider_msg_id IS NOT NULL),

CREATE INDEX pending_receipts_by_age ON pending_receipts (received_at);

-- +goose StatementBegin
CREATE FUNCTION delivery_rank(s TEXT) RETURNS INT
  IMMUTABLE PARALLEL SAFE LANGUAGE sql AS $$
  SELECT CASE s WHEN 'SCHEDULED' THEN 0 WHEN 'PENDING' THEN 1 WHEN 'RETRY' THEN 1
                WHEN 'SENDING' THEN 2 WHEN 'SENT' THEN 3 WHEN 'DELIVERED' THEN 4
                WHEN 'OPENED' THEN 5 WHEN 'CLICKED' THEN 6 ELSE 100 END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS … CASCADE;   -- reverse dependency order
DROP FUNCTION IF EXISTS delivery_rank(TEXT);
```

**Gotchas:**
- `deliveries.user_id` deliberately has **no** foreign key: delivery history survives user deletion (A12 scrubs the address instead), and 1M-row fan-out inserts skip 1M FK lookups. Write that reason as an SQL comment, or someone will "fix" it.
- `delivery_events.delivery_id` has no FK for the same insert-throughput reason.
- `users.seq` is `GENERATED ALWAYS AS IDENTITY`; `cmd/seed`'s `COPY` must omit the column.

**Tests:** `TestMigrationsUpDownUp` in `store/postgres`: up, down to zero, up again. Catches a broken `Down` section before you need it.

**Learn:** partial indexes. `deliveries_active` only contains rows the sweeper cares about, so after a 1M broadcast completes it is tiny again, even though `deliveries` has a million rows. Run `EXPLAIN (ANALYZE, BUFFERS)` on the sweeper queries in Day 4 and look for `Index Scan using deliveries_active`.

### `migrations/00002_reference_data.sql`

**Built:** Day 1

**Purpose:** the four categories and their default channel matrix.

| category | mandatory | push | email | sms |
|---|---|---|---|---|
| `security` | yes | ✓ | ✓ | ✓ |
| `transactional` | no | ✓ | ✓ | ✓ |
| `reminders` | no | ✓ | ✓ | ✗ |
| `marketing` | no | ✓ | ✓ | ✗ |

`INSERT … ON CONFLICT DO NOTHING`, so the migration is re-runnable. The ten hotel templates are **not** seeded in SQL: they go through the validator in `cmd/migrate` (A21, `internal/template/seed/seed.go`).

## `pkg/client/`: the public Go SDK (its own module, A15)

### `pkg/client/go.mod` + `pkg/client/doc.go`

**Built:** Day 12

```
module github.com/zeayush/notification-system-go/pkg/client

go 1.26.0   // no require block: standard library only
```

The root `go.mod` adds `require github.com/zeayush/notification-system-go/pkg/client v0.0.0` and `replace github.com/zeayush/notification-system-go/pkg/client => ./pkg/client`.

`doc.go`: the package overview that pkg.go.dev shows first: what the service is, a 15-line example, the error model (`ErrPermanent`), and the idempotency contract (retry with the **same** key).

### `pkg/client/types.go`

**Built:** Day 12

```go
type Notification struct {
    IdempotencyKey string         `json:"idempotency_key"`
    Kind           string         `json:"kind"`
    Channels       []string       `json:"channels,omitempty"`
    To             Recipient      `json:"to"`
    Data           map[string]any `json:"data,omitempty"`
    Priority       string         `json:"priority,omitempty"`
    SendAt         time.Time      `json:"send_at,omitzero"`
    ExpiresAt      time.Time      `json:"expires_at,omitzero"`
}

type Recipient struct {
    UserID string `json:"user_id"`
    Name   string `json:"name,omitempty"`
    Email  string `json:"email,omitempty"`
    Phone  string `json:"phone,omitempty"`
}

type SendResponse struct {
    ID         string     `json:"id"`
    Deliveries []Delivery `json:"deliveries"`
    Replayed   bool       `json:"-"` // from Idempotent-Replayed
    Deferred   bool       `json:"-"` // from Notification-Queue: deferred
}

type Delivery struct {
    Channel string `json:"channel"`
    ID      string `json:"id"`
    Status  string `json:"status"`
    Reason  string `json:"reason,omitempty"`
}
```

Plus `NotificationDetail` (timeline), `Broadcast`, `BroadcastProgress`. Channel and status constants as typed strings, so callers don't hard-code `"sms"`.

**Gotchas:** these types are a **separate** copy of the API's DTOs (PLAN §24.1 rule 6), not an import of `httpapi`. The contract test (`test/e2e/`) is what keeps the two in sync.

### `pkg/client/errors.go`

**Built:** Day 12

```go
// ErrPermanent matches errors that retrying won't fix (4xx except 429).
var ErrPermanent = errors.New("permanent")

type APIError struct {
    Status     int
    Code       string        // "template_data_invalid", …
    Message    string
    RequestID  string
    RetryAfter time.Duration // from Retry-After on 429/503
}

func (e *APIError) Error() string
func (e *APIError) Is(target error) bool // target == ErrPermanent && permanent(e.Status)
```

Permanent: every 4xx except 429, including `409 idempotency_window_expired` (`internal/worker/retention.go`). Retryable: 429, 5xx, and transport errors (which are returned as-is, wrapped, never as `*APIError`). The hotel's adapter maps `client.ErrPermanent` to its own `notify.ErrPermanent` (PLAN §16).

### `pkg/client/client.go`

**Built:** Day 12

```go
type Client struct { base *url.URL; key string; hc *http.Client; ua string }

type Option func(*Client)
func WithHTTPClient(hc *http.Client) Option
func WithTimeout(d time.Duration) Option   // sets a timeout on a default client; ignored with WithHTTPClient
func WithUserAgent(ua string) Option

func New(baseURL, apiKey string, opts ...Option) (*Client, error)

func (c *Client) Send(ctx context.Context, n Notification) (*SendResponse, error)
func (c *Client) Notification(ctx context.Context, id string) (*NotificationDetail, error)
func (c *Client) CreateBroadcast(ctx context.Context, b Broadcast) (*BroadcastAccepted, error)
func (c *Client) BroadcastProgress(ctx context.Context, id string) (*BroadcastProgress, error)
func (c *Client) CancelBroadcast(ctx context.Context, id string) error
func (c *Client) UpsertUser(ctx context.Context, u User) error
func (c *Client) RegisterDevice(ctx context.Context, userID string, d Device) error
```

**Implementation:** one private `do(ctx, method, path, in, out) (*http.Response, error)`: marshal, `http.NewRequestWithContext`, set `Authorization`, `Content-Type`, `User-Agent`; read at most 1 MB of the response; non-2xx → decode `{"code","message","request_id"}` into `*APIError` (fall back to the status text if the body isn't JSON); always drain and close the body so connections are reused.

**No built-in retries.** The hotel already retries from its outbox with the same idempotency key, and two retry layers multiply into retry storms. Document the recommended pattern in `doc.go` instead.

### `pkg/client/client_test.go` + `pkg/client/example_test.go`

**Built:** Day 12

`client_test.go` against an `httptest.Server`: success; replay headers set `Replayed`/`Deferred`; 422 → `errors.Is(err, ErrPermanent)`; 429 with `Retry-After` → not permanent, `RetryAfter` parsed; 503 → not permanent; non-JSON error body; context cancellation; the request body for a full `Notification` matches a golden file (this file is also the input of the server-side DTO test, which is a cheap cross-check of the two DTO copies).

`example_test.go`: `ExampleClient_Send`, shown on pkg.go.dev.

**Deviation (as built, Day 12):**
- The broadcast status constants are `BroadcastStatus*`, because `BroadcastAccepted` is the response type.
- `UpsertUser(ctx, id, User)` takes the ID separately.
- `APIError` also has `Permanent()`.
- The golden file is `pkg/client/testdata/send_request.golden.json` (`go test -update` rewrites it). The server-side half is `internal/httpapi/client_contract_test.go`, which decodes it strictly through `sendRequest.toCommand`.
- The root `go.mod` has `require … pkg/client v0.0.0` and a `replace` pointing at `./pkg/client`. The Dockerfile copies `pkg/client/go.mod` before `go mod download`.

## `test/e2e/`

### `test/e2e/`

**Built:** Day 12

**Purpose:** the full system in compose, driven only through `pkg/client` and the sink, the way the hotel will use it (PLAN §16, §18).

| File | Contents |
|---|---|
| `main_test.go` | `TestMain`: assumes `make e2e` has started compose with the bench override; waits for `/readyz`; reads the admin key from the environment |
| `hotel_contract_test.go` | For each of the hotel's ten kinds, a realistic payload (the same data the hotel sends), with channels `email, whatsapp, push` → `202`, `whatsapp` `SKIPPED unsupported_channel`, the rest reach `SENT` in the sink; required vars from the template match the hotel's payload keys |
| `e2e_test.go` | Timelines for a full email round trip (send → open → click via the tracking URLs); SMS with a Twilio-style status callback from the sink; a small broadcast to completion; redrive of a failed delivery |

**Gotchas:** the contract test is the guard for PLAN §16's "maps onto this field for field". Put the hotel's payloads in `testdata/hotel/*.json`, copied from the hotel repo, so a change on either side shows up as a diff in review.

**Deviation (as built):**
- The tests carry the `e2e` build tag, and `doc.go` documents the package.
- They run sequentially, because some of them turn the shared sink and chaos knobs.
- `testdata/hotel/*.json` is generated from the seed templates' `example` data until it can be copied from the hotel repo.
- The SMS test covers both MSG91's DLR and Twilio's signed callback, the latter after a chaos failover.
- Redrive uses an SMTP 554 knob, as `smoke.sh` does.
- CI: `client` runs on every push. `e2e` runs on `main`, nightly and manual runs, and uploads the compose logs on failure. `build` vets the e2e package and validates both compose files.

## `web/`: web push demo

### `web/embed.go` + `web/demo/*`

**Built:** Day 6

**Purpose:** a page you open on your phone to register for web push, and the service worker that shows notifications and posts receipts (PLAN §11.1).

| File | Contents |
|---|---|
| `web/embed.go` | `//go:embed demo/*` → `var Demo embed.FS` |
| `web/demo/index.html` | Minimal page: user ID input, "Enable notifications" button, status text, a log of received messages. No framework |
| `web/demo/app.js` | Loads the Firebase JS SDK (modular, from the official CDN, pinned version); `Notification.requestPermission()` on the button click (browsers require a user gesture); `getToken(messaging, {vapidKey, serviceWorkerRegistration})`; `POST /v1/users/{id}/devices` with a **demo-scoped** API key (see gotchas) |
| `web/demo/firebase-messaging-sw.js` | `onBackgroundMessage` → `self.registration.showNotification(title, {body, data})`, then `fetch('/v1/receipts/push', {delivered})`; `notificationclick` → post `opened`, then `clients.openWindow(data.link)` |

**Gotchas:**
- The Firebase web config (`apiKey`, `projectId`, `messagingSenderId`, `appId`) and the VAPID public key are **not secrets**; they ship to every browser. The server injects them into `index.html` at request time from config (`internal/httpapi/demo.go`), so they aren't committed.
- Registering a device needs an API key, and anything in the page is public. Create a **separate** API client with a `demo` scope that can only call `POST /v1/users/{id}/devices`, and add that scope to the auth middleware (`internal/httpapi/auth.go`). Never embed the admin or hotel key.
- Web push requires HTTPS (or `localhost`). On the phone, open the page through the `cloudflared` tunnel URL, and set `PUBLIC_URL` to the same URL so the click and receipt links work.
- The service worker must be served from the site root scope (`/firebase-messaging-sw.js`), not from `/demo/`, or it can't control the page. Route it explicitly in 6.7.

**Deviation (as built):** the worker is `web/demo/sw.js` at `/demo/sw.js` with scope `/demo/`, and the page is `/demo/`, so the worker controls it (see `internal/httpapi/demo.go`). Web devices get **data-only** FCM messages (title and body in `data`), so the Firebase SDK never shows a notification by itself. Every push goes through `onBackgroundMessage` (page in the background) or `onMessage` in `app.js` (page focused), which show it and post `delivered`. A tap reaches `notificationclick` either way.

## `deploy/`

### `deploy/docker-compose.yml`

**Built:** Day 1, extended Day 10

#### Day 1: dev slice

**Purpose:** dependencies for local development. Day 10 (`deploy/docker-compose.yml`) adds the app services, replicas and profiles.

Services today:
- `postgres:17` with `POSTGRES_DB=notify`, a named volume, a healthcheck (`pg_isready`), and `command: postgres -c max_connections=200 -c shared_buffers=512MB`.
- `redis:7.4` with `command: redis-server --appendonly yes --appendfsync everysec`, healthcheck `redis-cli ping`.
- `axllent/mailpit` with ports 1025 (SMTP) and 8025 (UI).
- `migrate`: built from the Dockerfile's `migrate` target, `depends_on: postgres: condition: service_healthy`, `restart: "no"`. (A14)

**Gotchas:** publish ports on `127.0.0.1:` only, so a laptop on café Wi-Fi doesn't expose Postgres.

#### Day 10: full

Adds to the dev slice (`deploy/docker-compose.yml`):

| Service | Notes |
|---|---|
| `api-1`, `api-2` | `CMD=api`; healthcheck via `/app healthcheck` (`cmd/api/main.go`); `depends_on: migrate: service_completed_successfully` |
| `lb` | `caddy:2` with a three-line Caddyfile: `reverse_proxy api-1:8080 api-2:8080` with active health checks on `/readyz`. Published on `127.0.0.1:8080` |
| `worker-1`, `worker-2` | `CMD=worker`, `WORKER_ROLES=all`, `METRICS_ADDR=:9090` |
| `sink` | HTTP `:8090`, SMTP `:2525`; `CALLBACK_BASE=http://lb:8080` |
| `prometheus` | `deploy/prometheus.yml` + `rules.yml` |
| `grafana` | `profiles: [grafana]` (stretch, `deploy/grafana/`) |

`deploy/compose.bench.yml` is an override file that points every provider at the sink (`SMS_PRIMARY=msg91` with `MSG91_BASE_URL=http://sink:8090`, `TWILIO_BASE_URL=http://sink:8090`, `FCM_ENDPOINT=http://sink:8090`, `SMTP_HOST=sink`, `SMTP_PORT=2525`). `make bench` runs `docker compose -f docker-compose.yml -f compose.bench.yml up`. An override file is simpler than PLAN's "bench profile" for this, because what changes is environment, not which services run.

Postgres for benchmarks: `-c shared_buffers=1GB -c max_wal_size=4GB -c checkpoint_timeout=15min -c shared_preload_libraries=pg_stat_statements`. **Keep `synchronous_commit=on`.** The guarantees you're demonstrating rely on commits being durable; a benchmark with it off measures a different system.

Connection budget (PLAN §24.10): 2 API × 15 + 2 workers × 30 = 90 < `max_connections` 200.

**Deviation (as built, Day 10):**
- The load balancer is `caddy:2.10` (`deploy/Caddyfile`), with active `/readyz` checks every second.
- Worker metrics are published on `:9090` (worker-1) and `:9092` (worker-2).
- Prometheus is no longer behind a profile.
- Compose PUBLIC_URL stays browser-facing (`localhost:8080`). The sink therefore gained `-callback-base http://lb:8080`, which moves Twilio's StatusCallback to `lb` while signing the original URL, the one the API rebuilds from PUBLIC_URL.
- Make targets: `up-all`, `bench` and `down-all`.
- `PRIORITY_ISOLATION` and `PPROF_ENABLED` are built as config:
  - `queue.SetPriorityIsolation` is set once at start-up.
  - `StreamFor` sends high to bulk when isolation is off.
  - Pools read `queue.PoolStream`, which ignores the switch, so the high pools sit idle.
  - pprof is served on the worker's metrics listener.

### `deploy/prometheus.yml` + `deploy/rules.yml`

**Built:** Day 8

Scrape `api:8080/metrics` and `worker:9090/metrics` (both replicas via compose DNS), and `sink:8090/metrics` (the sink exports its ledger counts too). Interval 5 s for demos.

**Deviation (as built):**
- **Targets.** Until Day 10 the apps run on the host, so the targets are `host.docker.internal:8080` and `:9090`.
- **Running it.** Prometheus is a compose service under the `obs` profile, with its UI on `127.0.0.1:9091` because `:9090` is the worker's metrics port.
- **Sink.** It has no `/metrics`; its ledger is read over HTTP. Scrape it on Day 10 if it gains one.
- **Rules.** Besides the alerts below, `rules.yml` has `QueueRebuilt` and `LoopFailing`. CI validates both files with `promtool`.

Add a `rules.yml` the Month 8 monitoring platform can reuse (PLAN §23):

| Alert | Expression sketch |
|---|---|
| `BreakerOpen` | `max by (provider) (notif_breaker_state) == 2` for 5m |
| `DelayedQueueGrowing` | `deriv(notif_delayed_size[10m]) > 0` and `notif_delayed_size > 10000` |
| `SweeperRepairing` | `sum(rate(notif_sweeper_repairs_total[15m])) > 0` for 30m (repairs should be rare) |
| `StaleOutcomes` | `rate(notif_stale_outcomes_total[10m]) > 0` (leases too short or GC pauses) |
| `HighPriorityLag` | `histogram_quantile(0.99, rate(notif_end_to_end_seconds_bucket{priority="high"}[5m])) > 5` |

### `deploy/grafana/`

**Built:** Day 12 (stretch)

Provisioned datasource and one dashboard JSON: queue depth per stream, delayed size, send rate by channel/provider/result, end-to-end p50/p99 by priority, breaker state per provider, sweeper repairs by rule, fan-out rows/s. Screenshot it for the README. First item on the cut list (PLAN §20).

## `scripts/`

### `scripts/lib.sh` + `scripts/demo-*.sh`

**Built:** Day 11

**Purpose:** each headline demo as a script that narrates, waits, and ends with a pass/fail exit code (PLAN §19 table).

`lib.sh`: `set -euo pipefail`; `api()` (curl with the key and `--fail-with-body`); `wait_until <timeout> <command>`; `step "…"` (prints a numbered, coloured step); `assert_eq`; `psql_q` (runs a query in the postgres container).

| Script | Flow | Pass condition |
|---|---|---|
| `demo.sh` | Seed "me"; print the `/demo` URL; wait for a registered device; one send on push + SMS + email; poll the timeline | All three `SENT`; push reaches `DELIVERED` |
| `demo-failover.sh` | Chaos MSG91 `error_rate=1` → 30 SMS → chaos off → wait 35 s → 5 SMS | First batch all `provider=twilio` with `failover` events; breaker metric was 2; last batch `provider=msg91` |
| `demo-broadcast.sh` | Seed 1M (if not already); start `otp-probe`; `POST /v1/broadcasts` (print its latency); progress bar from `GET /v1/broadcasts/{id}`; stop probe | `COMPLETED`; invariants green; OTP p99 during ≤ 2× idle |
| `demo-redis-loss.sh` | Start a broadcast; at ~30% sent, **wipe Redis**; wait for completion | Invariants green; cross-check: 0 missing; prints the duplicate count |
| `demo-unsubscribe.sh` | Start a broadcast to a small audience including a Mailpit user; POST that user's unsubscribe link; wait | That user's remaining deliveries `SKIPPED opted_out` |

**Gotchas for `demo-redis-loss.sh`:** Redis runs with `appendonly yes` on a named volume. `docker compose kill redis && docker compose up -d redis` restores the data from the AOF file, and **nothing is lost**, so the demo proves nothing. Either remove the volume between kill and start (`docker compose rm -sf redis && docker volume rm <project>_redis-data`) or run `FLUSHALL` against the live instance. Do the volume removal: it's the more convincing failure.

### `scripts/invariants.sql`

**Built:** Day 10

**Purpose:** the proof that nothing was lost or duplicated (PLAN §19). Every check returns its violation count; the script exits non-zero if any is above zero (`\set ON_ERROR_STOP on` plus a final `DO` block that raises).

Takes the broadcast ID as `:bid`.

| Check | Violation query sketch |
|---|---|
| One row per (user, channel) | `SELECT count(*) FROM (SELECT user_id, channel FROM deliveries WHERE notification_id = :bid GROUP BY 1, 2 HAVING count(*) > 1) x` |
| Every audience user covered | Audience users (for `all`: `seq ≤ max(end_seq)` of the chunks) with no delivery row at all |
| Chunk accounting | `sum(rows_created)` ≠ `count(*)` of deliveries; any chunk not `ENQUEUED` |
| Nothing active after completion | Status `COMPLETED` and any delivery in `SCHEDULED/PENDING/SENDING/RETRY` |
| Receipts imply a send | `DELIVERED/OPENED/CLICKED` with `sent_at IS NULL` |
| Sends carry a provider ID | `SENT+` with `provider_msg_id IS NULL` |
| Attempts bounded | `attempts > max_attempts` |
| Opt-outs respected | `sent_at` after the user's opt-out `updated_at` for a non-mandatory category on that channel |

### `scripts/crosscheck.sh`

**Built:** Day 10

**Purpose:** compare what Postgres says was sent with what the provider (the sink) actually received.

1. `curl sink/ledger/export` → CSV `delivery_id,count`.
2. `\copy` it into a temporary table in Postgres.
3. Report:
   - **Missing:** deliveries `SENT+` that the sink never received. Must be **0**; anything else is a bug.
   - **Never sent:** deliveries that resolved to `PENDING` and ended neither `SENT+` nor `FAILED`/`EXPIRED`. Must be **0** after completion.
   - **Duplicates:** ledger count > 1. Expected small and non-zero after chaos; print the number and the `stale_outcome` event count next to it (A1), so the blog can explain where each duplicate came from.
   - **Unknown:** ledger IDs not in Postgres. Must be 0.

**Deviation (as built, Days 10–11):**
- `crosscheck.sh <notification id>` is scoped to one notification. Push ledger keys are `delivery_id:token`, so they're split before joining. It prints a `CROSSCHECK missing=… never_sent=… duplicates=… unknown=… stale_outcomes=…` line for the demos to read.
- `invariants.sql` also checks that suppressed addresses got nothing.
- The demos broadcast a **marketing** template, `scripts/templates/weekend_offer.json`. `lib.sh`'s `ensure_template` creates it through the API, because the seed's opt-outs are for `marketing` and no hotel template is in that category.
- `demo-unsubscribe.sh` slows email with the sink's SMTP latency knob. It then unsubscribes the last user in line while that user's delivery is still PENDING, so the skip comes from the worker's claim-time preference check, not from planning.
- `demo-broadcast.sh` runs a built loadgen binary, because `go run` doesn't pass SIGTERM on to the probe.
- The runbook is a file after all: `docs/runbook.md`. It covers setup, the live demo, the tuning loop, the isolation experiment, the chaos matrix and the results tables.

## `docs/blog/`

### `docs/blog/`

**Built:** Day 14

PLAN §21's outline. Two additions from this design process that make strong sections:
- **"The bugs in my design"**: A1 (the fencing token), A2/A3 (scheduled sends and the repair loop that fought the system), A4 (fan-out wasn't repairable), A22 (receipts racing the writer). Each is a short, concrete story with a failure scenario, which is exactly what readers remember.
- **"How I know"**: the evidence map above, with the duplicate count and where every duplicate came from.

## Runbook: tuning and chaos (Days 10–11)

Not a file: the procedure for the 1M run and the chaos matrix. Record each scenario's outcome in the README.

**Tuning loop (Day 10):** run the 1M broadcast, then look in this order:
1. `pg_stat_statements` ordered by `total_exec_time`: the claim, `ApplyOutcomes` and `CommitChunk` should dominate. Anything else at the top is a bug or a missing index.
2. Worker CPU profile: add `net/http/pprof` to the worker's metrics listener behind `PPROF_ENABLED=true`, and capture `go tool pprof http://localhost:9090/debug/pprof/profile?seconds=30` during the run.
3. The parameters in PLAN §19's tuning chart: `CLAIM_BATCH` 1/10/50/200, the bulk flush interval, pool sizes, `FANOUT_WORKERS`, `PG_MAX_CONNS`. Change one at a time and record each run's CSV.

**Isolation off/on experiment.** Add `PRIORITY_ISOLATION` (default `true`). When `false`, `queue.StreamFor` maps `high` to the `bulk` stream, so OTPs queue behind the broadcast, and the high pools sit idle. Run `demo-broadcast.sh` both ways; the OTP p99 chart is the blog's centrepiece (PLAN §21 item 5).

**Chaos matrix (Day 11):**

| Scenario | How | Expected |
|---|---|---|
| Redis wiped mid-broadcast | `demo-redis-loss.sh` | Completes; 0 missing; duplicates reported |
| Worker `kill -9` mid-batch | `docker kill -s KILL worker-1` at 30% | Lease expiry + R2 + `XAUTOCLAIM`; 0 missing |
| Worker `SIGTERM` mid-batch | `docker stop worker-1` | Drains within 25 s; no rows left `SENDING` from that worker |
| Postgres restart | `docker compose restart postgres` | API `503` during the outage, `/readyz` unavailable; workers back off and resume; 0 missing |
| Redis down at accept time | `docker compose stop redis`, send 100 OTPs, start it | All `202` with `Notification-Queue: deferred`; all `SENT` within ~30 s of Redis returning (R1) |
| Two sweepers | Both workers run the sweeper role | `notif_loop_duration_seconds{loop="sweeper"}` shows work on only one at a time |
| Provider latency spike | Chaos `latency_ms=15000` on FCM | Sends time out → retries; breaker opens; no stuck `SENDING` rows |
| Unsubscribe mid-broadcast | `demo-unsubscribe.sh` | Remaining deliveries skipped |

Record each scenario's outcome in a table in the README. This table is the evidence behind the "Guarantees" section.
