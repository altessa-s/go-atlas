// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
	"time"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/altessa-s/go-atlas/expr/celrun"

	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

func FuzzEvalBounds(f *testing.F) {
	f.Add(largeRegexSeed, uint8(64))
	f.Add("[", uint8(16))
	f.Add("a{1,64}", uint8(1))
	// Payloads from the concatenation and protobuf-constructor findings.
	// The pattern is still a regex; the count drives the fixed CEL programs.
	f.Add("{(xs + xs): 1}", uint8(4))
	f.Add("{dyn(xs + xs): 1}", uint8(4))
	f.Add("{'k': {(xs + xs): 1}}", uint8(4))
	f.Add("google.protobuf.ListValue{values: xs + xs}", uint8(50))
	f.Add("google.protobuf.ListValue{values: xs}", uint8(1))
	f.Add("s + s", uint8(60))
	f.Add("b + b", uint8(60))
	f.Add("s.contains(s)", uint8(200))
	f.Add("xs == xs", uint8(3))
	copies := strings.Repeat("xs,", 999) + "xs"
	f.Add("google.protobuf.ListValue{values: ["+copies+"]}", uint8(1))
	// Round-4 adversarial corpus seeds (zero-cost leaves, map in, []string, dyn ops, wrapped concat).
	f.Add(zeroCostDAGExpr(`""`, "==", 16), uint8(10))
	f.Add(`r.all(i, "a" in m)`, uint8(15))
	f.Add(nestedCopiesExpr("s1", "s2", 16), uint8(120))
	f.Add("r.map(i, dyn(s) + dyn(s))", uint8(100))
	f.Add("ys.all(y, [xs + xs] == [xs + xs])", uint8(40))
	f.Add("r.all(i, dyn(s) < dyn(t))", uint8(100))
	f.Add("r.all(i, dyn(s).startsWith(dyn(s)))", uint8(100))
	f.Add("r.all(i, size(dyn(s)) > 0)", uint8(100))
	// Round-5 adversarial corpus seeds (map literal keys, map indexing, proto equal, dynamic regex repeat, tight const-time ops, tz).
	f.Add("r.all(i, [xs].size() > 0)", uint8(16))
	f.Add("r.all(i, {s:1,s:1}.size() > 0)", uint8(32))
	f.Add("r.all(i, m[s] == 1)", uint8(32))
	f.Add("e1 != e2", uint8(32))
	f.Add("a{12}", uint8(12))
	f.Add("s in ['allow', 'deny']", uint8(128))
	f.Add("s.contains('')", uint8(128))
	f.Add("string(s)", uint8(128))
	f.Add("bytes(b)", uint8(128))
	f.Add("ts.getFullYear(tz)", uint8(16))
	// Round-6 adversarial corpus seeds (leading-dot attrs, logical/conditional chains, proto vs concatList, bool(long), input adaptation).
	f.Add("r.all(m, .m[s] == 1)", uint8(150))
	f.Add("[1].all(m, .m[s + s] == 1 || true)", uint8(100))
	f.Add("true && true && true", uint8(3))
	f.Add("true ? (true ? true : false) : false", uint8(3))
	f.Add("p == (xs + ys)", uint8(40))
	f.Add("bool(s)", uint8(200))
	f.Add("size(x)", uint8(150))

	runner := newRunner(f)
	limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	xs := celrun.Variable{Name: "xs", Type: "list<dyn>"}
	for _, expr := range []string{
		"google.protobuf.ListValue{values: xs + xs}",
		"google.protobuf.ListValue{values: xs}",
		"google.protobuf.ListValue{values: [" + copies + "]}",
		"google.protobuf.Struct{}",
		"google.protobuf.Value{}",
		"google.protobuf.Timestamp{seconds: 1}",
		"google.protobuf.Duration{seconds: 1}",
	} {
		checked, err := runner.Check([]celrun.Variable{xs}, expr, limits)
		if err != nil || checked.Program != nil || !hasIssue(checked.Issues, "protobuf message construction is not supported") {
			f.Fatalf("Check(%q) = program %t, %d issues, %v", expr, checked.Program != nil, len(checked.Issues), err)
		}
	}

	regex := check(f, runner, "'a'.matches(p)", celrun.Variable{Name: "p", Type: "string"}).Program
	const inputLimit = 32
	input := check(f, newRunner(f, celrun.WithInputLimit(inputLimit)), "true").Program
	concat := check(f, newRunner(f, celrun.WithCostLimit(100)), "[{'k': xs + xs}]",
		celrun.Variable{Name: "xs", Type: "list<int>"}).Program
	mapKey := check(f, newRunner(f, celrun.WithCostLimit(1000)), "{(xs + xs): 1}",
		celrun.Variable{Name: "xs", Type: "list<int>"}).Program
	const containsLimit = 100
	contains := check(f, newRunner(f, celrun.WithCostLimit(containsLimit)), "s.contains(s)",
		celrun.Variable{Name: "s", Type: "string"}).Program
	strEq := check(f, newRunner(f, celrun.WithCostLimit(100)), "xs == ys",
		celrun.Variable{Name: "xs", Type: "list<string>"}, celrun.Variable{Name: "ys", Type: "list<string>"}).Program
	mapIn := check(f, newRunner(f, celrun.WithCostLimit(200)), `r.all(i, "a" in m)`,
		celrun.Variable{Name: "m", Type: "map"}, celrun.Variable{Name: "r", Type: "list<int>"}).Program
	wrapEq := check(f, newRunner(f, celrun.WithCostLimit(100)), "r.all(i, [xs + xs] == [xs + xs])",
		celrun.Variable{Name: "xs", Type: "list<int>"}, celrun.Variable{Name: "r", Type: "list<int>"}).Program
	dynStr := check(f, newRunner(f, celrun.WithCostLimit(100)), `dyn(s) < dyn(t) && dyn(s).startsWith(dyn("a")) && size(dyn(s)) >= 0`,
		celrun.Variable{Name: "s", Type: "string"}, celrun.Variable{Name: "t", Type: "string"}).Program
	zeroLeaf := check(f, newRunner(f, celrun.WithCostLimit(100)), `r.all(i, ["", "", "", "", ""] == ["", "", "", "", ""])`,
		celrun.Variable{Name: "r", Type: "list<int>"}).Program
	dupMap := check(f, newRunner(f, celrun.WithCostLimit(100)), `{s: 1, s: 1}`,
		celrun.Variable{Name: "s", Type: "string"}).Program
	mapIdx := check(f, newRunner(f, celrun.WithCostLimit(100)), `m[s]`,
		celrun.Variable{Name: "m", Type: "map"}, celrun.Variable{Name: "s", Type: "string"}).Program
	dynRegex := check(f, newRunner(f, celrun.WithCostLimit(20)), `"".matches(p)`,
		celrun.Variable{Name: "p", Type: "string"}).Program
	constStrOps := check(f, newRunner(f, celrun.WithCostLimit(100)), `s.contains("") && !(s in ["allow", "deny"])`,
		celrun.Variable{Name: "s", Type: "string"}).Program
	strId := check(f, newRunner(f, celrun.WithCostLimit(100)), `string(s)`,
		celrun.Variable{Name: "s", Type: "string"}).Program
	protoEq := check(f, newRunner(f, celrun.WithCostLimit(100)), `e1 == e2`,
		celrun.Variable{Name: "e1", Type: "dyn"}, celrun.Variable{Name: "e2", Type: "dyn"}).Program
	tzCheck := check(f, newRunner(f, celrun.WithCostLimit(100)), `ts.getFullYear(tz) >= 0`,
		celrun.Variable{Name: "ts", Type: "timestamp"}, celrun.Variable{Name: "tz", Type: "string"}).Program
	dotIdx := check(f, newRunner(f, celrun.WithCostLimit(100)), `[1].all(m, .m[s + s] == 1 || true)`,
		celrun.Variable{Name: "m", Type: "map"}, celrun.Variable{Name: "s", Type: "string"}).Program
	logicTight := check(f, newRunner(f, celrun.WithCostLimit(1)), `true && true && true`).Program
	condTight := check(f, newRunner(f, celrun.WithCostLimit(1)), `true ? (true ? true : false) : false`).Program
	protoConcatEq := check(f, newRunner(f, celrun.WithCostLimit(100)), `p == (xs + ys)`,
		celrun.Variable{Name: "p", Type: "dyn"}, celrun.Variable{Name: "xs", Type: "list<int>"}, celrun.Variable{Name: "ys", Type: "list<int>"}).Program
	boolConv := check(f, newRunner(f, celrun.WithCostLimit(100)), `bool(s)`,
		celrun.Variable{Name: "s", Type: "string"}).Program
	adaptSize := check(f, newRunner(f, celrun.WithInputLimit(100)), `size(x)`,
		celrun.Variable{Name: "x", Type: "dyn"}).Program
	adaptNum := check(f, newRunner(f, celrun.WithInputLimit(100)), `x == 0`,
		celrun.Variable{Name: "x", Type: "dyn"}).Program

	largeNestedMap := map[string]any{"a": make([]any, 50_000)}
	smallStrMap := map[string]any{"a": int64(1)}
	sampleTS := time.Date(2023, 7, 14, 10, 30, 45, 0, time.UTC)

	f.Fuzz(func(t *testing.T, pattern string, count uint8) {
		if len(pattern) > 256 {
			pattern = pattern[:256]
		}
		got, err := regex.Eval(t.Context(), map[string]any{"p": pattern})
		parsed, parseErr := syntax.Parse(pattern, syntax.Perl)
		switch {
		case parseErr != nil:
			if err == nil || got != nil {
				t.Fatalf("invalid pattern evaluated as %v, %v", got, err)
			}
		case err == nil || pattern == largeRegexSeed:
			prog, compileErr := syntax.Compile(parsed.Simplify())
			if compileErr != nil {
				t.Fatal(compileErr)
			}
			if len(prog.Inst) > 4096 {
				if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
					t.Fatalf("oversized regex evaluated as %v, %v", got, err)
				}
				break
			}
			if want, _ := regexp.MatchString(pattern, "a"); got != want {
				t.Fatalf("regex evaluated as %v, want %v", got, want)
			}
		case got != nil || !errors.Is(err, celrun.ErrBudgetExceeded):
			t.Fatalf("valid regex evaluated as %v, %v; want a result or budget error", got, err)
		}

		xs := make([]int64, count)
		got, err = input.Eval(t.Context(), map[string]any{"xs": xs})
		if len(xs)+3 > inputLimit {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("oversized activation evaluated as %v, %v", got, err)
			}
		} else if got != true || err != nil {
			t.Fatalf("bounded activation evaluated as %v, %v", got, err)
		}

		got, err = concat.Eval(t.Context(), map[string]any{"xs": xs})
		if err != nil {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) || count <= 1 {
				t.Fatalf("concat evaluated as %T, %v", got, err)
			}
		} else if count > 50 {
			t.Fatal("oversized concat evaluated successfully")
		} else {
			list, ok := got.([]ref.Val)
			if !ok || len(list) != 1 {
				t.Fatalf("concat result = %T; want one CEL list element", got)
			}
			entries, ok := list[0].Value().(map[ref.Val]ref.Val)
			if !ok {
				t.Fatalf("concat entry = %T; want CEL map", list[0].Value())
			}
			if count > 0 {
				contents, ok := entries[types.String("k")].Value().([]ref.Val)
				if !ok || len(contents) != 2*int(count) {
					t.Fatalf("concat returned %T; want %d CEL elements", contents, 2*int(count))
				}
			}
		}

		got, err = mapKey.Eval(t.Context(), map[string]any{"xs": xs})
		if err != nil {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("map key evaluated as %T, %v", got, err)
			}
		} else if leakyConcat(got) {
			t.Fatal("map key leaked a lazy concatenation")
		}

		text := strings.Repeat("a", int(count))
		got, err = contains.Eval(t.Context(), map[string]any{"s": text})
		if int(count)*int(count) > containsLimit {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("contains evaluated as %v, %v", got, err)
			}
		} else if err != nil || got != true {
			t.Fatalf("contains(%d) = %v, %v; want true", count, got, err)
		}

		// []string equality must account for byte size, not element count.
		s1 := []string{text}
		s2 := []string{string(bytes.Repeat([]byte("a"), int(count)))}
		got, err = strEq.Eval(t.Context(), map[string]any{"xs": s1, "ys": s2})
		if 3+max(1, int(count)) > 100 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("strEq(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		} else if err != nil || got != true {
			t.Fatalf("strEq(%d) = %v, %v; want true", count, got, err)
		}

		// Map `in` must stay O(1) without scanning large nested map values.
		got, err = mapIn.Eval(t.Context(), map[string]any{"m": largeNestedMap, "r": make([]int64, int(count)%20)})
		if err != nil || got != true {
			t.Fatalf("mapIn(%d) = %v, %v; want true", count, got, err)
		}

		// Comprehension repeating wrapped concatenation must charge the shared budget.
		if count > 20 {
			got, err = wrapEq.Eval(t.Context(), map[string]any{"xs": make([]int64, count), "r": make([]int64, 5)})
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("wrapEq(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		}

		// Dynamic string comparison, prefix, and size must charge byte size.
		got, err = dynStr.Eval(t.Context(), map[string]any{"s": text, "t": text + "b"})
		if count > 96 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("dynStr(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		} else if count >= 1 && count <= 20 && (err != nil || got != true) {
			t.Fatalf("dynStr(%d) = %v, %v; want true", count, got, err)
		}

		// Nested empty strings cannot stack at zero cost.
		loopLen := int(count)%20 + 1
		got, err = zeroLeaf.Eval(t.Context(), map[string]any{"r": make([]int64, loopLen)})
		if loopLen >= 5 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("zeroLeaf(%d) = %v, %v; want ErrBudgetExceeded", loopLen, got, err)
			}
		} else if loopLen <= 2 && (err != nil || got != true) {
			t.Fatalf("zeroLeaf(%d) = %v, %v; want true", loopLen, got, err)
		}

		// Map literal charges base cost and per-entry string key bytes before insertion.
		got, err = dupMap.Eval(t.Context(), map[string]any{"s": text})
		if count >= 35 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("dupMap(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		} else if count <= 30 {
			m, ok := got.(map[ref.Val]ref.Val)
			if err != nil || !ok || len(m) != 1 {
				t.Fatalf("dupMap(%d) = %T, %v; want 1-entry map", count, got, err)
			}
		} else if err != nil && !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Fatalf("dupMap(%d) = %v, %v; unexpected error", count, got, err)
		}

		// Map indexing charges string key bytes before lookup.
		if count > 98 {
			got, err = mapIdx.Eval(t.Context(), map[string]any{"m": smallStrMap, "s": text})
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("mapIdx(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		} else if count == 1 {
			got, err = mapIdx.Eval(t.Context(), map[string]any{"m": smallStrMap, "s": "a"})
			if err != nil || got != int64(1) {
				t.Fatalf("mapIdx(1) = %v, %v; want 1", got, err)
			}
		}

		// Dynamic regex charges expanded repeat cost before compiling.
		rep := int(count)%32 + 1
		got, err = dynRegex.Eval(t.Context(), map[string]any{"p": fmt.Sprintf("a{%d}", rep)})
		if rep >= 10 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("dynRegex(%d) = %v, %v; want ErrBudgetExceeded", rep, got, err)
			}
		} else if rep <= 4 && (err != nil || got != false) {
			t.Fatalf("dynRegex(%d) = %v, %v; want false", rep, got, err)
		}

		// Constant-time string ops, identity string(s), and allowlist `in` succeed on long strings under tight limits.
		got, err = constStrOps.Eval(t.Context(), map[string]any{"s": text})
		if err != nil || got != true {
			t.Fatalf("constStrOps(%d) = %v, %v; want true", count, got, err)
		}
		got, err = strId.Eval(t.Context(), map[string]any{"s": text})
		if err != nil || got != text {
			t.Fatalf("strId(%d) = %v, %v; want %d-byte string", count, got, err, len(text))
		}

		// Protobuf equality must charge deepSize(proto) before pb.Equal.
		msgA := &emptypb.Empty{}
		msgB := &emptypb.Empty{}
		if count > 0 {
			rawUnknown := append([]byte{0x0a, byte(count)}, bytes.Repeat([]byte{'a'}, int(count))...)
			if count >= 128 {
				rawUnknown = append([]byte{0x0a, byte(count&0x7f) | 0x80, byte(count >> 7)}, bytes.Repeat([]byte{'a'}, int(count))...)
			}
			msgA.ProtoReflect().SetUnknown(rawUnknown)
			msgB.ProtoReflect().SetUnknown(slicesCloneBytes(rawUnknown))
		}
		got, err = protoEq.Eval(t.Context(), map[string]any{"e1": msgA, "e2": msgB})
		if count > 100 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("protoEq(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		} else if count <= 50 && (err != nil || got != true) {
			t.Fatalf("protoEq(%d) = %v, %v; want true", count, got, err)
		}

		// Timezone-bearing timestamp calls charge IANA LoadLocation cost.
		got, err = tzCheck.Eval(t.Context(), map[string]any{"ts": sampleTS, "tz": "x" + text})
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Fatalf("tzCheck(non-UTC) = %v, %v; want ErrBudgetExceeded", got, err)
		}
		got, err = tzCheck.Eval(t.Context(), map[string]any{"ts": sampleTS, "tz": "UTC"})
		if err != nil || got != true {
			t.Fatalf("tzCheck(UTC) = %v, %v; want true", got, err)
		}

		// Leading-dot index subexpression preserves CostTracker and charges string concatenation + lookup.
		if count > 50 {
			got, err = dotIdx.Eval(t.Context(), map[string]any{"m": smallStrMap, "s": text})
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("dotIdx(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		}

		// Logical chains and nested conditionals exceed WithCostLimit(1).
		if got, err = logicTight.Eval(t.Context(), nil); got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Fatalf("logicTight = %v, %v; want ErrBudgetExceeded", got, err)
		}
		if got, err = condTight.Eval(t.Context(), nil); got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Fatalf("condTight = %v, %v; want ErrBudgetExceeded", got, err)
		}

		// Proto equality vs lazy concatList never materializes elements.
		if count > 0 && count <= 40 {
			clX := &round5CountingList{Lister: types.NewList(types.DefaultTypeAdapter, xs)}
			clY := &round5CountingList{Lister: types.NewList(types.DefaultTypeAdapter, xs)}
			got, err = protoConcatEq.Eval(t.Context(), map[string]any{"p": &emptypb.Empty{}, "xs": clX, "ys": clY})
			if err != nil || got != false || clX.reads != 0 || clY.reads != 0 {
				t.Fatalf("protoConcatEq(%d) = (%v, %v), reads=(%d,%d); want false, nil, (0,0)", count, got, err, clX.reads, clY.reads)
			}
		}

		// Invalid string-to-bool conversion rejects >5 bytes in O(1) without ErrBudgetExceeded.
		if count > 5 {
			got, err = boolConv.Eval(t.Context(), map[string]any{"s": text})
			if got != nil || err == nil || errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("boolConv(%d) = %v, %v; want type conversion error", count, got, err)
			}
		}

		// Expensive-to-adapt inputs (raw JSON, json.Number, *anypb.Any) are bounded by the input limit before the one-time boundary adaptation.
		rawJSON := json.RawMessage(`"` + text + `"`)
		got, err = adaptSize.Eval(t.Context(), map[string]any{"x": rawJSON})
		if len(rawJSON) > 100 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("adaptSize(rawJSON %d) = %v, %v; want ErrBudgetExceeded", len(rawJSON), got, err)
			}
		} else if len(rawJSON) <= 45 && (err != nil || got != int64(count)) {
			t.Fatalf("adaptSize(rawJSON %d) = %v, %v; want %d", len(rawJSON), got, err, count)
		}

		if count > 100 {
			got, err = adaptNum.Eval(t.Context(), map[string]any{"x": json.Number(strings.Repeat("9", int(count)))})
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("adaptNum(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
			anyVal, anyErr := anypb.New(structpb.NewStringValue(text))
			if anyErr != nil {
				t.Fatal(anyErr)
			}
			got, err = adaptSize.Eval(t.Context(), map[string]any{"x": anyVal})
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("adaptSize(anypb %d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		}
	})
}

func slicesCloneBytes(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
