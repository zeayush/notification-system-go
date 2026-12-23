package sms

import (
	"log/slog"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/smsenc"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/worker"
)

// maxUCS2Segments is where a UCS-2 message gets expensive: each segment is
// billed, and one is only 67 characters.
const maxUCS2Segments = 3

// Builder is BaseBuilder plus a warning for costly messages. The template
// validator already warns about them (WarnSMSSegments); this catches a
// template published without anyone reading the warning.
type Builder struct {
	base worker.BaseBuilder
	log  *slog.Logger
	m    *Metrics // nil: not counted
}

// NewBuilder returns a Builder. m may be nil.
func NewBuilder(base worker.BaseBuilder, log *slog.Logger, m *Metrics) Builder {
	return Builder{base: base, log: log, m: m}
}

// Build implements worker.Builder.
func (b Builder) Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error) {
	m, err := b.base.Build(d, r)
	if err != nil {
		return m, err
	}
	if b.m != nil {
		b.m.segments.WithLabelValues(r.Encoding.String()).Add(float64(r.Segments))
	}
	if r.Encoding == smsenc.UCS2 && r.Segments > maxUCS2Segments {
		b.log.Warn("long UCS-2 SMS",
			slog.String("delivery_id", d.ID.String()),
			slog.String("template", d.TemplateKey),
			slog.Int("segments", r.Segments),
			logging.Phone(d.Address))
	}
	return m, nil
}
