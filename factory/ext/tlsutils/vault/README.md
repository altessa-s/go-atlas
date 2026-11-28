# factory

```go
import vaultfactory "github.com/altessa-s/go-atlas/factory/ext/tlsutils/vault"
```

Maps the `vault` section of the TLS provider configuration to a
[Vault PKI provider](https://github.com/altessa-s/go-tlsutils/tree/develop/providers/vault) for
[`factory/ext/tlsutils`](..), which builds only the file and Let's Encrypt providers.

## Usage

```go
providers, err := tlsfactory.New(cfg.TLSProvider).
    UseProvider(tlsproviders.ProviderTypeVault, vaultfactory.Builder(vaultClient)).
    Build(ctx)
```

| Function | Description |
| --- | --- |
| `Builder(client)` | Provider builder for the `vault` type. It caches under `<cacheDir>/vault` and returns `ErrClientRequired` without a client |
| `BuilderWithOptions(client, opts…)` | Vault provider builder with the options below |
| `WithConfiguredNames()` | Serves the configured names only. A handshake without a server name or with a name outside `commonName` and `subjectAlternativeNames` gets the certificate of the common name |
| `WithIssueOnBuild()`    | `Build` obtains the certificate of every configured name before it returns. It retries issuance until its context ends and rejects certificates that are missing, expire within `renewBefore`, or lack a configured DNS name or IP address |

`Builder(client)` returns the go-tlsutils provider, which asks Vault for every server name a client sends.
`WithConfiguredNames` suits a role that issues only its listed names. A probe or a client dialing a Pod IP receives
the certificate of the common name. With either option, the wrapper implements the `Provider`, `ClientCertificate`,
and `Warmer` interfaces.
