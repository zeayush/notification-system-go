package queue

import (
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Not parallel: it flips process-wide state.
func TestPriorityIsolation(t *testing.T) {
	t.Cleanup(func() { SetPriorityIsolation(true) })

	if got := StreamFor(domain.ChannelSMS, domain.PriorityHigh); got != "q:sms:high" {
		t.Fatalf("isolation on: StreamFor = %q, want q:sms:high", got)
	}

	SetPriorityIsolation(false)
	if got := StreamFor(domain.ChannelSMS, domain.PriorityHigh); got != "q:sms:bulk" {
		t.Fatalf("isolation off: StreamFor = %q, want q:sms:bulk", got)
	}
	if got := StreamFor(domain.ChannelSMS, domain.PriorityBulk); got != "q:sms:bulk" {
		t.Fatalf("isolation off: bulk StreamFor = %q, want q:sms:bulk", got)
	}
	// The high pool keeps reading its own (now empty) stream, and groups are
	// still created for every stream.
	if got := PoolStream(domain.ChannelSMS, domain.PriorityHigh); got != "q:sms:high" {
		t.Fatalf("PoolStream = %q, want q:sms:high", got)
	}
	if n := len(DeliveryStreams()); n != 2*len(domain.DeliverableChannels()) {
		t.Fatalf("DeliveryStreams has %d streams, want %d", n, 2*len(domain.DeliverableChannels()))
	}
}
