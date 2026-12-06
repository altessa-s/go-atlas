// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-slogx/handler/masking"

	"github.com/altessa-s/go-atlas/internal/testhelpers"
)

// fetchFuncStore serves FetchUnprocessedEvents from fetch.
type fetchFuncStore struct {
	recordingStore
	fetch func(context.Context) ([]Event, error)
}

func (s *fetchFuncStore) FetchUnprocessedEvents(ctx context.Context, _ uint32) ([]Event, error) {
	return s.fetch(ctx)
}

// logError logs err under the error key through a masking handler, which
// encodes values of unknown types as JSON, and returns that field.
func logError(t *testing.T, err error) any {
	t.Helper()
	var buf bytes.Buffer
	h, herr := masking.New(slog.NewJSONHandler(&buf, nil), masking.WithDefaults(true))
	require.NoError(t, herr)
	slog.New(h).Error("task execution failed", slog.Any("error", err))
	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	return line["error"]
}

// Scheduler callbacks must return errors that render as text and preserve their cause.
func TestSchedulerErrorsLogTheirText(t *testing.T) {
	t.Parallel()
	cause := errors.New("connection refused")

	for _, tc := range []struct {
		name string
		task func(t *testing.T, store Storage) func(context.Context) error
	}{
		{"registered task", func(t *testing.T, store Storage) func(context.Context) error {
			t.Helper()
			reg := &testhelpers.MockTaskRegistrar{}
			ob := New(store, noopHandler, WithScheduler(reg), WithDispatchSchedule("@every 1m"))
			require.NoError(t, ob.RegisterTasks(t.Context()))
			task, ok := reg.Task(DefaultDispatchTaskID)
			require.True(t, ok)
			return task.Func
		}},
		{"scheduler function", func(_ *testing.T, store Storage) func(context.Context) error {
			return New(store, noopHandler).RegisterDispatchSchedulerFunc()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &fetchFuncStore{fetch: func(context.Context) ([]Event, error) { return nil, cause }}
			err := tc.task(t, store)(t.Context())
			require.ErrorIs(t, err, cause)
			require.Equal(t, "failed to fetch unprocessed events: connection refused", logError(t, err))
		})
	}
}

// The claim deadline is the fetch timeout. Reaching it is a failure that names
// the timeout. Only a cancellation that comes with the end of the cycle's own
// context is a shutdown, and only that is not reported.
func TestDispatchCycleClassifiesFetchContextErrors(t *testing.T) {
	t.Parallel()
	connectionErr := errors.New("connection refused")
	for _, tc := range []struct {
		name  string
		fetch func(ctx context.Context, shutdown context.CancelFunc) ([]Event, error)
		check func(t *testing.T, err error)
	}{
		{
			name: "claim deadline",
			fetch: func(ctx context.Context, _ context.CancelFunc) ([]Event, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorContains(t, err, "claim exceeded the 20ms fetch timeout")
			},
		},
		{
			name: "connection failure at the deadline",
			fetch: func(ctx context.Context, _ context.CancelFunc) ([]Event, error) {
				<-ctx.Done()
				return nil, connectionErr
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorIs(t, err, connectionErr)
				require.ErrorContains(t, err, "fetch unprocessed events")
				require.NotContains(t, err.Error(), "fetch timeout")
			},
		},
		{
			name: "shutdown during the claim",
			fetch: func(_ context.Context, shutdown context.CancelFunc) ([]Event, error) {
				shutdown()
				return nil, context.Canceled
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				require.NoError(t, err)
			},
		},
		{
			name: "cancellation without shutdown",
			fetch: func(context.Context, context.CancelFunc) ([]Event, error) {
				return nil, context.Canceled
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorIs(t, err, context.Canceled)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store := &fetchFuncStore{fetch: func(ctx context.Context) ([]Event, error) { return tc.fetch(ctx, cancel) }}
			ob := New(store, noopHandler, WithFetchTimeout(20*time.Millisecond))
			tc.check(t, ob.RunDispatchCycle(ctx))
		})
	}
}
