package main

import (
	"slices"
	"testing"

	"github.com/zeayush/notification-system-go/internal/channel/email"
	"github.com/zeayush/notification-system-go/internal/channel/push"
	"github.com/zeayush/notification-system-go/internal/channel/sms"
	"github.com/zeayush/notification-system-go/internal/config"
)

// The chaos switch accepts config.ProviderNames; a sender under another name
// could never be targeted.
func TestProviderNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{push.ProviderName, email.ProviderName, sms.MSG91Name, sms.TwilioName, sinkProvider} {
		if !slices.Contains(config.ProviderNames(), name) {
			t.Errorf("%q is missing from config.ProviderNames", name)
		}
	}
}
