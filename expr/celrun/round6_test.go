// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"cel.dev/cel-go/common/types"

	"github.com/altessa-s/go-atlas/expr/celrun"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestRound6FindingsMatrix(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Second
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
		name    string
		runner  *celrun.Runner
		vars    []celrun.Variable
		expr    string
		values  map[string]any
		wantErr bool
		wantVal any
		checkFn func(t *testing.T, got any, err error)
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
			name:    "codex_r5_4_raw_json_short_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": rawShort},
			wantVal: int64(3),
		},
		{
			name:    "codex_r5_4_raw_json_long_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": rawLong},
			wantErr: true,
		},
		{
			name:    "codex_r5_4_raw_json_leading_dot_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `[1].all(x, size(.x) > 0)`,
			values:  map[string]any{"x": rawLong},
			wantErr: true,
		},
		{
			name:    "codex_r5_4_raw_json_map_select_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}},
			expr:    `size(m.j)`,
			values:  map[string]any{"m": map[string]any{"j": rawLong}},
			wantErr: true,
		},
		{
			name:    "codex_r5_4_raw_json_map_has_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `has(x.a)`,
			values:  map[string]any{"x": rawNestedMap},
			wantErr: true,
		},
		{
			name:    "codex_r5_4_raw_json_list_index_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `x[0]`,
			values:  map[string]any{"x": rawLong},
			wantErr: true,
		},
		{
			name:    "codex_r5_4_raw_json_dynamic_key_bounded",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "x", Type: "dyn"}},
			expr:    `m[x]`,
			values:  map[string]any{"m": map[string]any{"a": int64(1)}, "x": json.RawMessage(`"` + strings.Repeat("a", 200) + `"`)},
			wantErr: true,
		},
		{
			name:    "codex_r5_4_raw_json_lazy_bounded",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": func() any { return rawLong }},
			wantErr: true,
		},
		{
			name:    "class_adapt_json_number_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `x == 0`,
			values:  map[string]any{"x": json.Number(strings.Repeat("9", 500))},
			wantErr: true,
		},
		{
			name:    "class_adapt_anypb_short_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": anyShort},
			wantVal: int64(1),
		},
		{
			name:    "class_adapt_anypb_long_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": anyLong},
			wantErr: true,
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
			name:    "class_adapt_dynamicpb_wkt_long_bounded",
			runner:  inputBoundRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": dynList},
			wantErr: true,
		},
		{
			// An Any around an Any is unpacked recursively by the adapter, copying the payload per layer.
			name:    "boundary_nested_any_rejected",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": nestedAnyValue(t, anyShort)},
			wantErr: true,
		},
		{
			// An expensive value nested in a container would be re-adapted on every access
			// (hundreds of MB of JSON for 15,000 iterations); the preflight rejects it.
			name:    "boundary_nested_expensive_rejected_fast",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "r", Type: "list<int>"}, {Name: "m", Type: "map"}},
			expr:    `r.all(i, "j" in m)`,
			values:  map[string]any{"r": make([]int64, 15_000), "m": map[string]json.RawMessage{"j": json.RawMessage("[" + strings.Repeat("1,", 20_000) + "1]")}},
			wantErr: true,
		},
		{
			// The same value bound at the top level is adapted once, so the loop is cheap.
			name:    "boundary_top_level_adapted_once_no_amplification",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "r", Type: "list<int>"}, {Name: "x", Type: "dyn"}},
			expr:    `r.all(i, size(x) > 0)`,
			values:  map[string]any{"r": make([]int64, 3_500), "x": json.RawMessage("[" + strings.Repeat("1,", 20_000) + "1]")},
			wantVal: true,
		},
		{
			// The bare resolver name is accepted by the pinned protobuf registry.
			name:    "boundary_nested_any_bare_name_rejected",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": &anypb.Any{TypeUrl: "google.protobuf.Any", Value: []byte{0x0a, 0x00}}},
			wantErr: true,
		},
		{
			name:    "boundary_nested_any_dynamic_rejected",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "x", Type: "dyn"}},
			expr:    `size(x)`,
			values:  map[string]any{"x": dynamicAny("type.googleapis.com/google.protobuf.Any")},
			wantErr: true,
		},
		{
			name:    "boundary_nested_numeric_map_rejected",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "dyn"}},
			expr:    `m[1]`,
			values:  map[string]any{"m": map[int32]json.RawMessage{1: json.RawMessage("7")}},
			wantErr: true,
		},
		{
			name:    "boundary_expensive_map_key_rejected",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}},
			expr:    `size(m)`,
			values:  map[string]any{"m": map[any]any{json.Number("1"): int64(1)}},
			wantErr: true,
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
	t.Run("codex_r5_1_proto_equal_concat_no_materialize", func(t *testing.T) {
		t.Parallel()
		for _, cfg := range []struct {
			name   string
			runner *celrun.Runner
			n      int
		}{
			{name: "default_10k", runner: defaultRunner, n: 10_000},
			{name: "tight_40", runner: tightRunner, n: 40},
		} {
			for _, expr := range []string{`p == (xs + ys)`, `p != (xs + ys)`, `(xs + ys) == p`} {
				xs := &round5CountingList{Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, cfg.n))}
				ys := &round5CountingList{Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, cfg.n))}
				program := check(t, cfg.runner, expr,
					celrun.Variable{Name: "p", Type: "dyn"},
					celrun.Variable{Name: "xs", Type: "list<int>"},
					celrun.Variable{Name: "ys", Type: "list<int>"}).Program
				got, err := evalValWithin(t, program, map[string]any{
					"p":  &emptypb.Empty{},
					"xs": xs,
					"ys": ys,
				}, bound)
				want := expr == `p != (xs + ys)`
				if err != nil || got != want {
					t.Fatalf("%s/%s = %v, %v; want %v", cfg.name, expr, got, err, want)
				}
				if xs.reads != 0 || ys.reads != 0 {
					t.Fatalf("%s/%s materialized concatList: xs.reads=%d, ys.reads=%d; want 0, 0", cfg.name, expr, xs.reads, ys.reads)
				}
			}
		}
	})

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
