package sinksender_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zeayush/notification-system-go/internal/channel/sinksender"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

func TestSend(t *testing.T) {
	t.Parallel()
	var got provider.Message
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/generic/email":
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = w.Write([]byte(`{"id":"sink-1"}`))
		case "/generic/sms":
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	s, err := sinksender.New("sink", srv.URL+"/", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	msg := provider.Message{DeliveryID: "d1", Channel: domain.ChannelEmail, Email: &provider.EmailContent{To: "a@b.co", Subject: "S"}}
	res, err := s.Send(t.Context(), msg)
	if err != nil || res.ProviderMsgID != "sink-1" || res.Provider != "sink" {
		t.Fatalf("Send = %+v, %v", res, err)
	}
	if got.DeliveryID != "d1" || got.Email == nil || got.Email.Subject != "S" {
		t.Fatalf("sink received %+v", got)
	}

	_, err = s.Send(t.Context(), provider.Message{DeliveryID: "d2", Channel: domain.ChannelSMS})
	if kind, after := provider.Classify(err); kind != provider.KindRetryable || after.Seconds() != 7 {
		t.Fatalf("429: kind %v after %v (%v)", kind, after, err)
	}
	_, err = s.Send(t.Context(), provider.Message{DeliveryID: "d3", Channel: domain.ChannelPush})
	if kind, _ := provider.Classify(err); kind != provider.KindPermanent {
		t.Fatalf("400: kind %v (%v)", kind, err)
	}
}

func TestSend_TransportErrorIsRetryable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens any more

	s, err := sinksender.New("sink", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Send(t.Context(), provider.Message{DeliveryID: "d", Channel: domain.ChannelEmail})
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.KindRetryable || perr.Code != "transport" {
		t.Fatalf("err = %v; want a retryable transport error", err)
	}
}

func TestNew_RejectsRelativeURL(t *testing.T) {
	t.Parallel()
	if _, err := sinksender.New("sink", "localhost:8090", nil); err == nil {
		t.Fatal("accepted a URL without a scheme")
	}
}
