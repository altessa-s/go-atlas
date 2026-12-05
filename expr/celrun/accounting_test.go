// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"strings"
	"testing"

	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/stdlib"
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
	{operators.Conditional, overloads.Conditional, costO1, "1 branch dispatch", "cel-go planner/evalAttr", true},
	{operators.LogicalAnd, overloads.LogicalAnd, costO1, "1 per evaluated term", "cel-go evalAnd", true},
	{operators.LogicalOr, overloads.LogicalOr, costO1, "1 per evaluated term", "cel-go evalOr", true},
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
	{overloads.TypeConvertBool, overloads.StringToBool, costO1, "1 (fixed max 5-byte match)", "boundedConvert", true},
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
	ast.IdentKind:         costO1,
	ast.SelectKind:        costProportional, // boundedAttr + boundedConstQual charges string field length before lookup.
	ast.CallKind:          costProportional, // Checked against stdlibAccountingTable above.
	ast.ListKind:          costProportional, // boundedList charges max(ListCreateBaseCost, len) before allocation.
	ast.MapKind:           costProportional, // boundedMap charges max(MapCreateBaseCost, len) + key byte lengths before insert.
	ast.StructKind:        costDisabled,     // protoConstructorValidator rejects at Check; boundedObjectProvider blocks NewValue.
	ast.ComprehensionKind: costProportional, // Interruptable + per-iteration CostTracker + addBoundedLists.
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
