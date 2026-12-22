// Package providertest has a scripted fake provider.Sender for tests in any
// package.
package providertest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// Step is one scripted response.
type Step struct {
	Res   provider.Result
	Err   error
	Delay time.Duration // honours ctx: a cancelled send returns ctx.Err()
}

// Scripted answers sends with its steps in order; the last step repeats.
// With no steps, every send succeeds with Result{Provider: name}.
type Scripted struct {
	name string

	mu    sync.Mutex
	steps []Step
	next  int
	calls []provider.Message
}

// New returns a Scripted sender called name.
func New(name string, steps ...Step) *Scripted {
	return &Scripted{name: name, steps: steps}
}

// Name implements provider.Sender.
func (s *Scripted) Name() string { return s.name }

// Send implements provider.Sender.
func (s *Scripted) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	s.mu.Lock()
	s.calls = append(s.calls, m)
	step := Step{Res: provider.Result{Provider: s.name}}
	if len(s.steps) > 0 {
		step = s.steps[min(s.next, len(s.steps)-1)]
		s.next++
	}
	s.mu.Unlock()

	if step.Delay > 0 {
		t := time.NewTimer(step.Delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	if step.Err == nil && step.Res.Provider == "" {
		step.Res.Provider = s.name
	}
	return step.Res, step.Err
}

// Calls returns the messages sent so far.
func (s *Scripted) Calls() []provider.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}
