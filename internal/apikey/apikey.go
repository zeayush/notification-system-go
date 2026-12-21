// Package apikey generates and hashes API keys.
//
// Keys are 256-bit random values, so they are stored as plain SHA-256: there is
// nothing to brute-force, and a slow hash (bcrypt) on every request would cost
// latency for no security gain. Passwords need slow hashes because they are
// low-entropy; these aren't.
//
// Lookup is by hash, so no secret is ever compared in Go and there is no timing
// side channel to defend.
package apikey

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"strings"
)

// Prefix marks a notification-service key, so leaked keys are recognisable by
// secret scanners and in logs.
const Prefix = "nsk_"

const (
	keyBytes = 32
	// encodedLen is the unpadded base32 length of keyBytes.
	encodedLen = (keyBytes*8 + 4) / 5
	alphabet   = "abcdefghijklmnopqrstuvwxyz234567"
)

// encoding is immutable after construction.
var encoding = base32.NewEncoding(alphabet).WithPadding(base32.NoPadding)

// Generate returns a new key and its hash. The raw key exists only in the return
// value: store the hash, show the key once.
func Generate() (raw string, hash [32]byte) {
	var b [keyBytes]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	raw = Prefix + encoding.EncodeToString(b[:])
	return raw, Hash(raw)
}

// Hash returns the stored form of raw.
func Hash(raw string) [32]byte {
	return sha256.Sum256([]byte(raw))
}

// WellFormed reports whether raw has the shape of a key Generate made. The
// authenticator rejects malformed keys without a database round trip.
func WellFormed(raw string) bool {
	body, ok := strings.CutPrefix(raw, Prefix)
	if !ok || len(body) != encodedLen {
		return false
	}
	for _, r := range body {
		if !strings.ContainsRune(alphabet, r) {
			return false
		}
	}
	return true
}
