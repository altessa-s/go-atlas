// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package health

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/altessa-s/go-atlas-core/runtime/cycle"
	"github.com/altessa-s/go-atlas-core/runtime/panics"
	"github.com/altessa-s/go-atlas-core/types/nilcheck"
)

// startInterval launches the internal check loop once. The loop runs a cycle
// immediately and then on every tick until [Coordinator.Close].
func (s *checkScheduler) startInterval(ctx context.Context) error {
	s.registrationMu.Lock()
	defer s.registrationMu.Unlock()

	if s.closed.Load() {
		return ErrCoordinatorShutdown
	}

	if !nilcheck.IsNil(s.scheduler) {
		return ErrCheckModeConflict
	}

	if s.loopCancel != nil {
		return nil
	}

	if s.guard.IsManaged() {
		return ErrSchedulerManaged
	}

	// The loop outlives the registration context but keeps its values (logger, trace).
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.loopCancel = cancel

	s.loop.Go(func() { s.runLoop(loopCtx) })

	s.logger.Debug("started health check loop", slog.Duration("interval", s.checkInterval))

	return nil
}

// stopInterval cancels the internal loop and waits for it to return. It is a
// no-op when the loop was never started.
func (s *checkScheduler) stopInterval() {
	s.registrationMu.Lock()
	cancel := s.loopCancel
	s.registrationMu.Unlock()

	if cancel == nil {
		return
	}

	cancel()
	s.loop.Wait()
}

func (s *checkScheduler) runLoop(ctx context.Context) {
	ticker := time.NewTicker(s.checkInterval)
	defer ticker.Stop()

	for {
		if !s.runLoopCycle(ctx) {
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// runLoopCycle runs one guarded cycle and reports whether the loop continues.
// A panicking checker is recovered so later ticks still run.
func (s *checkScheduler) runLoopCycle(ctx context.Context) (proceed bool) {
	defer panics.Handle(ctx)

	proceed = true

	err := s.guard.Run(ctx)

	switch {
	case err == nil, errors.Is(err, context.Canceled):
	case errors.Is(err, cycle.ErrManaged):
		s.logger.Warn("health check loop stopped: cycle is managed by a scheduler")

		return false
	default:
		s.logger.Warn("health check cycle failed", slog.Any("error", err))
	}

	return ctx.Err() == nil
}
