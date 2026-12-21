package srt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

type observedProcess struct {
	pid, ppid, pgid int
	command         string
}

func processSnapshot(t *testing.T) map[int]observedProcess {
	t.Helper()
	out, err := exec.Command("ps", "-eo", "pid=,ppid=,pgid=,args=").Output()
	if err != nil {
		t.Fatal(err)
	}
	processes := make(map[int]observedProcess)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		var p observedProcess
		if _, err := fmt.Sscan(strings.Join(fields[:3], " "), &p.pid, &p.ppid, &p.pgid); err == nil {
			p.command = strings.Join(fields[3:], " ")
			processes[p.pid] = p
		}
	}
	return processes
}

func processAlive(pid int) bool {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // PID is an integer observed from ps
	return err == nil && strings.TrimSpace(string(out)) != "" && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func TestRealSRT_CancelStopsWholeTree(t *testing.T) {
	requireRealSRT(t)
	home, work := realHome(t)
	probe, err := filepath.Abs("testdata/realprobe/cli.js")
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(t.TempDir(), "probe-cli")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nexec node "+probe+" \"$@\"\n"), 0700); err != nil { //nolint:gosec // disposable executable fixture
		t.Fatal(err)
	}
	pidFile := filepath.Join(work, "cli.pid")
	launchFile := filepath.Join(work, "sandbox-launch.pid")
	env := append(os.Environ(), "PROBE_HOLD_PID="+pidFile)
	if runtime.GOOS == "darwin" {
		shimDir := t.TempDir()
		shim := "#!/bin/sh\nfor arg do\n  if [ \"$arg\" = /usr/bin/sandbox-exec ]; then\n    printf '%s' \"$$\" > \"$PROBE_LAUNCH_FILE\"\n  fi\ndone\nexec /usr/bin/env \"$@\"\n"
		if err := os.WriteFile(filepath.Join(shimDir, "env"), []byte(shim), 0700); err != nil { //nolint:gosec // disposable executable fixture
			t.Fatal(err)
		}
		env = append(env, "PROBE_LAUNCH_FILE="+launchFile, "PATH="+shimDir+":"+os.Getenv("PATH"))
	}
	executor, err := New(&realBlobs{values: map[string]string{}}, home, nil, host.WithClaudePath(launcher), host.WithEnv(env), host.WithTimeout(25*time.Second), host.WithGrace(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		result, err := executor.Run(ctx, core.StepInput{RunID: "probe", StepID: "hold", AttemptID: "one", WorkDir: work, Prompt: "hold"})
		if result.Status != core.StepCancelled || !errors.Is(err, context.Canceled) {
			err = fmt.Errorf("cancel result: status %v, error %v", result.Status, err)
		} else {
			err = nil
		}
		done <- err
	}()
	started := false
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(pidFile) //nolint:gosec // disposable fixture path
		if err == nil {
			_, err = strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatal(err)
			}
			started = true // the PID file is a readiness signal; its PID belongs to the sandbox namespace
			break
		}
		select {
		case err := <-done:
			t.Fatalf("step ended before CLI started: %v", err)
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !started {
		cancel()
		if err := <-done; err != nil {
			t.Logf("step after cancel: %v", err)
		}
		t.Fatal("CLI did not start")
	}
	var launchPID int
	if runtime.GOOS == "darwin" {
		launchData, launchErr := os.ReadFile(launchFile) //nolint:gosec // disposable fixture path
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(launchData)))
		if launchErr != nil || parseErr != nil || pid <= 1 {
			cancel()
			if err := <-done; err != nil {
				t.Logf("step after cancel: %v", err)
			}
			t.Fatalf("sandbox-exec launch not recorded: read=%v parse=%v", launchErr, parseErr)
		}
		launchPID = pid
		t.Logf("sandbox-exec launch pid=%d (image may be replaced by exec)", launchPID)
	}
	snapshot := processSnapshot(t)
	var cli observedProcess
	for _, p := range snapshot {
		if strings.Contains(p.command, "node "+probe+" ") {
			cli = p
			break
		}
	}
	if cli.pid == 0 {
		cancel()
		if err := <-done; err != nil {
			t.Logf("step after cancel: %v", err)
		}
		t.Fatal("CLI PID not live")
	}
	for pid := cli.pid; pid > 1 && pid != os.Getpid(); {
		p, ok := snapshot[pid]
		if !ok {
			t.Logf("process lineage missing pid=%d", pid)
			break
		}
		t.Logf("process lineage pid=%d ppid=%d pgid=%d image=%s", p.pid, p.ppid, p.pgid, filepath.Base(strings.Fields(p.command)[0]))
		pid = p.ppid
	}
	if runtime.GOOS == "darwin" {
		launchIdentity := snapshot[launchPID]
		if launchIdentity.pid == 0 || launchIdentity.pgid != cli.pgid {
			cancel()
			if err := <-done; err != nil {
				t.Logf("step after cancel: %v", err)
			}
			t.Fatalf("sandbox-exec launch pid %d not in live CLI process group", launchPID)
		}
	}
	observed := map[int]observedProcess{}
	for _, p := range snapshot {
		if p.pgid == cli.pgid {
			observed[p.pid] = p
		}
	}
	for pid := cli.pid; pid > 1 && pid != os.Getpid(); {
		p, ok := snapshot[pid]
		if !ok || p.pgid != cli.pgid {
			break
		}
		observed[pid] = p
		pid = p.ppid
	}
	roles := map[string]bool{"cli": true}
	for _, p := range observed {
		name := strings.ToLower(p.command)
		if strings.Contains(name, "srt") {
			roles["srt"] = true
		}
		if strings.Contains(name, "bwrap") {
			roles["bwrap"] = true
		}
		if strings.Contains(name, "sandbox-exec") {
			roles["sandbox-exec"] = true
		}
		if strings.Contains(name, "socat") {
			roles["socat"] = true
		}
	}
	cancel()
	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(10 * time.Second):
		runErr = fmt.Errorf("cancel did not finish")
	}
	for pid, p := range observed {
		deadline := time.Now().Add(3 * time.Second)
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Errorf("surviving process %d (%s)", pid, p.command)
		}
	}
	if !roles["srt"] {
		t.Error("srt/Node wrapper not observed")
	}
	if runtime.GOOS == "linux" && (!roles["bwrap"] || !roles["socat"]) {
		t.Errorf("Linux sandbox roles not observed: %v", roles)
	}
	if runtime.GOOS == "darwin" && launchPID == 0 {
		t.Error("macOS sandbox-exec launch not observed")
	}
	if runErr != nil {
		t.Error(runErr)
	}
}
