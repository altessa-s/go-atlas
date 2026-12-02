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
check time. Use `ResultKind` to distinguish genuine dynamic types from types whose display spelling falls back to `dyn`.

## Evaluation

| Option | Default | Purpose |
| --- | ---: | --- |
| `WithCostLimit` | 100,000 | Maximum cost per evaluation, including one unit per list element or map entry in the result. |
| `WithInterruptCheckFrequency` | 100 | Comprehension iterations between context checks. |

Evaluation returns native Go scalars, slices, and maps with string keys. Lists of strings, integers, or doubles use typed slices when the checked
type specifies those elements. Other lists use `[]any`, and CEL null becomes `nil`.

Both cost overruns and context interruptions match `ErrBudgetExceeded` through `errors.Is`. An interruption also matches the context error.
Use `errors.As` to inspect a `*BudgetExceededError`. Missing variables are evaluation errors when the program reads them.
