package dreamertest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/aurimasniekis/go-x/llm/dreamer"
)

// ErrScriptExhausted is returned by a Backend that has no more steps.
var ErrScriptExhausted = errors.New("dreamertest: backend has no more scripted steps")

// ErrNoWorkspace is returned by a step with Write or Remove when the dream
// has no workspace (the backend was made with [New], not [NewWorkspace]).
var ErrNoWorkspace = errors.New("dreamertest: Write and Remove need a workspace backend")

// Step is one scripted dream.
type Step struct {
	// Report is returned as the output's report.
	Report dreamer.Report
	// Spend is returned as the output's spend.
	Spend dreamer.Spend
	// Write maps paths (relative to the collection) to content the step
	// writes into the workspace before returning; Remove lists paths it
	// deletes there. They need a workspace backend ([NewWorkspace]).
	Write  map[string]string
	Remove []string
	// Err fails the dream. With [dreamer.ErrBudget] the output is returned
	// with it.
	Err error
	// Check, when set, inspects the input; an error fails the dream.
	Check func(in *dreamer.Input) error
}

// Backend is a scripted [dreamer.Backend] that plays its steps in order,
// one per dream, and records the inputs it got.
type Backend struct {
	mu        sync.Mutex
	steps     []Step
	inputs    []*dreamer.Input
	workspace bool
}

// New returns a Backend in structured-ops mode (like the Model backend).
func New(steps ...Step) *Backend { return &Backend{steps: steps} }

// NewWorkspace returns a Backend in workspace mode (like the Headless
// backend): the dreamer gives it a workspace, and steps edit it with Write
// and Remove.
func NewWorkspace(steps ...Step) *Backend { return &Backend{steps: steps, workspace: true} }

// Push appends steps.
func (b *Backend) Push(steps ...Step) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.steps = append(b.steps, steps...)
}

// Inputs returns the inputs of the dreams so far, oldest first.
func (b *Backend) Inputs() []*dreamer.Input {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*dreamer.Input(nil), b.inputs...)
}

// Workspace implements [dreamer.WorkspaceBackend].
func (b *Backend) Workspace() bool { return b.workspace }

// Dream implements [dreamer.Backend].
func (b *Backend) Dream(ctx context.Context, in *dreamer.Input) (*dreamer.Output, error) {
	b.mu.Lock()
	b.inputs = append(b.inputs, in)
	if len(b.steps) == 0 {
		b.mu.Unlock()
		return nil, ErrScriptExhausted
	}
	s := b.steps[0]
	b.steps = b.steps[1:]
	b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("dreamertest: %w", err)
	}
	if s.Check != nil {
		if err := s.Check(in); err != nil {
			return nil, err
		}
	}
	if len(s.Write) > 0 || len(s.Remove) > 0 {
		if in.Dir == "" {
			return nil, ErrNoWorkspace
		}
		root := filepath.Join(in.Dir, dreamer.MemoryDir)
		for p, c := range s.Write {
			full := filepath.Join(root, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				return nil, fmt.Errorf("dreamertest: %w", err)
			}
			if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
				return nil, fmt.Errorf("dreamertest: %w", err)
			}
		}
		for _, p := range s.Remove {
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(p))); err != nil {
				return nil, fmt.Errorf("dreamertest: %w", err)
			}
		}
	}
	out := &dreamer.Output{Report: s.Report, Spend: s.Spend, Raw: "scripted"}
	if s.Err != nil {
		if errors.Is(s.Err, dreamer.ErrBudget) {
			return out, s.Err
		}
		return nil, s.Err
	}
	return out, nil
}
