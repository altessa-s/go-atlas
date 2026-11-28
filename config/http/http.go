// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package httpconfig

import (
	"time"

	validationconfig "github.com/altessa-s/go-nomos/validation"
	ozzo_rules "github.com/altessa-s/ozzo-rules"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Default values for Http configuration.
const (
	defaultHttpListenAddress     = "0.0.0.0:9080"
	defaultHttpReadTimeout       = 300 * time.Second
	defaultHttpReadHeaderTimeout = 10 * time.Second
	defaultHttpIdleTimeout       = 600 * time.Second
	defaultHttpLogRequests       = false
)

// DefaultWriteTimeout is the HTTP server factory's default response write timeout.
const DefaultWriteTimeout = 300 * time.Second

// Config represents the configuration for HTTP server settings.
// It contains all necessary parameters for configuring an HTTP server including
// timeouts, payload limits, and optional TLS configuration.
//
// Example:
//
//	httpCfg := &httpconfig.Config{
//		ListenAddress: "0.0.0.0:8080",
//		ReadTimeout:   30 * time.Second,
//	}
type Config struct {
	// MaxBodySize caps Writer.Read in bytes. Zero selects the writer default
	// (4 MiB), or the installed bodylimit middleware's positive MaxSize.
	// Negative values disable the writer cap; middleware limits remain independent.
	MaxBodySize int64 `yaml:"maxBodySize" default:"0"`

	// RouterPrefix is an optional prefix for all Http routes.
	// Allows mounting the service under a specific path prefix.
	// If empty, routes are mounted at the root level.
	RouterPrefix string `yaml:"routerPrefix"`

	// ListenAddress specifies the address and port to bind the Http server to.
	// Defaults to "0.0.0.0:9080" which binds to all interfaces on port 9080.
	ListenAddress string `yaml:"listenAddress" default:"0.0.0.0:9080"`

	// ReadTimeout is the maximum duration for reading the entire request,
	// including the body. Defaults to 300 seconds.
	ReadTimeout time.Duration `yaml:"readTimeout" default:"300s"`

	// ReadHeaderTimeout caps the time the server spends reading the
	// request headers. Independent from ReadTimeout, this is the primary
	// Slowloris defense: it bounds the header-read phase to a short window
	// even when ReadTimeout is intentionally long (e.g. for streaming
	// uploads). The server factory treats zero as the 10-second default.
	ReadHeaderTimeout time.Duration `yaml:"readHeaderTimeout" default:"10s"`

	// WriteTimeout is the maximum duration before timing out writes of the response.
	// Nil selects the factory default of 300 seconds. A pointer to zero disables it.
	WriteTimeout *time.Duration `yaml:"writeTimeout"`

	// IdleTimeout is the maximum amount of time to wait for the next request
	// when keep-alives are enabled. The server factory treats zero as the
	// 600-second default.
	IdleTimeout time.Duration `yaml:"idleTimeout" default:"600s"`

	// LogRequests enables or disables Http request logging.
	// Defaults to false.
	LogRequests bool `yaml:"logRequests" default:"false"`

	// Tls contains optional Tls configuration for HTTPS.
	// If nil, the server will run in Http mode only.
	TLS *TLS `yaml:"tls" default:"-"`

	// Middlewares contains configuration for HTTP server middleware components.
	Middlewares *Middlewares `yaml:"middlewares" default:"-"`

	// Pprof contains optional configuration for pprof profiling endpoints.
	// If nil, pprof behavior is determined by the server builder defaults.
	Pprof *Pprof `yaml:"pprof" default:"-"`
}

// Default returns an Http configuration with default values.
func Default() Config {
	return Config{
		ListenAddress:     defaultHttpListenAddress,
		ReadTimeout:       defaultHttpReadTimeout,
		ReadHeaderTimeout: defaultHttpReadHeaderTimeout,
		WriteTimeout:      new(DefaultWriteTimeout),
		IdleTimeout:       defaultHttpIdleTimeout,
		LogRequests:       defaultHttpLogRequests,
	}
}

// Validate performs validation on the Http configuration.
// It validates the listen address format, timeout durations, and Tls
// configuration if present.
//
// Returns an error if any validation rules fail.
func (h *Config) Validate() error {
	return validationconfig.ValidateStruct(h,
		validation.Field(&h.ListenAddress, ozzo_rules.ListenAddress()),
		validation.Field(&h.ReadTimeout, validationconfig.NonNegativeDuration()),
		validation.Field(&h.ReadHeaderTimeout, validationconfig.NonNegativeDuration()),
		validation.Field(&h.WriteTimeout, validation.When(h.WriteTimeout != nil, validationconfig.NonNegativeDuration())),
		validation.Field(&h.IdleTimeout, validationconfig.NonNegativeDuration()),
		validation.Field(&h.TLS, validation.NilOrNotEmpty),
		validation.Field(&h.Middlewares, validation.NilOrNotEmpty),
		validation.Field(&h.Pprof, validation.NilOrNotEmpty),
	)
}
