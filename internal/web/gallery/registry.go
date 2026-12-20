// Package gallery renders every UI component in internal/web/components for
// manual and automated inspection. It is the only package allowed to import
// both components and static.
package gallery

import (
	"strings"

	"github.com/a-h/templ"

	"github.com/onrise-factory/runtime/internal/web/components"
)

// longCellFixture is AC2's pinned 200-character value: the only cell on
// /g/data whose title is 200 characters long.
var longCellFixture = strings.Repeat("Very long issue title that keeps going ", 6)[:200]

// Entry is one gallery page row: a named example rendered by Render. Name
// carries the component's exported function name as the text before the
// first "/", e.g. "StatusBadge/queued" registers the StatusBadge function
// for AC2's coverage check.
type Entry struct {
	Group  string
	Name   string
	Render func() templ.Component
}

// Entries is the gallery's hand-written, explicit registry: every exported
// component function must have at least one row here.
var Entries = []Entry{
	{Group: "layout", Name: "AppShell", Render: func() templ.Component {
		return components.AppShell(components.AppShellProps{
			Title: "ONRISE",
			NavItems: []components.NavItem{
				{Label: "Runs", Icon: "list-checks", Href: "/runs"},
				{Label: "Repositories", Icon: "layers", Href: "/repos"},
			},
			NavSection: components.NavSection{
				Label: "Settings",
				Icon:  "settings",
				Items: []components.NavItem{
					{Label: "General", Icon: "settings", Href: "/settings/general"},
					{Label: "Approvals", Icon: "list-checks", Href: "/settings/approvals"},
				},
			},
			SidebarCollapsed: false,
			Content:          "Page content goes here.",
		})
	}},
	{Group: "layout", Name: "Head", Render: func() templ.Component {
		return components.Head(components.HeadProps{Title: "ONRISE"})
	}},
	{Group: "layout", Name: "Button", Render: func() templ.Component {
		return components.Button("Save", "primary")
	}},
	{Group: "layout", Name: "PageHeader", Render: func() templ.Component {
		return components.PageHeader("Runs", "All runs across every repository.")
	}},
	{Group: "layout", Name: "Sidebar", Render: func() templ.Component {
		return components.Sidebar(
			[]components.NavItem{
				{Label: "Runs", Icon: "list-checks", Href: "/runs"},
				{Label: "Repositories", Icon: "layers", Href: "/repos"},
			},
			components.NavSection{
				Label: "Settings",
				Icon:  "settings",
				Items: []components.NavItem{
					{Label: "General", Icon: "settings", Href: "/settings/general"},
					{Label: "Approvals", Icon: "list-checks", Href: "/settings/approvals"},
				},
			},
			false,
		)
	}},
	{Group: "status", Name: "StatusBadge/queued", Render: func() templ.Component {
		return components.StatusBadge("queued")
	}},
	{Group: "status", Name: "StatusBadge/running", Render: func() templ.Component {
		return components.StatusBadge("running")
	}},
	{Group: "status", Name: "StatusBadge/waiting_approval", Render: func() templ.Component {
		return components.StatusBadge("waiting_approval")
	}},
	{Group: "status", Name: "StatusBadge/blocked", Render: func() templ.Component {
		return components.StatusBadge("blocked")
	}},
	{Group: "status", Name: "StatusBadge/needs_reconcile", Render: func() templ.Component {
		return components.StatusBadge("needs_reconcile")
	}},
	{Group: "status", Name: "StatusBadge/succeeded", Render: func() templ.Component {
		return components.StatusBadge("succeeded")
	}},
	{Group: "status", Name: "StatusBadge/failed", Render: func() templ.Component {
		return components.StatusBadge("failed")
	}},
	{Group: "status", Name: "StatusBadge/cancelled", Render: func() templ.Component {
		return components.StatusBadge("cancelled")
	}},
	{Group: "status", Name: "StatusBadge/mystery_state", Render: func() templ.Component {
		return components.StatusBadge("mystery_state")
	}},
	// The "data" group's order matches verification.md's pinned observable
	// contract for GET /g/data: DataTable, Pagination, FilterBar,
	// EmptyState, ErrorState.
	{Group: "data", Name: "DataTable/normal", Render: func() templ.Component {
		return components.DataTable(
			[]string{"Issue", "State", "Factory"},
			[][]string{
				{"#61", "running", "onrise"},
				{"#62", "queued", "onrise"},
				{"#63", "succeeded", "onrise"},
			},
		)
	}},
	{Group: "data", Name: "DataTable/long-cell", Render: func() templ.Component {
		return components.DataTable(
			[]string{"Issue", "Title", "Factory"},
			[][]string{
				{"#64", longCellFixture, "onrise"},
			},
		)
	}},
	{Group: "data", Name: "Pagination/first", Render: func() templ.Component {
		return components.Pagination(1, 5)
	}},
	{Group: "data", Name: "Pagination/middle", Render: func() templ.Component {
		return components.Pagination(3, 5)
	}},
	{Group: "data", Name: "Pagination/last", Render: func() templ.Component {
		return components.Pagination(5, 5)
	}},
	{Group: "data", Name: "FilterBar/empty", Render: func() templ.Component {
		return components.FilterBar(filterBarSelects(""), "")
	}},
	{Group: "data", Name: "FilterBar/with-values", Render: func() templ.Component {
		return components.FilterBar(filterBarSelects("running"), "retry issue")
	}},
	{Group: "data", Name: "EmptyState/no-runs-yet", Render: func() templ.Component {
		return components.EmptyState("list-checks", "No runs yet", "Runs you start will show up here.")
	}},
	{Group: "data", Name: "EmptyState/page-failed-to-load", Render: func() templ.Component {
		return components.EmptyState("triangle-alert", "Page failed to load", "Something went wrong while loading this page. Try refreshing.")
	}},
	{Group: "data", Name: "ErrorState/github-unreachable", Render: func() templ.Component {
		return components.ErrorState("triangle-alert", "GitHub unreachable", "We could not reach GitHub. Check your connection and try again.")
	}},
	{Group: "run-detail", Name: "Alert/info", Render: func() templ.Component {
		return components.Alert(components.AlertProps{Severity: "info", Message: "Deployment succeeded."})
	}},
	{Group: "run-detail", Name: "Alert/warning", Render: func() templ.Component {
		return components.Alert(components.AlertProps{Severity: "warning", Message: "Disk usage is high."})
	}},
	{Group: "run-detail", Name: "CostBar/quarter", Render: func() templ.Component {
		return components.CostBar(components.CostBarProps{Label: "Run cost", Value: 25, Max: 100})
	}},
	{Group: "run-detail", Name: "CostBar/full", Render: func() templ.Component {
		return components.CostBar(components.CostBarProps{Label: "Run cost", Value: 100, Max: 100})
	}},
	{Group: "run-detail", Name: "StageTimeline", Render: func() templ.Component {
		return components.StageTimeline(components.StageTimelineProps{Stages: []components.Stage{
			{Name: "Plan", State: "succeeded"},
			{Name: "Build", State: "running"},
			{Name: "Review", State: "waiting_approval"},
			{Name: "Security scan", State: "blocked"},
			{Name: "Reconcile", State: "needs_reconcile"},
			{Name: "Deploy", State: "failed"},
		}})
	}},
	{Group: "run-detail", Name: "Tabs", Render: func() templ.Component {
		return components.Tabs(components.TabsProps{ID: "run-tabs", Tabs: []components.Tab{
			{ID: "logs", Label: "Logs", Body: "Log output goes here."},
			{ID: "cost", Label: "Cost", Body: "Cost breakdown goes here."},
			{ID: "gates", Label: "Gates", Body: "Approval gates go here."},
		}})
	}},
	{Group: "actions", Name: "Dialog", Render: func() templ.Component {
		return dialogDemo(components.DialogProps{
			ID:           "demo-reject",
			Title:        "Reject run?",
			Body:         "This cannot be undone.",
			ConfirmLabel: "Reject",
			CancelLabel:  "Cancel",
		}, "Open dialog")
	}},
	{Group: "actions", Name: "GateCard", Render: func() templ.Component {
		return components.GateCard(components.GateCardProps{
			RunID:        "123",
			ApproveLabel: "Approve",
			RejectLabel:  "Reject",
		})
	}},
	{Group: "run-detail", Name: "TranscriptTail", Render: func() templ.Component {
		return components.TranscriptTail(components.TranscriptTailProps{Lines: transcriptTailFixture()})
	}},
}

// filterBarSelects returns the FilterBar/empty and FilterBar/with-values
// fixtures' State/Factory selects, with State's Selected set to
// stateSelected.
func filterBarSelects(stateSelected string) []components.FilterSelect {
	return []components.FilterSelect{
		{
			Name:  "state",
			Label: "State",
			Options: []components.FilterOption{
				{Value: "", Label: "All states"},
				{Value: "running", Label: "Running"},
				{Value: "failed", Label: "Failed"},
			},
			Selected: stateSelected,
		},
		{
			Name:  "factory",
			Label: "Factory",
			Options: []components.FilterOption{
				{Value: "", Label: "All factories"},
				{Value: "onrise", Label: "ONRISE"},
			},
			Selected: "",
		},
	}
}
