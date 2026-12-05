// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/stdlib"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

type costClass uint8

const (
	costO1 costClass = iota
	costProportional
	costDisabled
)

type overloadKey struct {
	fn       string
	overload string
}

type overloadAccount struct {
	fn                 string
	overload           string
	class              costClass
	workUnit           string
	whereCharged       string
	chargePrecedesWork bool
}

// stdlibAccountingTable enumerates every function overload in cel-go's standard library.
// Any overload added by a future cel-go upgrade fails TestStdlibAccountingCoverage until classified.
var stdlibAccountingTable = []overloadAccount{
	// Logical and conditional operators (special-cased in interpreter).
	{operators.Conditional, overloads.Conditional, costO1, "1 branch dispatch", "boundedAttr / chargingAttr", true},
	{operators.LogicalAnd, overloads.LogicalAnd, costO1, "1 per evaluated term", "boundedLogical", true},
	{operators.LogicalOr, overloads.LogicalOr, costO1, "1 per evaluated term", "boundedLogical", true},
	{operators.LogicalNot, overloads.LogicalNot, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{operators.NotStrictlyFalse, overloads.NotStrictlyFalse, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{operators.OldNotStrictlyFalse, operators.OldNotStrictlyFalse, costO1, "1 (deprecated decl disabled)", "cel-go CostTracker.EvalUnary", true},

	// Equality and inequality.
	{operators.Equals, overloads.Equals, costProportional, "min/max S(lhs), S(rhs) (incl. proto)", "boundedEqual -> equalCost", true},
	{operators.NotEquals, overloads.NotEquals, costProportional, "min/max S(lhs), S(rhs) (incl. proto)", "boundedEqual -> equalCost", true},

	// Addition and concatenation.
	{operators.Add, overloads.AddBytes, costProportional, "max(1, len(lhs)+len(rhs))", "boundedAdd", true},
	{operators.Add, overloads.AddString, costProportional, "max(1, len(lhs)+len(rhs))", "boundedAdd", true},
	{operators.Add, overloads.AddList, costProportional, "1 immutable / len(rhs) mutable + O(1) S(res)", "boundedAdd -> addBoundedLists", true},
	{operators.Add, overloads.AddDouble, costO1, "1", "boundedAdd", true},
	{operators.Add, overloads.AddDurationDuration, costO1, "1", "boundedAdd", true},
	{operators.Add, overloads.AddDurationTimestamp, costO1, "1", "boundedAdd", true},
	{operators.Add, overloads.AddTimestampDuration, costO1, "1", "boundedAdd", true},
	{operators.Add, overloads.AddInt64, costO1, "1", "boundedAdd", true},
	{operators.Add, overloads.AddUint64, costO1, "1", "boundedAdd", true},

	// Scalar arithmetic.
	{operators.Divide, overloads.DivideDouble, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Divide, overloads.DivideInt64, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Divide, overloads.DivideUint64, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Modulo, overloads.ModuloInt64, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Modulo, overloads.ModuloUint64, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Multiply, overloads.MultiplyDouble, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Multiply, overloads.MultiplyInt64, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Multiply, overloads.MultiplyUint64, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Negate, overloads.NegateDouble, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{operators.Negate, overloads.NegateInt64, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{operators.Subtract, overloads.SubtractDouble, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Subtract, overloads.SubtractDurationDuration, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Subtract, overloads.SubtractInt64, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Subtract, overloads.SubtractTimestampDuration, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Subtract, overloads.SubtractTimestampTimestamp, costO1, "1", "cel-go CostTracker.EvalBinary", true},
	{operators.Subtract, overloads.SubtractUint64, costO1, "1", "cel-go CostTracker.EvalBinary", true},

	// Ordering comparisons.
	{operators.Less, overloads.LessBool, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessInt64, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessInt64Double, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessInt64Uint64, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessUint64, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessUint64Double, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessUint64Int64, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessDouble, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessDoubleInt64, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessDoubleUint64, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessTimestamp, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessDuration, costO1, "1", "boundedCompare", true},
	{operators.Less, overloads.LessString, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},
	{operators.Less, overloads.LessBytes, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},

	{operators.LessEquals, overloads.LessEqualsBool, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsInt64, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsInt64Double, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsInt64Uint64, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsUint64, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsUint64Double, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsUint64Int64, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsDouble, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsDoubleInt64, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsDoubleUint64, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsTimestamp, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsDuration, costO1, "1", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsString, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},
	{operators.LessEquals, overloads.LessEqualsBytes, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},

	{operators.Greater, overloads.GreaterBool, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterInt64, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterInt64Double, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterInt64Uint64, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterUint64, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterUint64Double, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterUint64Int64, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterDouble, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterDoubleInt64, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterDoubleUint64, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterTimestamp, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterDuration, costO1, "1", "boundedCompare", true},
	{operators.Greater, overloads.GreaterString, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},
	{operators.Greater, overloads.GreaterBytes, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},

	{operators.GreaterEquals, overloads.GreaterEqualsBool, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsInt64, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsInt64Double, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsInt64Uint64, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsUint64, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsUint64Double, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsUint64Int64, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsDouble, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsDoubleInt64, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsDoubleUint64, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsTimestamp, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsDuration, costO1, "1", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsString, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},
	{operators.GreaterEquals, overloads.GreaterEqualsBytes, costProportional, "max(1, min(len(lhs), len(rhs)))", "boundedCompare", true},

	// Indexing.
	{operators.Index, overloads.IndexList, costO1, "1", "cel-go CostTracker.Qualify", true},
	{operators.Index, overloads.IndexMap, costProportional, "len(string key) + 1", "boundedAttr / boundedConstQual / boundedAttrQual", true},

	// Containment.
	{operators.In, overloads.InList, costProportional, "S(haystack) simple / max(S(hay), n*S(needle)) composite", "boundedIn", true},
	{operators.In, overloads.InMap, costProportional, "S(needle)", "boundedIn", true},
	{operators.OldIn, overloads.InList, costProportional, "S(haystack) simple / max(S(hay), n*S(needle)) composite", "boundedIn", true},
	{operators.OldIn, overloads.InMap, costProportional, "S(needle)", "boundedIn", true},
	{overloads.DeprecatedIn, overloads.InList, costProportional, "S(haystack) simple / max(S(hay), n*S(needle)) composite", "boundedIn", true},
	{overloads.DeprecatedIn, overloads.InMap, costProportional, "S(needle)", "boundedIn", true},

	// Size.
	{overloads.Size, overloads.SizeBytes, costO1, "1", "boundedSize", true},
	{overloads.Size, overloads.SizeBytesInst, costO1, "1", "boundedSize", true},
	{overloads.Size, overloads.SizeList, costO1, "1", "boundedSize", true},
	{overloads.Size, overloads.SizeListInst, costO1, "1", "boundedSize", true},
	{overloads.Size, overloads.SizeMap, costO1, "1", "boundedSize", true},
	{overloads.Size, overloads.SizeMapInst, costO1, "1", "boundedSize", true},
	{overloads.Size, overloads.SizeString, costProportional, "max(1, len(s)) UTF-8 rune scan", "boundedSize", true},
	{overloads.Size, overloads.SizeStringInst, costProportional, "max(1, len(s)) UTF-8 rune scan", "boundedSize", true},

	// Type conversions.
	{overloads.TypeConvertType, overloads.TypeConvertType, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TypeConvertDyn, overloads.ToDyn, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TypeConvertBool, overloads.BoolToBool, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertBool, overloads.StringToBool, costO1, "1 (rejects len > 5 before strconv.ParseBool)", "boundedConvert", true},
	{overloads.TypeConvertBytes, overloads.BytesToBytes, costO1, "1 (identity)", "boundedConvert", true},
	{overloads.TypeConvertBytes, overloads.StringToBytes, costProportional, "max(1, len(s))", "boundedConvert", true},
	{overloads.TypeConvertDouble, overloads.DoubleToDouble, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertDouble, overloads.IntToDouble, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertDouble, overloads.UintToDouble, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertDouble, overloads.StringToDouble, costProportional, "max(1, len(s))", "boundedConvert", true},
	{overloads.TypeConvertDuration, overloads.DurationToDuration, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertDuration, overloads.StringToDuration, costProportional, "max(1, len(s))", "boundedConvert", true},
	{overloads.TypeConvertInt, overloads.IntToInt, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertInt, overloads.DoubleToInt, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertInt, overloads.DurationToInt, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertInt, overloads.TimestampToInt, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertInt, overloads.UintToInt, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertInt, overloads.StringToInt, costProportional, "max(1, len(s))", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.StringToString, costO1, "1 (identity)", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.BoolToString, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.DoubleToString, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.DurationToString, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.IntToString, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.TimestampToString, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.UintToString, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertString, overloads.BytesToString, costProportional, "max(1, len(b)) UTF-8 scan", "boundedConvert", true},
	{overloads.TypeConvertTimestamp, overloads.TimestampToTimestamp, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertTimestamp, overloads.IntToTimestamp, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertTimestamp, overloads.StringToTimestamp, costProportional, "max(1, len(s))", "boundedConvert", true},
	{overloads.TypeConvertUint, overloads.UintToUint, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertUint, overloads.DoubleToUint, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertUint, overloads.IntToUint, costO1, "1", "boundedConvert", true},
	{overloads.TypeConvertUint, overloads.StringToUint, costProportional, "max(1, len(s))", "boundedConvert", true},

	// String predicates and regex matching.
	{overloads.Contains, overloads.ContainsString, costProportional, "1 if len(sub)==0||>len(text); else max(lenSum, ceil(n*m/100))", "boundedContains", true},
	{overloads.StartsWith, overloads.StartsWithString, costProportional, "len(prefix) when <= len(text), else 1", "boundedAffix", true},
	{overloads.EndsWith, overloads.EndsWithString, costProportional, "len(suffix) when <= len(text), else 1", "boundedAffix", true},
	{overloads.Matches, overloads.Matches, costProportional, "expanded compile work (dynamic) + match(input, patWork)", "planMatches", true},
	{overloads.Matches, overloads.MatchesString, costProportional, "expanded compile work (dynamic) + match(input, patWork)", "planMatches", true},

	// Timestamp and duration accessors.
	{overloads.TimeGetFullYear, overloads.TimestampToYear, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetFullYear, overloads.TimestampToYearWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetMonth, overloads.TimestampToMonth, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetMonth, overloads.TimestampToMonthWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetDayOfYear, overloads.TimestampToDayOfYear, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetDayOfYear, overloads.TimestampToDayOfYearWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetDayOfMonth, overloads.TimestampToDayOfMonthZeroBased, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetDayOfMonth, overloads.TimestampToDayOfMonthZeroBasedWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetDate, overloads.TimestampToDayOfMonthOneBased, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetDate, overloads.TimestampToDayOfMonthOneBasedWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetDayOfWeek, overloads.TimestampToDayOfWeek, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetDayOfWeek, overloads.TimestampToDayOfWeekWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetHours, overloads.TimestampToHours, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetHours, overloads.TimestampToHoursWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetHours, overloads.DurationToHours, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetMinutes, overloads.TimestampToMinutes, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetMinutes, overloads.TimestampToMinutesWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetMinutes, overloads.DurationToMinutes, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetSeconds, overloads.TimestampToSeconds, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetSeconds, overloads.TimestampToSecondsWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetSeconds, overloads.DurationToSeconds, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetMilliseconds, overloads.TimestampToMilliseconds, costO1, "1", "cel-go CostTracker.EvalUnary", true},
	{overloads.TimeGetMilliseconds, overloads.TimestampToMillisecondsWithTz, costProportional, "max(1, len(tz)) + timezoneLoadCost", "boundedTimestampWithTz", true},
	{overloads.TimeGetMilliseconds, overloads.DurationToMilliseconds, costO1, "1", "cel-go CostTracker.EvalUnary", true},
}

var macroAccountingTable = map[string]string{
	"has:1:false":       "Select testOnly qualifier; string field bytes charged by boundedConstQual before lookup",
	"all:2:true":        "Comprehension over list/map; per-iteration cost + InterruptCheckFrequency",
	"exists:2:true":     "Comprehension over list/map; per-iteration cost + InterruptCheckFrequency",
	"exists_one:2:true": "Comprehension over list/map; per-iteration cost + InterruptCheckFrequency",
	"map:2:true":        "Comprehension building mutable list; per-step cost in addBoundedLists",
	"map:3:true":        "Filtered comprehension building mutable list; per-step cost in addBoundedLists",
	"filter:2:true":     "Filtered comprehension building mutable list; per-step cost in addBoundedLists",
}

var constructAccountingTable = map[ast.ExprKind]costClass{
	ast.LiteralKind:       costO1,
	ast.IdentKind:         costProportional, // EvalAttribute + chargeAdaptation before NativeToValue.
	ast.SelectKind:        costProportional, // boundedAttr + boundedConstQual charges string field length before lookup.
	ast.CallKind:          costProportional, // Checked against stdlibAccountingTable above.
	ast.ListKind:          costProportional, // boundedList charges max(ListCreateBaseCost, len) before allocation.
	ast.MapKind:           costProportional, // boundedMap charges max(MapCreateBaseCost, len) + key byte lengths before insert.
	ast.StructKind:        costDisabled,     // protoConstructorValidator rejects at Check; boundedObjectProvider blocks NewValue.
	ast.ComprehensionKind: costProportional, // Interruptable + per-iteration CostTracker + addBoundedLists.
}

type inputAdaptationAccount struct {
	kind               string
	adapterWork        string
	preflightCharge    string
	evalAdaptCharge    string
	whereCharged       string
	chargePrecedesWork bool
}

var inputAdaptationAccountingTable = []inputAdaptationAccount{
	{"nil / Go scalars (bool, int*, uint*, float*, time.Time, time.Duration)", "O(1) value wrap", "1", "0 (fast-path O(1))", "input.go + EvalAttribute", true},
	{"string / []byte", "O(1) header wrap", "max(1, len(v))", "0 (fast-path O(1))", "input.go + EvalAttribute", true},
	{"json.RawMessage", "O(len(raw)) json.Unmarshal + tree build", "len(raw)", "0 top level (adapted once); rejected when nested", "input.go preflight + boundary.go adaptTopLevel", true},
	{"json.Number", "O(len(num)) decimal/int parse", "len(num)", "0 top level (adapted once); rejected when nested", "input.go preflight + boundary.go adaptTopLevel", true},
	{"[N]byte (fixed byte array)", "O(N) copy via reflect.New", "N", "0 top level (adapted once); rejected when nested", "input.go preflight + boundary.go adaptTopLevel", true},
	{"native non-byte slices/arrays/maps", "O(1) wrapper (lazy element adapt on access/scan)", "1 + len + child sum", "0 at root; per-elem on access/scan", "input.go + qual/sizeScanner", true},
	{"*anypb.Any", "O(len(value)) proto.Unmarshal via UnmarshalNew", "1 + len(type_url) + len(value); an Any around an Any is rejected", "0 top level (adapted once); rejected when nested", "input.go preflight + boundary.go adaptTopLevel", true},
	{"*dynamicpb.Message (WKT)", "O(S(msg)) pb.Merge via unwrapDynamic", "S(msg) recorded in ptrSizes", "0 top level (adapted once); rejected when nested", "input.go preflight + boundary.go adaptTopLevel", true},
	{"other proto.Message / protoreflect", "O(1) protoObj/ProtoList/ProtoMap wrap", "S(msg) recorded in ptrSizes", "0 at wrap; S(field) on equal/scan", "input.go + boundedEqual/sizeScanner", true},
	{"lazy func() / custom ref.Val adapter", "Application callback or O(1) ref.Val", "1 (trusted adapter)", "chargeAdaptation on returned value + sizeScanner on uncached container", "evalActivation + chargeAdaptation + sizeScanner", true},
}

func TestStdlibAccountingCoverage(t *testing.T) {
	t.Parallel()
	env, err := newEnvironment(nil, Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
	if err != nil {
		t.Fatalf("newEnvironment: %v", err)
	}

	table := make(map[overloadKey]overloadAccount, len(stdlibAccountingTable))
	for _, entry := range stdlibAccountingTable {
		key := overloadKey{fn: entry.fn, overload: entry.overload}
		if _, dup := table[key]; dup {
			t.Fatalf("duplicate accounting entry for %+v", key)
		}
		table[key] = entry
	}

	seen := make(map[overloadKey]bool, len(stdlibAccountingTable))
	checkOverload := func(fnName, ovID string, arity int) {
		key := overloadKey{fn: fnName, overload: ovID}
		entry, ok := table[key]
		if !ok {
			t.Fatalf("unaccounted CEL overload %s (%s): add to stdlibAccountingTable and implement pre-work charge or disable at Check",
				fnName, ovID)
		}
		seen[key] = true
		if entry.class != costProportional {
			return
		}
		if !entry.chargePrecedesWork || entry.whereCharged == "" || entry.workUnit == "" {
			t.Fatalf("proportional overload %+v must document non-empty workUnit/whereCharged with chargePrecedesWork=true", key)
		}
		switch arity {
		case 1:
			if unaryBoundOp(fnName) == nil {
				t.Fatalf("proportional unary overload %+v is not intercepted by unaryBoundOp", key)
			}
		case binaryArity:
			if binaryBoundOp(fnName, DefaultCostLimit) == nil && fnName != overloads.Matches && fnName != operators.Index {
				t.Fatalf("proportional binary overload %+v is not intercepted by binaryBoundOp/planMatches/boundedAttr", key)
			}
		default:
			t.Fatalf("unexpected arity %d for proportional overload %+v", arity, key)
		}
	}

	for _, fn := range stdlib.Functions() {
		for _, ov := range fn.OverloadDecls() {
			checkOverload(fn.Name(), ov.ID(), len(ov.ArgTypes()))
		}
	}
	for _, fn := range env.Functions() {
		for _, ov := range fn.OverloadDecls() {
			checkOverload(fn.Name(), ov.ID(), len(ov.ArgTypes()))
		}
	}
	for key := range table {
		if !seen[key] {
			t.Fatalf("stale entry in stdlibAccountingTable: %+v is not present in celrun env", key)
		}
	}

	macros := env.Macros()
	seenMacros := make(map[string]bool, len(macros))
	for _, m := range macros {
		k := m.MacroKey()
		if _, ok := macroAccountingTable[k]; !ok {
			t.Fatalf("unaccounted CEL macro %q: add to macroAccountingTable", k)
		}
		seenMacros[k] = true
	}
	for k := range macroAccountingTable {
		if !seenMacros[k] {
			t.Fatalf("stale macro in macroAccountingTable: %q", k)
		}
	}

	if len(constructAccountingTable) != int(ast.StructKind) {
		t.Fatalf("constructAccountingTable covers %d kinds; want %d AST ExprKinds", len(constructAccountingTable), ast.StructKind)
	}
	for kind := ast.CallKind; kind <= ast.StructKind; kind++ {
		if _, ok := constructAccountingTable[kind]; !ok {
			t.Fatalf("missing AST ExprKind %v in constructAccountingTable", kind)
		}
	}
	if constructAccountingTable[ast.StructKind] != costDisabled {
		t.Fatalf("ast.StructKind must be costDisabled")
	}
	runner, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	checked, err := runner.Check(nil, `google.protobuf.Struct{}`, Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
	if err != nil || checked.Program != nil || len(checked.Issues) == 0 ||
		!strings.Contains(checked.Issues[0].Message, errProtoConstructor.Error()) {
		t.Fatalf("disabled StructKind check = %+v, %v; want %q issue", checked, err, errProtoConstructor)
	}
}

func evalCostInternal(t *testing.T, r *Runner, vars []Variable, expr string, values map[string]any) (any, uint64, error) {
	t.Helper()
	checked, err := r.Check(vars, expr, Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
	if err != nil {
		t.Fatalf("Check(%q) error: %v", expr, err)
	}
	if len(checked.Issues) != 0 {
		t.Fatalf("Check(%q) issues: %+v", expr, checked.Issues)
	}
	act := &evalActivation{vars: values}
	res, details, err := checked.Program.program.ContextEval(t.Context(), act)
	var costUsed uint64
	if details != nil && details.ActualCost() != nil {
		costUsed = *details.ActualCost()
	}
	if err != nil {
		return nil, costUsed, err
	}
	return res.Value(), costUsed, nil
}

type countingAdapterList struct {
	traits.Lister
	reads int
}

func (l *countingAdapterList) Get(index ref.Val) ref.Val {
	l.reads++
	return l.Lister.Get(index)
}

func (l *countingAdapterList) Value() any { return nil }

func TestInputAdaptationAccounting(t *testing.T) {
	t.Parallel()
	for _, entry := range inputAdaptationAccountingTable {
		if !entry.chargePrecedesWork || entry.kind == "" || entry.adapterWork == "" ||
			entry.preflightCharge == "" || entry.evalAdaptCharge == "" || entry.whereCharged == "" {
			t.Fatalf("incomplete inputAdaptationAccountingTable entry: %+v", entry)
		}
	}

	runner, err := New(WithCostLimit(10_000))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tightRunner, err := New(WithCostLimit(50))
	if err != nil {
		t.Fatalf("New tight: %v", err)
	}

	longRaw := json.RawMessage("[" + strings.Repeat("1,", 99) + "1]") // 201 bytes
	anyLong, err := anypb.New(&structpb.ListValue{Values: func() []*structpb.Value {
		vals := make([]*structpb.Value, 100)
		for i := range vals {
			vals[i] = structpb.NewNumberValue(float64(i))
		}
		return vals
	}()})
	if err != nil {
		t.Fatalf("anypb.New: %v", err)
	}
	dynList := dynamicpb.NewMessage((&structpb.ListValue{}).ProtoReflect().Descriptor())
	valsField := dynList.Descriptor().Fields().ByName("values")
	listVal := dynList.Mutable(valsField).List()
	for range 120 {
		elem := listVal.NewElement()
		numField := elem.Message().Descriptor().Fields().ByName("number_value")
		elem.Message().Set(numField, elem.Message().NewField(numField))
		listVal.Append(elem)
	}
	var byteArr [200]byte

	vars := []Variable{{Name: "x", Type: "dyn"}}
	for _, tc := range []struct {
		name    string
		expr    string
		val     any
		minCost uint64
	}{
		{"raw_json", `size(x)`, longRaw, uint64(len(longRaw))},
		{"json_number", `x == 0`, json.Number(strings.Repeat("9", 200)), 200},
		{"byte_array", `size(x)`, byteArr, 200},
		{"anypb", `size(x)`, anyLong, uint64(len(anyLong.GetTypeUrl()) + len(anyLong.GetValue()))},
		{"dynamicpb_wkt", `size(x)`, dynList, 120},
		{"lazy_raw_json", `size(x)`, func() any { return longRaw }, uint64(len(longRaw))},
		{"lazy_nested_slice_raw_json", `x == x`, func() any { return []any{longRaw} }, uint64(len(longRaw))},
		{"lazy_nested_map_raw_json", `x == x`, func() any { return map[string]any{"k": longRaw} }, uint64(len(longRaw))},
		{"lazy_nested_slice_anypb", `x == x`, func() any { return []*anypb.Any{anyLong} }, uint64(len(anyLong.GetValue()))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.HasPrefix(tc.name, "lazy_") {
				// Activation values are adapted once at the boundary (boundary.go): the work is
				// bounded by the input limit, not charged to the cost limit, and not repeated per
				// access. A tight cost limit must not reject the value, a small input limit must.
				prog := checkExprForTest(t, tightRunner, vars, tc.expr)
				if got, tightErr := prog.Eval(t.Context(), map[string]any{"x": tc.val}); errors.Is(tightErr, ErrBudgetExceeded) {
					t.Fatalf("tight cost Eval = %v, %v; want no ErrBudgetExceeded", got, tightErr)
				}
				inputRunner, newErr := New(WithInputLimit(tc.minCost / 2))
				if newErr != nil {
					t.Fatalf("New input-bound: %v", newErr)
				}
				prog = checkExprForTest(t, inputRunner, vars, tc.expr)
				if got, inputErr := prog.Eval(t.Context(), map[string]any{"x": tc.val}); got != nil || !errors.Is(inputErr, ErrBudgetExceeded) {
					t.Fatalf("input-bound Eval = %v, %v; want ErrBudgetExceeded", got, inputErr)
				}
				return
			}
			if strings.HasPrefix(tc.name, "lazy_nested_") {
				// An expensive value nested in a lazily resolved container is rejected once, on
				// first read (boundary.go), instead of being re-adapted on every access.
				_, _, nestedErr := evalCostInternal(t, runner, vars, tc.expr, map[string]any{"x": tc.val})
				if !errors.Is(nestedErr, ErrBudgetExceeded) {
					t.Fatalf("evalCostInternal(%s) err = %v; want ErrBudgetExceeded", tc.expr, nestedErr)
				}
				return
			}
			_, used, evalErr := evalCostInternal(t, runner, vars, tc.expr, map[string]any{"x": tc.val})
			if evalErr != nil {
				t.Fatalf("evalCostInternal(%s) err = %v", tc.expr, evalErr)
			}
			if used < tc.minCost {
				t.Fatalf("ActualCost = %d, want >= %d", used, tc.minCost)
			}
			prog := checkExprForTest(t, tightRunner, vars, tc.expr)
			if got, tightErr := prog.Eval(t.Context(), map[string]any{"x": tc.val}); got != nil || !errors.Is(tightErr, ErrBudgetExceeded) {
				t.Fatalf("tight Eval = %v, %v; want ErrBudgetExceeded", got, tightErr)
			}
		})
	}

	// Verify OptionalOf(proto) == OptionalOf(concatList) never materializes concatList.
	t.Run("optional_proto_equal_concat_no_materialize", func(t *testing.T) {
		t.Parallel()
		xs := &countingAdapterList{Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, 500))}
		ys := &countingAdapterList{Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, 500))}
		p := types.OptionalOf(types.DefaultTypeAdapter.NativeToValue(&emptypb.Empty{}))
		c := types.OptionalOf(xs.Add(ys))
		got := evalBoundedEqual(p, c, 0)
		if got != types.False || xs.reads != 0 || ys.reads != 0 {
			t.Fatalf("evalBoundedEqual = %v, xs.reads=%d, ys.reads=%d; want false, 0, 0", got, xs.reads, ys.reads)
		}
	})
}

func checkExprForTest(t *testing.T, r *Runner, vars []Variable, expr string) *Program {
	t.Helper()
	checked, err := r.Check(vars, expr, Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
	if err != nil || len(checked.Issues) != 0 || checked.Program == nil {
		t.Fatalf("Check(%q) = %+v, %v", expr, checked, err)
	}
	return checked.Program
}

func TestPlannerPathCoverage(t *testing.T) {
	t.Parallel()
	runner, err := New(WithCostLimit(100_000))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	longKey := strings.Repeat("a", 40)
	m1 := map[string]any{longKey: int64(1), "b": int64(2), "c": map[string]any{"d": map[string]any{longKey: int64(7)}}}
	m2 := map[string]any{"k": longKey}
	vals := map[string]any{
		"s":  longKey,
		"m":  m1,
		"m2": m2,
		"xs": []int64{42, 43},
	}
	vars := []Variable{
		{Name: "s", Type: "string"},
		{Name: "m", Type: "map"},
		{Name: "m2", Type: "map"},
		{Name: "xs", Type: "list<int>"},
	}

	// 1. Exact ActualCost() parity between normal and leading-dot / unwrapped / relative / conditional forms.
	parityPairs := []struct {
		name   string
		normal string
		alt    string
	}{
		{
			name:   "ident_vs_leading_dot_ident",
			normal: `[1].all(x, s == "")`,
			alt:    `[1].all(s, .s == "")`,
		},
		{
			name:   "select_vs_leading_dot_select",
			normal: `[1].all(x, m.` + longKey + ` == 1)`,
			alt:    `[1].all(m, .m.` + longKey + ` == 1)`,
		},
		{
			name:   "select_vs_relative_select",
			normal: `m.` + longKey + ` == 1`,
			alt:    `dyn(m).` + longKey + ` == 1`,
		},
		{
			name:   "has_vs_leading_dot_has",
			normal: `[1].all(x, has(m.` + longKey + `))`,
			alt:    `[1].all(m, has(.m.` + longKey + `))`,
		},
		{
			name:   "has_chain_vs_leading_dot_has_chain",
			normal: `[1].all(x, has(m.c.` + longKey + `))`,
			alt:    `[1].all(m, has(.m.c.` + longKey + `))`,
		},
		{
			name:   "index_const_str_vs_leading_dot",
			normal: `[1].all(x, m["` + longKey + `"] == 1)`,
			alt:    `[1].all(m, .m["` + longKey + `"] == 1)`,
		},
		{
			name:   "index_const_int_vs_leading_dot",
			normal: `[1].all(x, xs[0] == 42)`,
			alt:    `[1].all(xs, .xs[0] == 42)`,
		},
		{
			name:   "index_dyn_ident_vs_leading_dot",
			normal: `[1].all(x, m[s] == 1)`,
			alt:    `[1].all(m, .m[s] == 1)`,
		},
		{
			name:   "index_dyn_ident_both_leading_dot",
			normal: `[1].all(x, m[s] == 1)`,
			alt:    `[1].all(m, [1].all(s, .m[.s] == 1))`,
		},
		{
			name:   "index_relative_expr_vs_leading_dot",
			normal: `[1].all(x, m[s + ""] == 1)`,
			alt:    `[1].all(m, .m[s + ""] == 1)`,
		},
		{
			name:   "index_nested_qual_vs_leading_dot",
			normal: `[1].all(x, m[m2["k"]] == 1)`,
			alt:    `[1].all(m, .m[.m2["k"]] == 1)`,
		},
		{
			name:   "index_conditional_qual_vs_leading_dot",
			normal: `[1].all(x, m[true ? s : "b"] == 1)`,
			alt:    `[1].all(m, .m[true ? s : "b"] == 1)`,
		},
		{
			name:   "chain_len_3_vs_leading_dot",
			normal: `[1].all(x, m.c.d.` + longKey + ` == 7)`,
			alt:    `[1].all(m, .m.c.d.` + longKey + ` == 7)`,
		},
		{
			name:   "chain_len_3_bracket_vs_leading_dot",
			normal: `[1].all(x, m["c"]["d"][s] == 7)`,
			alt:    `[1].all(m, .m["c"]["d"][s] == 7)`,
		},
	}

	for _, pair := range parityPairs {
		t.Run(pair.name, func(t *testing.T) {
			t.Parallel()
			gotN, costN, errN := evalCostInternal(t, runner, vars, pair.normal, vals)
			gotA, costA, errA := evalCostInternal(t, runner, vars, pair.alt, vals)
			if errN != nil || errA != nil || gotN != gotA {
				t.Fatalf("eval mismatch: normal=(%v,%v), alt=(%v,%v)", gotN, errN, gotA, errA)
			}
			if costA < costN {
				t.Fatalf("leading-dot/alt cost %d < normal cost %d (charge dropped on unwrap)", costA, costN)
			}
			switch pair.name {
			case "select_vs_relative_select":
				if costA != costN+2 {
					t.Fatalf("relative select cost=%d, want normal(%d)+2", costA, costN)
				}
			case "index_dyn_ident_both_leading_dot":
				if costA < costN {
					t.Fatalf("nested leading-dot cost=%d < normal(%d)", costA, costN)
				}
			default:
				if costA != costN {
					t.Fatalf("cost mismatch: normal=%d, alt=%d", costN, costA)
				}
			}
		})
	}

	// Verify comprehension iter var, accu/result, conditional target, and all macro forms charge >= len(longKey).
	for _, tc := range []struct {
		name    string
		expr    string
		minCost uint64
	}{
		{"comp_all_iter_select", `[m].all(x, x.` + longKey + ` == 1)`, uint64(len(longKey))},
		{"comp_exists_iter_index", `[m].exists(x, x[s] == 1)`, uint64(len(longKey))},
		{"comp_exists_one_has", `[m].exists_one(x, has(x.` + longKey + `))`, uint64(len(longKey))},
		{"comp_map_iter_select", `[m].map(x, x.` + longKey + `).size() == 1`, uint64(len(longKey))},
		{"comp_filter_iter_select", `[m].filter(x, x.` + longKey + ` == 1).size() == 1`, uint64(len(longKey))},
		{"conditional_target_select", `(true ? m : m).` + longKey + ` == 1`, uint64(len(longKey))},
		{"conditional_target_index", `(true ? m : m)[s] == 1`, uint64(len(longKey))},
		{"literal_map_select", `{'` + longKey + `': 1}.` + longKey + ` == 1`, uint64(len(longKey))},
		{"chain_len_4_mixed", `{'top': m}.top["c"].d[s] == 7`, uint64(len(longKey))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, costUsed, evalErr := evalCostInternal(t, runner, vars, tc.expr, vals)
			if evalErr != nil || got != true {
				t.Fatalf("%s = %v, %v; want true", tc.name, got, evalErr)
			}
			if costUsed < tc.minCost {
				t.Fatalf("%s cost = %d, want >= %d", tc.name, costUsed, tc.minCost)
			}
		})
	}

	// Verify exact costs of logical &&, ||, and conditional ?: (including nested and right-nested).
	t.Run("logical_and_conditional_exact_costs", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			expr string
			want any
			cost uint64
		}{
			{`true && true && true`, true, 3},
			{`false && true && true`, false, 1},
			{`true && (true && true)`, true, 3},
			{`false || false || true`, true, 3},
			{`true || false || false`, true, 1},
			{`true ? (true ? 1 : 2) : 3`, int64(1), 2},
			{`false ? (true ? 1 : 2) : 3`, int64(3), 1},
			{`(true && false) || (false || true)`, true, 5},
		} {
			got, costUsed, evalErr := evalCostInternal(t, runner, nil, tc.expr, nil)
			if evalErr != nil || got != tc.want || costUsed != tc.cost {
				t.Fatalf("%s = (%v, %v), cost=%d; want (%v, nil), cost=%d", tc.expr, got, evalErr, costUsed, tc.want, tc.cost)
			}
		}
	})

	// Optional syntax is rejected by Runner.Check, and planAggregateBounds preserves parity when optional types are enabled.
	t.Run("optional_select_and_index_path_parity", func(t *testing.T) {
		t.Parallel()
		for _, optExpr := range []string{`m.?` + longKey, `m[?s]`} {
			checked, checkErr := runner.Check(vars, optExpr, Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
			if checkErr != nil || checked.Program != nil || len(checked.Issues) == 0 {
				t.Fatalf("expected Runner.Check to reject optional expr %q", optExpr)
			}
		}

		optEnv, envErr := cel.NewEnv(
			cel.OptionalTypes(),
			cel.Variable("m", cel.MapType(cel.StringType, cel.DynType)),
			cel.Variable("s", cel.StringType),
		)
		if envErr != nil {
			t.Fatalf("cel.NewEnv: %v", envErr)
		}
		evalOptCost := func(expr string) uint64 {
			parsed, iss := optEnv.Parse(expr)
			if iss.Err() != nil {
				t.Fatalf("Parse(%q): %v", expr, iss.Err())
			}
			checked, iss := optEnv.Check(parsed)
			if iss.Err() != nil {
				t.Fatalf("Check(%q): %v", expr, iss.Err())
			}
			prog, progErr := optEnv.Program(checked,
				cel.CustomDecoratorV2(planAggregateBounds(checked.NativeRep(), 100_000, optEnv.CELTypeAdapter(), optEnv.CELTypeProvider())),
				cel.CostTracking(budgetEstimator{}),
				cel.CostLimit(100_000),
			)
			if progErr != nil {
				t.Fatalf("Program(%q): %v", expr, progErr)
			}
			_, details, ctxErr := prog.ContextEval(context.Background(), &evalActivation{vars: vals})
			if ctxErr != nil {
				t.Fatalf("ContextEval(%q): %v", expr, ctxErr)
			}
			return *details.ActualCost()
		}

		for _, pair := range []struct {
			name   string
			normal string
			dot    string
		}{
			{"opt_select_present", `[1].all(x, m.?` + longKey + `.hasValue())`, `[1].all(m, .m.?` + longKey + `.hasValue())`},
			{"opt_select_missing", `[1].all(x, m.?missing_key_zzzzzzzzzzzzzzzzzzzz.hasValue())`, `[1].all(m, .m.?missing_key_zzzzzzzzzzzzzzzzzzzz.hasValue())`},
			{"opt_index_ident", `[1].all(x, m[?s].hasValue())`, `[1].all(m, .m[?s].hasValue())`},
			{"opt_index_rel", `[1].all(x, m[?s + ""].hasValue())`, `[1].all(m, .m[?s + ""].hasValue())`},
		} {
			cN := evalOptCost(pair.normal)
			cD := evalOptCost(pair.dot)
			if cN != cD || cN < uint64(len(longKey)) && !strings.Contains(pair.name, "missing") {
				t.Fatalf("%s: normal cost=%d, dot cost=%d; want equal and >= %d", pair.name, cN, cD, len(longKey))
			}
			if strings.Contains(pair.name, "missing") && (cN != cD || cN < 30) {
				t.Fatalf("%s: normal cost=%d, dot cost=%d; want equal and >= 30", pair.name, cN, cD)
			}
		}
	})
}
