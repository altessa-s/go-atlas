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
Protobuf message construction is rejected while checking.

### Size and cost accounting

All aggregate, string, regex, constructor, qualifier, and timezone operations share a single per-evaluation cost budget enforced before the operation runs:

- **Unified size `S(v) >= 1`**: scalars, empty strings, empty bytes, and empty containers each cost at least `1`; non-empty strings and bytes cost their byte length; lists cost `1 + sum(S(elem))`; maps cost `1 + sum(S(key) + S(val))`; protobuf messages cost `1 + len(unknown) + sum(S(field))`.
- **O(1) size lookup and no-scan-to-measure rule**: preflight input checking records `S(v)` for variable-width native slices, native maps, and all nested protobuf messages (`*structpb.Struct`, `*structpb.ListValue`, etc.). Fixed-width native scalar slices (named or unnamed) and fixed-width scalar arrays/maps compute `S(v)` in O(1) from their length. CEL constructors and list `+` propagate `S(result)` using O(1) child sizes. When a lazy or custom adapter misses O(1) lookup, `sizeScanner` checks O(1) container `Size()` (`n > remaining` for lists, `2*n > remaining` for maps) BEFORE calling `Fold`, `Iterator`, or `Get`, deducts every traversal step directly from `CostTracker`, and memoizes both the wrapper and underlying native identity.
- **Executable stdlib and planner coverage**: `TestStdlibAccountingCoverage`, `TestInputAdaptationAccounting`, and `TestPlannerPathCoverage` in [accounting_test.go](accounting_test.go) verify every function overload, macro, AST construct, planner attribute/qualifier form (including leading-dot disambiguation), and input adaptation path.

| Operator / Construct | Work Unit | Where Charged | Charge Precedes Work |
| --- | --- | --- | --- |
| `&&`, `\|\|`, `?:` | `1` per evaluated logical term (short-circuiting preserved); `1` per conditional branch dispatch | `aggregate.go` (`boundedLogical`, `boundedAttr` / `chargingAttr`) | Yes |
| `==`, `!=` | `max(1, len(s))` (same-length string/bytes), `max(S(lhs), S(rhs))` (lists/maps/protos), `1 + inner` (optionals), `1` (mismatch/scalars without materializing lazy concatenations) | `aggregate.go` (`boundedEqual` -> `equalCost`, `evalBoundedEqual`) | Yes |
| `+` (string, bytes) | `max(1, len(lhs) + len(rhs))` | `aggregate.go` (`boundedAdd`) | Yes |
| `+` (list) | `1` (immutable `concatList`) or `max(1, len(rhs))` (mutable comprehension accumulator), plus O(1) `S(result)` propagation | `aggregate.go` (`addBoundedLists`) | Yes |
| `<`, `<=`, `>`, `>=` | `max(1, min(len(lhs), len(rhs)))` for strings/bytes; `1` for scalars (trait check precedes NaN) | `aggregate.go` (`boundedCompare`) | Yes |
| `in` (`traits.Lister`) | `S(haystack)` for scalar/string/bytes needles; `max(S(haystack), n * S(needle))` for composite needles | `aggregate.go` (`boundedIn`) | Yes |
| `in` (`traits.Mapper`) | `S(needle)` (O(1) hash lookup; never scans map) | `aggregate.go` (`boundedIn`) | Yes |
| `contains` | `1` when `len(sub) == 0 \|\| len(sub) > len(text)`; else `max(len(text)+len(sub), ceil(n*m/100))` | `aggregate.go` (`boundedContains`) | Yes |
| `startsWith`, `endsWith` | `len(affix)` when `0 < len(affix) <= len(text)`; else `1` | `aggregate.go` (`boundedAffix`) | Yes |
| `matches` (literal) | Pre-checked and compiled at `Check`; runtime charges `max(1, len(input), celCost(patWork))` | `regex.go` (`planMatches`, `checkRegex`) | Yes |
| `matches` (dynamic) | `len(pat)` before `syntax.Parse`; repeat-expanded `compileRem + matchCost` before `regexp.Compile` | `regex.go` (`planMatches`, `checkRegex`) | Yes |
| `size` (string) | `max(1, len(s))` before UTF-8 rune count; `1` for bytes/list/map | `aggregate.go` (`boundedSize`) | Yes |
| `bytes(s)`, `string(b)`, `bool/int/uint/double/duration/timestamp(s)` | `1` for identity `string(s)` / `bytes(b)`, `bool(s)` (rejecting `len(s) > 5` before `strconv.ParseBool`), and scalar sources; `max(1, len(v))` for other string/bytes parsing or UTF-8 validation | `aggregate.go` (`boundedConvert`) | Yes |
| `getFullYear(tz)` .. `getMilliseconds(tz)` | `max(1, len(tz))`, plus `500` (`timezoneLoadCost`) before `time.LoadLocation` for non-UTC/Local names | `aggregate.go` (`boundedTimestampWithTz`) | Yes |
| List literal `[...]` | `max(10, len(elems))` before element allocation/evaluation; O(1) `S(result)` from `peekDeepSize` | `aggregate.go` (`boundedList`) | Yes |
| Map literal `{...}` | `max(30, entries)` before allocation/evaluation, plus `len(key)` per string key before map insert | `aggregate.go` (`boundedMap`) | Yes |
| Map index `m[k]`, `.m[k]`, `.m[expr]`, field select `m.f`, `.m.f`, `has(m.f)`, `has(.m.f)` | `len(key)` for string qualifiers before lookup/hashing (+`1` when `ExecutionFrame` was unwrapped by disambiguation), plus `chargeAdaptation` on resolved qualifier/target | `aggregate.go` (`boundedAttr`, `chargingAttr`, `boundedConstQual`, `boundedAttrQual`, `boundedQual`) | Yes |
| Comprehensions (`all`, `exists`, `exists_one`, `map`, `filter`) | Per-iteration `CostTracker` + `InterruptCheckFrequency`; mutable list accumulators via `addBoundedLists` | `runner.go`, `aggregate.go` | Yes |
| Fallback deep scan (`sizeScanner`) | O(1) `Size()` pre-check (`n` / `2*n > remaining`) before `Fold`/`Iterator`/`Get`; `1` work per visited node; `chargeAdaptation` per raw entry | `aggregate.go` (`evalSizes.deepSize`, `sizeScanner`) | Yes |
| Result materialization (`normalizeResult`) | `len(list)` / `len(entries)` / `len(concatList)` deducted from remaining budget before cloning/copying | `program.go` (`resultBudget`) | Yes |
| Protobuf message construction (`T{...}`) | Disabled at check time (`protoConstructorValidator`) and guarded at runtime (`boundedObjectProvider`) | `proto.go` | N/A (Disabled) |

#### Input adaptation accounting

| Input Kind | Adapter Work | Preflight Charge | Eval Adaptation Charge | Where Charged |
| --- | --- | --- | --- | --- |
| `nil` / Go scalars (`bool`, `int*`, `uint*`, `float*`, `time.Time`, `time.Duration`) | O(1) value wrap | `1` | `0` (fast-path O(1)) | `input.go` + `EvalAttribute` |
| `string` / `[]byte` | O(1) header wrap | `max(1, len(v))` | `0` (fast-path O(1)) | `input.go` + `EvalAttribute` |
| `json.RawMessage` | O(`len(raw)`) `json.Unmarshal` | `len(raw)` | `0` top level (adapted once); rejected when nested | `input.go` preflight + `boundary.go` (`adaptTopLevel`) |
| `json.Number` | O(`len(num)`) decimal/int parse | `len(num)` | `0` top level (adapted once); rejected when nested | `input.go` preflight + `boundary.go` (`adaptTopLevel`) |
| `[N]byte` (fixed byte array, `N` > 256) | O(`N`) copy via `reflect.New` | `N` | `0` top level (adapted once); rejected when nested | `input.go` preflight + `boundary.go` (`adaptTopLevel`) |
| Native non-byte slices / arrays / maps | O(1) wrapper (lazy element adapt) | `1 + len + child sum` | `0` at root; per-elem on access/scan | `input.go` + `qual` / `sizeScanner` |
| `*anypb.Any` | O(`len(value)`) `UnmarshalNew`; an `Any` around an `Any` is rejected | `1 + len(type_url) + len(value)` | `0` top level (adapted once); rejected when nested | `input.go` preflight + `boundary.go` (`adaptTopLevel`) |
| `*dynamicpb.Message` (well-known type) | O(`S(msg)`) `pb.Merge` unwrap | `S(msg)` in `ptrSizes` | `0` top level (adapted once); rejected when nested | `input.go` preflight + `boundary.go` (`adaptTopLevel`) |
| Other `proto.Message` / `protoreflect` | O(1) `protoObj` / `ProtoList` / `ProtoMap` wrap | `S(msg)` in `ptrSizes` | `0` at wrap; `S(field)` on equal/scan | `input.go` + `boundedEqual` / `sizeScanner` |
| Lazy `func()` / custom `ref.Val` adapter | Callback or O(1) `ref.Val` | `1` (trusted adapter) | `chargeAdaptation` on return + `sizeScanner` on uncached containers | `aggregate.go` (`evalActivation`, `chargeAdaptation`, `sizeScanner`) |

Values of the five expensive kinds above (`json.RawMessage`, `json.Number`, byte arrays
longer than 256 bytes, `*anypb.Any`, `*dynamicpb.Message`) follow two rules
([boundary.go](boundary.go)):

- **Top-level variable**: the preflight proves the size is within the input limit and
  the value is adapted **once**, before evaluation. Evaluation reads a ready CEL value
  and re-adapts nothing, so the work is bounded by the **input limit**, not the cost
  limit, and is not repeated per access.
- **Inside any container** (slice, array, map value or key, struct field): rejected by
  the preflight with `ErrBudgetExceeded`, because the container would adapt it again on
  every access. Decode such data to plain Go values or to a CEL value before binding it.

An `Any` whose payload is itself an `Any` is rejected by message descriptor and by the
last segment of `type_url`, so the generated, dynamic, protoreflect and bare-name forms
are all covered. A lazy `func()` variable is checked by the same rules once, when it is
first resolved (walk limited to 2^20 nodes); a top-level expensive lazy value keeps the
evaluation-time charge in the last row, and a custom `ref.Val` adapter is trusted.