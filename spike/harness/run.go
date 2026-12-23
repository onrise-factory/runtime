package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
)

// RunParams configures one orchestration run (Run) or one replayed attempt
// (RunOne): the engine under test, how many iterations per kill point, the
// base seed, and the paths to the three binaries the orchestrator spawns
// as separate OS processes -- itself (re-exec'd in child mode as the
// runtime-under-test), the fake agent, and the fake GitHub server.
type RunParams struct {
	Engine        string
	Iterations    int
	Seed          int64
	Binary        string
	AgentBinary   string
	GitHubBinary  string
	EngineVersion string
	Commit        string
}

// Run drives p.Engine through every kill point K1..K7, p.Iterations times
// each, restarting after every kill and checking all five invariants, and
// returns the aggregated Results (AC3, AC6, AC7).
func Run(ctx context.Context, p RunParams) (*Results, error) {
	results := &Results{
		Engine:        p.Engine,
		EngineVersion: p.EngineVersion,
		Commit:        p.Commit,
		Seed:          p.Seed,
		Iterations:    p.Iterations,
		KillPoints:    map[string]KillPointResult{},
	}

	for _, kp := range killPointOrder {
		kpr := KillPointResult{}
		for i := 1; i <= p.Iterations; i++ {
			rec, err := runOneAttempt(ctx, p, KillPoint(kp), i)
			if err != nil {
				return nil, fmt.Errorf("kill point %s iteration %d: %w", kp, i, err)
			}
			kpr.Runs++
			if rec.Pass {
				kpr.Passes++
			} else {
				kpr.Failures++
			}
			kpr.Records = append(kpr.Records, *rec)
		}
		results.KillPoints[kp] = kpr
	}
	return results, nil
}

// RunOne replays exactly one (killPoint, iteration) pair against the same
// seed p.Seed would have driven inside Run, reproducing the same derived
// seed and so the same outcome (AC12).
func RunOne(ctx context.Context, p RunParams, kp KillPoint, iteration int) (*RunRecord, error) {
	return runOneAttempt(ctx, p, kp, iteration)
}

// deriveSeed turns (base, kp, iteration) into one deterministic derived
// seed: the same triple always reproduces the same seed, which is what
// makes replay (AC12) exact.
func deriveSeed(base int64, kp KillPoint, iteration int) int64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%d:%s:%d", base, kp, iteration)
	return int64(h.Sum64()) //nolint:gosec // a deterministic seed derived from a hash, not a security-sensitive value
}

// BuildBinary compiles the Go package at importPath into destDir, named
// after the package's last path element, for a caller (cmd/recovery's
// parent mode, or this package's own tests) that needs a real, separate
// OS process to spawn and kill.
func BuildBinary(importPath, destDir string) (string, error) {
	binPath := filepath.Join(destDir, filepath.Base(importPath))
	cmd := exec.Command("go", "build", "-o", binPath, importPath) //nolint:gosec // importPath is a harness-controlled Go package path, never external input
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %w: %s", importPath, err, out)
	}
	return binPath, nil
}

// childFlags are the flags one spawn of the runtime-under-test process
// (spike/cmd/recovery, run with -runtime-under-test) is given.
type childFlags struct {
	engine, home, worktree, githubAddr, agentBinary string
	action                                          string // start|resume|approve|cancel
	runID, step, attemptID                          string
	gate, approver                                  string
	approved                                        bool
}

func (f childFlags) args() []string {
	args := []string{
		"-runtime-under-test",
		"-engine=" + f.engine,
		"-home=" + f.home,
		"-worktree=" + f.worktree,
		"-github-addr=" + f.githubAddr,
		"-agent-binary=" + f.agentBinary,
		"-action=" + f.action,
		"-run-id=" + f.runID,
		"-step=" + f.step,
		"-attempt-id=" + f.attemptID,
	}
	if f.action == "approve" {
		args = append(args, "-gate="+f.gate, "-approver="+f.approver, fmt.Sprintf("-approved=%v", f.approved))
	}
	return args
}

// maxCapturedChildStderrBytes bounds how much of a runtime-under-test
// child's stderr this package retains for diagnostics: enough for the
// one-line "recovery: ..."/"engine-harness: ..." diagnostic its own
// child mode writes on a known failure (see spike/cmd/recovery/main.go's
// runChild and internal/engine's runHarnessChild), never unbounded
// output from a process a harness run does not otherwise inspect.
const maxCapturedChildStderrBytes = 4096

// childStderrDrainTimeout bounds how long newAnnouncingChild's own
// stderr-draining goroutine (see capturedStderr.drain) keeps reading
// after the directly-exec'd child has exited (capturedStderr.signalExited).
// A descendant the runtime-under-test child forked, without itself
// closing the fd on exec, can hold this pipe's write end open long after
// the direct child is gone; without a bound measured from that exit,
// this goroutine would either leak indefinitely (no bound at all) or, if
// the bound instead ran from when the goroutine started, could expire
// while the direct child is still alive and legitimately writing to its
// own stderr -- closing the pipe's read end out from under a live writer
// raises SIGPIPE/EPIPE on its next write and loses whatever diagnostic it
// was about to report. Measuring strictly from signalExited avoids both:
// a still-live child is never bounded at all, only a descendant still
// holding the pipe open after the direct child has already exited is.
// Deliberately independent of, and far shorter than, Cmd.Wait()'s own
// kill-point/I4 timeouts: this only bounds a best-effort diagnostic
// capture, never any real cleanup, kill-point or recovery timing
// elsewhere in this package.
const childStderrDrainTimeout = 2 * time.Second

// capturedStderr is a child's captured, bounded stderr together with a
// signal for when capturing it is done -- EOF/a read error on the pipe,
// or childStderrDrainTimeout after the direct child has exited
// (signalExited), whichever comes first (see drain). done is only ever
// closed once drain has actually finished, so a caller that waits on it
// (awaited) never reads a partial capture racing drain's last write.
type capturedStderr struct {
	buf  *boundedBuffer
	done chan struct{}

	// childExited is closed exactly once, by signalExited, when the
	// directly-exec'd child (not any descendant it may have forked) has
	// been reaped. Every caller that calls Wait on the paired
	// AnnouncingProcess must also call signalExited, or drain blocks
	// for as long as the pipe's write end stays open.
	childExited chan struct{}
	exitOnce    sync.Once
}

func newCapturedStderr(limit int) *capturedStderr {
	return &capturedStderr{
		buf:         &boundedBuffer{limit: limit},
		done:        make(chan struct{}),
		childExited: make(chan struct{}),
	}
}

// signalExited tells drain that the direct child has been reaped, so a
// descendant still holding the pipe's write end open is bounded from
// here, not from whenever drain's goroutine happened to start. Safe to
// call more than once (only the first call has any effect) or never
// (drain then waits for EOF alone, exactly as a child that closes its
// own stderr on exit already produces).
func (c *capturedStderr) signalExited() {
	c.exitOnce.Do(func() { close(c.childExited) })
}

// drain copies r into c.buf until EOF or a read error, then closes r and
// signals c.done. It must always run in its own goroutine, one
// newAnnouncingChild never joins with Cmd.Wait() (see that function's
// doc for why), and it always closes r itself so no path through it
// leaks the file descriptor. While the direct child is still alive this
// waits indefinitely: closing a live child's own pipe out from under it
// would raise SIGPIPE/EPIPE on its next write and lose a diagnostic it
// was still in the middle of reporting. Only once signalExited reports
// that the direct child has actually exited does this bound further
// waiting, to childStderrDrainTimeout, for a descendant that forked from
// the child and still holds the write end open without having closed it
// on exec.
func (c *capturedStderr) drain(r *os.File) {
	defer close(c.done)

	copyDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(c.buf, r)
		close(copyDone)
	}()

	select {
	case <-copyDone:
		_ = r.Close()
		return
	case <-c.childExited:
	}
	select {
	case <-copyDone:
		_ = r.Close()
		return
	case <-time.After(childStderrDrainTimeout):
		// childStderrDrainTimeout has elapsed with the copy goroutine
		// still blocked reading r (a descendant still holds the write
		// end open): closing r unblocks its pending Read with an error,
		// ending that goroutine, but closing r alone does not mean the
		// goroutine has actually finished writing whatever it already
		// read into c.buf -- only <-copyDone, joined here before done is
		// closed, proves that. Without this join, a caller already
		// unblocked on <-c.done (awaited) could run concurrently with
		// this goroutine's last c.buf.Write, undermining awaited's own
		// documented guarantee ("never reads a partial capture racing
		// drain's last write") on exactly this path.
		_ = r.Close()
		<-copyDone
	}
}

// awaited reports c's captured text, waiting for drain to actually
// finish first. Every caller reaches this only after the direct child
// has already been reaped (see signalExited's doc), at which point drain
// is bounded by childStderrDrainTimeout at the latest, so this never
// blocks indefinitely.
func (c *capturedStderr) awaited() string {
	<-c.done
	return c.buf.String()
}

// boundedBuffer retains at most limit bytes written to it, silently
// discarding the rest, so capturing a child's stderr for diagnostics can
// never grow unbounded from a process this package does not control the
// output of. Write always reports having written every byte it was
// given (matching io.Writer's contract for a sink that may legitimately
// discard), so a child whose stderr exceeds limit is never treated as a
// broken pipe because of this. Guarded by mu because newAnnouncingChild
// now fills it from a goroutine that outlives Cmd.Wait() (see that
// function's doc): Wait() returning no longer happens-before the copy
// goroutine's last Write, so a caller reading String() right after Wait()
// is a genuine data race without this lock -- the bytes it misses from
// a copy goroutine still catching up are an accepted, harmless gap in a
// best-effort diagnostic; a torn read or write is not.
type boundedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		b.buf.Write(p)
	}
	return n, nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}

// knownChildStderrLines maps the static portion of each one-line
// diagnostic a runtime-under-test child's own code is documented to
// write to stderr on a known, handled failure (see
// spike/cmd/recovery/main.go's runChild and internal/engine's
// harness_shim_test.go child mode) to a fixed, safe classification.
// Every label here is a compile-time constant: none ever embeds any
// byte this package read from a child. The dynamic suffix some of
// these lines carry -- an engine or action name this process does not
// recognize, or (worst case) an arbitrary error from a real Engine
// implementation's Start/Resume/Approve/Cancel -- is exactly the part
// a prefix match stops short of, however that suffix is spelled,
// including any secret, path, or control character it might contain,
// and however the bounded capture happened to truncate it.
var knownChildStderrLines = []struct {
	prefix string
	label  string
}{
	{"recovery: child mode must be started by the parent process, not invoked directly", "recovery: child mode invoked directly"},
	{"recovery: unknown engine ", "recovery: unknown engine"},
	{"recovery: unknown action ", "recovery: unknown action"},
	{"recovery: action ", "recovery: action failed"},
	{"engine-harness: child mode requires -runtime-under-test", "engine-harness: missing -runtime-under-test flag"},
	{"engine-harness: child mode must be started by the harness, not invoked directly", "engine-harness: child mode invoked directly"},
	{"engine-harness: unknown engine ", "engine-harness: unknown engine"},
	{"engine-harness: unknown action ", "engine-harness: unknown action"},
	{"engine-harness: action ", "engine-harness: action failed"},
}

// actionKillPoint names the kill point a child action corresponds to,
// for the one action (of the cleanup-EPERM-eligible set, see
// actionFailureCleanupEPermPattern) runOneAttempt's K7 case attributes a
// specific kill point to; "resume" drives every restart, so it never
// maps to one single cause category here. "approve" is deliberately
// absent: no registered engine in this codebase (stub's four names,
// sqlitesm, dbos, internal/engine's "engine-adapter" test shim) ever
// calls a cleanup routine from Approve, only from Resume or Cancel, so
// an "approve" action can never genuinely carry this diagnostic (see
// actionFailureCleanupEPermPattern's op enum). "approve" is exactly the
// action actionFailureNoMatchingWaitPattern covers instead.
var actionKillPoint = map[string]string{"cancel": "K7"}

// actionFailureCleanupEPermPattern is the two shapes among "<prefix>:
// action %q on engine %q failed: ..." diagnostics (see
// spike/cmd/recovery/main.go's runChild and internal/engine's
// harness_shim_test.go) that classifyActionFailure is willing to
// decompose into structured fields instead of collapsing to
// classifyChildStderr's generic "action failed" label: a leftover-process
// EPERM, from either of this codebase's two independent cleanup call
// sites that can produce one --
//
//   - spike/harness/stub's cleanupLeftoverProcesses wrapping killGroup's
//     own wrapKillErr (see stub/common.go): "cleanupLeftoverProcesses:
//     role=<role>: signaling process group <pgid>: operation not
//     permitted", used only by this package's own synthetic stub engine.
//   - this package's own KillLeftoverProcesses wrapping wrapKillErr (see
//     invariant.go): "signaling pid <pgid> (role=\"<role>\"): operation
//     not permitted", the shape a real engine adapter's Resume actually
//     produces (e.g. internal/engine's shim, harness_engine_shim_test.go,
//     whose Resume calls this package's KillLeftoverProcesses directly
//     before ever touching stub) -- the genuine K2/K7-resume EPERM a
//     production run can hit, not merely a test fixture's invented shape.
//
// Both shapes wrap err's own Error() text directly after the pgid, with
// no intervening text of any kind: err is always exactly syscall.EPERM
// (killPID/killGroup only ever propagate a kill syscall's own error,
// filtered for ESRCH first), whose Error() is the fixed string "operation
// not permitted" -- so the pattern anchors ": operation not permitted"
// immediately after each shape's own pgid, rather than allowing an
// unbounded ".*" there a crafted or corrupted line could otherwise use to
// splice arbitrary text in before that fixed suffix and still match.
//
// op and engine are both restricted to this codebase's own fixed,
// verified enums -- never a free-form character class -- for the same
// reason: op to "cancel" and "resume", the only two actions any
// registered engine's cleanup call sites are ever reachable from (see
// actionKillPoint's doc; "start" and "approve" never call a cleanup
// routine in stub, sqlitesm, dbos, or internal/engine's shim), and
// engine to every name harness.Register is ever called with in this
// codebase (spike/harness/stub's four stub-* names, "sqlitesm", "dbos",
// and internal/engine's test-only "engine-adapter" shim) -- so a
// malicious, overlong, or merely unrecognized op or engine field can
// never be decomposed as though it were one of this package's own real
// producers; it falls through to the generic fallback below instead.
//
// Matching either shape is not by itself treated as proof the captured
// groups are safe to embed -- classifyActionFailure re-validates every
// one of them against a small, fixed, known-safe set before using any of
// them.
var actionFailureCleanupEPermPattern = regexp.MustCompile(
	`^(?P<prefix>recovery|engine-harness): action "(?P<op>cancel|resume)" on engine "(?P<engine>stub|stub-missing-marker|stub-double-approval|stub-leaked-child|sqlitesm|dbos|engine-adapter)" failed: (?:cleanupLeftoverProcesses: role=(?P<stubrole>[a-z]+): signaling process group (?P<stubpgid>\d{1,10}): operation not permitted|signaling pid (?P<realpgid>\d{1,10}) \(role="(?P<realrole>[a-z]+)"\): operation not permitted)$`,
)

// actionFailureCleanupEPermSubexpNames caches the pattern's named
// subexpressions once, rather than re-deriving them on every
// classifyCleanupEPerm call.
var actionFailureCleanupEPermSubexpNames = actionFailureCleanupEPermPattern.SubexpNames()

// actionFailureInvalidHomePattern matches the fixed, producer-level
// "invalid-home" diagnostic spike/cmd/recovery/main.go's runChild writes
// (via its own childFailureCause) when the real stub engine's
// validEnvHome check (spike/harness/stub/common.go) rejects env.Home
// before that attempt ever touches a state file. env.Home's own value
// is never part of this text: validEnvHome's error is the fixed
// sentinel ErrInvalidHome, whose wording never embeds env.Home, and
// runChild writes the literal word "invalid-home" here rather than that
// error's own %v text -- so this pattern has nothing dynamic to leak
// even if ErrInvalidHome's wording changes later. engine is restricted
// to stub's four registered names, the only engines backed by
// validEnvHome; op covers every action stub's own Start/Resume/Approve/
// Cancel can be invoked as, since validEnvHome guards a state file each
// of them touches (see spike/harness/stub/engine.go).
var actionFailureInvalidHomePattern = regexp.MustCompile(
	`^(?P<prefix>recovery|engine-harness): action "(?P<op>start|resume|approve|cancel)" on engine "(?P<engine>stub|stub-missing-marker|stub-double-approval|stub-leaked-child)" failed: invalid-home$`,
)

// actionFailureNoMatchingWaitPattern matches the fixed, producer-level
// "no-matching-wait" diagnostic internal/engine's harness shim
// (harness_shim_test.go's runHarnessChild, via its own
// harnessChildFailureCause) writes when the real engine-adapter's
// Approve delivers a decision through this module's own Engine.Send and
// Send returns its documented, exported sentinel
// (engine.ErrNoMatchingWait) -- a late or mismatched decision for a run
// no longer waiting at that gate/attempt. Send is only ever called from
// Approve (see harness_engine_shim_test.go's shimEngine.Approve), so op
// is restricted to "approve" -- the one action actionKillPoint's own doc
// says can never carry a cleanup-EPERM diagnostic, and exactly the one
// that can carry this one instead; engine-adapter is the only
// registered name backed by this module's Engine.
var actionFailureNoMatchingWaitPattern = regexp.MustCompile(
	`^(?P<prefix>recovery|engine-harness): action "(?P<op>approve)" on engine "(?P<engine>engine-adapter)" failed: no-matching-wait$`,
)

// actionFailureResumeStagePattern matches the fixed, producer-level
// "k2-resume-stage=<stage> class=<class>" diagnostic internal/engine's
// harness shim (harness_engine_shim_test.go's shimEngine.Resume, via its
// own k2TagResumeStage) writes when one of its own Resume steps -- every
// step but the leftover-cleanup sweep, already covered by
// actionFailureCleanupEPermPattern above -- fails: which step (a fixed,
// hardcoded enum closing the K2 resume-stage discriminator gap, Factory
// #100) and k2ResumeStageClass's own bounded error class, never the
// wrapped error's own text (a path, a secret, arbitrary content from the
// real adapter's dependencies). engine-adapter is the only registered
// name backed by that shim; prefix is "engine-harness" only, since
// spike/cmd/recovery's stub-based engines never produce this shape.
var actionFailureResumeStagePattern = regexp.MustCompile(
	`^(?P<prefix>engine-harness): action "resume" on engine "(?P<engine>engine-adapter)" failed: k2-resume-stage=(?P<stage>open|read-attempt|reset|commit-record|recover|settle) class=(?P<class>deadline|EPERM|ESRCH|no-rows|not-exist|error): `,
)

// classifyResumeStage decomposes line against actionFailureResumeStagePattern
// into a diagnostic carrying the specific Resume step that failed and its
// bounded error class, instead of collapsing it to classifyChildStderr's
// generic "unrecognized diagnostic" fallback. Both captured fields come
// from the pattern's own restricted enum, never a free-form character
// class.
func classifyResumeStage(line string) (label string, ok bool) {
	m := actionFailureResumeStagePattern.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	names := actionFailureResumeStagePattern.SubexpNames()
	group := func(name string) string {
		for i, n := range names {
			if n == name && m[i] != "" {
				return m[i]
			}
		}
		return ""
	}
	prefix, engine, stage, class := group("prefix"), group("engine"), group("stage"), group("class")
	return fmt.Sprintf("%s: action failed (op=resume engine=%s stage=%s class=%s)", prefix, engine, stage, class), true
}

// actionFailureCleanupStagePattern matches the fixed, producer-level
// "cleanup-stage=<class>" diagnostic internal/engine's harness shim
// (harness_engine_shim_test.go's shimEngine.Resume, via its own
// harness.TagCleanupFailure) writes when its leading leftover-cleanup
// sweep (KillLeftoverProcesses) fails for any reason other than the one
// shape actionFailureCleanupEPermPattern already decomposes with more
// detail (an agent-role group signal EPERM) -- closing the K2 cleanup
// classification gap next to actionFailureResumeStagePattern's own
// (Factory #100). class is CleanupFailureClass's own fixed, bounded enum,
// never the wrapped error's own text. engine-adapter/prefix are
// restricted exactly as actionFailureResumeStagePattern's are, for the
// same reasons.
var actionFailureCleanupStagePattern = regexp.MustCompile(
	`^(?P<prefix>engine-harness): action "resume" on engine "(?P<engine>engine-adapter)" failed: cleanup-stage=(?P<class>deadline|identity|evidence|child-evidence|other): `,
)

// classifyCleanupStage decomposes line against actionFailureCleanupStagePattern
// into a diagnostic carrying the bounded cleanup-failure class, instead of
// collapsing it to classifyChildStderr's generic "unrecognized diagnostic"
// fallback. The captured field comes from the pattern's own restricted
// enum, never a free-form character class.
func classifyCleanupStage(line string) (label string, ok bool) {
	m := actionFailureCleanupStagePattern.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	names := actionFailureCleanupStagePattern.SubexpNames()
	group := func(name string) string {
		for i, n := range names {
			if n == name && m[i] != "" {
				return m[i]
			}
		}
		return ""
	}
	prefix, engine, class := group("prefix"), group("engine"), group("class")
	return fmt.Sprintf("%s: action failed (op=resume engine=%s cleanup=%s)", prefix, engine, class), true
}

// classifyFixedCauseMatch decomposes line against pattern -- one of the
// fixed, literal-suffix shapes above, each written only by this
// codebase's own producer-side diagnostic code, never by formatting an
// arbitrary error's %v text -- into a label carrying cause plus the
// matched op and engine fields. Both captured fields come from
// pattern's own restricted enum (never a free-form character class), so
// embedding them is exactly as safe as classifyCleanupEPerm's existing
// op/engine fields.
func classifyFixedCauseMatch(line string, pattern *regexp.Regexp, cause string) (label string, ok bool) {
	m := pattern.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	names := pattern.SubexpNames()
	group := func(name string) string {
		for i, n := range names {
			if n == name && m[i] != "" {
				return m[i]
			}
		}
		return ""
	}
	prefix, op, engine := group("prefix"), group("op"), group("engine")
	return fmt.Sprintf("%s: action failed (op=%s engine=%s cause=%s)", prefix, op, engine, cause), true
}

// classifyActionFailure decomposes line into a diagnostic that preserves
// structured, pre-validated fields instead of collapsing it to the same
// undifferentiated label as every other action failure: classifyCleanupEPerm's
// cleanup-EPERM decomposition, or one of the two fixed producer-level
// causes (invalid-home, no-matching-wait) classifyFixedCauseMatch
// recognizes. Anything that matches none of these reports ok=false so
// the caller falls back to the generic label, never a partial or
// best-guess decomposition -- in particular, the arbitrary text a real
// Engine implementation's error can otherwise carry (a path, a secret,
// a control character) never reaches this far.
func classifyActionFailure(line string) (label string, ok bool) {
	if label, ok := classifyCleanupEPerm(line); ok {
		return label, true
	}
	if label, ok := classifyResumeStage(line); ok {
		return label, true
	}
	if label, ok := classifyCleanupStage(line); ok {
		return label, true
	}
	if label, ok := classifyFixedCauseMatch(line, actionFailureInvalidHomePattern, "invalid-home"); ok {
		return label, true
	}
	if label, ok := classifyFixedCauseMatch(line, actionFailureNoMatchingWaitPattern, "no-matching-wait"); ok {
		return label, true
	}
	return "", false
}

// classifyCleanupEPerm decomposes line into a diagnostic that preserves
// the operation, its kill-point cause category (K7 for cancel; resume
// has none of its own, see actionKillPoint), the engine name, the role
// and the numeric process-group id of a cleanupLeftoverProcesses EPERM
// failure -- the one documented residual
// risk of this package's own macOS process cleanup (signaling a pgid the
// OS has since reused) -- instead of collapsing it to the same
// undifferentiated label as every other action failure. Every field is
// re-validated here after the regex match (the role against
// classifyRole's fixed enum; the pgid parsed back to confirm it does not
// overflow); line itself is never otherwise trusted. Anything that does
// not match this exact shape, or whose role is not "agent", reports
// ok=false so the caller falls back to the generic label, never a
// partial or best-guess decomposition -- in particular, the arbitrary
// text a real Engine implementation's error can otherwise carry (a path,
// a secret, a control character) never reaches this far.
func classifyCleanupEPerm(line string) (label string, ok bool) {
	m := actionFailureCleanupEPermPattern.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	group := func(name string) string {
		for i, n := range actionFailureCleanupEPermSubexpNames {
			if n == name && m[i] != "" {
				return m[i]
			}
		}
		return ""
	}
	prefix, op, engine := group("prefix"), group("op"), group("engine")
	role := group("stubrole") + group("realrole") // the pattern's alternation guarantees at most one is ever non-empty
	pgidStr := group("stubpgid") + group("realpgid")
	if classifyRole(role) != "agent" {
		return "", false
	}
	pgid, err := strconv.Atoi(pgidStr)
	if err != nil {
		return "", false
	}
	cause := op
	if kp, isKillPointAction := actionKillPoint[op]; isKillPointAction {
		cause = op + "/" + kp
	}
	return fmt.Sprintf("%s: action failed (op=%s engine=%s role=agent pgid=%d errno=EPERM)", prefix, cause, engine, pgid), true
}

// classifyChildStderr reduces s -- a captured, bounded child-stderr
// string -- to a diagnostic safe to embed in a harness-level error or CI
// log: classifyActionFailure's structured decomposition when it applies,
// otherwise a fixed label if s's first line starts with one of
// knownChildStderrLines's prefixes, or a byte count otherwise. Never the
// content. A runtime-under-test child's stderr is not limited to this
// package's own known diagnostic lines -- it is whatever the real agent
// process or command that child launched wrote, which can include
// secrets, filesystem paths, or terminal control sequences, none of
// which this package has any business reproducing, and a line that
// merely starts with a recognized prefix is no exception: only the
// fixed label (or classifyActionFailure's validated fields) is ever
// returned, never the prefix-matched line itself.
func classifyChildStderr(s string) string {
	if s == "" {
		return ""
	}
	line := s
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if label, ok := classifyActionFailure(line); ok {
		return label
	}
	for _, k := range knownChildStderrLines {
		if strings.HasPrefix(line, k.prefix) {
			return k.label
		}
	}
	return fmt.Sprintf("unrecognized diagnostic (%d bytes)", len(s))
}

// stderrSuffix formats stderr's classified diagnostic for appending to
// an error message, or "" if nothing was captured, so a failure with no
// stderr output reads exactly as it did before this diagnostic existed.
func stderrSuffix(stderr *capturedStderr) string {
	s := classifyChildStderr(stderr.awaited())
	if s == "" {
		return ""
	}
	return fmt.Sprintf(" (child stderr: %s)", s)
}

// newAnnouncingChild starts binary with args wired through the fd-3/fd-4
// announcing protocol (StartAnnouncingProcess), capturing its stderr,
// bounded, for diagnostics if it fails. It is the one seam startChild
// goes through, kept separate so it can be driven directly, against an
// arbitrary binary and argument list, without needing a full childFlags
// value.
func newAnnouncingChild(ctx context.Context, binary string, args []string) (*AnnouncingProcess, *capturedStderr, error) {
	cmd := exec.CommandContext(ctx, binary, args...) //nolint:gosec // binary/args are harness-controlled, never external input
	// Its own process group (pgid == its own PID), distinct from this test
	// process's group, so that a harness-level failure elsewhere in this
	// file can safely SIGKILL that whole group (KillProcessGroupUntilDead)
	// to guarantee the child is gone without any risk of also signaling
	// this process's own group. This does not change what a kill point
	// test (AnnouncingProcess.Kill) does -- that still signals just the
	// one process, by design, so a real SIGKILL's inability to reach an
	// already-spawned child stays exactly what I5 exercises.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// cmd.Stderr is wired through our own os.Pipe, exactly as
	// StartAnnouncingProcess already wires fd 3/4, rather than handed a
	// plain io.Writer: if it were, the exec package would pipe it through
	// its own internal goroutine and Wait() would block until that pipe's
	// read side reaches EOF -- which never happens if a descendant the
	// child forked (without itself closing the fd on exec) still holds
	// the write end open, even long after the directly-exec'd child has
	// exited. Reading stderrR ourselves, in a goroutine Wait() never
	// joins, means Wait() returns the moment the direct child exits,
	// whatever any inherited descendant still has open; capturedStderr.
	// drain bounds that goroutine's (and stderrR's) own lifetime via
	// childStderrDrainTimeout, so a misbehaving descendant can delay,
	// never prevent, both from ending.
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = stderrW

	ap, err := StartAnnouncingProcess(cmd)
	_ = stderrW.Close() // the started process (and anything it forks) holds its own copy; this one must not.
	if err != nil {
		_ = stderrR.Close()
		return nil, nil, err
	}

	stderr := newCapturedStderr(maxCapturedChildStderrBytes)
	go stderr.drain(stderrR)

	return ap, stderr, nil
}

func startChild(ctx context.Context, binary string, f childFlags) (*AnnouncingProcess, *capturedStderr, error) {
	return newAnnouncingChild(ctx, binary, f.args())
}

// killChildAndWait guarantees ap's child is dead before returning, by
// SIGKILLing its whole process group (safe: startChild gives each child
// its own, via Setpgid) rather than trusting ap.Wait() alone to return
// promptly. It is used on every otherwise-unrecoverable error path
// below, in place of a bare ap.Wait(): abandoning the fd-3/fd-4
// rendezvous (giving up on reading announcements, or failing to send an
// Ack) can leave the child blocked reading its own ack channel for an
// Ack this process has already given up sending, and this process's own
// correctness must never depend on the child noticing that on its own
// and exiting. Unlike AnnouncingProcess.Kill (used at an intended kill
// point, where signaling only the one process, not everything it may
// have spawned, is the point), this is a harness-level bailout, so
// killing more than that one process is correct here. stderr may be nil
// (a caller with no paired capturedStderr, e.g. a test driving a bare
// AnnouncingProcess directly); otherwise this always calls
// stderr.signalExited after reaping the child, the same obligation every
// other ap.Wait() call site in this package carries.
func killChildAndWait(ap *AnnouncingProcess, stderr *capturedStderr) {
	if ap.Cmd.Process != nil {
		_ = KillProcessGroupUntilDead(ap.Cmd.Process.Pid, 5*time.Second)
	}
	_ = ap.Wait()
	if stderr != nil {
		stderr.signalExited()
	}
}

// runChildKilledAt starts the runtime-under-test, Acks every kill-point
// announcement that is not target, and sends it a real SIGKILL -- not a
// race, a rendezvous, per Announcer's ack-channel doc -- the instant it
// announces target, while it is still blocked there. It returns the
// instant the kill was sent, the anchor runRestartTrackingStatus's
// latency measurement and CheckI4 both measure from.
// killAt is the instant target's announcement was observed (ap.Events.Next
// returning it -- the Scan() call verification.md's AC2 measures from);
// killConfirmedAt is the instant ap.Wait() -- confirming the process is
// actually dead, not merely signaled -- returned. AC2's 200ms bound is on
// killConfirmedAt.Sub(killAt), the gap between those two calls, not on
// this function's own total running time (restart and invariant checks
// never happen here, let alone belong in that bound).
func runChildKilledAt(ctx context.Context, binary string, f childFlags, target KillPoint) (killAt, killConfirmedAt time.Time, err error) {
	ap, stderr, err := startChild(ctx, binary, f)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}

	killed := false
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			// Abandoning the rendezvous here can leave the child blocked
			// reading its own ack channel for an Ack this process has
			// now given up sending; killChildAndWait guarantees it is
			// dead instead of trusting it to notice and exit on its own.
			killChildAndWait(ap, stderr)
			return time.Time{}, time.Time{}, fmt.Errorf("reading announcements (action %s): %w", f.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if ev.KillPoint == string(target) {
			killAt = time.Now()
			if err := ap.Kill(); err != nil {
				killChildAndWait(ap, stderr)
				return time.Time{}, time.Time{}, fmt.Errorf("sending SIGKILL (action %s, target %s): %w", f.action, target, err)
			}
			killed = true
			break
		}
		if err := ap.Ack(); err != nil {
			killChildAndWait(ap, stderr)
			return time.Time{}, time.Time{}, fmt.Errorf("acking past %s (action %s): %w", ev.KillPoint, f.action, err)
		}
	}
	_ = ap.Wait() // the kill makes this an expected non-nil error; nothing to assert on.
	stderr.signalExited()
	killConfirmedAt = time.Now()

	if !killed {
		return time.Time{}, time.Time{}, fmt.Errorf("child (action %s) exited before ever announcing %s%s", f.action, target, stderrSuffix(stderr))
	}
	return killAt, killConfirmedAt, nil
}

// runChildToCompletion starts the runtime-under-test, Acks every
// kill-point announcement so it runs uninterrupted, and waits for a
// normal exit -- used to drive a run to waiting_approval before a second,
// killed child exercises K6/K7.
func runChildToCompletion(ctx context.Context, binary string, f childFlags) error {
	ap, stderr, err := startChild(ctx, binary, f)
	if err != nil {
		return err
	}
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			killChildAndWait(ap, stderr)
			return fmt.Errorf("reading announcements (action %s): %w", f.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if err := ap.Ack(); err != nil {
			killChildAndWait(ap, stderr)
			return fmt.Errorf("acking past %s (action %s): %w", ev.KillPoint, f.action, err)
		}
	}
	waitErr := ap.Wait()
	stderr.signalExited()
	if waitErr != nil {
		return fmt.Errorf("child (action %s) failed: %w%s", f.action, waitErr, stderrSuffix(stderr))
	}
	return nil
}

// runRestartTrackingStatus starts the restarted runtime-under-test (the
// resume action), Acking every kill-point announcement it passes through
// on its way back to completion, and concurrently runs CheckI4 against
// the status events it reports on fd 3 as they arrive in real time. It
// waits for the process to fully exit before returning, so callers never
// check I1/I2/I3/I5 against state the resumed process has not finished
// writing yet, even though CheckI4 itself may already have observed
// recovery (a status announcement) before that. i4Timeout is I4Timeout
// in every production caller; tests needing a bound shorter than the
// real 30s recovery window pass their own.
func runRestartTrackingStatus(ctx context.Context, binary string, f childFlags, killAt time.Time, i4Timeout time.Duration) (latencyMS int64, i4ok bool, i4detail string, resumeStageClass string, err error) {
	ap, stderr, err := startChild(ctx, binary, f)
	if err != nil {
		return 0, false, "", "", err
	}

	statusCh := make(chan string, 16)
	readerDone := make(chan struct{})
	var readerErr error
	go func() {
		defer close(readerDone)
		for {
			ev, ok, err := ap.Events.Next()
			if err != nil {
				// A real transport failure, never treated the same as a
				// clean EOF (ok=false, err=nil, the normal end of the
				// stream once the child has fully exited): recorded
				// for the caller to surface as a harness error, not
				// silently discarded, since CheckI4 passing or failing
				// on whatever statuses happened to arrive before this
				// would otherwise hide a broken read.
				readerErr = err
				return
			}
			if !ok {
				return
			}
			if ev.KillPoint != "" {
				// Acked synchronously, before the next Next() call, so
				// Wait() (which closes the ack channel) never races
				// ahead of an Ack this process is still owed: see
				// readerDone below.
				_ = ap.Ack()
				continue
			}
			if ev.Status != "" {
				statusCh <- ev.Status
			}
		}
	}()

	var sawStatus bool
	var firstStatusAt time.Time
	poll := func() (string, error) {
		select {
		case s := <-statusCh:
			if !sawStatus {
				sawStatus = true
				firstStatusAt = time.Now()
			}
			return s, nil
		default:
			return "", nil
		}
	}

	i4Done := make(chan struct{})
	var i4OkLocal bool
	var i4DetailLocal string
	go func() {
		i4OkLocal, i4DetailLocal = CheckI4(poll, i4Timeout)
		close(i4Done)
	}()

	// The reader reaching EOF or a real error means the child closed (or
	// can no longer be trusted to still hold open) fd 3; either way, it
	// is safe to call Wait() now, whose ack.Close() would otherwise race
	// a still-pending Ack and deliver the child a premature EOF on its
	// own ack read mid-flight if called any earlier.
	<-readerDone
	if readerErr != nil {
		killChildAndWait(ap, stderr)
		<-i4Done
		return 0, false, "", "", fmt.Errorf("reading announcements during restart (action %s): %w", f.action, readerErr)
	}
	// A restart's exit code is deliberately not turned into a status, and
	// never changes i4ok: whether this restart recovered is exactly what
	// CheckI4 decides from whatever real statuses the resumed process
	// itself reported on fd 3, nothing more. waitErr is kept only to
	// enrich i4detail below when no status ever arrived, so an I4 timeout
	// caused by the resumed process dying -- including a *clean* exit 0
	// that never reported anything, every bit as much as a crash, e.g.
	// the documented EPERM residual risk of KillLeftoverProcesses/
	// cleanupLeftoverProcesses signaling a reused PID -- is traceable
	// instead of reading identically to one still genuinely in progress.
	waitErr := ap.Wait()
	stderr.signalExited()
	<-i4Done

	// No status line ever means I4 cannot tell whether this restart
	// actually recovered -- CheckI4 already reflects that by failing on
	// timeout above, once the deadline has passed. Latency only means
	// anything relative to a real reported status; synthesizing one
	// from the moment the process happened to exit would claim recovery
	// was observed when it never was. The exit outcome is folded into
	// the detail unconditionally, including the silent (waitErr == nil,
	// exit 0) case: without it, a restart that exited cleanly without
	// ever reporting a status reads identically to one still hung past
	// the deadline, which is exactly the distinction this detail exists
	// to preserve.
	if !sawStatus {
		exitDesc := "with exit status 0 and no error, but never reported a status"
		if waitErr != nil {
			exitDesc = fmt.Sprintf("with error: %v", waitErr)
		}
		detail := fmt.Sprintf("%s; child (action %s) exited %s%s", i4DetailLocal, f.action, exitDesc, stderrSuffix(stderr))
		// classifyChildStderr(stderr.awaited()) only ever returns one of
		// its own fixed, bounded labels or a byte count (run.go's own
		// doc on classifyChildStderr) -- never i4DetailLocal, waitErr's
		// text, or lastStatus (CheckI4's own %q embed of poll's return
		// value, invariant.go), all three of which detail above still
		// carries and which k2FailureEvidence's resumeStage parameter
		// must never see. awaited() has already been called once, by
		// stderrSuffix above, so this adds no new synchronization here.
		return 0, i4OkLocal, detail, classifyChildStderr(stderr.awaited()), nil
	}
	// sawStatus means the resumed process reported at least one real
	// status: whatever it failed at (if I4 still timed out) is not one of
	// shimEngine.Resume's own early steps k2TagResumeStage covers, so
	// there is no fixed stage classification to report, and -- unlike the
	// !sawStatus branch above -- stderr.awaited() has not already been
	// forced to complete on this path; calling it here for the first time
	// would add a new wait (up to childStderrDrainTimeout) this function
	// never had on what can be the ordinary success path, so it is
	// deliberately left uncomputed.
	return firstStatusAt.Sub(killAt).Milliseconds(), i4OkLocal, i4DetailLocal, "", nil
}

// runOneAttempt drives one (killPoint, iteration) attempt end to end: a
// fresh ONRISE_HOME-shaped temp directory, a fresh fake GitHub process,
// the runtime-under-test killed at killPoint (via an uninterrupted Start
// first, for K6/K7), a restart tracked for I4 and latency, and all five
// invariant checks against the resulting on-disk state.
func runOneAttempt(ctx context.Context, p RunParams, kp KillPoint, iteration int) (record *RunRecord, runErr error) {
	seed := deriveSeed(p.Seed, kp, iteration)

	home, err := os.MkdirTemp("", "recovery-home-")
	if err != nil {
		return nil, err
	}
	// Always check recorded processes before removing their identity records.
	// Keep those records and report the error if cleanup cannot prove absence.
	defer func() {
		runErr = errors.Join(runErr, cleanupAttemptHome(home))
	}()

	worktreeDir := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktreeDir, 0o750); err != nil {
		return nil, err
	}

	addr, logPath, stopGitHub, err := startFakeGitHub(ctx, p.GitHubBinary, home)
	if err != nil {
		return nil, err
	}
	defer stopGitHub()

	f := childFlags{
		engine:      p.Engine,
		home:        home,
		worktree:    worktreeDir,
		githubAddr:  addr,
		agentBinary: p.AgentBinary,
		runID:       fmt.Sprintf("run-%d", seed),
		step:        string(kp),
		attemptID:   fmt.Sprintf("attempt-%d", seed),
	}

	var killAt time.Time
	switch kp {
	case "K1", "K2", "K3", "K4", "K5":
		f.action = "start"
		killAt, _, err = runChildKilledAt(ctx, p.Binary, f, kp)
	case "K6":
		startF := f
		startF.action = "start"
		if err = runChildToCompletion(ctx, p.Binary, startF); err != nil {
			return nil, fmt.Errorf("uninterrupted start before K6: %w", err)
		}
		f.action = "approve"
		f.gate = "g1"
		f.approver = "alice"
		f.approved = true
		killAt, _, err = runChildKilledAt(ctx, p.Binary, f, kp)
	case "K7":
		startF := f
		startF.action = "start"
		if err = runChildToCompletion(ctx, p.Binary, startF); err != nil {
			return nil, fmt.Errorf("uninterrupted start before K7: %w", err)
		}
		f.action = "cancel"
		killAt, _, err = runChildKilledAt(ctx, p.Binary, f, kp)
	default:
		return nil, fmt.Errorf("unknown kill point %q", kp)
	}
	if err != nil {
		return nil, fmt.Errorf("killing at %s: %w", kp, err)
	}

	resumeF := f
	resumeF.action = "resume"
	latencyMS, i4ok, i4detail, resumeStageClass, err := runRestartTrackingStatus(ctx, p.Binary, resumeF, killAt, I4Timeout)
	if err != nil {
		return nil, fmt.Errorf("restart after %s: %w", kp, err)
	}

	rec, err := checkAllInvariants(home, worktreeDir, logPath, iteration, seed, latencyMS, i4ok, i4detail)
	if err != nil {
		return nil, err
	}
	if p.Engine == "engine-adapter" && os.Getenv("ONRISE_K2_FAILURE_EVIDENCE") == "1" && kp == "K2" && !rec.InvariantResults["I2"] {
		// resumeStageClass only -- never i4detail, which still embeds
		// CheckI4's own unvalidated status text and exit description
		// (see runRestartTrackingStatus's own doc on why those two
		// stay separate).
		fmt.Fprintln(os.Stderr, k2FailureEvidence(rec, home, worktreeDir, resumeStageClass))
	}
	return rec, nil
}

func cleanupAttemptHome(home string) error {
	if err := KillLeftoverProcesses(ProcsPath(home), 5*time.Second); err != nil {
		return fmt.Errorf("cleanup recorded processes: %w", err)
	}
	if err := os.RemoveAll(home); err != nil {
		return fmt.Errorf("remove attempt home: %w", err)
	}
	return nil
}

// k2FailureEvidence reads only the fake agent's known edit file and the
// test shim's one-byte Resume exit record. It reports counts, never
// contents. resumeStage must be either "" or classifyChildStderr's own
// return value for this attempt's resumed child (run.go's doc on that
// function: always one of a small fixed set of labels, or a byte count --
// never a raw error, stderr, path or arbitrary content) -- never
// runRestartTrackingStatus's i4detail, which still carries CheckI4's own
// unvalidated %q-embedded status (a string the runtime-under-test child
// fully controls over fd 3, invariant.go's CheckI4 and killpoint.go's
// Announcer.Status) and exit-description prose, and which review pass 1
// flagged this function must never see, even as the sole discriminator
// for I2 -- not I4 -- failing (Factory #100). An empty resumeStage reports
// as "none".
func k2FailureEvidence(rec *RunRecord, home, worktree, resumeStage string) string {
	editPath := filepath.Join(worktree, "agent-edit.txt")
	state := "present"
	var original, replay, unknown int
	info, err := os.Lstat(editPath)
	switch {
	case os.IsNotExist(err):
		state = "missing"
	case err != nil || !info.Mode().IsRegular() || info.Size() > 4096:
		state = "unavailable"
	default:
		f, openErr := os.Open(editPath) //nolint:gosec // fixed fixture name under this attempt's private worktree; contents are counted, never printed
		if openErr != nil {
			state = "unavailable"
		} else {
			data, readErr := io.ReadAll(io.LimitReader(f, 4097))
			_ = f.Close()
			if readErr != nil || len(data) > 4096 {
				state = "unavailable"
			} else {
				for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
					switch line {
					case "edited by original":
						original++
					case "edited by replay":
						replay++
					default:
						unknown++
					}
				}
			}
		}
	}
	resumeExit := "unknown"
	if info, err := os.Lstat(filepath.Join(home, "k2-resume-outcome.txt")); err == nil && info.Mode().IsRegular() && info.Size() == 1 {
		if data, err := os.ReadFile(filepath.Join(home, "k2-resume-outcome.txt")); err == nil && len(data) == 1 && (data[0] == '0' || data[0] == '1' || data[0] == '2') { //nolint:gosec // fixed one-byte fixture under this attempt's private home
			resumeExit = string(data)
		}
	}
	stage := resumeStage
	if stage == "" {
		stage = "none"
	}
	return fmt.Sprintf("K2 failure evidence: edit_file=%s original=%d replay=%d unknown=%d resume_exit=%s I4=%v I5=%v resume_stage=%s", state, original, replay, unknown, resumeExit, rec.InvariantResults["I4"], rec.InvariantResults["I5"], stage)
}

// checkAllInvariants runs I1..I5 against one attempt's on-disk state and
// builds its RunRecord, recording an explicit result for every invariant
// (AC3) and the first-failing one (in I1..I5 order) as the record's
// overall outcome.
func checkAllInvariants(home, worktreeDir, logPath string, iteration int, seed, latencyMS int64, i4ok bool, i4detail string) (*RunRecord, error) {
	ghLog, err := ghlog.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ghLog.Close() }()
	i1ok, i1detail := CheckI1(ghLog)

	base, result, err := LoadCommits(home)
	if err != nil {
		return nil, fmt.Errorf("loading commits for I2: %w", err)
	}
	i2ok, i2detail := CheckI2(worktreeDir, base, result, false)

	i3ok, i3detail := CheckI3(home)

	i5ok, i5detail := CheckI5(ProcsPath(home))

	results := map[string]bool{"I1": i1ok, "I2": i2ok, "I3": i3ok, "I4": i4ok, "I5": i5ok}
	details := map[string]string{"I1": i1detail, "I2": i2detail, "I3": i3detail, "I4": i4detail, "I5": i5detail}

	pass := true
	failedInvariant := ""
	failDetail := ""
	for _, inv := range []string{"I1", "I2", "I3", "I4", "I5"} {
		if !results[inv] {
			pass = false
			if failedInvariant == "" {
				failedInvariant = inv
				failDetail = details[inv]
			}
		}
	}

	return &RunRecord{
		Iteration:        iteration,
		Seed:             seed,
		Pass:             pass,
		FailedInvariant:  failedInvariant,
		Detail:           failDetail,
		Restarted:        true,
		RestartLatencyMS: latencyMS,
		InvariantResults: results,
	}, nil
}

// startFakeGitHub reserves a free loopback port, starts binary bound to
// it with its log under home, and waits for it to come up, returning the
// address (with an http:// prefix, ready for Env.GitHubAddr), the on-disk
// log path, and a stop function.
func startFakeGitHub(ctx context.Context, binary, home string) (addr, logPath string, stop func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", nil, err
	}
	rawAddr := l.Addr().String()
	if err := l.Close(); err != nil {
		return "", "", nil, err
	}

	logPath = filepath.Join(home, "fakegithub.log.jsonl")
	cmd := exec.CommandContext(ctx, binary, "-addr="+rawAddr, "-log="+logPath) //nolint:gosec // binary is the harness-built fakegithub binary; rawAddr/logPath are harness-controlled
	if err := cmd.Start(); err != nil {
		return "", "", nil, err
	}
	stop = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }

	if err := waitForFakeGitHub(rawAddr); err != nil {
		stop()
		return "", "", nil, err
	}
	return "http://" + rawAddr, logPath, stop, nil
}

func waitForFakeGitHub(addr string) error {
	deadline := time.Now().Add(2 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/comments") //nolint:gosec // addr is a loopback address this process just reserved
		if err == nil {
			_ = resp.Body.Close()
			return nil
		}
		lastErr = err
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("fakegithub at %s never came up: %w", addr, lastErr)
}
