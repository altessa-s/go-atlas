// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package dnsresolver

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/observability/metrics/metricstest"

	"google.golang.org/grpc/resolver"
)

// hang is the familyAnswer delay of a query that never returns: it waits
// for the lookup timeout.
const hang time.Duration = -1

// familyAnswer is the scripted answer of one address family.
type familyAnswer struct {
	addrs []string
	err   error
	// delay is how long the query takes; hang waits for the lookup context.
	delay time.Duration
}

// familyDNS answers A (ip4) and AAAA (ip6) queries from separate scripts
// and records the start of every A query.
type familyDNS struct {
	mu      sync.Mutex
	answers map[string]familyAnswer
	starts  []time.Time
}

func newFamilyDNS(ip4, ip6 familyAnswer) *familyDNS {
	return &familyDNS{answers: map[string]familyAnswer{"ip4": ip4, "ip6": ip6}}
}

func (d *familyDNS) lookup(ctx context.Context, network, _ string) ([]string, error) {
	d.mu.Lock()
	if network == "ip4" {
		d.starts = append(d.starts, time.Now())
	}
	a := d.answers[network]
	d.mu.Unlock()
	if a.delay == hang {
		<-ctx.Done()
		return nil, &net.DNSError{Err: ctx.Err().Error(), Name: "orders.test", IsTimeout: true}
	}
	if a.delay > 0 {
		select {
		case <-time.After(a.delay):
		case <-ctx.Done():
			return nil, &net.DNSError{Err: ctx.Err().Error(), Name: "orders.test", IsTimeout: true}
		}
	}
	return a.addrs, a.err
}

func (d *familyDNS) set(network string, a familyAnswer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers[network] = a
}

func (d *familyDNS) lookups() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]time.Time(nil), d.starts...)
}

func buildFamilies(t *testing.T, dns *familyDNS, opts ...Option) (*fakeConn, resolver.Resolver) {
	t.Helper()
	cc := &fakeConn{}
	opts = append([]Option{withLookup(dns.lookup), WithRefreshJitter(0), WithBackoffJitter(0)}, opts...)
	r, err := NewBuilder(opts...).Build(dnsTarget("", testTarget), cc, resolver.BuildOptions{})
	require.NoError(t, err)
	return cc, r
}

// A family that answers is reported at once, or ResolutionDelay after the
// first answer when the other family is still pending; a slow, hanging or
// failing family never holds back or fails the addresses of the other.
func TestResolverReportsEachFamilyWithoutWaitingForTheOther(t *testing.T) {
	t.Parallel()
	const (
		v4 = "10.0.0.1"
		v6 = "2001:db8::1"
	)
	ep4, ep6 := "10.0.0.1:9000", "[2001:db8::1]:9000"
	type update struct {
		at    time.Duration
		addrs []string
	}
	for _, tc := range []struct {
		name     string
		ip4, ip6 familyAnswer
		updates  []update
		failed   bool
		// next is when the second round of lookups starts.
		next time.Duration
	}{
		{name: "A only", ip4: familyAnswer{addrs: []string{v4}}, ip6: familyAnswer{err: notFound()},
			updates: []update{{0, []string{ep4}}}, next: DefaultRefreshInterval},
		{name: "AAAA only", ip4: familyAnswer{}, ip6: familyAnswer{addrs: []string{v6}},
			updates: []update{{0, []string{ep6}}}, next: DefaultRefreshInterval},
		{name: "both", ip4: familyAnswer{addrs: []string{v4}}, ip6: familyAnswer{addrs: []string{v6}},
			updates: []update{{0, []string{ep4, ep6}}}, next: DefaultRefreshInterval},
		{name: "both within the resolution delay", ip4: familyAnswer{addrs: []string{v4}}, ip6: familyAnswer{addrs: []string{v6}, delay: 40 * time.Millisecond},
			updates: []update{{40 * time.Millisecond, []string{ep4, ep6}}}, next: 40*time.Millisecond + DefaultRefreshInterval},
		{name: "AAAA slow", ip4: familyAnswer{addrs: []string{v4}}, ip6: familyAnswer{addrs: []string{v6}, delay: 2 * time.Second},
			updates: []update{{ResolutionDelay, []string{ep4}}, {2 * time.Second, []string{ep4, ep6}}}, next: 2*time.Second + DefaultRefreshInterval},
		{name: "A slow", ip4: familyAnswer{addrs: []string{v4}, delay: 2 * time.Second}, ip6: familyAnswer{addrs: []string{v6}},
			updates: []update{{ResolutionDelay, []string{ep6}}, {2 * time.Second, []string{ep4, ep6}}}, next: 2*time.Second + DefaultRefreshInterval},
		{name: "AAAA slow and empty", ip4: familyAnswer{addrs: []string{v4}}, ip6: familyAnswer{err: notFound(), delay: 2 * time.Second},
			updates: []update{{ResolutionDelay, []string{ep4}}}, next: 2*time.Second + DefaultRefreshInterval},
		{name: "AAAA hangs", ip4: familyAnswer{addrs: []string{v4}}, ip6: familyAnswer{delay: hang},
			updates: []update{{ResolutionDelay, []string{ep4}}}, next: DefaultLookupTimeout + DefaultRefreshInterval},
		{name: "AAAA fails", ip4: familyAnswer{addrs: []string{v4}}, ip6: familyAnswer{err: errTemporary},
			updates: []update{{0, []string{ep4}}}, next: DefaultRefreshInterval},
		{name: "A fails", ip4: familyAnswer{err: errTemporary}, ip6: familyAnswer{addrs: []string{v6}},
			updates: []update{{0, []string{ep6}}}, next: DefaultRefreshInterval},
		{name: "both fail", ip4: familyAnswer{err: errTemporary}, ip6: familyAnswer{err: errTemporary},
			failed: true, next: DefaultBackoffBaseDelay},
		{name: "A hangs and AAAA is empty", ip4: familyAnswer{delay: hang}, ip6: familyAnswer{err: notFound()},
			failed: true, next: DefaultLookupTimeout + DefaultBackoffBaseDelay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				dns := newFamilyDNS(tc.ip4, tc.ip6)
				cc, r := buildFamilies(t, dns)
				defer r.Close()
				time.Sleep(tc.next)
				synctest.Wait()

				var got []update
				for i, at := range cc.updateTimes() {
					got = append(got, update{at.Sub(start), cc.addresses()[i]})
				}
				require.Equal(t, tc.updates, got)
				if tc.failed {
					require.NotEmpty(t, cc.errors())
					require.NotErrorIs(t, cc.errors()[0], errNoAddresses)
				} else {
					require.Empty(t, cc.errors(), "a family that answered with addresses keeps errors from the connection")
				}
				lookups := dns.lookups()
				require.Len(t, lookups, 2)
				require.Equal(t, tc.next, lookups[1].Sub(start))
			})
		})
	}
}

// A failed family is queried again at every refresh, keeps its previous
// addresses meanwhile and joins the state when it answers. The failure and
// the recovery are each logged once and counted as partial lookups.
func TestResolverFailedFamilyJoinsWhenItRecovers(t *testing.T) {
	t.Parallel()
	collector := metricstest.NewTestCollector()
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		dns := newFamilyDNS(familyAnswer{addrs: []string{"10.0.0.1"}}, familyAnswer{delay: hang})
		cc, r := buildFamilies(t, dns, WithLogger(logger), WithMeter(collector))
		defer r.Close()
		lookups := func(result string) float64 {
			return metricstest.GetCounterValue(t, collector, "test_grpc_dns_resolver_lookups_total", "result", result)
		}

		// Rounds start every lookup timeout plus refresh interval: 0s, 40s, 80s, 120s.
		time.Sleep(3*(DefaultLookupTimeout+DefaultRefreshInterval) - time.Second)
		synctest.Wait()
		require.Equal(t, [][]string{{"10.0.0.1:9000"}}, cc.addresses())
		require.InDelta(t, 3, lookups("partial"), 0)

		dns.set("ip6", familyAnswer{addrs: []string{"2001:db8::1"}})
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Equal(t, [][]string{{"10.0.0.1:9000"}, {"10.0.0.1:9000", "[2001:db8::1]:9000"}}, cc.addresses())
		require.InDelta(t, 1, lookups("ok"), 0)

		// A later failure keeps the family's addresses.
		dns.set("ip6", familyAnswer{err: errTemporary})
		time.Sleep(DefaultRefreshInterval)
		synctest.Wait()
		require.Len(t, cc.addresses(), 2)
		require.InDelta(t, 4, lookups("partial"), 0)
		require.InDelta(t, 0, lookups("error"), 0)
		require.InDelta(t, 2, metricstest.GetGaugeValue(t, collector, "test_grpc_dns_resolver_addresses"), 0)
		require.Empty(t, cc.errors())

		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		require.Len(t, lines, 3, buf.String())
		require.Contains(t, lines[0], "level=WARN")
		require.Contains(t, lines[0], `msg="dns address family failing"`)
		require.Contains(t, lines[0], "family=AAAA")
		require.Contains(t, lines[0], "target=orders.test:9000")
		require.Contains(t, lines[0], "classification=")
		require.Contains(t, lines[1], "level=INFO")
		require.Contains(t, lines[1], `msg="dns address family recovered"`)
		require.Contains(t, lines[1], "family=AAAA")
		require.Contains(t, lines[2], `msg="dns address family failing"`)
	})
}

// The resolver goroutine, the family queries, ResolveNow and Close share no
// unsynchronized state; run with -race.
func TestResolverFamiliesRace(t *testing.T) {
	t.Parallel()
	dns := newFamilyDNS(familyAnswer{addrs: []string{"10.0.0.1"}}, familyAnswer{addrs: []string{"2001:db8::1"}, delay: 2 * ResolutionDelay})
	cc, r := buildFamilies(t, dns, WithRefreshInterval(5*time.Millisecond), WithMinInterval(time.Millisecond),
		WithBackoffBaseDelay(time.Millisecond), WithBackoffMaxDelay(2*time.Millisecond), WithLookupTimeout(20*time.Millisecond))

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					r.ResolveNow(resolver.ResolveNowOptions{})
					time.Sleep(time.Millisecond)
				}
			}
		})
	}
	scripts := []familyAnswer{
		{addrs: []string{"10.0.0.2"}},
		{err: errTemporary},
		{err: notFound()},
		{delay: hang},
		{addrs: []string{"2001:db8::2"}, delay: 2 * ResolutionDelay},
	}
	for i := range 40 {
		dns.set("ip4", scripts[i%len(scripts)])
		dns.set("ip6", scripts[(i+2)%len(scripts)])
		time.Sleep(3 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	r.Close()
	require.NotEmpty(t, cc.addresses())
}
