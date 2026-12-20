package components

import (
	"strings"
	"testing"
)

func TestGateCard_RendersApproveRejectAndDialog(t *testing.T) {
	got := render(t, GateCard(GateCardProps{
		RunID:        "123",
		ApproveLabel: "Approve",
		RejectLabel:  "Reject",
	}))

	if !strings.Contains(got, `class="btn"`) || !strings.Contains(got, `data-variant="primary"`) {
		t.Errorf("GateCard: missing approve Button markup, got: %s", got)
	}
	if !strings.Contains(got, ">Approve<") {
		t.Errorf("GateCard: missing approve label text, got: %s", got)
	}

	wantTarget := "gate-123-reject"
	if !strings.Contains(got, `data-action="open-dialog"`) {
		t.Errorf("GateCard: missing reject opener's data-action, got: %s", got)
	}
	if !strings.Contains(got, `data-dialog-target="`+wantTarget+`"`) {
		t.Errorf("GateCard: missing reject opener's data-dialog-target=%q, got: %s", wantTarget, got)
	}
	if !strings.Contains(got, ">Reject<") {
		t.Errorf("GateCard: missing reject label text, got: %s", got)
	}
	if !strings.Contains(got, `<dialog id="`+wantTarget+`"`) {
		t.Errorf("GateCard: missing Dialog with id=%q matching the reject opener's target, got: %s", wantTarget, got)
	}
}
