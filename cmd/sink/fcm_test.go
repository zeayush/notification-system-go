package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/channel/push"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// newFCMSink serves the FCM fake and returns the real push sender pointed at
// it: a contract test, so the fake's replies stay ones the sender
// understands.
func newFCMSink(t *testing.T) (*push.FCM, *ledger, *knobs, *fcmBox, string) {
	t.Helper()
	l, k, box := newLedger(), newKnobs(), newFCMBox()
	mux := http.NewServeMux()
	fcmRoutes(mux, l, k, box)
	k.routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f, err := push.NewFCM(t.Context(), push.Config{Endpoint: srv.URL, ProjectID: "smoke", Concurrency: 2}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return f, l, k, box, srv.URL
}

func doHTTP(t *testing.T, method, url, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func pushTo(id string, tokens ...string) provider.Message {
	devs := make([]domain.Device, len(tokens))
	for i, tok := range tokens {
		devs[i] = domain.Device{Platform: domain.PlatformWeb, Token: tok}
	}
	return provider.Message{
		DeliveryID: id, Channel: domain.ChannelPush, Priority: domain.PriorityHigh,
		Push: &provider.PushContent{
			Devices: devs, Title: "Hold", Body: "Pay now",
			Data: map[string]string{"delivery_id": id, "rt": "tok"},
		},
	}
}

func TestFCMSink_AcceptsAndKeeps(t *testing.T) {
	t.Parallel()
	f, l, _, box, base := newFCMSink(t)
	id := uuid.NewString()
	res, err := f.Send(t.Context(), pushTo(id, "ok-1", "dead-1"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.ProviderMsgID, "projects/smoke/messages/sink-") {
		t.Errorf("message ID %q", res.ProviderMsgID)
	}
	byToken := map[string]error{}
	for _, d := range res.Devices {
		byToken[d.Token] = d.Err
	}
	if byToken["ok-1"] != nil {
		t.Errorf("ok-1: %v", byToken["ok-1"])
	}
	if k, _ := provider.Classify(byToken["dead-1"]); k != provider.KindInvalidAddress {
		t.Errorf("dead-1: %v (%s)", byToken["dead-1"], k)
	}
	if s := l.summary(); s.Received != 1 {
		t.Errorf("ledger %+v; only the accepted device counts", s)
	}

	resp := doHTTP(t, http.MethodGet, base+"/fcm/messages/"+id, "")
	defer resp.Body.Close()
	var got []struct {
		Token   string `json:"token"`
		Message struct {
			Data map[string]string `json:"data"`
		} `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Token != "ok-1" || got[0].Message.Data["rt"] != "tok" || got[0].Message.Data["title"] != "Hold" {
		t.Errorf("kept %+v", got)
	}
	if len(box.get("nope")) != 0 {
		t.Error("unknown delivery has messages")
	}
}

func TestFCMSink_ReplyKinds(t *testing.T) {
	t.Parallel()
	f, _, _, _, _ := newFCMSink(t)
	for token, want := range map[string]provider.Kind{
		"dead-x":     provider.KindInvalidAddress,
		"mismatch-x": provider.KindInvalidAddress,
	} {
		_, err := f.Send(t.Context(), pushTo(uuid.NewString(), token))
		if k, _ := provider.Classify(err); err == nil || k != want {
			t.Errorf("%s: %v (%s); want %s", token, err, k, want)
		}
	}
}

func TestFCMSink_KnobFailures(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]provider.Kind{
		503: provider.KindRetryable,
		429: provider.KindRetryable,
		500: provider.KindRetryable,
		400: provider.KindPermanent,
	} {
		f, l, k, _, _ := newFCMSink(t)
		k.set("fcm", knob{ErrorRate: 1, ErrorStatus: status})
		_, err := f.Send(t.Context(), pushTo(uuid.NewString(), "ok-1"))
		if kind, _ := provider.Classify(err); err == nil || kind != want {
			t.Errorf("%d: %v (%s); want %s", status, err, kind, want)
		}
		if l.summary().Received != 0 {
			t.Errorf("%d: a rejected message was recorded", status)
		}
	}
}

func TestFCMSink_RequiresABearerToken(t *testing.T) {
	t.Parallel()
	_, _, _, _, base := newFCMSink(t)
	resp := doHTTP(t, http.MethodPost, base+"/v1/projects/p/messages:send", `{"message":{"token":"ok","data":{"delivery_id":"d"}}}`)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("%d", resp.StatusCode)
	}
}
