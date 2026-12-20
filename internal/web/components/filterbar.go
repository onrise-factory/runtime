package components

// FilterOption is one choice in a FilterSelect's dropdown.
type FilterOption struct {
	Value string
	Label string
}

// FilterSelect is one labelled dropdown filter in a FilterBar. Selected
// matches an Option's Value; an empty Selected leaves the dropdown on its
// first option.
type FilterSelect struct {
	Name     string
	Label    string
	Options  []FilterOption
	Selected string
}
