// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"github.com/altessa-s/go-atlas/expr/celrun"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

type round5CountingList struct {
	traits.Lister
	reads int
}

func (l *round5CountingList) Get(index ref.Val) ref.Val {
	l.reads++
	return l.Lister.Get(index)
}

func (l *round5CountingList) Value() any { return nil }

type round5CountingMap struct {
	traits.Mapper
	iterCalls int
}

func (m *round5CountingMap) Iterator() traits.Iterator {
	m.iterCalls++
	return m.Mapper.Iterator()
}

func (m *round5CountingMap) Value() any { return nil }

type round5EmptyValueRefList struct {
	traits.Lister
}

func (round5EmptyValueRefList) Size() ref.Val { return types.IntOne }
func (round5EmptyValueRefList) Value() any    { return []ref.Val{} }

func makeEmptyWithUnknown(n int, lastByte byte) *emptypb.Empty {
	// Valid length-delimited unknown field (field 1, wire type 2) of n-byte payload.
	payload := make([]byte, n)
	if n > 0 {
		payload[n-1] = lastByte
	}
	raw := make([]byte, 0, n+4)
	raw = append(raw, 0x0a)
	for v := uint(n); ; {
		b := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			raw = append(raw, b)
			break
		}
		raw = append(raw, b|0x80)
	}
	raw = append(raw, payload...)
	msg := &emptypb.Empty{}
	msg.ProtoReflect().SetUnknown(raw)
	return msg
}

func TestRound5FindingsMatrix(t *testing.T) {
	t.Parallel()
	// A generous wall-clock bound: the cases it guards take minutes or gigabytes when the
	// accounting is missing, and a 2 second bound flakes under -race on a loaded runner.
	const bound = 20 * time.Second
	defaultRunner := newRunner(t)
	tightRunner := newRunner(t, celrun.WithCostLimit(100))

	type myInts []int64
	type myInt int64

	var arr30k [30_000]int64
	var arr500 [500]int64
	var arr8 [8]int64
	var arr8Str [8]string
	for i := range arr8Str {
		arr8Str[i] = "x"
	}

	lv30k := &structpb.ListValue{Values: make([]*structpb.Value, 30_000)}
	for i := range lv30k.Values {
		lv30k.Values[i] = structpb.NewNumberValue(float64(i))
	}
	nestedProto30k := &structpb.Struct{Fields: map[string]*structpb.Value{"a": structpb.NewListValue(lv30k)}}

	lv500 := &structpb.ListValue{Values: make([]*structpb.Value, 500)}
	for i := range lv500.Values {
		lv500.Values[i] = structpb.NewNumberValue(float64(i))
	}
	nestedProto500 := &structpb.Struct{Fields: map[string]*structpb.Value{"a": structpb.NewListValue(lv500)}}

	map10kStrKeys := make(map[string]any, 10_000)
	for i := range 10_000 {
		map10kStrKeys[fmt.Sprintf("k%05d", i)] = int64(i)
	}

	str60k := strings.Repeat("a", 60_000)
	str30kA := strings.Repeat("a", 30_000)
	str30kB := string(bytes.Repeat([]byte("a"), 30_000))
	str25k := strings.Repeat("a", 25_000)
	str25kCopy := string(bytes.Repeat([]byte("a"), 25_000))
	str55k := strings.Repeat("x", 55_000)
	str10k := strings.Repeat("x", 10_000)
	str128 := strings.Repeat("a", 128)
	bytes128 := bytes.Repeat([]byte("a"), 128)

	// 1500 duplicate map entries {s:1,s:1,...} <= 8192 code points.
	dupMap1500 := "{" + repeatExpr("s:1", 1500) + "}"
	dupMap30 := "{" + repeatExpr("s:1", 30) + "}"
	altPairs := make([]string, 0, 1500)
	for i := range 750 {
		_ = i
		altPairs = append(altPairs, "s1:1", "s2:1")
	}
	altMap1500 := "{" + strings.Join(altPairs, ",") + "}"

	// 31-entry map literal and 11-element list literal for constructor base charge.
	mapEntries31 := make([]string, 31)
	mapEntries31[0] = "k0:1"
	for i := 1; i < 31; i++ {
		mapEntries31[i] = fmt.Sprintf("'k%d':1", i)
	}
	listElems11 := make([]string, 11)
	listElems11[0] = "e0"
	for i := 1; i < 11; i++ {
		listElems11[i] = fmt.Sprintf("%d", i)
	}

	proto25kA := makeEmptyWithUnknown(25_000, 1)
	proto25kB := makeEmptyWithUnknown(25_000, 2)

	sampleTS := time.Date(2023, 7, 14, 10, 30, 45, 123_000_000, time.UTC)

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
		// 1. Agy R4 B1 / Codex R4 #1: deepSize charging, memoization, arrays, named slices, nested proto.
		{
			name:    "agy_b1_lazy_list_30k_size_fast",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, [xs].size() > 0)`,
			values:  map[string]any{"xs": func() any { return make([]any, 30_000) }, "r": make([]int64, 4_000)},
			wantVal: true,
		},
		{
			name:    "agy_b1_lazy_list_30k_eq_bounded",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, [xs] == [xs])`,
			values:  map[string]any{"xs": func() any { return make([]any, 30_000) }, "r": make([]int64, 4_000)},
			wantErr: true,
		},
		{
			name:    "agy_b1_lazy_map_10k_size_fast",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, [xs].size() > 0)`,
			values:  map[string]any{"xs": func() any { return map10kStrKeys }, "r": make([]int64, 3_500)},
			wantVal: true,
		},
		{
			name:    "agy_b1_lazy_map_10k_eq_bounded",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, [xs] == [xs])`,
			values:  map[string]any{"xs": func() any { return map10kStrKeys }, "r": make([]int64, 3_500)},
			wantErr: true,
		},
		{
			name:    "agy_b1_named_scalar_slice_30k_size_fast",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, [xs].size() > 0)`,
			values:  map[string]any{"xs": myInts(make([]int64, 30_000)), "r": make([]int64, 4_000)},
			wantVal: true,
		},
		{
			name:    "agy_b1_named_scalar_elem_slice_30k_size_fast",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, [xs].size() > 0)`,
			values:  map[string]any{"xs": make([]myInt, 30_000), "r": make([]int64, 4_000)},
			wantVal: true,
		},
		{
			name:            "agy_b1_array_30k_size_fast",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:            `r.all(i, [xs].size() > 0)`,
			values:          map[string]any{"xs": arr30k, "r": make([]int64, 4_000)},
			wantUnsupported: true,
		},
		{
			name:            "agy_b1_nested_proto_list_30k_size_fast",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "m", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:            `r.all(i, [m.a].size() > 0)`,
			values:          map[string]any{"m": nestedProto30k, "r": make([]int64, 4_000)},
			wantUnsupported: true,
		},
		{
			name:            "agy_b1_tight_500_array_ok",
			runner:          tightRunner,
			vars:            []celrun.Variable{{Name: "xs", Type: "dyn"}},
			expr:            `[xs].size()`,
			values:          map[string]any{"xs": arr500},
			wantUnsupported: true,
		},
		{
			name:    "agy_b1_tight_500_named_slice_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}},
			expr:    `[xs].size()`,
			values:  map[string]any{"xs": myInts(make([]int64, 500))},
			wantVal: int64(1),
		},
		{
			name:    "agy_b1_tight_500_named_elem_slice_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}},
			expr:    `[xs].size()`,
			values:  map[string]any{"xs": make([]myInt, 500)},
			wantVal: int64(1),
		},
		{
			name:            "agy_b1_tight_500_nested_proto_list_ok",
			runner:          tightRunner,
			vars:            []celrun.Variable{{Name: "m", Type: "dyn"}},
			expr:            `[m.a].size()`,
			values:          map[string]any{"m": nestedProto500},
			wantUnsupported: true,
		},
		{
			name:    "codex_f1_array8_size_ok",
			runner:  newRunner(t, celrun.WithCostLimit(15)),
			vars:    []celrun.Variable{{Name: "a", Type: "dyn"}},
			expr:    `[a].size()`,
			values:  map[string]any{"a": arr8},
			wantVal: int64(1),
		},
		{
			name:    "codex_f1_fallback_string_array_charges_scan",
			runner:  newRunner(t, celrun.WithCostLimit(25)),
			vars:    []celrun.Variable{{Name: "a", Type: "dyn"}},
			expr:    `a == a`,
			values:  map[string]any{"a": arr8Str},
			wantErr: true, // scan(9+9) + equal(9) + ident(2) = 29 > 25; passes at 25 only if scan is free!
		},

		// 2. Agy R4 B2 / Codex R4 #2: Map literal key hashing + sibling map indexing m[s].
		{
			name:    "agy_b2_map_literal_1500_dup_60k_key",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ` + dupMap1500 + `.size() > 0)`,
			values:  map[string]any{"s": str60k, "r": make([]int64, 32)},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_literal_30_dup_60k_key_1500_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ` + dupMap30 + `.size() > 0)`,
			values:  map[string]any{"s": str60k, "r": make([]int64, 1_500)},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_literal_1500_alt_30k_keys",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s1", Type: "string"}, {Name: "s2", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ` + altMap1500 + `.size() > 0)`,
			values:  map[string]any{"s1": str30kA, "s2": str30kB, "r": make([]int64, 32)},
			wantErr: true,
		},
		{
			name:    "codex_f2_map_literal_tight_long_key",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `{s: 1}`,
			values:  map[string]any{"s": str128},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_index_dynamic_key_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s1", Type: "string"}, {Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, m[s1] == 1)`,
			values:  map[string]any{"s1": str25k, "m": map[string]any{str25kCopy: int64(1)}, "r": make([]int64, 14_000)},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_index_relative_attr_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s1", Type: "string"}, {Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, (dyn(m))[dyn(s1)] == 1)`,
			values:  map[string]any{"s1": str25k, "m": map[string]any{str25kCopy: int64(1)}, "r": make([]int64, 5_000)},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_index_literal_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s1", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, {'a': 1}[s1] == 1 || true)`,
			values:  map[string]any{"s1": str25k, "r": make([]int64, 5_000)},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_index_conditional_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s1", Type: "string"}, {Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, (i % 2 == 0 ? m : m)[s1] == 1)`,
			values:  map[string]any{"s1": str25k, "m": map[string]any{str25kCopy: int64(1)}, "r": make([]int64, 5_000)},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_index_const_key_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, m["` + strings.Repeat("a", 4_000) + `"] == 1)`,
			values:  map[string]any{"m": map[string]any{strings.Repeat("a", 4_000): int64(1)}, "r": make([]int64, 1_000)},
			wantErr: true,
		},
		{
			name:    "agy_b2_map_has_long_field_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, has(m.` + strings.Repeat("a", 4_000) + `) || true)`,
			values:  map[string]any{"m": map[string]any{"x": int64(1)}, "r": make([]int64, 1_000)},
			wantErr: true,
		},

		// 3. Codex R4 #3: Exact constructor base charges.
		{
			name:   "codex_f3_empty_list_at_base_cost_10_ok",
			runner: newRunner(t, celrun.WithCostLimit(10)),
			expr:   `[]`,
			checkFn: func(t *testing.T, got any, err error) {
				t.Helper()
				list, ok := got.([]ref.Val)
				if err != nil || !ok || len(list) != 0 {
					t.Fatalf("got %T (%v), %v; want empty []ref.Val", got, got, err)
				}
			},
		},
		{
			name:    "codex_f3_empty_list_below_base_cost_9_err",
			runner:  newRunner(t, celrun.WithCostLimit(9)),
			expr:    `[]`,
			wantErr: true,
		},
		{
			name:   "codex_f3_empty_map_at_base_cost_30_ok",
			runner: newRunner(t, celrun.WithCostLimit(30)),
			expr:   `{}`,
			checkFn: func(t *testing.T, got any, err error) {
				t.Helper()
				m, ok := got.(map[ref.Val]ref.Val)
				if err != nil || !ok || len(m) != 0 {
					t.Fatalf("got %T (%v), %v; want empty map", got, got, err)
				}
			},
		},
		{
			name:    "codex_f3_empty_map_below_base_cost_29_err",
			runner:  newRunner(t, celrun.WithCostLimit(29)),
			expr:    `{}`,
			wantErr: true,
		},

		// 4. Agy R4 SF4: equalCost for protobuf messages.
		{
			name:            "agy_sf4_proto_unknown_ne_loop",
			runner:          defaultRunner,
			vars:            []celrun.Variable{{Name: "e1", Type: "dyn"}, {Name: "e2", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:            `r.all(i, e1 != e2)`,
			values:          map[string]any{"e1": proto25kA, "e2": proto25kB, "r": make([]int64, 15_000)},
			wantUnsupported: true,
		},
		{
			name:            "agy_sf4_proto_unknown_eq_tight",
			runner:          tightRunner,
			vars:            []celrun.Variable{{Name: "e1", Type: "dyn"}, {Name: "e2", Type: "dyn"}},
			expr:            `e1 == e2`,
			values:          map[string]any{"e1": proto25kA, "e2": proto25kB},
			wantUnsupported: true,
		},

		// 5. Agy R4 SF5: Legitimate allowlist `in` checks.
		{
			name:    "agy_sf5_allowlist_55k_2_items_ok",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "allowed", Type: "list<string>"}},
			expr:    `s in allowed`,
			values:  map[string]any{"s": str55k, "allowed": []string{"allow", "deny"}},
			wantVal: false,
		},
		{
			name:    "agy_sf5_allowlist_10k_11_items_ok",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "allowed", Type: "list<string>"}},
			expr:    `s in allowed`,
			values:  map[string]any{"s": str10k, "allowed": []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9", "t10", "t11"}},
			wantVal: false,
		},
		{
			name:    "agy_sf5_composite_needle_in_list_bounded",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "xs", Type: "list<dyn>"}},
			expr:    `m in xs`,
			values:  map[string]any{"m": map[string]any{"k": str128}, "xs": []any{map[string]any{"a": int64(1)}, map[string]any{"b": int64(2)}}},
			wantErr: true,
		},

		// 6. Codex R4 #4: Dynamic regex repeat expansion.
		{
			name:    "codex_f4_dynamic_regex_a12_tight_bounded",
			runner:  newRunner(t, celrun.WithCostLimit(20)),
			vars:    []celrun.Variable{{Name: "p", Type: "string"}},
			expr:    `"".matches(p)`,
			values:  map[string]any{"p": "a{12}"},
			wantErr: true,
		},
		{
			name:    "codex_f4_precompiled_regex_a12_tight_ok",
			runner:  newRunner(t, celrun.WithCostLimit(20)),
			expr:    `"".matches("a{12}")`,
			wantVal: false,
		},
		{
			name:    "codex_f4_dynamic_regex_loop_bounded",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "p", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, !"".matches(p))`,
			values:  map[string]any{"p": "a{100}a{100}", "r": make([]int64, 5_000)},
			wantErr: true,
		},

		// 7. Codex R4 #5 & Agy Nit 8: Constant-time string/bytes ops under tight limit.
		{
			name:    "codex_f5_contains_empty_tight_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `s.contains("")`,
			values:  map[string]any{"s": str128},
			wantVal: true,
		},
		{
			name:    "codex_f5_empty_contains_long_tight_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `"".contains(s)`,
			values:  map[string]any{"s": str128},
			wantVal: false,
		},
		{
			name:    "codex_f5_short_contains_long_tight_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `"ab".contains(s)`,
			values:  map[string]any{"s": str128},
			wantVal: false,
		},
		{
			name:    "codex_f5_identity_string_tight_ok",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `string(s)`,
			values:  map[string]any{"s": str128},
			wantVal: str128,
		},
		{
			name:   "codex_f5_identity_bytes_tight_ok",
			runner: tightRunner,
			vars:   []celrun.Variable{{Name: "b", Type: "dyn"}},
			expr:   `bytes(b)`,
			values: map[string]any{"b": bytes128},
			checkFn: func(t *testing.T, got any, err error) {
				t.Helper()
				b, ok := got.([]byte)
				if err != nil || !ok || !bytes.Equal(b, bytes128) {
					t.Fatalf("bytes(b) = %T, %v; want 128-byte slice", got, err)
				}
			},
		},
		{
			name:    "codex_f5_non_identity_bytes_of_string_tight_err",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `bytes(s)`,
			values:  map[string]any{"s": str128},
			wantErr: true,
		},
		{
			name:    "codex_f5_non_identity_string_of_bytes_tight_err",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "b", Type: "dyn"}},
			expr:    `string(b)`,
			values:  map[string]any{"b": bytes128},
			wantErr: true,
		},

		// 8. Agy R4 Nit 7: Compare checks traits.Comparer before NaN.
		{
			name:   "agy_nit7_list_lt_nan_no_such_overload",
			runner: defaultRunner,
			expr:   `dyn([]) < double("NaN")`,
			checkFn: func(t *testing.T, got any, err error) {
				t.Helper()
				if err == nil || errors.Is(err, celrun.ErrBudgetExceeded) || !strings.Contains(err.Error(), "no such overload") {
					t.Fatalf("got %v, %v; want no such overload error", got, err)
				}
			},
		},
		{
			name:   "agy_nit7_map_le_nan_no_such_overload",
			runner: defaultRunner,
			expr:   `dyn({}) <= double("NaN")`,
			checkFn: func(t *testing.T, got any, err error) {
				t.Helper()
				if err == nil || errors.Is(err, celrun.ErrBudgetExceeded) || !strings.Contains(err.Error(), "no such overload") {
					t.Fatalf("got %v, %v; want no such overload error", got, err)
				}
			},
		},

		// 9. Agy R4 Nit 9: Custom lister Size()>0 with empty []ref.Val does not panic.
		{
			name:    "agy_nit9_empty_refval_slice_lister_no_panic",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "dyn"}, {Name: "seed", Type: "list<string>"}},
			expr:    `[seed, xs].size()`,
			values:  map[string]any{"xs": round5EmptyValueRefList{Lister: types.NewRefValList(types.DefaultTypeAdapter, nil)}, "seed": []string{"a"}},
			wantVal: int64(2),
		},

		// 10. Class-level findings: timestamp timezone load & long tz string, mutable list invalidation.
		{
			name:    "class_tz_long_string_loop_bounded",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "ts", Type: "timestamp"}, {Name: "tz", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ts.getFullYear(tz) > 0 || true)`,
			values:  map[string]any{"ts": sampleTS, "tz": strings.Repeat("a", 50_000), "r": make([]int64, 5_000)},
			wantErr: true,
		},
		{
			name:    "class_tz_iana_load_loop_bounded",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "ts", Type: "timestamp"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ts.getFullYear("America/New_York") == 2023)`,
			values:  map[string]any{"ts": sampleTS, "r": make([]int64, 10_000)},
			wantErr: true,
		},
		{
			name:    "class_tz_legit_offset_and_iana",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "ts", Type: "timestamp"}},
			expr:    `ts.getFullYear("-08:00") == 2023 && ts.getMonth("America/Los_Angeles") == 6 && ts.getHours("America/Los_Angeles") == 3 && ts.getMilliseconds("UTC") == 123`,
			values:  map[string]any{"ts": sampleTS},
			wantVal: true,
		},
		{
			name:   "class_mutable_list_stale_size_invalidated",
			runner: newRunner(t, celrun.WithCostLimit(1_000)),
			vars:   []celrun.Variable{{Name: "r", Type: "list<int>"}, {Name: "xs", Type: "dyn"}},
			expr:   `r.map(i, i == 2 ? xs : [1]) == r.map(i, i == 2 ? xs : [1])`,
			values: map[string]any{
				"r":  []int64{1, 2, 3},
				"xs": func() any { return make([]any, 600) },
			},
			wantErr: true,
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

	// Constructor arity charge must precede allocation / element evaluation.
	t.Run("codex_f3_map_precharge_before_eval", func(t *testing.T) {
		t.Parallel()
		called := 0
		program := check(t, newRunner(t, celrun.WithCostLimit(5)), "{"+strings.Join(mapEntries31, ",")+"}",
			celrun.Variable{Name: "k0", Type: "string"}).Program
		got, err := program.Eval(t.Context(), map[string]any{"k0": func() any { called++; return "a" }})
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) || called != 0 {
			t.Fatalf("Eval = %v, %v, called=%d; want ErrBudgetExceeded with called=0", got, err, called)
		}
	})

	t.Run("codex_f3_list_precharge_before_eval", func(t *testing.T) {
		t.Parallel()
		called := 0
		program := check(t, newRunner(t, celrun.WithCostLimit(5)), "["+strings.Join(listElems11, ",")+"]",
			celrun.Variable{Name: "e0", Type: "int"}).Program
		got, err := program.Eval(t.Context(), map[string]any{"e0": func() any { called++; return int64(1) }})
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) || called != 0 {
			t.Fatalf("Eval = %v, %v, called=%d; want ErrBudgetExceeded with called=0", got, err, called)
		}
	})

	// Agy R4 SF3: scanMap / scanList reject by O(1) Size() before Iterator() or Get().
	t.Run("agy_sf3_scanMap_precheck_no_iterator", func(t *testing.T) {
		t.Parallel()
		backing := make(map[string]any, 100)
		for i := range 100 {
			backing[fmt.Sprintf("k%d", i)] = int64(i)
		}
		cm := &round5CountingMap{Mapper: types.NewStringInterfaceMap(types.DefaultTypeAdapter, backing)}
		program := check(t, tightRunner, `m == m`, celrun.Variable{Name: "m", Type: "dyn"}).Program
		got, err := evalValWithin(t, program, map[string]any{"m": cm}, bound)
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) || cm.iterCalls != 0 {
			t.Fatalf("Eval = %v, %v, iterCalls=%d; want ErrBudgetExceeded with iterCalls=0", got, err, cm.iterCalls)
		}
	})

	t.Run("agy_sf3_scanMap_lazy_100k_fast", func(t *testing.T) {
		t.Parallel()
		program := check(t, tightRunner, `m == m`, celrun.Variable{Name: "m", Type: "dyn"}).Program
		got, err := evalValWithin(t, program, map[string]any{
			"m": func() any {
				m := make(map[string]any, 100_000)
				for i := range 100_000 {
					m[fmt.Sprintf("k%d", i)] = int64(i)
				}
				return m
			},
		}, bound)
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Fatalf("Eval = %v, %v; want ErrBudgetExceeded", got, err)
		}
	})

	t.Run("agy_sf3_scanList_precheck_no_reads", func(t *testing.T) {
		t.Parallel()
		cl := &round5CountingList{Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, 50_000))}
		program := check(t, tightRunner, `xs == xs`, celrun.Variable{Name: "xs", Type: "dyn"}).Program
		got, err := evalValWithin(t, program, map[string]any{"xs": cl}, bound)
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) || cl.reads != 0 {
			t.Fatalf("Eval = %v, %v, reads=%d; want ErrBudgetExceeded with reads=0", got, err, cl.reads)
		}
	})

	// Agy R4 B1: lazy custom lister memoization avoids scanning 4,000 times.
	t.Run("agy_b1_lazy_custom_list_memoized_across_loop", func(t *testing.T) {
		t.Parallel()
		cl := &round5CountingList{Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, 150))}
		program := check(t, defaultRunner, `r.all(i, [xs].size() > 0)`,
			celrun.Variable{Name: "xs", Type: "dyn"}, celrun.Variable{Name: "r", Type: "list<int>"}).Program
		got, err := evalValWithin(t, program, map[string]any{
			"xs": func() any { return cl },
			"r":  make([]int64, 4_000),
		}, bound)
		if err != nil || got != true {
			t.Fatalf("Eval = %v, %v; want true", got, err)
		}
		if cl.reads > 150 {
			t.Fatalf("cl.reads = %d; want <= 150 (must memoize underlying value)", cl.reads)
		}
	})

	// Unused proto variable check in preflight (satisfies proto.Message usage check).
	var _ proto.Message = proto25kA
}
