# celrun

```go
import "github.com/altessa-s/go-atlas/expr/celrun"
```

Check and evaluate CEL with explicit variable declarations and bounded work. A runner caches environments by declaration list and check limits.
The environment uses standard CEL functions and macros, cross-type numeric comparisons, and UTC as the default time zone.

## Usage

```go
func matches(ctx context.Context, r *celrun.Runner, expression, title string) (any, []celrun.Issue, error) {
    vars := []celrun.Variable{{Name: "title", Type: "string"}}
    limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
    checked, err := r.Check(vars, expression, limits)
    if err != nil || len(checked.Issues) != 0 {
        return nil, checked.Issues, err
    }
    value, err := checked.Program.Eval(ctx, map[string]any{"title": title})
    return value, nil, err
}
```

Create the runner with `celrun.New()` and reuse it across calls. A checked `Program` supports concurrent evaluation. Keep the input map and its contents
stable during evaluation.

## Checking

| API | Purpose |
| --- | --- |
| `Variable` | Declares a name and type. Supported spellings are `string`, `int`, `double`, `bool`, `timestamp`, `duration`, `list<string>`, `list<int>`, `list<double>`, `list<dyn>`, `map` (string keys and dynamic values), and `dyn`. |
| `Limits` | Caps expression code points, parser recursion, and nested comprehensions. |
| `Checked` | Holds the program, the full CEL type name, the result kind, the display type, diagnostics, and decoded string literals. |
| `Span` | Uses zero-based, half-open UTF-16 offsets and one-based line and UTF-16 column numbers. |

Syntax, type, limit, and literal validation failures produce issues. Regex patterns, durations, and timestamps supplied as literals are validated at
check time. Diagnostic messages are capped at 512 bytes. Regex patterns are limited to 4,096 bytes and 4,096 estimated instructions, including
bounded repeat expansion. The same limits apply to dynamic patterns during evaluation. Checked programs reuse compiled literal patterns.
Use `ResultKind` to distinguish genuine dynamic types from types whose display spelling falls back to `dyn`.

## Evaluation

| Option | Default | Purpose |
| --- | ---: | --- |
| `WithCostLimit` | 100,000 | Maximum cost per evaluation, including inspection of CEL result collections and copying of lazy concatenated lists. |
| `WithInputLimit` | 65,536 | Aggregate activation size, counting string and byte lengths and container entries. |
| `WithInterruptCheckFrequency` | 100 | Comprehension iterations between context checks. |

Evaluation requires a non-nil context. Preflight checks the entire activation, including unused bindings, before evaluating any expression.
Native input nesting and CEL result traversal are limited to 64 levels. Native inputs that exceed this depth include cyclic inputs. Go callbacks
and custom CEL value adapters are trusted application code and can expose data outside the input size check.

Resource limit overruns and context interruptions match `ErrBudgetExceeded` through `errors.Is`. An interruption also matches the context error.
Use `errors.As` to inspect a `*BudgetExceededError`. Missing variables are evaluation errors when the program reads them.

Results use the CEL value's native representation. Unchanged native lists and maps retain their original representation. CEL-constructed lists
and maps keep CEL-valued elements. When a result contains a lazy concatenation, including a concatenation used as a map key or wrapped in an
optional value, evaluation copies the concatenated elements within the remaining cost budget before returning.
Protobuf message construction is rejected while checking. List, string, and bytes concatenation is rejected when the combined size exceeds the
cost limit, before the values are copied or scanned. Equality, inequality, and `in` apply the same limit to nested list and map traversals.
`contains` is rejected when the product of the string lengths exceeds the cost limit.
