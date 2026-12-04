// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"cmp"

	"github.com/altessa-s/go-atlas/store/objectstore"

	coreslices "github.com/altessa-s/go-atlas-core/collections/slices"
	httpclient "github.com/altessa-s/go-atlas-net/http/client"
	s3config "github.com/altessa-s/go-atlas/config/s3"
	corefactory "github.com/altessa-s/go-atlas/factory/core"
)

// New validates cfg and constructs a bucket client with the supplied egress policy.
func New(cfg *s3config.BucketConfig, policy *httpclient.EgressPolicy) (*objectstore.Client, error) {
	if cfg == nil {
		return nil, corefactory.ErrConfigRequired
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	opts := []objectstore.Option{
		objectstore.WithEndpoint(cfg.Endpoint),
		objectstore.WithBucket(cfg.Bucket),
		objectstore.WithAccessKey(cfg.AccessKey.Expose()),
		objectstore.WithSecretKey(cfg.SecretKey.Expose()),
		objectstore.WithRegion(cfg.Region),
		objectstore.WithTimeout(cmp.Or(cfg.Timeout, objectstore.DefaultTimeout)),
	}
	opts = coreslices.AppendIf(opts, cfg.PathStyle, objectstore.WithPathStyle())
	return objectstore.New(policy, opts...)
}
