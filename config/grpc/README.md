# grpcconfig

```go
import grpcconfig "github.com/altessa-s/go-atlas/config/grpc"
```

Package `grpcconfig` defines the gRPC server schema and the schemas of its interceptors. Schemas are populated by
[`go-nomos/loader`](https://github.com/altessa-s/go-nomos/tree/develop/loader) and consumed by the component factories, which map them to generated
options; runtime packages never import them.

## Listen address

The server defaults to `127.0.0.1:7777`. Set `listenAddress: 0.0.0.0:7777` in deployments that need all IPv4 interfaces.

## Key types

| Type                               | Description                                                              |
|------------------------------------|--------------------------------------------------------------------------|
| `TLS`                          | Represents TLS configuration for gRPC servers.                           |
| `KeepAliveEnforcementPolicy`            | Represents keepalive enforcement policy for gRPC server.                 |
| `KeepAlive`                    | Represents keepalive parameters for gRPC server connections.             |
| `Config`                             | Represents the configuration for gRPC server settings.                   |
| `AuthInterceptor`              | Defines the configuration for authentication interceptor.                |
| `InterceptorFilter`          | Defines common method filtering settings used by interceptors.           |
| `BaseInterceptor`        | Provides common configuration structure for gRPC interceptors.           |
| `CacheCompressionPreset`  | Defines the compression levels available for cached responses.           |
| `DeadlineInterceptor`     | Defines the configuration for the interceptor that bounds every call in time. |
| `CacheInterceptor`        | Configures gRPC response caching, including public methods for shared caching. |
| `ErrStatusInterceptor`         | Defines the configuration for the error status interceptor.              |
| `FieldMaskInterceptor`         | Defines the configuration for the update/read field mask interceptor.    |
| `GeoACLInterceptor`            | Defines the configuration for the geographic access control interceptor. |
| `HealthInterceptor`            | Defines the configuration for health check interceptor.                  |
| `IdempotencyInterceptor`       | Defines the configuration for idempotency interceptor.                   |
| `IPACLInterceptor`             | Defines the configuration for the IP access control interceptor.         |
| `LimiterInterceptor`           | Defines the configuration for rate limiting interceptor.                 |
| `LoggerInterceptor`            | Defines the configuration for request/response logging interceptor.      |
| `MetricsSamplingStrategy` | Defines how sampling is applied to streaming messages.                   |
| `MetricsInterceptor`           | Defines the configuration for the metrics interceptor.                   |
| `RealIPInterceptor`            | Defines the configuration for real IP extraction from proxy headers.     |
| `RecoveryInterceptor`          | Defines the configuration for panic recovery interceptor.                |
| `RequestIDInterceptor`         | Defines the configuration for request ID generation.                     |
| `TracingInterceptor`           | Defines the configuration for the tracing interceptor.                   |
| `Interceptors`               | Defines the configuration for gRPC interceptors.                         |

## Authentication and proxy trust

Enabled auth exempts no methods by default, including health and reflection. Configure `auth.ignoreMethods` or `auth.ignorePatterns` explicitly for
public methods. Real IP extraction honors headers only from `realIP.trustedPeers` or `realIP.trustedProxies`; `realIP.trustPrivatePeers: true` restores
implicit trust of private, loopback and reserved peers. This opt-out defaults to `false`.

See the [config index](../README.md) for the other schema packages.

## Diagnostic opt-ins

Client details and raw errors are disabled by default. The logger and real-IP
sections accept `logClientDetails`. The logger, real-IP, recovery, error status,
and protobuf validator sections accept `logRawErrors`. The tracing section
accepts `recordClientDetails` and `recordRawErrors`. Real-IP extractor
diagnostics require both logging opt-ins because they can mix addresses with
raw parser errors. The optional `protovalidator` section controls diagnostics
for the factory's default protobuf validator.
