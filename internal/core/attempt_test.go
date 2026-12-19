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

func TestNewAttemptID_ConcurrentDistinctAndOrdered(t *testing.T) {
	const goroutines = 50
	const perGoroutine = 20

	results := make([][]AttemptID, goroutines)
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			ids := make([]AttemptID, perGoroutine)
			for i := range ids {
				ids[i] = NewAttemptID()
			}
			results[g] = ids
		}(g)
	}
	wg.Wait()

	all := make(map[AttemptID]bool, goroutines*perGoroutine)
	for _, ids := range results {
		for _, id := range ids {
			if all[id] {
				t.Fatalf("NewAttemptID() produced duplicate ID %q under concurrent generation", id)
			}
			all[id] = true
		}
		if !sort.SliceIsSorted(ids, func(i, j int) bool { return ids[i] < ids[j] }) {
			t.Fatalf("one goroutine's generated AttemptIDs are not sorted in generation order: %v", ids)
		}
	}
}
