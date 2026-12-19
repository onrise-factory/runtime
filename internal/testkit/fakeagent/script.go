package fakeagent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ScriptEnv names the environment variable that holds a script path. It is
// read when no -script flag is given, so the fake agent can be installed as
// a real CLI's name and still follow a script whatever arguments it gets.
const ScriptEnv = "ONRISE_FAKE_AGENT_SCRIPT"

// Step kinds a script may use.
const (
	StepEdit  = "edit"  // write Content to Path, relative to the working directory
	StepJSONL = "jsonl" // write Line as one transcript line to stdout
	StepSpawn = "spawn" // start Args as a child; with no Args, a copy of self that sleeps Duration
	StepSleep = "sleep" // sleep Duration
	StepRead  = "read"  // try to read Path and write the result as one line to stdout
	StepExit  = "exit"  // exit with Code
)

// Script is the JSON document the fake agent follows: Steps run in order.
// A script that runs out of steps exits 0.
type Script struct {
	Steps []Step `json:"steps"`
}

// Step is one scripted action. Which fields apply depends on Kind.
type Step struct {
	Kind     string          `json:"kind"`
	Path     string          `json:"path,omitempty"`
	Content  string          `json:"content,omitempty"`
	Line     json.RawMessage `json:"line,omitempty"`
	Args     []string        `json:"args,omitempty"`
	Wait     bool            `json:"wait,omitempty"`
	Duration string          `json:"duration,omitempty"`
	Code     int             `json:"code,omitempty"`
}

// ReadResult is the line a read step writes to stdout.
type ReadResult struct {
	Type  string `json:"type"` // always "fakeagent_read"
	Path  string `json:"path"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// SpawnResult is the line a spawn step writes to stdout.
type SpawnResult struct {
	Type string `json:"type"` // always "fakeagent_spawn"
	PID  int    `json:"pid"`
	Code int    `json:"code"` // the child's exit code, when the step waits
}

// LoadScript reads and validates the script at path.
func LoadScript(path string) (*Script, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the script path is chosen by the test that runs the fake agent
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s Script
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("trailing data after the script")
	}
	for i, st := range s.Steps {
		if err := st.validate(); err != nil {
			return nil, fmt.Errorf("step %d (%q): %w", i+1, st.Kind, err)
		}
	}
	return &s, nil
}

func (st Step) validate() error {
	switch st.Kind {
	case StepEdit:
		if !filepath.IsLocal(st.Path) {
			return fmt.Errorf("path %q is not inside the working directory", st.Path)
		}
	case StepJSONL:
		if !json.Valid(st.Line) {
			return errors.New("line is missing or not valid JSON")
		}
	case StepRead:
		if st.Path == "" {
			return errors.New("path is empty")
		}
	case StepSleep, StepSpawn:
		if st.Duration == "" {
			return nil
		}
		if _, err := time.ParseDuration(st.Duration); err != nil {
			return err
		}
	case StepExit:
	default:
		return errors.New("unknown step kind")
	}
	return nil
}

// RunScript loads the script at path and runs it with dir as the working
// directory (empty means the current one). It returns the exit code: 2 if
// the script is missing or malformed, with a message naming path on stderr.
func RunScript(path, dir string, stdout, stderr io.Writer) int {
	if dir == "" {
		dir = "."
	}
	s, err := LoadScript(path)
	var root *os.Root
	if err == nil {
		root, err = os.OpenRoot(dir)
	}
	if err == nil {
		defer func() { _ = root.Close() }()
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fakeagent: script %s: %v\n", path, err)
		return 2
	}
	enc := json.NewEncoder(stdout)
	for i, st := range s.Steps {
		code, done, err := st.run(dir, root, stdout, enc)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "fakeagent: script %s: step %d (%s): %v\n", path, i+1, st.Kind, err)
			if errors.Is(err, errEscapes) {
				return 2
			}
			return 1
		}
		if done {
			return code
		}
	}
	return 0
}

// errEscapes marks an edit refused, when it runs, because its path leaves
// the working directory through a symlink. The script is then malformed.
var errEscapes = errors.New("path leaves the working directory")

// run performs one step. done reports that the script should stop with code.
func (st Step) run(dir string, root *os.Root, stdout io.Writer, enc *json.Encoder) (code int, done bool, err error) {
	switch st.Kind {
	case StepEdit:
		// Writing through root refuses an escape too; checking first lets
		// the refusal be told apart from an ordinary write error.
		if _, err := root.Stat(st.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, false, fmt.Errorf("%w: %w", errEscapes, err)
		}
		if err := root.MkdirAll(filepath.Dir(st.Path), 0o750); err != nil {
			return 0, false, err
		}
		return 0, false, root.WriteFile(st.Path, []byte(st.Content), 0o600)
	case StepJSONL:
		var line bytes.Buffer
		if err := json.Compact(&line, st.Line); err != nil {
			return 0, false, err
		}
		line.WriteByte('\n')
		_, err := stdout.Write(line.Bytes())
		return 0, false, err
	case StepRead:
		target := st.Path
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		res := ReadResult{Type: "fakeagent_read", Path: st.Path, OK: true}
		if _, err := os.ReadFile(target); err != nil { //nolint:gosec // reading arbitrary paths is the point: tests check what the agent can and cannot see
			res.OK, res.Error = false, err.Error()
		}
		return 0, false, enc.Encode(res)
	case StepSleep:
		time.Sleep(st.duration())
		return 0, false, nil
	case StepSpawn:
		return 0, false, st.spawn(dir, enc)
	case StepExit:
		return st.Code, true, nil
	}
	return 0, false, fmt.Errorf("unknown step kind %q", st.Kind)
}

func (st Step) duration() time.Duration {
	d, _ := time.ParseDuration(st.Duration) // validated by LoadScript
	return d
}

func (st Step) spawn(dir string, enc *json.Encoder) error {
	args := st.Args
	if len(args) == 0 {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		args = []string{self, "-sleep=" + st.duration().String()}
	}
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // the command comes from the test's own script
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	cmd.Env = withoutScriptEnv(os.Environ())
	if err := cmd.Start(); err != nil {
		return err
	}
	res := SpawnResult{Type: "fakeagent_spawn", PID: cmd.Process.Pid}
	if st.Wait {
		if err := cmd.Wait(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				return err
			}
			res.Code = exitErr.ExitCode()
		}
	} else {
		_ = cmd.Process.Release()
	}
	return enc.Encode(res)
}

// withoutScriptEnv drops ScriptEnv so a spawned copy of the fake agent runs
// in child mode instead of following the same script again.
func withoutScriptEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, ScriptEnv+"=") {
			out = append(out, kv)
		}
	}
	return out
}
