# handlers

Operational HTTP handlers shipped with the server. Each subpackage covers one concern; mount the ones you need on your router. The layout mirrors
`transport/grpc/handlers`.

## Subpackages

| Package | Mounts | Purpose |
|---|---|---|
| [`health`](./health) | `/healthz`, `/readyz`, `/healthz/details` | Liveness/readiness probes (static stubs and coordinator-backed) |
| [`ping`](./ping) | `/ping` | Tiny static `pong` connectivity check |
| [`pprof`](./pprof) | `/pprof/*` | Go runtime/pprof debug endpoints (privileged, opt-in) |
| [`metrics`](./metrics) | `/metrics` | Prometheus default-gatherer endpoint |

The HTTP server factory (`factory/transport/http/server`) mounts `/ping` and the static `/healthz` and `/readyz` stubs under the configured internal
prefix by default. `UseHealthReporter` makes readiness reflect the reporter's overall status. Add `WithHealthDetails()` to expose live per-service
status at `/healthz/details` under that prefix on the application listener. `WithoutBuiltinHandlers()` disables these built-in routes. The factory
mounts `metrics` when a handler is supplied and `pprof` when enabled. See
[docs/observability/health.md](../../../../docs/observability/health.md) for the broader picture.
