package core

import (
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

// TestNewAttemptID_ConcurrentOrderMatchesAcquisitionOrder calls the same
// lock-protected stamp assignment NewAttemptID uses, from many goroutines,
// and records each result's true acquisition order (the order value handed
// out inside that same critical section). It then checks that sorting the
// recorded IDs by acquisition order yields a strictly increasing,
// duplicate-free sequence — proving IDs sort in the order calls obtained
// them even when generated concurrently.
func TestNewAttemptID_ConcurrentOrderMatchesAcquisitionOrder(t *testing.T) {
	const goroutines = 50
	const perGoroutine = 20
	const total = goroutines * perGoroutine

	type stamped struct {
		order uint64
		id    AttemptID
	}

	results := make(chan stamped, total)
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				nanos, seq, order := nextAttemptStamp()
				results <- stamped{order: order, id: encodeAttemptID(nanos, seq)}
			}
		}()
	}
	wg.Wait()
	close(results)

	all := make([]stamped, 0, total)
	for s := range results {
		all = append(all, s)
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
