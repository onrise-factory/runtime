package components

import "strconv"

// prevDisabled reports whether the previous-page control should be
// disabled: there is no page before the first one.
func prevDisabled(page int) bool {
	return page <= 1
}

// nextDisabled reports whether the next-page control should be disabled:
// there is no page after the last one.
func nextDisabled(page, totalPages int) bool {
	return page >= totalPages
}

// paginationPosition renders the "Page X of Y" text for the position span.
func paginationPosition(page, totalPages int) string {
	return "Page " + strconv.Itoa(page) + " of " + strconv.Itoa(totalPages)
}
