package template

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func emailSrc() domain.TemplateSource {
	return domain.TemplateSource{
		TemplateRef:  domain.TemplateRef{Template: "booking_confirmed", Version: 1, Channel: domain.ChannelEmail, Locale: "en"},
		Subject:      "Booking {{.reservation_id}} confirmed",
		BodyText:     "Hi {{.user.name}}, you paid {{money .amount_paise}}.{{if .hotel_name}} See you at {{.hotel_name}}.{{end}}",
		BodyHTML:     `<p>Hi {{.user.name}},</p><p>You paid {{money .amount_paise}}.</p>{{with .hotel_name}}<p>See you at {{.}}.</p>{{end}}`,
		Link:         "https://hotel.example/r/{{.reservation_id}}",
		RequiredVars: []string{"reservation_id", "amount_paise"},
		OptionalVars: []string{"hotel_name"},
	}
}

func pushSrc() domain.TemplateSource {
	return domain.TemplateSource{
		TemplateRef:  domain.TemplateRef{Template: "booking_confirmed", Version: 1, Channel: domain.ChannelPush, Locale: "en"},
		PushTitle:    "Booking confirmed",
		BodyText:     "{{.reservation_id}} is confirmed.",
		Link:         "{{.pay_link}}",
		RequiredVars: []string{"reservation_id", "pay_link"},
	}
}

func smsSrc() domain.TemplateSource {
	return domain.TemplateSource{
		TemplateRef:  domain.TemplateRef{Template: "booking_confirmed", Version: 1, Channel: domain.ChannelSMS, Locale: "en"},
		BodyText:     `Booking {{.reservation_id}} confirmed. Paid {{money .amount_paise "Rs. "}}.`,
		RequiredVars: []string{"reservation_id", "amount_paise"},
	}
}

func TestValidateAccepts(t *testing.T) {
	t.Parallel()
	for name, src := range map[string]domain.TemplateSource{
		"email": emailSrc(), "push": pushSrc(), "sms": smsSrc(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws, err := Validate(src)
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if len(ws) != 0 {
				t.Errorf("warnings = %+v, want none", ws)
			}
		})
	}
}

func TestValidateRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		src    func() domain.TemplateSource
		field  string
		substr string
	}{
		{"undeliverable channel", func() domain.TemplateSource {
			s := smsSrc()
			s.Channel = domain.ChannelWhatsApp
			return s
		}, "channel", "not a deliverable"},
		{"bad locale", func() domain.TemplateSource { s := smsSrc(); s.Locale = "EN"; return s }, "locale", "language code"},
		{"bad var name", func() domain.TemplateSource {
			s := smsSrc()
			s.RequiredVars = append(s.RequiredVars, "Check-In")
			return s
		}, "required_vars", "lower_snake_case"},
		{"reserved var", func() domain.TemplateSource { s := smsSrc(); s.OptionalVars = []string{"user"}; return s }, "optional_vars", "reserved"},
		{"duplicate var", func() domain.TemplateSource {
			s := smsSrc()
			s.RequiredVars = append(s.RequiredVars, "reservation_id")
			return s
		}, "required_vars", "twice"},
		{"required and optional", func() domain.TemplateSource {
			s := smsSrc()
			s.OptionalVars = []string{"amount_paise"}
			return s
		}, "optional_vars", "both"},
		{"email without subject", func() domain.TemplateSource { s := emailSrc(); s.Subject = " "; return s }, "subject", "required for email"},
		{"push without title", func() domain.TemplateSource { s := pushSrc(); s.PushTitle = ""; return s }, "push_title", "required for push"},
		{"sms with link", func() domain.TemplateSource { s := smsSrc(); s.Link = "https://x.example"; return s }, "link", "not used by sms"},
		{"push with html", func() domain.TemplateSource { s := pushSrc(); s.BodyHTML = "<p>x</p>"; return s }, "body_html", "not used by push"},
		{"bad provider param", func() domain.TemplateSource {
			s := smsSrc()
			s.ProviderParams = map[string]map[string]string{"msg91": {"Bad-Name": "x"}}
			return s
		}, "provider_params.msg91", "bad parameter name"},
		{"parse error", func() domain.TemplateSource { s := emailSrc(); s.Subject = "{{.reservation_id"; return s }, "subject", "unclosed"},
		{"unknown function", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText = "{{shout .reservation_id}} {{.amount_paise}}"
			return s
		}, "body_text", `"shout" not defined`},
		{"define in html", func() domain.TemplateSource {
			s := emailSrc()
			s.BodyHTML = `{{define "title"}}hijacked{{end}}` + s.BodyHTML
			return s
		}, "body_html", "define"},
		{"undeclared variable", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText += " Check-in {{.check_in}}, out {{.check_out}}."
			return s
		}, "required_vars", "check_in, check_out"},
		{"undeclared via $", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText += "{{with .reservation_id}}{{$.room}}{{end}}"
			return s
		}, "required_vars", "room"},
		{"unknown user field", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText += " {{.user.email}}"
			return s
		}, "body_text", ".user.email: use one of .user.name, .user.locale, .user.timezone"},
		{"whole user", func() domain.TemplateSource { s := smsSrc(); s.BodyText += " {{.user}}"; return s }, "body_text", ".user"},
		{"whole data", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText += ` {{index . "reservation_id"}}`
			return s
		}, "body_text", "whole data"},
		{"dollar alone", func() domain.TemplateSource { s := smsSrc(); s.BodyText += " {{$x := $}}"; return s }, "body_text", "$ on its own"},
		{"template call", func() domain.TemplateSource { s := smsSrc(); s.BodyText += ` {{template "x"}}`; return s }, "body_text", "{{template}}"},
		{"html escaping error", func() domain.TemplateSource {
			s := emailSrc()
			s.BodyHTML += `{{if .hotel_name}}<a href="{{end}}x">y</a>`
			return s
		}, "body_html", "branches end in different contexts"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Validate(tc.src())
			var ve *domain.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("Validate = %v, want a *domain.ValidationError", err)
			}
			if ve.Field != tc.field || !strings.Contains(ve.Msg, tc.substr) {
				t.Errorf("Validate = %q (field %q), want field %q containing %q", ve.Msg, ve.Field, tc.field, tc.substr)
			}
		})
	}
}

func TestValidateWarns(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		src  func() domain.TemplateSource
		want []string
	}{
		{"unused variable", func() domain.TemplateSource {
			s := smsSrc()
			s.OptionalVars = []string{"hotel_name"}
			return s
		}, []string{WarnUnusedVar}},
		{"rupee sign in sms", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText = "Paid {{money .amount_paise}} for {{.reservation_id}}"
			return s
		}, []string{WarnSMSUCS2}},
		{"long sms", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText += strings.Repeat(" Please read our policy.", 25) // ~600 characters
			return s
		}, []string{WarnSMSSegments}},
		{"long push title", func() domain.TemplateSource {
			s := pushSrc()
			s.PushTitle = "Your booking {{.reservation_id}} at our lovely hotel is now confirmed and fully paid" // 75 with sample data
			return s
		}, []string{WarnPushTitleLen}},
		{"long push body", func() domain.TemplateSource {
			s := pushSrc()
			s.BodyText += strings.Repeat(" More text.", 25)
			return s
		}, []string{WarnPushBodyLen}},
		{"link that doesn't render as a URL", func() domain.TemplateSource {
			s := pushSrc()
			s.Link = "{{.reservation_id}}"
			s.RequiredVars = []string{"reservation_id"}
			return s
		}, []string{WarnSampleRender}},
		{"comparison on placeholder data", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText += "{{if gt .nights 1}} for {{.nights}} nights{{end}}"
			s.RequiredVars = append(s.RequiredVars, "nights")
			return s
		}, []string{WarnSampleRender}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := tc.src()
			ws, err := Validate(src)
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
			var codes []string
			for _, w := range ws {
				codes = append(codes, w.Code)
				if w.Channel != src.Channel || w.Locale != src.Locale {
					t.Errorf("warning %+v doesn't name its source", w)
				}
			}
			if !slices.Equal(codes, tc.want) {
				t.Errorf("warnings = %+v, want codes %v", ws, tc.want)
			}
		})
	}
}

// Dot is the top-level data outside range and with bodies, including in their
// else branches; $ is the top-level data everywhere.
func TestReferencesTracksDot(t *testing.T) {
	t.Parallel()
	src := smsSrc()
	src.BodyText = `{{range .rooms}}{{.name}} {{$.reservation_id}}{{else}}{{.no_rooms}}{{end}}` +
		`{{with .hotel_name}}{{.}}{{else}}{{.fallback}}{{end}}` +
		`{{if .flag}}{{.inside_if}}{{end}}{{(.chained).field}}{{$v := .assigned}}{{$v.sub}}`
	c, err := compile(src, Funcs())
	if err != nil {
		t.Fatal(err)
	}
	used, err := c.references()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"assigned", "chained", "fallback", "flag", "hotel_name", "inside_if", "no_rooms", "reservation_id", "rooms"}
	if got := slices.Sorted(maps.Keys(used)); !slices.Equal(got, want) {
		t.Errorf("references = %v, want %v", got, want)
	}
}
