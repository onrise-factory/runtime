package host

import "encoding/json"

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
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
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
