package postgres_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

// insertBroadcast inserts a broadcast notification with the given audience
// JSON and status, due now.
func insertBroadcast(t *testing.T, db *pgxpool.Pool, audience, status string) uuid.UUID {
	t.Helper()
	id := pgtest.InsertNotification(t, db, pgtest.NotificationRow{Type: "broadcast", Priority: "bulk", Status: status})
	exec(t, db, `UPDATE notifications SET audience = $2::jsonb WHERE id = $1`, id, audience)
	return id
}

// insertUsers inserts n users and returns their IDs in seq order.
func insertUsers(t *testing.T, db *pgxpool.Pool, n int) []string {
	t.Helper()
	out := make([]string, n)
	for i := range out {
		out[i] = pgtest.InsertUser(t, db, pgtest.UserRow{
			ID: fmt.Sprintf("u%04d", i), Email: fmt.Sprintf("u%04d@example.com", i),
		})
	}
	return out
}

// plan runs WithPlan with the real planning steps and returns the chunks.
func plan(t *testing.T, st *postgres.Store, size int) (domain.Notification, []domain.Chunk, bool) {
	t.Helper()
	var (
		got    domain.Notification
		chunks []domain.Chunk
	)
	found, err := st.WithPlan(t.Context(), func(tx *postgres.Tx, n domain.Notification) error {
		got = n
		cs, err := tx.Boundaries(t.Context(), *n.Audience, size)
		if err != nil {
			return err
		}
		chunks = cs
		to := domain.NotificationFanningOut
		if len(cs) == 0 {
			to = domain.NotificationDispatched
		} else if err := tx.InsertChunks(t.Context(), n.ID, cs); err != nil {
			return err
		}
		_, err = tx.SetStatus(t.Context(), n.ID, domain.NotificationAccepted, to)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got, chunks, found
}

func notificationStatus(t *testing.T, db *pgxpool.Pool, id uuid.UUID) string {
	t.Helper()
	var s string
	if err := db.QueryRow(t.Context(), `SELECT status FROM notifications WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func deliveriesFor(n domain.Notification, rs []domain.ChunkRecipient) []domain.Delivery {
	out := make([]domain.Delivery, 0, len(rs))
	for _, r := range rs {
		out = append(out, domain.Delivery{
			ID: uuid.Must(uuid.NewV7()), NotificationID: n.ID, UserID: r.UserID, Channel: domain.ChannelEmail,
			Priority: domain.PriorityBulk, Status: domain.StatusPending, Address: r.State.Email, MaxAttempts: 3,
		})
	}
	return out
}

func TestPlan_ChunksCoverTheAudienceOnce(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	users := insertUsers(t, db, 25)
	id := insertBroadcast(t, db, `{"all":true}`, "ACCEPTED")

	n, chunks, found := plan(t, st, 10)
	if !found || n.ID != id || n.Audience == nil || !n.Audience.All {
		t.Fatalf("WithPlan = %v, %+v", found, n)
	}
	if len(chunks) != 3 {
		t.Fatalf("chunks = %+v, want 3", chunks)
	}
	if s := notificationStatus(t, db, id); s != "FANNING_OUT" {
		t.Errorf("status = %s, want FANNING_OUT", s)
	}
	seen := map[string]bool{}
	for _, c := range chunks {
		rs := must(st.ChunkRecipients(t.Context(), n, c))(t)
		if c.No < 2 && len(rs) != 10 {
			t.Errorf("chunk %d has %d recipients, want 10", c.No, len(rs))
		}
		for _, r := range rs {
			if seen[r.UserID] {
				t.Errorf("user %s in two chunks", r.UserID)
			}
			seen[r.UserID] = true
			if !r.State.Enabled[domain.ChannelEmail] || r.State.Email == "" {
				t.Errorf("recipient %+v: want email enabled and set", r)
			}
		}
	}
	if len(seen) != len(users) {
		t.Errorf("chunks cover %d users, want %d", len(seen), len(users))
	}

	if _, _, found := plan(t, st, 10); found {
		t.Error("a FANNING_OUT broadcast was planned twice")
	}
}

func TestPlan_FilteredAndEmptyAudiences(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	users := insertUsers(t, db, 6)
	exec(t, db, `UPDATE users SET attrs = '{"city":"BLR"}' WHERE id = ANY($1)`, []string{users[1], users[4]})

	attrs := insertBroadcast(t, db, `{"attrs":{"city":"BLR"}}`, "ACCEPTED")
	n, chunks, _ := plan(t, st, 1000)
	if n.ID != attrs || len(chunks) != 1 {
		t.Fatalf("attrs plan: %v, %+v", n.ID, chunks)
	}
	if rs := must(st.ChunkRecipients(t.Context(), n, chunks[0]))(t); len(rs) != 2 {
		t.Errorf("attrs recipients = %d, want 2", len(rs))
	}

	ids := insertBroadcast(t, db, fmt.Sprintf(`{"user_ids":[%q,"nobody"]}`, users[2]), "ACCEPTED")
	n, chunks, _ = plan(t, st, 1000)
	if n.ID != ids || len(chunks) != 1 {
		t.Fatalf("user_ids plan: %v, %+v", n.ID, chunks)
	}
	if rs := must(st.ChunkRecipients(t.Context(), n, chunks[0]))(t); len(rs) != 1 || rs[0].UserID != users[2] {
		t.Errorf("user_ids recipients = %+v, want only %s (unknown IDs are ignored)", rs, users[2])
	}

	empty := insertBroadcast(t, db, `{"attrs":{"city":"nowhere"}}`, "ACCEPTED")
	if n, chunks, _ = plan(t, st, 1000); n.ID != empty || len(chunks) != 0 {
		t.Fatalf("empty plan: %v, %+v", n.ID, chunks)
	}
	if s := notificationStatus(t, db, empty); s != "DISPATCHED" {
		t.Errorf("empty audience: %s, want DISPATCHED", s)
	}
}

func TestPlan_FutureSendAtAndRollback(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	insertUsers(t, db, 3)
	id := insertBroadcast(t, db, `{"all":true}`, "ACCEPTED")
	exec(t, db, `UPDATE notifications SET send_at = now() + interval '1 hour' WHERE id = $1`, id)
	if _, _, found := plan(t, st, 10); found {
		t.Fatal("a broadcast due in an hour was planned")
	}

	exec(t, db, `UPDATE notifications SET send_at = NULL WHERE id = $1`, id)
	boom := errors.New("boom")
	_, err := st.WithPlan(t.Context(), func(tx *postgres.Tx, n domain.Notification) error {
		cs := must(tx.Boundaries(t.Context(), *n.Audience, 10))(t)
		if err := tx.InsertChunks(t.Context(), n.ID, cs); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithPlan = %v, want boom", err)
	}
	var chunks int
	_ = db.QueryRow(t.Context(), `SELECT count(*) FROM broadcast_chunks WHERE notification_id = $1`, id).Scan(&chunks)
	if s := notificationStatus(t, db, id); s != "ACCEPTED" || chunks != 0 {
		t.Errorf("after a failed plan: %s with %d chunks; want ACCEPTED with none (A19)", s, chunks)
	}
}

// CommitChunk on each chunk state: PENDING inserts, COMMITTED returns the
// same pending rows, ENQUEUED is Skipped.
func TestCommitChunk_IsIdempotent(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	insertUsers(t, db, 4)
	id := insertBroadcast(t, db, `{"all":true}`, "ACCEPTED")
	n, chunks, _ := plan(t, st, 10)
	ds := deliveriesFor(n, must(st.ChunkRecipients(t.Context(), n, chunks[0]))(t))

	first := must(st.CommitChunk(t.Context(), id, 0, ds))(t)
	if first.Skipped || first.Created != 4 || len(first.Pending) != 4 {
		t.Fatalf("first commit = %+v", first)
	}
	var enqueued int
	_ = db.QueryRow(t.Context(), `SELECT count(*) FROM deliveries WHERE notification_id = $1 AND enqueued_at IS NOT NULL`, id).Scan(&enqueued)
	if enqueued != 4 {
		t.Errorf("%d rows with enqueued_at, want 4: R1 must not see fan-out rows (A4)", enqueued)
	}

	again := must(st.CommitChunk(t.Context(), id, 0, deliveriesFor(n, nil)))(t)
	if again.Skipped || again.Created != 0 || len(again.Pending) != 4 {
		t.Errorf("re-run on COMMITTED = %+v; want the same 4 pending, nothing created", again)
	}

	dispatched := must(st.FinishChunk(t.Context(), id, 0))(t)
	if !dispatched || notificationStatus(t, db, id) != "DISPATCHED" {
		t.Errorf("finishing the only chunk: dispatched = %v", dispatched)
	}
	if res := must(st.CommitChunk(t.Context(), id, 0, ds))(t); !res.Skipped {
		t.Errorf("re-run on ENQUEUED = %+v, want Skipped", res)
	}

	p := must(st.Progress(t.Context(), id, nil))(t)
	if p.ChunksTotal != 1 || p.ChunksDone != 1 || p.ByStatus[domain.StatusPending] != 4 {
		t.Errorf("progress = %+v", p)
	}
	if _, err := st.Progress(t.Context(), id, &uuid.Nil); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("another client's progress: %v, want ErrNotFound (A13)", err)
	}

	exec(t, db, `UPDATE deliveries SET status = 'SENT' WHERE notification_id = $1`, id)
	f := must(st.Finalise(t.Context()))(t)
	if f.Completed != 1 || notificationStatus(t, db, id) != "COMPLETED" {
		t.Errorf("finalise = %+v", f)
	}
	if _, err := st.RequestCancel(t.Context(), id); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("cancel of a COMPLETED broadcast: %v, want ErrConflict", err)
	}
}

func TestCancel_SkipsChunksAndCancelsRows(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	insertUsers(t, db, 4)
	id := insertBroadcast(t, db, `{"all":true}`, "ACCEPTED")
	n, _, _ := plan(t, st, 2)
	c0 := must(st.Chunk(t.Context(), domain.ChunkRef{NotificationID: id, ChunkNo: 0}))(t)
	must(st.CommitChunk(t.Context(), id, 0, deliveriesFor(n, must(st.ChunkRecipients(t.Context(), n, c0))(t))))(t)

	if s := must(st.RequestCancel(t.Context(), id))(t); s != domain.NotificationCancelling {
		t.Fatalf("RequestCancel = %s", s)
	}
	if s := must(st.RequestCancel(t.Context(), id))(t); s != domain.NotificationCancelling {
		t.Errorf("second RequestCancel = %s, want CANCELLING again", s)
	}
	if res := must(st.CommitChunk(t.Context(), id, 1, nil))(t); !res.Skipped {
		t.Errorf("chunk after cancel = %+v, want Skipped", res)
	}

	if ids := must(st.Cancelling(t.Context(), 10))(t); len(ids) != 1 || ids[0] != id {
		t.Errorf("Cancelling = %v", ids)
	}
	if got := must(st.CancelPendingBatch(t.Context(), id, 1))(t); got != 1 {
		t.Errorf("first batch = %d, want 1", got)
	}
	if got := must(st.CancelPendingBatch(t.Context(), id, 10))(t); got != 1 {
		t.Errorf("second batch = %d, want 1", got)
	}
	if !must(st.MarkCancelled(t.Context(), id))(t) || notificationStatus(t, db, id) != "CANCELLED" {
		t.Error("MarkCancelled did not settle the broadcast")
	}
	var events, open int
	_ = db.QueryRow(t.Context(), `SELECT count(*) FROM delivery_events e JOIN deliveries d ON d.id = e.delivery_id
	                               WHERE d.notification_id = $1 AND e.type = 'cancelled'`, id).Scan(&events)
	_ = db.QueryRow(t.Context(), `SELECT count(*) FROM broadcast_chunks WHERE notification_id = $1 AND status <> 'ENQUEUED'`, id).Scan(&open)
	if events != 2 || open != 0 {
		t.Errorf("%d cancelled events, %d open chunks; want 2 and 0", events, open)
	}
}

// A7: a chunk commit in flight holds the notification FOR SHARE, so the cancel
// waits for it, and the rows it inserted are there for CancelPendingBatch.
func TestCancel_WaitsForAChunkInFlight(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	insertUsers(t, db, 1)
	id := insertBroadcast(t, db, `{"all":true}`, "ACCEPTED")
	plan(t, st, 10)

	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `SELECT status FROM notifications WHERE id = $1 FOR SHARE`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
		INSERT INTO deliveries (id, notification_id, user_id, channel, priority, status, max_attempts, next_attempt_at, enqueued_at)
		VALUES ($1, $2, 'u0000', 'email', 'bulk', 'PENDING', 3, now(), now())`, uuid.Must(uuid.NewV7()), id); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := st.RequestCancel(t.Context(), id)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("RequestCancel returned (%v) while a chunk held the row", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := must(st.CancelPendingBatch(t.Context(), id, 10))(t); got != 1 {
		t.Errorf("cancelled %d, want the 1 row the chunk committed", got)
	}
}

func TestSweepChunkRules(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	insertUsers(t, db, 6)
	id := insertBroadcast(t, db, `{"all":true}`, "ACCEPTED")
	n, _, _ := plan(t, st, 2) // chunks 0, 1, 2

	// Chunk 0 committed a minute ago, never finished: R7.
	c0 := must(st.Chunk(t.Context(), domain.ChunkRef{NotificationID: id, ChunkNo: 0}))(t)
	must(st.CommitChunk(t.Context(), id, 0, deliveriesFor(n, must(st.ChunkRecipients(t.Context(), n, c0))(t))))(t)
	exec(t, db, `UPDATE broadcast_chunks SET committed_at = now() - interval '1 minute' WHERE notification_id = $1 AND chunk_no = 0`, id)
	// Chunk 1: entry never written, created a minute ago: R6. Chunk 2: written just now.
	exec(t, db, `UPDATE broadcast_chunks SET created_at = now() - interval '1 minute' WHERE notification_id = $1`, id)
	if err := st.MarkChunksFanoutEnqueued(t.Context(), []domain.ChunkRef{{NotificationID: id, ChunkNo: 2}}); err != nil {
		t.Fatal(err)
	}

	r7 := must(st.CommittedChunks(t.Context(), 30*time.Second, 10))(t)
	if len(r7) != 1 || r7[0].ChunkNo != 0 {
		t.Fatalf("R7 = %+v, want chunk 0", r7)
	}
	if again := must(st.CommittedChunks(t.Context(), 30*time.Second, 10))(t); len(again) != 0 {
		t.Errorf("R7 twice within the grace = %+v, want nothing", again)
	}
	if p := must(st.ChunkPending(t.Context(), r7[0]))(t); len(p) != 2 {
		t.Errorf("ChunkPending = %d rows, want 2", len(p))
	}

	r6 := must(st.UnenqueuedChunks(t.Context(), 30*time.Second, time.Hour, 10))(t)
	if len(r6) != 1 || r6[0].ChunkNo != 1 {
		t.Errorf("R6 = %+v, want chunk 1", r6)
	}

	var (
		all   []domain.ChunkRef
		after *domain.ChunkRef
	)
	for {
		page := must(st.PendingChunks(t.Context(), after, 1))(t)
		all = append(all, page...)
		if len(page) < 1 {
			break
		}
		after = &page[len(page)-1]
	}
	if len(all) != 2 || all[0].ChunkNo != 1 || all[1].ChunkNo != 2 {
		t.Errorf("PendingChunks = %+v, want chunks 1 and 2", all)
	}
}
