package dbos

import (
	"encoding/json"
	"os"
	"time"

	"github.com/onrise-factory/runtime/spike/harness"
)

// procEntry mirrors the shape spike/harness's CheckI5 reads from
// harness.ProcsPath(home) -- the engine-neutral bookkeeping file every
// Engine implementation writes (Assumption 3), independent of DBOS's own
// system tables.
type procEntry struct {
	PID       int    `json:"pid"`
	Role      string `json:"role"`
	StartTime int64  `json:"start_time,omitempty"`
}

func readProcs(home string) ([]procEntry, error) {
	data, err := os.ReadFile(harness.ProcsPath(home)) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		if isNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func writeProcs(home string, entries []procEntry) error {
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return os.WriteFile(harness.ProcsPath(home), b, 0o600) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
}

// cleanupLeftoverProcesses stops, best-effort, every process procs.json
// records -- DBOS's recovery has no notion of the fakeagent's OS process
// (research.md §3, item 3), so Resume and Cancel must sweep it themselves.
func cleanupLeftoverProcesses(home string) error {
	return harness.KillLeftoverProcesses(harness.ProcsPath(home), 5*time.Second)
}
