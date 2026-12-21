package domain

// Status is the state of one delivery (PLAN §4, amended by A2, A18, A22).
type Status string

// Delivery statuses.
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

// Statuses returns every delivery status, in rank order. Fresh slice per call.
func Statuses() []Status {
	return []Status{
		StatusScheduled, StatusPending, StatusRetry, StatusSending, StatusSent,
		StatusDelivered, StatusOpened, StatusClicked,
		StatusFailed, StatusSkipped, StatusExpired, StatusCancelled,
	}
}

// rankFinal is the rank of every status a receipt can never move a row out of.
const rankFinal = 100

// Rank orders statuses for receipt updates: a receipt may only move a row to a
// higher rank. It must equal the SQL function delivery_rank(); TestRankMatchesSQL
// in internal/store/postgres checks that for every status.
//
// RETRY ranks with PENDING: receipts never move a row into or out of RETRY. Only
// workers do, with explicit WHERE status = … predicates.
func (s Status) Rank() int {
	switch s {
	case StatusScheduled:
		return 0
	case StatusPending, StatusRetry:
		return 1
	case StatusSending:
		return 2
	case StatusSent:
		return 3
	case StatusDelivered:
		return 4
	case StatusOpened:
		return 5
	case StatusClicked:
		return 6
	case StatusFailed, StatusSkipped, StatusExpired, StatusCancelled:
		return rankFinal
	}
	return rankFinal
}

// Active reports whether the system still owes work on the delivery (A18).
func (s Status) Active() bool {
	switch s {
	case StatusScheduled, StatusPending, StatusSending, StatusRetry:
		return true
	case StatusSent, StatusDelivered, StatusOpened, StatusClicked,
		StatusFailed, StatusSkipped, StatusExpired, StatusCancelled:
		return false
	}
	return false
}

// Settled reports whether the system owes no more work on the delivery. Receipts
// may still advance a settled row (SENT → DELIVERED → OPENED → CLICKED).
func (s Status) Settled() bool { return !s.Active() }

// Receipt reports whether a delivery receipt or tracking event can set s.
func (s Status) Receipt() bool {
	switch s {
	case StatusDelivered, StatusOpened, StatusClicked, StatusFailed:
		return true
	case StatusScheduled, StatusPending, StatusSending, StatusRetry, StatusSent,
		StatusSkipped, StatusExpired, StatusCancelled:
		return false
	}
	return false
}

// NotificationStatus is the state of a notification (PLAN §4, amended by A19:
// there is no PLANNING state, because planning is one transaction).
type NotificationStatus string

// Notification statuses.
const (
	NotificationAccepted   NotificationStatus = "ACCEPTED"
	NotificationFanningOut NotificationStatus = "FANNING_OUT"
	NotificationDispatched NotificationStatus = "DISPATCHED"
	NotificationCompleted  NotificationStatus = "COMPLETED"
	NotificationCancelling NotificationStatus = "CANCELLING"
	NotificationCancelled  NotificationStatus = "CANCELLED"
)
