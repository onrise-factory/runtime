// Package ledger assembles a run's evidence into an in-toto v1 Statement,
// validates it against the CSFS evidence schema, signs it as a DSSE
// envelope, and writes it append-only under
// ONRISE_HOME/evidence/<run>/<seq>.dsse.json.
package ledger

import "time"

// Input is everything a caller supplies to Build. core.Store has no field
// or method for this data yet, so the caller fills it from wherever it is
// currently held.
type Input struct {
	Run        RunInput
	Factory    FactoryInput
	Agent      AgentInput
	SpecRef    *string // nil -> predicate.specRef is JSON null
	Stage      string
	Approvals  []ApprovalInput
	Checks     []CheckInput
	Scenarios  *ScenariosInput // nil -> predicate.scenarios is omitted
	Cost       CostInput
	ChangeRefs ChangeRefsInput
	Supersedes *string // sha256 hex digest of a superseded record's file bytes
}

// RunInput identifies the run and its wall-clock bounds.
type RunInput struct {
	ID                 string
	StartedAt, EndedAt time.Time
	// SandboxLevel, when non-nil, is recorded as
	// predicate["x-onrise"]["sandboxLevel"]. nil (every pre-existing
	// caller) omits the x-onrise key entirely.
	SandboxLevel *int
}

// FactoryInput names the factory and the CSFS version it was run against.
type FactoryInput struct {
	Name, CSFSVersion string
}

// AgentInput identifies the agent that produced this evidence record.
type AgentInput struct {
	Name, Role, Model, Harness string // Harness == "" -> predicate.agent.harness is omitted
}

// ApprovalInput is one approval gate and every approver who acted on it.
type ApprovalInput struct {
	Name, Kind string
	Approvers  []ApproverInput
}

// ApproverInput is one approver's recorded decision at a gate.
type ApproverInput struct {
	ID        string
	Name      string // "" -> predicate.approvals[].approvers[].name is omitted
	Decision  string // "approved" | "revise" | "rejected"
	DecidedAt time.Time
}

// CheckInput is one check or scenario gate, grouped by the caller under
// one check name with every attempt it made.
type CheckInput struct {
	Name, Command string
	Skipped       bool // true -> outcome "skipped" regardless of Attempts
	Attempts      []CheckAttemptInput
}

// CheckAttemptInput is one run of a check.
type CheckAttemptInput struct {
	Number          int
	ExitCode        int
	DurationSeconds float64
	Passed          bool
}

// ScenariosInput is the holdout-scenario satisfaction summary for a run
// bound to a holdout suite.
type ScenariosInput struct {
	Suite        string
	Satisfaction float64
	Failed       []string
}

// CostInput is the token and retry cost of producing this evidence record.
type CostInput struct {
	InputTokens, OutputTokens, Retries int64
	USDEstimate                        *float64
}

// ChangeRefsInput identifies the commit, repository and pull request this
// evidence record is about.
type ChangeRefsInput struct {
	Commit                string // 40-hex, case as supplied by the caller
	CodeHost, Owner, Name string // CodeHost == "" -> predicate.changeRefs.repository.codeHost is omitted
	PullRequest           *string
}

// Statement is the in-toto v1 Statement carried as a DSSE envelope's
// base64 payload. Field order matches
// schema/evidence-0.1.schema.json's $defs/statement so that two Builds of
// the same Input marshal to byte-identical JSON.
type Statement struct {
	Type          string    `json:"_type"`
	Subject       []Subject `json:"subject"`
	PredicateType string    `json:"predicateType"`
	Predicate     Predicate `json:"predicate"`
}

// Subject names the change commit this evidence record is about.
type Subject struct {
	Name   string        `json:"name"`
	Digest SubjectDigest `json:"digest"`
}

// SubjectDigest holds the subject's content digest.
type SubjectDigest struct {
	GitCommit string `json:"gitCommit"`
}

// Predicate is the CSFS evidence record carried by a Statement.
type Predicate struct {
	Factory    PredFactory    `json:"factory"`
	Run        PredRun        `json:"run"`
	Agent      PredAgent      `json:"agent"`
	SpecRef    *string        `json:"specRef"`
	Stage      string         `json:"stage"`
	Approvals  []PredApproval `json:"approvals"`
	Checks     []PredCheck    `json:"checks"`
	Scenarios  *PredScenarios `json:"scenarios,omitempty"`
	Cost       PredCost       `json:"cost"`
	ChangeRefs PredChangeRefs `json:"changeRefs"`
	Supersedes *string        `json:"supersedes,omitempty"`
	XOnrise    *PredXOnrise   `json:"x-onrise,omitempty"`
}

// PredFactory is predicate.factory.
type PredFactory struct {
	Name        string `json:"name"`
	CSFSVersion string `json:"csfsVersion"`
}

// PredRun is predicate.run. StartedAt and EndedAt are UTC timestamps with
// a fixed 3-digit fractional-second count.
type PredRun struct {
	ID        string `json:"id"`
	StartedAt string `json:"startedAt"`
	EndedAt   string `json:"endedAt"`
}

// PredAgent is predicate.agent.
type PredAgent struct {
	Name    string `json:"name"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	Harness string `json:"harness,omitempty"`
}

// PredApproval is one entry of predicate.approvals.
type PredApproval struct {
	Name      string         `json:"name"`
	Kind      string         `json:"kind"`
	Approvers []PredApprover `json:"approvers"`
}

// PredApprover is one approver's decision within a PredApproval.
type PredApprover struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Decision  string `json:"decision"`
	DecidedAt string `json:"decidedAt"`
}

// PredCheck is one entry of predicate.checks.
type PredCheck struct {
	Name     string             `json:"name"`
	Command  string             `json:"command"`
	Outcome  string             `json:"outcome"`
	Attempts []PredCheckAttempt `json:"attempts"`
}

// PredCheckAttempt is one attempt within a PredCheck.
type PredCheckAttempt struct {
	Number          int     `json:"number"`
	ExitCode        int     `json:"exitCode"`
	DurationSeconds float64 `json:"durationSeconds"`
}

// PredScenarios is predicate.scenarios.
type PredScenarios struct {
	Suite        string   `json:"suite"`
	Satisfaction float64  `json:"satisfaction"`
	Failed       []string `json:"failed"`
}

// PredCost is predicate.cost.
type PredCost struct {
	InputTokens  int64    `json:"inputTokens"`
	OutputTokens int64    `json:"outputTokens"`
	Retries      int64    `json:"retries"`
	USDEstimate  *float64 `json:"usdEstimate,omitempty"`
}

// PredChangeRefs is predicate.changeRefs.
type PredChangeRefs struct {
	Commit      string         `json:"commit"`
	PullRequest *string        `json:"pullRequest,omitempty"`
	Repository  PredRepository `json:"repository"`
}

// PredRepository is predicate.changeRefs.repository.
type PredRepository struct {
	CodeHost string `json:"codeHost,omitempty"`
	Owner    string `json:"owner"`
	Name     string `json:"name"`
}

// PredXOnrise is predicate["x-onrise"]: an onrise-specific extension the
// CSFS evidence-0.1 schema allows via its "^x-" patternProperties.
type PredXOnrise struct {
	SandboxLevel int `json:"sandboxLevel"`
}
