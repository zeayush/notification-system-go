package domain_test

import (
	"errors"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestParseChannel(t *testing.T) {
	t.Parallel()
	for _, c := range []domain.Channel{domain.ChannelPush, domain.ChannelEmail, domain.ChannelSMS, domain.ChannelWhatsApp} {
		got, err := domain.ParseChannel(string(c))
		if err != nil || got != c {
			t.Errorf("ParseChannel(%q) = %q, %v; want %q, nil", c, got, err, c)
		}
	}
	for _, bad := range []string{"", "Push", "fax", "sms "} {
		_, err := domain.ParseChannel(bad)
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Field != "channel" {
			t.Errorf("ParseChannel(%q) err = %v; want *ValidationError on field channel", bad, err)
		}
	}
}

func TestChannel_Deliverable(t *testing.T) {
	t.Parallel()
	for _, c := range domain.DeliverableChannels() {
		if !c.Deliverable() {
			t.Errorf("%s.Deliverable() = false", c)
		}
	}
	if domain.ChannelWhatsApp.Deliverable() {
		t.Error("whatsapp.Deliverable() = true; it is always skipped")
	}
}

func TestDeliverableChannels_ReturnsAFreshSlice(t *testing.T) {
	t.Parallel()
	a := domain.DeliverableChannels()
	a[1] = domain.ChannelWhatsApp
	if got := domain.DeliverableChannels()[1]; got != domain.ChannelEmail {
		t.Fatalf("DeliverableChannels()[1] = %q after a caller wrote to its copy; want email", got)
	}
}

func TestParsePriority(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    domain.Priority
		wantErr bool
	}{
		{"", domain.PriorityHigh, false},
		{"high", domain.PriorityHigh, false},
		{"bulk", domain.PriorityBulk, false},
		{"urgent", "", true},
		{"HIGH", "", true},
	}
	for _, tt := range tests {
		got, err := domain.ParsePriority(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("ParsePriority(%q) = %q, %v; want %q, err=%v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestParsePlatform(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"android", "ios", "web"} {
		if _, err := domain.ParsePlatform(p); err != nil {
			t.Errorf("ParsePlatform(%q) = %v", p, err)
		}
	}
	if _, err := domain.ParsePlatform("windows"); err == nil {
		t.Error("ParsePlatform(windows) = nil error")
	}
}

func TestClient_HasScope(t *testing.T) {
	t.Parallel()
	sender := domain.Client{Scopes: []domain.Scope{domain.ScopeSend}}
	admin := domain.Client{Scopes: []domain.Scope{domain.ScopeAdmin}}
	if !sender.HasScope(domain.ScopeSend) || sender.HasScope(domain.ScopeAdmin) {
		t.Error("send-only client: wrong scopes")
	}
	if !admin.HasScope(domain.ScopeSend) || !admin.HasScope(domain.ScopeAdmin) {
		t.Error("admin client must have every scope")
	}
}

func TestNewTemplateDataError_SortsWithoutMutatingInput(t *testing.T) {
	t.Parallel()
	in := []string{"name", "amount", "check_in"}
	err := domain.NewTemplateDataError(in)
	if got := err.Error(); got != "missing template data: amount, check_in, name" {
		t.Errorf("Error() = %q", got)
	}
	if in[0] != "name" {
		t.Error("NewTemplateDataError sorted the caller's slice")
	}
}
