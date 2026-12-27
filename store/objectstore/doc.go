// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package objectstore checks access to a bucket and reads, writes and deletes objects in an existing
// S3-compatible bucket using static credentials and SigV4.
//
// # Access
//
// The caller supplies the egress policy and must have access to the bucket.
// For draft targets, pass policy.ForUntrustedTargets() to New.
//
//	client, err := objectstore.New(policy, objectstore.WithEndpoint(endpoint),
//	    objectstore.WithBucket(bucket), objectstore.WithRegion(region),
//	    objectstore.WithAccessKey(accessKey), objectstore.WithSecretKey(secretKey))
package objectstore
