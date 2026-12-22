package template

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/smsenc"
)

func mustCompile(t *testing.T, src domain.TemplateSource) *compiled {
	t.Helper()
	if _, err := Validate(src); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	c, err := compile(src, Funcs())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return c
}

func confirmedVars() Vars {
	return Vars{
		Data: map[string]any{"reservation_id": "R-8F3K2Q", "amount_paise": json.Number("845000"), "pay_link": "https://pay.example/x"},
		User: UserVars{Name: "Asha", Locale: "en", Timezone: "Asia/Kolkata"},
		Meta: MetaVars{DeliveryID: "d-1", UnsubscribeURL: "https://notify.example/u/tok"},
	}
}

func TestExecuteEmail(t *testing.T) {
	t.Parallel()
	c := mustCompile(t, emailSrc())
	v := confirmedVars()
	v.Data["hotel_name"] = `Sea <View> & "Co"`

	r, err := c.execute(v)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Booking R-8F3K2Q confirmed"; r.Subject != want {
		t.Errorf("Subject = %q, want %q", r.Subject, want)
	}
	if want := `Hi Asha, you paid ₹8,450.00. See you at Sea <View> & "Co".`; r.Text != want {
		t.Errorf("Text = %q, want %q (text is not HTML-escaped)", r.Text, want)
	}
	for _, want := range []string{
		"<title>Booking R-8F3K2Q confirmed</title>",
		"<p>You paid ₹8,450.00.</p>",
		"See you at Sea &lt;View&gt; &amp; &#34;Co&#34;.", // data is escaped in HTML
		`href="https://notify.example/u/tok"`,
	} {
		if !strings.Contains(r.HTML, want) {
			t.Errorf("HTML lacks %q:\n%s", want, r.HTML)
		}
	}
	if want := "https://hotel.example/r/R-8F3K2Q"; r.Link != want {
		t.Errorf("Link = %q, want %q", r.Link, want)
	}
	if r.Locale != "en" {
		t.Errorf("Locale = %q, want en", r.Locale)
	}
}

// A20: a missing optional variable is "", so {{if}} skips it and nothing prints
// "<no value>". A mandatory category has no unsubscribe URL, so no link.
func TestExecuteOptionalAndNoUnsubscribe(t *testing.T) {
	t.Parallel()
	c := mustCompile(t, emailSrc())
	v := confirmedVars()
	v.Meta.UnsubscribeURL = ""

	r, err := c.execute(v)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Hi Asha, you paid ₹8,450.00."; r.Text != want {
		t.Errorf("Text = %q, want %q", r.Text, want)
	}
	for _, unwanted := range []string{"<no value>", "See you at", "Unsubscribe"} {
		if strings.Contains(r.HTML, unwanted) {
			t.Errorf("HTML contains %q:\n%s", unwanted, r.HTML)
		}
	}
}

func TestExecuteMissingRequired(t *testing.T) {
	t.Parallel()
	c := mustCompile(t, emailSrc())
	v := confirmedVars()
	delete(v.Data, "reservation_id")
	v.Data["amount_paise"] = nil // JSON null counts as missing

	_, err := c.execute(v)
	var tde *domain.TemplateDataError
	if !errors.As(err, &tde) {
		t.Fatalf("execute = %v, want *domain.TemplateDataError", err)
	}
	if want := []string{"amount_paise", "reservation_id"}; !slices.Equal(tde.Missing, want) {
		t.Errorf("Missing = %v, want %v", tde.Missing, want)
	}
}

func TestExecuteRenderErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		src   domain.TemplateSource
		edit  func(Vars)
		field string
	}{
		{"wrong type for money", smsSrc(), func(v Vars) { v.Data["amount_paise"] = "lots" }, fieldBodyText},
		{"link not a URL", pushSrc(), func(v Vars) { v.Data["pay_link"] = "javascript:alert(1)" }, fieldLink},
		{"renders empty", func() domain.TemplateSource {
			s := smsSrc()
			s.BodyText = "{{if .hotel_name}}{{.reservation_id}} {{.amount_paise}}{{end}}"
			s.OptionalVars = []string{"hotel_name"}
			return s
		}(), func(Vars) {}, fieldBodyText},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := mustCompile(t, tc.src)
			v := confirmedVars()
			tc.edit(v)
			_, err := c.execute(v)
			var re *RenderError
			if !errors.As(err, &re) {
				t.Fatalf("execute = %v, want *RenderError", err)
			}
			if re.Field != tc.field || re.Ref != tc.src.TemplateRef {
				t.Errorf("RenderError = %+v, want field %q and ref %v", re, tc.field, tc.src.TemplateRef)
			}
		})
	}
}

func TestExecutePushAndSMS(t *testing.T) {
	t.Parallel()
	push := pushSrc()
	push.PushTitle = "Booking\n  {{.reservation_id}}\r\nconfirmed" // a title is one line
	r, err := mustCompile(t, push).execute(confirmedVars())
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "Booking R-8F3K2Q confirmed" || r.Body != "R-8F3K2Q is confirmed." || r.Link != "https://pay.example/x" {
		t.Errorf("push = %+v", r)
	}

	sms := smsSrc()
	sms.ProviderParams = map[string]map[string]string{"msg91": {"template_id": "1107", "var1": "{{.reservation_id}}"}}
	r, err = mustCompile(t, sms).execute(confirmedVars())
	if err != nil {
		t.Fatal(err)
	}
	if want := "Booking R-8F3K2Q confirmed. Paid Rs. 8,450.00."; r.Body != want {
		t.Errorf("Body = %q, want %q", r.Body, want)
	}
	if r.Encoding != smsenc.GSM7 || r.Segments != 1 {
		t.Errorf("encoding, segments = %v, %d; want gsm7, 1", r.Encoding, r.Segments)
	}
	if got := r.ProviderParams["msg91"]; got["template_id"] != "1107" || got["var1"] != "R-8F3K2Q" {
		t.Errorf("ProviderParams = %v", r.ProviderParams)
	}
}

// Request data can't shadow .user or .meta, and execution provides exactly the
// fields validation allows.
func TestDataReservedKeys(t *testing.T) {
	t.Parallel()
	c := &compiled{}
	d, err := c.data(Vars{Data: map[string]any{"user": "spoofed"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, fields := range reservedFields {
		m, ok := d[name].(map[string]any)
		if !ok {
			t.Fatalf("%s = %#v, want a map", name, d[name])
		}
		if got, want := slices.Sorted(maps.Keys(m)), slices.Sorted(slices.Values(fields)); !slices.Equal(got, want) {
			t.Errorf("%s fields = %v, want %v", name, got, want)
		}
	}
}

func TestBaseLayoutBlocks(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"title", "content"} {
		if base.Lookup(name) == nil {
			t.Errorf("layout has no %q block", name)
		}
	}
}
