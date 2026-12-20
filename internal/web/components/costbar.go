package components

import (
	"fmt"
	"strconv"
)

// CostBarProps is CostBar's plain-value configuration.
type CostBarProps struct {
	Label      string
	Value, Max float64
}

// formatMeterValue renders a float64 the way a native <meter> element's
// value/max attributes expect: fixed, two decimal places.
func formatMeterValue(v float64) string {
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// formatCost renders a float64 as a dollar amount, e.g. "$12.34".
func formatCost(v float64) string {
	return fmt.Sprintf("$%.2f", v)
}
