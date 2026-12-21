package apikey_test

import (
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/apikey"
)

func TestGenerate(t *testing.T) {
	t.Parallel()
	raw, hash := apikey.Generate()
	if !strings.HasPrefix(raw, apikey.Prefix) {
		t.Fatalf("key %q lacks the prefix", raw)
	}
	if !apikey.WellFormed(raw) {
		t.Fatalf("Generate() made a key WellFormed rejects: %q", raw)
	}
	if apikey.Hash(raw) != hash {
		t.Fatal("Generate() hash != Hash(raw)")
	}
	other, _ := apikey.Generate()
	if other == raw {
		t.Fatal("two keys are equal")
	}
}

func TestWellFormed_Rejects(t *testing.T) {
	t.Parallel()
	raw, _ := apikey.Generate()
	for name, bad := range map[string]string{
		"empty":          "",
		"no prefix":      strings.TrimPrefix(raw, apikey.Prefix),
		"wrong prefix":   "sk_" + strings.TrimPrefix(raw, apikey.Prefix),
		"too short":      raw[:len(raw)-1],
		"too long":       raw + "a",
		"upper case":     apikey.Prefix + strings.ToUpper(strings.TrimPrefix(raw, apikey.Prefix)),
		"bad characters": raw[:len(raw)-1] + "1",
	} {
		if apikey.WellFormed(bad) {
			t.Errorf("%s: WellFormed(%q) = true", name, bad)
		}
	}
}
