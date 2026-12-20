package host

import (
	"encoding/json"

	"github.com/onrise-factory/runtime/internal/core"
)

type codexCLI struct{}

func (codexCLI) binaryName() string    { return "codex" }
func (codexCLI) versionArgs() []string { return []string{"--version"} }
func (codexCLI) buildArgv(input core.StepInput) []string {
	return []string{"exec", "--json", "--sandbox", "workspace-write", "-C", input.WorkDir, "-"}
}
func (codexCLI) parseLine(data []byte) (lineEvent, bool) {
	var ev struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread_id"`
		Item     struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"item"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return lineEvent{}, false
	}
	switch ev.Type {
	case "thread.started":
		return lineEvent{sessionID: ev.ThreadID}, true
	case "item.completed":
		if ev.Item.Type == "agent_message" {
			return lineEvent{finalText: ev.Item.Text}, true
		}
	case "turn.completed":
		return lineEvent{result: &runResult{}}, true
	case "turn.failed":
		return lineEvent{result: &runResult{Failed: true}}, true
	}
	return lineEvent{}, false
}
