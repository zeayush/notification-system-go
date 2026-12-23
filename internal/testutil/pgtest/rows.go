package pgtest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Row builders insert exactly the rows a test needs, with raw SQL. They never
// call store methods: a store bug must not be able to hide itself by building
// its own fixtures. Zero fields get sensible defaults; missing parents (client,
// template, notification) are created.

// UserRow is a users row. Zero ID gets a random one.
type UserRow struct {
	ID, Name, Email, Phone string
}

// InsertUser inserts u and returns its ID.
func InsertUser(t testing.TB, db *pgxpool.Pool, u UserRow) string {
	t.Helper()
	if u.ID == "" {
		u.ID = "u_" + randomHex(6)
	}
	mustExec(t, db, `
		INSERT INTO users (id, name, email, phone_e164)
		VALUES ($1, NULLIF($2, ''), NULLIF($3, ''), NULLIF($4, ''))`,
		u.ID, u.Name, u.Email, u.Phone)
	return u.ID
}

// ClientRow is an api_clients row. Zero Name gets a random one; nil Scopes means {send}.
type ClientRow struct {
	Name    string
	Scopes  []string
	KeyHash [32]byte
}

// InsertClient inserts c and returns its ID.
func InsertClient(t testing.TB, db *pgxpool.Pool, c ClientRow) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	if c.Name == "" {
		c.Name = "client_" + randomHex(6)
	}
	if c.Scopes == nil {
		c.Scopes = []string{"send"}
	}
	if c.KeyHash == ([32]byte{}) {
		copy(c.KeyHash[:], id[:]) // unique per client
	}
	mustExec(t, db, `INSERT INTO api_clients (id, name, key_hash, scopes) VALUES ($1, $2, $3, $4)`,
		id, c.Name, c.KeyHash[:], c.Scopes)
	return id
}

// InsertTemplate inserts a template with the given key in category (default
// "transactional") and returns the key.
func InsertTemplate(t testing.TB, db *pgxpool.Pool, key, category string) string {
	t.Helper()
	if key == "" {
		key = "tmpl_" + randomHex(6)
	}
	if category == "" {
		category = "transactional"
	}
	mustExec(t, db, `
		INSERT INTO templates (key, category, default_channels, active_version)
		VALUES ($1, $2, '{email}', 1)`, key, category)
	return key
}

// NotificationRow is a notifications row.
type NotificationRow struct {
	ClientID    uuid.UUID // zero: a new client
	TemplateKey string    // empty: a new template
	Type        string    // default transactional
	Priority    string    // default high
	Status      string    // default ACCEPTED
	ExpiresAt   *time.Time
}

// InsertNotification inserts n and returns its ID.
func InsertNotification(t testing.TB, db *pgxpool.Pool, n NotificationRow) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	if n.ClientID == uuid.Nil {
		n.ClientID = InsertClient(t, db, ClientRow{})
	}
	if n.TemplateKey == "" {
		n.TemplateKey = InsertTemplate(t, db, "", "")
	}
	n.Type = orDefault(n.Type, "transactional")
	n.Priority = orDefault(n.Priority, "high")
	n.Status = orDefault(n.Status, "ACCEPTED")
	mustExec(t, db, `
		INSERT INTO notifications (id, client_id, type, idempotency_key, request_hash,
		                           template_key, template_version, category, priority, status, expires_at)
		VALUES ($1, $2, $3, $4, '\x00', $5, 1, 'transactional', $6, $7, $8)`,
		id, n.ClientID, n.Type, id.String(), n.TemplateKey, n.Priority, n.Status, n.ExpiresAt)
	return id
}

// DeliveryRow is a deliveries row.
type DeliveryRow struct {
	NotificationID uuid.UUID // zero: a new notification
	UserID         string    // default: a random ID (no users row needed: no FK)
	Channel        string    // default email
	Priority       string    // default high
	Status         string    // default PENDING
	Address        string    // empty: NULL
	Attempts       int
	MaxAttempts    int       // default 5
	NextAttemptAt  time.Time // zero: now()
}

// InsertDelivery inserts d and returns its ID.
func InsertDelivery(t testing.TB, db *pgxpool.Pool, d DeliveryRow) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	if d.NotificationID == uuid.Nil {
		d.NotificationID = InsertNotification(t, db, NotificationRow{})
	}
	d.UserID = orDefault(d.UserID, "u_"+randomHex(6))
	d.Channel = orDefault(d.Channel, "email")
	d.Priority = orDefault(d.Priority, "high")
	d.Status = orDefault(d.Status, "PENDING")
	if d.MaxAttempts == 0 {
		d.MaxAttempts = 5
	}
	var next *time.Time
	if !d.NextAttemptAt.IsZero() {
		next = &d.NextAttemptAt
	}
	mustExec(t, db, `
		INSERT INTO deliveries (id, notification_id, user_id, channel, priority, status, address,
		                        attempts, max_attempts, next_attempt_at)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9, coalesce($10, now()))`,
		id, d.NotificationID, d.UserID, d.Channel, d.Priority, d.Status, d.Address,
		d.Attempts, d.MaxAttempts, next)
	return id
}

// Status returns the status of a delivery.
func Status(t testing.TB, db *pgxpool.Pool, deliveryID uuid.UUID) string {
	t.Helper()
	var s string
	if err := db.QueryRow(context.Background(), `SELECT status FROM deliveries WHERE id = $1`, deliveryID).Scan(&s); err != nil {
		t.Fatalf("pgtest: delivery status: %v", err)
	}
	return s
}

func mustExec(t testing.TB, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("pgtest: %v\nSQL: %s", err, sql)
	}
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
