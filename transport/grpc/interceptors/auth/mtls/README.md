# mtls (gRPC)

```go
import "github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth/mtls"
```

gRPC adapter for mutual-TLS authentication. `AuthFunc` returns an `auth.AuthFunc` that extracts the verified peer certificate from the connection and
delegates identity derivation, validation, and audit to a [`auth/mtls.Authenticator`](../../../../../auth/mtls). Configure behavior with that core
package's options; this adapter adds the `grpc` transport label and maps failures to gRPC status codes.

## API

| Symbol                    | Description                                                                                       |
|---------------------------|--------------------------------------------------------------------------------------------------|
| `AuthFunc(opts…)`         | `(auth.AuthFunc, error)`; `opts` are `auth/mtls` options. Errors with `coremtls.ErrNoTrustDomainPolicy` without a trust decision. Unauthenticated peer / rejected cert → `Unauthenticated`; required-audit failure → `Internal`. |
| `CallerAuth(registry, opts…)` | `(auth.AuthFunc, auth.ClientAuth, error)`: `AuthFunc(opts…)` paired with a scope check of the `principal.Principal` the options name, matched exactly against `registry`. A method the caller is not granted → `PermissionDenied`. Use with the mtls factory's `CallerOptions`. |
| `PeerCertificate(ctx)`    | Verified leaf client certificate from the context (verified chain, not unverified peer certs).    |
| `PeerCredential()`        | `auth.TokenExtractor` for certificate-only authentication: the verified peer certificate stands in for the bearer token the auth interceptor asks for; a call without one → `Unauthenticated`. |

Errors from `PeerCertificate`: `ErrNoPeer`, `ErrNoTLS`, `ErrNoVerifiedCert` (`errors.Is`).

## Usage

```go
import (
    coremtls "github.com/altessa-s/go-atlas/auth/mtls"
    grpcauth "github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"
    "github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth/mtls"
)

authFn, err := mtls.AuthFunc(                                       // peer cert → spiffe.ID
    coremtls.WithTrustDomains("example.org"),                       // the trust decision
    coremtls.WithValidator(coremtls.ExpiryValidator(nil, 30*time.Second)),
    coremtls.WithAudit(rec, func(p any) string { id, _ := p.(spiffe.ID); return id.String() }),
)
if err != nil {
    return err // coremtls.ErrNoTrustDomainPolicy: no trust decision
}
interceptor := grpcauth.ServerInterceptor(
    grpcauth.WithAuthFn(authFn),
    grpcauth.WithConnectionAuth(),
    grpcauth.WithClientAuth(grpcauth.ScopeClientAuth(enf)),         // authorize on the principal
)
```

The options must make the trust decision — `coremtls.WithTrustDomains(domains…)` or the `coremtls.WithInsecureAnyTrustDomain()` opt-in. Validators
(`WithValidator`) never count as one: without the decision `AuthFunc` returns an error wrapping `coremtls.ErrNoTrustDomainPolicy` (match with
`errors.Is`), so the service fails at startup instead of answering `Unauthenticated` at runtime.

`WithConnectionAuth()` authenticates with `MethodCertificate` and skips token extraction. To use the certificate serial number as the credential in
token mode, set `WithTokenExtractor(mtls.PeerCredential())` and omit `WithConnectionAuth()`. The default token extractor requires a bearer token.
Configure TLS to require and verify client certificates for either certificate-based setup. See
[`go-tlsutils`](https://github.com/altessa-s/go-tlsutils/tree/develop).

## See also

- [`auth/mtls`](../../../../../auth/mtls) — the policy core (identity, validators, audit).
- [`auth/spiffe`](../../../../../auth/spiffe) — SPIFFE ID parsing.
- The HTTP counterpart already authenticates from the connection. [`transport/http/server/middlewares/auth/mtls`](../../../../http/server/middlewares/auth/mtls)
