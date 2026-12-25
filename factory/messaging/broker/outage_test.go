// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"context"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers/servers/natstest"
	"github.com/altessa-s/go-atlas/messaging/broker/msg"
	"github.com/altessa-s/go-atlas/messaging/broker/outbox"

	natsconfig "github.com/altessa-s/go-atlas/config/nats"
	natsfactory "github.com/altessa-s/go-atlas/factory/infrastructure/nats"
	natsprovider "github.com/altessa-s/go-atlas/messaging/broker/providers/nats"
	dataoutbox "github.com/altessa-s/go-atlas/reliability/outbox"
)

// queue is an in-memory outbox table: a fetch claims every event that is still
// owed a delivery, as if each backoff had elapsed.
type queue struct {
	mu     sync.Mutex
	events map[string]dataoutbox.Event
	order  []string
}

func newQueue() *queue { return &queue{events: map[string]dataoutbox.Event{}} }

func (q *queue) FetchUnprocessedEvents(_ context.Context, limit uint32) ([]dataoutbox.Event, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []dataoutbox.Event
	for _, id := range q.order {
		e := q.events[id]
		if e.Status != dataoutbox.StatusPending && e.Status != dataoutbox.StatusFailed {
			continue
		}
		e.Status = dataoutbox.StatusInProgress
		q.events[id] = e
		if out = append(out, e); len(out) == int(limit) {
			break
		}
	}
	return out, nil
}

func (q *queue) SaveEvents(_ context.Context, events ...dataoutbox.Event) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range events {
		q.events[e.Id] = e
		q.order = append(q.order, e.Id)
	}
	return nil
}

func (q *queue) UpdateEvents(_ context.Context, events ...dataoutbox.Event) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range events {
		q.events[e.Id] = e
	}
	return nil
}

func (q *queue) DeleteProcessedEvents(context.Context, time.Duration) error { return nil }
func (q *queue) UnlockStuckEvents(context.Context, time.Duration) error     { return nil }
func (q *queue) ExpireEvents(context.Context) (int64, error)                { return 0, nil }
func (q *queue) Stats(context.Context) (dataoutbox.Stats, error)            { return dataoutbox.Stats{}, nil }

func (q *queue) list() []dataoutbox.Event {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Collect(func(yield func(dataoutbox.Event) bool) {
		for _, id := range q.order {
			if !yield(q.events[id]) {
				return
			}
		}
	})
}

// link is a TCP relay to addr that can stop passing bytes in both directions,
// as a stalled server does, and be cut, as a stopped server is.
type link struct {
	addr   string
	ln     net.Listener
	paused atomic.Bool
	mu     sync.Mutex
	conns  []net.Conn
}

func newLink(t *testing.T, addr string) *link {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	l := &link{addr: addr, ln: ln}
	go l.serve()
	t.Cleanup(l.cut)
	return l
}

func (l *link) serve() {
	for {
		in, err := l.ln.Accept()
		if err != nil {
			return
		}
		out, err := net.Dial("tcp", l.addr)
		if err != nil {
			_ = in.Close()
			continue
		}
		l.mu.Lock()
		l.conns = append(l.conns, in, out)
		l.mu.Unlock()
		go l.pipe(in, out)
		go l.pipe(out, in)
	}
}

func (l *link) pipe(dst io.Writer, src io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		for l.paused.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (l *link) cut() {
	_ = l.ln.Close()
	l.paused.Store(false)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		_ = c.Close()
	}
}

func (l *link) host() string { return "127.0.0.1:" + strconv.Itoa(l.ln.Addr().(*net.TCPAddr).Port) }

type outage struct {
	ob    *outbox.Outbox
	queue *queue
	conn  *natsfactory.ManagedConn
	link  *link
	js    jetstream.JetStream
}

// newOutage connects a NATS provider built by the framework's own factory with
// its default configuration and puts an outbox on top of it.
func newOutage(t *testing.T, opts ...dataoutbox.Option) *outage {
	t.Helper()
	ns := natstest.StartNATSServer(t)
	relay := newLink(t, ns.Addr().String())
	cfg := natsconfig.Default()
	cfg.Hosts = []string{"nats://" + relay.host()}
	cfg.ReconnectWait = 20 * time.Millisecond
	cfg.PingInterval = 50 * time.Millisecond
	cfg.ConnectTimeout = 100 * time.Millisecond
	conn, err := natsfactory.New(&cfg).Build()
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	provider, err := natsprovider.New(conn.Conn)
	require.NoError(t, err)
	js, err := jetstream.New(conn.Conn)
	require.NoError(t, err)
	_, err = js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ORDERS", Subjects: []string{"orders.>"}})
	require.NoError(t, err)

	q := newQueue()
	opts = append([]dataoutbox.Option{dataoutbox.WithHandleTimeout(300 * time.Millisecond)}, opts...)
	return &outage{ob: outbox.New(q, provider, outbox.WithOutboxOptions(opts...)), queue: q, conn: conn, link: relay, js: js}
}

func (o *outage) save(t *testing.T, topics ...string) {
	t.Helper()
	for _, topic := range topics {
		require.NoError(t, o.ob.Publish(t.Context(), *msg.NewMessage(topic, []byte(`{"id":1}`))))
	}
}

func (o *outage) cycles(t *testing.T, n int) {
	t.Helper()
	for range n {
		require.NoError(t, o.ob.RunDispatchCycle(t.Context()))
	}
}

func report(t *testing.T, events []dataoutbox.Event) {
	t.Helper()
	for _, e := range events {
		last := ""
		if e.LastError != nil {
			last = *e.LastError
		}
		t.Logf("%s: status=%s attempts=%d last_error=%q", e.Key, e.Status, e.Attempts, last)
	}
}

// The server is gone and the connection is reconnecting, which is where the
// factory's unlimited reconnects keep it for the whole outage.
func TestOutage_StoppedServerKeepsTheRetryBudget(t *testing.T) {
	t.Parallel()
	o := newOutage(t)
	o.save(t, "orders.created")
	o.link.cut()
	require.Eventually(t, func() bool { return o.conn.IsReconnecting() }, 5*time.Second, 5*time.Millisecond)

	o.cycles(t, dataoutbox.DefaultRetryMaxAttempts)
	report(t, o.queue.list())
	require.False(t, o.conn.IsClosed(), "the connection never closes during an outage")
	require.Equal(t, dataoutbox.StatusFailed, o.queue.list()[0].Status)
	require.Zero(t, o.queue.list()[0].Attempts)
}

// A stalled server keeps the TCP connection open. The client's pings notice it,
// and from then on the outage costs no attempts either.
func TestOutage_StalledServerKeepsTheRetryBudget(t *testing.T) {
	t.Parallel()
	o := newOutage(t)
	o.save(t, "orders.created")
	o.link.paused.Store(true)
	require.Eventually(t, func() bool { return o.conn.IsReconnecting() }, 5*time.Second, 5*time.Millisecond)

	o.cycles(t, dataoutbox.DefaultRetryMaxAttempts)
	report(t, o.queue.list())
	require.Equal(t, dataoutbox.StatusFailed, o.queue.list()[0].Status)
	require.Zero(t, o.queue.list()[0].Attempts)
}

// While the connection is up, a failed publish spends an attempt and the rest
// of the batch leaves: a subject no stream takes, and a subject whose only
// subscriber never acknowledges.
func TestOutage_LiveConnectionSpendsTheRetryBudget(t *testing.T) {
	t.Parallel()
	o := newOutage(t, dataoutbox.WithHandleTimeout(2*time.Second))
	_, err := o.conn.Subscribe("silent.>", func(*nats.Msg) {})
	require.NoError(t, err)
	topics := []string{"invoices.paid", "silent.created"}
	for range 64 {
		topics = append(topics, "orders.created")
	}
	o.save(t, topics...)

	o.cycles(t, 1)
	events := o.queue.list()
	report(t, events[:2])
	for _, e := range events[:2] {
		require.Equal(t, dataoutbox.StatusFailed, e.Status)
		require.EqualValues(t, 1, e.Attempts)
	}
	for _, e := range events[2:] {
		require.Equal(t, dataoutbox.StatusSent, e.Status)
	}
}
