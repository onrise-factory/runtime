package components

// statusBadgeMeta maps a run state to its icon name (from the Lucide
// sprite) and its human-readable label. An unrecognized state has no icon
// and its label is the raw input string.
func statusBadgeMeta(state string) (icon string, label string) {
	switch state {
	case "queued":
		return "clock", "Queued"
	case "running":
		return "loader", "Running"
	case "waiting_approval":
		return "circle-alert", "Waiting approval"
	case "blocked":
		return "ban", "Blocked"
	case "needs_reconcile":
		return "triangle-alert", "Needs reconcile"
	case "succeeded":
		return "circle-check", "Succeeded"
	case "failed":
		return "circle-x", "Failed"
	case "cancelled":
		return "circle-dot", "Cancelled"
	default:
		return "", state
	}
}
