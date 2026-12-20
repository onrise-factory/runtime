package executor_test

import (
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

// fakeBlobStore is a no-op core.BlobStore: Select never needs to touch
// it, it just has to type-check as one.
type fakeBlobStore struct{}

func (fakeBlobStore) Put(context.Context, string, io.Reader) error { return nil }
func (fakeBlobStore) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, core.ErrNotFound
}
func (fakeBlobStore) Exists(context.Context, string) (bool, error) { return false, nil }

func TestSelect_Level0ReturnsWorkingHostExecutor(t *testing.T) {
	exec, err := executor.Select(0, fakeBlobStore{}, t.TempDir())
	if err != nil {
		t.Fatalf("Select(0): %v", err)
	}
	if exec == nil {
		t.Fatal("Select(0) executor = nil, want non-nil")
	}
	if _, ok := exec.(*host.Executor); !ok {
		t.Errorf("Select(0) executor type = %T, want *host.Executor", exec)
	}
}

func TestSelect_Level1And2ReturnExactNotAvailableMessage(t *testing.T) {
	for _, level := range []int{1, 2} {
		t.Run(fmt.Sprintf("level=%d", level), func(t *testing.T) {
			exec, err := executor.Select(level, fakeBlobStore{}, t.TempDir())
			if exec != nil {
				t.Errorf("Select(%d) executor = %v, want nil", level, exec)
			}
			if err == nil {
				t.Fatalf("Select(%d) error = nil, want non-nil", level)
			}
			want := fmt.Sprintf("sandbox level %d is not available in this build", level)
			if err.Error() != want {
				t.Errorf("Select(%d) error = %q, want exactly %q", level, err.Error(), want)
			}
		})
	}
}

func TestSelect_OtherLevelsAlsoRejected(t *testing.T) {
	exec, err := executor.Select(5, fakeBlobStore{}, t.TempDir())
	if exec != nil {
		t.Errorf("Select(5) executor = %v, want nil", exec)
	}
	want := "sandbox level 5 is not available in this build"
	if err == nil || err.Error() != want {
		t.Errorf("Select(5) error = %v, want exactly %q", err, want)
	}
}
