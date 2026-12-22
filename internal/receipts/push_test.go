package receipts

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestPushReceipt_MapsTheEvent(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		to domain.Status
		ev domain.EventType
	}{
		PushDelivered: {domain.StatusDelivered, domain.EventDelivered},
		PushOpened:    {domain.StatusOpened, domain.EventOpened},
	}
	for event, want := range cases {
		st := &fakeStore{advance: domain.Moved}
		if err := newService(st).PushReceipt(t.Context(), uuid.New(), event, Meta{UserAgent: "Chrome", IP: "198.51.100.9"}); err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		if st.tos[0] != want.to || st.events[0].Type != want.ev || st.events[0].Meta["net"] != "198.51.100.0/24" {
			t.Errorf("%s → %s %+v", event, st.tos[0], st.events[0])
		}
	}
}

func TestPushReceipt_RefusesAnUnknownEvent(t *testing.T) {
	t.Parallel()
	st := &fakeStore{advance: domain.Moved}
	err := newService(st).PushReceipt(t.Context(), uuid.New(), "clicked", Meta{})
	var verr *domain.ValidationError
	if !errors.As(err, &verr) || verr.Field != "event" {
		t.Fatalf("err = %v", err)
	}
	if len(st.events) != 0 {
		t.Error("an unknown event reached the store")
	}
}

func TestPushReceipt_BeforeTheOutcomeIsParked(t *testing.T) {
	t.Parallel()
	st := &fakeStore{advance: domain.NotYetSent}
	id := uuid.New()
	if err := newService(st).PushReceipt(t.Context(), id, PushDelivered, Meta{}); err != nil {
		t.Fatal(err)
	}
	if len(st.parked) != 1 || st.parked[0].DeliveryID != id || st.parked[0].To != domain.StatusDelivered {
		t.Errorf("parked = %+v", st.parked)
	}
}
