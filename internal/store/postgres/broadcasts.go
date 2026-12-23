package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Broadcasts (PLAN §9, A4, A7, A19). The notification row moves
// ACCEPTED → FANNING_OUT → DISPATCHED → COMPLETED, or to CANCELLING →
// CANCELLED; each chunk moves PENDING → COMMITTED → ENQUEUED.

// CreateBroadcast inserts n (status ACCEPTED, no deliveries) with its response
// body, in one transaction. If another notification holds the idempotency key
// it inserts nothing and returns that one's record (see InsertNotification).
func (s *Store) CreateBroadcast(ctx context.Context, n *domain.Notification, body []byte) (bool, domain.IdempotencyRecord, error) {
	var (
		inserted bool
		existing domain.IdempotencyRecord
	)
	err := s.WithTx(ctx, func(tx *Tx) error {
		var err error
		if inserted, existing, err = tx.InsertNotification(ctx, n); err != nil || !inserted {
			return err
		}
		return tx.SaveResponse(ctx, n.ID, body)
	})
	if err != nil {
		return false, domain.IdempotencyRecord{}, err
	}
	return inserted, existing, nil
}

const broadcastCols = `id, client_id, idempotency_key, template_key, template_version, category, priority,
       channels, audience, status, send_at, created_at`

func scanBroadcast(row pgx.Row) (domain.Notification, error) {
	var (
		n                domain.Notification
		priority, status string
		channels         []string
		audience         audienceJSON
	)
	if err := row.Scan(&n.ID, &n.ClientID, &n.IdempotencyKey, &n.TemplateKey, &n.TemplateVersion, &n.Category,
		&priority, &channels, &audience, &status, &n.SendAt, &n.CreatedAt); err != nil {
		return domain.Notification{}, mapErr(err)
	}
	n.Type = domain.NotificationBroadcast
	n.Priority = domain.Priority(priority)
	n.Status = domain.NotificationStatus(status)
	if channels != nil {
		n.Channels = toChannels(channels)
	}
	a := domain.Audience{All: audience.All, Attrs: audience.Attrs, UserIDs: audience.UserIDs}
	n.Audience = &a
	return n, nil
}

// A13 as for GetNotification: $2 NULL is an admin. Index: notifications_pkey.
const broadcastSQL = `SELECT ` + broadcastCols + `
FROM notifications
WHERE id = $1 AND type = 'broadcast' AND ($2::uuid IS NULL OR client_id = $2)`

// Broadcast returns the broadcast with its audience. Data is not loaded: the
// worker reads it at claim time. Errors: domain.ErrNotFound, also for a
// transactional notification or another client's broadcast.
func (s *Store) Broadcast(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.Notification, error) {
	n, err := scanBroadcast(s.pool.QueryRow(ctx, broadcastSQL, id, clientID))
	if err != nil {
		return domain.Notification{}, fmt.Errorf("broadcast: %w", err)
	}
	return n, nil
}

// --- planning (A19) ---

// SKIP LOCKED: two planners never wait on each other; each takes a different
// broadcast or none. Index: notifications_broadcast_open.
const claimBroadcastSQL = `SELECT ` + broadcastCols + `
FROM notifications
WHERE type = 'broadcast' AND status = 'ACCEPTED' AND coalesce(send_at, created_at) <= now()
ORDER BY created_at
LIMIT 1
FOR UPDATE SKIP LOCKED`

// WithPlan claims the oldest due ACCEPTED broadcast and runs fn with it in the
// claiming transaction, committing if fn returns nil. found is false when no
// broadcast is due. An error rolls everything back: the broadcast is still
// ACCEPTED with no chunks, and the next pass plans it again (A19).
func (s *Store) WithPlan(ctx context.Context, fn func(*Tx, domain.Notification) error) (bool, error) {
	found := false
	err := s.WithTx(ctx, func(tx *Tx) error {
		n, err := scanBroadcast(tx.tx.QueryRow(ctx, claimBroadcastSQL))
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim broadcast: %w", err)
		}
		found = true
		return fn(tx, n)
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// audienceFilter returns the WHERE fragment for a, over alias u, with its
// argument as $argN. The fragments are fixed strings, one per audience shape;
// user input only ever travels as a bind parameter.
func audienceFilter(a domain.Audience, argN int) (string, []any) {
	switch {
	case len(a.Attrs) > 0:
		return fmt.Sprintf(" AND u.attrs @> $%d::jsonb", argN), []any{a.Attrs} // users_attrs_gin
	case a.UserIDs != nil:
		return fmt.Sprintf(" AND u.id = ANY($%d::text[])", argN), []any{a.UserIDs} // users_pkey
	default:
		return "", nil // all
	}
}

// One pass computes every chunk's boundaries (PLAN §9 walks the index with
// one OFFSET query per chunk). For "all" the window reads users.seq's unique
// index in order and needs no sort.
const boundariesSQL = `
SELECT chunk_no, min(seq), max(seq)
  FROM (SELECT u.seq, (row_number() OVER (ORDER BY u.seq) - 1) / $1 AS chunk_no
          FROM users u
         WHERE true%s) t
 GROUP BY chunk_no
 ORDER BY chunk_no`

// Boundaries splits a's current members into chunks of at most size users,
// by users.seq. Users created later have a larger seq than any chunk, so a
// broadcast goes to its audience as it was when planned.
func (t *Tx) Boundaries(ctx context.Context, a domain.Audience, size int) ([]domain.Chunk, error) {
	filter, args := audienceFilter(a, 2)
	sql := fmt.Sprintf(boundariesSQL, filter) //nolint:gosec // a fixed fragment (audienceFilter); values are bind parameters
	rows, err := t.tx.Query(ctx, sql, append([]any{size}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("boundaries: %w", mapErr(err))
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Chunk, error) {
		var c domain.Chunk
		err := r.Scan(&c.No, &c.StartSeq, &c.EndSeq)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("boundaries: %w", mapErr(err))
	}
	return out, nil
}

const insertChunksSQL = `
INSERT INTO broadcast_chunks (notification_id, chunk_no, start_seq, end_seq)
SELECT $1::uuid, * FROM unnest($2::int[], $3::bigint[], $4::bigint[])`

// InsertChunks stores cs as PENDING chunks of broadcast id, in one statement.
func (t *Tx) InsertChunks(ctx context.Context, id uuid.UUID, cs []domain.Chunk) error {
	nos, starts, ends := make([]int, len(cs)), make([]int64, len(cs)), make([]int64, len(cs))
	for i, c := range cs {
		nos[i], starts[i], ends[i] = c.No, c.StartSeq, c.EndSeq
	}
	if _, err := t.tx.Exec(ctx, insertChunksSQL, id, nos, starts, ends); err != nil {
		return fmt.Errorf("insert chunks: %w", mapErr(err))
	}
	return nil
}

const setStatusSQL = `UPDATE notifications SET status = $3 WHERE id = $1 AND status = $2`

// SetStatus moves notification id from one status to another and reports
// whether it was in from.
func (t *Tx) SetStatus(ctx context.Context, id uuid.UUID, from, to domain.NotificationStatus) (bool, error) {
	tag, err := t.tx.Exec(ctx, setStatusSQL, id, string(from), string(to))
	if err != nil {
		return false, fmt.Errorf("set status: %w", mapErr(err))
	}
	return tag.RowsAffected() == 1, nil
}

// Index: broadcast_chunks_pkey.
const markChunksFanoutEnqueuedSQL = `
UPDATE broadcast_chunks c SET enqueued_at = now()
  FROM unnest($1::uuid[], $2::int[]) AS r(notification_id, chunk_no)
 WHERE c.notification_id = r.notification_id AND c.chunk_no = r.chunk_no AND c.status = 'PENDING'`

// MarkChunksFanoutEnqueued records that the chunks' q:fanout entries were
// written. Best effort, like MarkEnqueued: if it fails the sweeper's R6 writes
// them again, and a duplicate entry costs one CommitChunk that does nothing.
func (s *Store) MarkChunksFanoutEnqueued(ctx context.Context, refs []domain.ChunkRef) error {
	if len(refs) == 0 {
		return nil
	}
	ids, nos := make([]uuid.UUID, len(refs)), make([]int, len(refs))
	for i, r := range refs {
		ids[i], nos[i] = r.NotificationID, r.ChunkNo
	}
	if _, err := s.pool.Exec(ctx, markChunksFanoutEnqueuedSQL, ids, nos); err != nil {
		return fmt.Errorf("mark chunks enqueued: %w", mapErr(err))
	}
	return nil
}

// --- chunk workers (A4, A7) ---

// Index: broadcast_chunks_pkey.
const chunkSQL = `SELECT chunk_no, start_seq, end_seq FROM broadcast_chunks WHERE notification_id = $1 AND chunk_no = $2`

// Chunk returns the chunk's seq range. Errors: domain.ErrNotFound.
func (s *Store) Chunk(ctx context.Context, ref domain.ChunkRef) (domain.Chunk, error) {
	var c domain.Chunk
	if err := s.pool.QueryRow(ctx, chunkSQL, ref.NotificationID, ref.ChunkNo).Scan(&c.No, &c.StartSeq, &c.EndSeq); err != nil {
		return domain.Chunk{}, fmt.Errorf("chunk: %w", mapErr(err))
	}
	return c, nil
}

// Per-user data only, one query for the whole chunk. enabled is the effective
// preference, computed as in recipientStateSQL: one rule, one place.
// Indexes: users_seq_key for the range; devices_active_by_user;
// category_defaults_pkey; user_preferences_pkey; suppressions_pkey.
const chunkRecipientsSQL = `
SELECT u.id, coalesce(u.email, ''), coalesce(u.phone_e164, ''),
       (SELECT count(*) FROM devices d WHERE d.user_id = u.id AND d.disabled_at IS NULL),
       coalesce((SELECT jsonb_object_agg(cd.channel, coalesce(up.enabled, cd.enabled))
                 FROM category_defaults cd
                 LEFT JOIN user_preferences up
                        ON up.user_id = u.id AND up.category = cd.category AND up.channel = cd.channel
                 WHERE cd.category = $3), '{}'),
       EXISTS (SELECT 1 FROM suppressions s WHERE s.channel = 'email' AND s.address = u.email),
       EXISTS (SELECT 1 FROM suppressions s WHERE s.channel = 'sms' AND s.address = u.phone_e164)
  FROM users u
 WHERE u.seq BETWEEN $1 AND $2%s
 ORDER BY u.seq`

// ChunkRecipients returns the members of n's audience in chunk c, with what
// internal/prefs needs. The audience filter is re-applied inside the range,
// so filtered audiences need no per-chunk state.
func (s *Store) ChunkRecipients(ctx context.Context, n domain.Notification, c domain.Chunk) ([]domain.ChunkRecipient, error) {
	if n.Audience == nil {
		return nil, errors.New("chunk recipients: notification has no audience")
	}
	filter, args := audienceFilter(*n.Audience, 4)
	sql := fmt.Sprintf(chunkRecipientsSQL, filter) //nolint:gosec // a fixed fragment (audienceFilter); values are bind parameters
	rows, err := s.pool.Query(ctx, sql, append([]any{c.StartSeq, c.EndSeq, n.Category}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("chunk recipients: %w", mapErr(err))
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.ChunkRecipient, error) {
		var (
			cr                 domain.ChunkRecipient
			devices            int64
			emailSupp, smsSupp bool
		)
		err := r.Scan(&cr.UserID, &cr.State.Email, &cr.State.Phone, &devices, &cr.State.Enabled, &emailSupp, &smsSupp)
		cr.State.ActiveDevices = int(devices)
		cr.State.Suppressed = map[domain.Channel]bool{domain.ChannelEmail: emailSupp, domain.ChannelSMS: smsSupp}
		return cr, err
	})
	if err != nil {
		return nil, fmt.Errorf("chunk recipients: %w", mapErr(err))
	}
	return out, nil
}

// A7: FOR SHARE on the notification serialises this transaction with
// RequestCancel's UPDATE. Either the cancel commits first and this sees
// CANCELLING, or this commits first and the finaliser's CancelPendingBatch,
// which runs after the cancel, sees the new rows. No interleaving inserts rows
// that nothing will cancel.
const (
	lockBroadcastSQL = `SELECT status FROM notifications WHERE id = $1 AND type = 'broadcast' FOR SHARE`
	lockChunkSQL     = `
SELECT status, start_seq, end_seq FROM broadcast_chunks WHERE notification_id = $1 AND chunk_no = $2 FOR UPDATE`
	skipChunkSQL = `
UPDATE broadcast_chunks SET status = 'ENQUEUED', rows_created = coalesce(rows_created, 0), done_at = now()
 WHERE notification_id = $1 AND chunk_no = $2`
	commitChunkSQL = `
UPDATE broadcast_chunks SET status = 'COMMITTED', committed_at = now(), rows_created = $3
 WHERE notification_id = $1 AND chunk_no = $2`
)

// enqueued_at = now() at insert (A4): these rows are repaired per chunk (R7),
// so R1, which looks for enqueued_at IS NULL, must not pick them up as well.
// next_attempt_at is the database's now() (A11). ON CONFLICT makes a re-run of
// the same chunk insert nothing.
const insertChunkDeliveriesSQL = `
INSERT INTO deliveries
  (id, notification_id, user_id, channel, priority, status, skip_reason, address, max_attempts,
   next_attempt_at, enqueued_at)
SELECT r.*, now(), now()
  FROM unnest($1::uuid[], $2::uuid[], $3::text[], $4::text[], $5::text[], $6::text[],
              $7::text[], $8::text[], $9::int[]) AS r
ON CONFLICT (notification_id, user_id, channel) DO NOTHING
RETURNING ` + queuedCols

// The chunk's PENDING deliveries, found through its seq range.
// Indexes: users_seq_key; deliveries_notification_id_user_id_channel_key.
const chunkPendingSQL = `
SELECT d.id, d.channel, d.priority, d.status, d.next_attempt_at, d.next_attempt_at <= now()
  FROM users u
  JOIN deliveries d ON d.notification_id = $1 AND d.user_id = u.id
 WHERE u.seq BETWEEN $2 AND $3 AND d.status = 'PENDING'`

// CommitChunk inserts ds, the decided deliveries of chunk chunkNo, and marks
// the chunk COMMITTED, in one transaction. It is safe to call any number of
// times (the crash table in internal/fanout/chunker.go):
//
//   - broadcast CANCELLING or CANCELLED: the chunk becomes ENQUEUED with no
//     rows; Skipped.
//   - chunk ENQUEUED: Skipped.
//   - chunk COMMITTED (a re-run after a crash): nothing inserted; Pending is
//     the chunk's current PENDING rows, to enqueue again.
//   - chunk PENDING: the rows are inserted; Pending is the new PENDING ones.
//
// Errors: domain.ErrNotFound for an unknown broadcast or chunk.
func (s *Store) CommitChunk(ctx context.Context, id uuid.UUID, chunkNo int, ds []domain.Delivery) (domain.ChunkCommit, error) {
	var res domain.ChunkCommit
	err := s.WithTx(ctx, func(tx *Tx) error {
		var nStatus string
		if err := tx.tx.QueryRow(ctx, lockBroadcastSQL, id).Scan(&nStatus); err != nil {
			return fmt.Errorf("lock broadcast: %w", mapErr(err))
		}
		var (
			cStatus    string
			start, end int64
		)
		if err := tx.tx.QueryRow(ctx, lockChunkSQL, id, chunkNo).Scan(&cStatus, &start, &end); err != nil {
			return fmt.Errorf("lock chunk: %w", mapErr(err))
		}

		switch {
		case nStatus == string(domain.NotificationCancelling) || nStatus == string(domain.NotificationCancelled):
			res.Skipped = true
			if cStatus == "ENQUEUED" {
				return nil
			}
			_, err := tx.tx.Exec(ctx, skipChunkSQL, id, chunkNo)
			return mapErr(err)
		case cStatus == "ENQUEUED":
			res.Skipped = true
			return nil
		case cStatus == "COMMITTED":
			rows, err := tx.tx.Query(ctx, chunkPendingSQL, id, start, end)
			if err != nil {
				return mapErr(err)
			}
			res.Pending, err = scanQueued(rows)
			return err
		}

		created, err := tx.insertChunkDeliveries(ctx, ds)
		if err != nil {
			return err
		}
		res.Created = len(created)
		for _, r := range created {
			if r.Status == domain.StatusPending {
				res.Pending = append(res.Pending, r)
			}
		}
		_, err = tx.tx.Exec(ctx, commitChunkSQL, id, chunkNo, res.Created)
		return mapErr(err)
	})
	if err != nil {
		return domain.ChunkCommit{}, fmt.Errorf("commit chunk %d: %w", chunkNo, err)
	}
	return res, nil
}

func (t *Tx) insertChunkDeliveries(ctx context.Context, ds []domain.Delivery) ([]domain.QueuedRef, error) {
	if len(ds) == 0 {
		return nil, nil
	}
	n := len(ds)
	ids, notifs := make([]uuid.UUID, n), make([]uuid.UUID, n)
	users, chans, prios, statuses := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	reasons, addrs := make([]*string, n), make([]*string, n)
	maxAttempts := make([]int, n)
	for i, d := range ds {
		ids[i], notifs[i], users[i] = d.ID, d.NotificationID, d.UserID
		chans[i], prios[i], statuses[i] = string(d.Channel), string(d.Priority), string(d.Status)
		reasons[i], addrs[i] = nullIfEmpty(string(d.SkipReason)), nullIfEmpty(d.Address)
		maxAttempts[i] = d.MaxAttempts
	}
	rows, err := t.tx.Query(ctx, insertChunkDeliveriesSQL,
		ids, notifs, users, chans, prios, statuses, reasons, addrs, maxAttempts)
	if err != nil {
		return nil, fmt.Errorf("insert chunk deliveries: %w", mapErr(err))
	}
	out, err := scanQueued(rows)
	if err != nil {
		return nil, fmt.Errorf("insert chunk deliveries: %w", mapErr(err))
	}
	return out, nil
}

const (
	finishChunkSQL = `
UPDATE broadcast_chunks SET status = 'ENQUEUED', done_at = now()
 WHERE notification_id = $1 AND chunk_no = $2 AND status = 'COMMITTED'`
	// Index: broadcast_chunks_pkey (prefix notification_id).
	dispatchIfDoneSQL = `
UPDATE notifications n SET status = 'DISPATCHED'
 WHERE n.id = $1 AND n.status = 'FANNING_OUT'
   AND NOT EXISTS (SELECT 1 FROM broadcast_chunks c WHERE c.notification_id = n.id AND c.status <> 'ENQUEUED')`
)

// FinishChunk marks a COMMITTED chunk ENQUEUED (its deliveries are in the
// streams) and, if it was the last, moves the broadcast FANNING_OUT →
// DISPATCHED. dispatched reports that move.
//
// Two workers finishing the last two chunks at once can each see the other's
// chunk still COMMITTED, and neither moves the broadcast. Locking the
// notification row would close that, at the price of serialising every finish
// with every in-flight CommitChunk; instead the finaliser's fallback makes the
// move on its next pass.
func (s *Store) FinishChunk(ctx context.Context, id uuid.UUID, chunkNo int) (dispatched bool, err error) {
	err = s.WithTx(ctx, func(tx *Tx) error {
		if _, err := tx.tx.Exec(ctx, finishChunkSQL, id, chunkNo); err != nil {
			return mapErr(err)
		}
		tag, err := tx.tx.Exec(ctx, dispatchIfDoneSQL, id)
		dispatched = err == nil && tag.RowsAffected() == 1
		return mapErr(err)
	})
	if err != nil {
		return false, fmt.Errorf("finish chunk %d: %w", chunkNo, err)
	}
	return dispatched, nil
}

// --- progress and cancel ---

// Index: broadcast_chunks_pkey; deliveries_progress (index-only once vacuumed).
const progressSQL = `
SELECT n.status, n.created_at,
       (SELECT count(*) FROM broadcast_chunks c WHERE c.notification_id = n.id),
       (SELECT count(*) FROM broadcast_chunks c WHERE c.notification_id = n.id AND c.status = 'ENQUEUED'),
       coalesce((SELECT jsonb_object_agg(s.status, s.cnt)
                   FROM (SELECT d.status, count(*) AS cnt FROM deliveries d
                          WHERE d.notification_id = n.id GROUP BY d.status) s), '{}')
  FROM notifications n
 WHERE n.id = $1 AND n.type = 'broadcast' AND ($2::uuid IS NULL OR n.client_id = $2)`

// Progress returns the broadcast's status, chunk counts and deliveries by
// status. clientID nil is an admin. Errors: domain.ErrNotFound (A13).
func (s *Store) Progress(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.BroadcastProgress, error) {
	var (
		p        domain.BroadcastProgress
		status   string
		byStatus map[string]int64
	)
	err := s.pool.QueryRow(ctx, progressSQL, id, clientID).Scan(
		&status, &p.CreatedAt, &p.ChunksTotal, &p.ChunksDone, &byStatus)
	if err != nil {
		return domain.BroadcastProgress{}, fmt.Errorf("progress: %w", mapErr(err))
	}
	p.Status = domain.NotificationStatus(status)
	p.ByStatus = make(map[domain.Status]int64, len(byStatus))
	for k, v := range byStatus {
		p.ByStatus[domain.Status(k)] = v
	}
	return p, nil
}

// The UPDATE waits on a planner holding the row (WithPlan), then re-checks the
// status it committed. Index: notifications_pkey.
const (
	requestCancelSQL = `
UPDATE notifications SET status = 'CANCELLING'
 WHERE id = $1 AND type = 'broadcast' AND status IN ('ACCEPTED','FANNING_OUT','DISPATCHED')`
	broadcastStatusSQL = `SELECT status FROM notifications WHERE id = $1 AND type = 'broadcast'`
)

// RequestCancel moves the broadcast to CANCELLING; the finaliser does the
// rest. Cancelling twice is fine (CANCELLING again). Errors:
// domain.ErrNotFound; domain.ErrConflict if it is COMPLETED or CANCELLED.
func (s *Store) RequestCancel(ctx context.Context, id uuid.UUID) (domain.NotificationStatus, error) {
	tag, err := s.pool.Exec(ctx, requestCancelSQL, id)
	if err != nil {
		return "", fmt.Errorf("request cancel: %w", mapErr(err))
	}
	if tag.RowsAffected() == 1 {
		return domain.NotificationCancelling, nil
	}
	var status string
	if err := s.pool.QueryRow(ctx, broadcastStatusSQL, id).Scan(&status); err != nil {
		return "", fmt.Errorf("request cancel: %w", mapErr(err))
	}
	if domain.NotificationStatus(status) == domain.NotificationCancelling {
		return domain.NotificationCancelling, nil
	}
	return domain.NotificationStatus(status), fmt.Errorf("request cancel: broadcast is %s: %w", status, domain.ErrConflict)
}

// --- finaliser ---

// Index: notifications_broadcast_open.
const cancellingSQL = `
SELECT id FROM notifications
 WHERE type = 'broadcast' AND status = 'CANCELLING'
 ORDER BY created_at
 LIMIT $1`

// Cancelling returns up to limit broadcasts waiting to be cancelled, oldest first.
func (s *Store) Cancelling(ctx context.Context, limit int) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, cancellingSQL, limit)
	if err != nil {
		return nil, fmt.Errorf("cancelling: %w", mapErr(err))
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("cancelling: %w", mapErr(err))
	}
	return ids, nil
}

// SENDING rows are left to finish (PLAN §9). SKIP LOCKED: a row a worker is
// claiming right now is skipped, and MarkCancelled waits for it. Index:
// deliveries_progress.
const cancelPendingBatchSQL = `
WITH c AS (
  UPDATE deliveries d SET status = 'CANCELLED', updated_at = now()
   WHERE d.id IN (SELECT id FROM deliveries
                   WHERE notification_id = $1 AND status IN ('SCHEDULED','PENDING','RETRY')
                   LIMIT $2
                   FOR UPDATE SKIP LOCKED)
  RETURNING d.id
), ev AS (
  INSERT INTO delivery_events (delivery_id, type, meta)
  SELECT id, 'cancelled', '{"reason":"broadcast_cancelled"}'::jsonb FROM c
)
SELECT count(*) FROM c`

// CancelPendingBatch cancels up to limit of the broadcast's unsent
// deliveries, each with a cancelled event, and returns how many.
func (s *Store) CancelPendingBatch(ctx context.Context, id uuid.UUID, limit int) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, cancelPendingBatchSQL, id, limit).Scan(&n); err != nil {
		return 0, fmt.Errorf("cancel pending batch: %w", mapErr(err))
	}
	return n, nil
}

// Only once nothing is active: a SENDING row whose attempt fails becomes
// RETRY, and the next pass must still cancel it. Open chunks are closed so
// the sweeper stops repairing them.
const markCancelledSQL = `
WITH done AS (
  UPDATE notifications n SET status = 'CANCELLED'
   WHERE n.id = $1 AND n.status = 'CANCELLING'
     AND NOT EXISTS (SELECT 1 FROM deliveries d
                      WHERE d.notification_id = n.id AND d.status IN ('SCHEDULED','PENDING','SENDING','RETRY'))
  RETURNING n.id
), closed AS (
  UPDATE broadcast_chunks SET status = 'ENQUEUED', rows_created = coalesce(rows_created, 0), done_at = now()
   WHERE notification_id IN (SELECT id FROM done) AND status <> 'ENQUEUED'
)
SELECT count(*) FROM done`

// MarkCancelled moves the broadcast CANCELLING → CANCELLED if none of its
// deliveries is still active, and reports whether it did.
func (s *Store) MarkCancelled(ctx context.Context, id uuid.UUID) (bool, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, markCancelledSQL, id).Scan(&n); err != nil {
		return false, fmt.Errorf("mark cancelled: %w", mapErr(err))
	}
	return n == 1, nil
}

const (
	// Index: notifications_broadcast_open; broadcast_chunks_pkey.
	dispatchDoneSQL = `
UPDATE notifications n SET status = 'DISPATCHED'
 WHERE n.type = 'broadcast' AND n.status = 'FANNING_OUT'
   AND NOT EXISTS (SELECT 1 FROM broadcast_chunks c WHERE c.notification_id = n.id AND c.status <> 'ENQUEUED')`
	// Index: notifications_broadcast_open; deliveries_progress.
	completeSQL = `
UPDATE notifications n SET status = 'COMPLETED'
 WHERE n.type = 'broadcast' AND n.status = 'DISPATCHED'
   AND NOT EXISTS (SELECT 1 FROM deliveries d
                    WHERE d.notification_id = n.id AND d.status IN ('SCHEDULED','PENDING','SENDING','RETRY'))`
)

// Finalise makes the slow transitions: FANNING_OUT broadcasts with every chunk
// ENQUEUED → DISPATCHED (the fallback for FinishChunk's race), then
// DISPATCHED ones with no active delivery → COMPLETED.
func (s *Store) Finalise(ctx context.Context) (domain.Finalised, error) {
	var f domain.Finalised
	tag, err := s.pool.Exec(ctx, dispatchDoneSQL)
	if err != nil {
		return f, fmt.Errorf("finalise dispatched: %w", mapErr(err))
	}
	f.Dispatched = tag.RowsAffected()
	if tag, err = s.pool.Exec(ctx, completeSQL); err != nil {
		return f, fmt.Errorf("finalise completed: %w", mapErr(err))
	}
	f.Completed = tag.RowsAffected()
	return f, nil
}

// --- sweeper rules R6, R7 and the R4 rebuild (A4) ---

func scanChunkRefs(rows pgx.Rows) ([]domain.ChunkRef, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.ChunkRef, error) {
		var c domain.ChunkRef
		err := r.Scan(&c.NotificationID, &c.ChunkNo)
		return c, err
	})
}

func (s *Store) chunkRefs(ctx context.Context, rule, sql string, args ...any) ([]domain.ChunkRef, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rule, mapErr(err))
	}
	out, err := scanChunkRefs(rows)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rule, mapErr(err))
	}
	return out, nil
}

// R6. Index: broadcast_chunks_open.
const unenqueuedChunksSQL = `
SELECT notification_id, chunk_no FROM broadcast_chunks
 WHERE status = 'PENDING'
   AND ((enqueued_at IS NULL AND created_at < now() - $1::float8 * interval '1 second')
        OR enqueued_at < now() - $2::float8 * interval '1 second')
 ORDER BY created_at, notification_id, chunk_no
 LIMIT $3`

// UnenqueuedChunks (R6) returns PENDING chunks whose q:fanout entry was never
// written (the planner crashed after commit) or was written longer than
// requeueAfter ago (the entry was probably lost). The caller writes them and
// calls MarkChunksFanoutEnqueued, as the planner does.
func (s *Store) UnenqueuedChunks(ctx context.Context, grace, requeueAfter time.Duration, limit int) ([]domain.ChunkRef, error) {
	return s.chunkRefs(ctx, "unenqueued chunks", unenqueuedChunksSQL, grace.Seconds(), requeueAfter.Seconds(), limit)
}

// R7. committed_at is bumped as the chunks are taken, so a repair that fails
// is retried after grace, not on every pass. Index: broadcast_chunks_open.
const committedChunksSQL = `
UPDATE broadcast_chunks c SET committed_at = now()
  FROM (SELECT notification_id, chunk_no FROM broadcast_chunks
         WHERE status = 'COMMITTED' AND committed_at < now() - $1::float8 * interval '1 second'
         ORDER BY created_at
         LIMIT $2
         FOR UPDATE SKIP LOCKED) due
 WHERE c.notification_id = due.notification_id AND c.chunk_no = due.chunk_no
RETURNING c.notification_id, c.chunk_no`

// CommittedChunks (R7) returns chunks that committed their rows more than
// grace ago but were never finished: the worker died between CommitChunk and
// FinishChunk. The caller enqueues ChunkPending and calls FinishChunk.
func (s *Store) CommittedChunks(ctx context.Context, grace time.Duration, limit int) ([]domain.ChunkRef, error) {
	return s.chunkRefs(ctx, "committed chunks", committedChunksSQL, grace.Seconds(), limit)
}

// Index: broadcast_chunks_pkey, then as chunkPendingSQL.
const chunkPendingByRefSQL = `
SELECT d.id, d.channel, d.priority, d.status, d.next_attempt_at, d.next_attempt_at <= now()
  FROM broadcast_chunks c
  JOIN users u ON u.seq BETWEEN c.start_seq AND c.end_seq
  JOIN deliveries d ON d.notification_id = c.notification_id AND d.user_id = u.id
 WHERE c.notification_id = $1 AND c.chunk_no = $2 AND d.status = 'PENDING'`

// ChunkPending returns the chunk's PENDING deliveries. A user deleted since
// the chunk committed drops out of the seq join; their rows are left to R5.
func (s *Store) ChunkPending(ctx context.Context, ref domain.ChunkRef) ([]domain.QueuedRef, error) {
	return s.queued(ctx, "chunk pending", chunkPendingByRefSQL, ref.NotificationID, ref.ChunkNo)
}

// R4. Keyset over the primary key.
const pendingChunksSQL = `
SELECT notification_id, chunk_no FROM broadcast_chunks
 WHERE status = 'PENDING'
   AND ($1::uuid IS NULL OR (notification_id, chunk_no) > ($1::uuid, $2::int))
 ORDER BY notification_id, chunk_no
 LIMIT $3`

// PendingChunks (R4, the rebuild) returns the next page of PENDING chunks
// after the given one (nil: from the start), so their q:fanout entries can be
// written again after a wipe. COMMITTED chunks need nothing here: their
// deliveries are rebuilt by ActivePage, and R7 finishes them.
func (s *Store) PendingChunks(ctx context.Context, after *domain.ChunkRef, limit int) ([]domain.ChunkRef, error) {
	var (
		id any
		no int
	)
	if after != nil {
		id, no = after.NotificationID, after.ChunkNo
	}
	return s.chunkRefs(ctx, "pending chunks", pendingChunksSQL, id, no, limit)
}
