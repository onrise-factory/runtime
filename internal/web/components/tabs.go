package components

// Tab is one tab in a Tabs set: its id (scoped under the Tabs instance's
// own id), label and panel body.
type Tab struct {
	ID, Label, Body string
}

// TabsProps is Tabs' plain-value configuration. ID scopes this
// instance's element ids, so more than one Tabs set can appear on one
// page.
type TabsProps struct {
	ID   string
	Tabs []Tab
}

// tabIndexAttr returns the roving-tabindex value for a tab: "0" when
// selected, "-1" otherwise, so Tab enters/leaves the tablist exactly
// once.
func tabIndexAttr(selected bool) string {
	if selected {
		return "0"
	}
	return "-1"
}
