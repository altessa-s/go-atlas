// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package natsprovider

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers/servers/natstest"
	"github.com/altessa-s/go-atlas/messaging/broker/msg"
)

// deadConnConsumeContext models a JetStream ConsumeContext whose underlying
// subscription became invalid when the connection closed while a callback is
// still running on waitForMsgs: Closed() is already closed before callbacks stop.
type deadConnConsumeContext struct {
	closed chan struct{}
}

func newDeadConnConsumeContext() *deadConnConsumeContext {
	ch := make(chan struct{})
	close(ch)
	return &deadConnConsumeContext{closed: ch}
}

func (c *deadConnConsumeContext) Stop()                   {}
func (c *deadConnConsumeContext) Drain()                  {}
func (c *deadConnConsumeContext) Closed() <-chan struct{} { return c.closed }

type fakeDeadConnJetStream struct {
	jetstream.JetStream
	stream jetstream.Stream
}

func (js *fakeDeadConnJetStream) StreamNameBySubject(context.Context, string) (string, error) {
	return "ORDERS", nil
}

func (js *fakeDeadConnJetStream) Stream(context.Context, string) (jetstream.Stream, error) {
	return js.stream, nil
}

type fakeDeadConnStream struct {
	jetstream.Stream
	consumer jetstream.Consumer
}

func (s *fakeDeadConnStream) CachedInfo() *jetstream.StreamInfo {
	return &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: "ORDERS", Subjects: []string{"orders.>"}}}
}

func (s *fakeDeadConnStream) CreateOrUpdateConsumer(context.Context, jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return s.consumer, nil
}

type fakeDeadConnConsumer struct {
	jetstream.Consumer
	cc      jetstream.ConsumeContext
	handler jetstream.MessageHandler
}

func (c *fakeDeadConnConsumer) CachedInfo() *jetstream.ConsumerInfo {
	return &jetstream.ConsumerInfo{Name: "ephemeral"}
}

func (c *fakeDeadConnConsumer) Consume(handler jetstream.MessageHandler, _ ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	c.handler = handler
	return c.cc, nil
}

type fakeDeadConnMsg struct {
	jetstream.Msg
	subject string
	data    []byte
	acked   bool
}

func (m *fakeDeadConnMsg) Subject() string      { return m.subject }
func (m *fakeDeadConnMsg) Data() []byte         { return m.data }
func (m *fakeDeadConnMsg) Headers() nats.Header { return nil }
func (m *fakeDeadConnMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return nil, jetstream.ErrNotJSMessage
}
func (m *fakeDeadConnMsg) Ack() error {
	m.acked = true
	return nil
}

type raceCheckHandler struct {
	topic string
	fn    func(context.Context, *msg.Message)
}

func (h *raceCheckHandler) Topic() string                              { return h.topic }
func (h *raceCheckHandler) Handle(ctx context.Context, m *msg.Message) { h.fn(ctx, m) }

// TestStreamSubscriber_UnsubscribeConcurrentWithDeadConnectionCallback
// exercises concurrent shutdown when ConsumeContext.Closed already reports
// closed, and explicitly invokes a late callback after Unsubscribe returns.
func TestStreamSubscriber_UnsubscribeConcurrentWithDeadConnectionCallback(t *testing.T) {
	t.Parallel()

	var ranAfterUnsubscribe atomic.Bool
	var ackedLate bool
	for range 64 {
		consumer := &fakeDeadConnConsumer{cc: newDeadConnConsumeContext()}
		stream := &fakeDeadConnStream{consumer: consumer}
		js := &fakeDeadConnJetStream{stream: stream}
		ss := &streamSubscriber{
			js:       js,
			provider: &NATS{},
			metrics:  newSubscriberMetrics(nil),
		}

		var unsubscribed atomic.Bool
		handler := &raceCheckHandler{
			topic: "orders.created",
			fn: func(_ context.Context, m *msg.Message) {
				if unsubscribed.Load() {
					ranAfterUnsubscribe.Store(true)
				}
				for range 64 {
					runtime.Gosched()
				}
				if unsubscribed.Load() {
					ranAfterUnsubscribe.Store(true)
				}
				_ = m.Ack()
			},
		}

		require.NoError(t, ss.Subscribe(t.Context(), handler))
		cb := consumer.handler
		require.NotNil(t, cb)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			ss.Unsubscribe()
			unsubscribed.Store(true)
		}()
		go func() {
			defer wg.Done()
			<-start
			cb(&fakeDeadConnMsg{subject: "orders.created", data: []byte("payload")})
		}()

		close(start)
		wg.Wait()

		late := &fakeDeadConnMsg{subject: "orders.created", data: []byte("late")}
		cb(late)
		ackedLate = ackedLate || late.acked
	}
	if ackedLate {
		t.Error("a late callback must leave the message unacknowledged")
	}
	require.False(t, ranAfterUnsubscribe.Load(), "handler must not run after Unsubscribe returns")
}

// TestStreamSubscriber_UnsubscribeWaitsForInFlightHandlerAfterConnClose verifies
// against an embedded JetStream server that Unsubscribe still waits for an
// in-flight handler to complete even after the NATS connection is closed.
func TestStreamSubscriber_UnsubscribeWaitsForInFlightHandlerAfterConnClose(t *testing.T) {
	t.Parallel()

	ns := natstest.StartNATSServer(t)
	conn, js := natstest.ConnectJetStream(t, ns)
	_, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ORDERS", Subjects: []string{"orders.>"}})
	require.NoError(t, err)

	provider, err := New(conn)
	require.NoError(t, err)

	sub := SubscriberWithEphemeralConsumer()(provider)

	entered := make(chan struct{})
	var enteredOnce sync.Once
	var handlerDone atomic.Bool

	err = sub.Subscribe(t.Context(), &raceCheckHandler{
		topic: "orders.created",
		fn: func(ctx context.Context, _ *msg.Message) {
			enteredOnce.Do(func() { close(entered) })
			<-ctx.Done()
			handlerDone.Store(true)
		},
	})
	require.NoError(t, err)

	_, err = js.Publish(t.Context(), "orders.created", []byte("in-flight"))
	require.NoError(t, err)

	<-entered
	conn.Close()
	sub.Unsubscribe()

	require.True(t, handlerDone.Load(), "Unsubscribe must wait for the in-flight handler even after conn.Close")
	<-sub.Closed()
}
