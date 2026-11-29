// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"context"

	"github.com/altessa-s/go-horai/control"

	corefactory "github.com/altessa-s/go-atlas/factory/core"
	horai "github.com/altessa-s/go-horai"
)

// BuildController creates the stores of [SchedulerBuilder.BuildStorage] and a
// [control.Controller] over the task store, without creating or starting a
// scheduler. It is the entry point of a process that manages tasks and reads
// scheduler status but does not run them, such as an API role.
//
// The task store must implement [horai.ControlStore]; otherwise the error
// matches [corefactory.ErrUnsupported]. The controller logs to the builder's
// logger. The returned [Storage] lets the caller read execution history,
// including through [horai.LatestHistoryReader] when its history store
// implements it. Errors from fluent methods and a nil configuration behave as
// in [SchedulerBuilder.Build].
func (b *SchedulerBuilder) BuildController(ctx context.Context) (*control.Controller, Storage, error) {
	stores, err := b.BuildStorage(ctx)
	if err != nil {
		return nil, Storage{}, err
	}

	controlStore, ok := stores.Tasks.(horai.ControlStore)
	if !ok {
		return nil, Storage{}, corefactory.Errorf(corefactory.ErrUnsupported,
			"scheduler storage %T does not support task control", stores.Tasks)
	}

	controller, err := control.New(controlStore, control.WithLogger(b.Logger()))
	if err != nil {
		return nil, Storage{}, b.WrapError(err, "create controller")
	}

	return controller, stores, nil
}
