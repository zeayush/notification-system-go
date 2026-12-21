package domain_test

import (
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// The Go ranks are checked against SQL delivery_rank() by TestRankMatchesSQL in
// internal/store/postgres.

func TestStatus_RankOrdersTheHappyPath(t *testing.T) {
	t.Parallel()
	path := []domain.Status{
		domain.StatusScheduled, domain.StatusPending, domain.StatusSending, domain.StatusSent,
		domain.StatusDelivered, domain.StatusOpened, domain.StatusClicked,
	}
	for i := 1; i < len(path); i++ {
		if path[i-1].Rank() >= path[i].Rank() {
			t.Errorf("Rank(%s)=%d not below Rank(%s)=%d", path[i-1], path[i-1].Rank(), path[i], path[i].Rank())
		}
	}
}

func TestStatus_RetryRanksWithPending(t *testing.T) {
	t.Parallel()
	if domain.StatusRetry.Rank() != domain.StatusPending.Rank() {
		t.Fatalf("Rank(RETRY)=%d, Rank(PENDING)=%d; want equal", domain.StatusRetry.Rank(), domain.StatusPending.Rank())
	}
}

func TestStatus_FinalStatusesOutrankEverything(t *testing.T) {
	t.Parallel()
	final := []domain.Status{domain.StatusFailed, domain.StatusSkipped, domain.StatusExpired, domain.StatusCancelled}
	for _, f := range final {
		if f.Rank() <= domain.StatusClicked.Rank() {
			t.Errorf("Rank(%s)=%d; want above CLICKED", f, f.Rank())
		}
	}
}

func TestStatus_ActiveAndSettledPartitionTheStatuses(t *testing.T) {
	t.Parallel()
	active := map[domain.Status]bool{
		domain.StatusScheduled: true, domain.StatusPending: true,
		domain.StatusSending: true, domain.StatusRetry: true,
	}
	all := domain.Statuses()
	if len(all) != 12 {
		t.Fatalf("Statuses() has %d entries; want 12", len(all))
	}
	for _, s := range all {
		if s.Active() == s.Settled() {
			t.Errorf("%s: Active()=%v Settled()=%v; want exactly one", s, s.Active(), s.Settled())
		}
		if s.Active() != active[s] {
			t.Errorf("%s: Active()=%v; want %v", s, s.Active(), active[s])
		}
	}
}

func TestStatus_ReceiptStatuses(t *testing.T) {
	t.Parallel()
	want := map[domain.Status]bool{
		domain.StatusDelivered: true, domain.StatusOpened: true,
		domain.StatusClicked: true, domain.StatusFailed: true,
	}
	for _, s := range domain.Statuses() {
		if s.Receipt() != want[s] {
			t.Errorf("%s: Receipt()=%v; want %v", s, s.Receipt(), want[s])
		}
	}
}

func TestStatuses_ReturnsAFreshSlice(t *testing.T) {
	t.Parallel()
	a := domain.Statuses()
	a[0] = "MUTATED"
	if domain.Statuses()[0] == "MUTATED" {
		t.Fatal("Statuses() shares its backing array between calls")
	}
}
