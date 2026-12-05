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

func checkRegex(pattern string) error {
	if len(pattern) > regexLimit {
		return errRegexLimit
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return errInvalidRegex
	}
	// Count expansion before Simplify or Compile can expand bounded repeats.
	// Reserve the final match and initial fail instructions.
	if regexWork(parsed) > regexLimit-2 {
		return errRegexLimit
	}
	return nil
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
		if constant, ok := call.Args()[1].(interpreter.InterpretableConst); ok {
			if pattern, ok := constant.Value().(types.String); ok {
				var err error
				compiled, err = compileRegex(string(pattern))
				if err != nil {
					return nil, err
				}
			}
		}
		return &boundedBinary{
			call: call,
			lhs:  call.Args()[0],
			rhs:  call.Args()[1],
			op: func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
				input, inputOK := lhs.(types.String)
				pattern, patternOK := rhs.(types.String)
				if !inputOK || !patternOK {
					deductCost(frame, id, 1)
					return types.NoSuchOverloadErr()
				}
				base := uint64(len(input))
				if compiled == nil {
					base = safeAddUint64(base, uint64(len(pattern)))
				}
				celCost := cost.SafeMultiply(
					cost.SafeMultiplyByFactor(safeAddUint64(uint64(len(input)), 1), cost.StringTraversalCostFactor),
					cost.SafeMultiplyByFactor(uint64(len(pattern)), cost.RegexStringLengthCostFactor),
				)
				deductCost(frame, id, max(1, max(base, celCost)))

				re := compiled
				if re == nil {
					var err error
					re, err = compileRegex(string(pattern))
					if errors.Is(err, errRegexLimit) {
						return exceedBudget(frame, id, limit)
					}
					if err != nil {
						return types.WrapErr(err)
					}
				}
				return types.Bool(re.MatchString(string(input)))
			},
		}, nil
	}
}

func compileRegex(pattern string) (*regexp.Regexp, error) {
	if err := checkRegex(pattern); err != nil {
		return nil, err
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, errInvalidRegex
	}
	return compiled, nil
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
		if err := checkRegex(string(pattern)); err != nil {
			issues.ReportErrorAtID(args[index].ID(), "%s", err)
		}
	}
}
