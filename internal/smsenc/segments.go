// Package smsenc counts SMS segments the way carriers bill them (GSM 03.38).
//
// It is a pure leaf package (A14), so the template preview can warn about
// segment counts without importing an SMS provider.
package smsenc

import "strings"

// Encoding is the character set a message is sent in.
type Encoding uint8

// Encodings. One character outside GSM-7 switches the whole message to UCS-2,
// which more than halves the characters per segment.
const (
	GSM7 Encoding = iota
	UCS2
)

// String returns "gsm7" or "ucs2", the names the API reports.
func (e Encoding) String() string {
	if e == UCS2 {
		return "ucs2"
	}
	return "gsm7"
}

// Segment capacities, in units of the encoding (septets or UTF-16 code units).
// A multi-part message loses room in each part to the concatenation header.
const (
	gsmSingle = 160
	gsmPart   = 153
	ucsSingle = 70
	ucsPart   = 67
)

// gsmBasicNonASCII is the non-ASCII part of the GSM 03.38 basic character set.
var gsmBasicNonASCII = map[rune]bool{
	'£': true, '¥': true, 'è': true, 'é': true, 'ù': true, 'ì': true, 'ò': true, 'Ç': true,
	'Ø': true, 'ø': true, 'Å': true, 'å': true, 'Δ': true, 'Φ': true, 'Γ': true, 'Λ': true,
	'Ω': true, 'Π': true, 'Ψ': true, 'Σ': true, 'Θ': true, 'Ξ': true, 'Æ': true, 'æ': true,
	'ß': true, 'É': true, '¤': true, '¡': true, 'Ä': true, 'Ö': true, 'Ñ': true, 'Ü': true,
	'§': true, '¿': true, 'ä': true, 'ö': true, 'ñ': true, 'ü': true, 'à': true,
}

// gsmExtension characters cost two septets: an escape plus the character.
const gsmExtension = "^{}\\[~]|€\f"

// gsmNotBasicASCII are the printable ASCII characters missing from the basic set.
const gsmNotBasicASCII = "`" + "^{}\\[~]|"

func isGSMBasic(r rune) bool {
	switch {
	case r == '\n' || r == '\r':
		return true
	case r >= 0x20 && r < 0x7f:
		return !strings.ContainsRune(gsmNotBasicASCII, r)
	}
	return gsmBasicNonASCII[r]
}

func isGSMExtension(r rune) bool { return strings.ContainsRune(gsmExtension, r) }

// Count reports the encoding s needs, its length in that encoding's units
// (septets for GSM-7, UTF-16 code units for UCS-2), and the number of segments.
// An empty message has zero segments. Invalid UTF-8 decodes to U+FFFD and
// therefore forces UCS-2.
//
// Multi-part counting is not ceil(units / 153): an escape pair can't be split
// across parts, and neither can a UTF-16 surrogate pair (emoji), so a new part
// starts whenever the next character doesn't fit whole.
func Count(s string) (enc Encoding, units, segments int) {
	if s == "" {
		return GSM7, 0, 0
	}
	for _, r := range s {
		if !isGSMBasic(r) && !isGSMExtension(r) {
			enc = UCS2
			break
		}
	}
	cost := func(r rune) int {
		if enc == GSM7 {
			if isGSMExtension(r) {
				return 2
			}
			return 1
		}
		if r > 0xFFFF {
			return 2 // surrogate pair
		}
		return 1
	}

	for _, r := range s {
		units += cost(r)
	}
	single, part := gsmSingle, gsmPart
	if enc == UCS2 {
		single, part = ucsSingle, ucsPart
	}
	if units <= single {
		return enc, units, 1
	}

	segments, used := 1, 0
	for _, r := range s {
		c := cost(r)
		if used+c > part {
			segments++
			used = 0
		}
		used += c
	}
	return enc, units, segments
}
