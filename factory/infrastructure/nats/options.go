// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"crypto/tls"
	"log/slog"

	"github.com/altessa-s/go-atlas/observability/health"

	tlsproviders "github.com/altessa-s/go-tlsutils/providers"
)

// --- Dependency methods ---

// UseLogger sets the logger for the builder and all created components.
func (b *ConnectionBuilder) UseLogger(v *slog.Logger) *ConnectionBuilder {
	b.SetLogger(v)
	return b
}

// UseDefaultLogger sets the logger to [slog.Default].
func (b *ConnectionBuilder) UseDefaultLogger() *ConnectionBuilder {
	return b.UseLogger(slog.Default())
}

// UseTlsConfig sets the TLS configuration for the NATS connection. It replaces the configuration built from the
// tls section and the certificate set with [ConnectionBuilder.UseClientCertificate].
func (b *ConnectionBuilder) UseTlsConfig(v *tls.Config) *ConnectionBuilder {
	b.tlsConfig = v
	return b
}

// UseClientCertificate presents the certificate of v, such as a Vault or file provider that renews it, to a NATS
// server that asks for one, so the server can name the client by it (verify_and_map). It applies when the tls
// section enables TLS and names no certificate file of its own. The certificate is taken on every handshake, so a
// reconnect presents the renewed one.
func (b *ConnectionBuilder) UseClientCertificate(v tlsproviders.ClientCertificate) *ConnectionBuilder {
	b.clientCertificate = v
	return b
}

// UseHealthCoordinator sets the health coordinator used to register a
// health checker for the created NATS connection.
func (b *ConnectionBuilder) UseHealthCoordinator(v health.Registrar) *ConnectionBuilder {
	b.healthCoordinator = v
	return b
}

// UseHealthServiceName sets the service name used when registering the
// health checker with the coordinator. Defaults to "nats" if not set.
func (b *ConnectionBuilder) UseHealthServiceName(v string) *ConnectionBuilder {
	b.healthServiceName = v
	return b
}
