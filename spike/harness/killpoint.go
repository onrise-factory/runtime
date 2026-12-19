// Package harness implements an engine-neutral recovery test harness: it
// drives a runtime-under-test through kill points, kills it with SIGKILL,
// restarts it, and checks recovery invariants against on-disk state.
package harness

import (
	"bufio"
	"encoding/json"
	"io"
)

// KillPoint names one of the deterministic points (K1..K7) a runtime-under-test
// announces reaching, in sequence, during one attempt.
type KillPoint string

// Invariant names one of the recovery invariants (I1..I5) checked after a
// kill, restart and completion.
type Invariant string

// event is the tagged union read from fd 3: exactly one of KillPoint or
// Status is set per line.
type event struct {
	KillPoint string
	Status    string
}

type wireEvent struct {
	KillPoint string `json:"kill_point,omitempty"`
	Status    string `json:"status,omitempty"`
}

// Announcer writes kill-point and status events as one JSON line per call,
// using an unbuffered Write so the reader on the other end of the pipe sees
// the line the instant the call returns.
//
// Without an ack channel (NewAnnouncer), Announce writes its line and
// returns immediately -- the right behavior for an engine running with
// no harness attached at all. With one (NewAnnouncerWithAck), Announce
// additionally blocks, after writing, until it reads one byte back over
// that channel: a synchronous rendezvous with whatever is on the other
// end, instead of a race against it. The harness answers either by
// writing that byte (this is not the kill point it wants: let the
// runtime continue) or by sending SIGKILL to this process while it sits
// blocked in that read (this is: the runtime is now provably frozen at
// exactly this announced boundary, not merely somewhere near it,
// because the call that reports having reached kp has not yet
// returned). The fd-3 wire format Announce writes is unchanged either
// way; the ack channel is a second, separate fd (by convention fd 4,
// wired by AnnouncingProcess) carrying one raw byte per kill point, not
// a JSON line.
type Announcer struct {
	w   io.Writer
	ack io.Reader
}

// NewAnnouncer wraps w (typically the fd-3 file the child inherited) for
// announcing kill points and status transitions, with no rendezvous: see
// the Announcer doc.
func NewAnnouncer(w io.Writer) *Announcer {
	return &Announcer{w: w}
}

// NewAnnouncerWithAck is like NewAnnouncer, but additionally makes every
// Announce call block until it is acked or the process is killed while
// blocked: see the Announcer doc.
func NewAnnouncerWithAck(w io.Writer, ack io.Reader) *Announcer {
	return &Announcer{w: w, ack: ack}
}

// Announce writes one line reporting that kp has been reached, then, if
// an ack channel was configured, blocks until the harness answers over
// it -- see the Announcer doc.
func (a *Announcer) Announce(kp KillPoint) error {
	if err := a.writeLine(wireEvent{KillPoint: string(kp)}); err != nil {
		return err
	}
	if a.ack == nil {
		return nil
	}
	var b [1]byte
	_, err := io.ReadFull(a.ack, b[:])
	return err
}

// Status writes one line reporting a status transition
// ("running"/"waiting_approval"/terminal).
func (a *Announcer) Status(status string) error {
	return a.writeLine(wireEvent{Status: status})
}

func (a *Announcer) writeLine(ev wireEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = a.w.Write(b)
	return err
}

// KillReader reads the line-delimited JSON events an Announcer writes.
// Reading one kill-point event here does not by itself let the announcer
// continue: if that Announcer was built with NewAnnouncerWithAck, it is
// now blocked waiting for an ack or a kill on the separate channel
// AnnouncingProcess wires alongside this one -- see the Announcer doc.
type KillReader struct {
	scanner *bufio.Scanner
}

// NewKillReader wraps r (typically the parent's read end of fd 3).
func NewKillReader(r io.Reader) *KillReader {
	return &KillReader{scanner: bufio.NewScanner(r)}
}

// Next returns the next event. ok is false with a nil error at EOF (the
// child closed its end of the pipe).
func (kr *KillReader) Next() (event, bool, error) {
	if !kr.scanner.Scan() {
		if err := kr.scanner.Err(); err != nil {
			return event{}, false, err
		}
		return event{}, false, nil
	}
	var we wireEvent
	if err := json.Unmarshal(kr.scanner.Bytes(), &we); err != nil {
		return event{}, false, err
	}
	return event(we), true, nil
}
