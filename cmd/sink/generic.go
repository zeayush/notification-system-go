package main

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
)

// maxGenericBody bounds one message. Rendered emails are the largest.
const maxGenericBody = 1 << 20

// genericRoutes serves POST /generic/{channel}, the endpoint of the sink
// sender (internal/channel/sinksender). The body is a provider.Message; only
// its delivery ID matters here. Knobs: "generic-{channel}", else "generic".
func genericRoutes(mux *http.ServeMux, l *ledger, k *knobs) {
	mux.HandleFunc("POST /generic/{channel}", func(w http.ResponseWriter, r *http.Request) {
		var m struct{ DeliveryID string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGenericBody)).Decode(&m); err != nil || m.DeliveryID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be a message with a DeliveryID"})
			return
		}
		channel := r.PathValue("channel")
		if status := k.apply(r.Context(), "generic-"+channel, "generic"); status != 0 {
			writeJSON(w, status, map[string]string{"error": "injected failure"})
			return
		}
		l.record(m.DeliveryID)
		writeJSON(w, http.StatusOK, map[string]string{"id": "sink-" + uuid.NewString()})
	})
}
