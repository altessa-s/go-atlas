// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package grpcconfig

import (
	validationconfig "github.com/altessa-s/go-nomos/validation"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Interceptors defines the configuration for gRPC interceptors.
// Contains settings for various middleware components in the gRPC interceptor chain.
type Interceptors struct {
	// ProtoValidator controls diagnostics for protobuf validation.
	ProtoValidator *ProtoValidatorInterceptor `yaml:"protovalidator" default:"-"`
	// Cache contains configuration for response caching interceptor.
	Cache *CacheInterceptor `yaml:"cache" default:"-"`
	// RealIp contains configuration for real IP extraction interceptor.
	RealIp *RealIPInterceptor `yaml:"realIP" default:"-"`
	// RequestId contains configuration for request ID generation interceptor.
	RequestId *RequestIDInterceptor `yaml:"requestID" default:"-"`
	// Recovery contains configuration for panic recovery interceptor.
	Recovery *RecoveryInterceptor `yaml:"recovery" default:"-"`
	// Deadline contains configuration for the interceptor that bounds every call in time.
	Deadline *DeadlineInterceptor `yaml:"deadline" default:"-"`
	// Idempotency contains configuration for idempotency interceptor.
	Idempotency *IdempotencyInterceptor `yaml:"idempotency" default:"-"`
	// Auth contains configuration for authentication interceptor.
	Auth *AuthInterceptor `yaml:"auth" default:"-"`
	// Health contains configuration for health check interceptor.
	Health *HealthInterceptor `yaml:"health" default:"-"`
	// IpAcl contains configuration for IP access control interceptor.
	IpAcl *IPACLInterceptor `yaml:"ipACL" default:"-"`
	// GeoAcl contains configuration for geographic access control interceptor.
	GeoAcl *GeoACLInterceptor `yaml:"geoACL" default:"-"`
	// Limiter contains configuration for rate limiting interceptor.
	Limiter *LimiterInterceptor `yaml:"limiter" default:"-"`
	// Logger contains configuration for logging interceptor.
	Logger *LoggerInterceptor `yaml:"logger" default:"-"`
	// Metrics contains configuration for the metrics interceptor.
	Metrics *MetricsInterceptor `yaml:"metrics" default:"-"`
	// Tracing contains configuration for distributed tracing interceptor.
	Tracing *TracingInterceptor `yaml:"tracing" default:"-"`
	// ErrStatus contains configuration for error status interceptor.
	ErrStatus *ErrStatusInterceptor `yaml:"errStatus" default:"-"`
	// FieldMask contains configuration for the update/read field mask interceptor.
	FieldMask *FieldMaskInterceptor `yaml:"fieldMask" default:"-"`
}

// ProtoValidatorInterceptor controls diagnostics for the protobuf validator.
type ProtoValidatorInterceptor struct {
	// LogRawErrors includes validation errors, panic values, and stack traces that may contain secrets.
	LogRawErrors bool `yaml:"logRawErrors" default:"false"`
}

// Validate performs validation of the Interceptors.
// Returns an error if validation fails, nil otherwise.
func (c *Interceptors) Validate() error {
	return validationconfig.ValidateStruct(c,
		validation.Field(&c.Cache, validation.NilOrNotEmpty),
		validation.Field(&c.RealIp, validation.NilOrNotEmpty),
		validation.Field(&c.RequestId, validation.NilOrNotEmpty),
		validation.Field(&c.Recovery, validation.NilOrNotEmpty),
		validation.Field(&c.Deadline, validation.NilOrNotEmpty),
		validation.Field(&c.Idempotency, validation.NilOrNotEmpty),
		validation.Field(&c.Auth, validation.NilOrNotEmpty),
		validation.Field(&c.Health, validation.NilOrNotEmpty),
		validation.Field(&c.IpAcl, validation.NilOrNotEmpty),
		validation.Field(&c.GeoAcl, validation.NilOrNotEmpty),
		validation.Field(&c.Limiter, validation.NilOrNotEmpty),
		validation.Field(&c.Logger, validation.NilOrNotEmpty),
		validation.Field(&c.Metrics, validation.NilOrNotEmpty),
		validation.Field(&c.Tracing, validation.NilOrNotEmpty),
		validation.Field(&c.ErrStatus, validation.NilOrNotEmpty),
		validation.Field(&c.FieldMask, validation.NilOrNotEmpty),
	)
}

// DefaultInterceptors returns an Interceptors with default values for all interceptors.
// All interceptors are disabled by default.
func DefaultInterceptors() Interceptors {
	cache := DefaultCacheInterceptor()
	realIp := DefaultRealIPInterceptor()
	requestId := DefaultRequestIDInterceptor()
	recovery := DefaultRecoveryInterceptor()
	deadline := DefaultDeadlineInterceptor()
	idempotency := DefaultIdempotencyInterceptor()
	auth := DefaultAuthInterceptor()
	hlth := DefaultHealthInterceptor()
	ipAcl := DefaultIPACLInterceptor()
	geoAcl := DefaultGeoACLInterceptor()
	limiter := DefaultLimiterInterceptor()
	logger := DefaultLoggerInterceptor()
	metricsCfg := DefaultMetricsInterceptor()
	tracing := DefaultTracingInterceptor()
	errStatus := DefaultErrStatusInterceptor()
	fieldMask := DefaultFieldMaskInterceptor()

	return Interceptors{
		Cache:       &cache,
		RealIp:      &realIp,
		RequestId:   &requestId,
		Recovery:    &recovery,
		Deadline:    &deadline,
		Idempotency: &idempotency,
		Auth:        &auth,
		Health:      &hlth,
		IpAcl:       &ipAcl,
		GeoAcl:      &geoAcl,
		Limiter:     &limiter,
		Logger:      &logger,
		Metrics:     &metricsCfg,
		Tracing:     &tracing,
		ErrStatus:   &errStatus,
		FieldMask:   &fieldMask,
	}
}
