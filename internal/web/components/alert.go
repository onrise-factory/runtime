package components

// AlertProps is Alert's plain-value configuration.
type AlertProps struct {
	Severity string // "warning" or "info" (the default for anything else)
	Message  string
}

// alertIcon maps a severity to its Lucide icon name: "warning" renders
// triangle-alert, anything else (including "info") renders circle-alert.
func alertIcon(severity string) string {
	if severity == "warning" {
		return "triangle-alert"
	}
	return "circle-alert"
}
