// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"errors"
	"regexp"
	"regexp/syntax"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/cost"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/interpreter"
)

const regexLimit = 4096

var (
	errRegexLimit   = errors.New("matches argument exceeds regex size limit")
	errInvalidRegex = errors.New("invalid matches argument")
)

func checkRegex(pattern string) (int, error) {
	if len(pattern) > regexLimit {
		return 0, errRegexLimit
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return 0, errInvalidRegex
	}
	// Count expansion before Simplify or Compile can expand bounded repeats.
	// Reserve the final match and initial fail instructions.
	work := regexWork(parsed)
	if work > regexLimit-2 {
		return 0, errRegexLimit
	}
	return work, nil
}

// regexWork conservatively counts instructions and work spent on expanded nodes.
// Each child returns at most regexLimit+1, so repetition arithmetic stays small.
func regexWork(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpRepeat:
		count := re.Max
		if count < 0 {
			count = max(1, re.Min)
		}
		work := regexWork(re.Sub[0])
		return min(regexLimit+1, (work+1)*max(1, count)+count+1)
	default:
		// Captures emit two instructions. Allow two extra instructions for loop
		// forms, including a star around an expression that can match empty.
		work := 2
		for _, child := range re.Sub {
			work += regexWork(child) + 1
			if work > regexLimit {
				return regexLimit + 1
			}
		}
		return work
	}
}

func planMatches(limit uint64) interpreter.InterpretableDecoratorV2 {
	return func(node interpreter.InterpretableV2) (interpreter.InterpretableV2, error) {
		call, ok := node.(interpreter.InterpretableCall)
		if !ok || call.Function() != overloads.Matches || len(call.Args()) != binaryArity {
			return node, nil
		}
		var compiled *regexp.Regexp
		var compiledWork int
		if constant, ok := call.Args()[1].(interpreter.InterpretableConst); ok {
			if pattern, ok := constant.Value().(types.String); ok {
				var err error
				compiled, compiledWork, err = compileRegex(string(pattern))
				if err != nil {
					return nil, err
				}
			}
		}
		return &boundedBinary{
			call: call,
			lhs:  call.Args()[0],
			rhs:  call.Args()[1],
			op:   matchEvalOp(limit, compiled, compiledWork),
		}, nil
	}
}

func matchEvalOp(limit uint64, compiled *regexp.Regexp, compiledWork int) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
		input, inputOK := lhs.(types.String)
		pattern, patternOK := rhs.(types.String)
		if !inputOK || !patternOK {
			deductCost(frame, id, 1)
			return types.NoSuchOverloadErr()
		}
		re := compiled
		patWork := uint64(max(0, compiledWork))
		var compileRem uint64
		if re == nil {
			if len(pattern) > regexLimit {
				return exceedBudget(frame, id, limit)
			}
			parseCost := max(1, uint64(len(pattern)))
			deductCost(frame, id, parseCost)
			work, err := checkRegex(string(pattern))
			if errors.Is(err, errRegexLimit) {
				return exceedBudget(frame, id, limit)
			}
			if err != nil {
				return types.WrapErr(err)
			}
			patWork = uint64(max(0, work))
			compileRem = max(parseCost, patWork) - parseCost
		}
		patLen := max(uint64(len(pattern)), patWork)
		celCost := cost.SafeMultiply(
			cost.SafeMultiplyByFactor(safeAddUint64(uint64(len(input)), 1), cost.StringTraversalCostFactor),
			cost.SafeMultiplyByFactor(patLen, cost.RegexStringLengthCostFactor),
		)
		matchCost := max(1, max(uint64(len(input)), celCost))
		deductCost(frame, id, safeAddUint64(compileRem, matchCost))

		if re == nil {
			var err error
			re, err = regexp.Compile(string(pattern))
			if err != nil {
				return types.WrapErr(errInvalidRegex)
			}
		}
		return types.Bool(re.MatchString(string(input)))
	}
}

func compileRegex(pattern string) (*regexp.Regexp, int, error) {
	work, err := checkRegex(pattern)
	if err != nil {
		return nil, 0, err
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, 0, errInvalidRegex
	}
	return compiled, work, nil
}

type regexLiteralValidator struct{}

func (regexLiteralValidator) Name() string { return "celrun.matches" }

func (regexLiteralValidator) Validate(_ *cel.Env, _ cel.ValidatorConfig, tree *ast.AST, issues *cel.Issues) {
	for _, expr := range ast.MatchDescendants(ast.NavigateAST(tree), ast.FunctionMatcher(overloads.Matches)) {
		call := expr.AsCall()
		index := 1
		if call.IsMemberFunction() {
			index = 0
		}
		args := call.Args()
		if len(args) <= index || args[index].Kind() != ast.LiteralKind {
			continue
		}
		pattern, ok := args[index].AsLiteral().(types.String)
		if !ok {
			continue
		}
		if _, err := checkRegex(string(pattern)); err != nil {
			issues.ReportErrorAtID(args[index].ID(), "%s", err)
		}
	}
}
