package push

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/provider"
)

func fcmBody(status int, statusName, errorCode, msg string) string {
	details := ""
	if errorCode != "" {
		details = `,"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"` + errorCode + `"}]`
	}
	return `{"error":{"code":` + strconv.Itoa(status) + `,"status":"` + statusName + `","message":"` + msg + `"` + details + `}}`
}

// One recorded FCM response per row of the table in errors.go. Bodies follow
// the shapes in FCM's REST reference.
func TestClassify(t *testing.T) {
	t.Parallel()
	retryIn := http.Header{"Retry-After": {"30"}}
	cases := []struct {
		name        string
		status      int
		header      http.Header
		body        string
		kind        provider.Kind
		code        string
		after       time.Duration
		authExpired bool
	}{
		{
			"unregistered", 404, nil, fcmBody(404, "NOT_FOUND", "UNREGISTERED", "Requested entity was not found."),
			provider.KindInvalidAddress, "fcm_unregistered", 0, false,
		},
		{
			"sender mismatch", 403, nil, fcmBody(403, "PERMISSION_DENIED", "SENDER_ID_MISMATCH", "SenderId mismatch"),
			provider.KindInvalidAddress, "fcm_sender_id_mismatch", 0, false,
		},
		{
			"bad token", 400, nil, fcmBody(400, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "The registration token is not a valid FCM registration token"),
			provider.KindInvalidAddress, "fcm_invalid_token", 0, false,
		},
		{
			"bad token field", 400, nil, `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Invalid value","details":[` +
				`{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"},` +
				`{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.token"}]}]}}`,
			provider.KindInvalidAddress, "fcm_invalid_token", 0, false,
		},
		{
			"bad payload", 400, nil, fcmBody(400, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "Invalid value at 'message.data[0].value'"),
			provider.KindPermanent, "fcm_invalid_argument", 0, false,
		},
		{
			"apns misconfigured", 401, nil, fcmBody(401, "UNAUTHENTICATED", "THIRD_PARTY_AUTH_ERROR", "Auth error from APNS"),
			provider.KindPermanent, "fcm_third_party_auth_error", 0, false,
		},
		{
			"quota", 429, retryIn, fcmBody(429, "RESOURCE_EXHAUSTED", "QUOTA_EXCEEDED", "Quota exceeded"),
			provider.KindRetryable, "fcm_quota_exceeded", 30 * time.Second, false,
		},
		{
			"unavailable", 503, retryIn, fcmBody(503, "UNAVAILABLE", "UNAVAILABLE", "The service is currently unavailable."),
			provider.KindRetryable, "fcm_unavailable", 30 * time.Second, false,
		},
		{
			"internal", 500, nil, fcmBody(500, "INTERNAL", "INTERNAL", "Internal error"),
			provider.KindRetryable, "fcm_internal", 0, false,
		},
		{
			"token expired", 401, nil, `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"Request had invalid authentication credentials."}}`,
			provider.KindRetryable, "fcm_401", 0, true,
		},
		{
			"html from a proxy", 502, nil, `<html>Bad Gateway</html>`,
			provider.KindRetryable, "http_502", 0, false,
		},
		{
			"unknown 4xx", 404, nil, `{"error":{"code":404,"status":"NOT_FOUND","message":"Project not found"}}`,
			provider.KindPermanent, "http_404", 0, false,
		},
	}
	for _, c := range cases {
		authExpired, err := classify(c.status, c.header, []byte(c.body))
		var pe *provider.Error
		if !errors.As(err, &pe) {
			t.Fatalf("%s: %v is not a *provider.Error", c.name, err)
		}
		if pe.Kind != c.kind || pe.Code != c.code || pe.RetryAfter != c.after || authExpired != c.authExpired {
			t.Errorf("%s: %v %s after %v authExpired %v; want %v %s after %v authExpired %v",
				c.name, pe.Kind, pe.Code, pe.RetryAfter, authExpired, c.kind, c.code, c.after, c.authExpired)
		}
	}
}
