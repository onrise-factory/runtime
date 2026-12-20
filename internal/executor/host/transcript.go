package host

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/transcript"
)

// transcriptSink reads claude's stdout line by line, persisting the
// accumulated transcript through blobs after every complete line, and
// captures the last "result" event seen, if any.
//
// core.BlobStore.Put has no Append, so each call re-writes the whole
// accumulated buffer; this is the only way the stored blob is always a
// complete, valid prefix of the transcript, which is what lets it survive
// a kill mid-run with no partial final line (every Put argument already
// contains only complete lines). It is a known O(n²)-bytes-written
// inefficiency for a long transcript, accepted for this task.
//
// consume uses context.Background() for its own Put calls, independent
// of the run's own ctx: a cancelled or timed-out run must still persist
// every line it received before the process was stopped, so persistence
// cannot itself be cut short by the same cancellation that stops claude.
type transcriptSink struct {
	blobs       core.BlobStore
	key         string
	maxLineSize int

	mu       sync.Mutex
	buf      []byte
	result   *resultEvent
	firstErr error

	fatal     chan struct{}
	fatalOnce sync.Once
}

func newTranscriptSink(blobs core.BlobStore, key string, maxLineSize int) *transcriptSink {
	return &transcriptSink{blobs: blobs, key: key, maxLineSize: maxLineSize, fatal: make(chan struct{})}
}

// consume reads r line by line until EOF, a read error, or a line over
// the configured maximum size. A line that is not valid JSON, or that
// decodes but is not a "result" event, is still appended to the
// transcript. consume returns once reading stops; the first error
// encountered along the way (a Put failure, or an oversized line) is
// recorded and surfaced later via err().
func (s *transcriptSink) consume(r io.Reader) {
	tr := transcript.NewReader(r, transcript.Options{MaxLineSize: s.maxLineSize})
	for {
		line, err := tr.Next()
		if line.Truncated {
			// A final line with no trailing newline is an incomplete
			// write -- the process was killed, or otherwise closed
			// stdout, mid-line -- and is never a complete line. AC2
			// requires every COMPLETE line received to be persisted, so
			// it is intentionally dropped rather than stored (there is
			// nothing more to read after this: transcript.Reader never
			// returns another line once it has returned one marked
			// Truncated).
			return
		}
		if err == nil {
			s.appendLine(line.Data)
			continue
		}
		var invalidJSON *transcript.InvalidJSONError
		if errors.As(err, &invalidJSON) {
			s.appendLine(line.Data)
			continue
		}
		var tooLong *transcript.LineTooLongError
		if errors.As(err, &tooLong) {
			// transcript.Reader discards an oversized line's bytes
			// entirely (by design, to bound memory), so there is
			// nothing left to persist for this line -- and it could be
			// the final result event. AC2 is satisfied by failing the
			// run explicitly and loudly here, rather than silently
			// continuing past lost data; stop consuming, since anything
			// read after this point can no longer be trusted to be
			// positioned correctly relative to what was dropped.
			//
			// Stopping here alone is not enough: if claude keeps writing
			// after this line, and nothing else is draining stdout, its
			// writes can block on a full pipe, so it never exits on its
			// own. fatal tells Run to stop the process immediately
			// instead of waiting for that to happen (or for the step's
			// own timeout to eventually do it instead).
			s.recordErr(fmt.Errorf("host: transcript line %d exceeds the %d-byte limit and was not persisted: %w", tooLong.Number, tooLong.Max, err))
			s.fatalOnce.Do(func() { close(s.fatal) })
			return
		}
		return
	}
}

func (s *transcriptSink) appendLine(data []byte) {
	s.mu.Lock()
	s.buf = append(s.buf, data...)
	s.buf = append(s.buf, '\n')
	buf := append([]byte(nil), s.buf...)
	if ev, ok := parseResultEvent(data); ok {
		s.result = &ev
	}
	s.mu.Unlock()

	if err := s.blobs.Put(context.Background(), s.key, bytes.NewReader(buf)); err != nil {
		s.recordErr(fmt.Errorf("host: writing transcript blob: %w", err))
	}
}

// recordErr keeps only the first error reported, since later ones are
// often just consequences of it.
func (s *transcriptSink) recordErr(err error) {
	s.mu.Lock()
	if s.firstErr == nil {
		s.firstErr = err
	}
	s.mu.Unlock()
}

// resultEvent returns the last "result" event seen, if any.
func (s *transcriptSink) resultEvent() (resultEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.result == nil {
		return resultEvent{}, false
	}
	return *s.result, true
}

// err returns the first error recorded, if any (a Put failure, or an
// oversized line).
func (s *transcriptSink) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstErr
}

// fatalCh closes once consume has hit a condition that makes the
// transcript capture untrustworthy and that can leave claude unable to
// exit on its own (currently: an oversized line), so the caller should
// stop the process immediately rather than waiting for it.
func (s *transcriptSink) fatalCh() <-chan struct{} {
	return s.fatal
}

// stderrTail keeps only the last max lines written to it.
type stderrTail struct {
	max int

	mu    sync.Mutex
	lines []string
}

func newStderrTail(max int) *stderrTail {
	return &stderrTail{max: max}
}

// consume reads r line by line with no maximum line length: a
// bufio.Scanner (the previous approach) stops entirely, losing every
// line after it, the first time a single token exceeds its configured
// buffer, which would defeat AC5's "actual last 50 lines" guarantee
// for the sake of one oversized line. bufio.Reader.ReadString has no
// such hard cap -- it grows its buffer as needed -- so no line, however
// long, can cut the tail short.
func (t *stderrTail) consume(r io.Reader) {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			t.append(strings.TrimRight(line, "\n"))
		}
		if err != nil {
			return
		}
	}
}

func (t *stderrTail) append(line string) {
	t.mu.Lock()
	t.lines = append(t.lines, line)
	if len(t.lines) > t.max {
		t.lines = t.lines[len(t.lines)-t.max:]
	}
	t.mu.Unlock()
}

func (t *stderrTail) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, "\n")
}
