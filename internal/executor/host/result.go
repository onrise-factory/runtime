package host

import (
	"encoding/json"
	"strings"

	"github.com/onrise-factory/runtime/internal/core"
)

// cliHooks is the seam a CLI-specific adapter implements; everything else
// in this package (pipe plumbing, transcript/stderr persistence, the
// cancel/timeout/watchdog select loop) is shared and CLI-neutral.
type cliHooks interface {
	// binaryName is the executable name exec.LookPath resolves against
	// PATH when the caller did not supply an explicit path.
	binaryName() string
	// versionArgs are the CLI's own version-printing flags.
	versionArgs() []string
	// buildArgv returns the CLI-specific flags for one step. cmd.Dir,
	// cmd.Stdin and cmd.Env stay in the shared code.
	buildArgv(input core.StepInput) []string
	// parseLine recognizes one complete stdout line, reporting ok=false
	// if the line is not one of this CLI's recognized event shapes (it is
	// still persisted to the transcript as plain bytes either way).
	parseLine(data []byte) (lineEvent, bool)
}

// lineEvent is what a CLI-neutral consumer needs from one recognized
// stdout line: a usage delta to add to the running token tally (the zero
// value if the line carries none), and, only on the CLI's terminal event,
// the result to report.
type lineEvent struct {
	usage         tokenUsage
	result        *runResult
	sessionID     string
	finalText     string
	absoluteUsage bool
}

// tokenUsage is one usage delta: tokens to add to the running per-step
// tally the token watchdog compares against its configured limit.
type tokenUsage struct {
	Input  int64
	Cached int64
	Output int64
}

// runResult is the CLI-neutral outcome of a step's terminal event.
type runResult struct {
	usageFromSink bool
	Failed        bool // the CLI's own convention for an abnormal/error outcome
	FinalText     string
	SessionID     string
	CostUSD       float64
	InputTokens   int64
	CachedTokens  int64
	OutputTokens  int64
}

// claudeCLI is the cliHooks implementation for Claude Code's CLI. It is
// the only Claude-specific code in this package: argv, binary/version
// resolution, and parsing of the "stream-json" event lines.
type claudeCLI struct{}

func (claudeCLI) binaryName() string { return "claude" }

func (claudeCLI) versionArgs() []string { return []string{"--version"} }

func (claudeCLI) buildArgv(core.StepInput) []string {
	return []string{"-p", "--output-format", "stream-json", "--verbose"}
}

// parseLine recognizes Claude's final "result" line and its mid-stream
// "assistant" lines (for the token watchdog's running tally, AC3); every
// other line (including "system" and "user" lines, and anything that is
// not valid JSON) is left as plain transcript bytes.
func (claudeCLI) parseLine(data []byte) (lineEvent, bool) {
	if ev, ok := parseResultEvent(data); ok {
		cost := 0.0
		if ev.TotalCostUSD != nil {
			cost = *ev.TotalCostUSD
		}
		return lineEvent{result: &runResult{
			Failed:       ev.IsError || strings.HasPrefix(ev.Subtype, "error"),
			FinalText:    ev.Result,
			SessionID:    ev.SessionID,
			CostUSD:      cost,
			InputTokens:  ev.Usage.InputTokens,
			CachedTokens: ev.Usage.CacheCreationInputTokens + ev.Usage.CacheReadInputTokens,
			OutputTokens: ev.Usage.OutputTokens,
		}}, true
	}
	if usage, ok := parseAssistantUsage(data); ok {
		return lineEvent{usage: usage}, true
	}
	return lineEvent{}, false
}

// assistantEvent is Claude Code's --output-format stream-json
// "assistant" line: one model turn, carrying the Anthropic Messages
// API's own per-call usage object scoped to that turn (not a running
// total). Summing it across every "assistant" line seen reconstructs the
// step's running total without reading the final "result" line's own
// cumulative usage into the same tally (which would double-count).
type assistantEvent struct {
	Type    string `json:"type"`
	Message struct {
		Usage struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// parseAssistantUsage reports whether data decodes as a stream-json
// "assistant" line, returning its turn-scoped usage delta.
func parseAssistantUsage(data []byte) (tokenUsage, bool) {
	var ev assistantEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return tokenUsage{}, false
	}
	if ev.Type != "assistant" {
		return tokenUsage{}, false
	}
	u := ev.Message.Usage
	return tokenUsage{
		Input:  u.InputTokens,
		Cached: u.CacheCreationInputTokens + u.CacheReadInputTokens,
		Output: u.OutputTokens,
	}, true
}

// resultEvent is Claude Code's --output-format stream-json final "result"
// line (Claude Agent SDK message format). This schema is asserted against
// general SDK knowledge, not reproduced from a live run (research.md's
// stated risk); the fake CLI this package's tests build is the actual
// contract the parser is tested against.
type resultEvent struct {
	Type         string   `json:"type"`
	Subtype      string   `json:"subtype"`
	IsError      bool     `json:"is_error"`
	Result       string   `json:"result"`
	SessionID    string   `json:"session_id"`
	TotalCostUSD *float64 `json:"total_cost_usd,omitempty"`
	Usage        struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

// parseResultEvent reports whether data decodes as a stream-json result
// event ("type":"result"). Every other shape, including invalid JSON or
// JSON of a different type, is not a result event and is left as plain
// transcript bytes.
func parseResultEvent(data []byte) (resultEvent, bool) {
	var ev resultEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return resultEvent{}, false
	}
	if ev.Type != "result" {
		return resultEvent{}, false
	}
	return ev, true
}
