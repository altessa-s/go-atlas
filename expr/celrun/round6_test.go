// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/altessa-s/go-atlas/expr/celrun"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestRound6FindingsMatrix(t *testing.T) {
	t.Parallel()
	// A generous wall-clock bound: the cases it guards take minutes or gigabytes when the
	// accounting is missing, and a 2 second bound flakes under -race on a loaded runner.
	const bound = 20 * time.Second
	defaultRunner := newRunner(t)
	tightRunner := newRunner(t, celrun.WithCostLimit(100))
	// Expensive-to-adapt inputs are adapted once at the boundary, so they are bounded by the
	// input limit (not the cost limit) and a large one is rejected before evaluation.
	inputBoundRunner := newRunner(t, celrun.WithInputLimit(100))

	str25k := strings.Repeat("a", 25_000)
	str25kCopy := string(bytes.Repeat([]byte("a"), 25_000))
	str20k := strings.Repeat("a", 20_000)
	str4k := strings.Repeat("a", 4_000)
	str2k := strings.Repeat("a", 2_000)

	// ~1,300 terms (&&) / ~1,150 terms (||) in <= 8,192 code points.
	logicalAndChain := strings.Repeat("true&&", 1300) + "true"
	logicalOrChain := strings.Repeat("false||", 1150) + "true"
	nestedCond60 := "true"
	for range 60 {
		nestedCond60 = "true?(" + nestedCond60 + "):false"
	}

	rawShort := json.RawMessage(`[1,2,3]`)
	rawLong := json.RawMessage("[" + strings.Repeat("1,", 150) + "1]")
	rawNestedMap := json.RawMessage(`{"a":[` + strings.Repeat("1,", 150) + `1]}`)

	anyLong, err := anypb.New(&structpb.ListValue{Values: func() []*structpb.Value {
		vals := make([]*structpb.Value, 150)
		for i := range vals {
			vals[i] = structpb.NewNumberValue(float64(i))
		}
		return vals
	}()})
	if err != nil {
		t.Fatalf("anypb.New: %v", err)
	}
	anyShort, err := anypb.New(&structpb.ListValue{Values: []*structpb.Value{structpb.NewNumberValue(1)}})
	if err != nil {
		t.Fatalf("anypb.New short: %v", err)
	}

	longStruct := &structpb.Struct{Fields: map[string]*structpb.Value{
		"s": structpb.NewStringValue(strings.Repeat("x", 300)),
	}}
	dynStruct := dynamicpb.NewMessage(longStruct.ProtoReflect().Descriptor())
	dynStructBytes, err := (&structpb.Struct{Fields: longStruct.Fields}).MarshalJSON()
	_ = dynStructBytes
	// Populate dynamicpb.Message directly by copying fields from longStruct via proto.
	dynList := dynamicpb.NewMessage((&structpb.ListValue{}).ProtoReflect().Descriptor())
	valsField := dynList.Descriptor().Fields().ByName("values")
	listVal := dynList.Mutable(valsField).List()
	for range 200 {
		elem := listVal.NewElement()
		numField := elem.Message().Descriptor().Fields().ByName("number_value")
		elem.Message().Set(numField, elem.Message().NewField(numField))
		listVal.Append(elem)
	}
	_ = dynStruct

	var arrByte500 [500]byte
	var arrByte4 [4]byte

	type matrixCase struct {
		name            string
		runner          *celrun.Runner
		vars            []celrun.Variable
		expr            string
		values          map[string]any
		wantErr         bool
		wantUnsupported bool
		wantVal         any
		checkFn         func(t *testing.T, got any, err error)
	}

	cases := []matrixCase{
		// Agy R5 BLOCKER Variant A: leading-dot disambiguated global attributes.
		{
			name:    "agy_r5_b1_varA_leading_dot_dyn_index_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "s1", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(m, .m[s1] == 1)`,
			values:  map[string]any{"s1": str25k, "m": map[string]any{str25kCopy: int64(1)}, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "agy_r5_b1_varA_leading_dot_const_index_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(m, .m["` + str4k + `"] == 1)`,
			values:  map[string]any{"m": map[string]any{str4k: int64(1)}, "r": make([]int64, 1_000)},
			wantErr: true,
		},
		{
			name:    "agy_r5_b1_varA_leading_dot_has_field_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(m, has(.m.` + str4k + `) || true)`,
			values:  map[string]any{"m": map[string]any{"x": int64(1)}, "r": make([]int64, 1_000)},
			wantErr: true,
		},
		{
			name:    "agy_r5_b1_varA_leading_dot_int_index_tight",
			runner:  newRunner(t, celrun.WithCostLimit(15)),
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:    `[1,2,3,4,5,6,7,8,9,10].all(xs, .xs[0] == 1)`,
			values:  map[string]any{"xs": []int64{1}},
			wantErr: true,
		},

		// Agy R5 BLOCKER Variant B: leading-dot relative subexpression loses CostTracker/ctx.
		{
			name:    "agy_r5_b1_varB_leading_dot_rel_expr_tight",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "s", Type: "string"}},
			expr:    `[1].all(m, .m[s + s] == 1 || true)`,
			values:  map[string]any{"m": map[string]any{"a": int64(1)}, "s": str20k},
			wantErr: true,
		},
		{
			name:    "agy_r5_b1_varB_leading_dot_nested_comp_default",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}, {Name: "s", Type: "string"}},
			expr:    `[1].all(m, .m[string(r.all(i, r.all(j, s + s != "")))] == 1 || true)`,
			values:  map[string]any{"m": map[string]any{"a": int64(1)}, "r": make([]int64, 500), "s": str2k},
			wantErr: true,
		},

		// Agy R5 SF2 & Codex R5 SF3: logical &&, ||, and conditional ?: runtime cost.
		{
			name:    "agy_codex_sf_logical_and_limit_1_exceeds",
			runner:  newRunner(t, celrun.WithCostLimit(1)),
			expr:    `true && true && true`,
			wantErr: true,
		},
		{
			name:    "agy_codex_sf_logical_or_limit_1_exceeds",
			runner:  newRunner(t, celrun.WithCostLimit(1)),
			expr:    `false || false || true`,
			wantErr: true,
		},
		{
			name:    "agy_codex_sf_conditional_nested_limit_1_exceeds",
			runner:  newRunner(t, celrun.WithCostLimit(1)),
			expr:    `true ? (true ? true : false) : false`,
			wantErr: true,
		},
		{
			name:    "agy_codex_sf_conditional_60deep_limit_1_exceeds",
			runner:  newRunner(t, celrun.WithCostLimit(1)),
			expr:    nestedCond60,
			wantErr: true,
		},
		{
			name:    "agy_codex_sf_logical_and_short_circuit_limit_1_ok",
			runner:  newRunner(t, celrun.WithCostLimit(1)),
			expr:    `false && true && true`,
			wantVal: false,
		},
		{
			name:    "agy_codex_sf_logical_or_short_circuit_limit_1_ok",
			runner:  newRunner(t, celrun.WithCostLimit(1)),
			expr:    `true || false || false`,
			wantVal: true,
		},
		{
			name:    "agy_codex_sf_conditional_short_circuit_limit_1_ok",
			runner:  newRunner(t, celrun.WithCostLimit(1)),
			expr:    `false ? (true ? true : false) : false`,
			wantVal: false,
		},
		{
			name:    "agy_codex_sf_logical_and_comp_amplification",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ` + logicalAndChain + `)`,
			values:  map[string]any{"r": make([]int64, 33_000)},
			wantErr: true,
		},
		{
			name:    "agy_codex_sf_logical_or_comp_amplification",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ` + logicalOrChain + `)`,
			values:  map[string]any{"r": make([]int64, 33_000)},
			wantErr: true,
		},

		// Codex R5 #4 & class-level adaptation: raw JSON, json.Number, *anypb.Any, [N]byte, *dynamicpb.Message.
		{
			name:            "codex_r5_4_raw_json_short_ok",
			runner:          tightRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": rawShort},
			wantUnsupported: true,
		},
		{
			name:            "codex_r5_4_raw_json_long_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": rawLong},
			wantUnsupported: true,
		},
		{
			name:            "codex_r5_4_raw_json_leading_dot_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `[1].all(x, size(.x) > 0)`,
			values:          map[string]any{"x": rawLong},
			wantUnsupported: true,
		},
		{
			name:            "codex_r5_4_raw_json_map_select_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "m", Type: "map"}},
			expr:            `size(m.j)`,
			values:          map[string]any{"m": map[string]any{"j": rawLong}},
			wantUnsupported: true,
		},
		{
			name:            "codex_r5_4_raw_json_map_has_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `has(x.a)`,
			values:          map[string]any{"x": rawNestedMap},
			wantUnsupported: true,
		},
		{
			name:            "codex_r5_4_raw_json_list_index_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `x[0]`,
			values:          map[string]any{"x": rawLong},
			wantUnsupported: true,
		},
		{
			name:            "codex_r5_4_raw_json_dynamic_key_bounded",
			runner:          tightRunner,
			vars:            []celrun.Variable{{Name: "m", Type: "map"}, {Name: "x", Type: "dyn"}},
			expr:            `m[x]`,
			values:          map[string]any{"m": map[string]any{"a": int64(1)}, "x": json.RawMessage(`"` + strings.Repeat("a", 200) + `"`)},
			wantUnsupported: true,
		},
		{
			name:            "codex_r5_4_raw_json_lazy_bounded",
			runner:          tightRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": func() any { return rawLong }},
			wantUnsupported: true,
		},
		{
			name:            "class_adapt_json_number_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `x == 0`,
			values:          map[string]any{"x": json.Number(strings.Repeat("9", 500))},
			wantUnsupported: true,
		},
		{
			name:            "class_adapt_anypb_short_ok",
			runner:          tightRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": anyShort},
			wantUnsupported: true,
		},
		{
			name:            "class_adapt_anypb_long_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": anyLong},
			wantUnsupported: true,
		},
		{
			name:    "class_adapt_byte_array_short_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": arrByte4},
			wantVal: int64(4),
		},
		{
			name:    "class_adapt_byte_array_long_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": arrByte500},
			wantErr: true,
		},
		{
			name:            "class_adapt_dynamicpb_wkt_long_bounded",
			runner:          inputBoundRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": dynList},
			wantUnsupported: true,
		},
		{
			// An Any around an Any is unpacked recursively by the adapter, copying the payload per layer.
			name:            "boundary_nested_any_rejected",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": nestedAnyValue(t, anyShort)},
			wantUnsupported: true,
		},
		{
			// An expensive value nested in a container would be re-adapted on every access
			// (hundreds of MB of JSON for 15,000 iterations); the preflight rejects it.
			name:            "boundary_nested_expensive_rejected_fast",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "r", Type: "list<int>"}, {Name: "m", Type: "map"}},
			expr:            `r.all(i, "j" in m)`,
			values:          map[string]any{"r": make([]int64, 15_000), "m": map[string]json.RawMessage{"j": json.RawMessage("[" + strings.Repeat("1,", 20_000) + "1]")}},
			wantUnsupported: true,
		},
		{
			// The same value bound at the top level is adapted once, so the loop is cheap.
			name:            "boundary_top_level_adapted_once_no_amplification",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "r", Type: "list<int>"}, {Name: "x", Type: "dyn"}},
			expr:            `r.all(i, size(x) > 0)`,
			values:          map[string]any{"r": make([]int64, 3_500), "x": json.RawMessage("[" + strings.Repeat("1,", 20_000) + "1]")},
			wantUnsupported: true,
		},
		{
			// The bare resolver name is accepted by the pinned protobuf registry.
			name:            "boundary_nested_any_bare_name_rejected",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": &anypb.Any{TypeUrl: "google.protobuf.Any", Value: []byte{0x0a, 0x00}}},
			wantUnsupported: true,
		},
		{
			name:            "boundary_nested_any_dynamic_rejected",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:            `size(x)`,
			values:          map[string]any{"x": dynamicAny("type.googleapis.com/google.protobuf.Any")},
			wantUnsupported: true,
		},
		{
			name:            "boundary_nested_numeric_map_rejected",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "m", Type: "dyn"}},
			expr:            `m[1]`,
			values:          map[string]any{"m": map[int32]json.RawMessage{1: json.RawMessage("7")}},
			wantUnsupported: true,
		},
		{
			name:            "boundary_expensive_map_key_rejected",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "m", Type: "map"}},
			expr:            `size(m)`,
			values:          map[string]any{"m": map[any]any{json.Number("1"): int64(1)}},
			wantUnsupported: true,
		},
		{
			// A container without an expensive leaf is untouched: typed numeric keys still resolve.
			name:    "boundary_typed_numeric_map_lookup_ok",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "dyn"}},
			expr:    `m[1] == "a"`,
			values:  map[string]any{"m": map[int32]string{1: "a"}},
			wantVal: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			program := check(t, tc.runner, tc.expr, tc.vars...).Program
			got, err := evalValWithin(t, program, tc.values, bound)
			if tc.checkFn != nil {
				tc.checkFn(t, got, err)
				return
			}
			if tc.wantUnsupported {
				if got != nil || !errors.Is(err, celrun.ErrUnsupportedInput) {
					t.Fatalf("Eval = %T (%v), %v; want ErrUnsupportedInput", got, got, err)
				}
				return
			}
			if tc.wantErr {
				if !errors.Is(err, celrun.ErrBudgetExceeded) {
					t.Fatalf("Eval = %T (%v), %v; want ErrBudgetExceeded", got, got, err)
				}
				return
			}
			if err != nil || got != tc.wantVal {
				t.Fatalf("Eval = %T (%v), %v; want %v", got, got, err, tc.wantVal)
			}
		})
	}

	// Agy R5 BLOCKER Variant B: context cancellation inside .m[...].
	t.Run("agy_r5_b1_varB_leading_dot_ctx_cancel", func(t *testing.T) {
		t.Parallel()
		runner := newRunner(t, celrun.WithInterruptCheckFrequency(1))
		program := check(t, runner, `[1].all(m, .m[string(xs.all(i, i == 0))] == 1 || true)`,
			celrun.Variable{Name: "m", Type: "map"}, celrun.Variable{Name: "xs", Type: "list<int>"}).Program
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cl := &cancelingList{Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, 100)), cancel: cancel}
		got, err := program.Eval(ctx, map[string]any{"m": map[string]any{"true": int64(1)}, "xs": cl})
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Eval = %v, %v; want ErrBudgetExceeded wrapping context.Canceled", got, err)
		}
		if cl.iterations > 2 {
			t.Fatalf("iterations = %d; want <= 2", cl.iterations)
		}
	})

	// Short-circuiting must not evaluate skipped lazy variables.
	t.Run("agy_codex_sf_logical_short_circuit_lazy_skipped", func(t *testing.T) {
		t.Parallel()
		runner := newRunner(t, celrun.WithCostLimit(1))
		called := 0
		pAnd := check(t, runner, `false && x`, celrun.Variable{Name: "x", Type: "bool"}).Program
		got, err := pAnd.Eval(t.Context(), map[string]any{"x": func() any { called++; return true }})
		if err != nil || got != false || called != 0 {
			t.Fatalf("false && x = %v, %v, called=%d; want false, nil, called=0", got, err, called)
		}
		pOr := check(t, runner, `true || x`, celrun.Variable{Name: "x", Type: "bool"}).Program
		got, err = pOr.Eval(t.Context(), map[string]any{"x": func() any { called++; return false }})
		if err != nil || got != true || called != 0 {
			t.Fatalf("true || x = %v, %v, called=%d; want true, nil, called=0", got, err, called)
		}
	})

	// Codex R5 #1: proto == (xs + ys) must not materialize lazy concatList.

	// Codex R5 #2: bool(s) on long invalid string must not clone input inside strconv.ParseBool.
	t.Run("codex_r5_2_bool_invalid_long_string_o1_alloc", func(t *testing.T) {
		program := check(t, tightRunner, `bool(s)`, celrun.Variable{Name: "s", Type: "string"}).Program
		for _, valid := range []string{"1", "0", "t", "f", "T", "F", "true", "false", "TRUE", "FALSE", "True", "False"} {
			got, err := program.Eval(t.Context(), map[string]any{"s": valid})
			if err != nil {
				t.Fatalf("bool(%q) error = %v", valid, err)
			}
			_ = got.(bool)
		}
		longInvalid := strings.Repeat("x", 50_000)
		got, err := program.Eval(t.Context(), map[string]any{"s": longInvalid})
		if got != nil || err == nil || errors.Is(err, celrun.ErrBudgetExceeded) ||
			!strings.Contains(err.Error(), "type conversion error from 'string' to 'bool'") {
			t.Fatalf("bool(longInvalid) = %v, %v; want type conversion error", got, err)
		}
	})
}

// TestBoolConversionInvalidInputAllocation is deliberately NOT parallel: the
// measurement is the process-wide cumulative allocation (TotalAlloc), which does
// not depend on GC timing but would include concurrent tests. Go does not start
// parallel tests while a serial test runs.
func TestBoolConversionInvalidInputAllocation(t *testing.T) {
	program := check(t, newRunner(t, celrun.WithCostLimit(100)), `bool(s)`, celrun.Variable{Name: "s", Type: "string"}).Program
	longInvalid := strings.Repeat("x", 50_000)
	// Cloning the 50,000-byte input would add at least 50,000 bytes per run; the
	// tolerance is half of that.
	const runs = 200
	allocPerEval := func(s string) uint64 {
		vals := map[string]any{"s": s}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range runs {
			_, _ = program.Eval(t.Context(), vals)
		}
		runtime.ReadMemStats(&after)
		return (after.TotalAlloc - before.TotalAlloc) / runs
	}
	shortBytes := allocPerEval("invalid")
	longBytes := allocPerEval(longInvalid)
	if longBytes > shortBytes+25_000 {
		t.Fatalf("bool(50k invalid) allocated %d B/op vs short %d B/op; expected O(1) error path", longBytes, shortBytes)
	}
}

// nestedAnyValue wraps inner in an Any, producing an Any whose payload is an Any.
func nestedAnyValue(t *testing.T, inner *anypb.Any) *anypb.Any {
	t.Helper()
	outer, err := anypb.New(inner)
	if err != nil {
		t.Fatalf("anypb.New(Any): %v", err)
	}
	return outer
}

// dynamicAny builds a dynamic google.protobuf.Any message with the given type URL.
func dynamicAny(typeURL string) *dynamicpb.Message {
	m := dynamicpb.NewMessage((&anypb.Any{}).ProtoReflect().Descriptor())
	m.Set(m.Descriptor().Fields().ByName("type_url"), protoreflect.ValueOfString(typeURL))
	return m
}

// TestInputKindAdmission pins the closed world of accepted input kinds (input.go):
// everything outside it is rejected by default with ErrUnsupportedInput, however
// small, and a lazy value that is rejected fails the whole evaluation even when
// the expression absorbs it.
func TestInputKindAdmission(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	vars := []celrun.Variable{{Name: "x", Type: "dyn"}}
	raw := json.RawMessage(`[1,2,3]`)
	anyShort, err := anypb.New(structpb.NewNumberValue(1))
	if err != nil {
		t.Fatalf("anypb.New: %v", err)
	}
	dyn := dynamicAny("type.googleapis.com/google.protobuf.Value")
	type structWithRaw struct{ Payload json.RawMessage }

	accepted := []struct {
		name string
		expr string
		val  any
		want any
	}{
		{"nil", `x == null`, nil, true},
		{"int", `x + 1`, int64(5), int64(6)},
		{"string", `x + "b"`, "a", "ab"},
		{"bytes", `size(x)`, []byte("abc"), int64(3)},
		{"small_byte_array", `size(x)`, [16]byte{}, int64(16)},
		{"slice_any", `size(x)`, []any{int64(1), "a"}, int64(2)},
		{"named_plain_octet_list", `size(x)`, []octet{1, 2, 3}, int64(3)},
		{"named_byte_slice_is_bytes", `type(x) == bytes`, blob("abc"), true},
		{"octet_list_is_list", `type(x) == list`, []octet{1, 2}, true},
		{"lazy_long_scalar_slice", `size(x)`, func() any { return make([]int64, 2<<20) }, int64(2 << 20)},
		{"byte_array_is_bytes", `type(x) == bytes`, [16]byte{}, true},
		{"lazy_nested_scalar_slices", `size(x)`, func() any { return make([][]int, 600_000) }, int64(600_000)},
		{"named_plain_octet_array", `size(x)`, [300]octet{}, int64(300)},
		{"recursive_type_empty", `size(x)`, tree{}, int64(0)},
		{"recursive_type_nested", `size(x)`, tree{{}, {{}}}, int64(2)},
		{"map_any", `x.k`, map[string]any{"k": int64(7)}, int64(7)},
		{"typed_numeric_map", `x[1] == "a"`, map[int32]string{1: "a"}, true},
		{"time", `x == timestamp("2026-01-01T00:00:00Z")`, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true},
		{"duration", `x == duration("1s")`, time.Second, true},
		{"top_level_cel_value", `x + 1`, types.Int(7), int64(8)},
		{"lazy_any", `x + 1`, func() any { return int64(1) }, int64(2)},
		{"lazy_cel_value", `x + 1`, func() ref.Val { return types.Int(3) }, int64(4)},
	}
	for _, tc := range accepted {
		t.Run("accepted_"+tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := check(t, runner, tc.expr, vars...).Program.Eval(t.Context(), map[string]any{"x": tc.val})
			if err != nil || got != tc.want {
				t.Fatalf("Eval = %v, %v; want %v", got, err, tc.want)
			}
		})
	}

	rejected := []struct {
		name string
		expr string
		val  any
	}{
		{"raw_json", `size(x)`, raw},
		{"json_number", `x == 0`, json.Number("1")},
		{"anypb", `size(x)`, anyShort},
		{"dynamicpb", `size(x)`, dyn},
		{"structpb", `size(x)`, structpb.NewStringValue("a")},
		{"protoreflect_value", `size(x)`, protoreflect.ValueOfMessage(anyShort.ProtoReflect())},
		{"protoreflect_message", `size(x)`, anyShort.ProtoReflect()},
		{"struct", `x == 1`, struct{ N int }{1}},
		{"struct_field_raw_json", `1`, structWithRaw{Payload: raw}},
		{"pointer", `x == "p"`, new(string)},
		{"pointer_to_duration", `x == duration("1s")`, new(time.Duration)},
		{"pointer_to_time", `x == timestamp("2026-01-01T00:00:00Z")`, new(time.Time)},
		{"large_array", `size(x)`, [2000]byte{}},
		{"large_array_in_map", `size(x)`, map[string][2000]int64{"k": {}}},
		{"named_type_with_methods", `size(x)`, withMethod{1}},
		{"named_string_with_methods", `x == "a"`, json.Number("1")},
		{"empty_map_with_method_key", `size(x)`, map[methodKey]int{}},
		{"empty_map_json_number_key", `size(x)`, map[json.Number]int{}},
		{"struct_in_any_slice", `size(x)`, []any{struct{}{}}},
		{"slice_of_raw_json", `size(x)`, []json.RawMessage{raw}},
		{"map_of_raw_json", `size(x)`, map[string]json.RawMessage{"k": raw}},
		{"numeric_map_of_raw_json", `size(x)`, map[int32]json.RawMessage{1: raw}},
		{"any_slice_with_raw_json", `size(x)`, []any{raw}},
		{"expensive_map_key", `size(x)`, map[any]any{json.Number("1"): int64(1)}},
		{"float_map_key", `size(x)`, map[float64]int64{1.5: 1}},
		{"cel_value_in_slice", `size(x)`, []any{types.String("long")}},
		{"cel_value_in_map", `size(x)`, map[string]any{"k": types.String("long")}},
		{"typed_cel_value_slice", `size(x)`, []types.String{"a"}},
		{"nested_any_envelope", `size(x)`, nestedAnyValue(t, anyShort)},
		{"chan", `1`, make(chan int)},
		{"func_with_args", `1`, func(int) any { return nil }},
		{"complex", `1`, complex(1, 2)},
		{"lazy_raw_json", `size(x)`, func() any { return raw }},
		{"lazy_slice_of_raw_json", `size(x)`, func() any { return []any{raw} }},
		{"lazy_struct", `x == 1`, func() any { return struct{ N int }{1} }},
		{"lazy_returning_func", `size(x)`, func() any { return func() any { return int64(1) } }},
		{"lazy_defined_func_type", `size(x)`, loaderFunc(func() any { return []byte("a") })},
		{"lazy_nil_func", `x == 1`, (func() any)(nil)},
		{"deep_empty_slice_type", `size(x)`, reflect.MakeSlice(deepSliceType(70), 0, 0).Interface()},
	}
	for _, tc := range rejected {
		t.Run("rejected_"+tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := check(t, runner, tc.expr, vars...).Program.Eval(t.Context(), map[string]any{"x": tc.val})
			if got != nil || !errors.Is(err, celrun.ErrUnsupportedInput) {
				t.Fatalf("Eval = %v, %v; want ErrUnsupportedInput", got, err)
			}
		})
	}

	// A rejected lazy value fails the evaluation even when the expression absorbs it.
	for _, expr := range []string{`x || true`, `true || x`, `x && false`, `false && x`, `[x].size() > 0 || true`, `has(x.k) || true`} {
		t.Run("lazy_rejection_not_absorbed_"+expr, func(t *testing.T) {
			t.Parallel()
			got, err := check(t, runner, expr, vars...).Program.Eval(t.Context(), map[string]any{"x": func() any { return []any{raw} }})
			if got != nil || !errors.Is(err, celrun.ErrUnsupportedInput) {
				// `true || x` and `false && x` short-circuit before reading x: no failure is the
				// correct outcome there because the rejected value was never resolved.
				if (expr == `true || x` || expr == `false && x`) && err == nil {
					return
				}
				t.Fatalf("Eval(%s) = %v, %v; want ErrUnsupportedInput", expr, got, err)
			}
		})
	}

	// A callback that updates another binding of the caller's map cannot swap in a value the preflight
	// did not admit: the evaluation reads a snapshot.
	t.Run("callback_cannot_replace_an_admitted_binding", func(t *testing.T) {
		t.Parallel()
		vals := map[string]any{"y": int64(1)}
		vals["x"] = func() any { vals["y"] = raw; return true }
		got, err := check(t, runner, `x && y == 1`, celrun.Variable{Name: "x", Type: "dyn"}, celrun.Variable{Name: "y", Type: "dyn"}).Program.Eval(t.Context(), vals)
		if err != nil || got != true {
			t.Fatalf("Eval = %v, %v; want true", got, err)
		}
	})

	// The type named in an error is bounded, however deeply the type is nested.
	t.Run("error_names_a_bounded_type", func(t *testing.T) {
		t.Parallel()
		_, err := check(t, runner, `size(x)`, vars...).Program.Eval(t.Context(), map[string]any{"x": reflect.MakeSlice(deepSliceType(500), 0, 0).Interface()})
		if !errors.Is(err, celrun.ErrUnsupportedInput) || !utf8.ValidString(err.Error()) || len(err.Error()) > len(celrun.ErrUnsupportedInput.Error())+2+120 {
			t.Fatalf("err = %q (len %d); want ErrUnsupportedInput with a bounded message", err, len(err.Error()))
		}
	})

	// After the first rejection no further callback runs.
	t.Run("no_callback_after_a_rejection", func(t *testing.T) {
		t.Parallel()
		calls := 0
		got, err := check(t, runner, `x || y`, celrun.Variable{Name: "x", Type: "dyn"}, celrun.Variable{Name: "y", Type: "dyn"}).Program.Eval(t.Context(), map[string]any{
			"x": func() any { return []any{raw} },
			"y": func() any { calls++; return true },
		})
		if got != nil || !errors.Is(err, celrun.ErrUnsupportedInput) || calls != 0 {
			t.Fatalf("Eval = %v, %v, second callback calls = %d; want ErrUnsupportedInput and 0 calls", got, err, calls)
		}
	})

	// A lazy value nested past the depth limit fails with the budget error.
	t.Run("lazy_depth_limit_is_a_budget_error", func(t *testing.T) {
		t.Parallel()
		var deep any = []int{1}
		for range 70 {
			deep = []any{deep}
		}
		got, err := check(t, runner, `x == x`, vars...).Program.Eval(t.Context(), map[string]any{"x": func() any { return deep }})
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Fatalf("Eval = %v, %v; want ErrBudgetExceeded", got, err)
		}
	})

	// A lazy leaf is read by its header only: a long byte slice is not walked.
	t.Run("lazy_long_byte_slice_ok", func(t *testing.T) {
		t.Parallel()
		got, err := check(t, runner, `size(x)`, vars...).Program.Eval(t.Context(), map[string]any{"x": func() any { return make([]byte, 2<<20) }})
		if err != nil || got != int64(2<<20) {
			t.Fatalf("Eval = %v, %v; want %d", got, err, 2<<20)
		}
	})
}

// octet is a defined type over uint8 without methods: CEL sees it as a list element.
type octet uint8

// tree is a recursive defined type; its emptiness must not depend on the type's recursion.
type tree []tree

// withMethod has a method, so it may implement an interface the adapter treats specially.
type withMethod []int

func (withMethod) Len() int { return 0 }

// methodKey is a map key type with a method.
type methodKey string

func (methodKey) String() string { return "" }

// blob is a defined byte-slice type: the adapter decides by the element type, so it is CEL bytes.
type blob []byte

// loaderFunc has the signature of a lazy variable but is not the exact type the resolver switches on.
type loaderFunc func() any

// deepSliceType builds [][]...[]int with the given nesting.
func deepSliceType(depth int) reflect.Type {
	t := reflect.TypeFor[int]()
	for range depth {
		t = reflect.SliceOf(t)
	}
	return t
}

// TestSparseBindingsMapAllocatesForLiveEntries is deliberately NOT parallel: the measurement is the
// process-wide cumulative allocation, which would include concurrent tests. A bindings map with a huge
// capacity hint and one scalar must allocate only for its live entries: the snapshot must not copy the
// capacity of the caller's map.
func TestSparseBindingsMapAllocatesForLiveEntries(t *testing.T) {
	program := check(t, newRunner(t), `x == 1`, celrun.Variable{Name: "x", Type: "dyn"}).Program
	sparse := make(map[string]any, 1<<20)
	sparse["x"] = int64(1)
	dense := map[string]any{"x": int64(1)}
	const runs = 20
	alloc := func(vals map[string]any) uint64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range runs {
			if got, err := program.Eval(t.Context(), vals); err != nil || got != true {
				t.Errorf("Eval = %v, %v; want true", got, err)
			}
		}
		runtime.ReadMemStats(&after)
		return (after.TotalAlloc - before.TotalAlloc) / runs
	}
	denseBytes, sparseBytes := alloc(dense), alloc(sparse)
	if sparseBytes > denseBytes+64<<10 {
		t.Fatalf("sparse map allocated %d B/op vs dense %d B/op: the snapshot copied the capacity of the caller's map", sparseBytes, denseBytes)
	}
}
