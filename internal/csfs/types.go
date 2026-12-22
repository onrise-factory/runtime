package csfs

// Factory is an in-subset CSFS tree, mapped from software-factory.yaml
// and its agents/ directory.
type Factory struct {
	Name        string
	CSFSVersion string
	Pipeline    Pipeline
	X           map[string]any
}

// Pipeline is the single start-to-end stage chain: only bare-string `to`
// edges are in-subset, so Stages is already in path order.
type Pipeline struct {
	LeadAgent Agent
	Stages    []Stage
	X         map[string]any
}

// Agent is a resolved agents/<name>/agent.md, after the agentDefaults ->
// agent.md inheritance chain (SPEC.md 3.1). Model and Harness are
// mutually exclusive: at most one is non-zero.
type Agent struct {
	Name    string
	Role    string
	Model   string
	Harness Harness
	X       map[string]any
}

// Harness is the resolved harness object.
type Harness struct {
	Type           string
	Model          string
	ReasoningLevel string
	Auth           string
	X              map[string]any
}

// Stage is one leaf stage in path order. Compound stages, agentFrom and
// imports are rejected by the subset check before mapping ever runs, so
// a Stage here is always a leaf with a prompt.
type Stage struct {
	Name      string
	Agent     string
	Prompt    string
	Approvals []Approval
	Checks    []Check
	Holdout   *Holdout
	X         map[string]any
}

// Approval is one approval gate, in declaration order.
type Approval struct {
	Name              string
	Kind              string
	Prompt            string
	Outputs           string
	RequiredApprovers int
	X                 map[string]any
}

// Check is one check gate, in declaration order.
type Check struct {
	Name    string
	Command []string

	// CommandIsString is true when command was a YAML scalar, not an argv sequence.
	CommandIsString       bool
	WorkingDirectory      string
	TimeoutSeconds        int
	RetriesMax            int
	RetriesBackoffSeconds int
	OnFailure             string
	X                     map[string]any
}

// Holdout binds a stage to a holdout scenario suite.
type Holdout struct {
	Suite              string
	MinSatisfaction    float64
	HasMinSatisfaction bool
	X                  map[string]any
}
