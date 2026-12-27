# tracetest

```go
import "github.com/altessa-s/go-atlas/observability/tracing/tracetest"
```

Test kit for [`observability/tracing`](../): an in-memory adapter for tests that assert on exported spans.

## Key types

| Symbol | Description |
|--------|-------------|
| `Adapter` | Keeps every span a tracer exports; the zero value is ready to use |
| `Adapter.Spans` | Returns a copy of the spans in export order |

The tracer exports in batches, so call `ForceFlush` before reading the spans:

```go
exported := new(tracetest.Adapter)
tracer := tracing.New(tracing.WithAdapter(exported))
// run the code under test with tracer
require.NoError(t, tracer.ForceFlush(ctx))
require.Equal(t, "order create", exported.Spans()[0].Name)
```
