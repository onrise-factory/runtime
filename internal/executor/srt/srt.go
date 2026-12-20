package srt

import (
	"context"
	"os/exec"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

type Executor struct {
	blobs   core.BlobStore
	home    string
	domains []string
	options []host.Option
	srtPath string
}

var _ core.Executor = (*Executor)(nil)

func New(blobs core.BlobStore, home string, domains []string, options ...host.Option) (*Executor, error) {
	if err := config.ValidateSRTAllowedDomains(domains); err != nil {
		return nil, err
	}
	if err := CheckDependencies(); err != nil {
		return nil, err
	}
	path, err := exec.LookPath("srt")
	if err != nil {
		return nil, &DependencyError{ErrSRTNotFound, "install @anthropic-ai/sandbox-runtime"}
	}
	return &Executor{blobs: blobs, home: home, domains: append([]string(nil), domains...), options: append([]host.Option(nil), options...), srtPath: path}, nil
}

func (e *Executor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	settingsPath, err := WriteSettings(e.home, input.RunID, input.WorkDir, e.domains)
	if err != nil {
		return core.StepResult{}, err
	}
	options := append([]host.Option(nil), e.options...)
	options = append(options, host.WithSettingsRoot(filepath.Join(e.home, "runs")), host.WithCommandWrapper(func(path string, argv []string) (string, []string) {
		return e.srtPath, append([]string{"--settings", settingsPath, "--", path}, argv...)
	}))
	return host.New(e.blobs, options...).Run(ctx, input)
}
