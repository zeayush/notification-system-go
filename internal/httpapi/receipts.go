package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/receipts"
	"github.com/zeayush/notification-system-go/internal/tracking"
)

// pushReceiptRequest is POST /v1/receipts/push's body. RT is the message's
// data.rt: a signed token naming the delivery, so it is the whole credential
// and nothing else identifies the delivery.
type pushReceiptRequest struct {
	RT    string `json:"rt"`
	Event string `json:"event"` // "delivered" or "opened"
}

// pushReceipt serves POST /v1/receipts/push, which the demo page and its
// service worker call when a notification is shown or tapped. Unauthenticated
// like the other tracking routes; same-origin, so it needs no CORS.
//
// 204 on success and for an unknown delivery (as elsewhere, the response
// doesn't say which IDs exist); 400 for a bad token or event; 503 if the
// record failed, so the caller may retry.
func (t *tracker) pushReceipt(w http.ResponseWriter, r *http.Request) {
	var req pushReceiptRequest
	if err := decodeStrict(r, &req); err != nil {
		t.errs.write(w, r, err)
		return
	}
	id, err := t.signer.Verify(tracking.PurposePushReceipt, req.RT)
	if err != nil {
		t.errs.write(w, r, &domain.ValidationError{Field: "rt", Msg: "invalid receipt token"})
		return
	}
	err = t.record(r, "push", func(ctx context.Context) error {
		return t.receipts.PushReceipt(ctx, id, req.Event, requestMeta(r))
	})
	var verr *domain.ValidationError
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &verr):
		t.errs.write(w, r, err)
	default:
		// 503, so the service worker may retry.
		t.errs.write(w, r, fmt.Errorf("%w: %w", domain.ErrUnavailable, err))
	}
}

// Webhooks configures the SMS delivery-report webhooks.
type Webhooks struct {
	Receipts ProviderReceipts
	// MSG91Secret is the path segment MSG91 is configured to call
	// (/webhooks/msg91/{secret}); "" disables the route.
	MSG91Secret string
	// TwilioAuthToken verifies X-Twilio-Signature; "" disables the route.
	TwilioAuthToken string
	// PublicURL is the origin Twilio called. Behind a proxy or tunnel the
	// request's own Host is the internal one, and the signature covers the
	// URL Twilio used.
	PublicURL string
}

type webhooks struct {
	cfg  Webhooks
	errs *errorWriter
	log  *slog.Logger
}

// msg91 serves POST /webhooks/msg91/{secret}. A wrong secret is a 404, so the
// route's existence isn't confirmed. Once authenticated the answer is 200
// even when reports match nothing (they are parked), so MSG91 doesn't retry
// for ever; only a store failure is a 503, which it should retry.
//
// The reports are the body as JSON, or a form field "data" holding it.
func (h *webhooks) msg91(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.PathValue("secret")), []byte(h.cfg.MSG91Secret)) != 1 {
		http.NotFound(w, r)
		return
	}
	body, err := msg91Body(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	rs, err := receipts.ParseMSG91(body)
	if err != nil {
		h.errs.write(w, r, &domain.ValidationError{Field: "body", Msg: err.Error()})
		return
	}
	if err := h.cfg.Receipts.ProviderReceipts(r.Context(), "msg91", rs); err != nil {
		h.errs.write(w, r, fmt.Errorf("%w: %w", domain.ErrUnavailable, err))
		return
	}
	w.WriteHeader(http.StatusOK)
}

func msg91Body(r *http.Request) ([]byte, error) {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "application/x-www-form-urlencoded" {
		if err := r.ParseForm(); err != nil {
			return nil, &domain.ValidationError{Field: "body", Msg: "unreadable form"}
		}
		return []byte(r.PostForm.Get("data")), nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, err
		}
		return nil, &domain.ValidationError{Field: "body", Msg: "unreadable body"}
	}
	return b, nil
}

// twilio serves POST /webhooks/twilio/status?d={delivery_id}, Twilio's status
// callback. The signature covers PUBLIC_URL + the request URI and every form
// parameter; a bad one is a 403. Twilio wants a 2xx with no body.
func (h *webhooks) twilio(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.errs.write(w, r, &domain.ValidationError{Field: "body", Msg: "unreadable form"})
		return
	}
	fullURL := strings.TrimRight(h.cfg.PublicURL, "/") + r.URL.RequestURI()
	if !receipts.VerifyTwilio(h.cfg.TwilioAuthToken, fullURL, r.PostForm, r.Header.Get("X-Twilio-Signature")) {
		h.log.WarnContext(r.Context(), "twilio callback with a bad signature",
			slog.String(logging.KeyRequestID, requestIDFrom(r.Context())))
		h.errs.write(w, r, domain.ErrForbidden)
		return
	}
	id, err := uuid.Parse(r.URL.Query().Get("d"))
	if err != nil {
		h.errs.write(w, r, &domain.ValidationError{Field: "d", Msg: "not a delivery ID"})
		return
	}
	if err := h.cfg.Receipts.TwilioStatus(r.Context(), id, r.PostForm.Get("MessageStatus"), r.PostForm.Get("ErrorCode")); err != nil {
		h.errs.write(w, r, fmt.Errorf("%w: %w", domain.ErrUnavailable, err))
		return
	}
	w.WriteHeader(http.StatusOK)
}
