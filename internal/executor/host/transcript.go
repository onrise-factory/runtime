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
	blobs core.BlobStore
	key   string

	mu     sync.Mutex
	buf    []byte
	result *resultEvent
	putErr error
}

func newTranscriptSink(blobs core.BlobStore, key string) *transcriptSink {
	return &transcriptSink{blobs: blobs, key: key}
}

// consume reads r line by line until EOF or a read error. A line that is
// not valid JSON, or that decodes but is not a "result" event, is still
// appended to the transcript; only a line over the configured maximum
// size is dropped (transcript.Reader's own behavior). consume returns
// once reading stops; any Put error encountered along the way is recorded
// and surfaced later via err().
func (s *transcriptSink) consume(r io.Reader) {
	tr := transcript.NewReader(r, transcript.Options{})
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
			continue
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
		s.mu.Lock()
		if s.putErr == nil {
			s.putErr = fmt.Errorf("host: writing transcript blob: %w", err)
		}
		s.mu.Unlock()
	}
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

// err returns the first error any Put call returned, if any.
func (s *transcriptSink) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putErr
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

func (t *stderrTail) consume(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		t.mu.Lock()
		t.lines = append(t.lines, scanner.Text())
		if len(t.lines) > t.max {
			t.lines = t.lines[len(t.lines)-t.max:]
		}
		t.mu.Unlock()
	}
}

func (t *stderrTail) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, "\n")
}
