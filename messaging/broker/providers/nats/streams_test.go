// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package natsprovider_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers/servers/natstest"
	"github.com/altessa-s/go-atlas/messaging/broker"
	"github.com/altessa-s/go-atlas/messaging/broker/msg"

	natsprovider "github.com/altessa-s/go-atlas/messaging/broker/providers/nats"
)

// A publish on a closed connection reports the provider-neutral
// broker.ErrConnectionClosed while still matching the nats.go sentinel.
func TestPublish_ClosedConnectionMatchesBrokerSentinel(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		publish func(*natsprovider.NATS) error
		// wantDriverErr: the async batch path formats the driver error
		// without %w, so only the synchronous path keeps nats' sentinel.
		wantDriverErr bool
	}{
		{name: "publish", wantDriverErr: true, publish: func(p *natsprovider.NATS) error {
			return p.Publish(t.Context(), *msg.NewMessage("orders.created", []byte("a")))
		}},
		{name: "publish_batch", publish: func(p *natsprovider.NATS) error {
			return p.PublishBatch(t.Context(),
				*msg.NewMessage("orders.created", []byte("a")),
				*msg.NewMessage("orders.created", []byte("b")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ns := natstest.StartNATSServer(t)
			conn, _ := natstest.ConnectJetStream(t, ns)
			provider, err := natsprovider.New(conn)
			require.NoError(t, err)
			conn.Close()

			err = tc.publish(provider)
			require.ErrorIs(t, err, broker.ErrConnectionClosed)
			if tc.wantDriverErr {
				require.ErrorIs(t, err, nats.ErrConnectionClosed)
			}
		})
	}
}

// A publish while the client reconnects ends with the caller's deadline. It
// reports broker.ErrDisconnected, and a caller that gave up on its own does not.
func TestPublish_ReconnectingMatchesBrokerSentinel(t *testing.T) {
	t.Parallel()

	ns := natstest.StartNATSServer(t)
	conn, err := nats.Connect(ns.ClientURL(), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	provider, err := natsprovider.New(conn)
	require.NoError(t, err)
	ns.Shutdown()
	require.Eventually(t, conn.IsReconnecting, 5*time.Second, 5*time.Millisecond)

	one := []msg.Message{*msg.NewMessage("orders.created", []byte("a"))}
	batch := append(one, *msg.NewMessage("orders.created", []byte("b")))
	t.Run("deadline_between_sends", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()

		js := provider.JetStream()
		before := js.PublishAsyncPending()
		err := provider.PublishBatch(&deadlineBetweenSends{Context: ctx}, batch...)
		require.ErrorIs(t, err, broker.ErrDisconnected)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, before+1, js.PublishAsyncPending())
	})

	for name, messages := range map[string][]msg.Message{"publish": one, "publish_batch": batch} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			err := provider.PublishBatch(ctx, messages...)
			require.ErrorIs(t, err, broker.ErrDisconnected)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.NotErrorIs(t, err, broker.ErrConnectionClosed)

			ctx, cancel = context.WithCancel(t.Context())
			time.AfterFunc(20*time.Millisecond, cancel)
			err = provider.PublishBatch(ctx, messages...)
			require.ErrorIs(t, err, context.Canceled)
			require.NotErrorIs(t, err, broker.ErrDisconnected)
		})
	}
}

// deadlineBetweenSends lets the first send proceed and holds the next
// context check until the deadline expires, before the ACK loop starts.
type deadlineBetweenSends struct {
	context.Context
	checked atomic.Bool
}

func (ctx *deadlineBetweenSends) Err() error {
	if ctx.checked.Swap(true) {
		<-ctx.Done()
	}
	return ctx.Context.Err()
}

// Other publish failures are not classified as a lost connection.
func TestPublish_OtherErrorIsNotConnectionClosed(t *testing.T) {
	t.Parallel()

	ns := natstest.StartNATSServer(t)
	conn, _ := natstest.ConnectJetStream(t, ns)
	provider, err := natsprovider.New(conn, natsprovider.WithAllowedSubjects("orders.>"))
	require.NoError(t, err)

	err = provider.Publish(t.Context(), *msg.NewMessage("billing.paid", []byte("a")))
	require.Error(t, err)
	require.False(t, errors.Is(err, broker.ErrConnectionClosed))
	require.False(t, errors.Is(err, broker.ErrDisconnected))
}
