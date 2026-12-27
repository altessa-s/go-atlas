// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package grpcconfig

import (
	"time"

	validationconfig "github.com/altessa-s/go-nomos/validation"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// DeadlineInterceptor defines the configuration of the deadline interceptor,
// which keeps every incoming call bounded in time. The gRPC health and
// reflection services are always exempt.
type DeadlineInterceptor struct {
	// BaseInterceptor provides common interceptor configuration.
	BaseInterceptor `yaml:",inline"`

	// Limit is the longest time a call may run. A call without a deadline, or
	// with a later one, runs with a deadline this long after it arrives. Zero
	// refuses a call without a deadline with InvalidArgument and leaves other
	// deadlines as the client set them.
	Limit time.Duration `yaml:"limit" default:"0s"`
}

// IsEnabled returns true if the deadline interceptor is enabled.
func (c *DeadlineInterceptor) IsEnabled() bool {
	return c != nil && c.Enabled
}

// Validate performs validation of the deadline interceptor configuration.
//
// Validation rules:
//   - Limit: must not be negative
//   - IgnoreMethods: each method name must be non-empty when specified
//   - IgnorePatterns: each pattern must be non-empty when specified
func (c *DeadlineInterceptor) Validate() error {
	return c.ValidateBase(func() error {
		return validationconfig.ValidateStruct(c,
			validation.Field(&c.Limit, validationconfig.NonNegativeDuration()),
		)
	})
}

// DefaultDeadlineInterceptor returns a DeadlineInterceptor with default values.
// The interceptor is disabled by default.
func DefaultDeadlineInterceptor() DeadlineInterceptor {
	return DeadlineInterceptor{}
}
