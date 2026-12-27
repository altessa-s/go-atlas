// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outbox

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/altessa-s/go-atlas-core/runtime/concurrency"
	"github.com/altessa-s/go-atlas-core/runtime/cycle"
	"github.com/altessa-s/go-atlas-core/runtime/panics"
	"github.com/altessa-s/go-atlas/internal/diagnostics"

	corectx "github.com/altessa-s/go-atlas-core/context"
	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	coreretry "github.com/altessa-s/go-atlas-core/retry"
	schedtask "github.com/altessa-s/go-horai/task"
)

// Outbox implements the transactional outbox pattern for reliable event delivery.
// It persists events to a Store before dispatching via a Handler.
// Background goroutines handle dispatching, retries, and maintenance.
type Outbox struct {
	store   Storage // The underlying storage system for events.
	handler Handler // The function responsible for dispatching events.

	// Configuration fields set via Options:
	publishedEventsLifetime time.Duration
	maxLockTime             time.Duration
	fetchTimeout            time.Duration
	handleTimeout           time.Duration
	updateTimeout           time.Duration
	compactionFilter        func(string) bool       // Optional filter for selective compaction (nil = all keys).
	shouldRetry             func(error) bool        // Optional caller-provided retry predicate.
	retryBackoff            coreretry.NextDelayFunc // Exponential backoff with jitter between attempts.
	retryBaseDelay          time.Duration
	retryMaxDelay           time.Duration

	// Metrics
	metrics *outboxMetrics

	// Internal state:
	logger             *slog.Logger // Internal logger.
	scheduler          schedtask.Registrar
	watchOnce          sync.Once
	stopWatch          func()
	registrationMu     sync.Mutex
	registrationOpts   *options
	registrationsReady atomic.Bool

	dispatchTask *cycle.Guard // Guards RunDispatchCycle and marks scheduler management.
	unlockTask   *cycle.Guard // Guards RunUnlockCycle and marks scheduler management.
	cleanupTask  *cycle.Guard // Guards RunCleanupCycle and marks scheduler management.
	expireTask   *cycle.Guard // Guards RunExpireCycle and marks scheduler management.
	statsTask    *cycle.Guard // Guards RunStatsCycle and marks scheduler management.

	retryMaxAttempts uint32
	eventsBatchSize  uint32
	maxPayloadBytes  int
	compaction       bool          // When true, key compaction is enabled.
	defaultEventTTL  time.Duration // Default TTL for events without explicit ExpiresAt.
}

// New creates a new Outbox with the given Store and Handler.
// Default settings are applied and can be overridden via Option functions.
func New(store Storage, handler Handler, opts ...Option) *Outbox {
	cfg := newOptions(opts...)

	// Apply the nil logger default
	cfg.logger = cmp.Or(cfg.logger, slog.New(slog.DiscardHandler))

	// A lock that expires while the cycle holding it is still publishing lets
	// the unlock sweeper hand the same event to a second worker, so duplicate
	// delivery stops being an edge case and becomes the steady state. Clamp
	// rather than reject: a running service with a mildly wrong knob should
	// keep working, loudly.
	maxLockTime := cfg.maxLockTime
	if maxLockTime <= cfg.handleTimeout {
		maxLockTime = lockTimeHandleTimeoutRatio * cfg.handleTimeout
		cfg.logger.Warn("outbox lock time must exceed the handle timeout; raising it to avoid duplicate dispatch",
			slog.Duration("configured_max_lock_time", cfg.maxLockTime),
			slog.Duration("handle_timeout", cfg.handleTimeout),
			slog.Duration("effective_max_lock_time", maxLockTime),
		)
	}

	o := &Outbox{
		metrics:                 newOutboxMetrics(cfg.meter),
		eventsBatchSize:         cfg.eventsBatchSize,
		publishedEventsLifetime: cfg.publishedEventsLifetime,
		retryMaxAttempts:        cfg.retryMaxAttempts,
		maxLockTime:             maxLockTime,
		fetchTimeout:            cfg.fetchTimeout,
		handleTimeout:           cfg.handleTimeout,
		updateTimeout:           cfg.updateTimeout,
		store:                   store,
		handler:                 handler,
		logger:                  cfg.logger,
		compaction:              cfg.compaction,
		compactionFilter:        cfg.compactionFilter,
		scheduler:               cfg.scheduler,
		registrationOpts:        cfg,
		shouldRetry:             cfg.shouldRetry,
		defaultEventTTL:         cfg.defaultEventTTL,
		maxPayloadBytes:         cfg.maxPayloadBytes,
		retryBaseDelay:          cfg.retryBaseDelay,
		retryMaxDelay:           cfg.retryMaxDelay,
		retryBackoff: coreretry.Exponential(
			cfg.retryBaseDelay,
			coreretry.WithExponentialMaxDelay(cfg.retryMaxDelay),
			coreretry.WithExponentialFactor(DefaultRetryFactor),
			coreretry.WithExponentialJitter(DefaultRetryJitter),
		),
	}
	o.dispatchTask = cycle.New(o.runDispatchCycleInternal)
	o.unlockTask = cycle.New(o.runUnlockCycleInternal)
	o.cleanupTask = cycle.New(o.runCleanupCycleInternal)
	o.expireTask = cycle.New(o.runExpireCycleInternal)
	o.statsTask = cycle.New(o.runStatsCycleInternal)

	return o
}

// Save persists events to the outbox store for later dispatching.
// Events without an Id will be assigned a UUID automatically.
//
// Save MUST run inside the same store transaction as the business data it
// describes — that atomicity is the entire point of the pattern. With the
// MongoDB store that means passing the session context:
//
//	_, err := sess.WithTransaction(ctx, func(sessCtx context.Context) (any, error) {
//	    if err := repo.CreateOrder(sessCtx, order); err != nil {
//	        return nil, err
//	    }
//	    return nil, ob.Save(sessCtx, outbox.Event{Key: "billing.order.created", Payload: payload})
//	})
//
// Passing a plain context instead reintroduces the dual-write gap the outbox
// exists to close: the order can commit while the event is lost, or the
// reverse.
//
// Events are validated before any store call, so a rejected batch leaves the
// caller's transaction intact and abortable.
func (o *Outbox) Save(ctx context.Context, events ...Event) error {
	if len(events) == 0 {
		return nil
	}

	for i := range events {
		if events[i].Key == "" {
			return coreerrs.Wrapf(ErrEmptyKey, "event at index %d", i)
		}
		if o.maxPayloadBytes > 0 && len(events[i].Payload) > o.maxPayloadBytes {
			return coreerrs.Wrapf(ErrPayloadTooLarge, "event %q: %d bytes exceeds the %d byte limit; use a claim-check",
				events[i].Key, len(events[i].Payload), o.maxPayloadBytes)
		}
	}

	// A store with its own clock stamps the creation time and the default
	// expiry itself; any other gets them from the local clock.
	clocked, stampedByStore := o.store.(BackendClockSaver)

	now := time.Now().UTC()
	for i := range events {
		if events[i].Id == "" {
			events[i].Id = uuid.New().String()
		}
		if events[i].Status == "" {
			events[i].Status = StatusPending
		}
		if !stampedByStore {
			if events[i].CreatedAt.IsZero() {
				events[i].CreatedAt = now
			}
			if events[i].ExpiresAt.IsZero() && o.defaultEventTTL > 0 {
				events[i].ExpiresAt = events[i].CreatedAt.Add(o.defaultEventTTL)
			}
		}
		if !events[i].ExpiresAt.IsZero() && events[i].ExpiresAt.Before(now) {
			o.logger.WarnContext(ctx, "event saved with ExpiresAt in the past; it will never be dispatched",
				slog.String("event_id", events[i].Id),
				slog.Time("expires_at", events[i].ExpiresAt),
			)
		}
	}

	var err error
	if stampedByStore {
		err = clocked.SaveEventsWithTTL(ctx, o.defaultEventTTL, events...)
	} else {
		err = o.store.SaveEvents(ctx, events...)
	}
	if err != nil {
		return err
	}
	o.metrics.eventsSaved.Add(float64(len(events)))
	return nil
}

// --- Internal Methods ---

// dispatchEvent makes exactly one delivery attempt for the event.
//
// Retrying is deliberately not done here. An in-process retry loop holds the
// event's store lock for the whole loop, so the lock expires mid-flight and the
// unlock sweeper hands the event to a second worker; it also multiplies the
// attempt budget, because the outer state machine counts one attempt per cycle
// while the inner loop burns several. Spacing between attempts is instead
// expressed as [Event.RetryAfter] and enforced by the store, which keeps the
// backoff durable across restarts and consistent across instances.
func (o *Outbox) dispatchEvent(ctx context.Context, event Event) (err error) {
	o.metrics.eventsInFlight.Inc()
	defer o.metrics.eventsInFlight.Dec()

	defer panics.HandleWithOpts(ctx, panics.NewHandleOpts().SetReallyPanic(false), func(ctx context.Context, _ any) {
		o.logger.ErrorContext(ctx, "outbox handler panicked",
			slog.String("event_id", event.Id), slog.String("stack", string(debug.Stack())))
		o.metrics.eventsDispatchFail.Inc()
		err = ErrHandlerPanicked
	})
	// HandleWithOpts forwards the recovered value to global panic handlers.
	// Replace the payload before it reaches them.
	defer func() {
		if recover() != nil {
			panic(ErrHandlerPanicked.Error())
		}
	}()

	event.dispatching = true
	if err := o.handler(ctx, event); err != nil {
		o.metrics.eventsDispatchFail.Inc()
		return err
	}

	o.metrics.eventsDispatched.Inc()
	return nil
}

// isRetryable classifies a dispatch failure as transient (retry later) or
// permanent (dead-letter now). A canceled or timed-out context means our own
// cycle was cut short — the broker never returned a verdict about the event —
// so it always counts as transient, whatever the caller's predicate says.
// Otherwise a broker outage would dead-letter perfectly good events.
func (o *Outbox) isRetryable(err error) bool {
	if errors.Is(err, ErrHandlerPanicked) || coreerrs.IsContextCanceled(err) || coreerrs.IsContextDeadlineExceeded(err) {
		return true
	}
	if o.shouldRetry != nil {
		return o.shouldRetry(err)
	}
	return true
}

// compactEventsByKey applies log compaction to keep only the latest event per key.
// Returns two slices: events to dispatch (latest per key) and events to skip (older duplicates).
//
// The batch is sorted by CreatedAt ascending first. [Storage] is required to
// return it that way already, but compaction is the one place where a violated
// ordering contract would be actively harmful rather than merely untidy — it
// would dispatch a stale event and discard the current one, silently — so the
// invariant is re-established here instead of assumed.
//
// If compactionFilter is set, only events matching the filter will be compacted.
// Events not matching the filter are always dispatched (bypass compaction).
//
// This function groups events by the exact Key string value.
// If keys contain a unique entity identifier (e.g., "orders.123", "users.abc-def"),
// compaction works per-entity - only the latest event for each entity is dispatched.
// If keys are generic without unique identifiers (e.g., "orders.created"),
// all events with that key in the batch will be grouped together,
// and only one event (the latest) will be dispatched.
func (o *Outbox) compactEventsByKey(events []Event) (toPublish, toSkip []Event) {
	if len(events) == 0 {
		return nil, nil
	}

	// Stable so events sharing a CreatedAt keep their fetch order, making the
	// choice of survivor deterministic rather than dependent on sort internals.
	slices.SortStableFunc(events, func(a, b Event) int { return a.CreatedAt.Compare(b.CreatedAt) })

	// If filter is set, separate events into compactable and non-compactable
	var compactableEvents []Event
	var nonCompactableEvents []Event

	if o.compactionFilter != nil {
		// Single partition pass instead of two separate Filter+Collect calls.
		compactableEvents = make([]Event, 0, len(events))
		nonCompactableEvents = make([]Event, 0, len(events)/2) //nolint:mnd // rough estimate
		for _, e := range events {
			if o.compactionFilter(e.Key) {
				compactableEvents = append(compactableEvents, e)
			} else {
				nonCompactableEvents = append(nonCompactableEvents, e)
			}
		}
	} else {
		// No filter = all events are compactable
		compactableEvents = events
	}

	toPublish = make([]Event, 0, len(compactableEvents)+len(nonCompactableEvents))
	toSkip = make([]Event, 0, len(compactableEvents)/2) //nolint:mnd // rough estimate

	// Add non-compactable events (they always get dispatched)
	toPublish = append(toPublish, nonCompactableEvents...)

	// Keep only the latest event per key: a later event for a known key
	// replaces the earlier one in place and moves it to toSkip. Events are
	// sorted by CreatedAt, so the survivor is the latest one.
	positions := make(map[string]int, len(compactableEvents))
	for _, e := range compactableEvents {
		if i, ok := positions[e.Key]; ok {
			toSkip = append(toSkip, toPublish[i])
			toPublish[i] = e
			continue
		}
		positions[e.Key] = len(toPublish)
		toPublish = append(toPublish, e)
	}

	return toPublish, toSkip
}

// handleEvents processes events concurrently and updates their status in the Store.
// It reports whether the store recorded at least one event as advanced past a
// retry: sent, skipped or dead-lettered rather than failed again.
func (o *Outbox) handleEvents(ctx context.Context, events ...Event) (bool, error) {
	handleCtx, cancelHandle := corectx.WithMaxTimeout(ctx, o.handleTimeout)
	defer cancelHandle()

	o.logger.DebugContext(handleCtx, "fetched unprocessed events", slog.Int("count", len(events)))

	// Apply key compaction if enabled.
	// Events to skip are marked as skipped without dispatching.
	var skippedEvents []Event
	if o.compaction {
		var toPublish []Event
		toPublish, skippedEvents = o.compactEventsByKey(events)

		// Mark skipped events with appropriate status.
		for i := range skippedEvents {
			skippedEvents[i].setSkippedStatus()
			skippedEvents[i].LockedOn = time.Time{}
		}

		o.metrics.eventsSkipped.Add(float64(len(skippedEvents)))

		o.logger.DebugContext(ctx, "key compaction applied",
			slog.Int("total", len(events)),
			slog.Int("to_dispatch", len(toPublish)),
			slog.Int("skipped", len(skippedEvents)),
		)

		events = toPublish
	}

	updates := o.dispatchBatch(ctx, handleCtx, events)
	updates = append(updates, skippedEvents...)
	if len(updates) == 0 {
		return false, nil
	}

	updateCtx, cancelUpdate := context.WithTimeout(context.WithoutCancel(ctx), o.updateTimeout)
	defer cancelUpdate()

	if err := o.store.UpdateEvents(updateCtx, updates...); err != nil {
		return false, coreerrs.WrapOperation(err, "update processed event statuses")
	}
	return slices.ContainsFunc(updates, func(e Event) bool {
		switch e.Status {
		case StatusSent, StatusSkipped, StatusRejected, StatusMaxAttemptReached:
			return true
		default:
			return false
		}
	}), nil
}

func (o *Outbox) dispatchBatch(ctx, handleCtx context.Context, events []Event) []Event {
	// A downstream interruption stops new admissions while in-flight sends
	// retain their original deadline and can still confirm delivery.
	workCtx, stopWork := context.WithCancel(handleCtx)
	defer stopWork()

	updates := make([]Event, len(events))
	indices := make([]int, len(events))
	for i, event := range events {
		indices[i] = i
		event.Status = StatusPending
		event.LockedOn = time.Time{}
		event.RetryAfter = 0
		updates[i] = event
	}

	// Each claim starts with its release state and has at most one worker
	// writing the outcome. Process waits for all started work before returning.
	err := concurrency.Process(workCtx, indices, func(workCtx context.Context, i int) error {
		// A worker can observe its handler's cancellation before the
		// cancellation has propagated to the context that admits work.
		if workCtx.Err() != nil || handleCtx.Err() != nil || ctx.Err() != nil {
			return nil
		}

		claim := events[i]
		event := claim
		event.nextAttempt()
		err := o.dispatchEvent(handleCtx, event)
		interrupted := errors.Is(err, ErrDispatchInterrupted)
		if interrupted {
			stopWork()
		}

		if err == nil {
			event.setSentStatus()
		} else {
			canceled := canceledByCycle(ctx, handleCtx, err)
			deferred := errors.Is(err, ErrDispatchDeferred)
			if interrupted || deferred || canceled {
				event.Attempts = claim.Attempts
			}
			retries := 0
			if deferred {
				retries = o.retriesWithin(claim.LastAttemptOn)
			}
			o.recordDispatchFailure(handleCtx, &event, err, interrupted || deferred, canceled, retries)
		}

		updates[i] = event
		return nil
	})
	if errors.Is(err, concurrency.ErrWorkerPanic) {
		// The error carries only the panic value's type, never the value. The
		// panicked claim keeps its release state and is retried on a later cycle.
		o.logger.ErrorContext(ctx, "outbox dispatch worker panicked",
			slog.String("category", "worker_panic"), slog.String("error", err.Error()))
	}
	return updates
}

// canceledByCycle identifies a handler interrupted by parent cancellation.
func canceledByCycle(parent, handleCtx context.Context, err error) bool {
	if parent.Err() != context.Canceled || handleCtx.Err() != context.Canceled {
		return false
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.Cause(parent))
}

// retriesWithin is the number of backoff steps the time since last covers. A
// deferred event pays no attempts to grow its backoff by, so the next wait
// continues from the one it has just been through.
func (o *Outbox) retriesWithin(last time.Time) (retries int) {
	if last.IsZero() {
		return 0
	}
	elapsed := time.Since(last)
	for wait := o.retryBaseDelay; wait > 0 && wait < o.retryMaxDelay && wait <= elapsed; {
		retries++
		next := float64(wait) * DefaultRetryFactor
		// Check the cap before converting a potentially overflowing duration.
		if next >= float64(o.retryMaxDelay) {
			break
		}
		// Truncating a fractional nanosecond can leave wait unchanged.
		wait = max(wait+time.Nanosecond, time.Duration(next))
	}
	return retries
}

// recordDispatchFailure records a failed dispatch. An unavailable destination
// leaves the event its attempts and waits by retries, the backoff steps its
// earlier waits came to.
func (o *Outbox) recordDispatchFailure(ctx context.Context, event *Event, err error, unavailable, canceled bool, retries int) {
	event.setErrorStatus(err)
	event.RetryAfter = 0
	logger := o.logger.With(slog.Group("event", "id", event.Id, "key", event.Key, "attempts", event.Attempts))

	switch {
	case unavailable:
		// An outage of the whole destination uses the first backoff interval,
		// regardless of how many deliveries were previously attempted.
		event.RetryAfter = o.retryBackoff(retries, err)
	case canceled:
		// The next cycle can retry immediately.
	case !o.isRetryable(err):
		event.setRejectedStatus()
		o.metrics.eventsRejected.Inc()
		logger.ErrorContext(ctx, "event rejected as permanently undeliverable", slog.Any("error", diagnostics.LogError(err)))
		return
	case !event.isReadyForRetry(o.retryMaxAttempts):
		event.setStatusMaxAttemptReached()
		o.metrics.maxRetriesExhausted.Inc()
		logger.ErrorContext(ctx, "event dead-lettered after exhausting the retry budget", slog.Any("error", diagnostics.LogError(err)))
		return
	default:
		event.RetryAfter = o.retryBackoff(int(event.Attempts)-1, err)
	}

	o.metrics.dispatchRetries.Inc()
	logger.WarnContext(ctx, "failed to dispatch event, scheduling retry",
		slog.Any("error", diagnostics.LogError(err)),
		slog.Duration("next_try_in", event.RetryAfter),
	)
}
