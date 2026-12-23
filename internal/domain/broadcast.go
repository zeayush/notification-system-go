package domain

import (
	"time"

	"github.com/google/uuid"
)

// Chunk is one slice of a broadcast's audience: the matching users whose
// users.seq lies in [StartSeq, EndSeq], at most the planner's chunk size (A4).
type Chunk struct {
	No       int
	StartSeq int64
	EndSeq   int64
}

// ChunkRef names one chunk of one broadcast.
type ChunkRef struct {
	NotificationID uuid.UUID
	ChunkNo        int
}

// ChunkRecipient is one user of a chunk with what internal/prefs needs to
// decide their channels. State.Enabled is already the effective value
// (override, else category default), as for a transactional send.
type ChunkRecipient struct {
	UserID string
	State  RecipientState
}

// ChunkCommit is the result of committing a chunk's deliveries (A4, A7).
type ChunkCommit struct {
	// Pending are the chunk's PENDING deliveries, to write to their streams.
	// Empty when Skipped.
	Pending []QueuedRef
	// Created is how many rows this call inserted (0 on a re-run).
	Created int
	// Skipped: the chunk was already ENQUEUED, or the broadcast is being
	// cancelled. Nothing to enqueue; just ack.
	Skipped bool
}

// BroadcastProgress is GET /v1/broadcasts/{id}.
type BroadcastProgress struct {
	Status      NotificationStatus
	ChunksTotal int
	ChunksDone  int // ENQUEUED
	ByStatus    map[Status]int64
	CreatedAt   time.Time
}

// Finalised counts one finaliser pass's state changes.
type Finalised struct {
	Dispatched int64 // FANNING_OUT → DISPATCHED (fallback for a lost last FinishChunk)
	Completed  int64 // DISPATCHED → COMPLETED
}
