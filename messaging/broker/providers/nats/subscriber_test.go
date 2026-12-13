// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package natsprovider_test

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers/servers/natstest"
	"github.com/altessa-s/go-atlas/messaging/broker/msg"
	"github.com/altessa-s/go-atlas/observability/metrics/metricstest"

	natsprovider "github.com/altessa-s/go-atlas/messaging/broker/providers/nats"
)

// funcHandler adapts a function to broker.SubscriberHandler.
type funcHandler struct {
	topic  string
	handle func(context.Context, *msg.Message)
}

func (h funcHandler) Handle(ctx context.Context, m *msg.Message) { h.handle(ctx, m) }
func (h funcHandler) Topic() string                              { return h.topic }

// TestSubscriber_Metrics covers subscriber metric labels and failure counting
// against an embedded JetStream server: a wildcard subscription is labeled by
// its subscription subject, and Nak, Term (also when issued asynchronously after
// the handler returned) and handler panics each count as one processing error.
func TestSubscriber_Metrics(t *testing.T) {
	t.Parallel()

	ns := natstest.StartNATSServer(t)
	conn, js := natstest.ConnectJetStream(t, ns)
	_, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ORDERS", Subjects: []string{"orders.>"}})
	require.NoError(t, err)

	tc := metricstest.NewTestCollector()
	provider, err := natsprovider.New(conn, natsprovider.WithMeter(tc))
	require.NoError(t, err)

	const topic = "orders.*.created"
	done := make(chan struct{}, 8)
	handler := funcHandler{topic: topic, handle: func(_ context.Context, m *msg.Message) {
		if string(m.Data) == "async-nak" {
			// Rejected by a worker after the handler has returned.
			go func() {
				_ = m.Nak(time.Hour)
				done <- struct{}{}
			}()
			return
		}
		defer func() { done <- struct{}{} }()
		switch string(m.Data) {
		case "nak":
			_ = m.Nak(time.Hour) // delay keeps the message from being redelivered during the test
		case "term":
			_ = m.Term()
		case "panic":
			panic("handler failure")
		default:
			_ = m.Ack()
		}
	}}

	sub := natsprovider.SubscriberWithConsumer(&jetstream.ConsumerConfig{
		Durable:       "metrics-test",
		FilterSubject: topic,
		AckPolicy:     jetstream.AckExplicitPolicy,
	})(provider)
	require.NoError(t, sub.Subscribe(t.Context(), handler))
	t.Cleanup(sub.Unsubscribe)

	payloads := map[string]string{
		"orders.t1.created": "ok",
		"orders.t2.created": "ok",
		"orders.t3.created": "nak",
		"orders.t4.created": "term",
		"orders.t5.created": "panic",
		"orders.t6.created": "async-nak",
	}
	for subject, payload := range payloads {
		_, err := js.Publish(t.Context(), subject, []byte(payload))
		require.NoError(t, err)
	}
	for range payloads {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "handler was not invoked for every message")
		}
	}

	counter := func(name, subject string) float64 {
		return metricstest.GetCounterValue(t, tc, name, "subject", subject)
	}
	// The panic counter increments in a deferred recovery after done is sent.
	require.Eventually(t, func() bool {
		return counter("test_broker_message_processing_errors_total", topic) == 4
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, float64(len(payloads)), counter("test_broker_messages_received_total", topic))
	require.Zero(t, counter("test_broker_messages_received_total", "orders.t1.created"))
}

// TestSubscriber_DeduplicateIDReachesTheHandler verifies that the
// deduplication ID, which travels as the JetStream Nats-Msg-Id header, comes
// back as deduplicate_id metadata — on the first delivery and on a
// redelivery — while an explicit deduplicate_id application header wins.
func TestSubscriber_DeduplicateIDReachesTheHandler(t *testing.T) {
	t.Parallel()

	ns := natstest.StartNATSServer(t)
	conn, js := natstest.ConnectJetStream(t, ns)
	_, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "INVOICES", Subjects: []string{"invoices.>"}})
	require.NoError(t, err)
	provider, err := natsprovider.New(conn)
	require.NoError(t, err)

	type delivery struct {
		data string
		meta msg.Meta
	}
	got := make(chan delivery, 8)
	redelivered := false
	sub := natsprovider.SubscriberWithConsumer(&jetstream.ConsumerConfig{
		Durable:       "dedup-test",
		FilterSubject: "invoices.>",
		AckPolicy:     jetstream.AckExplicitPolicy,
	})(provider)
	require.NoError(t, sub.Subscribe(t.Context(), funcHandler{topic: "invoices.>", handle: func(_ context.Context, m *msg.Message) {
		if string(m.Data) == "redeliver" && !redelivered {
			redelivered = true // handlers of one consumer run sequentially
			_ = m.Nak(0)
		} else {
			_ = m.Ack()
		}
		got <- delivery{data: string(m.Data), meta: m.Metadata}
	}}))
	t.Cleanup(sub.Unsubscribe)

	receive := func() delivery {
		t.Helper()
		select {
		case d := <-got:
			return d
		case <-time.After(5 * time.Second):
			require.FailNow(t, "message was not delivered")
			return delivery{}
		}
	}
	dedupID := func(d delivery) (string, bool) {
		var (
			value string
			count int
		)
		for _, m := range d.meta {
			if m.Key == msg.MetaKeyDeduplicateId {
				value = m.Value
				count++
			}
		}
		require.LessOrEqual(t, count, 1, "deduplicate_id appears more than once: %v", d.meta)
		return value, count == 1
	}

	ctx := t.Context()
	require.NoError(t, provider.Publish(ctx, *msg.NewMessageWithMeta("invoices.paid", []byte("keyed"),
		msg.Meta{{Key: msg.MetaKeyDeduplicateId, Value: "invoice-9-paid"}, {Key: "tenant", Value: "t1"}})))
	d := receive()
	id, ok := dedupID(d)
	require.True(t, ok, "metadata: %v", d.meta)
	require.Equal(t, "invoice-9-paid", id)
	tenant, _ := d.meta.Value("tenant")
	require.Equal(t, "t1", tenant)

	require.NoError(t, provider.Publish(ctx, *msg.NewMessage("invoices.paid", []byte("unkeyed"))))
	d = receive()
	_, ok = dedupID(d)
	require.False(t, ok, "a message published without an ID must not gain one: %v", d.meta)

	require.NoError(t, provider.Publish(ctx, *msg.NewMessageWithMeta("invoices.paid", []byte("redeliver"),
		msg.Meta{{Key: msg.MetaKeyDeduplicateId, Value: "invoice-10-paid"}})))
	for range 2 {
		d = receive()
		require.Equal(t, "redeliver", d.data)
		id, ok = dedupID(d)
		require.True(t, ok, "metadata: %v", d.meta)
		require.Equal(t, "invoice-10-paid", id)
	}

	// A foreign publisher setting both headers: the application header wins.
	raw := nats.NewMsg("invoices.paid")
	raw.Data = []byte("explicit")
	raw.Header.Set(jetstream.MsgIDHeader, "transport-id")
	raw.Header.Set(msg.MetaKeyDeduplicateId, "business-id")
	_, err = js.PublishMsg(ctx, raw)
	require.NoError(t, err)
	d = receive()
	id, ok = dedupID(d)
	require.True(t, ok, "metadata: %v", d.meta)
	require.Equal(t, "business-id", id)
}

// TestSubscriber_EphemeralConsumerFiltersBySubject verifies that an ephemeral
// subscription only receives messages for its own subject, not the rest of the
// stream it shares, and only those published after it subscribed.
func TestSubscriber_EphemeralConsumerFiltersBySubject(t *testing.T) {
	t.Parallel()

	ns := natstest.StartNATSServer(t)
	conn, js := natstest.ConnectJetStream(t, ns)
	_, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ORDERS", Subjects: []string{"orders.>"}})
	require.NoError(t, err)

	provider, err := natsprovider.New(conn)
	require.NoError(t, err)

	// Already in the stream before Subscribe: must not be delivered.
	_, err = js.Publish(t.Context(), "orders.0.created", []byte("x"))
	require.NoError(t, err)

	got := make(chan string, 8)
	sub := natsprovider.SubscriberWithEphemeralConsumer()(provider)
	require.NoError(t, sub.Subscribe(t.Context(), funcHandler{topic: "orders.*.created", handle: func(_ context.Context, m *msg.Message) {
		_ = m.Ack()
		got <- m.Topic
	}}))
	t.Cleanup(sub.Unsubscribe)

	for _, subject := range []string{"orders.1.deleted", "orders.1.created", "orders.2.updated"} {
		_, err := js.Publish(t.Context(), subject, []byte("x"))
		require.NoError(t, err)
	}

	select {
	case subject := <-got:
		require.Equal(t, "orders.1.created", subject)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "matching message was not delivered")
	}
	select {
	case subject := <-got:
		require.FailNow(t, "unexpected delivery", subject)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestSubscriber_DeliveryMetadataReachesTheHandler verifies that a JetStream
// delivery carries its stream sequence and its delivery count, and that a
// redelivery keeps the sequence and counts up.
func TestSubscriber_DeliveryMetadataReachesTheHandler(t *testing.T) {
	t.Parallel()

	ns := natstest.StartNATSServer(t)
	conn, js := natstest.ConnectJetStream(t, ns)
	_, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "RECEIPTS", Subjects: []string{"receipts.>"}})
	require.NoError(t, err)
	provider, err := natsprovider.New(conn)
	require.NoError(t, err)

	type delivery struct {
		seq, count uint64
	}
	got := make(chan delivery, 4)
	redelivered := false
	sub := natsprovider.SubscriberWithConsumer(&jetstream.ConsumerConfig{
		Durable:       "delivery-test",
		FilterSubject: "receipts.>",
		AckPolicy:     jetstream.AckExplicitPolicy,
	})(provider)
	require.NoError(t, sub.Subscribe(t.Context(), funcHandler{topic: "receipts.>", handle: func(_ context.Context, m *msg.Message) {
		seq, seqOK := m.StreamSequence()
		count, countOK := m.DeliveryCount()
		require.True(t, seqOK && countOK, "metadata: %v", m.Metadata)
		if string(m.Data) == "second" && !redelivered {
			redelivered = true // handlers of one consumer run sequentially
			_ = m.Nak(0)
		} else {
			_ = m.Ack()
		}
		got <- delivery{seq: seq, count: count}
	}}))
	t.Cleanup(sub.Unsubscribe)

	receive := func() delivery {
		t.Helper()
		select {
		case d := <-got:
			return d
		case <-time.After(5 * time.Second):
			require.FailNow(t, "message was not delivered")
			return delivery{}
		}
	}

	ctx := t.Context()
	require.NoError(t, provider.Publish(ctx, *msg.NewMessage("receipts.issued", []byte("first"))))
	require.Equal(t, delivery{seq: 1, count: 1}, receive())
	require.NoError(t, provider.Publish(ctx, *msg.NewMessage("receipts.issued", []byte("second"))))
	require.Equal(t, delivery{seq: 2, count: 1}, receive())
	require.Equal(t, delivery{seq: 2, count: 2}, receive())
}
