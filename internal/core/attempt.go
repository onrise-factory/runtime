package core

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"math"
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

	// attemptObserver, when non-nil, is called with each stamp
	// nextAttemptStamp hands out while it still holds attemptMu, in the
	// exact order calls acquired it. It exists only so tests can confirm
	// NewAttemptID's calls are ordered correctly under concurrency;
	// production code never sets it.
	attemptObserver func(nanos int64, seq uint32, order uint64)
)

// nextAttemptStamp assigns the (nanos, seq) pair for the next AttemptID,
// and an order value recording the sequence in which calls acquired it.
// The whole assignment happens under one lock: nanos never goes backwards
// even if the wall clock does, and seq resets to zero whenever nanos
// advances and otherwise increases — except when seq is already at its
// maximum value, in which case nanos is advanced by one instead of
// letting seq wrap back to zero at the same nanos. If nanos is already
// at its own maximum (math.MaxInt64) when seq is also at its maximum,
// there is no stamp left to advance to without nanos wrapping backwards,
// so nextAttemptStamp panics instead. Short of that panic, two calls
// serialized by the lock always get a (nanos, seq) pair that compares
// greater for the call that acquired the lock later.
func nextAttemptStamp() (nanos int64, seq uint32, order uint64) {
	attemptMu.Lock()
	defer attemptMu.Unlock()

	now := time.Now().UTC().UnixNano()
	switch {
	case now > attemptLastNs:
		attemptLastNs = now
		attemptSeq = 0
	case attemptSeq == math.MaxUint32:
		if attemptLastNs == math.MaxInt64 {
			panic("core: attempt ID stamp space exhausted: timestamp already at math.MaxInt64 ns and sequence already at math.MaxUint32")
		}
		attemptLastNs++
		attemptSeq = 0
	default:
		attemptSeq++
	}
	attemptOrder++
	if attemptObserver != nil {
		attemptObserver(attemptLastNs, attemptSeq, attemptOrder)
	}
	return attemptLastNs, attemptSeq, attemptOrder
}

// encodeAttemptID builds the 20-byte AttemptID encoding from a (nanos,
// seq) pair plus fresh random bytes: nanos (8 bytes, big-endian), seq (4
// bytes, big-endian), then 8 crypto/rand bytes, through
// base32.HexEncoding (lexicographic order matches byte order, unlike
// standard base32) with padding stripped.
func encodeAttemptID(nanos int64, seq uint32) AttemptID {
	var buf [20]byte
	binary.BigEndian.PutUint64(buf[0:8], uint64(nanos)) //nolint:gosec // UnixNano is non-negative until the year 2262, so this conversion preserves order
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
// does) and the sequence resetting whenever the clock advances. If the
// sequence would otherwise wrap at an unchanging timestamp, the
// timestamp component is advanced by one nanosecond instead, so the
// sequence never wraps back to a value that would sort before it.
// Whichever call acquires that lock first, including under concurrent
// calls, calls in the same nanosecond, and a sequence that would
// otherwise overflow, returns an ID that sorts strictly before every
// later ID — for every ID NewAttemptID actually returns, with no
// exception. It panics instead of returning an ID once the stamp space
// is exhausted (the timestamp already at math.MaxInt64 nanoseconds and
// the sequence already at math.MaxUint32), which can only happen once
// the timestamp component has reached the int64 nanosecond limit
// (around the year 2262), whether through the wall clock or through
// sequence overflow advancing it. Across process
// restarts, ordering is only as good as the wall clock: a clock that
// steps backwards between restarts can produce an ID that sorts before
// one from the prior process. Every ID NewAttemptID returns, within or
// across processes, is unique.
func NewAttemptID() AttemptID {
	nanos, seq, _ := nextAttemptStamp()
	return encodeAttemptID(nanos, seq)
}

// Attempt is one attempt to execute a run's remaining pipeline.
type Attempt struct {
	ID               AttemptID
	BaseCommit       string // 40-character git SHA
	StartedAt        time.Time
	SandboxStartedAt *time.Time
	IntentRecorded   bool
}
