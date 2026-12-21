package logging

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestMaskEmail(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"asha@example.com": "a***@example.com",
		"a@example.com":    "a***@example.com",
		"a@b@example.com":  "a***@example.com",
		"no-at-sign":       "***",
		"@example.com":     "***",
		"":                 "",
	}
	for in, want := range tests {
		if got := MaskEmail(in); got != want {
			t.Errorf("MaskEmail(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestMaskPhone(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"+919812345678": "+9198******78",
		"+16502530000":  "+1650*****00",
		"12345":         "***",
		"":              "",
	}
	for in, want := range tests {
		if got := MaskPhone(in); got != want {
			t.Errorf("MaskPhone(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestScrub(t *testing.T) {
	t.Parallel()
	got := Scrub("550 <asha.k@example.com> unknown user; also +919812345678")
	if strings.Contains(got, "asha.k@") || strings.Contains(got, "9812345678") {
		t.Fatalf("Scrub left PII in %q", got)
	}
	if !strings.Contains(got, "a***@example.com") || !strings.Contains(got, "78") {
		t.Fatalf("Scrub over-masked: %q", got)
	}
	if got := Scrub("timeout after 30s"); got != "timeout after 30s" {
		t.Fatalf("Scrub changed harmless text: %q", got)
	}
}

func FuzzScrub(f *testing.F) {
	for _, seed := range []string{
		"", "a@b.co", "550 <x@y.example> no", "+919812345678", "a*b@x.com", "\xff@\xfe.com", "1234567 7654321",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := Scrub(s)
		if emailRe.MatchString(out) {
			t.Fatalf("Scrub(%q) = %q still contains an email", s, out)
		}
		if digitsRe.MatchString(out) {
			t.Fatalf("Scrub(%q) = %q still contains a long digit run", s, out)
		}
	})
}

func TestNew_FormatsAndLevel(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := New(&buf, FormatJSON, slog.LevelInfo)
	log.Debug("hidden")
	log.Info("shown", KeyDeliveryID, "d1")
	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, `"delivery_id":"d1"`) {
		t.Fatalf("unexpected JSON output: %s", out)
	}

	buf.Reset()
	New(&buf, FormatText, slog.LevelDebug).Debug("text")
	if !strings.Contains(buf.String(), "msg=text") {
		t.Fatalf("unexpected text output: %s", buf.String())
	}
}
