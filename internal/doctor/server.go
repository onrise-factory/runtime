package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// maxPidFileBytes caps how much of onrise.pid this check reads, so an
// unexpectedly large file cannot make this check slow or allocate
// without bound.
const maxPidFileBytes = 4096

// checkServer reports whether the background server is running, from
// home/onrise.pid: a minimal JSON record {"pid": <int>, "port": <int>}.
// An absent file means the server is not running (OK); a stale,
// corrupt, out-of-range or non-regular-file record never means FAIL,
// only WARN, since the doctor is a read-only diagnostic and this is an
// optional check. openRegularPidFile decides the regular-file question
// from the fd it opened, not a separate, racy stat by path.
func checkServer(home string) Check {
	path := filepath.Join(home, "onrise.pid")

	data, regular, err := openRegularPidFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Check{"server", OK, "not running"}
	}
	if err != nil {
		return Check{"server", WARN, "cannot read onrise.pid: " + err.Error() + "; fix: remove it if stale"}
	}
	if !regular {
		return Check{"server", WARN, "onrise.pid is not a regular file; fix: remove it and run `onrise up` again"}
	}

	var rec struct {
		Pid  int `json:"pid"`
		Port int `json:"port"`
	}
	if err := json.Unmarshal(data, &rec); err != nil || rec.Pid <= 0 || rec.Port < 1 || rec.Port > 65535 {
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
