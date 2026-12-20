package core

import (
	"encoding/base32"
	"encoding/binary"
	"math"
	"sort"
	"sync"
	"testing"
)

func TestNewAttemptID_DistinctAndOrdered(t *testing.T) {
	const n = 500
	ids := make([]AttemptID, n)
	for i := range ids {
		ids[i] = NewAttemptID()
	}

	seen := make(map[AttemptID]bool, n)
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("NewAttemptID() produced duplicate ID %q", id)
		}
		seen[id] = true
	}

	if !sort.SliceIsSorted(ids, func(i, j int) bool { return ids[i] < ids[j] }) {
		t.Fatalf("generated AttemptIDs are not sorted in generation order: %v", ids)
	}
}

// decodeAttemptStamp recovers the (nanos, seq) pair encoded in id's first
// twelve bytes, for tests that need to match a returned AttemptID back to
// the stamp that produced it.
func decodeAttemptStamp(t *testing.T, id AttemptID) (nanos int64, seq uint32) {
	t.Helper()
	raw, err := base32.HexEncoding.WithPadding(base32.NoPadding).DecodeString(string(id))
	if err != nil {
		t.Fatalf("decode AttemptID %q: %v", id, err)
	}
	if len(raw) < 12 {
		t.Fatalf("decoded AttemptID %q is only %d bytes, want at least 12", id, len(raw))
	}
	return int64(binary.BigEndian.Uint64(raw[0:8])), binary.BigEndian.Uint32(raw[8:12]) //nolint:gosec // reverses encodeAttemptID's own uint64(nanos); UnixNano is non-negative until the year 2262
}

// TestNewAttemptID_ConcurrentOrderMatchesAcquisitionOrder calls the public
// NewAttemptID from many goroutines, and separately records each stamp's
// true acquisition order (the order value handed out while nextAttemptStamp
// still holds its lock, via attemptObserver). It then decodes each
// returned AttemptID back to its (nanos, seq) stamp to find its recorded
// order, and checks that sorting the actual returned IDs by that order
// yields a strictly increasing, duplicate-free sequence — proving
// NewAttemptID's own output sorts in the order calls obtained it, even
// when generated concurrently.
func TestNewAttemptID_ConcurrentOrderMatchesAcquisitionOrder(t *testing.T) {
	const goroutines = 50
	const perGoroutine = 20
	const total = goroutines * perGoroutine

	type stampKey struct {
		nanos int64
		seq   uint32
	}

	var obsMu sync.Mutex
	orderByStamp := make(map[stampKey]uint64, total)

	attemptMu.Lock()
	prevObserver := attemptObserver
	attemptObserver = func(nanos int64, seq uint32, order uint64) {
		obsMu.Lock()
		orderByStamp[stampKey{nanos, seq}] = order
		obsMu.Unlock()
	}
	attemptMu.Unlock()
	defer func() {
		attemptMu.Lock()
		attemptObserver = prevObserver
		attemptMu.Unlock()
	}()

	idsCh := make(chan AttemptID, total)
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				idsCh <- NewAttemptID()
			}
		}()
	}
	wg.Wait()
	close(idsCh)

	type stamped struct {
		order uint64
		id    AttemptID
	}
	all := make([]stamped, 0, total)
	for id := range idsCh {
		nanos, seq := decodeAttemptStamp(t, id)
		obsMu.Lock()
		order, ok := orderByStamp[stampKey{nanos, seq}]
		obsMu.Unlock()
		if !ok {
			t.Fatalf("AttemptID %q decoded to (nanos=%d, seq=%d) with no matching recorded acquisition order", id, nanos, seq)
		}
		all = append(all, stamped{order: order, id: id})
	}

	sort.Slice(all, func(i, j int) bool { return all[i].order < all[j].order })

	seen := make(map[AttemptID]bool, len(all))
	for i, s := range all {
		if seen[s.id] {
			t.Fatalf("stamp with acquisition order %d produced duplicate ID %q", s.order, s.id)
		}
		seen[s.id] = true
		if i > 0 && all[i-1].id >= s.id {
			t.Fatalf("AttemptID %q (order %d) does not sort before AttemptID %q (order %d), though it was obtained first",
				all[i-1].id, all[i-1].order, s.id, s.order)
		}
	}
}

// TestNextAttemptStamp_SequenceOverflowAdvancesTimestamp pins the package's
// internal clock state at the maximum sequence value and drives the real
// overflow path through nextAttemptStamp (the exact function NewAttemptID
// calls), without any sleep or timing assertion. It asserts the next stamp
// advances the timestamp component by one nanosecond and resets the
// sequence, rather than wrapping the sequence back to zero at the same
// timestamp — which would sort before the stamp it follows.
func TestNextAttemptStamp_SequenceOverflowAdvancesTimestamp(t *testing.T) {
	const pinnedNanos = math.MaxInt64 - 1000 // far beyond any real wall-clock reading

	attemptMu.Lock()
	savedLastNs, savedSeq, savedOrder := attemptLastNs, attemptSeq, attemptOrder
	attemptLastNs = pinnedNanos
	attemptSeq = math.MaxUint32
	attemptMu.Unlock()
	defer func() {
		attemptMu.Lock()
		attemptLastNs, attemptSeq, attemptOrder = savedLastNs, savedSeq, savedOrder
		attemptMu.Unlock()
	}()

	previousID := encodeAttemptID(pinnedNanos, math.MaxUint32)

	nanos, seq, _ := nextAttemptStamp()
	if nanos != pinnedNanos+1 {
		t.Fatalf("nextAttemptStamp() after sequence overflow returned nanos=%d, want %d (the pinned timestamp advanced by one)", nanos, pinnedNanos+1)
	}
	if seq != 0 {
		t.Fatalf("nextAttemptStamp() after sequence overflow returned seq=%d, want 0", seq)
	}

	nextID := encodeAttemptID(nanos, seq)
	if nextID <= previousID {
		t.Fatalf("AttemptID after sequence overflow (%q) does not sort after the stamp it follows (%q)", nextID, previousID)
	}
}

// TestNextAttemptStamp_LastValidAdvanceSortsAfterPredecessor pins the
// package's internal clock state one nanosecond short of the int64 limit,
// with the sequence at its maximum: the last stamp nextAttemptStamp can
// still advance to without exhausting the stamp space. It asserts that
// advance still lands on math.MaxInt64 with seq reset to 0, and that the
// resulting ID still sorts after the one it follows.
func TestNextAttemptStamp_LastValidAdvanceSortsAfterPredecessor(t *testing.T) {
	const pinnedNanos = math.MaxInt64 - 1

	attemptMu.Lock()
	savedLastNs, savedSeq, savedOrder := attemptLastNs, attemptSeq, attemptOrder
	attemptLastNs = pinnedNanos
	attemptSeq = math.MaxUint32
	attemptMu.Unlock()
	defer func() {
		attemptMu.Lock()
		attemptLastNs, attemptSeq, attemptOrder = savedLastNs, savedSeq, savedOrder
		attemptMu.Unlock()
	}()

	previousID := encodeAttemptID(pinnedNanos, math.MaxUint32)

	nanos, seq, _ := nextAttemptStamp()
	if nanos != math.MaxInt64 {
		t.Fatalf("nextAttemptStamp() at the last valid advance returned nanos=%d, want %d (math.MaxInt64)", nanos, int64(math.MaxInt64))
	}
	if seq != 0 {
		t.Fatalf("nextAttemptStamp() at the last valid advance returned seq=%d, want 0", seq)
	}

	nextID := encodeAttemptID(nanos, seq)
	if nextID <= previousID {
		t.Fatalf("AttemptID at the last valid advance (%q) does not sort after the stamp it follows (%q)", nextID, previousID)
	}
}

// TestNextAttemptStamp_PanicsAtStampSpaceExhaustion pins the package's
// internal clock state at the exact point where the timestamp is already
// at math.MaxInt64 and the sequence is already at math.MaxUint32: there is
// no stamp left to advance to without the timestamp wrapping backwards. It
// asserts nextAttemptStamp panics instead of producing a stamp that would
// sort before its predecessor.
func TestNextAttemptStamp_PanicsAtStampSpaceExhaustion(t *testing.T) {
	attemptMu.Lock()
	savedLastNs, savedSeq, savedOrder := attemptLastNs, attemptSeq, attemptOrder
	attemptLastNs = math.MaxInt64
	attemptSeq = math.MaxUint32
	attemptMu.Unlock()
	defer func() {
		attemptMu.Lock()
		attemptLastNs, attemptSeq, attemptOrder = savedLastNs, savedSeq, savedOrder
		attemptMu.Unlock()
	}()

	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("nextAttemptStamp() did not panic when the stamp space is exhausted (timestamp at math.MaxInt64, sequence at math.MaxUint32)")
			}
		}()
		nextAttemptStamp()
	}()
}
