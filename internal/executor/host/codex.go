package host

import "github.com/onrise-factory/runtime/internal/core"

type codexCLI struct{}

func (codexCLI) binaryName() string    { return "codex" }
func (codexCLI) versionArgs() []string { return []string{"--version"} }
func (codexCLI) buildArgv(input core.StepInput) []string {
	return []string{"exec", "--json", "--sandbox", "workspace-write", "-C", input.WorkDir, "-"}
}
func (codexCLI) parseLine([]byte) (lineEvent, bool) { return lineEvent{}, false }
