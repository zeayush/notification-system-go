// Package push sends push notifications through Firebase Cloud Messaging's
// HTTP v1 API (PLAN §11.1), and builds tracked push messages: a signed
// receipt token and a click-tracked link.
package push

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// fcmError is FCM v1's error body:
//
//	{"error":{"code":404,"status":"NOT_FOUND","message":"…","details":[
//	  {"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}
type fcmError struct {
	Error struct {
		Code    int    `json:"code"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Details []struct {
			ErrorCode       string `json:"errorCode"`
			FieldViolations []struct {
				Field string `json:"field"`
			} `json:"fieldViolations"`
		} `json:"details"`
	} `json:"error"`
}

// maxErrorMessage bounds FCM's message text kept in an error.
const maxErrorMessage = 200

// classify maps a non-2xx FCM response to a provider error, on the FCM error
// code first and the HTTP status second:
//
//	UNREGISTERED                   InvalidAddress  the app was uninstalled or the token expired
//	SENDER_ID_MISMATCH             InvalidAddress  the token belongs to another Firebase project
//	INVALID_ARGUMENT, on the token InvalidAddress  a malformed token
//	INVALID_ARGUMENT, otherwise    Permanent       our payload is wrong; retrying won't fix it
//	THIRD_PARTY_AUTH_ERROR         Permanent       APNs or web push credentials are misconfigured
//	QUOTA_EXCEEDED, UNAVAILABLE,   Retryable       honouring Retry-After
//	INTERNAL
//	401 without a code             Retryable       the access token expired mid-flight
//	anything else                  provider.FromHTTP (429/5xx retryable, other 4xx permanent)
//
// authExpired reports a 401: the caller drops its cached access token.
func classify(status int, h http.Header, body []byte) (authExpired bool, err error) {
	var fe fcmError
	_ = json.Unmarshal(body, &fe) // a non-JSON body falls through to the status
	msg := fe.Error.Message
	if len(msg) > maxErrorMessage {
		msg = msg[:maxErrorMessage]
	}
	var cause error
	if msg != "" {
		cause = errors.New(msg)
	}

	code, onToken := "", false
	for _, d := range fe.Error.Details {
		if code == "" && d.ErrorCode != "" {
			code = d.ErrorCode
		}
		for _, v := range d.FieldViolations {
			onToken = onToken || v.Field == "message.token"
		}
	}
	onToken = onToken || strings.Contains(strings.ToLower(msg), "registration token")

	switch code {
	case "UNREGISTERED":
		return false, provider.InvalidAddress("fcm_unregistered", cause)
	case "SENDER_ID_MISMATCH":
		return false, provider.InvalidAddress("fcm_sender_id_mismatch", cause)
	case "INVALID_ARGUMENT":
		if onToken {
			return false, provider.InvalidAddress("fcm_invalid_token", cause)
		}
		return false, provider.Permanent("fcm_invalid_argument", cause)
	case "THIRD_PARTY_AUTH_ERROR":
		return false, provider.Permanent("fcm_third_party_auth_error", cause)
	case "QUOTA_EXCEEDED":
		return false, provider.Retryable("fcm_quota_exceeded", provider.RetryAfter(h), cause)
	case "UNAVAILABLE":
		return false, provider.Retryable("fcm_unavailable", provider.RetryAfter(h), cause)
	case "INTERNAL":
		return false, provider.Retryable("fcm_internal", provider.RetryAfter(h), cause)
	}
	if status == http.StatusUnauthorized {
		return true, provider.Retryable("fcm_401", 0, cause)
	}
	return false, provider.FromHTTP(status, h, []byte(msg))
}
