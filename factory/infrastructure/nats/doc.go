// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package factory provides a fluent builder for creating NATS connections
// and JetStream consumer configurations from configuration.
//
// [ConnectionBuilder] uses a fluent API with deferred error accumulation:
// errors from any step are collected and returned at [ConnectionBuilder.Build] time.
//
//	conn, err := factory.New(cfg.Nats).
//	    UseLogger(logger).
//	    UseTlsConfig(tlsConfig).
//	    UseHealthCoordinator(coordinator).
//	    Build()
//
// The builder integrates with [natsconfig.Config] and [natsconfig.Consumer] to create NATS
// connections with NKey, token, or username/password authentication, optional
// TLS from the tls section or [ConnectionBuilder.UseTlsConfig], a client
// certificate from files or from a renewing provider
// ([ConnectionBuilder.UseClientCertificate]), automatic reconnection with buffered outbound messages, and compression.
//
// JetStream consumer configurations are produced by
// [ConsumerConfig], which maps [natsconfig.Consumer] fields
// to [jetstream.ConsumerConfig] including delivery policy, ack policy, replay
// policy, backoff schedules, and performance tuning.
//
// When a [health.Registrar] is provided via [ConnectionBuilder.UseHealthCoordinator],
// the builder registers a health checker that reports the connection status.
// Build returns a [ManagedConn]. Call its Close method to release the registration,
// and use its embedded Conn with APIs that require a *nats.Conn.
package factory
