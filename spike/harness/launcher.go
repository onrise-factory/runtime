package harness

import (
	"os"
	"os/exec"
)

// AnnouncingProcess pairs a started subprocess with a KillReader over the
// fd-3 pipe it inherited, so a caller can watch its kill-point
// announcements as they happen and decide when to stop it -- with a real
// signal sent to a real process, not by cooperating with code running in
// the same process. This is the one mechanism both this harness's own
// recovery tests and, later, an orchestration loop driving a real
// runtime-under-test need: start it, watch what it announces over fd 3,
// and kill it at a chosen point, exactly as a real SIGKILL would.
type AnnouncingProcess struct {
	Cmd    *exec.Cmd
	Events *KillReader
}

// StartAnnouncingProcess wires an fd-3 pipe into cmd and starts it: the
// pipe's write end becomes cmd's first extra file descriptor (fd 3,
// where NewAnnouncer expects it, and where a child reading it with
// os.NewFile(3, ...) finds it), and this process keeps the read end. cmd
// must not already have ExtraFiles set; this is the only fd-3 wiring
// StartAnnouncingProcess supports.
func StartAnnouncingProcess(cmd *exec.Cmd) (*AnnouncingProcess, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{w}
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, err
	}
	_ = w.Close() // the started process holds its own copy; this one must not.
	return &AnnouncingProcess{Cmd: cmd, Events: NewKillReader(r)}, nil
}

// Kill sends SIGKILL to the process -- just the process, nothing it may
// have started: a real SIGKILL of a runtime does not reach a child it
// already spawned. Recovering from exactly that is what this harness's
// invariants test, not avoiding it.
func (p *AnnouncingProcess) Kill() error { return p.Cmd.Process.Kill() }

// Wait reaps the process, returning its exit error (including the one a
// Kill produces).
func (p *AnnouncingProcess) Wait() error { return p.Cmd.Wait() }
