# Runbook: demos, tuning and chaos

How to run the demos, the 1M benchmark, the isolation experiment and the
chaos matrix. Record every outcome in the tables at the end; the README's
"Guarantees" and "Numbers" sections are built from them.

## Setup

```bash
cp .env.example .env
make key            # → ADMIN_BOOTSTRAP_KEY in .env
make tracking-key   # → TRACKING_KEYS in .env
make bench          # everything in compose, every provider pointed at the sink
```

`make bench` builds the images, runs the migrations and starts two APIs behind
`lb` (`127.0.0.1:8080`), two workers (metrics on `:9090` and `:9092`), the
sink (`:8090`), Prometheus (`:9091`) and Postgres tuned for the 1M run.
`make down-all` removes everything, volumes included.

Tools on the host: Docker, Go, `curl`, `jq`.

## The live demo (`make demo`)

Real providers, real phone. The apps run on the host, so they use your `.env`:

1. In `.env`: FCM (`FCM_PROJECT_ID`, `FCM_CREDENTIALS_FILE`), the Firebase web
   config and `FIREBASE_VAPID_KEY`, `DEMO_ENABLED=true`, `DEMO_API_KEY`
   (`make key`), SMTP and SMS credentials.
2. `cloudflared tunnel --url http://localhost:8080` and set `PUBLIC_URL` to
   the tunnel URL (web push needs HTTPS; tracking and Twilio callbacks use it).
3. `make up && make migrate`, then `make run-api` and `make run-worker`.
4. `ME_EMAIL=… ME_PHONE=+91… make demo`. Open the printed `/demo/` URL on the
   phone and enable notifications for `demo_me`.

## Tuning loop (Day 10)

Run `USERS=1000000 make demo-broadcast`, then look in this order:

1. **Postgres.** `pg_stat_statements` is preloaded by the bench override:

   ```sql
   SELECT calls, round(total_exec_time) AS ms, round(mean_exec_time::numeric, 2) AS mean_ms,
          left(regexp_replace(query, '\s+', ' ', 'g'), 100) AS query
     FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 15;
   ```

   The claim, `ApplyOutcomes` and `CommitChunk` should dominate. Anything
   else at the top is a bug or a missing index. Reset between runs with
   `SELECT pg_stat_statements_reset();`.
2. **Worker CPU.** `PPROF_ENABLED=true make bench`, then during a run:
   `go tool pprof -http=: http://127.0.0.1:9090/debug/pprof/profile?seconds=30`.
3. **Parameters**, one at a time, one CSV per run (`demo-out/`): `CLAIM_BATCH`
   (1/10/50/200), `RESULT_FLUSH_MS_BULK`, `POOL_*_BULK`, `FANOUT_WORKERS`,
   `FANOUT_CHUNK`, `PG_MAX_CONNS`. Set them in `.env` (compose passes the
   worker the ones it names; add others to `x-worker` in
   `deploy/docker-compose.yml`) and `make bench` again.

## Isolation experiment

`PRIORITY_ISOLATION=false` sends high-priority deliveries to the bulk streams,
so the OTP probe queues behind the broadcast and the high pools sit idle. The
API and every worker must agree, so restart the whole stack:

```bash
PRIORITY_ISOLATION=true  make bench && make demo-broadcast   # demo-out/isolation-true-*.json
PRIORITY_ISOLATION=false make bench && P99_FACTOR=1000 make demo-broadcast
                                                              # demo-out/isolation-false-*.json
```

(`P99_FACTOR=1000` because without isolation the probe is expected to fail
the 2× bound; that's the point.) Chart `e2e_ms` from the four CSVs
(idle/during × on/off): it's the blog's centrepiece.

## Chaos matrix (Day 11)

Start a broadcast for the scenarios that need one:

```bash
make seed SEED_FLAGS="--users 200000 --truncate"
curl -fsS -X POST localhost:8090/ledger/reset
# POST /v1/broadcasts as in scripts/demo-broadcast.sh; note the ID as BID
```

Afterwards always run `make invariants BID=…` and `make crosscheck BID=…`.

| Scenario | How | Expected |
|---|---|---|
| Redis wiped mid-broadcast | `make demo-redis-loss` | Completes; 0 missing; duplicates reported |
| Worker `kill -9` mid-batch | `docker compose -f deploy/docker-compose.yml kill -s KILL worker-1` at ~30% | Leases expire, R2 and `XAUTOCLAIM` pick the rows up; 0 missing |
| Worker `SIGTERM` mid-batch | `docker compose -f deploy/docker-compose.yml stop worker-1` | Drains within 25 s; `SELECT count(*) FROM deliveries WHERE status = 'SENDING'` falls to 0 without worker-1 |
| Postgres restart | `docker compose -f deploy/docker-compose.yml restart postgres` | API `503` and `/readyz` unavailable during the outage; workers back off and resume; 0 missing |
| Redis down at accept time | `docker compose … stop redis`; send 100 OTPs (`make loadgen LOADGEN_FLAGS="-rate 10 -duration 10s -kind hold_expiring -channels sms -priority high"`); `docker compose … start redis` | All `202` with `Notification-Queue: deferred`; all `SENT` within ~30 s of Redis returning (R1) |
| Two sweepers | Both workers have the sweeper role (the default) | `notif_loop_duration_seconds{loop="sweeper"}` shows work on one worker at a time |
| Provider latency spike | `curl -X POST localhost:8090/knobs/fcm -d '{"latency_ms":15000}'` | Sends time out → retries; breaker opens; no rows stuck in `SENDING` |
| Unsubscribe mid-broadcast | `make demo-unsubscribe` | The user's remaining deliveries `SKIPPED opted_out` |
| SMS provider outage | `make demo-failover` | Twilio takes over; breaker opens; MSG91 back after recovery |

## Results

Fill in after each run (hardware: CPU, RAM, disk; Docker resources).

### 1M broadcast

| Run | Isolation | Accept latency | Fan-out + delivery | Deliveries/s | OTP e2e p99 idle → during | Missing | Duplicates |
|---|---|---|---|---|---|---|---|
| | on | | | | | | |
| | off | | | | | | |

### Chaos

| Scenario | Date | Outcome | Missing | Duplicates | `stale_outcome` events | Notes |
|---|---|---|---|---|---|---|
| Redis wiped | | | | | | |
| Worker kill -9 | | | | | | |
| Worker SIGTERM | | | | | | |
| Postgres restart | | | | | | |
| Redis down at accept | | | | | | |
| Two sweepers | | | | | | |
| Provider latency spike | | | | | | |
| Unsubscribe mid-broadcast | | | | | | |
| SMS outage | | | | | | |
