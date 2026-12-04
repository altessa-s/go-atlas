// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import "time"

//go:generate go tool optgen generate

// DefaultRegion is the S3 signing region used by callers with no region configured.
const DefaultRegion = "us-east-1"

// DefaultTimeout bounds an object or bucket operation.
const DefaultTimeout = 10 * time.Second

type options struct {
	// WithEndpoint sets the service URL without the bucket.
	endpoint string
	// WithBucket sets the bucket name.
	bucket string
	// WithAccessKey sets the S3 access key ID.
	accessKey string `optval:"notrim"`
	// WithSecretKey sets the S3 secret access key.
	secretKey string `optval:"notrim"`
	// WithRegion sets the required SigV4 signing region.
	region string
	// WithPathStyle selects path-based addressing.
	pathStyle bool
	// WithTimeout sets the deadline for a whole operation. Zero keeps the current timeout.
	timeout time.Duration `optgen:"default=DefaultTimeout,onfail=skip" optval:"nonpositive" optcheck:"nonzero"`
}

//go:generate go tool optgen generate --type=uploadOptions --option-type=UploadOption --output=upload_options_gen.go

type uploadOptions struct {
	// WithMetadata sets case-insensitive keys without the x-amz-meta- prefix.
	metadata map[string]string
}
