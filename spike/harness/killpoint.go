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
type Announcer struct {
	w io.Writer
}

// NewAnnouncer wraps w (typically the fd-3 file the child inherited) for
// announcing kill points and status transitions.
func NewAnnouncer(w io.Writer) *Announcer {
	return &Announcer{w: w}
}

// Announce writes one line reporting that kp has been reached.
func (a *Announcer) Announce(kp KillPoint) error {
	return a.writeLine(wireEvent{KillPoint: string(kp)})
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
