// Package ids generates identifiers.
//
// Production uses UUIDv7: time-ordered, so inserts land on the right edge of a
// B-tree index instead of splitting random pages, which matters at 1M rows per
// broadcast.
package ids

import (
	"encoding/binary"
	"sync/atomic"

	"github.com/google/uuid"
)

// Gen generates unique IDs.
type Gen interface {
	New() uuid.UUID
}

// V7 generates UUIDv7s.
type V7 struct{}

// New returns a new UUIDv7. It panics only if the system's random source fails,
// which crypto/rand no longer reports as an error.
func (V7) New() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// Seq generates 00000000-0000-7000-8000-000000000001, …-000000000002, … for
// golden files and readable test output. The zero value is ready to use and safe
// for concurrent use.
type Seq struct {
	n atomic.Uint64
}

// New returns the next ID in the sequence.
func (s *Seq) New() uuid.UUID {
	var u uuid.UUID
	binary.BigEndian.PutUint64(u[8:], s.n.Add(1))
	u[6] = 0x70  // version 7
	u[8] |= 0x80 // RFC 4122 variant
	return u
}
