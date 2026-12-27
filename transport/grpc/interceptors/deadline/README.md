# deadline

```go
import "github.com/altessa-s/go-atlas/transport/grpc/interceptors/deadline"
```

Package `deadline` provides a gRPC server interceptor that keeps every call bounded in time. gRPC sets no deadline by default, so a client that
forgets one can hold a handler, its transaction and its own outgoing calls for as long as the work takes.

## Modes

| Configuration    | A call without a deadline                         | A call with a deadline                                  |
|------------------|---------------------------------------------------|---------------------------------------------------------|
| no limit         | refused: `InvalidArgument`, cause `ErrMissingDeadline` | runs with the client's deadline                     |
| `WithLimit(d)`   | runs with a deadline `d` after it arrives         | runs with the earlier of the client's deadline and `d`  |

A service behind other services refuses calls without a deadline: the caller owns the time budget and passes the remaining time on through the
context. A service at the edge, which takes calls from applications, sets a limit.

The gRPC health and reflection services are always exempt, because probes and tools call them without a deadline.

## Options

| Option               | Default | Description                                         |
|----------------------|---------|-----------------------------------------------------|
| `WithLimit`          | `0`     | Longest time a call may run; `0` refuses calls without a deadline |
| `WithLogger`         | discard | Structured logger                                   |
| `WithIgnoreMethods`  | --      | Further methods to exempt                           |
| `WithIgnorePatterns` | --      | Regex patterns of further methods to exempt; they see the lowercased method |

## Chain position

The refusal carries an `ErrorInfo` with the reason `INVALID_ARGUMENT`. The interceptor depends on `errstatus`, whose finalizer adds the
configured domain. The server factory places it right after `recovery` and adds it from `interceptors.deadline`.

See the [gRPC deadlines guide](https://grpc.io/docs/guides/deadlines/).
