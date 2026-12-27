// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package client

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/altessa-s/go-atlas-core/runtime/panics"
	"github.com/altessa-s/go-atlas-core/time/timeformat"
	"github.com/altessa-s/go-atlas-core/types/nilcheck"
	"github.com/altessa-s/go-atlas/transport/grpc/client/dnsresolver"
	"github.com/altessa-s/go-atlas/transport/grpc/internal/grpcstatus"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	// Register grpc-go's client-side Health/Watch implementation.
	_ "google.golang.org/grpc/health"

	coreslices "github.com/altessa-s/go-atlas-core/collections/slices"
	corecontext "github.com/altessa-s/go-atlas-core/context"
	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	grpcinterceptors "github.com/altessa-s/go-atlas/transport/grpc/interceptors"
	grpclogger "github.com/altessa-s/go-atlas/transport/grpc/interceptors/logger"
	grpcmetrics "github.com/altessa-s/go-atlas/transport/grpc/interceptors/metrics"
	grpctracing "github.com/altessa-s/go-atlas/transport/grpc/interceptors/tracing"
)

// Client is a generic gRPC client with connection management, retry, and health checking.
// It provides a foundation for building service-specific gRPC clients with consistent
// behavior for connection pooling, automatic retry, logging, and error handling.
//
// Create a Client with [New]. In single-connection mode (default), the client holds
// one persistent [grpc.ClientConn]. In pool mode (when [WithPool] is used),
// connections are obtained from a [ConnPool] and must be returned via
// [Client.ReturnConnection].
//
// All exported methods are safe for concurrent use after construction. The
// underlying [grpc.ClientConn] and [ConnPool] handle their own
// synchronization.
//
// Basic usage (single connection mode):
//
//	c, err := client.New(ctx, "localhost:8080",
//		client.WithInsecure(),
//	)
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer c.Close(ctx)
//
// With connection pool (recommended for high-throughput):
//
//	p := pool.New(
//		pool.WithSize(20),
//		pool.WithMaxIdleTime(time.Hour),
//	)
//	stop, _ := p.Start(ctx)
//	defer stop()
//
//	c, err := client.New(ctx, "localhost:8080",
//		client.WithPool(p),
//		client.WithRetry(),
//	)
type Client struct {
	address string
	options options

	backend connBackend

	// health is the optional [observability/health] integration. nil when
	// no coordinator is configured.
	health    *clientHealth
	closeOnce sync.Once
	closeErr  error
}

// New creates a new gRPC client connected to address.
//
// In single-connection mode (the default), a persistent connection is established
// immediately. In pool mode (when [WithPool] is provided), no connection
// is created until [Client.GetConnection] is called.
//
// The returned client must be closed with [Client.Close] when no longer needed
// (pool-mode clients are closed through the pool's stop function instead).
func New(ctx context.Context, address string, opts ...Option) (*Client, error) {
	c := &Client{
		address: address,
		options: *newOptions(opts...),
	}

	if err := c.connect(ctx); err != nil {
		return nil, err
	}

	return c, nil
}

// connect establishes the connection to the gRPC server.
// In pool mode it binds the complete dial policy to the pool; connections are created lazily.
// Otherwise, it creates a single persistent connection.
func (c *Client) connect(ctx context.Context) error {
	dialOpts, err := c.dialOptions() //nolint:contextcheck // Builds static policy; matcher validation uses no request context.
	if err != nil {
		return coreerrs.WrapOperation(err, "build dial options")
	}

	if p := c.options.pool; p != nil {
		binding, err := p.Bind(c.address, func(_ context.Context, target string) (*grpc.ClientConn, error) {
			return grpc.NewClient(target, dialOpts...)
		})
		if err != nil {
			return coreerrs.WrapOperation(err, "bind connection policy")
		}
		c.backend = &pooledBackend{pool: p, binding: binding, target: c.address}
		c.options.logger.InfoContext(ctx, "using connection pool mode", "address", c.address)
	} else {
		conn, err := grpc.NewClient(c.address, dialOpts...)
		if err != nil {
			return coreerrs.Wrapf(err, "failed to connect to %s", c.address)
		}
		c.backend = &singleBackend{conn}
		c.options.logger.InfoContext(ctx, "created single connection", "address", c.address)
	}
	c.health = newClientHealth(c)
	if err := c.health.attach(ctx); err != nil {
		_ = c.backend.Close()
		return coreerrs.WrapOperation(err, "attach health")
	}

	return nil
}

// Close closes the underlying gRPC connection.
// In pool mode it releases the client health registration; connections are owned by the pool.
// Close is idempotent and safe to call on a nil connection.
func (c *Client) Close(_ context.Context) error {
	c.closeOnce.Do(func() {
		c.health.detach()
		if c.backend != nil {
			c.closeErr = c.backend.Close()
		}
	})
	return c.closeErr
}

// GetConnection returns a connection from the pool or the single connection.
// When using pool mode, the returned connection MUST be returned via ReturnConnection.
// When using single connection mode, calling ReturnConnection is a no-op.
func (c *Client) GetConnection(ctx context.Context) (*grpc.ClientConn, error) {
	if c.backend == nil {
		return nil, nil //nolint:nilnil // A zero Client has no connection.
	}
	return c.backend.GetConnection(ctx)
}

// ReturnConnection returns a connection to the pool.
// This is a no-op when using single connection mode.
func (c *Client) ReturnConnection(conn *grpc.ClientConn) {
	if c.backend != nil {
		c.backend.ReturnConnection(conn)
	}
}

// HealthCheck reports whether the gRPC connection is usable.
// A connection in the [connectivity.Ready] or [connectivity.Idle] state is
// considered healthy. All other states produce an error describing the state.
func (c *Client) HealthCheck(ctx context.Context) error {
	conn, err := c.GetConnection(ctx)
	if err != nil {
		return coreerrs.WrapOperation(err, "get connection")
	}
	defer c.ReturnConnection(conn)

	state := conn.GetState()
	c.options.logger.DebugContext(ctx, "connection health check", "state", state.String(), "address", c.address)

	switch state {
	case connectivity.Ready, connectivity.Idle:
		return nil
	default:
		return fmt.Errorf("unhealthy connection state: %s", state.String())
	}
}

// Address returns the server address.
func (c *Client) Address() string {
	return c.address
}

// Logger returns the configured logger.
func (c *Client) Logger() *slog.Logger {
	return c.options.logger
}

// MutationTimeout returns the configured timeout for mutation operations.
func (c *Client) MutationTimeout() time.Duration {
	return c.options.mutationTimeout
}

// QueryTimeout returns the configured timeout for query operations.
func (c *Client) QueryTimeout() time.Duration {
	return c.options.queryTimeout
}

// ApplyMutationTimeout applies the mutation timeout to a context without a deadline, and with [WithTimeoutCeiling]
// also to one whose deadline lies further away. It panics if ctx is nil.
func (c *Client) ApplyMutationTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.applyTimeout(ctx, c.options.mutationTimeout)
}

// ApplyQueryTimeout applies the query timeout to a context without a deadline, and with [WithTimeoutCeiling] also
// to one whose deadline lies further away. It panics if ctx is nil.
func (c *Client) ApplyQueryTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.applyTimeout(ctx, c.options.queryTimeout)
}

func (c *Client) applyTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	panics.MustNonNil(ctx, "context must not be nil")
	if c.options.timeoutCeiling {
		return corecontext.WithMaxTimeout(ctx, timeout)
	}
	return corecontext.ApplyTimeout(ctx, timeout)
}

// healthCheckServiceConfig is the client-side health checking entry of the
// default gRPC service configuration. [WithoutHealthCheck] leaves it out.
const healthCheckServiceConfig = `
  "healthCheckConfig": {
    "serviceName": ""
  }`

// Round robin enables grpc-go's health listener on each subchannel.
const roundRobinConfig = `"loadBalancingConfig": [ { "round_robin": {} } ]`

// retryConfigTemplate is the gRPC service configuration template with
// round-robin load balancing and a retry policy. The leading verb takes the
// health checking entry (with its trailing comma) or nothing.
const retryConfigTemplate = `{%s
  ` + roundRobinConfig + `,
  "methodConfig": [{
    "waitForReady": false,
    "name": [{}],
    "retryPolicy": {
      "maxAttempts": %d,
      "initialBackoff": "%s",
      "maxBackoff": "%s",
      "backoffMultiplier": %f,
      "retryableStatusCodes": [%s]
    }
  }]
}`

// buildServiceConfig builds the gRPC service configuration: the owner's
// config from [WithServiceConfig] completed with the health check and
// round-robin balancing, or else client-side round-robin balancing for the
// overall health watch or retries, plus the retry policy when retry is
// enabled.
func (c *Client) buildServiceConfig() (string, error) {
	if c.options.serviceConfig != "" {
		if c.options.enableRetry {
			return "", errors.New("WithRetry and WithServiceConfig both set the retry policy")
		}
		return c.ownerServiceConfig()
	}
	return c.retryServiceConfig(), nil
}

// ownerServiceConfig returns the owner's service config with the client's
// health check entry and round-robin balancing added where it names neither.
func (c *Client) ownerServiceConfig() (string, error) {
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal([]byte(c.options.serviceConfig), &cfg); err != nil {
		return "", coreerrs.WrapOperation(err, "decode service config")
	}
	if _, ok := cfg["healthCheckConfig"]; !ok && !c.options.withoutHealthCheck {
		cfg["healthCheckConfig"] = json.RawMessage(`{"serviceName": ""}`)
	}
	_, balanced := cfg["loadBalancingConfig"]
	if _, policy := cfg["loadBalancingPolicy"]; !balanced && !policy {
		cfg["loadBalancingConfig"] = json.RawMessage(`[{"round_robin": {}}]`)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", coreerrs.WrapOperation(err, "encode service config")
	}
	return string(data), nil
}

// retryServiceConfig builds the service configuration without an owner's
// config: client-side round-robin balancing for the overall health watch or
// retries, plus the retry policy when retry is enabled.
func (c *Client) retryServiceConfig() string {
	healthCheck := ""
	if !c.options.withoutHealthCheck {
		healthCheck = healthCheckServiceConfig
	}

	if !c.options.enableRetry || c.options.retryOptions == nil {
		if healthCheck == "" {
			return "{}"
		}
		return "{" + healthCheck + ",\n  " + roundRobinConfig + "\n}"
	}

	if healthCheck != "" {
		healthCheck += ","
	}
	cfg := c.options.retryOptions
	return fmt.Sprintf(retryConfigTemplate,
		healthCheck,
		cfg.maxAttempts,
		protoDuration(cfg.initialBackoff),
		protoDuration(cfg.maxBackoff),
		cfg.backoffMultiplier,
		joinStatusCodes(cfg.statusCodes),
	)
}

// protoDuration formats d as a protobuf JSON duration, the only notation
// grpc-go accepts in a service configuration: integer seconds, a nine-digit
// nanosecond fraction and the "s" suffix. Go's [time.Duration.String] forms
// such as "50ms" or "1m0s" are rejected, and floats would round.
func protoDuration(d time.Duration) string {
	return fmt.Sprintf("%d.%09ds", d/time.Second, d%time.Second)
}

// joinStatusCodes formats status codes as a JSON array string with quoted elements.
func joinStatusCodes(codes []string) string {
	if len(codes) == 0 {
		return `"UNAVAILABLE"`
	}
	quoted := slices.Collect(coreslices.Map(codes, func(code string) string {
		return `"` + code + `"`
	}))
	return strings.Join(quoted, ", ")
}

// dialOptions returns the gRPC dial options for the client connection.
func (c *Client) dialOptions() ([]grpc.DialOption, error) {
	serviceConfig, err := c.buildServiceConfig()
	if err != nil {
		return nil, err
	}

	grpcOptions := []grpc.DialOption{
		grpc.WithConnectParams(c.connectParams()),
		grpc.WithDefaultServiceConfig(serviceConfig),
		//nolint:mnd
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                KeepaliveTime,
			Timeout:             KeepaliveTimeout,
			PermitWithoutStream: false,
		}),
	}

	clientOptions, err := c.interceptorOptions()
	if err != nil {
		return nil, coreerrs.WrapOperation(err, "build interceptor chain")
	}
	grpcOptions = append(grpcOptions, clientOptions...)

	if c.options.insecure {
		grpcOptions = append(grpcOptions, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		grpcOptions = append(grpcOptions, grpc.WithTransportCredentials(credentials.NewTLS(c.options.tlsConfig)))
	}

	grpcOptions = coreslices.AppendIf(grpcOptions, c.options.appName != "", grpc.WithUserAgent(c.options.appName))

	// Apply proxy override. nil proxy means "no override" — grpc-go's
	// default HTTPS_PROXY env lookup applies. extraDialOptions still
	// runs after this so callers can layer their own
	// grpc.WithContextDialer to override us. Resolver errors surface at
	// first dial via the installed ContextDialer.
	grpcOptions = coreslices.AppendIfFunc(grpcOptions, c.options.proxy != nil, func() []grpc.DialOption {
		return []grpc.DialOption{grpc.WithContextDialer(proxyDialer(c.options.proxy, c.options.proxyTLSConfig))}
	})

	grpcOptions = append(grpcOptions, c.options.extraDialOptions...)

	// A connection uses the first builder registered for a scheme, so a dns
	// builder in extraDialOptions takes precedence over this one. The builder
	// serves this client only: grpc-go's global dns resolver stays in place.
	grpcOptions = coreslices.AppendIfFunc(grpcOptions, c.options.enableDNSResolver, func() []grpc.DialOption {
		return []grpc.DialOption{grpc.WithResolvers(c.dnsResolverBuilder())}
	})

	return grpcOptions, nil
}

// connectParams returns the connection backoff and the minimum connect
// timeout of every subchannel.
func (c *Client) connectParams() grpc.ConnectParams {
	return grpc.ConnectParams{
		Backoff:           c.options.connectBackoff.config(),
		MinConnectTimeout: MinConnectTimeout,
	}
}

// dnsResolverBuilder returns the builder of the go-atlas DNS resolver with
// the client's logger and meter and the WithDNSResolver options. Each
// connection built with it, every pooled one included, gets its own resolver.
func (c *Client) dnsResolverBuilder() resolver.Builder {
	opts := append([]dnsresolver.Option{dnsresolver.WithLogger(c.options.logger), dnsresolver.WithMeter(c.options.meter)},
		c.options.dnsResolverOptions...)
	return dnsresolver.NewBuilder(opts...)
}

func (c *Client) interceptorOptions() ([]grpc.DialOption, error) {
	// All observers run inside client-side status conversion so a custom
	// converter can return a domain error without changing the recorded RPC.
	list := []any{grpcstatus.New(nil, false, func(ctx context.Context, st *status.Status) (error, bool) {
		return c.convertError(ctx, st), true
	})}
	if c.options.idempotencyKeyField != "" {
		list = append(list, newIdempotencyKeyInterceptor(protoreflect.Name(c.options.idempotencyKeyField)))
	}
	if nilcheck.IsNotNil(c.options.tracer) {
		list = append(list, grpctracing.ClientInterceptor(c.options.tracer))
	}
	list = append(list, grpclogger.ClientInterceptor(grpclogger.Slog(c.options.logger), grpclogger.WithTimeFormat(timeformat.RFC3339)))
	if nilcheck.IsNotNil(c.options.meter) {
		list = append(list, grpcmetrics.ClientInterceptor(grpcmetrics.WithMeter(c.options.meter)))
	}
	for _, interceptor := range c.options.interceptors {
		if nilcheck.IsNotNil(interceptor) {
			list = append(list, interceptor)
		}
	}
	return grpcinterceptors.NewChain(list...).ClientOptions()
}

// convertError converts a gRPC status to an error using the configured error converter.
func (c *Client) convertError(ctx context.Context, st *status.Status) error {
	if c.options.errorConverter != nil {
		return c.options.errorConverter(ctx, st)
	}
	return ParseStatusError(st)
}

// defaultSecureTLSConfig returns a TLS configuration with secure defaults.
// Enforces TLS 1.2 as minimum version to prevent downgrade attacks.
func defaultSecureTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
}
