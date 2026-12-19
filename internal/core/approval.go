package core

import "time"

// Decision is an approver's verdict at a gate.
type Decision string

const (
	DecisionApproved Decision = "approved"
	DecisionRejected Decision = "rejected"
)

// Valid reports whether d is DecisionApproved or DecisionRejected.
func (d Decision) Valid() bool {
	return d == DecisionApproved || d == DecisionRejected
}

// Channel is where an approval decision was given.
type Channel string

const (
	ChannelUI      Channel = "ui"
	ChannelComment Channel = "comment"
)

// Valid reports whether c is ChannelUI or ChannelComment.
func (c Channel) Valid() bool {
	return c == ChannelUI || c == ChannelComment
}

// ApprovalDecision is one approver's recorded verdict at one gate.
type ApprovalDecision struct {
	Gate          string
	ApproverLogin string
	ApproverID    int64 // numeric GitHub user ID
	Decision      Decision
	DecidedAt     time.Time // UTC
	Channel       Channel
}
