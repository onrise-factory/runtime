package core

import (
	"testing"
	"time"
)

func TestApprovalDecision_ClosedTypes(t *testing.T) {
	decisionCases := []struct {
		d    Decision
		want bool
	}{
		{DecisionApproved, true},
		{DecisionRejected, true},
		{Decision("pending"), false},
		{Decision(""), false},
	}
	for _, c := range decisionCases {
		if got := c.d.Valid(); got != c.want {
			t.Errorf("Decision(%q).Valid() = %v, want %v", c.d, got, c.want)
		}
	}

	channelCases := []struct {
		c    Channel
		want bool
	}{
		{ChannelUI, true},
		{ChannelComment, true},
		{Channel("webhook"), false},
		{Channel(""), false},
	}
	for _, c := range channelCases {
		if got := c.c.Valid(); got != c.want {
			t.Errorf("Channel(%q).Valid() = %v, want %v", c.c, got, c.want)
		}
	}
}

func TestApprovalDecision_FieldsAndUTCTime(t *testing.T) {
	decidedAt, err := time.Parse(time.RFC3339, "2026-12-20T10:00:00Z")
	if err != nil {
		t.Fatalf("fixture time.Parse failed: %v", err)
	}
	decidedAt = decidedAt.UTC()

	ad := ApprovalDecision{
		Gate:          "security-review",
		ApproverLogin: "octocat",
		ApproverID:    583231,
		Decision:      DecisionApproved,
		DecidedAt:     decidedAt,
		Channel:       ChannelComment,
	}

	if ad.DecidedAt.Location() != time.UTC {
		t.Errorf("ApprovalDecision.DecidedAt.Location() = %v, want time.UTC", ad.DecidedAt.Location())
	}
	if !ad.Decision.Valid() {
		t.Errorf("ApprovalDecision.Decision %q is not Valid()", ad.Decision)
	}
	if !ad.Channel.Valid() {
		t.Errorf("ApprovalDecision.Channel %q is not Valid()", ad.Channel)
	}
}
