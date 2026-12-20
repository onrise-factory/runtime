package components

import (
	"strings"
	"testing"
)

func TestDialog_Markup(t *testing.T) {
	got := render(t, Dialog(DialogProps{
		ID:           "gate-123-reject",
		Title:        "Reject run?",
		Body:         "This cannot be undone.",
		ConfirmLabel: "Reject",
		CancelLabel:  "Cancel",
	}))

	if !strings.Contains(got, `<dialog id="gate-123-reject"`) {
		t.Fatalf("Dialog: missing <dialog id=\"gate-123-reject\">, got: %s", got)
	}
	if !strings.Contains(got, "Reject run?") {
		t.Errorf("Dialog: missing title text, got: %s", got)
	}
	if !strings.Contains(got, "This cannot be undone.") {
		t.Errorf("Dialog: missing body text, got: %s", got)
	}
	if n := strings.Count(got, `data-action="close-dialog"`); n != 2 {
		t.Errorf("Dialog: got %d data-action=\"close-dialog\" controls, want 2, got: %s", n, got)
	}
	if !strings.Contains(got, "Reject") || !strings.Contains(got, "Cancel") {
		t.Errorf("Dialog: missing confirm/cancel labels, got: %s", got)
	}
	for _, attr := range []string{"onclick=", "onkeydown=", "onsubmit="} {
		if strings.Contains(strings.ToLower(got), attr) {
			t.Errorf("Dialog: contains forbidden inline handler %q, got: %s", attr, got)
		}
	}
	if strings.Contains(got, " style=") {
		t.Errorf("Dialog: contains forbidden style= attribute, got: %s", got)
	}
}
