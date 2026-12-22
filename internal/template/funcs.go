package template

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Funcs returns the template function library. It returns a fresh map on every
// call; the same names are used for text and HTML templates.
//
//	money .amount_paise          ₹8,450.00 (Indian grouping: ₹1,00,000.00)
//	money .amount_paise "Rs "    Rs 8,450.00 (₹ isn't GSM-7: it makes an SMS UCS-2)
//	date "2 Jan 2006" .check_in .user.timezone
//	default "none" .coupon_code
//	upper .code
//	truncate 40 .note
func Funcs() map[string]any {
	return map[string]any{
		"money":    money,
		"date":     date,
		"default":  dflt,
		"upper":    strings.ToUpper,
		"truncate": truncate,
	}
}

// sampleFuncs is Funcs with money and date replaced by versions that accept any
// input and return representative output. Validation renders with placeholder
// strings to estimate lengths, and the real functions would reject them.
func sampleFuncs() map[string]any {
	f := Funcs()
	maps.Copy(f, map[string]any{
		"money": func(_ any, symbol ...string) (string, error) { return money(int64(1_234_567_00), symbol...) },
		"date": func(layout string, _ any, _ ...string) (string, error) {
			return time.Date(2027, time.January, 24, 15, 30, 0, 0, time.UTC).Format(layout), nil
		},
	})
	return f
}

// money formats integer paise as rupees with Indian digit grouping. It accepts
// integers, json.Number and float64 without a fractional part; anything else
// (including 8450.5 paise) is an error, never a rounded amount.
func money(v any, symbol ...string) (string, error) {
	paise, err := toPaise(v)
	if err != nil {
		return "", err
	}
	sym := "₹"
	if len(symbol) > 0 {
		sym = symbol[0]
	}
	sign := ""
	if paise < 0 {
		sign, paise = "-", -paise
	}
	return fmt.Sprintf("%s%s%s.%02d", sign, sym, groupIndian(paise/100), paise%100), nil
}

// maxExactFloat is the largest float64 that holds every smaller integer exactly.
const maxExactFloat = 1 << 53

func toPaise(v any) (int64, error) {
	switch x := v.(type) {
	case int:
		return toPaise(int64(x))
	case int32:
		return int64(x), nil
	case int64:
		if x == math.MinInt64 {
			return 0, fmt.Errorf("money: amount out of range")
		}
		return x, nil
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return 0, fmt.Errorf("money: want integer paise, got %q", x.String())
		}
		return toPaise(n)
	case float64:
		if x != math.Trunc(x) || math.Abs(x) > maxExactFloat {
			return 0, fmt.Errorf("money: want integer paise, got %v", x)
		}
		return int64(x), nil
	}
	return 0, fmt.Errorf("money: want integer paise, got %T", v)
}

// groupIndian formats n ≥ 0 with Indian grouping: the last three digits, then
// groups of two (12,34,567).
func groupIndian(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	head, tail := s[:len(s)-3], s[len(s)-3:]
	var groups []string
	for len(head) > 2 {
		groups = append(groups, head[len(head)-2:])
		head = head[:len(head)-2]
	}
	groups = append(groups, head)
	var b strings.Builder
	for i := len(groups) - 1; i >= 0; i-- {
		b.WriteString(groups[i])
		b.WriteByte(',')
	}
	b.WriteString(tail)
	return b.String()
}

// date formats v with a Go layout. v is a time.Time, an RFC 3339 timestamp or a
// YYYY-MM-DD date. A date-only value is a calendar date, so it is formatted as
// is; a timestamp is converted to tz (usually .user.timezone) when one is given.
func date(layout string, v any, tz ...string) (string, error) {
	var t time.Time
	switch x := v.(type) {
	case time.Time:
		t = x
	case string:
		if d, err := time.Parse(time.DateOnly, x); err == nil {
			return d.Format(layout), nil
		}
		ts, err := time.Parse(time.RFC3339, x)
		if err != nil {
			return "", fmt.Errorf("date: %q is neither YYYY-MM-DD nor RFC 3339", x)
		}
		t = ts
	default:
		return "", fmt.Errorf("date: want a time or a date string, got %T", v)
	}
	if len(tz) > 0 && tz[0] != "" {
		loc, err := time.LoadLocation(tz[0])
		if err != nil {
			return "", fmt.Errorf("date: unknown timezone %q", tz[0])
		}
		t = t.In(loc)
	}
	return t.Format(layout), nil
}

// dflt returns v unless it is nil or a zero value, in which case it returns def.
// Missing optional variables are "" at render time (A20), so this works for them.
func dflt(def, v any) any {
	if v == nil || reflect.ValueOf(v).IsZero() {
		return def
	}
	return v
}

// truncate shortens s to at most n runes, ending in "…" when it cuts.
func truncate(n int, s string) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n-1]) + "…"
}
