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
- **O(1) size lookup and no-scan-to-measure rule**: preflight input checking records `S(v)` for variable-width native slices and native maps. Protobuf values are not accepted as variables; CEL protobuf values (a trusted top-level `ref.Val`) are sized on use by the scanner. Fixed-width native scalar slices (named or unnamed) and fixed-width scalar arrays/maps compute `S(v)` in O(1) from their length. CEL constructors and list `+` propagate `S(result)` using O(1) child sizes. When a lazy or custom adapter misses O(1) lookup, `sizeScanner` checks O(1) container `Size()` (`n > remaining` for lists, `2*n > remaining` for maps) BEFORE calling `Fold`, `Iterator`, or `Get`, deducts every traversal step directly from `CostTracker`, and memoizes both the wrapper and underlying native identity.
- **Executable stdlib and planner coverage**: `TestStdlibAccountingCoverage` and `TestPlannerPathCoverage` in [accounting_test.go](accounting_test.go), and `TestInputKindAdmission` in [round6_test.go](round6_test.go) verify every function overload, macro, AST construct, planner attribute/qualifier form (including leading-dot disambiguation), and input adaptation path.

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
| Map index `m[k]`, `.m[k]`, `.m[expr]`, field select `m.f`, `.m.f`, `has(m.f)`, `has(.m.f)` | `len(key)` for string qualifiers before lookup/hashing (+`1` when `ExecutionFrame` was unwrapped by disambiguation)/target | `aggregate.go` (`boundedAttr`, `chargingAttr`, `boundedConstQual`, `boundedAttrQual`, `boundedQual`) | Yes |
| Comprehensions (`all`, `exists`, `exists_one`, `map`, `filter`) | Per-iteration `CostTracker` + `InterruptCheckFrequency`; mutable list accumulators via `addBoundedLists` | `runner.go`, `aggregate.go` | Yes |
| Fallback deep scan (`sizeScanner`) | O(1) `Size()` pre-check (`n` / `2*n > remaining`) before `Fold`/`Iterator`/`Get`; `1` work per visited node | `aggregate.go` (`evalSizes.deepSize`, `sizeScanner`) | Yes |
| Result materialization (`normalizeResult`) | `len(list)` / `len(entries)` / `len(concatList)` deducted from remaining budget before cloning/copying | `program.go` (`resultBudget`) | Yes |
| Protobuf message construction (`T{...}`) | Disabled at check time (`protoConstructorValidator`) and guarded at runtime (`boundedObjectProvider`) | `proto.go` | N/A (Disabled) |

#### Accepted input kinds

Variable values are admitted from a **closed world**; every other kind is rejected
before evaluation with `ErrUnsupportedInput` (`input.go`, `TestInputKindAdmission`).
cel-go adapts a native value lazily and re-adapts it on every access, so a kind whose
adaptation is proportional to its size, whose size the preflight cannot see, or that
hides a CEL value inside a native container must never reach evaluation. Add a kind only
together with its size accounting.

| Accepted | Size charge | Note |
| --- | --- | --- |
| `nil`, `bool`, integers, floats, `time.Time`, `time.Duration` | `1` | |
| `string` | `max(1, len)` | |
| `[]byte`, `[N]byte` and any slice or array whose element type is exactly `byte` | `max(1, len)` | one CEL bytes value; other byte-like element types (a defined `uint8` type) are ordinary lists |
| slices, arrays and maps of accepted values | `S(v)`, see the size definition above | map keys: string, integer or bool; an array must not exceed 1024 bytes |
| `interface{}` holding an accepted value | as the value | |
| a CEL value (`ref.Val`) | `1`, scanned on use | **top-level variable only**; **trusted**, see below |
| a lazy `func() any` / `func() ref.Val` | walked once on first read | **top-level variable only**; the result follows the same rules |

The decision is made from the **type's capabilities, not its Kind**: a predeclared or
unnamed type is accepted; a defined type is accepted only if neither it nor its pointer
type has exported methods (an unexported method cannot satisfy an interface of another package); a type with exported methods may implement an interface the adapter treats
specially: `ref.Val`, `proto.Message`, `protoreflect` values, `json.Number`, ... The
check runs before any element is read, so a rejected container is neither iterated nor
copied, and a recursive type (`type Tree []Tree`) is accepted by shape while the walk
over a value bounds its depth.

Rejected: pointers (the adapter reads `*time.Duration` and `*time.Time` differently from
the values), structs (and so struct fields), protobuf and `protoreflect` values,
`json.RawMessage`, `json.Number`, arrays over 1024 bytes, defined types with exported methods (on the value or its pointer type),
channels, other functions, complex numbers, and a CEL value nested in a container (its
size would be cached as one).

A lazy value is walked once per evaluation, counting nodes against 2^20 (a map entry counts
its key and its value; a string, byte or scalar slice costs nothing beyond the slot its
container already paid for). A value that is rejected makes the whole evaluation fail,
even when the expression would have absorbed the error (`x || true`), with
`ErrUnsupportedInput` for a kind outside the closed world (including a callback that
returns another callback) and with `ErrBudgetExceeded` when the walk limit or the depth
limit is exhausted (a TYPE nested past the depth limit is rejected with `ErrUnsupportedInput`, because it is judged before any value is read). After the first rejection no further callback runs. The lazy variable
itself must be exactly `func() any` or `func() ref.Val`: a defined function type or a nil
function is rejected. A slice or array whose element type is exactly `byte` is one CEL bytes value,
whatever the type is called; other byte-like element types are ordinary lists. The
type of a value is inspected to the same depth limit as the value, so an empty slice of a
deeply nested type is rejected too.

**Trust boundary.** A top-level `ref.Val`, the value a lazy `func() ref.Val` returns and a `ref.Val` returned by a `func() any`
come from the application's own adapter and are trusted: the application owns the
adaptation work of whatever such a value wraps (for example a CEL list built over raw
JSON). Callbacks are application code and are trusted not to modify the bindings (or anything reachable from them) during `Eval`; only the top-level map is snapshotted. Go iterates a map by scanning its backing storage, so a caller's map with a huge capacity and few entries costs the time of that scan (not allocation, and nothing is charged for it); size the map you pass. celrun accounts for the size of CEL collections when they are scanned, not for
the native values behind an adapter it did not construct.
