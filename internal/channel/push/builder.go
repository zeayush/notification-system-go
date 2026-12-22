package push

import (
	"net/url"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/tracking"
	"github.com/zeayush/notification-system-go/internal/worker"
)

// Builder adds receipt and click tracking to the base push message (PLAN
// §24.5):
//
//   - data.rt is a signed push-receipt token. The device posts it back with
//     "delivered" or "opened" (POST /v1/receipts/push); FCM itself tells the
//     server nothing after accepting a message.
//   - An http(s) link becomes a tracked click URL, as in email. An app deep
//     link (hotel://…) is left alone: only a browser can follow a redirect.
type Builder struct {
	base  worker.BaseBuilder
	links tracking.Links
}

// NewBuilder returns a Builder.
func NewBuilder(base worker.BaseBuilder, links tracking.Links) Builder {
	return Builder{base: base, links: links}
}

// Build implements worker.Builder.
func (b Builder) Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error) {
	m, err := b.base.Build(d, r)
	if err != nil || m.Push == nil {
		return m, err
	}
	if m.Push.Data == nil {
		m.Push.Data = map[string]string{}
	}
	m.Push.Data["rt"] = b.links.Signer().Token(tracking.PurposePushReceipt, d.ID)
	if u, err := url.Parse(m.Push.Link); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		m.Push.Link = b.links.Click(d.ID, m.Push.Link)
	}
	return m, nil
}
