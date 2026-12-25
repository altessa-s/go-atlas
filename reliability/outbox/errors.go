// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outbox

import "errors"

// Sentinel errors for the outbox package.
var (
	// ErrHandlerPanicked marks a dispatch attempt that panicked. The panic
	// payload is discarded and the attempt follows the retry budget.
	ErrHandlerPanicked = errors.New("outbox handler panicked")

	// ErrDispatchInterrupted tells the outbox that the destination was
	// unavailable for the send. The outbox stops starting new sends in the
	// current cycle and reschedules this event without charging an attempt.
	ErrDispatchInterrupted = errors.New("outbox dispatch interrupted")

	// ErrDispatchDeferred tells the outbox that the destination of this event
	// does not take it yet, through no fault of the event: its stream does not
	// exist, or its endpoint asks to come back later. The outbox reschedules
	// the event without charging an attempt and goes on with the other events
	// of the cycle. The wait grows from one deferral to the next, up to
	// [WithRetryMaxDelay].
	ErrDispatchDeferred = errors.New("outbox dispatch deferred")

	// ErrTaskIDCollision is returned from registerTasks when two or more of
	// the configured scheduler task IDs (dispatch / unlock / expire /
	// cleanup) are equal. The underlying scheduler upserts by ID, so a
	// collision would silently overwrite the first task's Func pointer
	// with the second's — we surface it as a startup error instead.
	ErrTaskIDCollision = errors.New("outbox scheduler task IDs must be distinct")

	// ErrEmptyKey is returned from Save for an event with no routing key.
	// An empty key would be published to an empty subject, which every broker
	// either rejects at publish time or silently routes nowhere.
	ErrEmptyKey = errors.New("outbox event key must not be empty")

	// ErrPayloadTooLarge is returned from Save when Event.Payload exceeds the
	// configured limit — see [WithMaxPayloadBytes]. Rejecting at Save keeps the
	// failure inside the caller's transaction boundary, where it can still be
	// handled, instead of surfacing later as a store or broker error.
	ErrPayloadTooLarge = errors.New("outbox event payload exceeds the configured limit")

	// ErrWatchUnsupported is returned from [Outbox.Watch] when the store cannot
	// push notifications — either it does not implement [Watcher] at all, or
	// the deployment behind it lacks the capability (a standalone mongod has no
	// oplog, so it cannot serve change streams).
	//
	// It is a capability report, not a failure: dispatch keeps working on the
	// scheduled poll cycle, only without the latency shortcut. Callers should
	// log it and move on rather than treat it as a startup error.
	ErrWatchUnsupported = errors.New("outbox store does not support change notifications")
)
