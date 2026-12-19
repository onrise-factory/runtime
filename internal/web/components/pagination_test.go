package components

import (
	"strconv"
	"strings"
	"testing"
)

func TestPagination_DisablesPrevAndNextAtBounds(t *testing.T) {
	cases := []struct {
		name         string
		page         int
		totalPages   int
		prevDisabled bool
		nextDisabled bool
	}{
		{"first page", 1, 5, true, false},
		{"last page", 5, 5, false, true},
		{"middle page", 3, 5, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(t, Pagination(tc.page, tc.totalPages))

			if !strings.Contains(got, `class="pagination-footer"`) {
				t.Errorf("Pagination(%d,%d): missing pagination-footer class, got: %s", tc.page, tc.totalPages, got)
			}
			if !strings.Contains(got, `aria-label="Pagination"`) {
				t.Errorf("Pagination(%d,%d): missing aria-label, got: %s", tc.page, tc.totalPages, got)
			}

			prevHasDisabled := hasDisabledButton(got, "pagination-prev")
			if prevHasDisabled != tc.prevDisabled {
				t.Errorf("Pagination(%d,%d): prev disabled = %v, want %v, got: %s", tc.page, tc.totalPages, prevHasDisabled, tc.prevDisabled, got)
			}
			nextHasDisabled := hasDisabledButton(got, "pagination-next")
			if nextHasDisabled != tc.nextDisabled {
				t.Errorf("Pagination(%d,%d): next disabled = %v, want %v, got: %s", tc.page, tc.totalPages, nextHasDisabled, tc.nextDisabled, got)
			}

			wantPosition := "Page " + strconv.Itoa(tc.page) + " of " + strconv.Itoa(tc.totalPages)
			if !strings.Contains(got, wantPosition) {
				t.Errorf("Pagination(%d,%d): missing position text %q, got: %s", tc.page, tc.totalPages, wantPosition, got)
			}
		})
	}
}

// hasDisabledButton reports whether the <button> whose class attribute
// contains class also carries the disabled attribute, within the first
// ~200 characters following the class match.
func hasDisabledButton(html, class string) bool {
	idx := strings.Index(html, `class="`+class+`"`)
	if idx == -1 {
		return false
	}
	end := idx + 200
	if end > len(html) {
		end = len(html)
	}
	closeIdx := strings.Index(html[idx:end], ">")
	if closeIdx == -1 {
		return false
	}
	tag := html[idx : idx+closeIdx]
	return strings.Contains(tag, "disabled")
}
