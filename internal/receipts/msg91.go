package receipts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// ProviderReceipt is one delivery report from an SMS provider, matched to
// its delivery by the provider's message ID.
type ProviderReceipt struct {
	MsgID  string
	Status domain.Status // DELIVERED or FAILED; "" for an intermediate state, which is ignored
	Meta   map[string]any
	Raw    json.RawMessage
}

// msg91DLR is one entry of an MSG91 delivery-report webhook: a request ID and
// a report per number. This follows MSG91's DLR webhook as documented at the
// time of writing; the sink posts the same shape. Check it against MSG91's
// docs before relying on it with the real provider.
type msg91DLR struct {
	RequestID string            `json:"requestId"`
	Report    []json.RawMessage `json:"report"`
}

type msg91Report struct {
	Number string `json:"number"`
	Status string `json:"status"` // MSG91's numeric code, as a string
	Desc   string `json:"desc"`   // DELIVERED, FAILED, REJECTED, NDNC, …
	Date   string `json:"date"`
}

var errBadDLR = errors.New("not an MSG91 delivery report")

// ParseMSG91 extracts the receipts in an MSG91 DLR payload: a JSON array of
// {requestId, report: [...]}. One webhook can carry several.
func ParseMSG91(body []byte) ([]ProviderReceipt, error) {
	var dlrs []msg91DLR
	if err := json.Unmarshal(body, &dlrs); err != nil {
		return nil, fmt.Errorf("%w: %w", errBadDLR, err)
	}
	var out []ProviderReceipt
	for _, d := range dlrs {
		if d.RequestID == "" {
			return nil, fmt.Errorf("%w: an entry has no requestId", errBadDLR)
		}
		for _, raw := range d.Report {
			var r msg91Report
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadDLR, err)
			}
			out = append(out, ProviderReceipt{
				MsgID:  d.RequestID,
				Status: msg91Status(r),
				Meta:   map[string]any{"desc": r.Desc, "code": r.Status},
				Raw:    raw,
			})
		}
	}
	return out, nil
}

// msg91Status maps a report to a status: delivered, or one of the final
// failures (failed, rejected, DND-blocked). Anything else is a step on the
// way and moves nothing.
func msg91Status(r msg91Report) domain.Status {
	switch strings.ToUpper(strings.TrimSpace(r.Desc)) {
	case "DELIVERED":
		return domain.StatusDelivered
	case "FAILED", "REJECTED", "NDNC", "BLOCKED", "EXPIRED":
		return domain.StatusFailed
	}
	switch r.Status { // when desc is absent
	case "1":
		return domain.StatusDelivered
	case "2":
		return domain.StatusFailed
	}
	return ""
}

// ProviderReceipts applies delivery reports from provider, matched by
// message ID. A report that beats the worker's outcome (the request ID isn't
// stored yet, or the row is still owned) is parked for the reconciler: the
// receipt race (PLAN §24.8 E). It returns an error only if the store failed,
// so the provider retries the webhook; unmatched reports are not errors.
func (s *Service) ProviderReceipts(ctx context.Context, provider string, rs []ProviderReceipt) error {
	for _, r := range rs {
		if r.Status == "" {
			s.m.observe("dlr_intermediate", "ignored")
			continue
		}
		evType := domain.EventDelivered
		if r.Status == domain.StatusFailed {
			evType = domain.EventFailed
		}
		ev := domain.Event{Type: evType, Provider: provider, Meta: r.Meta, At: s.clock.Now()}
		res, err := s.st.AdvanceByProviderMsg(ctx, provider, r.MsgID, r.Status, ev)
		if err != nil {
			return fmt.Errorf("%s receipt %s: %w", provider, r.MsgID, err)
		}
		switch res {
		case domain.Moved:
			s.m.observe(evType, "moved")
		case domain.NotAhead:
			s.m.observe(evType, "not_ahead")
		case domain.NotYetSent, domain.NotFound:
			if err := s.st.Park(ctx, domain.PendingReceipt{
				Provider:      provider,
				ProviderMsgID: r.MsgID,
				To:            r.Status,
				Event:         ev,
				EventRecorded: res == domain.NotYetSent, // NotFound recorded nothing
				Payload:       r.Raw,
				ReceivedAt:    ev.At,
			}); err != nil {
				return fmt.Errorf("park %s receipt %s: %w", provider, r.MsgID, err)
			}
			s.m.observe(evType, "parked")
		}
	}
	return nil
}
