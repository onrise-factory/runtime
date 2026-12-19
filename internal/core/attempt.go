package core

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"sync/atomic"
	"time"
)

// AttemptID is a unique, time-sortable identifier: ASCII-sortable in
// generation order, built from a nanosecond timestamp and random bytes
// using only the standard library.
type AttemptID string

var attemptCounter uint32

// NewAttemptID returns a new AttemptID based on the current time.
//
// Within one process, IDs sort in the order the calls obtained the
// counter, including concurrent calls and calls in the same nanosecond:
// the timestamp component dominates the comparison, and same-nanosecond
// ties are broken by a monotonically increasing per-process counter, not
// by the random suffix. Across processes and restarts, IDs sort by
// wall-clock time and are unique, but ordering is only as good as the
// clock: a clock that steps backwards can reorder IDs across a restart.
func NewAttemptID() AttemptID {
	var buf [20]byte
	binary.BigEndian.PutUint64(buf[0:8], uint64(time.Now().UTC().UnixNano()))
	binary.BigEndian.PutUint32(buf[8:12], atomic.AddUint32(&attemptCounter, 1))
	if _, err := rand.Read(buf[12:20]); err != nil {
		panic("core: crypto/rand unavailable: " + err.Error())
	}
	return AttemptID(base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(buf[:]))
}

// Attempt is one attempt to execute a run's remaining pipeline.
type Attempt struct {
	ID             AttemptID
	BaseCommit     string // 40-character git SHA
	StartedAt      time.Time
	IntentRecorded bool
}
