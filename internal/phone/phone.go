// Package phone normalises phone numbers to E.164. It is a leaf package (A14) so
// dispatch and the users API can use it without importing an SMS provider.
package phone

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nyaruka/phonenumbers"
)

// ErrInvalid is wrapped by every error Normalize returns.
var ErrInvalid = errors.New("invalid phone number")

// maxInput bounds the work done on hostile input; no real number is this long.
const maxInput = 64

// Normalize returns the E.164 form of raw ("+919812345678"). defaultRegion
// (ISO 3166-1 alpha-2, e.g. "IN") is used when raw has no country code.
// Errors wrap ErrInvalid and never contain the number itself.
func Normalize(raw, defaultRegion string) (e164 string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxInput {
		return "", fmt.Errorf("%w: empty or too long", ErrInvalid)
	}
	// The parser has panicked on odd input in the past. A panic on caller
	// input must be a 422, not a crashed request.
	defer func() {
		if r := recover(); r != nil {
			e164, err = "", fmt.Errorf("%w: unparseable", ErrInvalid)
		}
	}()
	num, err := phonenumbers.Parse(raw, defaultRegion)
	if err != nil {
		return "", fmt.Errorf("%w: unparseable", ErrInvalid)
	}
	if !phonenumbers.IsValidNumber(num) {
		return "", fmt.Errorf("%w: not a valid number", ErrInvalid)
	}
	return phonenumbers.Format(num, phonenumbers.E164), nil
}
