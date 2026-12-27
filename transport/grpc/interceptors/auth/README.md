# auth

```go
import "github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"
```

Package `auth` provides gRPC interceptors for bearer-token or connection authentication and scope-based authorization. `NewPerRPCCredentials`
attaches tokens to outgoing calls over TLS only. `ScopeClientAuth` enforces the method→scope policy held in an
[`auth/scope.Registry`](../../../../auth/scope/README.md) through an `auth/scope.Enforcer`.

Callback failures retain their gRPC code and support sentinel matching with `errors.Is`. Logs and observers receive a fixed classification. The client
receives the code name, with callback messages and status details discarded.

A token extractor, auth function, or client authorization callback can return a `*Rejection` to attach an `ErrorInfo` detail. Use public,
application-defined constants for `Reason` and `Domain`, independent of request data and callback error text. The auth interceptor attaches
`ErrorInfo` only when `Reason` matches the AIP-193 format (`^[A-Z][A-Z0-9_]{1,61}[A-Z0-9]$`). It includes `Domain` in that detail only when the
domain is a valid lowercase host name. The interceptor logs a warning and returns plain `Internal` for a server-fault rejection code
(`Internal`, `Unknown`, or `DataLoss`). A code outside `Canceled`..`Unauthenticated` becomes `Unauthenticated`. A nil `*Rejection` is a plain
`Unauthenticated` refusal.

```go
return ctx, &auth.Rejection{Code: codes.PermissionDenied, Reason: "ACCOUNT_SUSPENDED", Domain: "accounts.example.com"}
```

## Server authentication modes

By default, `ServerInterceptor` extracts a bearer token from gRPC metadata before calling `Auth`. For mutual TLS, configure the listener to require
and verify client certificates, then use `WithConnectionAuth()` with the [mTLS adapter](./mtls). In this mode the interceptor ignores the
`authorization` header and sends the callback a `MethodCertificate` request with a nil payload. Both modes authenticate once per RPC, at stream
start for streaming calls, and run the optional `ClientAuth` check after authentication.

## Key types

| Type / Interface  | Description                                                                  |
|-------------------|------------------------------------------------------------------------------|
| `Auth`            | Interface for validating authentication credentials                          |
| `AuthFunc`        | Function adapter for `Auth`                                                  |
| `ClientAuth`      | Interface for additional client-level authentication after initial auth       |
| `Rejection`       | Deliberate callback refusal published with its code and AIP-193 reason        |
| `TokenExtractor`  | Interface for extracting tokens from context (default: Bearer from metadata) |
| `TokenProvider`   | Interface for providing tokens in outgoing client requests                    |
| `ScopeClientAuth` | `ClientAuth` adapter that accepts a `ScopeEnforcer[P]`                   |
| `ScopeClientAuthPrincipal` / `WithScopeAudit` | `ScopeClientAuth` for `principal.Principal`; option recording each decision via `DecisionRecorder` |
| `ErrPrincipalTypeMismatch` | Wrapped when `Credentials.Data` is not the enforcer's principal type   |
| `Credentials`     | Authenticated credentials with headers and custom data                       |
| `CredentialsFromContext` | Reads the `Credentials` the server interceptor stores after authentication |
| `Request`         | Authentication request with method, metadata, and an optional token payload   |
| `ExtractBearerToken` / `ExtractTokenFromHeader` | Built-in `TokenExtractor` constructors                  |
| `StaticTokenProvider` | `TokenProvider` returning a fixed token for `NewPerRPCCredentials`           |

After a successful authentication the server interceptor stores `Credentials` in the context (read them with `CredentialsFromContext`). When
`Credentials.Data` is an [`auth/principal`](../../../../auth/principal) `Principal` (or a non-nil `*Principal`), it is also stored through
`principal.NewContextFrom`; data that maps itself onto a principal, such as the `*oidc.Claims` of the [`oidc`](oidc) adapter, is stored as its
`Principal()`. A handler served over gRPC and HTTP reads the caller with `principal.FromContext`.

## Server options

| Option               | Default            | Description                                      |
|----------------------|--------------------|--------------------------------------------------|
| `WithAuthFn`         | --                 | Authentication function (required)                |
| `WithClientAuth`     | nil                | Additional client-level auth check                |
| `WithTokenExtractor` | Bearer token       | Custom token extraction logic                     |
| `WithConnectionAuth` | off                | Authenticate from the client connection          |
| `WithIgnoreMethods`  | --                 | Exact full method names to skip authentication    |
| `WithIgnorePatterns` | --                 | Regex patterns for methods to skip                |
| `WithLogger`         | discard            | Structured logger                                 |

No method is exempt by default — gRPC health and reflection included. Exempt only what must be public, with exact full method names
(`WithIgnoreMethods("/grpc.health.v1.Health/Check")`) or patterns anchored at both ends (`(?i)^/grpc\.health\.v1\.Health/(Check|Watch)$`). The
reflection and health exemptions applied by default before are available as an explicit opt-in: `auth.WithIgnorePatterns(defaults.IgnorePatterns...)`
(package [`defaults`](../defaults)); note that its health pattern also matches any service whose name starts with `grpc.health.v1.Health`.

## Client credentials

`NewPerRPCCredentials(provider, opts...)` returns `credentials.PerRPCCredentials` for `grpc.WithPerRPCCredentials` (for example through
`client.WithDialOptions`). Behavior:

- `RequireTransportSecurity()` is true: gRPC refuses to send the token over a plaintext connection. Plaintext development clients use
  `client.InsecureTokenCredentials` explicitly.
- A call whose outgoing metadata already carries the credential header is rejected with `codes.Unauthenticated`; two values are never sent.
- A provider failure is reported as `codes.Unauthenticated` with a fixed message; the provider's error text never reaches the call status.
- A nil provider is a construction error that matches `errors.Is(err, errors.ErrInvalidArgument)` of go-atlas-core.

| Option           | Default         | Description                                                  |
|------------------|-----------------|--------------------------------------------------------------|
| `WithHeaderName` | "authorization" | Metadata header name for the token; trimmed and lowercased   |
| `WithScheme`     | "Bearer"        | Authentication scheme prefix                                 |
| `WithNoScheme`   | false           | Send the bare token without a scheme prefix                  |

## Subpackages

| Package              | Description                                      |
|----------------------|--------------------------------------------------|
| [mtls](./mtls)       | Mutual-TLS peer certificate adapter over [`auth/mtls`](../../../../auth/mtls) |
| [oidc](./oidc)       | OIDC adapter over [`auth/oidc`](../../../../auth/oidc) `ClaimsValidator` |
| [static](./static)   | Static token/API key adapter over [`auth/static`](../../../../auth/static) |
