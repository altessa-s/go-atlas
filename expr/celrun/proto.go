// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"errors"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
)

// errProtoConstructor is reported for every protobuf message literal.
// celrun variable types are not protobuf messages. Constructors such as
// google.protobuf.ListValue{values: ...} convert every nested list element
// before the evaluation cost limit is applied.
var errProtoConstructor = errors.New("protobuf message construction is not supported")

type protoConstructorValidator struct{}

func (protoConstructorValidator) Name() string { return "celrun.protobuf" }

func (protoConstructorValidator) Validate(_ *cel.Env, _ cel.ValidatorConfig, tree *ast.AST, issues *cel.Issues) {
	for _, expr := range ast.MatchDescendants(ast.NavigateAST(tree), ast.KindMatcher(ast.StructKind)) {
		issues.ReportErrorAtID(expr.ID(), "%s", errProtoConstructor)
	}
}

// boundedObjectProvider rejects message construction even if a program is planned
// without the check-time validator. Maps and lists are not built through NewValue.
type boundedObjectProvider struct{ types.Provider }

func (boundedObjectProvider) NewValue(string, map[string]ref.Val) ref.Val {
	return types.WrapErr(errProtoConstructor)
}
