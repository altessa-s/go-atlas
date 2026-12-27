# factory

```go
import "github.com/altessa-s/go-atlas/factory/infrastructure/nats"
```

Package `factory` provides a fluent builder for creating NATS connections from configuration. `ConnectionBuilder` uses deferred error accumulation —
errors from any step are collected and returned at `Build()` time.

## Quick Start

```go
conn, err := factory.New(cfg.Nats).
    UseLogger(logger).
    UseTlsConfig(tlsConfig).
    UseHealthCoordinator(healthCoordinator).
    Build()
```

## Authentication

Authentication is selected automatically based on which credential fields are set in `natsconfig.Config`. When `ConnectionURI` is set, authentication
fields are ignored because credentials are embedded in the URI.

| Method            | Config field            | Description                                            |
|-------------------|-------------------------|--------------------------------------------------------|
| NKey              | `NkeySeed`              | Ed25519-based authentication via seed and derived key  |
| Token             | `Token`                 | Static token authentication                            |
| Username/Password | `Username` + `Password` | Basic credential authentication                        |

## TLS and client certificates

The `tls` section turns TLS on: the server is verified against `caCerts` and the system roots, and `certificate` with
`privateKey` name a client certificate on disk. `UseClientCertificate` presents a certificate from a provider that
renews it, such as the Vault provider of `factory/ext/tlsutils`, when the section names no certificate file. The
certificate is taken on every handshake, so a reconnect presents the renewed one. A server with `verify_and_map`
names the client by its certificate, and no credential field is needed. `UseTlsConfig` replaces both.

```go
conn, err := factory.New(cfg.Nats). // cfg.Nats.TLS: {caCerts: [/etc/ca/vault-ca.crt]}
    UseClientCertificate(vaultProvider).
    Build()
```

## JetStream Consumer Policies

| Policy type    | Supported YAML values                                         |
|----------------|---------------------------------------------------------------|
| Deliver policy | `all`, `last`, `new`, `by_start_sequence`, `by_start_time`    |
| Ack policy     | `none`, `all`, `explicit`                                     |
| Replay policy  | `instant`, `original`                                         |

## Methods

### Constructor

| Method     | Description                                                  |
|------------|--------------------------------------------------------------|
| `New(cfg)` | Creates a `ConnectionBuilder` for the given NATS config      |

### Dependencies

| Method                 | Description                                                     |
|------------------------|-----------------------------------------------------------------|
| `UseLogger`            | Sets the logger for the builder and all created components      |
| `UseDefaultLogger`     | Shorthand for `UseLogger(slog.Default())`                       |
| `UseTlsConfig`         | Sets the TLS configuration, replacing the `tls` section          |
| `UseClientCertificate` | Presents a provider's renewing certificate under the `tls` section |
| `UseHealthCoordinator` | Registers a health checker for the created connection           |
| `UseHealthServiceName` | Name to register the checker under (default `"nats"`)           |

### Terminal

| Method    | Description                                                                                    |
|-----------|------------------------------------------------------------------------------------------------|
| `Build()` | Assembles and returns a `*ManagedConn`                                                         |
| `NATSOptions()` | Renders the `[]nats.Option` without connecting                                                   |
| `ConsumerConfig(cfg)` | Package function: maps a `natsconfig.Consumer` to `jetstream.ConsumerConfig`                     |

Call `Close` on the managed connection to close NATS and release its health registration synchronously.
`Drain` releases the registration when NATS finishes closing. Set a close callback through `ManagedConn.SetClosedHandler`.
Pass `conn.Conn` to APIs that require a `*nats.Conn`, such as `jetstream.New`.

## Constants

| Constant              | Value | Description                                   |
|-----------------------|-------|-----------------------------------------------|
| `UnlimitedReconnects` | -1    | Reconnect indefinitely after connection loss  |
