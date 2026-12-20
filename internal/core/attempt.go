package core

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"sync"
	"time"
)

// AttemptID is a unique, time-sortable identifier: ASCII-sortable in
// generation order, built from a nanosecond timestamp and random bytes
// using only the standard library.
type AttemptID string

var (
	attemptMu     sync.Mutex
	attemptLastNs int64
	attemptSeq    uint32
	attemptOrder  uint64
)

// nextAttemptStamp assigns the (nanos, seq) pair for the next AttemptID,
// and an order value recording the sequence in which calls acquired it.
// The whole assignment happens under one lock: nanos never goes backwards
// even if the wall clock does, and seq resets to zero whenever nanos
// advances and otherwise increases, so two calls serialized by the lock
// always get a (nanos, seq) pair that compares greater for the call that
// acquired the lock later.
func nextAttemptStamp() (nanos int64, seq uint32, order uint64) {
	attemptMu.Lock()
	defer attemptMu.Unlock()

	now := time.Now().UTC().UnixNano()
	if now <= attemptLastNs {
		attemptSeq++
	} else {
		attemptLastNs = now
		attemptSeq = 0
	}
	attemptOrder++
	return attemptLastNs, attemptSeq, attemptOrder
}

// encodeAttemptID builds the 20-byte AttemptID encoding from a (nanos,
// seq) pair plus fresh random bytes: nanos (8 bytes, big-endian), seq (4
// bytes, big-endian), then 8 crypto/rand bytes, through
// base32.HexEncoding (lexicographic order matches byte order, unlike
// standard base32) with padding stripped.
func encodeAttemptID(nanos int64, seq uint32) AttemptID {
	var buf [20]byte
	binary.BigEndian.PutUint64(buf[0:8], uint64(nanos)) //nolint:gosec // nanos is a nanosecond timestamp; the bit pattern, not the numeric value, is what must sort correctly
	binary.BigEndian.PutUint32(buf[8:12], seq)
	if _, err := rand.Read(buf[12:20]); err != nil {
		panic("core: crypto/rand unavailable: " + err.Error())
	}
	return AttemptID(base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(buf[:]))
}

// NewAttemptID returns a new AttemptID based on the current time.
//
// Within one process, calls are totally ordered: the timestamp and a
// tie-breaking sequence are assigned together under one lock, with the
// timestamp component never going backwards (even if the wall clock
// does) and the sequence resetting whenever the clock advances. So
// whichever call acquires that lock first, including under concurrent
// calls and calls in the same nanosecond, returns an ID that sorts
// strictly before every ID obtained later in the same process. Across
// process restarts, ordering is only as good as the wall clock: a
// clock that steps backwards between restarts can produce an ID that
// sorts before one from the prior process. In every case — within or
// across processes — the returned ID is unique.
func NewAttemptID() AttemptID {
	nanos, seq, _ := nextAttemptStamp()
	return encodeAttemptID(nanos, seq)
}

// Attempt is one attempt to execute a run's remaining pipeline.
type Attempt struct {
	ID             AttemptID
	BaseCommit     string // 40-character git SHA
	StartedAt      time.Time
	IntentRecorded bool
}
