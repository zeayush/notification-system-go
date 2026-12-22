package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateUserID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"guest_42", "a", "x.y:z-1", strings.Repeat("a", 128)} {
		if err := ValidateUserID("id", id); err != nil {
			t.Errorf("%q: %v", id, err)
		}
	}
	for _, id := range []string{"", "guest 42", "a/b", "é", strings.Repeat("a", 129)} {
		var ve *ValidationError
		if err := ValidateUserID("to.user_id", id); !errors.As(err, &ve) || ve.Field != "to.user_id" {
			t.Errorf("%q: %v; want a ValidationError on the given field", id, err)
		}
	}
}

func TestValidEmail(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"asha@example.com", "a.b+c@sub.example.co.in"} {
		if !ValidEmail(s) {
			t.Errorf("%q rejected", s)
		}
	}
	long := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 186) + ".com" // 255 bytes
	for _, s := range []string{"", "asha", "Asha <asha@example.com>", " asha@example.com", "asha@example.com (x)", long} {
		if ValidEmail(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestValidLocale(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"en", "hi", "en-IN", "zh-Hant-TW", "fil"} {
		if !ValidLocale(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range []string{"", "e", "english", "en_IN", "en-", "../etc", "en-" + strings.Repeat("a", 40)} {
		if ValidLocale(s) {
			t.Errorf("%q accepted", s)
		}
	}
}
