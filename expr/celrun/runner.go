// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/types"

	"github.com/altessa-s/go-atlas/cache/lru"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

const envCacheSize = 64

// Variable declares a name and its CEL type in the runner's type spelling.
// Supported types are string, int, double, bool, timestamp, duration,
// list<string>, list<int>, list<double>, list<dyn>, map, and dyn.
// The map type accepts string keys and dynamic values.
type Variable struct{ Name, Type string }

// Limits bounds one check. MaxCodePoints and MaxRecursion must be positive.
// MaxNesting is the maximum number of nested comprehensions with nonempty ranges.
type Limits struct{ MaxCodePoints, MaxRecursion, MaxNesting int }

// ResultKind classifies the checked result independently of its display spelling.
type ResultKind int

const (
	// ResultKindUnspecified indicates that no result type was checked.
	ResultKindUnspecified ResultKind = iota
	// ResultKindBool indicates a boolean result type.
	ResultKindBool
	// ResultKindDyn indicates a dynamic or protobuf Any result type.
	ResultKindDyn
	// ResultKindOther indicates any other checked result type.
	ResultKindOther
)

// Checked holds the result of a check. Program is nil when Issues is nonempty.
type Checked struct {
	// ResultType uses the spelling of [Variable.Type], with dyn as the fallback.
	ResultType string
	ResultKind ResultKind
	// CELType is the full CEL type name, including any type parameters.
	CELType  string
	Issues   []Issue
	Literals []Literal
	Program  *Program
}

type envKey struct {
	declarations string
	limits       Limits
}

type environment struct {
	env *cel.Env
	// cel-go lazily initializes the checker's diagnostic catalog while other
	// checks can read it when entering a comprehension scope.
	checkMu sync.Mutex
}

func (e *environment) check(parsed *cel.Ast) (*cel.Ast, *cel.Issues) {
	e.checkMu.Lock()
	defer e.checkMu.Unlock()
	return e.env.Check(parsed)
}

// Runner checks expressions using a bounded cache of CEL environments.
// Construct a Runner with [New]. It is safe for concurrent use.
type Runner struct {
	envs    *lru.Cache[envKey, *environment]
	options *options
}

// New creates a runner with the given evaluation options.
func New(opts ...Option) (*Runner, error) {
	envs, err := lru.NewCache[envKey, *environment](envCacheSize)
	if err != nil {
		return nil, coreerrs.Wrap(err, "create CEL environment cache")
	}
	return &Runner{envs: envs, options: newOptions(opts...)}, nil
}

// Check parses and checks an expression using the given declarations and limits.
// Expression failures are returned in Checked.Issues. A Go error indicates a
// configuration or program construction failure.
func (r *Runner) Check(variables []Variable, expression string, limits Limits) (Checked, error) {
	cached, err := r.environment(variables, limits)
	if err != nil {
		return Checked{}, err
	}
	if issue := checkSourceSize(expression, limits.MaxCodePoints); issue != nil {
		return Checked{Issues: []Issue{*issue}}, nil
	}
	source := common.NewTextSource(expression)
	spans := sourceSpans{source: source, text: expression}
	parsed, issues := cached.env.ParseSource(source)
	if errs := issues.Errors(); len(errs) != 0 {
		return Checked{Issues: spans.issues(errs, nil)}, nil
	}
	result := Checked{Literals: spans.literals(parsed.NativeRep())}
	checked, issues := cached.check(parsed)
	if errs := issues.Errors(); len(errs) != 0 {
		result.Issues = spans.issues(errs, parsed.NativeRep().SourceInfo())
		return result, nil
	}
	program, err := cached.env.Program(checked,
		cel.CostLimit(r.options.costLimit),
		cel.InterruptCheckFrequency(r.options.interruptCheckFrequency),
	)
	if err != nil {
		return Checked{}, coreerrs.Wrap(err, "plan checked CEL expression")
	}
	output := checked.OutputType()
	result.CELType = output.String()
	result.ResultKind = resultKind(output)
	result.ResultType = displayType(output)
	result.Program = &Program{program: program, costLimit: r.options.costLimit, output: output}
	return result, nil
}

func (r *Runner) environment(variables []Variable, limits Limits) (*environment, error) {
	if limits.MaxCodePoints <= 0 || limits.MaxRecursion <= 0 || limits.MaxNesting < 0 {
		return nil, errors.New("invalid CEL limits: size and recursion must be positive, nesting must be nonnegative")
	}
	// Quoting each field prevents names and types containing separators from colliding.
	var key []byte
	for _, variable := range variables {
		key = strconv.AppendQuote(key, variable.Name)
		key = strconv.AppendQuote(key, variable.Type)
	}
	return r.envs.GetOrCompute(context.Background(), envKey{declarations: string(key), limits: limits}, func(context.Context) (*environment, error) {
		env, err := newEnvironment(variables, limits)
		if err != nil {
			return nil, err
		}
		return &environment{env: env}, nil
	})
}

func newEnvironment(variables []Variable, limits Limits) (*cel.Env, error) {
	opts := []cel.EnvOption{
		cel.CrossTypeNumericComparisons(true),
		cel.DefaultUTCTimeZone(true),
		cel.EagerlyValidateDeclarations(true),
		cel.ParserExpressionSizeLimit(limits.MaxCodePoints),
		cel.ParserRecursionLimit(limits.MaxRecursion),
		cel.ASTValidators(regexLiteralValidator{}, cel.ValidateDurationLiterals(), cel.ValidateTimestampLiterals(),
			cel.ValidateComprehensionNestingLimit(limits.MaxNesting)),
	}
	for _, variable := range variables {
		if variable.Name == "" {
			return nil, errors.New("CEL variable name is empty")
		}
		typ := variableType(variable.Type)
		if typ == nil {
			return nil, fmt.Errorf("unknown CEL type %q for variable %q", variable.Type, variable.Name)
		}
		opts = append(opts, cel.Variable(variable.Name, typ))
	}
	env, err := cel.NewEnv(opts...)
	return env, coreerrs.Wrap(err, "create CEL environment")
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
		if _, err := regexp.Compile(string(pattern)); err != nil {
			issues.ReportErrorAtID(args[index].ID(), "invalid matches argument")
		}
	}
}

func resultKind(typ *cel.Type) ResultKind {
	switch typ.Kind() {
	case types.BoolKind:
		return ResultKindBool
	case types.DynKind, types.AnyKind:
		return ResultKindDyn
	default:
		return ResultKindOther
	}
}

var typeSpellings = [...]struct {
	name string
	typ  *cel.Type
}{
	{"string", cel.StringType},
	{"int", cel.IntType},
	{"double", cel.DoubleType},
	{"bool", cel.BoolType},
	{"timestamp", cel.TimestampType},
	{"duration", cel.DurationType},
	{"list<string>", cel.ListType(cel.StringType)},
	{"list<int>", cel.ListType(cel.IntType)},
	{"list<double>", cel.ListType(cel.DoubleType)},
	{"list<dyn>", cel.ListType(cel.DynType)},
	{"map", cel.MapType(cel.StringType, cel.DynType)},
	{"dyn", cel.DynType},
}

func variableType(name string) *cel.Type {
	for _, entry := range typeSpellings {
		if entry.name == name {
			return entry.typ
		}
	}
	return nil
}

func displayType(typ *cel.Type) string {
	for _, entry := range typeSpellings {
		if typ.IsExactType(entry.typ) {
			return entry.name
		}
	}
	// Maps with string keys use the same display spelling regardless of value type.
	if typ.Kind() == types.MapKind && typ.Parameters()[0].IsExactType(cel.StringType) {
		return "map"
	}
	return "dyn"
}
