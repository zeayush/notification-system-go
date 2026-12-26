package prefs_test

import (
	"slices"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/prefs"
)

var (
	email = domain.ChannelEmail
	sms   = domain.ChannelSMS
	push  = domain.ChannelPush
	wa    = domain.ChannelWhatsApp
)

// reachable is a recipient every channel can reach, opted in to everything.
func reachable() domain.RecipientState {
	return domain.RecipientState{
		Email:         "asha@example.com",
		Phone:         "+919812345678",
		ActiveDevices: 2,
		Enabled:       map[domain.Channel]bool{email: true, sms: true, push: true},
		Suppressed:    map[domain.Channel]bool{},
	}
}

func input(ch domain.Channel, edit func(*prefs.Input)) prefs.Input {
	in := prefs.Input{
		Channels:  []domain.Channel{ch},
		Category:  domain.Category{Name: "transactional"},
		HasSource: map[domain.Channel]bool{email: true, sms: true, push: true},
		State:     reachable(),
	}
	if edit != nil {
		edit(&in)
	}
	return in
}

func TestResolveRules(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      prefs.Input
		status  domain.Status
		reason  domain.SkipReason
		address string
	}{
		{"whatsapp", input(wa, nil), domain.StatusSkipped, domain.SkipUnsupportedChannel, ""},
		{
			"no template source", input(email, func(in *prefs.Input) { delete(in.HasSource, email) }),
			domain.StatusSkipped, domain.SkipNoTemplate, "",
		},
		{"no email", input(email, func(in *prefs.Input) { in.State.Email = "" }), domain.StatusSkipped, domain.SkipNoAddress, ""},
		{
			"invalid phone beats a stored one", input(sms, func(in *prefs.Input) { in.State.PhoneInvalid = true }),
			domain.StatusSkipped, domain.SkipInvalidAddress, "",
		},
		{"no phone", input(sms, func(in *prefs.Input) { in.State.Phone = "" }), domain.StatusSkipped, domain.SkipNoAddress, ""},
		{"no device", input(push, func(in *prefs.Input) { in.State.ActiveDevices = 0 }), domain.StatusSkipped, domain.SkipNoDevice, ""},
		{
			"suppressed", input(email, func(in *prefs.Input) { in.State.Suppressed[email] = true }),
			domain.StatusSkipped, domain.SkipSuppressed, "",
		},
		{
			"opted out", input(sms, func(in *prefs.Input) { in.State.Enabled[sms] = false }),
			domain.StatusSkipped, domain.SkipOptedOut, "",
		},
		{
			"no default row means disabled", input(sms, func(in *prefs.Input) { delete(in.State.Enabled, sms) }),
			domain.StatusSkipped, domain.SkipOptedOut, "",
		},
		{"email pending", input(email, nil), domain.StatusPending, "", "asha@example.com"},
		{"sms pending", input(sms, nil), domain.StatusPending, "", "+919812345678"},
		{"push pending, no address", input(push, nil), domain.StatusPending, "", ""},
		{"mandatory overrides opt-out", input(sms, func(in *prefs.Input) {
			in.Category.Mandatory = true
			in.State.Enabled[sms] = false
		}), domain.StatusPending, "", "+919812345678"},
		{"mandatory doesn't override suppression", input(email, func(in *prefs.Input) {
			in.Category.Mandatory = true
			in.State.Suppressed[email] = true
		}), domain.StatusSkipped, domain.SkipSuppressed, ""},
		{"address check comes before suppression", input(email, func(in *prefs.Input) {
			in.State.Email = ""
			in.State.Suppressed[email] = true
		}), domain.StatusSkipped, domain.SkipNoAddress, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ds := prefs.Resolve(tc.in)
			if len(ds) != 1 {
				t.Fatalf("decisions = %+v, want 1", ds)
			}
			d := ds[0]
			if d.Status != tc.status || d.Reason != tc.reason || d.Address != tc.address {
				t.Errorf("decision = %+v, want %s %q %q", d, tc.status, tc.reason, tc.address)
			}
		})
	}
}

func TestResolveDeduplicatesAndKeepsOrder(t *testing.T) {
	t.Parallel()
	in := input(push, func(in *prefs.Input) {
		in.Channels = []domain.Channel{push, wa, email, push, email, sms}
	})
	var got []domain.Channel
	for _, d := range prefs.Resolve(in) {
		got = append(got, d.Channel)
	}
	if want := []domain.Channel{push, wa, email, sms}; !slices.Equal(got, want) {
		t.Errorf("channels = %v, want %v", got, want)
	}
}

func TestResolveNoChannels(t *testing.T) {
	t.Parallel()
	if ds := prefs.Resolve(prefs.Input{}); len(ds) != 0 {
		t.Errorf("decisions = %+v, want none", ds)
	}
}
