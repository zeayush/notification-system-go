// Package client is the Go SDK for notification-system-go: one API for push,
// email and SMS, with idempotent sends, priorities, scheduled sends,
// broadcasts and a delivery timeline per notification.
//
// The service accepts a send in one Postgres transaction and answers 202
// before anything is delivered; workers deliver it at least once, fail over
// between SMS providers, and record every step in the timeline.
//
//	c, err := client.New("https://notify.example.com", os.Getenv("NOTIFY_API_KEY"))
//	if err != nil {
//		return err
//	}
//	res, err := c.Send(ctx, client.Notification{
//		IdempotencyKey: "booking-R-8F3K2Q-confirmed", // stable per business event
//		Kind:           "booking_confirmed",
//		Channels:       []string{client.ChannelEmail, client.ChannelSMS},
//		To:             client.Recipient{UserID: "guest_42"},
//		Data:           map[string]any{"reservation_id": "R-8F3K2Q", "check_in": "2027-01-24"},
//	})
//	if err != nil {
//		return err
//	}
//	log.Printf("notification %s: %d deliveries", res.ID, len(res.Deliveries))
//
// # Errors
//
// A non-2xx answer is an *APIError with the status, the API's error code and
// its request ID. errors.Is(err, ErrPermanent) reports whether retrying can
// help: every 4xx except 429 is permanent, including 409
// idempotency_window_expired (the key is older than the service keeps
// responses: use a new key only if you are sure the first send never
// happened). 429, 5xx and transport errors are worth retrying; a 429 or 503
// may carry APIError.RetryAfter.
//
// # Idempotency
//
// Retry a send with the SAME idempotency key and the same body. Within the
// idempotency window the service returns the original response (200,
// SendResponse.Replayed) and sends nothing twice; the same key with a
// different body is 422 idempotency_key_reused.
//
// The client does not retry by itself. A caller with an outbox already
// retries, and two retry layers multiply into retry storms. The recommended
// pattern: keep the send in your outbox; on a retryable error leave it there
// and retry later with the same key (honouring RetryAfter); on ErrPermanent
// mark it failed and alert.
package client
