// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package errstatustest

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/errstatus"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

// probeReason is the reason of every probe field error.
const probeReason = "probe"

// Probes are errors that [ConverterStatuses] feeds to every converter: a plain
// error and a field error on the list request fields and on another field, so
// that converters that branch on the field report each of their reasons.
var Probes = []error{
	errors.New(probeReason),
	&coreerrs.FieldError{Field: "orderBy", Reason: probeReason},
	&coreerrs.FieldError{Field: "filter", Reason: probeReason},
	&coreerrs.FieldError{Field: "pageToken", Reason: probeReason},
	&coreerrs.FieldError{Field: "field", Reason: probeReason},
}

// ConverterStatuses returns the statuses that converters produce: the status
// table of a server. A static converter answers every error the same way and
// is asked once. Any other converter is asked for each of [Probes] and of
// probes, the domain errors a service adds for its dynamic converters, that
// its matcher accepts.
func ConverterStatuses(converters []errstatus.ErrorConverter, probes ...error) []*status.Status {
	ctx := context.Background()
	all := append(slices.Clone(Probes), probes...)
	var out []*status.Status
	for _, c := range converters {
		for _, probe := range all {
			if !c.Static && c.Matcher != nil && !c.Matcher(ctx, probe) {
				continue
			}
			if st := c.Convert(ctx, probe); st != nil {
				out = append(out, st)
			}
			if c.Static {
				break
			}
		}
	}
	return out
}

// Reasons returns the sorted, distinct ErrorInfo reasons of statuses. It
// fails t when an ErrorInfo names another domain, or when a shared reason
// ([errstatus.SharedReasons]) comes with another status code.
func Reasons(t testing.TB, domain string, statuses ...*status.Status) []string {
	t.Helper()
	reasons := map[string]bool{}
	for _, st := range statuses {
		for _, detail := range st.Details() {
			info, ok := detail.(*errdetails.ErrorInfo)
			if !ok {
				continue
			}
			if info.GetDomain() != domain {
				t.Errorf("reason %s has domain %q, want %q", info.GetReason(), info.GetDomain(), domain)
			}
			if code, shared := errstatus.SharedReasons[info.GetReason()]; shared && code != st.Code() {
				t.Errorf("shared reason %s comes with %s, want %s", info.GetReason(), st.Code(), code)
			}
			reasons[info.GetReason()] = true
		}
	}
	return slices.Sorted(maps.Keys(reasons))
}

// ConstantValues returns the sorted, distinct values of the string constants
// declared in the Go file at path, except the constants named in skip. A
// client library declares its reasons this way, one constant per reason.
func ConstantValues(t testing.TB, path string, skip ...string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	values := map[string]bool{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 || slices.Contains(skip, vs.Names[0].Name) {
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("constant %s: %v", vs.Names[0].Name, err)
			}
			values[value] = true
		}
	}
	return slices.Sorted(maps.Keys(values))
}
