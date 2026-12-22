package smsenc_test

import (
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/smsenc"
)

func TestCount(t *testing.T) {
	t.Parallel()
	a := func(n int) string { return strings.Repeat("a", n) }
	tests := []struct {
		name     string
		in       string
		enc      smsenc.Encoding
		units    int
		segments int
	}{
		{"empty", "", smsenc.GSM7, 0, 0},
		{"160 GSM chars fit one segment", a(160), smsenc.GSM7, 160, 1},
		{"161 GSM chars need two", a(161), smsenc.GSM7, 161, 2},
		{"306 is exactly two parts", a(306), smsenc.GSM7, 306, 2},
		{"307 needs a third", a(307), smsenc.GSM7, 307, 3},
		{"euro costs two septets", "€", smsenc.GSM7, 2, 1},
		{"159 chars plus euro overflow", a(159) + "€", smsenc.GSM7, 161, 2},
		{"escape pair is never split", a(152) + "€" + a(152), smsenc.GSM7, 306, 3},
		{"é is in the GSM basic set", "café", smsenc.GSM7, 4, 1},
		{"ă forces UCS-2", "ăa", smsenc.UCS2, 2, 1},
		{"backtick forces UCS-2", "`", smsenc.UCS2, 1, 1},
		{"rupee sign forces UCS-2", "₹100", smsenc.UCS2, 4, 1},
		{"Hindi is UCS-2", "आपका OTP 123456 है", smsenc.UCS2, 18, 1},
		{"70 UCS-2 units fit one", "ă" + a(69), smsenc.UCS2, 70, 1},
		{"emoji is a surrogate pair", "😀", smsenc.UCS2, 2, 1},
		{"surrogate pair is never split", a(66) + "😀" + a(66), smsenc.UCS2, 134, 3},
	}
	for _, tt := range tests {
		enc, units, segs := smsenc.Count(tt.in)
		if enc != tt.enc || units != tt.units || segs != tt.segments {
			t.Errorf("%s: Count = %s, %d units, %d segments; want %s, %d, %d",
				tt.name, enc, units, segs, tt.enc, tt.units, tt.segments)
		}
	}
}

func FuzzCount(f *testing.F) {
	for _, s := range []string{"", "a", "€", "😀", "\xff\xfe", "आपका"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_, units, segs := smsenc.Count(s)
		if s != "" && segs < 1 {
			t.Fatalf("Count(%q) = %d segments; want ≥ 1", s, segs)
		}
		if units < 0 || segs < 0 {
			t.Fatalf("Count(%q) = %d units, %d segments", s, units, segs)
		}
	})
}
