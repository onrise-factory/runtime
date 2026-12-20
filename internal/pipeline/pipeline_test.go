package pipeline

import (
	"context"
	"errors"
	"testing"

	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/worktree"
)

type worktreeSpy struct{ creates int }

func (w *worktreeSpy) Create(context.Context, string, string) (string, error) {
	w.creates++
	return "", nil
}
func (*worktreeSpy) Status(context.Context, string) (worktree.StatusInfo, error) {
	return worktree.StatusInfo{}, nil
}
func (*worktreeSpy) Reset(context.Context, string) error { return nil }

func TestRun_RejectsLoaderProblemsBeforeCreate(t *testing.T) {
	for name, load := range map[string]LoadResult{
		"load error":  {Err: errors.New("invalid factory")},
		"diagnostics": {Errors: csfs.Errors{{Message: "invalid"}}},
		"unsupported": {Unsupported: []csfs.UnsupportedError{{Field: "x"}}},
	} {
		t.Run(name, func(t *testing.T) {
			spy := &worktreeSpy{}
			p := &Pipeline{options: Options{Worktrees: spy}}
			if _, err := p.Run(context.Background(), load, "run1", "HEAD"); err == nil {
				t.Fatal("expected loader rejection")
			}
			if spy.creates != 0 {
				t.Fatalf("Create called %d times", spy.creates)
			}
		})
	}
}
