// Package tracking makes and checks the signed tokens in tracking, click and
// unsubscribe URLs, rewrites email links for click tracking, and holds the
// open pixel. It is pure: no I/O and no HTTP handlers (A14). The handlers live
// in internal/httpapi/tracking.go.
package tracking

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// Purpose separates token types (A16): the purpose byte is part of the MAC
// input, so a token minted for one purpose is a different function of the
// key from every other purpose's, and an open token can't unsubscribe.
type Purpose byte

// Purposes.
const (
	PurposeOpen        Purpose = 'o'
	PurposeClick       Purpose = 'c'
	PurposeUnsubscribe Purpose = 'u'
	PurposePushReceipt Purpose = 'r'
	purposeLink        Purpose = 'l' // LinkSig: (delivery ID, target URL)
)

// KeySize is the length of every signing key.
const KeySize = 32

const (
	version  = 1
	macSize  = 16 // HMAC-SHA256 truncated to 128 bits: forgery is still 2⁻¹²⁸ per try
	tokenLen = 3 + 16 + macSize
)

// strict accepts only the canonical encoding, so each token has exactly one
// spelling (non-zero padding bits would otherwise give one token many).
var strict = base64.RawURLEncoding.Strict()

// ErrBadToken is returned for every invalid token, whatever the reason:
// distinct errors would tell an attacker which part to vary.
var ErrBadToken = errors.New("bad token")

// Signer signs with the active key and verifies with any known key, so keys
// can be rotated without breaking links already in inboxes: add the new key,
// make it active, and drop the old one once its links no longer matter.
type Signer struct {
	keys   map[byte][]byte
	active byte
}

// NewSigner returns a Signer over keys (kid → 32-byte key) that signs with
// keys[active].
func NewSigner(keys map[byte][]byte, active byte) (*Signer, error) {
	if len(keys) == 0 {
		return nil, errors.New("tracking: no keys")
	}
	own := make(map[byte][]byte, len(keys))
	for kid, k := range keys {
		if len(k) != KeySize {
			return nil, fmt.Errorf("tracking: key %d is %d bytes, want %d", kid, len(k), KeySize)
		}
		own[kid] = append([]byte(nil), k...)
	}
	if _, ok := own[active]; !ok {
		return nil, fmt.Errorf("tracking: active key %d is not among the keys", active)
	}
	return &Signer{keys: own, active: active}, nil
}

// Token returns base64url(version ‖ kid ‖ purpose ‖ id ‖ MAC), 35 bytes
// before encoding, where MAC = HMAC-SHA256(key, version ‖ kid ‖ purpose ‖ id)[:16].
func (s *Signer) Token(p Purpose, id uuid.UUID) string {
	b := make([]byte, 0, tokenLen)
	b = append(b, version, s.active, byte(p))
	b = append(b, id[:]...)
	b = append(b, s.mac(s.keys[s.active], b)...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Verify returns the delivery ID in token if it is a valid token for p.
func (s *Signer) Verify(p Purpose, token string) (uuid.UUID, error) {
	if base64.RawURLEncoding.DecodedLen(len(token)) != tokenLen {
		return uuid.Nil, ErrBadToken
	}
	b, err := strict.DecodeString(token)
	if err != nil || len(b) != tokenLen || b[0] != version || Purpose(b[2]) != p {
		return uuid.Nil, ErrBadToken
	}
	key, ok := s.keys[b[1]]
	if !ok {
		return uuid.Nil, ErrBadToken
	}
	body, mac := b[:tokenLen-macSize], b[tokenLen-macSize:]
	if !hmac.Equal(mac, s.mac(key, body)) { // constant time, unlike bytes.Equal
		return uuid.Nil, ErrBadToken
	}
	id, err := uuid.FromBytes(b[3:19])
	if err != nil {
		return uuid.Nil, ErrBadToken
	}
	return id, nil
}

// LinkSig signs a click target, so /t/c can't be used as an open redirect:
// base64url(kid ‖ HMAC(key, 'l' ‖ id ‖ target)[:16]).
func (s *Signer) LinkSig(id uuid.UUID, target string) string {
	b := append([]byte{s.active}, s.linkMAC(s.keys[s.active], id, target)...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// VerifyLink reports whether sig is LinkSig(id, target) under any known key.
func (s *Signer) VerifyLink(id uuid.UUID, target, sig string) bool {
	b, err := strict.DecodeString(sig)
	if err != nil || len(b) != 1+macSize {
		return false
	}
	key, ok := s.keys[b[0]]
	if !ok {
		return false
	}
	return hmac.Equal(b[1:], s.linkMAC(key, id, target))
}

func (s *Signer) mac(key, msg []byte) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(msg) // hash.Hash.Write never fails
	return h.Sum(nil)[:macSize]
}

func (s *Signer) linkMAC(key []byte, id uuid.UUID, target string) []byte {
	msg := make([]byte, 0, 1+16+len(target))
	msg = append(msg, byte(purposeLink))
	msg = append(msg, id[:]...)
	msg = append(msg, target...)
	return s.mac(key, msg)
}
