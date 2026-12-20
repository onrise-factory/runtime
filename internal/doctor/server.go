package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// checkServer reports whether the background server is running, from
// home/onrise.pid: a minimal JSON record {"pid": <int>, "port": <int>}.
// An absent file means the server is not running (OK); a stale or
// unreadable file never means FAIL, only WARN, since the doctor is a
// read-only diagnostic and this is an optional check.
func checkServer(home string) Check {
	data, err := os.ReadFile(filepath.Join(home, "onrise.pid")) //nolint:gosec // path is built from a resolved ONRISE_HOME, not external input
	if errors.Is(err, fs.ErrNotExist) {
		return Check{"server", OK, "not running"}
	}
	if err != nil {
		return Check{"server", WARN, "cannot read onrise.pid: " + err.Error() + "; fix: remove it if stale"}
	}

	var rec struct {
		Pid  int `json:"pid"`
		Port int `json:"port"`
	}
	if err := json.Unmarshal(data, &rec); err != nil || rec.Pid <= 0 {
		return Check{"server", WARN, "onrise.pid is unreadable or corrupt; fix: remove it and run `onrise up` again"}
	}
	alive, checked := isProcessAlive(rec.Pid)
	if !checked {
		return Check{"server", WARN, "cannot check liveness on this platform; fix: verify manually whether pid " + fmt.Sprint(rec.Pid) + " is running"}
	}
	if !alive {
		return Check{"server", WARN, fmt.Sprintf("stale pid file (pid %d is not running); fix: remove onrise.pid", rec.Pid)}
	}
	return Check{"server", OK, fmt.Sprintf("running, pid %d, port %d", rec.Pid, rec.Port)}
}
