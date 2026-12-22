package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
)

// The sink's FCM fake: FCM HTTP v1's send endpoint, for the push channel in
// smoke tests and benchmarks (FCM_ENDPOINT defaults to the sink).
//
//   - A request needs a Bearer token (any: the worker sends "sink" with no
//     credentials) and a message with a token and data.delivery_id.
//   - A device token starting with "dead" is UNREGISTERED (404) and one
//     starting with "mismatch" is SENDER_ID_MISMATCH (403): the replies the
//     push channel disables a device for.
//   - The "fcm" knob rejects messages: error_status picks the reply (default
//     503 UNAVAILABLE; 429 is QUOTA_EXCEEDED, with Retry-After).
//   - Accepted messages are recorded in the ledger as delivery_id:token (one
//     delivery to N devices is N sends), and GET /fcm/messages/{delivery_id}
//     returns them, so the smoke test can read data.rt and the tracked link.
const maxFCMBody = 64 << 10

// fcmCaptured is one accepted message, as FCM received it.
type fcmCaptured struct {
	Token   string          `json:"token"`
	Message json.RawMessage `json:"message"`
}

// fcmBox keeps the messages of the last keptMessages deliveries.
type fcmBox struct {
	mu    sync.Mutex
	byID  map[string][]fcmCaptured
	order []string
}

func newFCMBox() *fcmBox { return &fcmBox{byID: map[string][]fcmCaptured{}} }

func (b *fcmBox) add(id string, c fcmCaptured) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.byID[id]; !ok {
		b.order = append(b.order, id)
	}
	b.byID[id] = append(b.byID[id], c)
	if len(b.order) > keptMessages {
		delete(b.byID, b.order[0])
		b.order = b.order[1:]
	}
}

func (b *fcmBox) get(id string) []fcmCaptured {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]fcmCaptured(nil), b.byID[id]...)
}

func fcmRoutes(mux *http.ServeMux, l *ledger, k *knobs, box *fcmBox) {
	mux.HandleFunc("POST /v1/projects/{project}/messages:send", func(w http.ResponseWriter, r *http.Request) {
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); !ok || bearer == "" {
			fcmFail(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "missing access token")
			return
		}
		var req struct {
			Message json.RawMessage `json:"message"`
		}
		var msg struct {
			Token string            `json:"token"`
			Data  map[string]string `json:"data"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFCMBody)).Decode(&req); err != nil ||
			json.Unmarshal(req.Message, &msg) != nil || msg.Token == "" || msg.Data["delivery_id"] == "" {
			fcmFail(w, http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "message.token and data.delivery_id are required")
			return
		}
		switch {
		case strings.HasPrefix(msg.Token, "dead"):
			fcmFail(w, http.StatusNotFound, "NOT_FOUND", "UNREGISTERED", "Requested entity was not found.")
			return
		case strings.HasPrefix(msg.Token, "mismatch"):
			fcmFail(w, http.StatusForbidden, "PERMISSION_DENIED", "SENDER_ID_MISMATCH", "SenderId mismatch")
			return
		}
		if status := k.apply(r.Context(), "fcm"); status != 0 {
			fcmKnobFail(w, status)
			return
		}
		id := msg.Data["delivery_id"]
		l.record(id + ":" + msg.Token)
		box.add(id, fcmCaptured{Token: msg.Token, Message: req.Message})
		writeJSON(w, http.StatusOK, map[string]string{
			"name": "projects/" + r.PathValue("project") + "/messages/sink-" + uuid.NewString(),
		})
	})
	mux.HandleFunc("GET /fcm/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		msgs := box.get(r.PathValue("id"))
		if len(msgs) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no messages for this delivery"})
			return
		}
		writeJSON(w, http.StatusOK, msgs)
	})
}

// fcmKnobFail answers a knob rejection as FCM would for that status.
func fcmKnobFail(w http.ResponseWriter, status int) {
	switch status {
	case http.StatusTooManyRequests:
		w.Header().Set("Retry-After", "1")
		fcmFail(w, status, "RESOURCE_EXHAUSTED", "QUOTA_EXCEEDED", "injected failure")
	case http.StatusInternalServerError:
		fcmFail(w, status, "INTERNAL", "INTERNAL", "injected failure")
	case http.StatusServiceUnavailable:
		fcmFail(w, status, "UNAVAILABLE", "UNAVAILABLE", "injected failure")
	default:
		fcmFail(w, status, http.StatusText(status), "", "injected failure")
	}
}

// fcmFail writes FCM v1's error body; errorCode "" leaves out the details.
func fcmFail(w http.ResponseWriter, status int, grpcStatus, errorCode, msg string) {
	type detail struct {
		Type      string `json:"@type"`
		ErrorCode string `json:"errorCode"`
	}
	body := struct {
		Code    int      `json:"code"`
		Message string   `json:"message"`
		Status  string   `json:"status"`
		Details []detail `json:"details,omitempty"`
	}{Code: status, Message: msg, Status: grpcStatus}
	if errorCode != "" {
		body.Details = []detail{{Type: "type.googleapis.com/google.firebase.fcm.v1.FcmError", ErrorCode: errorCode}}
	}
	writeJSON(w, status, map[string]any{"error": body})
}
