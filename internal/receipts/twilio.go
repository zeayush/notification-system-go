package receipts

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // Twilio's signature scheme is HMAC-SHA1; not our choice
	"encoding/base64"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// ProviderTwilio is Twilio's provider name (sms.TwilioName).
const ProviderTwilio = "twilio"

// TwilioSignature is the X-Twilio-Signature of a request to fullURL with form:
// base64(HMAC-SHA1(authToken, fullURL + each POST parameter's name and value,
// sorted by name)). The sink signs its fake callbacks with it.
func TwilioSignature(authToken, fullURL string, form url.Values) string {
	var b strings.Builder
	b.WriteString(fullURL)
	for _, k := range slices.Sorted(maps.Keys(form)) {
		vs := slices.Clone(form[k])
		slices.Sort(vs)
		for _, v := range vs {
			b.WriteString(k)
			b.WriteString(v)
		}
	}
	mac := hmac.New(sha1.New, []byte(authToken))
	mac.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyTwilio checks a status callback's X-Twilio-Signature. fullURL must be
// exactly the URL Twilio called, query string included: behind a proxy or
// tunnel, rebuild it from PUBLIC_URL.
func VerifyTwilio(authToken, fullURL string, form url.Values, signature string) bool {
	want := TwilioSignature(authToken, fullURL, form)
	return hmac.Equal([]byte(want), []byte(signature))
}

// TwilioStatus applies a Twilio status callback for delivery id (from the
// callback URL's d parameter, so no message-ID race): delivered → DELIVERED;
// undelivered or failed → FAILED, with Twilio's error code; queued, sending
// and sent move nothing.
func (s *Service) TwilioStatus(ctx context.Context, id uuid.UUID, status, errorCode string) error {
	var (
		to domain.Status
		ev domain.EventType
	)
	switch status {
	case "delivered":
		to, ev = domain.StatusDelivered, domain.EventDelivered
	case "undelivered", "failed":
		to, ev = domain.StatusFailed, domain.EventFailed
	default:
		s.m.observe("dlr_intermediate", "ignored")
		return nil
	}
	meta := map[string]any{"status": status}
	if errorCode != "" {
		meta["error_code"] = errorCode
	}
	return s.advance(ctx, id, to, domain.Event{Type: ev, Provider: ProviderTwilio, Meta: meta, At: s.clock.Now()})
}
