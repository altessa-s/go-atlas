# serviceconfig

```go
import "github.com/altessa-s/go-atlas/transport/grpc/client/serviceconfig"
```

Package `serviceconfig` builds and checks the [gRPC service config](https://grpc.io/docs/guides/service-config/) that the owner of a server
publishes for its clients. The client applies it with `client.WithCallPolicy`; a client in another language loads the same JSON.

## Policy

| Setting                 | Value                                                                               |
|-------------------------|-------------------------------------------------------------------------------------|
| load balancing          | `round_robin`                                                                       |
| retried methods         | unary `Get*`, `List*`, `BatchGet*`, `Search*`; unary methods whose request has `request_id`; `WithNaturalKeyMethods` |
| attempts                | 3, the first call included                                                          |
| backoff                 | 0.1s, ×2, at most 1s ([gRPC adds ±20% jitter](https://grpc.io/docs/guides/retry/))   |
| retried status codes    | `UNAVAILABLE` only                                                                  |
| retry throttling        | `maxTokens` 10, `tokenRatio` 0.1                                                    |

`DEADLINE_EXCEEDED` is not retried: client and server decide the outcome of a call independently, so the server may have finished it. A
mutation without an idempotency key is not retried, because a repeat could act twice. Streaming methods are not retried.

## Functions

| Function       | Description                                                                         |
|----------------|-------------------------------------------------------------------------------------|
| `RegisteredServices` | The services registered in `protoregistry.GlobalFiles` under a name prefix, sorted |
| `Retryable`    | The methods of the given services that the policy retries, sorted by full name       |
| `Build`        | The service config of the given services                                            |
| `Marshal`      | Indented JSON with a trailing newline, the form of the published file               |
| `Parse`        | Decodes a published file                                                            |
| `Check`        | Reports other numbers, a whole-service name, unknown or unprotected methods, and retryable methods left out |

## Options

| Option                      | Default      | Description                                                      |
|-----------------------------|--------------|------------------------------------------------------------------|
| `WithIdempotencyKeyField`   | `request_id` | The request field that marks a deduplicated mutation             |
| `WithNaturalKeyMethods`     | --           | Full method names (`pkg.Service.Method`) idempotent by a natural key |
