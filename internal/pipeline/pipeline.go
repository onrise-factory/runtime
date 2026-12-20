package pipeline

import (
	"context"
	"errors"
	"fmt"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/worktree"
)

type LoadResult struct {
	Factory     csfs.Factory
	Errors      csfs.Errors
	Unsupported []csfs.UnsupportedError
	Err         error
}

type Worktrees interface {
	Create(context.Context, string, string) (string, error)
	Status(context.Context, string) (worktree.StatusInfo, error)
	Reset(context.Context, string) error
}

type GitHub interface {
	Push(context.Context, string, string, string) error
	OpenDraftPR(context.Context, string, string, string, string, string, string) (github.PullRequest, error)
	PostComment(context.Context, string, string, int, string, string, string, string) (github.Comment, bool, error)
}

type Options struct {
	Home        string
	Store       core.Store
	Worktrees   Worktrees
	Agent       core.Executor
	GitHub      GitHub
	Owner       string
	Repo        string
	BaseBranch  string
	PRTitle     string
	PRBody      string
	IssueNumber int
}

type Pipeline struct{ options Options }

type RunResult struct {
	Run     core.Run
	Attempt core.Attempt
	Reason  string
}

func New(options Options) (*Pipeline, error) {
	if options.Home == "" || options.Store == nil || options.Worktrees == nil || options.Agent == nil || options.GitHub == nil || options.Owner == "" || options.Repo == "" || options.BaseBranch == "" || options.PRTitle == "" || options.IssueNumber <= 0 {
		return nil, errors.New("pipeline: missing required option")
	}
	return &Pipeline{options: options}, nil
}

func (p *Pipeline) Run(ctx context.Context, load LoadResult, runID, baseRef string) (RunResult, error) {
	if load.Err != nil {
		return RunResult{}, fmt.Errorf("pipeline: load factory: %w", load.Err)
	}
	if len(load.Errors) > 0 || len(load.Unsupported) > 0 {
		return RunResult{}, errors.New("pipeline: factory rejected by loader")
	}
	_, err := p.options.Worktrees.Create(ctx, runID, baseRef)
	return RunResult{}, err
}
