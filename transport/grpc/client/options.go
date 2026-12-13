// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package client

//go:generate go tool optgen generate --type=retryOptions --option-type=RetryOption --option-prefix=Retry --output=retry_options_gen.go
//go:generate go tool optgen generate --type=connectBackoffOptions --option-type=ConnectBackoffOption --option-prefix=ConnectBackoff --output=connect_backoff_options_gen.go
//go:generate go tool optgen generate --type=options

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/altessa-s/go-atlas/observability/health"
	"github.com/altessa-s/go-atlas/observability/metrics"
	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/transport/grpc/client/dnsresolver"
	"github.com/altessa-s/go-atlas/transport/grpc/client/pool"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// DefaultClientHealthServiceName is the default service name used when health
// reporting is configured. It mirrors the metrics subsystem
// convention so dashboards and alerts stay aligned.
const DefaultClientHealthServiceName = "grpc_client"

// Default configuration values.
const (
	// DefaultMutationTimeout is the default timeout for mutation operations (Create/Update/Delete).
	DefaultMutationTimeout = 30 * time.Second

	// DefaultQueryTimeout is the default timeout for query operations (Get/List).
	DefaultQueryTimeout = 5 * time.Second

	// DefaultMaxRetryAttempts is the default maximum number of retry attempts.
	DefaultMaxRetryAttempts = 5

	// DefaultInitialBackoff is the default initial backoff duration between retries.
	DefaultInitialBackoff = 1 * time.Second

	// DefaultMaxBackoff is the default maximum backoff duration.
	DefaultMaxBackoff = 10 * time.Second

	// DefaultBackoffMultiplier is the default multiplier for exponential backoff.
	DefaultBackoffMultiplier = 2.0

	// MinConnectTimeout is the minimum connection timeout.
	MinConnectTimeout = 10 * time.Second

	// KeepaliveTime is the interval at which keepalive pings are sent.
	KeepaliveTime = 30 * time.Second

	// KeepaliveTimeout is the timeout for keepalive ping acknowledgment.
	KeepaliveTimeout = 10 * time.Second
)

// DefaultRetryableStatusCodes lists the gRPC status code names that trigger an
// automatic retry when retry is enabled via [WithRetry].
var DefaultRetryableStatusCodes = []string{"UNAVAILABLE", "DEADLINE_EXCEEDED", "RESOURCE_EXHAUSTED"}

// ErrorConverter transforms a gRPC [status.Status] into a domain-specific error.
// Set one via [WithErrorConverter] to override the default [ParseStatusError] behavior
// in the client's error-status interceptor.
type ErrorConverter func(ctx context.Context, st *status.Status) error

// ProxyFunc resolves the proxy URL for an outgoing connection. It
// matches the signature of [http.Transport.Proxy] and the
// [net/http/client.ProxyFunc] alias, so resolvers are
// interchangeable between the two clients.
//
// Returning (nil, nil) means "no proxy for this connection";
// returning a non-nil error aborts the dial.
//
// When [WithProxyTLSConfig] is also enabled, note that the dialed
// address becomes the proxy itself when one is configured — set the
// proxy host's CIDR allowlist accordingly if it sits behind a private
// network filter.
type ProxyFunc = func(*http.Request) (*url.URL, error)

// options holds the internal configuration state for the gRPC client.
// This struct is not exported and is modified through Option functions.
type options struct {
	tlsConfig *tls.Config `optgen:"default=defaultSecureTLSConfig()"`
	// Set by WithInsecure: it clears tlsConfig and marks plaintext transport.
	insecure bool         `optgen:"manual"`
	logger   *slog.Logger `optgen:"default=slog.New(slog.DiscardHandler)"`
	appName  string
	pool     ConnPool `optgen:"notnil"`
	// WithInterceptors appends client interceptors to the dependency-ordered default chain.
	interceptors []interceptors.ClientInterceptor `optgen:"append" optval:"nodup"`
	// WithMeter enables outgoing gRPC metrics.
	meter metrics.Meter
	// WithTracer enables outgoing gRPC spans and W3C trace context propagation.
	tracer tracing.Tracer
	// Enabled by generated WithRetry through its enables directive.
	enableRetry bool `opt:"-"`
	// WithRetry enables automatic retry. Without retry options it uses exponential
	// backoff and retries on UNAVAILABLE, DEADLINE_EXCEEDED, and RESOURCE_EXHAUSTED;
	// the generated [RetryOption] values override individual policy settings.
	//
	// Example:
	//
	//	c, err := client.New(ctx, "localhost:8080",
	//		client.WithRetry(
	//			client.WithRetryMaxBackoff(5*time.Second),
	//			client.WithRetryBackoffMultiplier(1.5),
	//			client.WithRetryStatusCodes("UNAVAILABLE", "INTERNAL"),
	//		),
	//		client.WithInsecure(),
	//	)
	retryOptions *retryOptions `optfn:"Retry=newRetryOptions" optgen:"enables=enableRetry"`
	// WithServiceConfig applies the gRPC service config that the owner of the server publishes (JSON, see
	// package serviceconfig): its load balancing, its per-method retry policies and its retry throttling. The client
	// adds its health check entry and round-robin balancing when the config names neither. It cannot be combined
	// with WithRetry, which builds a retry policy of its own.
	serviceConfig string
	// WithIdempotencyKeyField names the string field of a request that carries its idempotency key, usually
	// "request_id". Before the first attempt of a unary call whose request has that field empty, the client sends a
	// copy of the request with a new UUID in it, so every retry of the call carries the same key and the server
	// acts once. The caller's message is left unchanged.
	idempotencyKeyField string
	mutationTimeout     time.Duration `optgen:"default=DefaultMutationTimeout"`
	queryTimeout        time.Duration `optgen:"default=DefaultQueryTimeout"`
	// WithTimeoutCeiling makes [Client.ApplyQueryTimeout] and [Client.ApplyMutationTimeout]
	// also shorten caller deadlines that exceed the configured timeout. By default, these
	// helpers apply the timeout only when the caller has no deadline.
	timeoutCeiling   bool              `opt:"TimeoutCeiling"`
	extraDialOptions []grpc.DialOption `opt:"DialOptions" optgen:"append"`
	errorConverter   ErrorConverter
	// proxy resolves the proxy URL for outgoing connections. The auto-generated
	// setter is named WithProxyFunc to free the WithProxy name for the more
	// common host/port/auth convenience setter declared below.
	proxy ProxyFunc `opt:"ProxyFunc"`
	// proxyTLSConfig customizes the TLS handshake to https:// proxies
	// (e.g. a corporate proxy fronted by a self-signed cert). Has no
	// effect for plain http:// or socks5:// proxies, which never
	// TLS-wrap the proxy connection.
	proxyTLSConfig *tls.Config
	// healthCoordinator opts the client into [observability/health]
	// integration. In single-connection mode the client runs its own
	// [grpc.ClientConn.WaitForStateChange] watcher; in pool mode it
	// subscribes to [pool.ConnectionPool.SubscribeTarget] for its address.
	// Leave nil to disable.
	healthCoordinator health.Reporter `optgen:"notnil,resets=scopedHealthReporter"`
	// WithScopedHealthReporter binds health notifications and teardown to an
	// individual registration, including concurrent replacements of its name.
	scopedHealthReporter health.ScopedReporter `optgen:"notnil,resets=healthCoordinator"`
	// healthServiceName is the service name used when registering the
	// client's checker. Defaults to [DefaultClientHealthServiceName].
	healthServiceName string `optgen:"default=DefaultClientHealthServiceName"`
	// healthStateMapper translates [connectivity.State] into
	// [health.ServingStatus]. Set via [WithHealthStateMapper]. A nil value
	// is rejected by the option; the helper falls back to
	// [pool.DefaultStateMapper] when the field is unset.
	healthStateMapper pool.StateMapper `optgen:"notnil,default=pool.DefaultStateMapper"`
	// WithoutHealthCheck disables the client-side watch of the server's overall health (service name "").
	// The watch takes subchannels reporting NOT_SERVING out of rotation.
	// WithHealthCoordinator separately reports the local connection state.
	withoutHealthCheck bool `opt:"HealthCheck" optval:"invert"`
	// WithDNSResolver enables the Atlas [dnsresolver] for targets without a scheme and dns targets.
	// By default the client uses grpc-go's resolver selection, preserving DNS TXT service configs and global builders.
	// Call WithDNSResolver with no options to enable it with its defaults, or tune it,
	// for example with [dnsresolver.WithRefreshInterval]. Values from repeated calls accumulate; a later one wins.
	// The client supplies its logger and meter first, so a resolver option can override them.
	//
	// Example:
	//
	//	c, err := client.New(ctx, "inventory.default.svc:9000",
	//		client.WithDNSResolver(
	//			dnsresolver.WithRefreshInterval(10*time.Second),
	//			dnsresolver.WithBackoffMaxDelay(3*time.Second),
	//		),
	//	)
	dnsResolverOptions dnsResolverOptions `optfn:"DNSResolver=.appendOptions" optgen:"enables=enableDNSResolver"`
	// enableDNSResolver is set by WithDNSResolver, including with no arguments.
	enableDNSResolver bool `opt:"-"`
	// WithConnectBackoff sets the backoff between attempts to connect to an address. Without options it keeps
	// grpc-go's defaults (1s base delay, multiplier 1.6, jitter 0.2, 120s cap); the generated
	// [ConnectBackoffOption] values override individual settings.
	//
	// Example:
	//
	//	c, err := client.New(ctx, "inventory:9000",
	//		client.WithConnectBackoff(client.WithConnectBackoffMaxDelay(10*time.Second)),
	//	)
	connectBackoff *connectBackoffOptions `optfn:"ConnectBackoff=newConnectBackoffOptions" optgen:"default=defaultConnectBackoffOptions()"`
}

type dnsResolverOptions []dnsresolver.Option

func (o dnsResolverOptions) appendOptions(opts ...dnsresolver.Option) dnsResolverOptions {
	return append(o, opts...)
}

// WithInsecure disables TLS and uses an insecure plaintext connection.
// This should only be used for local development or testing.
// Never use this in production environments.
//
// Example:
//
//	client, err := client.New(ctx, "localhost:8080",
//		client.WithInsecure(),
//	)
func WithInsecure() Option {
	return func(o *options) {
		o.tlsConfig = nil
		o.insecure = true
	}
}

// DefaultIdempotencyKeyField is the request field that [WithCallPolicy]
// fills: the idempotency key of AIP-155.
const DefaultIdempotencyKeyField = "request_id"

// WithCallPolicy applies the call policy that the owner of a server publishes
// with its client: the owner's service config ([WithServiceConfig]), a new
// idempotency key in an empty request_id field ([WithIdempotencyKeyField]),
// and the Atlas DNS resolver with its defaults ([WithDNSResolver]), which
// resolves the address again every 30 seconds so the client reaches pods
// added behind a headless service. A later WithDNSResolver tunes the resolver.
//
// Example:
//
//	//go:embed service_config.json
//	var serviceConfig string
//
//	c, err := client.New(ctx, "inventory.shop.svc.cluster.local:9090",
//		client.WithCallPolicy(serviceConfig),
//	)
func WithCallPolicy(serviceConfig string) Option {
	return func(o *options) {
		WithServiceConfig(serviceConfig)(o)
		WithIdempotencyKeyField(DefaultIdempotencyKeyField)(o)
		WithDNSResolver()(o)
	}
}

// WithProxy routes connections through an HTTP proxy at host:port with
// optional credentials. Pass nil auth for an anonymous proxy; build auth
// with [url.UserPassword] or [url.User]. The scheme is always http —
// for https/socks5 proxies use [WithProxyURL]. Setting this overrides
// grpc-go's default HTTPS_PROXY/HTTP_PROXY/NO_PROXY environment lookup.
//
// Invalid host or port produce a resolver that fails on the first dial
// rather than silently falling back to the env-based default.
//
// Example:
//
//	c, err := client.New(ctx, "service:443",
//	    client.WithProxy("proxy.corp", 3128, url.UserPassword("svc", token)),
//	)
func WithProxy(host string, port int, auth *url.Userinfo) Option {
	if host == "" {
		return WithProxyFunc(failingProxy(errors.New("grpcclient: WithProxy: empty host")))
	}
	if port < 1 || port > 65535 {
		return WithProxyFunc(failingProxy(fmt.Errorf("grpcclient: WithProxy: invalid port %d", port)))
	}
	u := &url.URL{
		Scheme: "http",
		User:   auth,
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
	}
	return WithProxyFunc(http.ProxyURL(u))
}

// WithProxyURL routes connections through the given proxy URL. Supported
// schemes are http, https, socks5, and socks5h. Credentials embedded
// in the URL (http://user:pass@proxy:port) trigger Proxy-Authorization
// automatically. Setting this overrides grpc-go's default
// HTTPS_PROXY/HTTP_PROXY/NO_PROXY environment lookup.
//
// A nil URL produces a resolver that fails on the first dial rather
// than silently falling back to the env-based default.
func WithProxyURL(u *url.URL) Option {
	if u == nil {
		return WithProxyFunc(failingProxy(errors.New("grpcclient: WithProxyURL: nil URL")))
	}
	return WithProxyFunc(http.ProxyURL(u))
}

// WithoutProxy disables proxy resolution entirely, including grpc-go's
// default HTTPS_PROXY/HTTP_PROXY/NO_PROXY environment lookup. Use when
// the process runs in an environment where HTTPS_PROXY is set but a
// specific gRPC client must connect directly.
func WithoutProxy() Option {
	return WithProxyFunc(noProxyResolver)
}

// noProxyResolver always reports "no proxy", overriding grpc-go's
// env-based lookup. Returning (nil, nil) is the contract documented
// on [http.Transport.Proxy].
//
//nolint:nilnil // (nil, nil) is the http.Transport.Proxy "no proxy" contract.
func noProxyResolver(*http.Request) (*url.URL, error) { return nil, nil }

// failingProxy returns a resolver that always fails with err. Used by
// the convenience proxy options when their inputs are invalid so that
// misconfiguration surfaces at first dial instead of being masked by
// the default env-based proxy.
func failingProxy(err error) ProxyFunc {
	return func(*http.Request) (*url.URL, error) { return nil, err }
}
