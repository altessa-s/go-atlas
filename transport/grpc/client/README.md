# client

```go
import "github.com/altessa-s/go-atlas/transport/grpc/client"
```

Package `client` provides a generic gRPC client with connection management, retry, health checking, and error handling. It is designed as a foundation
for building service-specific gRPC clients with consistent behavior for connection pooling, automatic retry with exponential backoff, structured
logging, and rich error parsing with field-level validation details.

## Key types

| Type / Interface  | Description                                                                              |
|-------------------|------------------------------------------------------------------------------------------|
| `Client`          | Core gRPC client: single connection or pool mode, retry, timeouts, health checking       |
| `Error`           | Structured gRPC error with code, request ID, reason, metadata, and field validations     |
| `FieldError`      | Single field violation from an `io.altessa.badrequest.v1.BadRequest` (go-atlas servers) or `google.rpc.BadRequest` detail; `Code` holds its code or reason |
| `RetryOption`     | Retry policy setters for `WithRetry`: max attempts, initial/max backoff, multiplier, status codes |
| `ConnectBackoffOption` | Connection backoff setters for `WithConnectBackoff`: base delay, multiplier, jitter, max delay |
| `ErrorConverter`  | Hook to override default `ParseStatusError` behavior in the error-status interceptor     |
| `StaticToken`     | Per-RPC credentials with a fixed bearer token, created via `NewStaticToken`              |
| `InsecureTokenCredentials` | Per-RPC credentials from an `oauth2.TokenSource` without requiring TLS          |
| `ParseError` / `AsClientError` | `ParseError` converts a gRPC status error into `*Error`; `AsClientError` extracts an existing `*Error` (nil otherwise); `IsClientError` reports whether there is one |

## Options

| Option                | Default   | Description                                                                  |
|-----------------------|-----------|------------------------------------------------------------------------------|
| `WithInsecure`        | false     | Disables TLS and uses plaintext (dev/test only)                              |
| `WithTLSConfig`       | TLS 1.2+  | Custom `*tls.Config` for the connection                                     |
| `WithLogger`          | discard   | Structured logger for call logging and connection events                     |
| `WithMeter`           | nil       | Records outgoing unary and streaming RPC metrics                            |
| `WithTracer`          | nil       | Creates client spans and propagates W3C trace context                        |
| `WithAppName`         | --        | Application name sent in the gRPC User-Agent header                          |
| `WithRetry`           | disabled  | Enables retry (5 attempts, 1s-10s exponential backoff); `RetryOption` values override it |
| `WithServiceConfig`   | --        | Applies the owner's service config (JSON): per-method retry policies, throttling and load balancing; adds the health check entry and `round_robin` where it names neither. Not combinable with `WithRetry` |
| `WithIdempotencyKeyField` | --    | Before the first attempt, sends a copy of a unary request whose named string field is empty with a new UUID in it, so every retry carries the same key |
| `WithCallPolicy`      | --        | The owner's call policy: `WithServiceConfig`, `WithIdempotencyKeyField("request_id")` and `WithDNSResolver()` |
| `WithoutHealthCheck`  | enabled   | Disables the client-side watch of overall server health |
| `WithDNSResolver`     | off       | Enables and tunes the [Atlas DNS resolver](./dnsresolver) for targets without a scheme and `dns` targets |
| `WithConnectBackoff`  | grpc-go   | Backoff between connection attempts (1s, ×1.6, jitter 0.2, 120s cap); `ConnectBackoffOption` values override it |
| `WithPool`  | nil       | Accepts a `ConnPool`, including `*pool.ConnectionPool`                          |
| `WithInterceptors`    | --        | Appends named unary/stream client interceptors to the dependency-ordered chain |
| `WithDialOptions`     | --        | Appends custom `grpc.DialOption` values (auth credentials, call options)     |
| `WithProxy`           | env       | Route via `http://host:port` with optional `*url.Userinfo`                    |
| `WithProxyURL`        | env       | Route via any proxy URL (`http`, `https`, `socks5`, `socks5h`)               |
| `WithProxyFunc`       | env       | Custom resolver matching `http.Transport.Proxy` signature (escape hatch)     |
| `WithoutProxy`        | env       | Disable proxy resolution including `HTTPS_PROXY` env lookup                  |
| `WithProxyTLSConfig`  | system    | Custom `*tls.Config` for the handshake to an `https://` proxy (self-signed CA, mTLS, …) |
| `WithRetry`           | off       | Enables retries; it sets no per-call deadline, so callers supply their own RPC deadlines  |
| `WithMutationTimeout` | 30s       | Default timeout for Create/Update/Delete operations                          |
| `WithQueryTimeout`    | 5s        | Default timeout for Get/List operations                                      |
| `WithTimeoutCeiling`  | off       | Caps later caller deadlines when using `ApplyQueryTimeout` or `ApplyMutationTimeout`. Pass the returned context to the RPC and defer the returned cancel function. |
| `WithErrorConverter`  | nil       | Custom error converter overriding the default `ParseStatusError`             |
| `WithHealthCoordinator`  | nil           | Opts the client into a `health.Reporter` (single-mode watcher / pool subscription) |
| `WithHealthServiceName`  | `grpc_client` | Service name registered with the coordinator                                          |
| `WithHealthStateMapper`  | default       | Override the `connectivity.State` → `health.ServingStatus` mapping                    |

## Observability

`WithMeter` enables the default [client RPC metrics](../interceptors/metrics) under the `grpc` subsystem.
`WithTracer` injects the client span's W3C trace context into outgoing metadata. The built-in chain runs metadata, error conversion, tracing, logging and metrics
in that order. On completion the observers see the wire status before conversion to a domain error. Call timing covers native retry attempts
and, for streams, ends when gRPC reports the final status. gRPC runs interceptors set with `grpc.WithUnaryInterceptor` or
`grpc.WithStreamInterceptor` before the chain.

## Client-side health checking

The client uses round-robin balancing and calls `grpc.health.v1.Health/Watch` with the empty service name to watch overall server health.
A subchannel reporting `NOT_SERVING` stops receiving calls until it reports `SERVING` again. With no serving subchannel, a fail-fast RPC
returns `Unavailable`. Pass `WithoutHealthCheck()` to disable the watch. `WithHealthCoordinator` reports the local connection state separately.

## Call policy of the server's owner

gRPC lets the owner of a server describe how clients call it: "Service owners can provide a service config with expected behavior of all
service clients" ([service config guide](https://grpc.io/docs/guides/service-config/)). The [serviceconfig](./serviceconfig) package builds
such a config from the service descriptors: `round_robin`, a retry policy of 3 attempts with a 0.1s to 1s backoff on `UNAVAILABLE` only, and
retry throttling of 10 tokens with a ratio of 0.1. It retries the AIP reads and the mutations whose request carries `request_id`, which the
server deduplicates (AIP-155). `DEADLINE_EXCEEDED` is never retried, because the server may have finished the call.

The owner publishes the JSON next to its client and applies it in its constructor; a client in another language loads the same file:

```go
//go:embed service_config.json
var serviceConfig string

func New(ctx context.Context, address string, opts ...client.Option) (*Client, error) {
	return client.New(ctx, address, append([]client.Option{client.WithCallPolicy(serviceConfig)}, opts...)...)
}
```

A unit test of the owner keeps the file in step with the contract: `serviceconfig.Check` fails on other numbers, on a whole-service name and
on a method that is neither a read nor protected, and `serviceconfig.Build` with `serviceconfig.Marshal` renders the expected file.

## Retry options

`WithRetry(opts ...RetryOption)` takes generated setters; unset settings keep their defaults.

| Option                       | Default                                               | Description                                  |
|------------------------------|-------------------------------------------------------|----------------------------------------------|
| `WithRetryMaxAttempts`       | 5 (`DefaultMaxRetryAttempts`)                         | Maximum attempts, including the initial call |
| `WithRetryInitialBackoff`    | 1s (`DefaultInitialBackoff`)                          | Initial backoff between retries              |
| `WithRetryMaxBackoff`        | 10s (`DefaultMaxBackoff`)                             | Maximum backoff                              |
| `WithRetryBackoffMultiplier` | 2.0 (`DefaultBackoffMultiplier`)                      | Exponential backoff multiplier               |
| `WithRetryStatusCodes`       | `DefaultRetryableStatusCodes`                         | gRPC status code names that trigger a retry  |

## Name resolution

The client follows grpc-go's resolver selection by default. This preserves DNS TXT service configs and any globally registered `dns` builder.
Use `WithDNSResolver()` to enable the [Atlas DNS resolver](./dnsresolver) with its defaults, or pass `dnsresolver` options to tune it.
Configuration enables it with `grpcClient.resolver.enabled: true`.

When enabled, the client installs the Atlas builder per connection with `grpc.WithResolvers`, including each pooled connection. A `dns` builder
passed with `WithDialOptions` takes precedence. The Atlas builder re-resolves a headless service periodically and retries failed or empty lookups
within 5s by default. It uses the client's default service config for round-robin balancing, health checking and retries. The Atlas builder
performs address lookups only. See [ADR 0002](../../../docs/adr/0002-grpc-client-dns-resolver.md).

| `dnsresolver` option (via `WithDNSResolver`) | Default | Description                                            |
|----------------------------------------------|---------|--------------------------------------------------------|
| `WithRefreshInterval`                        | 30s     | Re-resolution interval while lookups succeed           |
| `WithRefreshJitter`                          | 0.1     | Largest random shortening of a refresh interval (0-0.5) |
| `WithMinInterval`                            | 2s      | Shortest pause before a re-resolution gRPC requests    |
| `WithLookupTimeout`                          | 10s     | Timeout of one lookup                                  |
| `WithBackoffBaseDelay`                       | 1s      | Delay after the first failed lookup                    |
| `WithBackoffMultiplier`                      | 1.6     | Growth of the delay per further failure                |
| `WithBackoffJitter`                          | 0.2     | Randomized fraction of each delay                      |
| `WithBackoffMaxDelay`                        | 5s      | Cap of the delay between failed lookups                |

The client passes its logger and meter to the resolver, which logs state transitions and records the `grpc_dns_resolver_*`
[metrics](../../../docs/metrics.md#grpc_dns_resolver).

### Connection backoff

Connection attempts to each address are spaced by an exponential backoff; `WithConnectBackoff` tunes it:

| Option                            | Default | Description                                    |
|-----------------------------------|---------|------------------------------------------------|
| `WithConnectBackoffBaseDelay`     | 1s      | Delay after the first failed attempt           |
| `WithConnectBackoffMultiplier`    | 1.6     | Growth of the delay per further failure        |
| `WithConnectBackoffJitter`        | 0.2     | Randomized fraction of each delay              |
| `WithConnectBackoffMaxDelay`      | 120s    | Cap before jitter                             |

grpc-go applies jitter after the cap, so later waits can exceed `WithConnectBackoffMaxDelay`. With the Atlas resolver and round-robin balancing,
servers returning after a conclusive DNS outage get fresh subchannels even on the same addresses. For a ClusterIP service or an IP target,
connection backoff controls reconnection while the resolved address stays the same.

[`factory.ConnectionOptions`](../../../factory/transport/grpc/client) maps the [`grpcclientconfig`](../../../config/grpcclient) schema to these
options.

## Health

Pass `WithHealthCoordinator(coord)` to register the client with `observability/health`. The aggregate checker (default service name `grpc_client`)
reflects the [`grpc.ClientConn`](https://pkg.go.dev/google.golang.org/grpc#ClientConn) connectivity state through `pool.DefaultStateMapper`:

| `connectivity.State` | `ServingStatus` |
|----------------------|-----------------|
| `Ready` / `Idle` / `Connecting` | `Serving` |
| `TransientFailure`   | `Degraded`     |
| `Shutdown`           | `NotServing`   |

In **single-connection mode** the client owns a watcher goroutine that calls `grpc.ClientConn.WaitForStateChange` and pushes a status to the coordinator
on every transition.

In **pool mode** the client subscribes to the pool's state tracker via `pool.ConnectionPool.SubscribeTarget`. To monitor the pool itself across multiple
targets and clients, configure `pool.WithHealthCoordinator` on the pool — the two integrations are independent.

```go
coord := health.New()
defer coord.Close()

c, err := client.New(ctx, "service.example.com:443",
    client.WithHealthCoordinator(coord),
)
```

With `health.Coordinator`, closing a client releases its health registration.
If another client has registered the same service name, its checker and status remain active.
Use `WithScopedHealthReporter` for decorators that implement owner-scoped registration. `WithHealthCoordinator` calls the decorator's named methods.
A registration-only reporter receives a detachable checker that releases the client when closed. A coordinator receiving that checker also removes it.

## Subpackages

| Package                    | Description                                                          |
|----------------------------|----------------------------------------------------------------------|
| [pool](./pool)             | gRPC client connection pooling with automatic cleanup and monitoring |
| [dnsresolver](./dnsresolver) | DNS resolver with periodic re-resolution and bounded retry, installed per connection |
| [serviceconfig](./serviceconfig) | Builds and checks the owner's service config: retries of reads and protected mutations on `UNAVAILABLE` |

## Pool policy

`WithPool(p)` applies the same TLS, proxy, retry, name resolution, connection backoff, interceptor and custom dial options as single-connection
mode. Each client binds its own connection factory to the pool; connections are reused only within that binding. Bindings for the same address
share the pool's capacity limit. Client policy takes precedence over the pool's default factory. Return borrowed connections with
`ReturnConnection`; the pool's stop function owns their shutdown.
