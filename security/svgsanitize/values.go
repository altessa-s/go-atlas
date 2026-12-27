// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"encoding/xml"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	attrStroke            = "stroke"
	attrClipPath          = "clip-path"
	attrTransform         = "transform"
	attrGradientTransform = "gradientTransform"
	tagClipPath           = "clipPath"
	tagStop               = "stop"
	attrPoints            = "points"
	attrFill              = "fill"
	maxNumberChars        = 12
	maxNumberValue        = 1_000_000
	maxDecimalExponent    = 308
	minDecimalExponent    = -324
	maxViewBoxSide        = 10_000
	minViewBoxSide        = 1e-3
	maxMiterLimit         = 100
	// maxStrokeWidth keeps stroke-width * maxMiterLimit within maxNumberValue.
	maxStrokeWidth  = maxViewBoxSide
	maxUnitInterval = 1
	maxPercentage   = 100
	keywordNone     = "none"
	numberPattern   = `[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?`
	pathLetters     = "MmZzLlHhVvCcSsQqTtAa"
)

var (
	numberToken   = regexp.MustCompile(numberPattern)
	numberPrefix  = regexp.MustCompile("^" + numberPattern)
	pathCommands  = regexp.MustCompile("[" + pathLetters + "]")
	idPattern     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	hexColor      = regexp.MustCompile(`^#(?:[0-9A-Fa-f]{3}|[0-9A-Fa-f]{6}|[0-9A-Fa-f]{8})$`)
	aspectPattern = regexp.MustCompile(
		`^(?:defer[ \t\r\n]+)?(?:none|x(?:Min|Mid|Max)Y(?:Min|Mid|Max))(?:[ \t\r\n]+(?:meet|slice))?$`)
)

var attributeOrder = [...]string{
	"id", "viewBox", "preserveAspectRatio", "x", "y", "x1", "y1", "x2", "y2", "cx", "cy", "r", "rx", "ry", "fx", "fy",
	"width", "height", "d", attrPoints, attrTransform,
	attrFill, "fill-opacity", "fill-rule", attrStroke, "stroke-width", "stroke-opacity", "stroke-linecap", "stroke-linejoin",
	"stroke-miterlimit", "stroke-dasharray", "stroke-dashoffset", "opacity", attrClipPath, "clip-rule", "clipPathUnits",
	"offset", "stop-color", "stop-opacity", "gradientUnits", attrGradientTransform, "spreadMethod",
}

func (d *document) keep(name string, attrs []xml.Attr, root bool, f frame) *node {
	n := &node{name: name, attrs: make(map[string]string)}
	if !f.inDefinition && isShape(name) {
		d.drawable = true
	}
	var transformValue, gradientValue string
	sawTransform, sawGradient := false, false
	for _, attr := range attrs {
		if attr.Name.Space == "" && (attr.Name.Local == attrTransform || attr.Name.Local == attrGradientTransform) {
			value := strings.Trim(attr.Value, xmlSpace)
			if attr.Name.Local == attrTransform {
				sawTransform, transformValue = true, value
			} else {
				sawGradient, gradientValue = true, value
			}
			continue
		}
		value := strings.Trim(attr.Value, xmlSpace)
		if attr.Name.Space != "" || !keepAttribute(n, attr.Name.Local, value, root, f) {
			d.report.RemovedAttributes++
			continue
		}
		if attr.Name.Local == "id" {
			if d.ids[value] != nil {
				d.report.RemovedAttributes++
				continue
			}
			d.ids[value] = n
		}
		n.attrs[attr.Name.Local] = value
	}
	d.keepTransforms(n, transformValue, sawTransform, gradientValue, sawGradient, root, f)
	return n
}

// gradientTransform is composed with the element's own transform so the two
// lists cannot overflow together when each list is legal on its own.
func (d *document) keepTransforms(n *node, transformValue string, sawTransform bool, gradientValue string, sawGradient, root bool, f frame) {
	if sawTransform {
		if keepAttribute(n, attrTransform, transformValue, root, f) {
			n.attrs[attrTransform] = transformValue
		} else {
			d.report.RemovedAttributes++
		}
	}
	if !sawGradient {
		return
	}
	gradientFrame := f
	if local, ok := parseTransform(n.attrs[attrTransform]); ok {
		if composed, ok := f.inherited().compose(local); ok {
			gradientFrame.ctm = composed.matrix
			gradientFrame.hasCTM = true
			gradientFrame.amp = composed.amp
			gradientFrame.translation = composed.translation
		}
	}
	if keepAttribute(n, attrGradientTransform, gradientValue, root, gradientFrame) {
		n.attrs[attrGradientTransform] = gradientValue
		return
	}
	d.report.RemovedAttributes++
}

func keepAttribute(n *node, name, value string, root bool, f frame) bool {
	switch name {
	case "id":
		return idPattern.MatchString(value) && (isGradient(n.name) || n.name == tagClipPath)
	case "viewBox":
		v, ok := numberList(value)
		return ok && len(v) == 4 && v[2] >= minViewBoxSide && v[2] <= maxViewBoxSide && v[3] >= minViewBoxSide && v[3] <= maxViewBoxSide
	case "preserveAspectRatio":
		return aspectPattern.MatchString(value)
	case attrFill, attrStroke:
		return validColor(value) || (!f.inClip && !isGradient(n.name) && n.name != tagStop && reference(value) != "")
	case "stop-color":
		return validColor(value)
	case attrClipPath:
		return !f.inClip && !isGradient(n.name) && n.name != tagStop && (value == keywordNone || reference(value) != "")
	case "d":
		_, ok := pathMetrics(value)
		return ok
	case attrPoints:
		return validPoints(value)
	case attrTransform, attrGradientTransform:
		return acceptTransform(value, f.inherited())
	case "stroke-dasharray":
		// Dash counts depend on geometry and inherited values.
		return value == keywordNone
	default:
		if ok, matched := validPresentation(name, value, root); matched {
			return ok
		}
		return validKeyword(name, value)
	}
}

func validPresentation(name, value string, root bool) (bool, bool) {
	switch name {
	case "width", "height":
		return !root && validNonNegativeMeasure(value), true
	case "r", "rx", "ry":
		return validNonNegativeMeasure(value), true
	case "stroke-width":
		return validStrokeWidth(value), true
	case "x", "y", "x1", "y1", "x2", "y2", "cx", "cy", "fx", "fy", "stroke-dashoffset":
		return validCoordinate(value), true
	case "fill-opacity", "stroke-opacity", "opacity", "stop-opacity", "offset":
		return validUnitInterval(value), true
	case "stroke-miterlimit":
		return validMiterLimit(value), true
	default:
		return false, false
	}
}

func validKeyword(name, value string) bool {
	switch name {
	case "fill-rule", "clip-rule":
		return value == "nonzero" || value == "evenodd"
	case "stroke-linecap":
		return value == "butt" || value == "round" || value == "square"
	case "stroke-linejoin":
		return value == "miter" || value == "round" || value == "bevel" || value == "miter-clip" || value == "arcs"
	case "clipPathUnits", "gradientUnits":
		return value == "userSpaceOnUse" || value == "objectBoundingBox"
	case "spreadMethod":
		return value == "pad" || value == "reflect" || value == "repeat"
	default:
		return false
	}
}

func reference(value string) string {
	fragment, ok := strings.CutPrefix(value, "url(#")
	if !ok {
		return ""
	}
	fragment, ok = strings.CutSuffix(fragment, ")")
	if ok && idPattern.MatchString(fragment) {
		return fragment
	}
	return ""
}

func validColor(value string) bool {
	if hexColor.MatchString(value) || namedColor(value) {
		return true
	}
	name, args, ok := strings.Cut(value, "(")
	if !ok || (name != "rgb" && name != "rgba") {
		return false
	}
	args, ok = strings.CutSuffix(args, ")")
	if !ok {
		return false
	}
	values, ok := numberList(args)
	return ok && ((name == "rgb" && len(values) == 3) || (name == "rgba" && len(values) == 4))
}

func namedColor(value string) bool {
	folded, ok := asciiLower(value)
	if !ok {
		return false
	}
	_, ok = cssColors[folded]
	return ok
}

// asciiLower maps A-Z to a-z. A non-ASCII byte is rejected so Unicode case
// mapping cannot treat U+212A (Kelvin sign) as 'k' or U+0130 as 'i'.
func asciiLower(value string) (string, bool) {
	folded := make([]byte, len(value))
	for i := range len(value) {
		c := value[i]
		if c >= utf8.RuneSelf {
			return "", false
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		folded[i] = c
	}
	return string(folded), true
}

// cssColors is the CSS Color Level 4 named colors plus the SVG paint keywords
// none and currentColor. CSS2 system colors are intentionally absent.
var cssColors = map[string]struct{}{
	"aliceblue": {}, "antiquewhite": {}, "aqua": {}, "aquamarine": {}, "azure": {},
	"beige": {}, "bisque": {}, "black": {}, "blanchedalmond": {}, "blue": {},
	"blueviolet": {}, "brown": {}, "burlywood": {}, "cadetblue": {}, "chartreuse": {},
	"chocolate": {}, "coral": {}, "cornflowerblue": {}, "cornsilk": {}, "crimson": {},
	"currentcolor": {}, "cyan": {}, "darkblue": {}, "darkcyan": {}, "darkgoldenrod": {},
	"darkgray": {}, "darkgreen": {}, "darkgrey": {}, "darkkhaki": {}, "darkmagenta": {},
	"darkolivegreen": {}, "darkorange": {}, "darkorchid": {}, "darkred": {}, "darksalmon": {},
	"darkseagreen": {}, "darkslateblue": {}, "darkslategray": {}, "darkslategrey": {}, "darkturquoise": {},
	"darkviolet": {}, "deeppink": {}, "deepskyblue": {}, "dimgray": {}, "dimgrey": {},
	"dodgerblue": {}, "firebrick": {}, "floralwhite": {}, "forestgreen": {}, "fuchsia": {},
	"gainsboro": {}, "ghostwhite": {}, "gold": {}, "goldenrod": {}, "gray": {},
	"green": {}, "greenyellow": {}, "grey": {}, "honeydew": {}, "hotpink": {},
	"indianred": {}, "indigo": {}, "ivory": {}, "khaki": {}, "lavender": {},
	"lavenderblush": {}, "lemonchiffon": {}, "lightblue": {}, "lightcoral": {}, "lightcyan": {},
	"lightgoldenrodyellow": {}, "lightgray": {}, "lightgreen": {}, "lightgrey": {}, "lightpink": {},
	"lightsalmon": {}, "lightseagreen": {}, "lightskyblue": {}, "lightslategray": {}, "lightslategrey": {},
	"lightsteelblue": {}, "lightyellow": {}, "lime": {}, "limegreen": {}, "linen": {},
	"magenta": {}, "maroon": {}, "mediumaquamarine": {}, "mediumblue": {}, "mediumorchid": {},
	"mediumpurple": {}, "mediumseagreen": {}, "mediumslateblue": {}, "mediumspringgreen": {}, "mediumturquoise": {},
	"mediumvioletred": {}, "midnightblue": {}, "mintcream": {}, "mistyrose": {}, "moccasin": {},
	"navajowhite": {}, "navy": {}, keywordNone: {}, "oldlace": {}, "olive": {},
	"olivedrab": {}, "orange": {}, "orangered": {}, "orchid": {}, "palegoldenrod": {},
	"palegreen": {}, "paleturquoise": {}, "palevioletred": {}, "papayawhip": {}, "peachpuff": {},
	"peru": {}, "pink": {}, "plum": {}, "powderblue": {}, "purple": {},
	"rebeccapurple": {}, "red": {}, "rosybrown": {}, "royalblue": {}, "saddlebrown": {},
	"salmon": {}, "sandybrown": {}, "seagreen": {}, "seashell": {}, "sienna": {},
	"silver": {}, "skyblue": {}, "slateblue": {}, "slategray": {}, "slategrey": {},
	"snow": {}, "springgreen": {}, "steelblue": {}, "tan": {}, "teal": {},
	"thistle": {}, "tomato": {}, "transparent": {}, "turquoise": {}, "violet": {},
	"wheat": {}, "white": {}, "whitesmoke": {}, "yellow": {}, "yellowgreen": {},
}

// pathMetrics bounds the explicit commands and the implicit commands formed
// by repeating a command's arguments. Invalid data still consumes the budget.
// The first command must be a moveto, and every command must consume a whole
// number of argument groups. Numbers before the first command, after a
// closepath, or inside a broken arc are counted too.
func pathMetrics(value string) (int, bool) {
	spans := pathCommands.FindAllStringIndex(value, -1)
	if len(spans) == 0 {
		count, _ := pathArguments(0, value)
		return count, false
	}
	var command byte
	start, items, valid := 0, 0, value != ""
	for i, span := range spans {
		count, ok := pathArguments(command, value[start:span[0]])
		items += count
		valid = valid && ok
		if i == 0 && value[span[0]] != 'M' && value[span[0]] != 'm' {
			valid = false
		}
		command, start = value[span[0]], span[1]
	}
	count, ok := pathArguments(command, value[start:])
	return items + count, valid && ok
}

func pathArguments(command byte, value string) (int, bool) {
	if command == 'A' || command == 'a' {
		rest, arcs, bounded := countArcs(value)
		if rest == "" {
			if arcs == 0 {
				return 1, false
			}
			return arcs, bounded
		}
		// A broken arc still spends the geometry budget on every token.
		extra := len(numberToken.FindAllStringIndex(rest, -1))
		if extra == 0 {
			extra = 1
		}
		return arcs + extra, false
	}
	start, arguments := 0, 0
	valid := true
	for _, span := range numberToken.FindAllStringIndex(value, -1) {
		_, ok := boundedNumber(value[span[0]:span[1]])
		valid = valid && ok && strings.Trim(value[start:span[0]], xmlSpace+",") == ""
		start = span[1]
		arguments++
	}
	valid = valid && strings.Trim(value[start:], xmlSpace+",") == ""
	segments, exact := pathSegments(command, arguments)
	if command == 0 && strings.Trim(value, xmlSpace) != "" && segments == 0 {
		return 1, false
	}
	return segments, valid && exact
}

func countArcs(value string) (rest string, count int, valid bool) {
	valid = true
	for {
		value = strings.TrimLeft(value, xmlSpace+",")
		if value == "" {
			return "", count, valid
		}
		rest, bounded, ok := scanArc(value)
		if !ok {
			return value, count, valid
		}
		valid = valid && bounded
		count++
		value = rest
	}
}

// Arc flags are single digits. In compact path syntax they may touch each
// other and the following coordinate, so a generic numeric token is too broad.
const arcSize = 7

func scanArc(value string) (rest string, bounded, complete bool) {
	bounded = true
	for i := range arcSize {
		value = strings.TrimLeft(value, xmlSpace+",")
		if value == "" {
			return "", false, false
		}
		if i == 3 || i == 4 {
			if value[0] != '0' && value[0] != '1' {
				return "", false, false
			}
			value = value[1:]
			continue
		}
		token := numberPrefix.FindString(value)
		if token == "" {
			return "", false, false
		}
		_, ok := boundedNumber(token)
		bounded = bounded && ok
		value = value[len(token):]
	}
	return value, bounded, true
}

func pathSegments(command byte, arguments int) (int, bool) {
	var arity int
	switch command {
	case 'M', 'm', 'L', 'l', 'T', 't':
		arity = 2
	case 'S', 's', 'Q', 'q':
		arity = 4
	case 'C', 'c':
		arity = 6
	case 'A', 'a':
		arity = arcSize
	case 'H', 'h', 'V', 'v':
		arity = 1
	case 'Z', 'z':
		if arguments == 0 {
			return 1, true
		}
		return arguments, false
	case 0:
		if arguments == 0 {
			return 0, true
		}
		return arguments, false
	default:
		if arguments == 0 {
			return 1, false
		}
		return arguments, false
	}
	if arguments == 0 || arguments%arity != 0 {
		return max(1, (arguments+arity-1)/arity), false
	}
	return arguments / arity, true
}

func validPoints(value string) bool {
	numbers, ok := numberList(value)
	return ok && len(numbers) >= dimensions && len(numbers)%dimensions == 0
}

func validCoordinate(value string) bool {
	return validMeasure(value, -maxNumberValue, maxNumberValue)
}

func validNonNegativeMeasure(value string) bool {
	return validMeasure(value, 0, maxNumberValue)
}

func validStrokeWidth(value string) bool {
	return validMeasure(value, 0, maxStrokeWidth)
}

func validMeasure(value string, low, high float64) bool {
	token := value
	percent := false
	if t, ok := strings.CutSuffix(value, "%"); ok {
		token, percent = t, true
	} else if t, ok := strings.CutSuffix(value, "px"); ok {
		token = t
	}
	if numberPrefix.FindString(token) != token {
		return false
	}
	n, ok := boundedNumber(token)
	if !ok {
		return false
	}
	if percent {
		// Resolve against the largest legal viewBox side, not the raw percentage.
		low, high = percentLimit(low), percentLimit(high)
	}
	return n >= low && n <= high
}

// percentLimit converts a user-unit ceiling into the percentage that reaches
// it on a viewBox side of maxViewBoxSide.
func percentLimit(bound float64) float64 {
	return bound * maxPercentage / maxViewBoxSide
}

func validUnitInterval(value string) bool {
	token := value
	percent := false
	if t, ok := strings.CutSuffix(value, "%"); ok {
		token, percent = t, true
	}
	if numberPrefix.FindString(token) != token {
		return false
	}
	n, ok := boundedNumber(token)
	if !ok {
		return false
	}
	if percent {
		return n >= 0 && n <= maxPercentage
	}
	return n >= 0 && n <= maxUnitInterval
}

func validMiterLimit(value string) bool {
	if numberPrefix.FindString(value) != value {
		return false
	}
	n, ok := boundedNumber(value)
	return ok && n >= 1 && n <= maxMiterLimit
}

func boundedNumber(value string) (float64, bool) {
	if len(value) == 0 || len(value) > maxNumberChars {
		return 0, false
	}
	if marker := strings.IndexAny(value, "eE"); marker >= 0 {
		exponent, err := strconv.Atoi(value[marker+1:])
		if err != nil || exponent < minDecimalExponent || exponent > maxDecimalExponent {
			return 0, false
		}
	}
	n, err := strconv.ParseFloat(value, 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && math.Abs(n) <= maxNumberValue
}

func numberList(value string) ([]float64, bool) {
	value = strings.Trim(value, xmlSpace)
	var numbers []float64
	for {
		token := numberPrefix.FindString(value)
		n, ok := boundedNumber(token)
		if !ok {
			return nil, false
		}
		numbers = append(numbers, n)
		rest := value[len(token):]
		if rest == "" {
			return numbers, true
		}
		value, ok = afterSeparator(rest)
		if !ok {
			return nil, false
		}
	}
}

func afterSeparator(value string) (string, bool) {
	rest := strings.TrimLeft(value, xmlSpace)
	if tail, ok := strings.CutPrefix(rest, ","); ok {
		return strings.TrimLeft(tail, xmlSpace), true
	}
	return rest, len(rest) < len(value)
}
