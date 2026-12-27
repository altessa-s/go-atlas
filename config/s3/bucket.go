// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package s3config

import (
	"time"

	validationconfig "github.com/altessa-s/go-nomos/validation"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// BucketConfig configures access to one existing S3-compatible bucket.
type BucketConfig struct {
	Config `yaml:",inline"`
	Bucket string `yaml:"bucket"`
	// Timeout bounds each call. Zero lets the client use its default.
	Timeout time.Duration `yaml:"timeout"`
}

// Validate checks the shared connection settings, bucket and timeout.
func (c *BucketConfig) Validate() error {
	if err := c.Config.Validate(); err != nil {
		return err
	}
	return validationconfig.ValidateStruct(c,
		validation.Field(&c.Bucket, validation.Required),
		validation.Field(&c.Timeout, validation.Min(time.Duration(0))),
	)
}
