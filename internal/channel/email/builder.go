package email

import (
	"fmt"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/tracking"
	"github.com/zeayush/notification-system-go/internal/worker"
)

// Builder adds tracking to the base message (PLAN §11.2): click-tracked
// links and an open pixel in the HTML part, and one-click unsubscribe
// headers unless the category is mandatory. The text part is left alone:
// rewriting URLs in plain text is fragile, and text-only clicks are rare.
//
// It is also the worker's MetaFunc (Meta), so the template's
// {{.meta.unsubscribe_url}} and the List-Unsubscribe header come from one
// rule: a mandatory category gets neither.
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
	if err != nil || m.Email == nil {
		return m, err
	}
	unsubscribe := b.UnsubscribeURL(d)
	if m.Email.HTML != "" {
		html, err := tracking.RewriteLinks(m.Email.HTML, func(href string) (string, bool) {
			if unsubscribe != "" && href == unsubscribe {
				return "", false // already ours; a click on it isn't engagement
			}
			return b.links.Click(d.ID, href), true
		})
		if err != nil {
			return provider.Message{}, fmt.Errorf("rewrite links: %w", err)
		}
		m.Email.HTML = tracking.InjectPixel(html, b.links.Open(d.ID))
	}
	if unsubscribe != "" {
		// RFC 2369 and RFC 8058: mail clients show an unsubscribe button and
		// POST to the URL; Gmail and Yahoo require this for bulk senders.
		m.Email.Headers = map[string]string{
			"List-Unsubscribe":      "<" + unsubscribe + ">",
			"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		}
	}
	return m, nil
}

// UnsubscribeURL is the delivery's one-click unsubscribe URL, or "" for a
// mandatory category.
func (b Builder) UnsubscribeURL(d domain.ClaimedDelivery) string {
	if d.Mandatory {
		return ""
	}
	return b.links.Unsubscribe(d.ID)
}

// Meta is the worker's MetaFunc: the delivery ID, and for email the
// unsubscribe URL the layout prints.
func (b Builder) Meta(d domain.ClaimedDelivery) template.MetaVars {
	m := worker.NoMeta(d)
	if d.Channel == domain.ChannelEmail {
		m.UnsubscribeURL = b.UnsubscribeURL(d)
	}
	return m
}
