package template

import (
	"encoding/json"
	"strings"
	"testing"
	texttemplate "text/template"
	"time"
	_ "time/tzdata" // Asia/Kolkata without relying on the host's zoneinfo
)

func TestMoney(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		in     any
		symbol []string
		want   string
	}{
		{"thousands", 845000, nil, "₹8,450.00"},
		{"lakh", int64(10_000_000), nil, "₹1,00,000.00"},
		{"crore groups by two", int64(123_456_789), nil, "₹12,34,567.89"},
		{"under a rupee", 5, nil, "₹0.05"},
		{"zero", 0, nil, "₹0.00"},
		{"three digits", 99_900, nil, "₹999.00"},
		{"negative", -150, nil, "-₹1.50"},
		{"json number", json.Number("845000"), nil, "₹8,450.00"},
		{"integral float", float64(845000), nil, "₹8,450.00"},
		{"sms-safe symbol", 845000, []string{"Rs. "}, "Rs. 8,450.00"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := money(tc.in, tc.symbol...)
			if err != nil {
				t.Fatalf("money(%v): %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("money(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMoneyRejectsNonInteger(t *testing.T) {
	t.Parallel()
	for _, in := range []any{8450.5, "845000", json.Number("84.5"), nil, true, float64(1 << 60)} {
		if got, err := money(in); err == nil {
			t.Errorf("money(%#v) = %q, want an error", in, got)
		}
	}
}

func TestGroupIndian(t *testing.T) {
	t.Parallel()
	for in, want := range map[int64]string{
		0: "0", 7: "7", 999: "999", 1000: "1,000", 99999: "99,999",
		100000: "1,00,000", 1234567: "12,34,567", 123456789: "12,34,56,789",
	} {
		if got := groupIndian(in); got != want {
			t.Errorf("groupIndian(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestDate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		layout string
		in     any
		tz     []string
		want   string
	}{
		{"date only", "2 Jan 2006", "2027-01-24", nil, "24 Jan 2027"},
		{"date only ignores tz", "2 Jan 2006", "2027-01-24", []string{"America/Los_Angeles"}, "24 Jan 2027"},
		{"timestamp in tz", "2 Jan 15:04", "2027-01-24T10:00:00Z", []string{"Asia/Kolkata"}, "24 Jan 15:30"},
		{"timestamp no tz", "15:04", "2027-01-24T10:00:00+05:30", nil, "10:00"},
		{"empty tz keeps offset", "15:04", "2027-01-24T10:00:00Z", []string{""}, "10:00"},
		{"time value", "2006-01-02", time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC), nil, "2027-01-24"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := date(tc.layout, tc.in, tc.tz...)
			if err != nil {
				t.Fatalf("date: %v", err)
			}
			if got != tc.want {
				t.Errorf("date = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDateErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in any
		tz []string
	}{
		{"24/01/2027", nil},
		{1737676800, nil},
		{"2027-01-24T10:00:00Z", []string{"Mars/Olympus"}},
	}
	for _, tc := range tests {
		if got, err := date("2006", tc.in, tc.tz...); err == nil {
			t.Errorf("date(%v, %v) = %q, want an error", tc.in, tc.tz, got)
		}
	}
}

func TestDefault(t *testing.T) {
	t.Parallel()
	tests := []struct {
		v    any
		want any
	}{
		{nil, "fallback"},
		{"", "fallback"},
		{0, "fallback"},
		{"set", "set"},
		{42, 42},
	}
	for _, tc := range tests {
		if got := dflt("fallback", tc.v); got != tc.want {
			t.Errorf("default(%#v) = %#v, want %#v", tc.v, got, tc.want)
		}
	}
}

func TestTruncate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		n    int
		in   string
		want string
	}{
		{5, "hello", "hello"},
		{4, "hello", "hel…"},
		{1, "ab", "…"},
		{0, "ab", ""},
		{3, "नमस्ते", "नम…"}, // rune-safe: never splits a code point
	}
	for _, tc := range tests {
		if got := truncate(tc.n, tc.in); got != tc.want {
			t.Errorf("truncate(%d, %q) = %q, want %q", tc.n, tc.in, got, tc.want)
		}
	}
}

// The functions must be callable from a template with the argument types JSON
// decoding produces (UseNumber), not only from Go.
func TestFuncsInTemplate(t *testing.T) {
	t.Parallel()
	tmpl := texttemplate.Must(texttemplate.New("t").Funcs(Funcs()).Parse(
		`{{money .amount}} on {{date "2 Jan" .day}} {{upper .code}} {{default "-" .note}}`))
	var b strings.Builder
	err := tmpl.Execute(&b, map[string]any{
		"amount": json.Number("845000"), "day": "2027-01-24", "code": "ab12", "note": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "₹8,450.00 on 24 Jan AB12 -"; b.String() != want {
		t.Errorf("got %q, want %q", b.String(), want)
	}
}
