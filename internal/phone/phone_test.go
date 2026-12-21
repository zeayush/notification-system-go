package phone_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/phone"
)

func TestNormalize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw, region string
		want        string
		wantErr     bool
	}{
		{"+91 98123 45678", "IN", "+919812345678", false},
		{"+919812345678", "US", "+919812345678", false},
		{"098123 45678", "IN", "+919812345678", false},
		{"98123-45678", "IN", "+919812345678", false},
		{"+1 650 253 0000", "IN", "+16502530000", false},
		{"+91 12345", "IN", "", true},
		{"abc", "IN", "", true},
		{"", "IN", "", true},
		{"   ", "IN", "", true},
		{strings.Repeat("9", 100), "IN", "", true},
	}
	for _, tt := range tests {
		got, err := phone.Normalize(tt.raw, tt.region)
		if tt.wantErr {
			if !errors.Is(err, phone.ErrInvalid) {
				t.Errorf("Normalize(%q, %s) err = %v; want ErrInvalid", tt.raw, tt.region, err)
			}
			if err != nil && strings.Contains(err.Error(), strings.TrimSpace(tt.raw)) && strings.TrimSpace(tt.raw) != "" {
				t.Errorf("error %q echoes the number", err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("Normalize(%q, %s) = %q, %v; want %q", tt.raw, tt.region, got, err, tt.want)
		}
	}
}

func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"+919812345678", "0", "+", "++1", "+1 (650) 253-0000 ext. 12", "\x00\xff", "+999999999999999"} {
		f.Add(s, "IN")
	}
	f.Fuzz(func(t *testing.T, raw, region string) {
		got, err := phone.Normalize(raw, region)
		if err != nil {
			if !errors.Is(err, phone.ErrInvalid) {
				t.Fatalf("error %v doesn't wrap ErrInvalid", err)
			}
			return
		}
		if !strings.HasPrefix(got, "+") {
			t.Fatalf("Normalize(%q) = %q; want E.164", raw, got)
		}
	})
}
