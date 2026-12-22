package sbx

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
)

// newExecutor combines newAttemptStore and New for tests that need no
// other access to the store.
func newExecutor(t *testing.T, runID, attemptID string) *Executor {
	t.Helper()
	e, err := New(nil, newAttemptStore(t, runID, attemptID), nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// assertNoAgentAndCleanedUp fails unless argv shows the agent never
// started and the sandbox was removed.
func assertNoAgentAndCleanedUp(t *testing.T, argv [][]string) {
	t.Helper()
	if agentCallStarted(argv) {
		t.Fatalf("agent started: %v", argv)
	}
	last := argv[len(argv)-1]
	if len(last) < 2 || last[0] != "rm" || last[1] != "--force" {
		t.Fatalf("no cleanup: %v", argv)
	}
}

// TestRunStopsOnApplyingGitHubSecret proves checkGithubSecret stops the
// run, with no agent started and the sandbox removed, whenever a stored
// GitHub secret applies — sandbox-scoped, global, or a custom secret
// targeting github.com — and leaves it running for a registry secret, a
// secret scoped elsewhere, or none at all.
func TestRunStopsOnApplyingGitHubSecret(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sandbox    string
		global     string
		sandboxFor string // FAKE_SBX_SECRET_SANDBOX_NAME, when set
		wantStop   bool
	}{
		{name: "service secret scoped to this sandbox", sandbox: "service", wantStop: true},
		{name: "service secret scoped globally", global: "service", wantStop: true},
		{name: "custom secret targeting github.com scoped globally", global: "custom=api.github.com", wantStop: true},
		{name: "registry secret does not stop the run", sandbox: "registry", wantStop: false},
		{name: "secret scoped to another sandbox does not stop the run", sandbox: "service", sandboxFor: "some-other-sandbox", wantStop: false},
		{name: "no secret does not stop the run", wantStop: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, _ := fake(t)
			if tc.sandbox != "" {
				t.Setenv("FAKE_SBX_SECRET_SANDBOX", tc.sandbox)
			}
			if tc.global != "" {
				t.Setenv("FAKE_SBX_SECRET_GLOBAL", tc.global)
			}
			if tc.sandboxFor != "" {
				t.Setenv("FAKE_SBX_SECRET_SANDBOX_NAME", tc.sandboxFor)
			}
			runID := "run-ghsecret-" + strings.Map(func(r rune) rune {
				switch {
				case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
					return r
				case r == ' ':
					return '-'
				default:
					return -1
				}
			}, tc.name)
			e := newExecutor(t, runID, "attempt-1")
			result, err := e.Run(context.Background(), core.StepInput{RunID: runID, StepID: "run_agent", AttemptID: "attempt-1", WorkDir: t.TempDir()})
			argv := calls(t, log)

			if !tc.wantStop {
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if result.Status != core.StepSucceeded {
					t.Fatalf("status = %s, want %s", result.Status, core.StepSucceeded)
				}
				return
			}

			var secretErr *GitHubSecretError
			if !errors.As(err, &secretErr) {
				t.Fatalf("error = %v, want *GitHubSecretError", err)
			}
			if secretErr.Unclear {
				t.Fatalf("Unclear = true, want false")
			}
			if !errors.Is(err, ErrGitHubSecret) {
				t.Fatalf("not ErrGitHubSecret: %v", err)
			}
			var exitCoder interface{ ExitCode() int }
			if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != 2 {
				t.Fatalf("exit code: %v", err)
			}
			if !strings.Contains(err.Error(), "stored sbx GitHub secret") && !strings.Contains(err.Error(), "GitHub secret that applies") {
				t.Fatalf("message missing required text: %v", err)
			}
			if !strings.Contains(err.Error(), "sbx secret rm github") || !strings.Contains(err.Error(), "--sandbox") {
				t.Fatalf("message missing remedies: %v", err)
			}
			assertNoAgentAndCleanedUp(t, argv)
		})
	}
}

// TestGithubSecretCheckUnclear proves every way the check can fail to
// get a clear answer, in either scope, stops the run with Unclear set.
func TestGithubSecretCheckUnclear(t *testing.T) {
	modes := []string{"nonzero", "badjson", "missingfield", "nullfield", "incomplete-notype", "incomplete-noname", "incomplete-notargets"}
	for _, mode := range modes {
		for _, scope := range []string{"sandbox", "global"} {
			t.Run(mode+"/"+scope, func(t *testing.T) {
				log, _ := fake(t)
				if scope == "sandbox" {
					t.Setenv("FAKE_SBX_SECRET_SANDBOX", mode)
				} else {
					t.Setenv("FAKE_SBX_SECRET_GLOBAL", mode)
				}
				runID := "run-unclear-" + mode + "-" + scope
				e := newExecutor(t, runID, "attempt-1")
				_, err := e.Run(context.Background(), core.StepInput{RunID: runID, StepID: "run_agent", AttemptID: "attempt-1", WorkDir: t.TempDir()})
				var secretErr *GitHubSecretError
				if !errors.As(err, &secretErr) {
					t.Fatalf("error = %v, want *GitHubSecretError", err)
				}
				if !secretErr.Unclear {
					t.Fatalf("Unclear = false, want true")
				}
				var exitCoder interface{ ExitCode() int }
				if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != 2 {
					t.Fatalf("exit code: %v", err)
				}
				if !strings.Contains(err.Error(), "did not give a clear answer") || !strings.Contains(err.Error(), "sbx version") {
					t.Fatalf("unclear message = %v", err)
				}
				assertNoAgentAndCleanedUp(t, calls(t, log))
			})
		}
	}

	t.Run("timeout", func(t *testing.T) {
		old := githubSecretCheckTimeout
		githubSecretCheckTimeout = 200 * time.Millisecond
		t.Cleanup(func() { githubSecretCheckTimeout = old })

		log, _ := fake(t)
		t.Setenv("FAKE_SBX_SECRET_SANDBOX", "hang")
		e := newExecutor(t, "run-unclear-timeout", "attempt-1")
		_, err := e.Run(context.Background(), core.StepInput{RunID: "run-unclear-timeout", StepID: "run_agent", AttemptID: "attempt-1", WorkDir: t.TempDir()})
		var secretErr *GitHubSecretError
		if !errors.As(err, &secretErr) {
			t.Fatalf("error = %v, want *GitHubSecretError", err)
		}
		if !secretErr.Unclear {
			t.Fatalf("Unclear = false, want true")
		}
		var exitCoder interface{ ExitCode() int }
		if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != 2 {
			t.Fatalf("exit code: %v", err)
		}
		assertNoAgentAndCleanedUp(t, calls(t, log))
	})
}

// TestCancelDuringGithubSecretCheck mirrors TestCancelDuringAgentCheck,
// for the sandbox-scoped secret ls call instead of the SSH agent check.
func TestCancelDuringGithubSecretCheck(t *testing.T) {
	log, _ := fake(t)
	t.Setenv("FAKE_SBX_SECRET_SANDBOX", "hang")
	e := newExecutor(t, "run-ghsecret-cancel", "attempt-1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelAfterCall(t, ctx, log, func(args []string) bool {
		return len(args) > 1 && args[0] == "secret" && args[1] == "ls"
	}, cancel)
	start := time.Now()
	result, err := e.Run(ctx, core.StepInput{RunID: "run-ghsecret-cancel", StepID: "run_agent", AttemptID: "attempt-1", WorkDir: t.TempDir()})
	if time.Since(start) > 30*time.Second {
		t.Fatal("cleanup exceeded 30s")
	}
	if !errors.Is(err, context.Canceled) || result.Status != core.StepCancelled {
		t.Fatalf("cancel = %v, %v", result, err)
	}
	assertNoAgentAndCleanedUp(t, calls(t, log))
}

func TestGithubSecretTargetApplies(t *testing.T) {
	for _, tc := range []struct {
		target string
		want   bool
	}{
		{"github.com", true},
		{"github.com.", true},
		{"api.github.com", true},
		{"*.github.com", true},
		{"**.github.com", true},
		{"*", true},
		{"*.com", true},
		{"*.example.com", false},
		{"**", true},
		{"GitHub.com:443", true},
		{"api.example.com", false},
		{"notgithub.com", false},
		{"github.com.example.com", false},
		{"", true},
		{"[", true},
	} {
		t.Run(tc.target, func(t *testing.T) {
			if got := githubSecretApplies(tc.target); got != tc.want {
				t.Errorf("githubSecretApplies(%q) = %v, want %v", tc.target, got, tc.want)
			}
		})
	}
}
