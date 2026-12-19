package components

// NavItem is one flat sidebar navigation link.
type NavItem struct {
	Label string
	Icon  string
	Href  string
}

// NavSection is one collapsible group of nav items, rendered as a
// <details>/<summary> disclosure.
type NavSection struct {
	Label string
	Icon  string
	Items []NavItem
}

func sidebarCollapsedAttr(collapsed bool) string {
	if collapsed {
		return "true"
	}
	return "false"
}

func sidebarToggleLabel(collapsed bool) string {
	if collapsed {
		return "Expand sidebar"
	}
	return "Collapse sidebar"
}

func iconHref(name string) string {
	return "/static/vendor/lucide/icons.svg#icon-" + name
}
