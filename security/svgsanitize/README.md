# svgsanitize

```go
import "github.com/altessa-s/go-atlas/security/svgsanitize"
```

`Sanitize` filters UTF-8 SVG to a restricted drawing vocabulary and returns a new XML document and a report of removed elements and attributes.
`Verify` applies the same rules and requires the supplied bytes to match the result exactly.

## Usage

```go
clean, report, err := svgsanitize.Sanitize(src, svgsanitize.Limits{})
if err != nil {
    return err
}
// Store or serve clean.
```

| Limit | Default or ceiling |
|---|---|
| Input and output bytes | 512 KiB by default. Set `Limits.MaxBytes` to change it. |
| Elements | 5,000. Set `Limits.MaxElements` to a smaller value to tighten it. |
| XML depth and attribute length | 32 levels and 64 KiB per value. |
| Geometry | 20,000 path commands and polygon points in aggregate and 256 KiB of `d` and `points` data. Path data must start with a moveto. Each command must use a whole number of argument groups, and a closepath takes none. Numbers that break that grammar still count toward the budget. Polygon and polyline points come in pairs. |
| Definitions | 64 gradients, 32 stops per gradient, and 64 clip paths. |

The root requires a finite `viewBox` whose width and height are at least 0.001 and at most 10000. A transform list contains at most 16 functions.
The affine product of that list, including ancestor `transform` attributes, must stay finite, and every coefficient must stay within ±1,000,000.
Each function also adds an amplification of at least 1, an upper bound on its linear expansion, and a translation length.
Amplification multiplies. Translation length accumulates after that amplification magnifies it. A zero or tiny scale does not reduce either budget, in one list or through ancestor transforms, so a leading `scale(0)` cannot hide a later expansion.
`gradientTransform` joins the same product and the same budgets. Singular skews (an odd multiple of 90 degrees, and angles whose tangent exceeds that ceiling) are removed.
`pattern` and `use` are discarded, so `patternTransform` and `use` references are not a second transform channel.
Stroke width is non-negative and at most 10000. A percentage is resolved against the maximum viewBox side: stroke-width percentages are at most 100%, and other lengths and coordinates are at most 10000% in absolute value. `px` is one user unit.
`stroke-miterlimit` is a unitless number from 1 to 100.
Paint is a CSS color keyword, `none`, `currentColor`, or `transparent` (ASCII case-insensitive; a non-ASCII letter is not a match), or `#rgb` / `#rrggbb` / `#rrggbbaa`, or `rgb()` / `rgba()`.
Opacity and gradient offsets are a unitless number from 0 to 1 or a percentage from 0% to 100%. Width, height, and radii are non-negative.
Coordinates may be negative. `id` is kept only on gradients and clip paths, then rewritten to `atlas-svg-N` in document order, and `url(#...)` references are rewritten to match.
Shapes, groups, definitions, gradients and clip paths can survive filtering.
Scripts, styling, text, and foreign content are discarded. Paint and clip references must point to retained definitions of the appropriate kind
in the same document. A clip path, including the shapes drawn inside it, cannot reference a paint server. Dash patterns are discarded because the geometry budget
does not bound the number of rendered dashes. Errors are matchable with `errors.Is`.
