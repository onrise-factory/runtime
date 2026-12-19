package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// statusBadgeRule matches the base .status-badge rule (no [data-state=...]
// clause, group 1 empty) and each .status-badge[data-state="..."] rule.
var statusBadgeRule = regexp.MustCompile(`\.status-badge(?:\[data-state="([a-z_]+)"\])?\s*\{([^}]*)\}`)

// colorDecl matches a background(-color) declaration inside a rule's
// body, capturing its value — the badge's actual distinguishing colour,
// as opposed to its foreground text colour, which stays white across
// several attention states for contrast.
var colorDecl = regexp.MustCompile(`background(?:-color)?\s*:\s*([^;]+);`)

// ruleColors maps a status-badge rule's selector ("" for the base rule, or
// a data-state value) to the colour values it declares.
func ruleColors(css []byte) map[string][]string {
	colors := map[string][]string{}
	for _, m := range statusBadgeRule.FindAllSubmatch(css, -1) {
		state, body := string(m[1]), m[2]
		for _, cm := range colorDecl.FindAllSubmatch(body, -1) {
			colors[state] = append(colors[state], string(cm[1]))
		}
	}
	return colors
}

// TestStatusBadgeColours pins AC1's colour-group contract: neutral for
// queued/succeeded/cancelled/unknown (the base rule, no override needed),
// Cobalt for running, and each of waiting_approval/blocked/needs_reconcile
// /failed its own distinct attention colour, declared only through
// [data-state=...] rules.
func TestStatusBadgeColours(t *testing.T) {
	appCSS, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	colors := ruleColors(appCSS)

	base, ok := colors[""]
	if !ok || len(base) == 0 {
		t.Fatal("app.css has no base .status-badge rule with a colour declaration (the neutral style for queued/succeeded/cancelled/unknown)")
	}

	const cobalt = "#0047ab"
	running, ok := colors["running"]
	if !ok || len(running) == 0 {
		t.Fatal(`app.css has no .status-badge[data-state="running"] rule`)
	}
	if !containsFold(running, cobalt) {
		t.Errorf(`.status-badge[data-state="running"] = %v, want a colour containing Cobalt (%s)`, running, cobalt)
	}

	attentionStates := []string{"waiting_approval", "blocked", "needs_reconcile", "failed"}
	seen := map[string]string{"neutral": base[0], "running": running[0]}
	for _, state := range attentionStates {
		values, ok := colors[state]
		if !ok || len(values) == 0 {
			t.Errorf(`app.css has no .status-badge[data-state=%q] rule`, state)
			continue
		}
		for other, otherValue := range seen {
			if values[0] == otherValue {
				t.Errorf(".status-badge[data-state=%q] colour %q collides with %s's %q; each attention state needs its own colour", state, values[0], other, otherValue)
			}
		}
		seen[state] = values[0]
	}
}

func containsFold(values []string, want string) bool {
	for _, v := range values {
		if strings.Contains(strings.ToLower(v), strings.ToLower(want)) {
			return true
		}
	}
	return false
}
