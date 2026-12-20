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
	blobs            core.BlobStore
	key              string
	maxLineSize      int
	cli              cliHooks
	maxTokensPerStep int64
	onLine           func() // called on every complete line; no-op default

	mu                                   sync.Mutex
	buf                                  []byte
	result                               *runResult
	sessionID, finalText                 string
	usageInput, usageCached, usageOutput int64
	firstErr                             error

	fatal     chan struct{}
	fatalOnce sync.Once

	tokenLimit     chan struct{}
	tokenLimitOnce sync.Once
}

func newTranscriptSink(blobs core.BlobStore, key string, maxLineSize int, cli cliHooks, maxTokensPerStep int64) *transcriptSink {
	return &transcriptSink{
		blobs:            blobs,
		key:              key,
		maxLineSize:      maxLineSize,
		cli:              cli,
		maxTokensPerStep: maxTokensPerStep,
		onLine:           func() {},
		fatal:            make(chan struct{}),
		tokenLimit:       make(chan struct{}),
	}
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
	ev, _ := s.cli.parseLine(data)
	if ev.sessionID != "" {
		s.sessionID = ev.sessionID
	}
	if ev.finalText != "" {
		s.finalText = ev.finalText
	}
	if ev.result != nil {
		if ev.result.SessionID == "" {
			ev.result.SessionID = s.sessionID
		}
		if ev.result.FinalText == "" {
			ev.result.FinalText = s.finalText
		}
		s.result = ev.result
	}
	if ev.absoluteUsage {
		s.usageInput, s.usageCached, s.usageOutput = ev.usage.Input, ev.usage.Cached, ev.usage.Output
	} else {
		s.usageInput += ev.usage.Input
		s.usageCached += ev.usage.Cached
		s.usageOutput += ev.usage.Output
	}
	exceeded := s.usageInput+s.usageCached+s.usageOutput > s.maxTokensPerStep
	s.mu.Unlock()

	// Persist before signalling: a watchdog return path checks err()
	// before trusting a tripped channel, so the failure must already be
	// recorded by the time either channel could close.
	if err := s.blobs.Put(context.Background(), s.key, bytes.NewReader(buf)); err != nil {
		s.recordErr(fmt.Errorf("host: writing transcript blob: %w", err))
	}

	s.onLine()

	if exceeded {
		s.tokenLimitOnce.Do(func() { close(s.tokenLimit) })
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

// lastResult returns the last terminal event seen, if any.
func (s *transcriptSink) lastResult() (runResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.result == nil {
		return runResult{}, false
	}
	result := *s.result
	if result.usageFromSink {
		result.InputTokens, result.CachedTokens, result.OutputTokens = s.usageInput, s.usageCached, s.usageOutput
	}
	return result, true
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

// usage returns the running token tally accumulated from every
// "assistant" line seen so far.
func (s *transcriptSink) usage() tokenUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return tokenUsage{Input: s.usageInput, Cached: s.usageCached, Output: s.usageOutput}
}

// tokenLimitCh closes the first time the running token tally exceeds
// the configured per-step limit, so the caller should stop the process
// immediately rather than waiting for it to exit on its own.
func (s *transcriptSink) tokenLimitCh() <-chan struct{} {
	return s.tokenLimit
}

// stderrTail keeps only the last max lines written to it, and no more
// than lineCap bytes of any one of those lines.
type stderrTail struct {
	max     int
	lineCap int

	mu    sync.Mutex
	lines []string
}

func newStderrTail(max, lineCap int) *stderrTail {
	return &stderrTail{max: max, lineCap: lineCap}
}

// consume reads r line by line with no maximum line length to read: a
// bufio.Scanner (an earlier approach) stops entirely, losing every line
// after it, the first time a single token exceeds its configured
// buffer, which would defeat AC5's "actual last 50 lines" guarantee for
// the sake of one oversized line. But keeping an unbounded
// bufio.Reader.ReadString result (a later approach) buffers a whole
// line before returning it, which is unbounded memory for a single
// huge line, or an endless stream with no newline. readCappedLine reads
// -- and keeps reading, to stay draining -- every byte of a line, but
// only ever retains up to lineCap of them, so no line, however long,
// can either cut the tail short or grow its memory use unbounded.
func (t *stderrTail) consume(r io.Reader) {
	br := bufio.NewReader(r)
	for {
		line, truncated, err := t.readCappedLine(br)
		if err == nil || len(line) > 0 || truncated {
			text := string(line)
			if truncated {
				text += fmt.Sprintf("...(truncated, line exceeded %d bytes)", t.lineCap)
			}
			t.append(text)
		}
		if err != nil {
			return
		}
	}
}

// readCappedLine reads one line (up to and including its trailing
// newline, which is not returned) from br, keeping at most t.lineCap
// bytes of it; truncated reports whether any bytes beyond the cap were
// discarded. err is nil unless the underlying read failed or reached
// EOF, in which case any bytes already read are still returned.
func (t *stderrTail) readCappedLine(br *bufio.Reader) (line []byte, truncated bool, err error) {
	for {
		b, rerr := br.ReadByte()
		if rerr != nil {
			return line, truncated, rerr
		}
		if b == '\n' {
			return line, truncated, nil
		}
		if len(line) < t.lineCap {
			line = append(line, b)
		} else {
			truncated = true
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
