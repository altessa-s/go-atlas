# httpconfig

```go
import httpconfig "github.com/altessa-s/go-atlas/config/http"
```

Package `httpconfig` defines the HTTP server schema, its middlewares, pprof, TLS and outbound SSRF protection. Schemas are populated by
[`go-nomos/loader`](https://github.com/altessa-s/go-nomos/tree/develop/loader) and consumed by the component factories, which map them to generated
options; runtime packages never import them.

## Listen address

The server defaults to `127.0.0.1:9080`. Set `listenAddress: 0.0.0.0:9080` in deployments that need all IPv4 interfaces.

## Key types

| Type                        | Description                                                                                                       |
|-----------------------------|-------------------------------------------------------------------------------------------------------------------|
| `Config`                    | Represents the configuration for HTTP server settings.                                                            |
| `ClientSSRF`                | Is the YAML-driven SSRF (Server-Side Request Forgery) egress policy for go-atlas-net/http/client.                 |
| `egressrule.Rule`                | An `allow`/`deny` rule of `ClientSSRF` (`name`, `host`, `cidr`, `port`) from `go-atlas-net/egressrule`. |
| `ACLMiddleware`             | Is a generic base for HTTP ACL middleware configurations.                                                         |
| `MiddlewareFilter`          | Defines common path filtering settings used by HTTP middlewares.                                                  |
| `BaseMiddleware`            | Provides common configuration structure for HTTP middlewares.                                                     |
| `BodyLimitMiddleware`       | Defines the configuration for HTTP body size limiting middleware.                                                 |
| `CORSMiddleware`            | Configures CORS with literal origins or validated origin patterns.                                               |
| `GeoACLMiddleware`          | Defines the configuration for the HTTP geographic access control middleware.                                      |
| `IdempotencyKeyLogMode`     | Controls how the client-supplied idempotency key is rendered in the middleware's debug-level log records.         |
| `IdempotencyMiddleware`     | Defines the configuration for HTTP idempotency middleware.                                                        |
| `IPACLMiddleware`           | Defines the configuration for the HTTP IP access control middleware.                                              |
| `LimiterMiddleware`         | Defines the configuration for HTTP rate limiting middleware.                                                      |
| `LoggerMiddleware`          | Defines the configuration for HTTP request logging middleware.                                                    |
| `MetricsMiddleware`         | Defines the configuration for HTTP metrics collection middleware.                                                 |
| `RealIPMiddleware`          | Defines the configuration for HTTP real IP extraction middleware.                                                 |
| `RecoveryMiddleware`        | Defines the configuration for HTTP panic recovery middleware.                                                     |
| `RequestIDMiddleware`       | Defines the configuration for HTTP request ID middleware.                                                         |
| `SecurityHeadersMiddleware` | Defines the configuration for HTTP security headers middleware.                                                   |
| `TracingMiddleware`         | Defines the configuration for HTTP tracing middleware.                                                            |
| `Middlewares`               | Defines the configuration for HTTP middlewares.                                                                   |
| `Pprof`                     | Configures pprof profiling endpoints on the HTTP server.                                                          |
| `TLS`                       | Configures Tls settings specifically for Http servers.                                                            |
| `STS`                       | Configures Http Strict Transport Security (HSTS) headers.                                                         |

## Egress rules

`ClientSSRF.allow` and `ClientSSRF.deny` turn the built-in private-address check into an allow/deny egress policy: deny wins, an allow rule exempts
a private resolved address (each needs a `cidr`), and a deny rule needs at least one matcher. `allowedCIDRs` are allow rules of that policy, after the
`allow` list. `Validate` checks the rules with the grammar the engine compiles them with (`go-atlas-net/egressrule`), naming the rule (`deny[1].host`);
`factory/ext/net/httpclient.SSRFOptions` installs the policy.

## Real IP trust

`middlewares.realIP.trustedProxies` explicitly identifies peers allowed to supply forwarding headers. Private addresses alone do not grant trust.
`trustPrivatePeers: true` restores the previous implicit trust of private, loopback and reserved peers; the default is `false`.

See the [config index](../README.md) for the other schema packages.

## Response write timeout

Omit `writeTimeout` to use the HTTP server factory's 300-second default. Set `writeTimeout: "0s"` to disable the write timeout for long-lived responses
such as SSE, or supply a positive Go duration to set a limit. In Go, `Config.WriteTimeout` is a `*time.Duration`. Use `nil` for the factory default or
`new(time.Duration(0))` to disable the timeout.

## Request body limit

`maxBodySize` controls the factory's `Writer.Read` cap: positive values select a byte limit, negative values disable it, and zero uses 4 MiB or the
positive size of an installed bodyLimit middleware. Middleware limits still apply independently; reading `r.Body` directly bypasses the writer cap. See
[writer](../../transport/http/server/writer).

The HTTP server factory uses 10 seconds for a zero `readHeaderTimeout` and 600 seconds for a zero `idleTimeout`.
Log and span client details and raw diagnostics are opt-in through `logClientDetails`, `logRawErrors`, `recordClientDetails`,
and `recordRawErrors` on the applicable middleware.
