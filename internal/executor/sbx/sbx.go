package sbx

import (
	"context"
	"os/exec"

	"github.com/onrise-factory/runtime/internal/core"
)

type Executor struct {
	path  string
	blobs core.BlobStore
	hosts []string
}

var _ core.Executor = (*Executor)(nil)

func New(blobs core.BlobStore, hosts []string) (*Executor, error) {
	path, err := exec.LookPath("sbx")
	if err != nil {
		return nil, err
	}
	return &Executor{path: path, blobs: blobs, hosts: append([]string(nil), hosts...)}, nil
}

func (e *Executor) Run(context.Context, core.StepInput) (core.StepResult, error) {
	return core.StepResult{}, nil
}
