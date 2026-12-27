// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/altessa-s/go-horai/control"
	"github.com/altessa-s/go-horai/storage/memory"

	corefactory "github.com/altessa-s/go-atlas/factory/core"
	horai "github.com/altessa-s/go-horai"
)

// NewController creates a [control.Controller] over the task store of stores,
// without creating or starting a scheduler. A process that also runs the
// scheduler passes the stores it gave to [SchedulerBuilder.BuildWith], so the
// controller and the scheduler share them. A nil logger discards the
// controller's log records.
//
// The task store must implement [horai.ControlStore]; otherwise the error
// matches [corefactory.ErrUnsupported] and names the store type.
func NewController(stores Stores, logger *slog.Logger) (*control.Controller, error) {
	controlStore, ok := stores.Tasks.(horai.ControlStore)
	if !ok {
		return nil, corefactory.Errorf(corefactory.ErrUnsupported,
			"scheduler storage %T does not support task control", stores.Tasks)
	}

	controller, err := control.New(controlStore, control.WithLogger(logger))
	if err != nil {
		return nil, fmt.Errorf("create controller: %w", err)
	}

	return controller, nil
}

// BuildController creates the stores of [SchedulerBuilder.BuildStores] and a
// [control.Controller] over the task store, without creating or starting a
// scheduler. It is the entry point of a separate process that manages tasks and
// reads scheduler status but does not run them, such as an API role. The
// controller logs to the builder's logger. The returned [Stores] let the caller
// read execution history, including through [horai.LatestHistoryReader] when
// its history store implements it. No stores are returned on error.
//
// The in-process memory storage is visible only to the process that created it,
// so a separate process cannot manage another process's tasks through it:
// BuildController fails for memory storage with an error matching
// [corefactory.ErrUnsupported]. A single process that runs the scheduler and
// the controller builds the stores once with [SchedulerBuilder.BuildStores] and
// passes them to [SchedulerBuilder.BuildWith] and [NewController].
//
// The task store must implement [horai.ControlStore]; otherwise the error
// matches [corefactory.ErrUnsupported]. Errors from fluent methods and a nil
// configuration behave as in [SchedulerBuilder.Build].
func (b *SchedulerBuilder) BuildController(ctx context.Context) (*control.Controller, Stores, error) {
	stores, err := b.BuildStores(ctx)
	if err != nil {
		return nil, Stores{}, err
	}

	if _, isMemory := stores.Tasks.(*memory.Store); isMemory {
		return nil, Stores{}, corefactory.Errorf(corefactory.ErrUnsupported,
			"scheduler memory storage is private to one process: build the stores once with BuildStores "+
				"and pass them to BuildWith and NewController")
	}

	controller, err := NewController(stores, b.Logger())
	if err != nil {
		return nil, Stores{}, err
	}

	return controller, stores, nil
}
