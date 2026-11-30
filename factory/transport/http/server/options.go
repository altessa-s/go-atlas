// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"crypto/tls"
	"log/slog"
	"net/http"
	"time"

	"github.com/altessa-s/go-atlas-core/types/nilcheck"
	"github.com/altessa-s/go-atlas/observability/metrics"
	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/transport/http/server"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares"
	"github.com/altessa-s/go-atlas/transport/policy/geoacl"

	sharedlimiter "github.com/altessa-s/go-atlas/coord/limiters"
	corefactory "github.com/altessa-s/go-atlas/factory/core"
	idempotencydata "github.com/altessa-s/go-atlas/reliability/idempotency"
	healthh "github.com/altessa-s/go-atlas/transport/http/server/handlers/health"
	router "github.com/altessa-s/go-atlas/transport/http/server/router"
	tlsproviders "github.com/altessa-s/go-tlsutils/providers"
)

// --- Dependency methods ---

// UseLogger sets the logger for the builder and all created components.
func (b *ServerBuilder) UseLogger(v *slog.Logger) *ServerBuilder {
	if v != nil {
		b.Base = corefactory.NewBase(v)
	}
	return b
}

// UseTlsProviders sets the TLS providers used for server TLS configuration.
func (b *ServerBuilder) UseTlsProviders(v *tlsproviders.Providers) *ServerBuilder {
	b.tlsProviders = v
	return b
}

// UseTracer sets the tracer used by the tracing middleware.
func (b *ServerBuilder) UseTracer(v tracing.Tracer) *ServerBuilder {
	b.tracer = v
	return b
}

// UseMeter sets the metrics meter used by the metrics middleware.
// When unset, the metrics middleware falls back to [metrics.Noop] and emits
// no samples — even if metrics is enabled in config. Wire a collector
// (typically `metrics.New(metrics.WithAdapter(...))`) at service init time
// to produce real metrics.
func (b *ServerBuilder) UseMeter(v metrics.Meter) *ServerBuilder {
	b.collector = v
	return b
}

// Meter returns the metrics meter configured via [ServerBuilder.UseMeter],
// or [metrics.Noop] when none was set.
func (b *ServerBuilder) Meter() metrics.Meter {
	if b.collector == nil {
		return metrics.Noop()
	}
	return b.collector
}

// UseLimiter sets the rate limiter used by the limiter middleware.
func (b *ServerBuilder) UseLimiter(v sharedlimiter.Limiter) *ServerBuilder {
	b.limiter = v
	return b
}

// UseIdempotency sets the idempotency keeper used by the idempotency middleware.
func (b *ServerBuilder) UseIdempotency(v idempotencydata.Idempotency) *ServerBuilder {
	b.idempotency = v
	return b
}

// UseGeoResolver sets the geo resolver used by the geoacl middleware.
func (b *ServerBuilder) UseGeoResolver(v geoacl.GeoResolver) *ServerBuilder {
	b.geoResolver = v
	return b
}

// --- Router methods ---

// WithRouter sets a custom router. If not called, a router/std router is created.
func (b *ServerBuilder) WithRouter(r router.Router) *ServerBuilder {
	b.router = r
	b.routerSet = true
	return b
}

// WithRouterPrefix sets a path prefix for the default router/std router.
// Ignored when a custom router is set via [ServerBuilder.WithRouter].
func (b *ServerBuilder) WithRouterPrefix(prefix string) *ServerBuilder {
	// Prefix is applied in buildRouter; store in config.
	if b.cfg != nil {
		b.cfg.RouterPrefix = prefix
	}
	return b
}

// --- Timeout methods ---

// WithReadTimeout overrides the read timeout from config.
func (b *ServerBuilder) WithReadTimeout(d time.Duration) *ServerBuilder {
	b.readTimeout = &d
	return b
}

// WithReadHeaderTimeout overrides the per-request header-read timeout
// from config. This is the Slowloris defense knob — it bounds the
// header-read phase independently of [ServerBuilder.WithReadTimeout],
// so streaming-friendly read budgets can coexist with a tight header
// budget. A zero override selects the HTTP config default (10 seconds).
func (b *ServerBuilder) WithReadHeaderTimeout(d time.Duration) *ServerBuilder {
	b.readHeaderTimeout = &d
	return b
}

// WithWriteTimeout overrides the write timeout from config. Zero disables it.
func (b *ServerBuilder) WithWriteTimeout(d time.Duration) *ServerBuilder {
	b.writeTimeout = &d
	return b
}

// WithIdleTimeout overrides the idle timeout from config.
// A zero override selects the HTTP config default (600 seconds).
func (b *ServerBuilder) WithIdleTimeout(d time.Duration) *ServerBuilder {
	b.idleTimeout = &d
	return b
}

// --- TLS methods ---

// WithTLSConfig sets an explicit TLS configuration, bypassing config-based TLS setup.
func (b *ServerBuilder) WithTLSConfig(tlsConfig *tls.Config) *ServerBuilder {
	b.tlsConfig = tlsConfig
	b.tlsSet = true
	return b
}

// WithoutTLS disables TLS even if TLS is configured in the config.
func (b *ServerBuilder) WithoutTLS() *ServerBuilder {
	b.tlsConfig = nil
	b.tlsSet = true
	return b
}

// --- Middleware disable methods ---

// WithoutBodyLimitMiddleware disables body limit middleware (useful after WithMiddlewares).
func (b *ServerBuilder) WithoutBodyLimitMiddleware() *ServerBuilder {
	return b.disableMiddleware("bodylimit")
}

// WithoutCorsMiddleware disables CORS middleware.
func (b *ServerBuilder) WithoutCorsMiddleware() *ServerBuilder {
	return b.disableMiddleware("cors")
}

// WithoutIdempotencyMiddleware disables idempotency middleware.
func (b *ServerBuilder) WithoutIdempotencyMiddleware() *ServerBuilder {
	return b.disableMiddleware("idempotency")
}

// WithoutIpAclMiddleware disables IP access control middleware.
func (b *ServerBuilder) WithoutIpAclMiddleware() *ServerBuilder {
	return b.disableMiddleware("ipacl")
}

// WithoutGeoAclMiddleware disables geographic access control middleware.
func (b *ServerBuilder) WithoutGeoAclMiddleware() *ServerBuilder {
	return b.disableMiddleware("geoacl")
}

// WithoutLimiterMiddleware disables rate limiter middleware.
func (b *ServerBuilder) WithoutLimiterMiddleware() *ServerBuilder {
	return b.disableMiddleware("limiter")
}

// WithoutLoggerMiddleware disables logger middleware.
func (b *ServerBuilder) WithoutLoggerMiddleware() *ServerBuilder {
	return b.disableMiddleware("logger")
}

// WithoutPrometheusMiddleware disables the Prometheus metrics middleware.
func (b *ServerBuilder) WithoutPrometheusMiddleware() *ServerBuilder {
	return b.disableMiddleware("metrics")
}

// WithoutTracingMiddleware disables tracing middleware.
func (b *ServerBuilder) WithoutTracingMiddleware() *ServerBuilder {
	return b.disableMiddleware("tracing")
}

// WithoutRealIPMiddleware disables real IP middleware.
func (b *ServerBuilder) WithoutRealIPMiddleware() *ServerBuilder {
	return b.disableMiddleware("realip")
}

// WithoutRecoveryMiddleware disables recovery middleware.
func (b *ServerBuilder) WithoutRecoveryMiddleware() *ServerBuilder {
	return b.disableMiddleware("recovery")
}

// WithoutRequestIDMiddleware disables request ID middleware.
func (b *ServerBuilder) WithoutRequestIDMiddleware() *ServerBuilder {
	return b.disableMiddleware("requestid")
}

// WithoutSecurityHeadersMiddleware disables security headers middleware.
func (b *ServerBuilder) WithoutSecurityHeadersMiddleware() *ServerBuilder {
	return b.disableMiddleware("securityheaders")
}

func (b *ServerBuilder) disableMiddleware(name string) *ServerBuilder {
	if b.disabledMW == nil {
		b.disabledMW = make(map[string]struct{})
	}
	b.disabledMW[name] = struct{}{}
	return b
}

// --- Custom middleware methods ---

// WithMiddleware adds pre-built middleware instances. These are merged with
// config-based middleware, sorted by dependencies, and deduplicated.
func (b *ServerBuilder) WithMiddleware(mw ...middlewares.Middleware) *ServerBuilder {
	b.additionalMW = append(b.additionalMW, mw...)
	return b
}

// WithRawMiddleware adds raw middleware functions that bypass sorting
// and deduplication. They are registered after all sorted middleware.
func (b *ServerBuilder) WithRawMiddleware(mw ...router.Middleware) *ServerBuilder {
	b.rawMW = append(b.rawMW, mw...)
	return b
}

// --- Handler methods ---

// WithHandler adds custom handlers to the server.
func (b *ServerBuilder) WithHandler(h ...server.Handler) *ServerBuilder {
	b.handlers = append(b.handlers, h...)
	return b
}

// WithoutBuiltinHandlers disables all built-in handlers (ping, healthz, readyz, healthz/details, pprof, metrics).
func (b *ServerBuilder) WithoutBuiltinHandlers() *ServerBuilder {
	b.builtinEnabled = false
	b.pprofEnabled = new(false)
	b.metricsEnabled = false
	return b
}

// WithPprof explicitly enables pprof handlers, overriding config.
func (b *ServerBuilder) WithPprof() *ServerBuilder {
	b.pprofEnabled = new(true)
	return b
}

// WithoutPprof disables pprof handlers, overriding config.
func (b *ServerBuilder) WithoutPprof() *ServerBuilder {
	b.pprofEnabled = new(false)
	return b
}

// WithoutMetrics disables the built-in metrics endpoint.
func (b *ServerBuilder) WithoutMetrics() *ServerBuilder {
	b.metricsEnabled = false
	return b
}

// UseMetricsHandler sets the handler the built-in metrics endpoint
// (<internal prefix>/metrics) serves, for example
// promadapter.DefaultHandler() or the Handler of the Prometheus adapter the
// metrics collector uses. Without one the endpoint is not mounted: the server
// factory depends on no metrics library.
func (b *ServerBuilder) UseMetricsHandler(h http.Handler) *ServerBuilder {
	b.metricsHandler = h
	return b
}

// UseHealthReporter backs the built-in readiness endpoint (<internal prefix>/readyz) with the reporter, typically
// the health coordinator. Readiness returns 503 when the reporter stops serving, for example during graceful shutdown.
// A nil reporter restores static readiness, which always returns 200.
func (b *ServerBuilder) UseHealthReporter(r healthh.HealthReporter) *ServerBuilder {
	if nilcheck.IsNil(r) {
		r = nil
	}
	b.healthReporter = r
	return b
}

// WithHealthDetails enables <internal prefix>/healthz/details on the application listener
// when built-in handlers and a health reporter are configured. The endpoint runs live
// health checks and exposes registered service names and statuses. The probe ignore
// pattern deliberately excludes this route so normal logging, metrics, and auth apply.
func (b *ServerBuilder) WithHealthDetails() *ServerBuilder {
	b.healthDetailsEnabled = true
	return b
}

// WithInternalPrefix overrides the path prefix for built-in handlers
// (ping, healthz, readyz, healthz/details, pprof, metrics). Default is "/internal".
func (b *ServerBuilder) WithInternalPrefix(prefix string) *ServerBuilder {
	b.internalPrefix = prefix
	return b
}

// --- Address method ---

// WithListenAddress overrides the listen address from config.
func (b *ServerBuilder) WithListenAddress(addr string) *ServerBuilder {
	b.listenAddress = &addr
	return b
}
