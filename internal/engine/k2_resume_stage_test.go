package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
)

// TestK2ResumeStageClass is the producer-side, non-spawning regression for
// k2ResumeStageClass: the real error values a shimEngine.Resume step can
// fail with (an EPERM/ESRCH signal error, a context deadline, sql.ErrNoRows,
// a missing-file error, and an arbitrary unclassified error) must each
// reduce to exactly one of the fixed, bounded classes spike/harness/run.go's
// own actionFailureResumeStagePattern is prepared to decode -- closing
// Factory #100's K2 resume-stage discriminator gap -- never to err's own
// text.
func TestK2ResumeStageClass(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"deadline", fmt.Errorf("recover: %w", context.DeadlineExceeded), "deadline"},
		{"eperm", fmt.Errorf("signaling pid 4242: %w", syscall.EPERM), "EPERM"},
		{"esrch", fmt.Errorf("signaling pid 4242: %w", syscall.ESRCH), "ESRCH"},
		{"no-rows", fmt.Errorf("reading attempt: %w", sql.ErrNoRows), "no-rows"},
		{"not-exist", fmt.Errorf("opening commits.json: %w", os.ErrNotExist), "not-exist"},
		{"unclassified", errors.New("boom"), "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := k2ResumeStageClass(tc.err); got != tc.want {
				t.Errorf("k2ResumeStageClass(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// TestK2TagResumeStage proves k2TagResumeStage's wrapped error both (a)
// formats as the fixed "k2-resume-stage=<stage> class=<class>: <err>" shape
// spike/harness/run.go's actionFailureResumeStagePattern anchors on, with
// stage and class restricted to this package's own fixed enums, and (b)
// still satisfies errors.Is against the original cause through the %w
// wrap, so no caller that inspects a Resume failure's error chain (there is
// none today, see fixround4pass4_test.go's Resume calls, but the contract
// holds regardless) silently loses it. It also proves a nil err still
// yields a nil result, so k2TagResumeStage is safe to call unconditionally
// at every Resume return site.
func TestK2TagResumeStage(t *testing.T) {
	if got := k2TagResumeStage("open", nil); got != nil {
		t.Errorf("k2TagResumeStage(open, nil) = %v, want nil", got)
	}

	cause := errors.New("boom")
	tagged := k2TagResumeStage("recover", fmt.Errorf("eng.Recover: %w", cause))
	if tagged == nil {
		t.Fatal("k2TagResumeStage(recover, ...) = nil, want a wrapped error")
	}
	if !errors.Is(tagged, cause) {
		t.Errorf("errors.Is(k2TagResumeStage(recover, ...), cause) = false, want true: %v", tagged)
	}
	const want = `k2-resume-stage=recover class=error: eng.Recover: boom`
	if got := tagged.Error(); got != want {
		t.Errorf("k2TagResumeStage(recover, ...).Error() = %q, want %q", got, want)
	}
}
