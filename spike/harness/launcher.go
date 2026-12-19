package harness

import (
	"os"
	"os/exec"
)

// AnnouncingFDsEnv is set to "1" in a process StartAnnouncingProcess
// starts, and only there: the one honest signal such a process has, before
// it wraps file descriptors 3 and 4 as its own, that those fds really are
// the pipe ends StartAnnouncingProcess wired up -- not whatever fd 3 or 4
// happen to be in a process that reached the same code path some other
// way (an in-process test calling run() directly, say), where fd 4 can be
// the Go runtime's own epoll fd. Wrapping that in an *os.File and letting
// it become unreachable hands it to the garbage collector's finalizer,
// which closes it, crashing the netpoller.
const AnnouncingFDsEnv = "ONRISE_RECOVERY_ANNOUNCING_FDS"

// AnnouncingProcess pairs a started subprocess with a KillReader over the
// fd-3 pipe it inherited, so a caller can watch its kill-point
// announcements as they happen and decide when to stop it -- with a real
// signal sent to a real process, not by cooperating with code running in
// the same process. It also wires a second pipe, fd 4, so the caller can
// Ack a kill point instead of killing it: paired with an Announcer built
// via NewAnnouncerWithAck on the other end, this makes every kill-point
// announcement a synchronous rendezvous, not a race. This is the one
// mechanism both this harness's own recovery tests and, later, an
// orchestration loop driving a real runtime-under-test need: start it,
// watch what it announces over fd 3, and either Ack it past a point or
// kill it there, exactly as a real SIGKILL would -- but provably at that
// point, never near it.
type AnnouncingProcess struct {
	Cmd    *exec.Cmd
	Events *KillReader
	ack    *os.File
}

// StartAnnouncingProcess wires an fd-3 pipe and an fd-4 pipe into cmd and
// starts it. fd 3's write end becomes cmd's first extra file descriptor
// (where NewAnnouncer/NewAnnouncerWithAck expects it, and where a child
// reading it with os.NewFile(3, ...) finds it); this process keeps fd 3's
// read end, wrapped as Events. fd 4's read end becomes cmd's second extra
// file descriptor (where a child reading it with os.NewFile(4, ...) finds
// it, the other end of NewAnnouncerWithAck's ack channel); this process
// keeps fd 4's write end, for Ack. cmd must not already have ExtraFiles
// set; this is the only fd-3/fd-4 wiring StartAnnouncingProcess supports.
func StartAnnouncingProcess(cmd *exec.Cmd) (*AnnouncingProcess, error) {
	annR, annW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	ackR, ackW, err := os.Pipe()
	if err != nil {
		_ = annR.Close()
		_ = annW.Close()
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{annW, ackR}
	cmd.Env = append(cmd.Environ(), AnnouncingFDsEnv+"=1")
	if err := cmd.Start(); err != nil {
		_ = annR.Close()
		_ = annW.Close()
		_ = ackR.Close()
		_ = ackW.Close()
		return nil, err
	}
	_ = annW.Close() // the started process holds its own copy; this one must not.
	_ = ackR.Close()
	return &AnnouncingProcess{Cmd: cmd, Events: NewKillReader(annR), ack: ackW}, nil
}

// Ack answers the kill-point announcement the process is currently
// blocked on (it must be built with NewAnnouncerWithAck on its end, or
// there is nothing reading fd 4 and this call makes no sense to issue),
// letting it continue past that point instead of being killed there.
func (p *AnnouncingProcess) Ack() error {
	_, err := p.ack.Write([]byte{0})
	return err
}

// Kill sends SIGKILL to the process -- just the process, nothing it may
// have started: a real SIGKILL of a runtime does not reach a child it
// already spawned. Recovering from exactly that is what this harness's
// invariants test, not avoiding it. Sent while the process is blocked
// awaiting an Ack (the normal case, with a rendezvousing Announcer on the
// other end), this is provably exactly where the kill point says it is,
// not wherever a race happened to land it.
func (p *AnnouncingProcess) Kill() error { return p.Cmd.Process.Kill() }

// Wait reaps the process, returning its exit error (including the one a
// Kill produces), and closes this end of the ack channel.
func (p *AnnouncingProcess) Wait() error {
	_ = p.ack.Close()
	return p.Cmd.Wait()
}
