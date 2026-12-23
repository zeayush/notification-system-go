package httpapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// The SDK keeps its own copy of the request DTOs (PLAN §24.1 rule 6). Its
// test writes the body of a send with every field set to this golden file;
// this test decodes the same bytes the way the handler does, strictly. A
// field renamed or added on either side fails one of the two tests.
const sdkGolden = "../../pkg/client/testdata/send_request.golden.json"

func TestSDKSendRequestContract(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(sdkGolden)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/notifications", bytes.NewReader(raw))
	var req sendRequest
	if err := decodeStrict(r, &req); err != nil {
		t.Fatalf("the SDK's request doesn't decode strictly: %v", err)
	}
	cmd, err := req.toCommand("")
	if err != nil {
		t.Fatal(err)
	}

	if cmd.IdempotencyKey != "booking-R-8F3K2Q-confirmed" || cmd.TemplateKey != "booking_confirmed" {
		t.Errorf("key/kind = %q/%q", cmd.IdempotencyKey, cmd.TemplateKey)
	}
	if len(cmd.Channels) != 2 || cmd.Channels[0] != domain.ChannelEmail || cmd.Channels[1] != domain.ChannelSMS {
		t.Errorf("channels = %v", cmd.Channels)
	}
	if cmd.To.UserID != "guest_42" || cmd.To.Name != "Asha" || cmd.To.Email != "asha@example.com" ||
		cmd.To.Phone != "+919812345678" || cmd.To.Locale != "en" {
		t.Errorf("to = %+v", cmd.To)
	}
	if cmd.Priority != domain.PriorityHigh {
		t.Errorf("priority = %q", cmd.Priority)
	}
	wantSend := time.Date(2027, 1, 23, 9, 0, 0, 0, time.UTC)
	if cmd.SendAt == nil || !cmd.SendAt.Equal(wantSend) || cmd.ExpiresAt == nil || !cmd.ExpiresAt.Equal(wantSend.Add(time.Hour)) {
		t.Errorf("send_at/expires_at = %v/%v", cmd.SendAt, cmd.ExpiresAt)
	}
	for _, k := range []string{"reservation_id", "check_in", "amount_paise"} {
		if _, ok := cmd.Data[k]; !ok {
			t.Errorf("data lost %q: %v", k, cmd.Data)
		}
	}
}
