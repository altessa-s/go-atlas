// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outbox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A destination that does not take one event yet costs the event no attempt
// and the other events of the batch nothing.
func TestDispatch_DeferredEventKeepsItsAttemptsAndTheBatch(t *testing.T) {
	t.Parallel()
	store := &recordingStore{fetch: []Event{{Id: "waits", Key: "invoices.paid", Attempts: 2}}}
	for i := range 200 {
		store.fetch = append(store.fetch, Event{Id: fmt.Sprint(i), Key: "orders.created"})
	}
	o := New(store, func(_ context.Context, e Event) error {
		if e.Key == "invoices.paid" {
			return fmt.Errorf("%w: no stream", ErrDispatchDeferred)
		}
		return nil
	}, WithRetryMaxAttempts(1), WithShouldRetry(func(error) bool { return false }))
	require.NoError(t, o.RunDispatchCycle(t.Context()))

	require.Len(t, store.updated, 201)
	for _, e := range store.updated {
		if e.Id != "waits" {
			require.Equal(t, StatusSent, e.Status)
			continue
		}
		require.Equal(t, StatusFailed, e.Status)
		require.EqualValues(t, 2, e.Attempts)
		require.Positive(t, e.RetryAfter)
	}
}

func TestDispatch_DeferralWithNanosecondBaseDelay(t *testing.T) {
	t.Parallel()
	o := New(&recordingStore{}, nil, WithRetryBaseDelay(time.Nanosecond), WithRetryMaxDelay(4*time.Nanosecond))

	// The waits grow through 1, 2 and 3 ns before reaching the cap.
	require.Equal(t, 3, o.retriesWithin(time.Now().Add(-time.Second)))
}

func TestDispatch_DeferralGrows(t *testing.T) {
	t.Parallel()
	o := New(&recordingStore{}, nil, WithRetryBaseDelay(time.Second), WithRetryMaxDelay(time.Minute))
	require.Zero(t, o.retriesWithin(time.Time{}))
	var waits []time.Duration
	wait := o.retryBackoff(0, nil)
	for range 12 {
		waits = append(waits, wait.Round(100*time.Millisecond))
		wait = o.retryBackoff(o.retriesWithin(time.Now().Add(-wait)), nil)
	}
	t.Log(waits)
	require.Greater(t, waits[4], 2*waits[0])
	require.Greater(t, waits[11], 30*time.Second)
}
