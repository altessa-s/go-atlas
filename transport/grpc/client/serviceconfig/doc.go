// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package serviceconfig builds and checks the gRPC service config that the
// owner of a server publishes for its clients.
//
// The config retries only what is safe to repeat: the unary AIP reads (Get,
// List, BatchGet and Search methods) and the unary mutations whose request
// carries an idempotency key (request_id, AIP-155), plus methods the owner
// names as idempotent by a natural key. It retries on UNAVAILABLE only, at
// most three attempts with a backoff from 0.1s to 1s, under retry throttling
// of 10 tokens with a ratio of 0.1. Streaming methods are never retried.
//
// The owner renders the file with [Build] and [Marshal], publishes it next to
// its client, and keeps it in step with a test:
//
//	cfg, err := serviceconfig.Parse(file)
//	require.NoError(t, err)
//	require.NoError(t, serviceconfig.Check(cfg, services))
//
// The client applies the file with client.WithCallPolicy.
package serviceconfig
