// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"context"
	"log/slog"

	"github.com/altessa-s/go-atlas-core/collections/slices"
	"github.com/altessa-s/go-atlas-core/types/nilcheck"
	"github.com/altessa-s/go-atlas-net/clientip"
	"github.com/altessa-s/go-atlas/factory/transport/internal/factoryconv"
	"github.com/altessa-s/go-atlas/internal/transport/updatevalidation"
	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/cache"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/deadline"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/errstatus"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/fieldbehavior"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/fieldmask"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/health"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/idempotency"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/limiter"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/logger"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/protovalidator"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/realip"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/recovery"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/requestid"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/updatemask"

	"google.golang.org/grpc"

	netipx "github.com/altessa-s/go-atlas-net/netipx"
	grpcconfig "github.com/altessa-s/go-atlas/config/grpc"
	geoaclinter "github.com/altessa-s/go-atlas/transport/grpc/interceptors/geoacl"
	ipaclinter "github.com/altessa-s/go-atlas/transport/grpc/interceptors/ipacl"
	metricsint "github.com/altessa-s/go-atlas/transport/grpc/interceptors/metrics"
	bufhelpers "github.com/altessa-s/go-atlas/transport/grpc/interceptors/protovalidator/buf"
	tracinginter "github.com/altessa-s/go-atlas/transport/grpc/interceptors/tracing"
	sharedreqid "github.com/altessa-s/go-atlas/transport/requestid"
	stdslices "slices"
)

// interceptorsCfg returns the interceptors config or nil if not configured.
func (b *ServerBuilder) interceptorsCfg() *grpcconfig.Interceptors {
	if b.cfg == nil {
		return nil
	}
	return b.cfg.Interceptors
}

// WithInterceptors creates all enabled interceptors from the builder's config
// (b.cfg.Interceptors) and adds them. If not called, no config-based interceptors
// will be applied. Dependencies must be set via Use*() methods before calling this.
//
// The optional exclude parameter accepts interceptor references to skip.
// Each interceptor package exports an ID variable that can be used here.
//
// Example:
//
//	// Register all interceptors except auth and cache:
//	builder.WithInterceptors(auth.ID, cache.ID)
func (b *ServerBuilder) WithInterceptors(exclude ...interceptors.Interceptor) *ServerBuilder {
	if b.interceptorsCfg() == nil {
		return b
	}

	skip := make(map[string]struct{}, len(exclude))
	for _, e := range exclude {
		skip[e.Name()] = struct{}{}
	}

	type entry struct {
		name string
		fn   func() *ServerBuilder
	}

	interceptors := []entry{
		{realip.Name(), b.WithRealIPInterceptor},
		{requestid.Name(), b.WithRequestIDInterceptor},
		{tracinginter.Name(), b.WithTracingInterceptor},
		{logger.Name(), b.WithLoggerInterceptor},
		{metricsint.Name(), b.WithMetricsInterceptor},
		{errstatus.Name(), b.WithErrStatusInterceptor},
		{recovery.Name(), b.WithRecoveryInterceptor},
		{deadline.Name(), b.WithDeadlineInterceptor},
		{ipaclinter.Name(), b.WithIpAclInterceptor},
		{geoaclinter.Name(), b.WithGeoAclInterceptor},
		{limiter.Name(), b.WithLimiterInterceptor},
		{idempotency.Name(), b.WithIdempotencyInterceptor},
		{auth.Name(), b.WithAuthInterceptor},
		{cache.Name(), b.WithCacheInterceptor},
		{fieldbehavior.Name(), b.WithFieldBehaviorInterceptor},
		{fieldmask.Name(), b.WithFieldMaskInterceptor},
		{protovalidator.Name(), b.WithBufValidatorInterceptor},
		{health.Name(), b.WithHealthInterceptor},
	}

	for _, i := range interceptors {
		if _, excluded := skip[i.name]; !excluded {
			i.fn()
		}
	}

	return b
}

// WithLoggerInterceptor creates a logging interceptor from the builder's configuration.
func (b *ServerBuilder) WithLoggerInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Logger == nil || !cfg.Logger.IsEnabled() {
		return b
	}

	c := cfg.Logger
	configOpts := []logger.Option{
		logger.WithTimeFormat(c.TimeFormat),
		logger.WithLogClientDetails(c.LogClientDetails),
		logger.WithLogRawErrors(c.LogRawErrors),
	}

	configOpts = slices.AppendIf(configOpts, c.LogRequest, logger.WithLogRequest())
	configOpts = slices.AppendIf(configOpts, c.LogResponse, logger.WithLogResponse())
	configOpts = slices.AppendIf(configOpts, c.DebugRedact, logger.WithDebugRedact())
	configOpts = append(configOpts, logger.WithIgnoreMethods(c.IgnoreMethods...))
	configOpts = append(configOpts, logger.WithLogGrpcResponseCodes(c.LogGrpcResponseCodes...))
	configOpts = append(configOpts, logger.WithIgnoreGrpcResponseCodes(c.IgnoreGrpcResponseCodes...))
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		logger.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	configOpts = slices.AppendIf(configOpts, c.EnableContextLogger, logger.WithContextLogger(b.Logger()))
	configOpts = append(configOpts, b.loggerOptions...)

	b.interceptors = append(b.interceptors, logger.ServerInterceptor(logger.Slog(b.Logger()), configOpts...))
	return b
}

// WithMetricsInterceptor creates a metrics interceptor from the builder's configuration.
func (b *ServerBuilder) WithMetricsInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Metrics == nil || !cfg.Metrics.IsEnabled() {
		return b
	}

	c := cfg.Metrics
	configOpts := []metricsint.Option{
		metricsint.WithLogger(b.Logger()),
		metricsint.WithMeter(b.Meter()),
		metricsint.WithMetricsSubsystem(c.Subsystem),
		metricsint.WithStreamSamplingRate(c.StreamSamplingRate),
		metricsint.WithStreamSamplingStrategy(metricsint.StreamSamplingStrategy(c.StreamSamplingStrategy)),
		metricsint.WithMaxMethods(c.MaxMethods),
	}

	configOpts = slices.AppendIf(configOpts, c.EnableSizeMetrics, metricsint.WithEnableSizeMetrics())
	configOpts = slices.AppendIf(configOpts, c.EnableStreamMetrics, metricsint.WithEnableStreamMetrics())
	configOpts = slices.AppendIf(configOpts, len(c.DurationBuckets) > 0, metricsint.WithDurationBuckets(c.DurationBuckets))
	configOpts = slices.AppendIf(configOpts, len(c.SizeBuckets) > 0, metricsint.WithSizeBuckets(c.SizeBuckets))
	configOpts = append(configOpts, metricsint.WithIgnoreMethods(c.IgnoreMethods...))
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		metricsint.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	b.interceptors = append(b.interceptors, metricsint.ServerInterceptor(configOpts...))
	return b
}

// WithTracingInterceptor creates a tracing interceptor from the builder's configuration.
func (b *ServerBuilder) WithTracingInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Tracing == nil || !cfg.Tracing.IsEnabled() {
		return b
	}

	tracer := b.tracer
	if tracer == nil {
		tracer = tracing.Noop()
	}

	c := cfg.Tracing
	configOpts := []tracinginter.Option{
		tracinginter.WithLogger(b.Logger()),
		tracinginter.WithRecordClientDetails(c.RecordClientDetails),
		tracinginter.WithRecordRawErrors(c.RecordRawErrors),
		tracinginter.WithIgnoreMethods(c.IgnoreMethods...),
	}

	if len(c.IgnorePatterns) > 0 {
		patterns := factoryconv.CompilePatterns(c.IgnorePatterns)
		configOpts = slices.AppendIf(configOpts, len(patterns) > 0, tracinginter.WithIgnorePatterns(patterns...))
	}

	b.interceptors = append(b.interceptors, tracinginter.ServerInterceptor(tracer, configOpts...))
	return b
}

// WithRealIPInterceptor creates a real IP extraction interceptor from the builder's configuration.
func (b *ServerBuilder) WithRealIPInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.RealIp == nil || !cfg.RealIp.IsEnabled() {
		return b
	}

	c := cfg.RealIp
	diagnosticLogger := slog.New(slog.DiscardHandler)
	// The extractor can emit client addresses and raw parser errors together.
	if c.LogClientDetails && c.LogRawErrors {
		diagnosticLogger = b.Logger()
	}
	extractorOpts := []clientip.Option{
		clientip.WithLogger(diagnosticLogger),
		clientip.WithTrustedProxiesCount(c.TrustedProxiesCount),
	}
	extractorOpts = slices.AppendIf(extractorOpts, c.TrustPrivatePeers, clientip.WithTrustPrivatePeers())

	if len(c.TrustedProxies) > 0 {
		proxies, err := netipx.ParsePrefixes(c.TrustedProxies)
		if err != nil {
			b.errs = append(b.errs, b.WrapError(err, "failed to parse trusted proxies"))
			return b
		}
		extractorOpts = append(extractorOpts, clientip.WithTrustedProxies(proxies...))
	}

	if len(c.TrustedPeers) > 0 {
		peers, err := netipx.ParsePrefixes(c.TrustedPeers)
		if err != nil {
			b.errs = append(b.errs, b.WrapError(err, "failed to parse trusted peers"))
			return b
		}
		extractorOpts = append(extractorOpts, clientip.WithTrustedPeers(peers...))
	}

	extractorOpts = append(extractorOpts, clientip.WithHeaders(c.Headers...))
	extractorOpts = append(extractorOpts, clientip.WithCacheSize(c.CacheSize))

	extractor, err := clientip.NewExtractor(extractorOpts...)
	if err != nil {
		b.errs = append(b.errs, b.WrapError(err, "failed to create real IP extractor"))
		return b
	}

	configOpts := []realip.Option{
		realip.WithLogClientDetails(c.LogClientDetails),
		realip.WithLogRawErrors(c.LogRawErrors),
	}
	configOpts = slices.AppendIf(configOpts, c.LogClientDetails, realip.WithLogger(b.Logger()))
	b.interceptors = append(b.interceptors, realip.ServerInterceptor(extractor, configOpts...))
	return b
}

// WithRecoveryInterceptor creates a panic recovery interceptor from the builder's configuration.
func (b *ServerBuilder) WithRecoveryInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Recovery == nil || !cfg.Recovery.IsEnabled() {
		return b
	}

	c := cfg.Recovery
	configOpts := []recovery.Option{
		recovery.WithLogger(b.Logger()),
		recovery.WithLogRawErrors(c.LogRawErrors),
	}

	configOpts = append(configOpts, recovery.WithIgnoreMethods(c.IgnoreMethods...))
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		recovery.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	b.interceptors = append(b.interceptors, recovery.ServerInterceptor(configOpts...))
	return b
}

// WithDeadlineInterceptor creates the interceptor that bounds every call in time from the builder's configuration.
func (b *ServerBuilder) WithDeadlineInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Deadline == nil || !cfg.Deadline.IsEnabled() {
		return b
	}

	c := cfg.Deadline
	configOpts := []deadline.Option{
		deadline.WithLogger(b.Logger()),
		deadline.WithLimit(c.Limit),
		deadline.WithIgnoreMethods(c.IgnoreMethods...),
	}
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		deadline.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	b.interceptors = append(b.interceptors, deadline.ServerInterceptor(configOpts...))
	return b
}

// WithRequestIDInterceptor creates a request ID interceptor from the builder's configuration.
func (b *ServerBuilder) WithRequestIDInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.RequestId == nil || !cfg.RequestId.IsEnabled() {
		return b
	}

	gen := sharedreqid.NewGenerator(
		sharedreqid.WithHeaderName(cfg.RequestId.HeaderName),
		sharedreqid.WithGenerateIfMissing(cfg.RequestId.GenerateIfMissing),
	)

	b.interceptors = append(b.interceptors, requestid.ServerInterceptors(gen)...)
	return b
}

// WithIpAclInterceptor creates an IP access control interceptor from the builder's configuration.
func (b *ServerBuilder) WithIpAclInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.IpAcl == nil || !cfg.IpAcl.IsEnabled() {
		return b
	}

	c := cfg.IpAcl
	registry, err := factoryconv.BuildIpAclRegistry(c.DefaultPolicy, c.Rules, c.DefaultRule)
	if err != nil {
		b.errs = append(b.errs, b.WrapError(err, "failed to build IP ACL registry"))
		return b
	}

	configOpts := []ipaclinter.Option{
		ipaclinter.WithLogger(b.Logger()),
		ipaclinter.WithFallbackBehavior(factoryconv.ConvertFallbackBehavior(c.FallbackBehavior)),
	}

	configOpts = append(configOpts, ipaclinter.WithIgnoreMethods(c.IgnoreMethods...))
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		ipaclinter.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	b.interceptors = append(b.interceptors, ipaclinter.ServerInterceptor(registry, configOpts...))
	return b
}

// WithGeoAclInterceptor creates a geographic access control interceptor from the builder's configuration.
func (b *ServerBuilder) WithGeoAclInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.GeoAcl == nil || !cfg.GeoAcl.IsEnabled() {
		return b
	}

	if err := b.RequireDependency(b.geoResolver, "geo resolver"); err != nil {
		b.errs = append(b.errs, err)
		return b
	}

	c := cfg.GeoAcl
	registry, err := factoryconv.BuildGeoAclRegistry(c.DefaultPolicy, c.Rules, c.DefaultRule)
	if err != nil {
		b.errs = append(b.errs, b.WrapError(err, "failed to build GeoACL registry"))
		return b
	}

	configOpts := []geoaclinter.Option{
		geoaclinter.WithLogger(b.Logger()),
		geoaclinter.WithFallbackBehavior(factoryconv.ConvertFallbackBehavior(c.FallbackBehavior)),
	}

	configOpts = append(configOpts, geoaclinter.WithIgnoreMethods(c.IgnoreMethods...))
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		geoaclinter.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))
	configOpts = slices.AppendIf(configOpts, c.AllowPrivateAddresses, geoaclinter.WithAllowPrivateAddresses())

	b.interceptors = append(b.interceptors, geoaclinter.ServerInterceptor(b.geoResolver, registry, configOpts...))
	return b
}

// WithLimiterInterceptor creates a rate limiter interceptor from the builder's configuration.
func (b *ServerBuilder) WithLimiterInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Limiter == nil || !cfg.Limiter.IsEnabled() {
		return b
	}

	if err := b.RequireDependency(b.limiter, "limiter"); err != nil {
		b.errs = append(b.errs, err)
		return b
	}

	c := cfg.Limiter
	configOpts := []limiter.Option{
		limiter.WithLogger(b.Logger()),
		limiter.WithFallbackBehavior(factoryconv.ConvertFallbackBehavior(c.FallbackBehavior)),
	}

	configOpts = append(configOpts, limiter.WithIgnoreMethods(c.IgnoreMethods...))
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		limiter.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	b.interceptors = append(b.interceptors, limiter.ServerInterceptor(b.limiter, configOpts...))
	return b
}

// idempotencyClassifier builds the method classifier of the idempotency
// config: methods listed in mandatoryMethods or matching mandatoryPatterns
// require a key; with the "verbs" classifier the other methods follow the
// verb rule of idempotency.VerbMethodClassifier (Create, BatchCreate and
// custom verbs checked, read and idempotent verbs skipped). It returns nil when the config sets none of
// them, so every method not ignored gets enforceMandatory.
func idempotencyClassifier(c *grpcconfig.IdempotencyInterceptor) idempotency.MethodClassifier {
	mandatory := factoryconv.StringMatcher(c.MandatoryMethods, c.MandatoryPatterns)
	var base idempotency.MethodClassifier
	if c.MethodClassifier == grpcconfig.IdempotencyMethodClassifierVerbs {
		base = idempotency.VerbMethodClassifier(idempotency.PolicyDefault)
	}
	if mandatory == nil && base == nil {
		return nil
	}
	return func(method string) idempotency.Policy {
		if mandatory != nil && mandatory(method) {
			return idempotency.PolicyMandatory
		}
		if base != nil {
			return base(method)
		}
		return idempotency.PolicyDefault
	}
}

// WithIdempotencyInterceptor creates an idempotency interceptor from the builder's configuration.
func (b *ServerBuilder) WithIdempotencyInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Idempotency == nil || !cfg.Idempotency.IsEnabled() {
		return b
	}

	if err := b.RequireDependency(b.idempotency, "idempotency keeper"); err != nil {
		b.errs = append(b.errs, err)
		return b
	}

	c := cfg.Idempotency
	configOpts := []idempotency.Option{
		idempotency.WithIdempotencyKeyHeader(c.IdempotencyKeyHeader),
		idempotency.WithIdempotencyKeyStatusMetadata(c.IdempotencyKeyStatusMetadata),
		idempotency.WithIdempotencyKeyEntityIDMetadata(c.IdempotencyKeyEntityIdMetadata),
		idempotency.WithFallbackBehavior(factoryconv.ConvertFallbackBehavior(c.FallbackBehavior)),
		idempotency.WithIgnoreMethods(c.IgnoreMethods...),
		idempotency.WithLogger(b.Logger()),
	}

	configOpts = append(configOpts, idempotency.WithEnforceMandatory(c.EnforceMandatory),
		idempotency.WithRequestFingerprint(!c.DisableRequestFingerprint))
	configOpts = slices.AppendIf(configOpts, c.ExposeEntityID, idempotency.WithExposeEntityID())

	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		idempotency.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	validator, err := factoryconv.IdempotencyKeyValidator(c.KeyFormat, c.KeyPattern, c.MaxKeyLength)
	if err != nil {
		b.errs = append(b.errs, b.WrapError(err, "build idempotency key validator"))
		return b
	}
	configOpts = append(configOpts, idempotency.WithKeyFormatValidator(validator))
	configOpts = slices.AppendIf(configOpts, c.IdempotencyKeyField != "", idempotency.WithKeyField(c.IdempotencyKeyField))
	classifier := idempotencyClassifier(c)
	configOpts = slices.AppendIfFunc(configOpts, classifier != nil, func() []idempotency.Option {
		return []idempotency.Option{idempotency.WithMethodClassifier(classifier)}
	})
	configOpts = slices.AppendIf(configOpts, c.ResponseReplay, idempotency.WithResponseReplay())
	configOpts = slices.AppendIf(configOpts, c.MaxReplaySize > 0, idempotency.WithMaxReplaySize(c.MaxReplaySize))
	configOpts = append(configOpts, b.idempotencyOptions...)

	b.interceptors = append(b.interceptors, idempotency.ServerInterceptor(b.idempotency, configOpts...))
	return b
}

// WithCacheInterceptor creates a cache interceptor from the builder's configuration.
func (b *ServerBuilder) WithCacheInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Cache == nil || !cfg.Cache.IsEnabled() {
		return b
	}

	if err := b.RequireDependency(b.cacher, "cacher"); err != nil {
		b.errs = append(b.errs, err)
		return b
	}

	c := cfg.Cache
	opts := []cache.Option{
		cache.WithLogger(b.Logger()),
		cache.WithCacheHeaders(c.EnableCacheHeaders),
		cache.WithKeysPrefix(c.KeysPrefix),
		cache.WithCompressionPreset(convertCacheCompressionPreset(c.CompressionPreset)),
		cache.WithIgnoreMethods(c.IgnoreMethods...),
		cache.WithPublicMethods(c.PublicMethods...),
	}

	opts = slices.AppendIf(opts, len(c.KeyMetadata) > 0, cache.WithMetadataKeys(c.KeyMetadata...))
	opts = slices.AppendIf(opts, b.cacheMetadataProcessor != nil, cache.WithMetadataProcessor(b.cacheMetadataProcessor))
	opts = slices.AppendIf(opts, len(b.cacheMethodPolicies) > 0, cache.WithMethodPolicy(b.cacheMethodPolicies...))
	opts = slices.AppendIf(opts, len(c.IgnorePatterns) > 0,
		cache.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	// Decision with separate TTLs
	opts = append(opts, cache.WithCacheDecision(
		cache.DefaultSuccessAndErrorDecision(c.SuccessTTL, c.ErrorTTL),
	))

	cacher := b.cacher
	build := func(authRequired bool, readMaskHeader string) (interceptors.ServerInterceptor, error) {
		options := slices.AppendIf(stdslices.Clone(opts), authRequired, cache.WithAuthRequired())
		options = slices.AppendIf(options, readMaskHeader != "" && readMaskHeader != fieldmask.DefaultMetadataReadMaskHeader,
			cache.WithReadMaskHeader(readMaskHeader))
		return cache.ServerInterceptor(cacher, options...)
	}
	interceptor, err := build(false, "")
	if err != nil {
		b.errs = append(b.errs, b.WrapError(err, "cache interceptor"))
		return b
	}
	b.interceptors = append(b.interceptors, &cacheRegistration{
		ServerInterceptor: interceptor,
		build:             build,
	})
	return b
}

type cacheRegistration struct {
	interceptors.ServerInterceptor
	build func(authRequired bool, readMaskHeader string) (interceptors.ServerInterceptor, error)
}

func (i *cacheRegistration) Dependencies() []string {
	return i.ServerInterceptor.(interface{ Dependencies() []string }).Dependencies() //nolint:errcheck // cache's driven interceptor declares dependencies
}

// resolveInterceptors configures the cache and unary update validation from the registered chain.
// The copy lets the builder be reused without changing a built server.
func (b *ServerBuilder) resolveInterceptors() ([]interceptors.ServerInterceptor, error) {
	order, err := b.dependencyOrder()
	if err != nil {
		return nil, b.WrapError(err, "invalid interceptor chain")
	}
	var authRequired bool
	var readMaskHeader string
	for _, i := range b.interceptors {
		if nilcheck.IsNil(i) {
			continue
		}
		switch i.Name() {
		case auth.Name():
			authRequired = true
		case fieldmask.Name():
			readMaskHeader = fieldmask.MetadataReadMaskHeader(i)
		}
	}
	resolved := stdslices.Clone(b.interceptors)
	for idx, i := range resolved {
		if registration, ok := i.(*cacheRegistration); ok {
			interceptor, err := registration.build(authRequired, readMaskHeader)
			if err != nil {
				return nil, b.WrapError(err, "cache interceptor")
			}
			resolved[idx] = interceptor
		}
	}
	for _, i := range resolved {
		if _, ok := i.(*bufValidatorRegistration); ok {
			b.deferUpdateMaskErrors(resolved, order)
			break
		}
	}
	return resolved, nil
}

// deferUpdateMaskErrors only wraps mask interceptors that the installed
// dependency order places before Buf.
func (b *ServerBuilder) deferUpdateMaskErrors(chain []interceptors.ServerInterceptor, order []string) {
	normalizer := fieldmask.UpdateNormalizer(b.fieldMaskUpdateOptions()...)
	for _, name := range order {
		if name == protovalidator.Name() {
			return
		}
		if name != fieldbehavior.Name() && name != fieldmask.Name() {
			continue
		}
		for idx, mask := range chain {
			if !nilcheck.IsNil(mask) && mask.Name() == name {
				chain[idx] = &updateValidationInterceptor{ServerInterceptor: mask, normalizer: normalizer}
				break
			}
		}
	}
}

// WithAuthInterceptor creates an authentication interceptor from the builder's configuration.
func (b *ServerBuilder) WithAuthInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Auth == nil || !cfg.Auth.IsEnabled() {
		return b
	}

	if err := b.RequireDependency(b.authFn, "auth function"); err != nil {
		b.errs = append(b.errs, err)
		return b
	}

	c := cfg.Auth
	configOpts := []auth.Option{
		auth.WithLogger(b.Logger()),
		auth.WithAuthFn(b.authFn),
		auth.WithIgnoreMethods(c.IgnoreMethods...),
	}

	configOpts = slices.AppendIf(configOpts, b.clientAuth != nil, auth.WithClientAuth(b.clientAuth))
	connectionAuth := b.authMethod == auth.MethodCertificate
	configOpts = slices.AppendIf(configOpts, connectionAuth, auth.WithConnectionAuth())
	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		auth.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	b.interceptors = append(b.interceptors, auth.ServerInterceptor(configOpts...))
	b.connectionAuthEnabled = b.connectionAuthEnabled || connectionAuth
	return b
}

// WithHealthInterceptor creates a health check interceptor from the builder's configuration.
func (b *ServerBuilder) WithHealthInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.Health == nil || !cfg.Health.IsEnabled() {
		return b
	}

	if err := b.RequireDependency(b.healthChecker, "health checker"); err != nil {
		b.errs = append(b.errs, err)
		return b
	}

	c := cfg.Health
	configOpts := []health.Option{
		health.WithLogger(b.Logger()),
		health.WithIgnoreMethods(c.IgnoreMethods...),
	}

	configOpts = slices.AppendIf(configOpts, len(c.IgnorePatterns) > 0,
		health.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))

	b.interceptors = append(b.interceptors, health.ServerInterceptor(b.healthChecker, configOpts...))
	return b
}

// WithErrStatusInterceptor creates an error status interceptor from the builder's configuration.
func (b *ServerBuilder) WithErrStatusInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || !cfg.ErrStatus.IsEnabled() {
		return b
	}

	c := cfg.ErrStatus

	var finalizer errstatus.Finalizer
	if c.Domain != nil && *c.Domain != "" {
		finalizer = errstatus.DefaultFinalizerWithDomain(*c.Domain)
	} else {
		finalizer = errstatus.DefaultFinalizer
	}

	opts := []errstatus.Option{
		errstatus.WithFinalizer(finalizer),
		errstatus.WithLogRawErrors(c.LogRawErrors),
	}

	opts = slices.AppendIfFunc(opts, c.CacheSize != nil, func() []errstatus.Option {
		return []errstatus.Option{errstatus.WithCacheSize(*c.CacheSize)}
	})
	opts = slices.AppendIf(opts, c.CacheDisabled, errstatus.WithCacheDisabled())
	opts = slices.AppendIf(opts, c.LogRawErrors, errstatus.WithLogger(b.Logger()))
	opts = append(opts, b.errStatusOptions...)

	b.interceptors = append(b.interceptors, errstatus.ServerInterceptor(opts...))
	return b
}

// WithFieldBehaviorInterceptor adds the field_behavior sanitizer to the chain.
// It is always on (not config-gated): for protos without google.api.field_behavior
// annotations it is a no-op, and for annotated ones it keeps INPUT_ONLY fields out
// of responses, OUTPUT_ONLY fields out of accepted requests, and IDENTIFIER fields
// out of Create requests (an Update keeps its IDENTIFIER, which addresses the
// resource per AIP-203). Ordering is handled by its Dependencies() (it runs after
// auth), so response sanitization is enforced by default rather than being opt-in. Options supplied with
// [ServerBuilder.UseFieldBehaviorOptions] are applied after the builder's own.
//
// It applies the update_mask of an Update request with the normalizer of the
// field mask interceptor, built from the same configuration and
// [ServerBuilder.UseFieldMaskOptions] whether or not that interceptor is
// enabled, so both apply a mask the same way.
func (b *ServerBuilder) WithFieldBehaviorInterceptor() *ServerBuilder {
	opts := make([]fieldbehavior.Option, 0, len(b.fieldBehaviorOptions)+2)
	opts = append(opts,
		fieldbehavior.WithLogger(b.Logger()),
		fieldbehavior.WithUpdateNormalizer(fieldmask.UpdateNormalizer(b.fieldMaskUpdateOptions()...)),
	)
	opts = append(opts, b.fieldBehaviorOptions...)
	b.interceptors = append(b.interceptors, fieldbehavior.ServerInterceptor(opts...))
	return b
}

// WithFieldMaskInterceptor creates the update/read field mask interceptor
// from the builder's configuration: update masks are applied to the resource
// of Update requests and read masks filter the responses of read methods.
// Options supplied with [ServerBuilder.UseFieldMaskOptions] (method kinds,
// request extractors) are applied after the config-built ones.
func (b *ServerBuilder) WithFieldMaskInterceptor() *ServerBuilder {
	cfg := b.interceptorsCfg()
	if cfg == nil || !cfg.FieldMask.IsEnabled() {
		return b
	}

	c := cfg.FieldMask
	opts := []fieldmask.Option{
		fieldmask.WithLogger(b.Logger()),
		fieldmask.WithIgnoreMethods(c.IgnoreMethods...),
		fieldmask.WithMetadataReadMaskHeader(c.MetadataReadMaskHeader),
	}
	opts = append(opts, b.configFieldMaskNames()...)

	opts = slices.AppendIf(opts, c.SkipReadMask, fieldmask.WithSkipReadMask())
	opts = slices.AppendIf(opts, len(c.IgnorePatterns) > 0,
		fieldmask.WithIgnorePatterns(factoryconv.CompilePatterns(c.IgnorePatterns)...))
	opts = append(opts, b.fieldMaskOptions...) // code-supplied options apply last

	b.interceptors = append(b.interceptors, fieldmask.ServerInterceptor(opts...))
	return b
}

// fieldMaskUpdateOptions returns the field mask options that decide how the
// update_mask of a request is applied: the configured mask and resource field
// names, then the options of
// [ServerBuilder.UseFieldMaskOptions] (extractors, update options, strict
// mode among them), which apply last.
func (b *ServerBuilder) fieldMaskUpdateOptions() []fieldmask.Option {
	opts := b.configFieldMaskNames()
	return append(opts, b.fieldMaskOptions...)
}

// configFieldMaskNames returns the configured mask and resource field names
// as field mask options.
func (b *ServerBuilder) configFieldMaskNames() []fieldmask.Option {
	cfg := b.interceptorsCfg()
	if cfg == nil || cfg.FieldMask == nil {
		return nil
	}

	return []fieldmask.Option{
		fieldmask.WithMaskFieldName(cfg.FieldMask.MaskFieldName),
		fieldmask.WithResourceFieldName(cfg.FieldMask.ResourceFieldName),
	}
}

// WithBufValidatorInterceptor creates a protovalidator interceptor using the buf protovalidate library.
// WithInterceptors installs it by default. The optional protovalidator config controls diagnostics.
func (b *ServerBuilder) WithBufValidatorInterceptor() *ServerBuilder {
	logRawErrors := false
	if cfg := b.interceptorsCfg(); cfg != nil && cfg.ProtoValidator != nil {
		logRawErrors = cfg.ProtoValidator.LogRawErrors
	}
	b.interceptors = append(b.interceptors, &bufValidatorRegistration{protovalidator.ServerInterceptor(
		protovalidator.ValidatorFunc(bufhelpers.BuildValidator(
			bufhelpers.BuildValidationFilter(),
			bufhelpers.WithReasonCode(b.reasonCode),
		)),
		protovalidator.WithLogger(b.Logger()),
		protovalidator.WithLogRawErrors(logRawErrors),
	)})
	return b
}

// bufValidatorRegistration identifies the validator that consumes pending normalization errors.
type bufValidatorRegistration struct{ interceptors.ServerInterceptor }

func (i *bufValidatorRegistration) Dependencies() []string {
	return i.ServerInterceptor.(interface{ Dependencies() []string }).Dependencies() //nolint:errcheck // driven validator
}

// updateValidationInterceptor enables mask-aware normalization for unary calls.
type updateValidationInterceptor struct {
	interceptors.ServerInterceptor
	normalizer *updatemask.Normalizer
}

func (i *updateValidationInterceptor) Dependencies() []string {
	if d, ok := i.ServerInterceptor.(interface{ Dependencies() []string }); ok {
		return d.Dependencies()
	}
	return nil
}

func (i *updateValidationInterceptor) RequiredDependencies() []string {
	if d, ok := i.ServerInterceptor.(interface{ RequiredDependencies() []string }); ok {
		return d.RequiredDependencies()
	}
	return nil
}

func (i *updateValidationInterceptor) ServerUnaryInterceptor() grpc.UnaryServerInterceptor {
	unary := i.ServerInterceptor.ServerUnaryInterceptor()
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if updatevalidation.HasRegisteredSpec(ctx, i.normalizer) && !updatevalidation.DefersMaskError(ctx) {
			ctx = updatevalidation.DeferMaskError(ctx)
		}
		return unary(ctx, req, info, handler)
	}
}
